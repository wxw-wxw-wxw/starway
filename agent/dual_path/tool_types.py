"""双路径重构工具契约：可信上下文、严格工具参数、受控错误码与证据类型。

本模块只做结构校验与数据承载，不执行工具、不访问数据库、不读取环境、不调用模型。
冻结数据类在构造时显式逐字段校验，并把容器复制成不可变快照，避免调用方在构造后
修改原容器穿透已校验的数据；错误消息不回显输入内容。
"""

from __future__ import annotations

import uuid
from dataclasses import dataclass, field
from typing import Annotated, Any, Literal, TypeAlias
from uuid import UUID

from pydantic import AfterValidator, Field, field_validator

from agent.dual_path.types import DualPathModel, TextItem
from agent.schemas import CalculationTask
from contracts.agent_runtime import (
    MAX_RUNTIME_IMAGES,
    MAX_RUNTIME_IMAGE_DIMENSION,
)
from contracts.memory import MemoryExcludedRange

# ---------------------------------------------------------------------------
# 容量与结构常量（内部防膨胀边界）
# ---------------------------------------------------------------------------

MAX_TOOL_EXCERPT_CHARACTERS = 4000
MAX_TOOL_RESULT_JSON_BYTES = 8 * 1024 * 1024
MAX_STORED_EVIDENCE_JSON_BYTES = 16 * 1024 * 1024
MAX_TOOL_QUERY_CHARACTERS = 2_000
MIN_TOOL_SEARCH_LIMIT = 1
MAX_TOOL_SEARCH_LIMIT = 5
DEFAULT_TOOL_SEARCH_LIMIT = 3
MAX_CALCULATION_BATCH_ITEMS = 16
MAX_TRUSTED_EXCLUSION_ITEMS = 100
MAX_OBSERVE_IMAGE_IDS = MAX_RUNTIME_IMAGES
MAX_OBSERVE_IMAGE_TARGET_CHARACTERS = 1_000

# 允许执行的只读工具清单：类别判断只以本元组为准，不接受模型提供的名字选择能力。
TOOL_ALLOWLIST: tuple[str, ...] = (
    "calculate",
    "memory_search",
    "memory_detail",
    "course_search",
    "observe_image",
    "load_skill",
)

TOOL_ERROR_CODES: tuple[str, ...] = (
    "tool_not_allowed",
    "tool_arguments_invalid",
    "tool_calculation_scope_repeated",
    "tool_access_denied",
    "tool_dependency_unavailable",
    "tool_execution_failed",
    "tool_temporary_failure",
    "tool_result_invalid",
    "tool_result_too_large",
    "tool_evidence_not_found",
)

ToolErrorCode: TypeAlias = Literal[
    "tool_not_allowed",
    "tool_arguments_invalid",
    "tool_calculation_scope_repeated",
    "tool_access_denied",
    "tool_dependency_unavailable",
    "tool_execution_failed",
    "tool_temporary_failure",
    "tool_result_invalid",
    "tool_result_too_large",
    "tool_evidence_not_found",
]

ToolObservationStatus: TypeAlias = Literal[
    "ok", "error", "temporary_failure", "unavailable"
]
ToolSourceKind: TypeAlias = Literal["memory", "course", "image", "skill"]
ToolMemorySearchMode: TypeAlias = Literal["off", "auto", "force"]


# ---------------------------------------------------------------------------
# 严格参数模型
# ---------------------------------------------------------------------------


def _require_non_blank(value: str) -> str:
    """按去空白判空并原样返回：不改写有效文本的换行、公式与单位。"""
    if not value.strip():
        raise ValueError("文本不能为空或只包含空白字符")
    return value


QueryText = Annotated[
    str,
    Field(min_length=1, max_length=MAX_TOOL_QUERY_CHARACTERS),
    AfterValidator(_require_non_blank),
]
SearchLimit = Annotated[
    int, Field(ge=MIN_TOOL_SEARCH_LIMIT, le=MAX_TOOL_SEARCH_LIMIT)
]


def _uuid_from_canonical_string(value: Any) -> Any:
    """只接受字符串形式的 UUID 并显式转换为 UUID；错误不回显输入。"""
    if type(value) is not str:
        raise ValueError("编号必须是规范字符串")
    try:
        return UUID(value)
    except (ValueError, TypeError, AttributeError):
        raise ValueError("编号不是合法 UUID") from None


class CalculateItem(CalculationTask, DualPathModel):
    """单个数学任务：沿用既有字段与必要条件校验，可选附带模型自述等式。"""

    claimed_expression: TextItem | None = None


class CalculateArguments(DualPathModel):
    """calculate 工具参数：1..16 个可独立执行的任务，顺序即位置编号依据。"""

    tasks: list[CalculateItem] = Field(
        min_length=1, max_length=MAX_CALCULATION_BATCH_ITEMS
    )


class MemorySearchArguments(DualPathModel):
    """memory_search 工具参数：受控查询文本与 1..5 的结果上限。"""

    query: QueryText
    limit: SearchLimit = DEFAULT_TOOL_SEARCH_LIMIT


class MemoryDetailArguments(DualPathModel):
    """memory_detail 工具参数：只接受已被授权候选的记忆编号。"""

    memory_id: UUID

    @field_validator("memory_id", mode="before")
    @classmethod
    def _convert_memory_id(cls, value: Any) -> Any:
        return _uuid_from_canonical_string(value)


class CourseSearchArguments(DualPathModel):
    """course_search 工具参数：查询文本、上限与可选的课程范围限定。"""

    query: QueryText
    limit: SearchLimit = DEFAULT_TOOL_SEARCH_LIMIT
    course_id: UUID | None = None

    @field_validator("course_id", mode="before")
    @classmethod
    def _convert_course_id(cls, value: Any) -> Any:
        if value is None:
            return None
        return _uuid_from_canonical_string(value)


def _canonical_uuid_text(value: Any) -> Any:
    """只接受规范小写连字符形式的 UUID 文本；不转换类型，错误不回显输入。

    图片编号要按文本与目录逐项对照，保形比类型转换更重要：大写、省略连字符
    或其他 UUID 变体一律拒绝，避免同一张图片出现两种"相等"写法。
    """
    if type(value) is not str or len(value) != 36 or value != value.lower():
        raise ValueError("图片编号必须是规范 UUID 文本")
    try:
        parsed = UUID(value)
    except (ValueError, TypeError, AttributeError):
        raise ValueError("图片编号不是合法 UUID") from None
    if str(parsed) != value:
        raise ValueError("图片编号不是规范 UUID 文本")
    return value


CanonicalUUIDText = Annotated[str, AfterValidator(_canonical_uuid_text)]
ObservationTargetText = Annotated[
    str,
    Field(min_length=1, max_length=MAX_OBSERVE_IMAGE_TARGET_CHARACTERS),
    AfterValidator(_require_non_blank),
]


class ObserveImageArguments(DualPathModel):
    """observe_image 工具参数：目录内 1..3 个图片编号（按原序）与观察目标。

    编号顺序就是选择顺序：子集按目录 ordinal 升序原样发送，乱序在预检被拒绝，
    执行层不会静默重排后改变模型看到的图片顺序。
    """

    image_ids: list[CanonicalUUIDText] = Field(
        min_length=1, max_length=MAX_OBSERVE_IMAGE_IDS
    )
    target: ObservationTargetText

    @field_validator("image_ids")
    @classmethod
    def _reject_duplicates(cls, value: list[str]) -> list[str]:
        if len(set(value)) != len(value):
            raise ValueError("图片编号不能重复")
        return value


# 固定策略编号：只允许这四个内置策略，调用方不能用路径、版本或别名选择别的资料。
LoadSkillId: TypeAlias = Literal[
    "algebra",
    "geometry",
    "physics_modeling",
    "concept_explanation",
]


class LoadSkillArguments(DualPathModel):
    """load_skill 工具参数：只接受四个固定策略编号之一。

    不接受路径、版本、正文或强制开关：策略内容由内置目录按编号给出，
    调用方既不能指定文件，也不能覆盖内容或绕过运行内容量。
    """

    skill_id: LoadSkillId


# load_skill 证据的来源类型：方法资料而非事实证据。
SKILL_SOURCE_TYPE: str = "skill_guidance"


# ---------------------------------------------------------------------------
# 可信上下文（冻结快照）
# ---------------------------------------------------------------------------


def _require_uuid(value: object, message: str) -> UUID:
    if type(value) is not uuid.UUID:
        raise ValueError(message)
    return value


def _require_non_blank_string(value: object, message: str) -> str:
    if type(value) is not str or not value.strip() or value.strip() != value:
        raise ValueError(message)
    return value


@dataclass(frozen=True)
class TrustedImageReference:
    """当前运行允许观察的一张图片的目录事实；不含地址与图片字节。

    sha256 只用于与受控访问端点返回的事实逐项比对和运行内字节缓存键绑定；
    repr=False 保证摘要不会出现在调试输出或日志里。
    """

    image_id: UUID
    ordinal: int
    mime_type: str
    size_bytes: int
    width: int
    height: int
    sha256: str = field(repr=False)

    def __post_init__(self) -> None:
        _require_uuid(self.image_id, "image_id 必须是 UUID")
        if type(self.ordinal) is not int or not (
            1 <= self.ordinal <= MAX_RUNTIME_IMAGES
        ):
            raise ValueError(f"ordinal 必须是 1..{MAX_RUNTIME_IMAGES} 的整数")
        _require_non_blank_string(self.mime_type, "mime_type 必须是非空字符串")
        if type(self.size_bytes) is not int or self.size_bytes < 1:
            # 只要求正数：单图的协议上限由运行时图片契约
            # （contracts.agent_runtime.AgentRuntimeImage）在构造下载描述符时
            # 强制执行，运行内字节缓存另有自己的总量上限；目录事实这里不重复
            # 施加协议口径，避免把两层约束混成一处。
            raise ValueError("size_bytes 必须是正整数")
        for name in ("width", "height"):
            value = getattr(self, name)
            if type(value) is not int or not (
                1 <= value <= MAX_RUNTIME_IMAGE_DIMENSION
            ):
                raise ValueError(f"{name} 超出允许范围")
        if (
            type(self.sha256) is not str
            or len(self.sha256) != 64
            or any(character not in "0123456789abcdef" for character in self.sha256)
        ):
            raise ValueError("sha256 必须是 64 位小写十六进制")


@dataclass(frozen=True)
class TrustedImageDirectory:
    """当前运行允许观察的图片目录；身份与上下文绑定，编号严格升序。

    目录是程序提供的可信事实：编号不在此目录内的请求一律拒绝，且图像按 ordinal
    严格升序排列，保证"按原序选择子集"有唯一确定的顺序。
    """

    user_id: UUID
    conversation_id: UUID
    run_id: UUID
    request_id: str
    source_message: UUID
    images: tuple[TrustedImageReference, ...]

    def __post_init__(self) -> None:
        _require_uuid(self.user_id, "user_id 必须是 UUID")
        _require_uuid(self.conversation_id, "conversation_id 必须是 UUID")
        _require_uuid(self.run_id, "run_id 必须是 UUID")
        _require_non_blank_string(self.request_id, "request_id 必须是非空字符串")
        _require_uuid(self.source_message, "source_message 必须是 UUID")
        if type(self.images) is not tuple:
            raise ValueError("images 必须是元组")
        if not (1 <= len(self.images) <= MAX_RUNTIME_IMAGES):
            raise ValueError(f"目录必须包含 1..{MAX_RUNTIME_IMAGES} 张图片")
        ordinals: list[int] = []
        for item in self.images:
            if type(item) is not TrustedImageReference:
                raise ValueError("目录只能包含 TrustedImageReference")
            ordinals.append(item.ordinal)
        if any(
            later <= earlier for earlier, later in zip(ordinals, ordinals[1:])
        ):
            raise ValueError("图片编号必须严格升序")


@dataclass(frozen=True)
class TrustedToolContext:
    """由受信任编排层构造的单次运行工具上下文。

    冻结数据类的嵌套保护是显式重建：列表等容器在构造时复制为元组/frozenset，
    之后再修改原容器不会影响已校验快照。记忆检索的许可模式与个性化开关共同
    决定是否允许读取个人记忆；课程范围为空表示没有任何课程授权；图片目录为
    None 表示本次运行没有图片观察能力（纯文字上下文必须仍可构造）。
    """

    user_id: UUID
    conversation_id: UUID
    run_id: UUID
    request_id: str
    personalization_enabled: bool
    memory_search_mode: ToolMemorySearchMode
    subject: str | None = None
    education_stage: str | None = None
    excluded_source_ids: tuple[UUID, ...] = ()
    excluded_ranges: tuple[MemoryExcludedRange, ...] = ()
    authorized_course_ids: frozenset[UUID] = frozenset()
    images: TrustedImageDirectory | None = None

    def __post_init__(self) -> None:
        _require_uuid(self.user_id, "user_id 必须是 UUID")
        _require_uuid(self.conversation_id, "conversation_id 必须是 UUID")
        _require_uuid(self.run_id, "run_id 必须是 UUID")
        _require_non_blank_string(self.request_id, "request_id 必须是非空且无首尾空白的字符串")
        if type(self.personalization_enabled) is not bool:
            raise ValueError("personalization_enabled 必须是布尔值")
        if type(self.memory_search_mode) is not str or self.memory_search_mode not in (
            "off",
            "auto",
            "force",
        ):
            raise ValueError("memory_search_mode 取值无效")
        for name in ("subject", "education_stage"):
            value = getattr(self, name)
            if value is not None:
                _require_non_blank_string(value, f"{name} 必须是非空字符串或 None")

        source_ids = self.excluded_source_ids
        if type(source_ids) is not tuple:
            raise ValueError("excluded_source_ids 必须是元组")
        if len(source_ids) > MAX_TRUSTED_EXCLUSION_ITEMS:
            raise ValueError("excluded_source_ids 超过上限")
        for item in source_ids:
            _require_uuid(item, "excluded_source_ids 只能包含 UUID")
        if len(set(source_ids)) != len(source_ids):
            raise ValueError("excluded_source_ids 不能重复")

        ranges = self.excluded_ranges
        if type(ranges) is not tuple:
            raise ValueError("excluded_ranges 必须是元组")
        if len(ranges) > MAX_TRUSTED_EXCLUSION_ITEMS:
            raise ValueError("excluded_ranges 超过上限")
        for item in ranges:
            if type(item) is not MemoryExcludedRange:
                raise ValueError("excluded_ranges 只能包含 MemoryExcludedRange")

        course_ids = self.authorized_course_ids
        if type(course_ids) is not frozenset:
            raise ValueError("authorized_course_ids 必须是 frozenset")
        for item in course_ids:
            _require_uuid(item, "authorized_course_ids 只能包含 UUID")

        if self.images is not None and type(self.images) is not TrustedImageDirectory:
            raise ValueError("images 必须是 TrustedImageDirectory 或 None")

        # 显式重建为不可变副本：原容器在构造后修改不得穿透快照。
        object.__setattr__(self, "excluded_source_ids", tuple(source_ids))
        object.__setattr__(self, "excluded_ranges", tuple(ranges))
        object.__setattr__(self, "authorized_course_ids", frozenset(course_ids))


# ---------------------------------------------------------------------------
# 证据与来源
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ToolSource:
    """一条工具结果的来源标识；version 为 None 表示旧数据没有版本号，不是“最新版”。"""

    kind: ToolSourceKind
    identifier: str
    source_type: str
    version: str | None = None

    def __post_init__(self) -> None:
        if type(self.kind) is not str or self.kind not in (
            "memory",
            "course",
            "image",
            "skill",
        ):
            raise ValueError("来源类别取值无效")
        _require_non_blank_string(self.identifier, "来源编号必须是非空字符串")
        _require_non_blank_string(self.source_type, "来源类型必须是非空字符串")
        if self.version is not None:
            _require_non_blank_string(self.version, "来源版本必须是非空字符串或 None")


@dataclass(frozen=True)
class ToolEvidence:
    """已登记的工具证据：正文以规范 JSON 字符串保存，读取时解析出新鲜副本。

    证据编号包含实例级随机标识，用于降低跨实例碰撞概率；它不是授权凭据，
    跨实例读取以“编号不存在”拒绝，不提供任何鉴权语义。
    """

    evidence_id: str
    tool_name: str
    sequence: int
    payload_json: str
    payload_bytes: int
    sources: tuple[ToolSource, ...]
    excerpt: str
    excerpt_complete: bool
    omitted_items: int

    def __post_init__(self) -> None:
        _require_non_blank_string(self.evidence_id, "证据编号必须是非空字符串")
        _require_non_blank_string(self.tool_name, "工具名必须是非空字符串")
        if type(self.sequence) is not int or self.sequence < 1:
            raise ValueError("证据序号必须是正整数")
        if type(self.payload_json) is not str:
            raise ValueError("证据正文必须是字符串")
        if (
            type(self.payload_bytes) is not int
            or self.payload_bytes < 0
            or len(self.payload_json.encode("utf-8")) != self.payload_bytes
        ):
            raise ValueError("证据字节数与正文不一致")
        if type(self.sources) is not tuple:
            raise ValueError("来源列表必须是元组")
        for source in self.sources:
            if type(source) is not ToolSource:
                raise ValueError("来源列表只能包含 ToolSource")
        if type(self.excerpt) is not str:
            raise ValueError("摘录必须是字符串")
        if type(self.excerpt_complete) is not bool:
            raise ValueError("摘录完整性标记必须是布尔值")
        if type(self.omitted_items) is not int or self.omitted_items < 0:
            raise ValueError("遗漏项数必须是非负整数")


@dataclass(frozen=True)
class ToolObservation:
    """一次工具调用的受控观察：状态、固定错误码与有界摘录。

    status 为 ok 时 code 必须为空；失败状态必须携带固定错误码。replayed=True
    表示本次调用没有转发新的物理执行，观察来自已经定局的同键结果。
    """

    status: ToolObservationStatus
    code: ToolErrorCode | None
    replayed: bool
    evidence_id: str | None
    excerpt: str | None
    excerpt_complete: bool
    omitted_items: int
    sources: tuple[ToolSource, ...]

    def __post_init__(self) -> None:
        if type(self.status) is not str or self.status not in (
            "ok",
            "error",
            "temporary_failure",
            "unavailable",
        ):
            raise ValueError("观察状态取值无效")
        if self.status == "ok":
            if self.code is not None:
                raise ValueError("成功观察不能携带错误码")
        else:
            if self.code is None or self.code not in TOOL_ERROR_CODES:
                raise ValueError("失败观察必须携带固定受控错误码")
        if type(self.replayed) is not bool:
            raise ValueError("replayed 必须是布尔值")
        if self.evidence_id is not None:
            _require_non_blank_string(self.evidence_id, "证据编号必须是非空字符串或 None")
        if self.excerpt is not None and (
            type(self.excerpt) is not str
            or len(self.excerpt) > MAX_TOOL_EXCERPT_CHARACTERS
        ):
            raise ValueError("摘录必须是 4000 字符以内的字符串或 None")
        if type(self.excerpt_complete) is not bool:
            raise ValueError("摘录完整性标记必须是布尔值")
        if type(self.omitted_items) is not int or self.omitted_items < 0:
            raise ValueError("遗漏项数必须是非负整数")
        if type(self.sources) is not tuple:
            raise ValueError("来源列表必须是元组")
        for source in self.sources:
            if type(source) is not ToolSource:
                raise ValueError("来源列表只能包含 ToolSource")


class ToolReadError(RuntimeError):
    """证据读取失败：编号不存在或不属于当前执行器实例。"""

    def __init__(self, message: str, *, code: ToolErrorCode) -> None:
        super().__init__(message)
        self.code = code


# ---------------------------------------------------------------------------
# 课程检索的受控请求与响应（依赖必须按授权范围过滤后才返回）
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class CourseSearchRequest:
    """交给课程依赖的只读请求；scope 是检索前必须遵守的授权范围。"""

    query: str
    limit: int
    course_id: UUID | None
    authorized_course_ids: frozenset[UUID]

    def __post_init__(self) -> None:
        # 与 QueryText 同口径：去空白仅用于判空，有效文本（含首尾空白与换行）原样保留。
        if type(self.query) is not str:
            raise ValueError("查询文本不能为空")
        _require_non_blank(self.query)
        if len(self.query) > MAX_TOOL_QUERY_CHARACTERS:
            raise ValueError("查询文本超过字符上限")
        if (
            type(self.limit) is not int
            or not MIN_TOOL_SEARCH_LIMIT <= self.limit <= MAX_TOOL_SEARCH_LIMIT
        ):
            raise ValueError("结果上限必须是 1..5 的整数")
        if self.course_id is not None:
            _require_uuid(self.course_id, "课程编号必须是 UUID 或 None")
        if type(self.authorized_course_ids) is not frozenset or not self.authorized_course_ids:
            raise ValueError("授权课程范围必须是非空 frozenset")
        for item in self.authorized_course_ids:
            _require_uuid(item, "授权课程范围只能包含 UUID")


@dataclass(frozen=True)
class CourseSearchItem:
    """课程依赖返回的一条只读片段。"""

    course_id: UUID
    chunk_id: str
    content: str
    source_type: str
    version: str | None = None

    def __post_init__(self) -> None:
        _require_uuid(self.course_id, "课程编号必须是 UUID")
        _require_non_blank_string(self.chunk_id, "片段编号必须是非空字符串")
        if type(self.content) is not str or not self.content.strip():
            raise ValueError("片段内容不能为空")
        _require_non_blank_string(self.source_type, "来源类型必须是非空字符串")
        if self.version is not None:
            _require_non_blank_string(self.version, "版本必须是非空字符串或 None")


@dataclass(frozen=True)
class CourseSearchResponse:
    """课程依赖返回的受控响应；执行器还会核对数量与范围。"""

    items: tuple[CourseSearchItem, ...]

    def __post_init__(self) -> None:
        if type(self.items) is not tuple:
            raise ValueError("课程结果必须是元组")
        if len(self.items) > MAX_TOOL_SEARCH_LIMIT:
            raise ValueError("课程结果超过条数上限")
        for item in self.items:
            if type(item) is not CourseSearchItem:
                raise ValueError("课程结果只能包含 CourseSearchItem")
