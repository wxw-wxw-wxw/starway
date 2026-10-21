"""
Go 后端与 Python Agent Runtime 的 v1 内部通信契约。

Go 通过 JSON 发送 AgentRuntimeRequest。
Python 通过 NDJSON 按行返回 AgentRuntimeEvent。

本模块只负责数据结构和边界校验，不负责：
- 内部接口鉴权；
- 数据库读取；
- Agent 工作流执行；
- 事件顺序校验；
- 错误内容脱敏。
"""

import json
import math
import re
from datetime import (
    datetime,
    timezone,
)
from typing import (
    Annotated,
    Any,
    Callable,
    Literal,
    TypeAlias,
)
from urllib.parse import urlsplit
from uuid import UUID

from pydantic import (
    AfterValidator,
    AwareDatetime,
    BaseModel,
    BeforeValidator,
    ConfigDict,
    Field,
    TypeAdapter,
    field_validator,
    model_serializer,
    model_validator,
)


# 1.4 在 1.3 之上增加澄清上下文：版本仍严格匹配，1.3 请求一律被拒，
# 不允许两端混跑。
#
# 1.5 在 1.4 之上增加双路径主线的三个维度与结果事实：启动时的显式新旧选择
# execution_selection、回答表达偏好 answer_mode、通用继续上下文
# continuation_context，以及 step 轻量步骤事件与主结果载荷 main_result。
# 版本仍严格匹配：1.4 与混版请求一律被拒，不静默降级。
AGENT_RUNTIME_CONTRACT_VERSION = "1.5"

MAX_AGENT_REQUEST_ID_LENGTH = 100

MAX_MAIN_QUESTION_LENGTH = 20_000

MAX_SIDE_QUESTION_LENGTH = 5_000

MAX_DELTA_BYTES = 8 * 1024

MAX_MAIN_ANSWER_LENGTH = 100_000

MAX_SIDE_ANSWER_LENGTH = 20_000

MAX_SAFE_ERROR_MESSAGE_LENGTH = 2_000

# 复习模式结构化输出的大小上限，与 Go 侧 MaxReviewOutput* 逐项一致。
MAX_REVIEW_OUTPUT_QUESTION_LENGTH = 5_000

MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH = 10_000

MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH = 10_000

MAX_REVIEW_OUTPUT_REASON_LENGTH = 2_000

# 图片描述符与结构化视觉分析的边界，与 Go 侧 MaxRuntime* / MaxVision*
# 逐项一致：两端必须对同一份载荷得出相同结论。
MAX_RUNTIME_IMAGES = 3

MAX_RUNTIME_IMAGE_SIZE_BYTES = 10 * 1024 * 1024

MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES = 20 * 1024 * 1024

MAX_RUNTIME_IMAGE_DIMENSION = 4096

MAX_RUNTIME_IMAGE_PIXELS = 16_000_000

MAX_RUNTIME_IMAGE_FETCH_URL_LENGTH = 4096

MAX_VISION_ANALYSIS_BYTES = 64 * 1024

MAX_VISION_COMBINED_PROBLEM_TEXT_LENGTH = 20_000

MAX_VISION_TRANSCRIBED_TEXT_LENGTH = 20_000

MAX_VISION_OBSERVATIONS_PER_IMAGE = 64

MAX_VISION_QUALITY_ISSUES_PER_IMAGE = 16

MAX_VISION_CROSS_IMAGE_NOTES = 32

MAX_VISION_UNCERTAINTIES = 32

MAX_VISION_ITEM_TEXT_LENGTH = 2_000

MAX_VISION_CLARIFICATION_QUESTION_LENGTH = 1_000

MAX_VISION_REUPLOAD_REASON_LENGTH = 1_000

# 学生回答澄清问题的最大字符数，与 Go 端 MaxClarificationAnswerLength 一致。
MAX_CLARIFICATION_ANSWER_LENGTH = 2_000

# 视觉来源三个版本字段（模型名、提示词版本、持久化结构版本）的
# 最大字符数，与 Go 端同名常量逐项一致。
MAX_VISION_SOURCE_VERSION_LENGTH = 100

# 通用补问（非图片专用澄清）与轻量步骤的边界，与 Go 端同名常量逐项一致。
MAX_MAIN_CLARIFICATION_QUESTION_LENGTH = 2_000

MAX_MAIN_CLARIFICATION_MISSING_ITEMS = 8

MAX_MAIN_CLARIFICATION_MISSING_ITEM_LENGTH = 1_000

MAX_RUN_STEP_EVIDENCE_REFS = 32

MAX_RUN_STEP_EVIDENCE_REF_LENGTH = 64

MAX_CONTINUATION_REQUIRED_MESSAGE_IDS = 32

# 单帧 NDJSON 的真实 UTF-8 字节上限：与 Go 端 AgentRuntimeConfig.MaxEventBytes
# 的默认值（512 KiB）逐项一致。字符上限不等于字节上限——中文、多字节字符、
# 需要转义的字符与元数据封装开销都会让同一份合法正文的实际字节数更大。
MAX_MAIN_RESULT_FRAME_BYTES = 512 * 1024


AgentRunMode: TypeAlias = Literal[
    "main",
    "side",
    "review_generate",
    "review_evaluate",
]

AgentReviewDifficulty: TypeAlias = Literal[
    "basic",
    "medium",
    "advanced",
]

AgentReviewResult: TypeAlias = Literal[
    "passed",
    "partial",
    "failed",
]

AgentMemorySearchMode: TypeAlias = Literal[
    "off",
    "auto",
    "force",
]

AgentUserRole: TypeAlias = Literal[
    "student",
    "teacher",
]

AgentSubject: TypeAlias = Literal[
    "math",
    "physics",
]

AgentEducationStage: TypeAlias = Literal[
    "primary",
    "middle",
    "high",
]

AgentLocale: TypeAlias = Literal[
    "zh-CN",
]

AgentProgressStage: TypeAlias = Literal[
    "loading_context",
    "planning",
    "retrieving_knowledge",
    "modeling_problem",
    "calculating",
    "generating_answer",
    "verifying_answer",
    "revising_answer",
    "rendering_answer",
    # 只允许出现在确实携带图片的主线运行里。
    "analyzing_images",
]

AgentVisionStatus: TypeAlias = Literal[
    "sufficient",
    "needs_clarification",
    "needs_reupload",
]

AgentVisionEvidenceSource: TypeAlias = Literal[
    "explicit_text",
    "explicit_marker",
    "visual_layout",
]

AgentVisionQualityIssue: TypeAlias = Literal[
    "blur",
    "cropped",
    "occluded",
    "glare",
    "rotated",
    "low_contrast",
    "incomplete_page",
    "other",
]

AgentRuntimeImageMimeType: TypeAlias = Literal[
    "image/jpeg",
    "image/png",
    "image/webp",
]

# 启动时固定的新旧执行选择：缺省即 legacy，不允许凭 answer_mode 或 deep
# 暗中启用新引擎。
AgentExecutionSelection: TypeAlias = Literal[
    "legacy",
    "dual_path",
]

# 回答表达偏好：与业务 mode 和预算的 main/side 是三个互不顶替的维度。
AgentAnswerMode: TypeAlias = Literal[
    "auto",
    "concise",
    "deep",
]

# 新主线一次运行真实发布的结果类别。
AgentRunResultKind: TypeAlias = Literal[
    "answer",
    "clarification",
]

# 正式答案的核查强度。
AgentCheckStrength: TypeAlias = Literal[
    "structure",
    "deterministic",
    "semantic",
]

# 一次运行的固定终止原因。
AgentTerminationReason: TypeAlias = Literal[
    "answer_released",
    "clarification_released",
    "budget_exhausted",
    "deadline_reached",
    "upstream_failure",
    "cancelled",
    "run_closed",
]

# 实际执行路径字面量：由真实结果产生，请求不得宣称。
AgentExecutionPath: TypeAlias = Literal[
    "simple_workflow",
    "agent",
]

# 轻量步骤的受控角色／阶段／动作／状态，与 model.AgentRunStep* 及
# agent/dual_path/types.py 的 ProgressRole／ProgressStage 一字不差。
AgentRunStepRole: TypeAlias = Literal[
    "classifier",
    "simple_generator",
    "solver",
    "checker",
    "system",
]

AgentRunStepStage: TypeAlias = Literal[
    "classifying",
    "retrieving",
    "observing_image",
    "calculating",
    "generating_candidate",
    "checking",
    "revising",
]

AgentRunStepAction: TypeAlias = Literal[
    "call_tool",
    "update_state",
    "submit_candidate",
    "request_clarification",
    "submit_verification",
]

AgentRunStepStatus: TypeAlias = Literal[
    "started",
    "succeeded",
    "failed",
    "skipped",
]

_EVIDENCE_REF_PATTERN = r"^[A-Za-z0-9._:-]+$"


class AgentRuntimeContractModel(BaseModel):
    """
    所有内部 Runtime 契约模型的共同基类。

    extra="forbid"：
        拒绝协议中没有声明的字段，避免双方版本不一致时
        静默忽略重要数据。

    frozen=True：
        模型创建后不可修改，防止请求或事件在处理过程中
        被意外改写。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
    )


class RequestScopedContract(
    AgentRuntimeContractModel
):
    """
    带逻辑请求编号的内部契约模型。
    """

    request_id: str = Field(
        min_length=1,
        max_length=MAX_AGENT_REQUEST_ID_LENGTH,
    )

    @field_validator("request_id")
    @classmethod
    def validate_request_id(
        cls,
        value: str,
    ) -> str:
        """
        请求编号必须已经由 Go 完成清理。

        不在 Python 中静默删除首尾空白，
        避免两个服务对同一编号产生不同理解。
        """
        if value != value.strip():
            raise ValueError(
                "request_id 不能包含首尾空白"
            )

        return value


class AgentRuntimeUser(
    AgentRuntimeContractModel
):
    """
    当前发起 Agent 请求的用户。
    """

    id: UUID

    role: AgentUserRole


class AgentRuntimeConversation(
    AgentRuntimeContractModel
):
    """
    本次 Agent 运行所属的会话。
    """

    id: UUID

    subject: AgentSubject

    education_stage: AgentEducationStage


class AgentRuntimeMessage(
    AgentRuntimeContractModel
):
    """
    触发本次 Agent 运行的用户消息。
    """

    id: UUID

    sequence_number: int = Field(
        ge=1,
    )

    content: str = Field(
        min_length=1,
        max_length=MAX_MAIN_QUESTION_LENGTH,
    )

    @field_validator("content")
    @classmethod
    def validate_content(
        cls,
        value: str,
    ) -> str:
        """
        拒绝只包含空白字符的问题。

        不修改原始内容，保证跨服务传递的文本保持不变。
        """
        if not value.strip():
            raise ValueError(
                "message.content 不能为空"
            )

        return value


class AgentRuntimeContextPolicy(
    AgentRuntimeContractModel
):
    """
    Python 读取会话上下文时必须遵守的边界。

    G6 阶段尚未启用完整记忆系统，
    因此 memory_enabled 只能为 false。
    """

    before_sequence: int = Field(
        ge=1,
    )

    history_turn_limit: int = Field(
        ge=1,
        le=10,
    )

    memory_enabled: Literal[False]


_LOWER_HEX_DIGITS = "0123456789abcdef"


def _is_canonical_uuid_text(
    value: object,
) -> bool:
    """
    判断输入是否已经是规范小写 UUID 文本。

    不接受 URN、花括号、无连字符或大写形式：图片编号必须
    逐字节比较，不能让大小写差异形成重复绕过。
    """
    if not isinstance(value, str) or len(value) != 36:
        return False

    if (
        value[8] != "-"
        or value[13] != "-"
        or value[18] != "-"
        or value[23] != "-"
    ):
        return False

    compact = (
        value[:8]
        + value[9:13]
        + value[14:18]
        + value[19:23]
        + value[24:]
    )

    return all(
        character in _LOWER_HEX_DIGITS
        for character in compact
    )


def _require_canonical_uuid_text(
    value: object,
) -> str:
    """
    规范文本守卫。

    在 Pydantic 做任何规范化之前就拒绝非规范输入，
    不能先接受 URN 或大写再悄悄改写图片编号。
    """
    if not _is_canonical_uuid_text(value):
        raise ValueError(
            "编号必须是 36 位规范小写 UUID 文本"
        )

    return value  # type: ignore[return-value]


def _require_lower_hex_digest(
    value: str,
) -> str:
    """摘要必须是恰好 64 位小写十六进制文本。"""
    if len(value) != 64 or any(
        character not in _LOWER_HEX_DIGITS
        for character in value
    ):
        raise ValueError(
            "sha256 必须是 64 位小写十六进制文本"
        )

    return value


def _require_internal_fetch_url(
    value: str,
) -> str:
    """
    校验短期内部读取地址的形状，不发起任何网络访问。

    只检查协议、主机、用户信息和 fragment，允许签名 query，
    也不要求地址可达；Python 不会下载或跟随这个地址。
    """
    if (
        not value
        or len(value.encode("utf-8"))
        > MAX_RUNTIME_IMAGE_FETCH_URL_LENGTH
    ):
        raise ValueError(
            "fetch_url 长度非法"
        )

    for character in value:
        if (
            character.isspace()
            or character < " "
            or character == "\x7f"
        ):
            raise ValueError(
                "fetch_url 不能包含空白或控制字符"
            )

    if "#" in value:
        raise ValueError(
            "fetch_url 不能包含 fragment"
        )

    parts = urlsplit(value)

    if parts.scheme not in ("http", "https"):
        raise ValueError(
            "fetch_url 必须是绝对 http/https 地址"
        )

    if not parts.netloc:
        raise ValueError(
            "fetch_url 必须包含主机"
        )

    if "@" in parts.netloc:
        raise ValueError(
            "fetch_url 不能包含用户信息"
        )

    return value


def _require_finite_number(
    value: float,
) -> float:
    """拒绝 NaN 与正负无穷，避免两端对同一数值得出不同结论。"""
    if not math.isfinite(value):
        raise ValueError(
            "数值必须是有限值"
        )

    return value


def _require_non_blank_vision_text(
    value: str,
) -> str:
    """结构化文本不得为纯空白，也不修改原文。"""
    if not value.strip():
        raise ValueError(
            "文本不能为空或只包含空白字符"
        )

    return value


def _require_optional_vision_text(
    value: str,
) -> str:
    """可以为空，但不能是非空的纯空白文本。"""
    if value != "" and not value.strip():
        raise ValueError(
            "文本不能只包含空白字符"
        )

    return value


def _require_vision_source_version(
    value: str,
) -> str:
    """
    来源版本字段必须是已规范化的短标识符。

    与 Go 端同一口径：等于自身 strip() 的结果，因此带首尾空白
    或纯空白的取值一律拒绝，序列化只使用规范化取值。这里不静默
    TrimSpace：两个服务必须对同一个取值产生同一种理解。
    """
    if value != value.strip():
        raise ValueError(
            "视觉来源版本字段不能包含首尾空白"
        )

    return value


def _require_ordered_image_identities(
    images: tuple[Any, ...],
) -> None:
    """
    校验有序图片列表的编号、ordinal、重复与数量。

    只比较编号文本本身，不做任何排序或去重：
    换序、跳号或大小写差异都必须被拒绝。
    """
    if len(images) > MAX_RUNTIME_IMAGES:
        raise ValueError(
            f"图片数量不能超过 {MAX_RUNTIME_IMAGES} 张"
        )

    seen: set[str] = set()

    for position, image in enumerate(images, start=1):
        if image.id in seen:
            raise ValueError(
                "图片编号不能重复"
            )

        seen.add(image.id)

        if image.ordinal != position:
            raise ValueError(
                "图片 ordinal 必须等于它在数组中的位置"
            )


def _require_known_image_references(
    image_ids: tuple[str, ...],
    known: set[str],
) -> None:
    """跨图说明与不确定项只能引用本次分析里已有的图片编号。"""
    if len(set(image_ids)) != len(image_ids):
        raise ValueError(
            "引用的图片编号不能重复"
        )

    for image_id in image_ids:
        if image_id not in known:
            raise ValueError(
                "引用的图片编号必须来自本次分析图片"
            )


def _drop_none_values(
    payload: dict[str, Any],
) -> dict[str, Any]:
    """
    序列化时省略空值字段。

    三状态禁止的字段在 Python 中必须是 None：序列化时省略，而不是
    输出 null 或空字符串。Go 侧用 omitempty 得到相同结果。
    """
    return {
        key: value
        for key, value in payload.items()
        if value is not None
    }


CanonicalUUIDText: TypeAlias = Annotated[
    str,
    BeforeValidator(_require_canonical_uuid_text),
]

VisionItemText: TypeAlias = Annotated[
    str,
    Field(
        min_length=1,
        max_length=MAX_VISION_ITEM_TEXT_LENGTH,
    ),
    AfterValidator(_require_non_blank_vision_text),
]

VisionSourceVersion: TypeAlias = Annotated[
    str,
    Field(
        min_length=1,
        max_length=MAX_VISION_SOURCE_VERSION_LENGTH,
    ),
    AfterValidator(_require_vision_source_version),
]

VisionProblemText: TypeAlias = Annotated[
    str,
    Field(
        min_length=1,
        max_length=(
            MAX_VISION_COMBINED_PROBLEM_TEXT_LENGTH
        ),
    ),
    AfterValidator(_require_non_blank_vision_text),
]

VisionQuestionText: TypeAlias = Annotated[
    str,
    Field(
        min_length=1,
        max_length=(
            MAX_VISION_CLARIFICATION_QUESTION_LENGTH
        ),
    ),
    AfterValidator(_require_non_blank_vision_text),
]

VisionReasonText: TypeAlias = Annotated[
    str,
    Field(
        min_length=1,
        max_length=MAX_VISION_REUPLOAD_REASON_LENGTH,
    ),
    AfterValidator(_require_non_blank_vision_text),
]

VisionTranscribedText: TypeAlias = Annotated[
    str,
    Field(
        max_length=MAX_VISION_TRANSCRIBED_TEXT_LENGTH,
    ),
    AfterValidator(_require_optional_vision_text),
]

VisionConfidence: TypeAlias = Annotated[
    float,
    Field(ge=0, le=1),
    AfterValidator(_require_finite_number),
]


class AgentRuntimeImage(
    AgentRuntimeContractModel
):
    """
    主线 Runtime 请求携带的一张图片的内部描述符。

    描述符只描述 Go 已经落库的图片：Python 不下载、不跟随
    fetch_url，也不做任何对象存储访问；地址与摘要都只作为
    协议字段被校验和比较。

    hide_input_in_errors：
        地址和摘要是本协议里最敏感的值。关闭 pydantic 的
        input_value 回显，避免非法取值被原样带进异常文本和
        日志（与 core/runtime_config.py 的视觉来源校验一致）。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    id: CanonicalUUIDText

    ordinal: int = Field(
        ge=1,
        le=MAX_RUNTIME_IMAGES,
    )

    mime_type: AgentRuntimeImageMimeType

    size_bytes: int = Field(
        ge=1,
        le=MAX_RUNTIME_IMAGE_SIZE_BYTES,
    )

    width: int = Field(
        ge=1,
        le=MAX_RUNTIME_IMAGE_DIMENSION,
    )

    height: int = Field(
        ge=1,
        le=MAX_RUNTIME_IMAGE_DIMENSION,
    )

    sha256: str = Field(
        min_length=64,
        max_length=64,
    )

    fetch_url: str = Field(
        min_length=1,
    )

    expires_at: AwareDatetime

    @field_validator("sha256")
    @classmethod
    def validate_sha256(
        cls,
        value: str,
    ) -> str:
        return _require_lower_hex_digest(value)

    @field_validator("fetch_url")
    @classmethod
    def validate_fetch_url(
        cls,
        value: str,
    ) -> str:
        return _require_internal_fetch_url(value)

    @model_validator(mode="after")
    def validate_image_bounds(
        self,
    ) -> "AgentRuntimeImage":
        """校验像素总量与到期时间。"""
        if (
            self.width * self.height
            > MAX_RUNTIME_IMAGE_PIXELS
        ):
            raise ValueError(
                "图片像素总量超过上限"
            )

        if self.expires_at <= datetime.now(
            timezone.utc
        ):
            raise ValueError(
                "expires_at 必须严格晚于当前时间"
            )

        return self


class AgentRuntimeRequest(
    RequestScopedContract
):
    """
    Go 发给 Python Runtime 的完整运行请求。

    message 与 context_policy 只在 main/side 模式出现；
    review_generate 与 review_evaluate 只传复习会话和题目编号，
    题目正文由 Python 按编号从只读数据库加载。

    hide_input_in_errors：
        pydantic 只用最外层模型的配置渲染 input_value，嵌套
        模型自己的开关不会生效。请求里携带带签名的图片地址，
        因此必须在请求这一层关闭回显，否则非法地址和摘要会被
        原样写进异常文本。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    contract_version: Literal["1.5"]

    run_id: UUID

    mode: AgentRunMode

    memory_search_mode: AgentMemorySearchMode = "off"

    user: AgentRuntimeUser

    conversation: AgentRuntimeConversation

    message: AgentRuntimeMessage | None = None

    context_policy: AgentRuntimeContextPolicy | None = None

    anchor_message_id: UUID | None

    side_thread_id: UUID | None = None

    review_session_id: UUID | None = None

    review_item_id: UUID | None = None

    locale: AgentLocale

    deadline_at: AwareDatetime

    images: tuple[AgentRuntimeImage, ...] = ()

    # 只在带图主线重试时出现：没有候选时字段完全不出现，
    # 纯文字请求的字节与升级前逐字节一致。
    #
    # 用前向引用：候选内嵌结构化视觉分析，而分析模型定义在请求之后。
    # 模块底部会用 model_rebuild() 把这个引用解析掉。
    reusable_vision_analysis: (
        "AgentRuntimeReusableVisionAnalysis | None"
    ) = None

    # 只在回答图片澄清、继续同一条主线时出现：没有澄清上下文时
    # 字段完全不出现，普通请求的字节除版本字面量外与升级前一致。
    #
    # 同样用前向引用，模块底部用 model_rebuild() 解析。
    clarification_context: (
        "AgentRuntimeClarificationContext | None"
    ) = None

    # 启动时固定的新旧执行选择：缺省 legacy，字段完全不出现，保证旧主线/
    # 旁路/复习请求的黄金字节只随版本字面量变化。
    execution_selection: AgentExecutionSelection = "legacy"

    # 主线的回答表达偏好：缺省 auto，字段完全不出现。
    answer_mode: AgentAnswerMode = "auto"

    # 通用补问继续主线的隐藏上下文，与图片专用的 clarification_context
    # 分开命名与校验；没有它时字段完全不出现。
    #
    # 同样用前向引用，模块底部用 model_rebuild() 解析。
    continuation_context: (
        "AgentRuntimeContinuationContext | None"
    ) = None

    @model_validator(mode="after")
    def validate_mode_constraints(
        self,
    ) -> "AgentRuntimeRequest":
        """
        校验四种运行模式的字段组合。

        复习模式既不接受 message 与 context_policy，
        也不接受旁路线程和锚点：学生答案和评分规则都由
        只读数据库提供，请求里能伪造的字段一律不存在。
        """
        # 澄清上下文先于图片校验：它首先是模式级事实，
        # 旁路与复习模式应当得到"只允许主线"的精确错误，
        # 而不是先被图片规则拦下。
        self._validate_clarification_context()
        self._validate_images()
        self._validate_reusable_vision_analysis()
        self._validate_selection()

        if self.mode == "main":
            return self._validate_main_mode()

        if self.mode == "side":
            return self._validate_side_mode()

        return self._validate_review_mode()

    def _validate_selection(self) -> None:
        """
        校验新旧选择、回答模式与通用继续的三维交叉关系。

        三个维度互不顶替：业务模式（main/side/review_*）、回答模式
        （auto/concise/deep）、启动新旧选择（legacy/dual_path）。
        只有主线使用后两者；旁路与复习一律 legacy + auto，出现显式
        新选择或非默认回答模式一律拒绝。
        """
        if self.mode != "main":
            if self.execution_selection != "legacy":
                raise ValueError(
                    "只有主线可以选择 dual_path"
                )

            if self.answer_mode != "auto":
                raise ValueError(
                    "只有主线可以设置 answer_mode"
                )

        context = self.continuation_context

        if context is None:
            return

        # 通用继续只属于明确选择双路径的主线运行。
        if self.mode != "main" or self.execution_selection != "dual_path":
            raise ValueError(
                "通用继续上下文只允许用于选择 dual_path 的主线请求"
            )

        # 与图片专用的澄清继续、复用候选互斥：都能带原题，同时出现会
        # 让"这次运行的来源"含糊，必须拒绝而不是静默任选其一。
        if self.clarification_context is not None:
            raise ValueError(
                "通用继续上下文不能与图片澄清上下文同时出现"
            )

        if self.reusable_vision_analysis is not None:
            raise ValueError(
                "通用继续上下文不能与复用视觉候选同时出现"
            )

        # 请求正文与来源镜像不得矛盾：学生这次的回答就是这条请求的正文。
        if (
            self.message is not None
            and self.message.content.strip()
            and self.message.content != context.answer_content
        ):
            raise ValueError(
                "通用继续的回答正文必须与来源镜像逐字一致"
            )

    @model_serializer(mode="wrap")
    def serialize_request(
        self,
        handler: Callable[[Any], dict[str, Any]],
    ) -> dict[str, Any]:
        """
        纯文字请求不写出空的 images 字段。

        没有图片时多出一个空数组会让读者以为请求携带了图片，
        也会让升级前的黄金请求字节失效；Go 侧用 omitempty
        达到同样效果。
        """
        payload = handler(self)

        if not payload.get("images"):
            payload.pop("images", None)

        # 没有候选时完全省略：写出 null 会让读者以为请求携带了
        # 一份“空的复用分析”，也会让纯文字请求的黄金字节失效。
        if payload.get("reusable_vision_analysis") is None:
            payload.pop("reusable_vision_analysis", None)

        # 没有澄清上下文时同样完全省略：写出 null 会让读者以为
        # 这是一次澄清继续，也会让普通请求的黄金字节失效。
        if payload.get("clarification_context") is None:
            payload.pop("clarification_context", None)

        # 缺省的新旧选择就是 legacy：省略它，旧主线/旁路/复习请求的黄金
        # 字节只随版本字面量变化；显式 legacy 也会被规范化掉。
        if payload.get("execution_selection") == "legacy":
            payload.pop("execution_selection", None)

        # 缺省的 answer_mode 就是 auto：同样省略。
        if payload.get("answer_mode") == "auto":
            payload.pop("answer_mode", None)

        # 没有通用继续上下文时完全省略。
        if payload.get("continuation_context") is None:
            payload.pop("continuation_context", None)

        return payload

    def _validate_clarification_context(self) -> None:
        """
        校验图片澄清上下文。

        澄清上下文只能用于确实携带图片的主线运行：无图主线、旁路与
        两种复习模式携带它一律拒绝。消息正文必须与回答逐字一致，
        否则"继续运行"会带着一段与学生实际回答不同的正文进入规划；
        来源分析还必须与本次请求的图片编号、ordinal 和顺序逐项一致，
        否则澄清会绕过"原分析属于这批图片"的前提。
        """
        context = self.clarification_context

        if context is None:
            return

        if self.mode != "main" or not self.images:
            raise ValueError(
                "澄清上下文只允许用于携带图片的主线请求"
            )

        if (
            self.message is None
            or self.message.content
            != context.answer_content
        ):
            raise ValueError(
                "消息正文必须与澄清回答逐字一致"
            )

        _require_analysis_matches_request(
            context.source_vision_analysis.analysis,
            self.images,
        )

    def _validate_reusable_vision_analysis(self) -> None:
        """
        校验可复用视觉分析候选。

        候选只能用于确实携带图片的主线运行：无图主线、旁路与
        两种复习模式携带候选一律拒绝。候选内部的分析结果还必须
        与本次请求的图片编号、ordinal 和顺序逐项一致，否则复用会
        绕过“分析属于这批图片”的前提。
        """
        candidate = self.reusable_vision_analysis

        if candidate is None:
            return

        if self.mode != "main" or not self.images:
            raise ValueError(
                "复用候选只允许用于携带图片的主线请求"
            )

        _require_analysis_matches_request(
            candidate.analysis,
            self.images,
        )

    def _validate_images(self) -> None:
        """
        校验图片描述符列表，并限制只有主线可以携带图片。

        列表本身的编号、ordinal 与总量先校验，再按模式判断：
        旁路与复习模式一律拒绝任何图片。
        """
        _require_ordered_image_identities(self.images)

        total = 0

        for image in self.images:
            total += image.size_bytes

            if total > MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES:
                raise ValueError(
                    "图片总大小超过上限"
                )

        if self.mode != "main" and self.images:
            raise ValueError(
                "只有主线请求可以携带图片描述符"
            )

    def _reject_review_identifiers(self) -> None:
        """
        主线与旁路不接受复习会话和题目编号。
        """
        if (
            self.review_session_id is not None
            or self.review_item_id is not None
        ):
            raise ValueError(
                "main/side 模式不能提供复习会话或题目编号"
            )

    def _validate_main_mode(
        self,
    ) -> "AgentRuntimeRequest":
        """
        校验主回答模式：必须带消息与上下文策略。
        """
        self._require_message_and_context_policy()
        self._reject_review_identifiers()

        if (
            self.anchor_message_id is not None
            or self.side_thread_id is not None
        ):
            raise ValueError(
                "main 模式不能提供旁路线程或锚点"
            )

        return self

    def _validate_side_mode(
        self,
    ) -> "AgentRuntimeRequest":
        """
        校验旁路模式：必须带消息、上下文策略、线程和锚点。
        """
        self._require_message_and_context_policy()
        self._reject_review_identifiers()

        if (
            self.anchor_message_id is None
            or self.side_thread_id is None
        ):
            raise ValueError(
                "side 模式必须同时提供旁路线程和锚点"
            )

        if (
            len(self.message.content)
            > MAX_SIDE_QUESTION_LENGTH
        ):
            raise ValueError(
                "side 模式问题不能超过 "
                f"{MAX_SIDE_QUESTION_LENGTH} 个字符"
            )

        if (
            self.context_policy.history_turn_limit
            > 3
        ):
            raise ValueError(
                "side 模式最多读取 3 个历史轮次"
            )

        return self

    def _validate_review_mode(
        self,
    ) -> "AgentRuntimeRequest":
        """
        校验复习模式：只带复习会话与题目编号。
        """
        if (
            self.message is not None
            or self.context_policy is not None
        ):
            raise ValueError(
                "review 模式不能提供 message 或 "
                "context_policy"
            )

        if (
            self.anchor_message_id is not None
            or self.side_thread_id is not None
        ):
            raise ValueError(
                "review 模式不能提供旁路线程或锚点"
            )

        if (
            self.review_session_id is None
            or self.review_item_id is None
        ):
            raise ValueError(
                "review 模式必须提供复习会话和题目编号"
            )

        return self

    def _require_message_and_context_policy(
        self,
    ) -> None:
        """
        主线与旁路必须同时提供消息和上下文策略。
        """
        if (
            self.message is None
            or self.context_policy is None
        ):
            raise ValueError(
                "main/side 模式必须提供 message 与 "
                "context_policy"
            )


class AgentRuntimeProgressEvent(
    RequestScopedContract
):
    """
    安全的高层执行进度。

    stage 只能取白名单值，不能携带模型隐藏推理、
    原始工具参数或第三方响应。
    """

    type: Literal["progress"]

    stage: AgentProgressStage


class AgentRuntimeDeltaEvent(
    RequestScopedContract
):
    """
    Agent 新生成的回答文本片段。
    """

    type: Literal["delta"]

    content: str = Field(
        min_length=1,
    )

    @field_validator("content")
    @classmethod
    def validate_content_size(
        cls,
        value: str,
    ) -> str:
        """
        按 UTF-8 字节数限制单个文本片段。

        这里允许纯空格或换行片段，因为它们可能是
        完整 Markdown 回答中的必要格式。
        """
        if (
            len(value.encode("utf-8"))
            > MAX_DELTA_BYTES
        ):
            raise ValueError(
                "delta.content 超过 "
                f"{MAX_DELTA_BYTES} 字节"
            )

        return value


class AgentRuntimeNoticeEvent(
    RequestScopedContract
):
    """Runtime 发给 Go 的非终态安全提示信号。

    事件只传递固定代码，不允许包含相似度、检测理由或原文。
    Go 根据持久化 Pin 状态决定是否向用户展示提示。
    """

    type: Literal["notice"]

    code: Literal["pin_drift", "pin_related"]


def _reject_blank_output_text(
    value: str,
    field_name: str,
) -> str:
    """
    拒绝只包含空白字符的隐藏输出文本。

    Go 侧同样不接受纯空白，两侧必须给出一致结论。
    """
    if not value.strip():
        raise ValueError(
            f"{field_name} 不能为空"
        )

    return value


class AgentRuntimeReviewGenerationOutput(
    AgentRuntimeContractModel
):
    """
    review_generate 的隐藏出题结构。

    题目、参考答案和评分规则都不对外公开：
    Go 校验后写入复习题目的隐藏字段，
    只有公开题面会进入面向学生的响应。
    """

    question: str = Field(
        min_length=1,
        max_length=MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
    )

    standard_answer: str = Field(
        min_length=1,
        max_length=(
            MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH
        ),
    )

    grading_rules: dict[str, Any]

    difficulty: AgentReviewDifficulty

    @field_validator("question", "standard_answer")
    @classmethod
    def validate_output_text(
        cls,
        value: str,
    ) -> str:
        """
        题目与参考答案不能只包含空白。
        """
        return _reject_blank_output_text(
            value,
            "review 输出文本",
        )


class AgentRuntimeReviewEvaluationOutput(
    AgentRuntimeContractModel
):
    """
    review_evaluate 的隐藏评价结构。

    feedback 是面向学生的公开反馈，
    reason 是模型的内部理由，只入库、不对外返回。
    """

    result: AgentReviewResult

    confidence: float = Field(
        ge=0,
        le=1,
    )

    feedback: str = Field(
        min_length=1,
        max_length=MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
    )

    reason: str = Field(
        max_length=MAX_REVIEW_OUTPUT_REASON_LENGTH,
    )

    @field_validator("feedback")
    @classmethod
    def validate_feedback(
        cls,
        value: str,
    ) -> str:
        """
        公开反馈不能只包含空白。
        """
        return _reject_blank_output_text(
            value,
            "feedback",
        )


class AgentRuntimeMainResultOutput(
    AgentRuntimeContractModel
):
    """
    双路径新主线一次运行真实完成时的结果载荷。

    它是独立类型，不复用复习模式的 RuntimeStructuredCompletion 或
    review 的 completed.output 判别联合：正式答案与通用补问按
    result_kind 分开，技术失败走 error 事件，绝不伪装成补问或成功答案。
    所有可选字段用 None 表达"未知/未适用"，绝不用零值冒充已知。

    字段逐项对齐已提交的 model.AgentRunCompletion 与 FinalizeMainRunInput：
    这里只保留与校验镜像，不伪造未产生的事实，也不重新指定来源运行。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    run_id: CanonicalUUIDText

    result_kind: AgentRunResultKind

    answer_mode: AgentAnswerMode

    execution_path: AgentExecutionPath

    upgraded_from_simple: bool = Field(strict=True)

    candidate_generation: int | None = Field(
        default=None,
        ge=1,
        strict=True,
    )

    candidate_id: CanonicalUUIDText | None = None

    check_strength: AgentCheckStrength | None = None

    termination_reason: AgentTerminationReason

    body: str = Field(
        min_length=1,
        max_length=MAX_MAIN_ANSWER_LENGTH,
    )

    missing_information: tuple[
        str,
        ...,
    ] = Field(
        default=(),
        max_length=(
            MAX_MAIN_CLARIFICATION_MISSING_ITEMS
        ),
    )

    source_run_id: CanonicalUUIDText | None = None

    solver_turns_started: int | None = Field(
        default=None,
        ge=0,
        strict=True,
    )

    model_requests_started: int | None = Field(
        default=None,
        ge=0,
        strict=True,
    )

    tool_calls_started: int | None = Field(
        default=None,
        ge=0,
        strict=True,
    )

    verification_turns_started: int | None = Field(
        default=None,
        ge=0,
        strict=True,
    )

    revision_count: int | None = Field(
        default=None,
        ge=0,
        strict=True,
    )

    charged_tokens: int | None = Field(
        default=None,
        ge=0,
        strict=True,
    )

    usage_estimated: bool | None = Field(
        default=None,
        strict=True,
    )

    config_version: VisionSourceVersion | None = None

    prompt_version: VisionSourceVersion | None = None

    schema_version: VisionSourceVersion | None = None

    protocol_version: Literal["1.5"]

    @model_serializer(mode="wrap")
    def serialize_main_result(
        self,
        handler: Callable[[Any], dict[str, Any]],
    ) -> dict[str, Any]:
        """省略空值字段：与 Go 侧 omitempty 得到相同结果。"""
        return _drop_none_values(handler(self))

    @model_validator(mode="after")
    def validate_result_matrix(
        self,
    ) -> "AgentRuntimeMainResultOutput":
        """冻结"正式答案"与"通用补问"两类的必填与禁止字段。"""
        # 公共组合规则先于类别分支：补问不得成为绕过答案分支公共约束的入口。
        self._validate_common_combinations()

        if self.result_kind == "answer":
            self._validate_answer_kind()
        else:
            self._validate_clarification_kind()

        return self

    def _validate_common_combinations(self) -> None:
        """路径、回答模式、升级标记与候选身份的公共组合规则（与类别无关）。"""
        if self.execution_path == "simple_workflow":
            # 简化路径只承载 auto/concise，也绝不升级、不产生候选代次。
            if self.answer_mode == "deep":
                raise ValueError(
                    "简化路径不适用 deep 回答模式"
                )

            if self.upgraded_from_simple:
                raise ValueError(
                    "简化路径不得声称升级"
                )

            if (
                self.candidate_generation is not None
                or self.candidate_id is not None
            ):
                raise ValueError(
                    "简化路径不适用候选身份"
                )

        # 候选身份成对：适用时两项同时出现，不完整的身份一律拒绝。
        if (self.candidate_generation is None) != (
            self.candidate_id is None
        ):
            raise ValueError(
                "候选身份必须同时给出代次与编号"
            )

    def _validate_answer_kind(self) -> None:
        """正式答案：强度必填且与实际路径一致，禁止缺项与候选之外的事实。"""
        if self.check_strength is None:
            raise ValueError(
                "正式答案必须给出核查强度"
            )

        if self.execution_path == "simple_workflow":
            if self.check_strength == "semantic":
                raise ValueError(
                    "简化路径的正式答案不可能是语义强度"
                )
        else:
            if self.check_strength != "semantic":
                raise ValueError(
                    "完整智能体路径的正式答案必须是语义强度"
                )

            # 智能体路径的答案必然来自真实释放的候选，身份必须完整。
            if self.candidate_generation is None:
                raise ValueError(
                    "完整智能体路径的正式答案必须给出完整候选身份"
                )

        if self.missing_information:
            raise ValueError(
                "正式答案不能携带补问缺项"
            )

        if self.termination_reason != "answer_released":
            raise ValueError(
                "正式答案的终止原因必须是 answer_released"
            )

        if not self.body.strip():
            raise ValueError(
                "正式答案正文不能为空白"
            )

    def _validate_clarification_kind(self) -> None:
        """通用补问：无强度、无候选身份，必须带非空缺项。"""
        if self.check_strength is not None:
            raise ValueError(
                "通用补问不能携带核查强度"
            )

        if (
            self.candidate_generation is not None
            or self.candidate_id is not None
        ):
            raise ValueError(
                "通用补问不能携带候选身份"
            )

        if self.termination_reason != (
            "clarification_released"
        ):
            raise ValueError(
                "通用补问的终止原因必须是 "
                "clarification_released"
            )

        if not self.body.strip():
            raise ValueError(
                "通用补问问题不能为空白"
            )

        if (
            len(self.body)
            > MAX_MAIN_CLARIFICATION_QUESTION_LENGTH
        ):
            raise ValueError(
                "通用补问问题超过长度上限"
            )

        if not self.missing_information:
            raise ValueError(
                "通用补问必须给出至少一项缺项"
            )

        if len(set(self.missing_information)) != len(
            self.missing_information
        ):
            raise ValueError(
                "通用补问缺项不能重复"
            )

        for item in self.missing_information:
            if (
                not item.strip()
                or len(item)
                > MAX_MAIN_CLARIFICATION_MISSING_ITEM_LENGTH
            ):
                raise ValueError(
                    "通用补问缺项不合法"
                )


class AgentRuntimeCompletedEvent(
    RequestScopedContract
):
    """
    Python 工作流已经成功产生完整回答。

    该事件不是浏览器最终 completed 事件。
    Go 必须先完成数据库事务，才能向浏览器发送
    对外 completed 事件。

    output 只在复习模式出现：main/side 的回答文本仍然
    只由 delta 累积，completed 不携带结构化输出。
    """

    type: Literal["completed"]

    output: (
        AgentRuntimeReviewGenerationOutput
        | AgentRuntimeReviewEvaluationOutput
        | AgentRuntimeMainResultOutput
        | None
    ) = None

    @model_serializer(mode="wrap")
    def serialize_completed(
        self,
        handler: Callable[[Any], dict[str, Any]],
    ) -> dict[str, Any]:
        """
        没有结构化输出时不写出 output 字段。

        main/side 的回答文本只由 delta 累积，事件字节必须与
        升级前完全一致：多出一个空字段会让读者以为复习模式
        另有载荷，也会让 G7 的 NDJSON 黄金样例失效。
        """
        payload = handler(self)

        if payload.get("output") is None:
            payload.pop("output", None)

        return payload


class AgentRuntimeErrorEvent(
    RequestScopedContract
):
    """
    Python 返回的安全运行错误。
    """

    type: Literal["error"]

    code: str = Field(
        min_length=1,
        max_length=100,
        pattern=r"^[a-z][a-z0-9_]*$",
    )

    message: str = Field(
        min_length=1,
        max_length=MAX_SAFE_ERROR_MESSAGE_LENGTH,
    )

    retryable: bool

    @field_validator("message")
    @classmethod
    def validate_message(
        cls,
        value: str,
    ) -> str:
        """
        错误消息不能只包含空白。

        真正的异常脱敏由 Runtime 错误映射层完成，
        这里只检查协议格式和长度。
        """
        if not value.strip():
            raise ValueError(
                "error.message 不能为空"
            )

        return value


class AgentRuntimeHeartbeatEvent(
    RequestScopedContract
):
    """
    Python 到 Go 的内部存活事件。

    Go 收到后将其转换成 SSE 注释：
    : heartbeat
    """

    type: Literal["heartbeat"]


class AgentRuntimeVisionRegion(
    AgentRuntimeContractModel
):
    """
    归一化区域：坐标是相对整图宽高的 0～1 比例。

    区域只用于指向图片中的位置，不携带像素坐标、裁剪图或对象键。
    """

    image_id: CanonicalUUIDText

    x: float = Field(ge=0, le=1)

    y: float = Field(ge=0, le=1)

    width: float = Field(gt=0, le=1)

    height: float = Field(gt=0, le=1)

    @field_validator(
        "x",
        "y",
        "width",
        "height",
    )
    @classmethod
    def validate_finite_coordinate(
        cls,
        value: float,
    ) -> float:
        return _require_finite_number(value)

    @model_validator(mode="after")
    def validate_region_bounds(
        self,
    ) -> "AgentRuntimeVisionRegion":
        """
        区域必须完整落在图片范围内。

        坐标都是 IEEE-754 双精度值，两端用同样的加法口径比较，
        不做近似或四舍五入。
        """
        if (
            self.x + self.width > 1
            or self.y + self.height > 1
        ):
            raise ValueError(
                "区域不能超出图片边界"
            )

        return self


class AgentRuntimeVisionObservation(
    AgentRuntimeContractModel
):
    """
    一条带来源的图片观察。

    证据来源必须保留：外观线索不能被后续节点压成没有来源的
    确定已知条件。
    """

    text: VisionItemText

    evidence_source: AgentVisionEvidenceSource

    confidence: VisionConfidence

    region: AgentRuntimeVisionRegion | None = None

    @model_serializer(mode="wrap")
    def serialize_observation(
        self,
        handler: Callable[[Any], dict[str, Any]],
    ) -> dict[str, Any]:
        return _drop_none_values(handler(self))


class AgentRuntimeVisionImageAnalysis(
    AgentRuntimeContractModel
):
    """
    单张图片的结构化分析。

    转写文本可以为空，但不可以是非空的纯空白字符串；
    `needs_reupload` 状态要求它和观察列表都为空。

    与图片描述符一样关闭 input_value 回显：错误里禁止出现
    可复用为访问凭据的原始取值。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    id: CanonicalUUIDText

    ordinal: int = Field(
        ge=1,
        le=MAX_RUNTIME_IMAGES,
    )

    transcribed_text: VisionTranscribedText = ""

    observations: tuple[
        AgentRuntimeVisionObservation,
        ...,
    ] = Field(
        default=(),
        max_length=(
            MAX_VISION_OBSERVATIONS_PER_IMAGE
        ),
    )

    quality_issues: tuple[
        AgentVisionQualityIssue,
        ...,
    ] = Field(
        default=(),
        max_length=(
            MAX_VISION_QUALITY_ISSUES_PER_IMAGE
        ),
    )

    @model_validator(mode="after")
    def validate_image_analysis(
        self,
    ) -> "AgentRuntimeVisionImageAnalysis":
        """校验质量问题与观察区域的归属。"""
        seen: set[str] = set()

        for issue in self.quality_issues:
            if issue in seen:
                raise ValueError(
                    "quality_issues 不能重复"
                )

            seen.add(issue)

        for observation in self.observations:
            region = observation.region

            if (
                region is not None
                and region.image_id != self.id
            ):
                raise ValueError(
                    "observation.region.image_id "
                    "必须等于所属图片编号"
                )

        return self


class AgentRuntimeVisionCrossImageNote(
    AgentRuntimeContractModel
):
    """
    跨图说明：描述两张以上图片之间的关系。

    编号顺序即语义顺序，不排序、不去重。
    """

    text: VisionItemText

    image_ids: tuple[CanonicalUUIDText, ...] = Field(
        min_length=2,
        max_length=MAX_RUNTIME_IMAGES,
    )

    evidence_source: AgentVisionEvidenceSource

    confidence: VisionConfidence


class AgentRuntimeVisionUncertainty(
    AgentRuntimeContractModel
):
    """
    一条不确定说明。

    不确定项是"不可靠"的显式表达：它说明哪里不确定，
    但不能被当成已确认的题目条件。
    """

    description: VisionItemText

    image_ids: tuple[CanonicalUUIDText, ...] = Field(
        min_length=1,
        max_length=MAX_RUNTIME_IMAGES,
    )

    region: AgentRuntimeVisionRegion | None = None

    @model_serializer(mode="wrap")
    def serialize_uncertainty(
        self,
        handler: Callable[[Any], dict[str, Any]],
    ) -> dict[str, Any]:
        return _drop_none_values(handler(self))


class AgentRuntimeVisionAnalysis(
    AgentRuntimeContractModel
):
    """
    初次读图的结构化视觉结果。

    三种状态的必填与禁止字段在协议层冻结：禁止字段必须是
    None，序列化时省略；Python 不接受"先按当前协议解析、
    再由业务层解释"的宽松形状。

    关闭 input_value 回显：未知字段的取值可能是模型输出里
    夹带的地址或凭据，不属于可写入错误文本的内容。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    schema_version: Literal["1"]

    status: AgentVisionStatus

    combined_problem_text: VisionProblemText | None = None

    images: tuple[
        AgentRuntimeVisionImageAnalysis,
        ...,
    ] = Field(
        min_length=1,
        max_length=MAX_RUNTIME_IMAGES,
    )

    cross_image_notes: tuple[
        AgentRuntimeVisionCrossImageNote,
        ...,
    ] = Field(
        default=(),
        max_length=MAX_VISION_CROSS_IMAGE_NOTES,
    )

    uncertainties: tuple[
        AgentRuntimeVisionUncertainty,
        ...,
    ] = Field(
        default=(),
        max_length=MAX_VISION_UNCERTAINTIES,
    )

    clarification_question: (
        VisionQuestionText | None
    ) = None

    reupload_reason: VisionReasonText | None = None

    @model_serializer(mode="wrap")
    def serialize_analysis(
        self,
        handler: Callable[[Any], dict[str, Any]],
    ) -> dict[str, Any]:
        return _drop_none_values(handler(self))

    @model_validator(mode="after")
    def validate_analysis(
        self,
    ) -> "AgentRuntimeVisionAnalysis":
        _require_ordered_image_identities(self.images)
        self._validate_references()
        self._validate_status_matrix()
        self._validate_compact_size()

        return self

    def _validate_references(self) -> None:
        """跨图说明与不确定项只能引用本次分析里的图片。"""
        known = {image.id for image in self.images}

        for note in self.cross_image_notes:
            _require_known_image_references(
                note.image_ids,
                known,
            )

        for uncertainty in self.uncertainties:
            _require_known_image_references(
                uncertainty.image_ids,
                known,
            )

            region = uncertainty.region

            if (
                region is not None
                and region.image_id
                not in uncertainty.image_ids
            ):
                raise ValueError(
                    "region.image_id 必须同时出现在 "
                    "image_ids 中"
                )

    def _validate_status_matrix(self) -> None:
        """冻结三种状态的必填与禁止字段。"""
        if self.status == "sufficient":
            self._require_problem_text()
            self._reject_clarification()
            self._reject_reupload_reason()

            return

        if self.status == "needs_clarification":
            self._require_problem_text()
            self._reject_reupload_reason()

            if self.clarification_question is None:
                raise ValueError(
                    "needs_clarification 必须提供澄清问题"
                )

            self._require_uncertainties()

            return

        self._reject_problem_text()
        self._reject_clarification()

        if self.reupload_reason is None:
            raise ValueError(
                "needs_reupload 必须提供重传原因"
            )

        self._require_uncertainties()

        if self.cross_image_notes:
            raise ValueError(
                "needs_reupload 不能提供跨图说明"
            )

        for image in self.images:
            if (
                image.transcribed_text
                or image.observations
            ):
                raise ValueError(
                    "needs_reupload 不能提供转写文本"
                    "或图片观察"
                )

    def _require_problem_text(self) -> None:
        if self.combined_problem_text is None:
            raise ValueError(
                f"{self.status} 必须提供完整题目文本"
            )

    def _reject_problem_text(self) -> None:
        if self.combined_problem_text is not None:
            raise ValueError(
                f"{self.status} 不能提供完整题目文本"
            )

    def _require_uncertainties(self) -> None:
        if not self.uncertainties:
            raise ValueError(
                f"{self.status} 至少需要一项不确定说明"
            )

    def _reject_clarification(self) -> None:
        if self.clarification_question is not None:
            raise ValueError(
                f"{self.status} 不能提供澄清问题"
            )

    def _reject_reupload_reason(self) -> None:
        if self.reupload_reason is not None:
            raise ValueError(
                f"{self.status} 不能提供重传原因"
            )

    def _validate_compact_size(self) -> None:
        """
        复核紧凑 JSON 的 UTF-8 字节数。

        与 Go 侧同一口径：紧凑、无多余空格、省略空值字段、
        不转义非 ASCII。边界夹具使用 ASCII 固定文本，避免两种
        JSON 实现的转义差异形成伪边界。
        """
        compact = json.dumps(
            self.model_dump(),
            separators=(",", ":"),
            ensure_ascii=False,
        )

        if (
            len(compact.encode("utf-8"))
            > MAX_VISION_ANALYSIS_BYTES
        ):
            raise ValueError(
                "结构化视觉分析超过紧凑 JSON 大小上限"
            )


class AgentRuntimeReusableVisionAnalysis(
    AgentRuntimeContractModel
):
    """
    Go 交给 Python 的可复用视觉分析候选。

    只在带图主线的重试请求里出现，且 Go 已经按候选行自己的版本
    字段重算过当前输入指纹、确认完全一致才会放进来。是否与当前
    VisionAnalysisService 配置兼容由 Python 逐字比较三个版本字段后
    决定：不兼容不是错误，忽略候选并正常重新下载、读图即可。

    来源字段的字段顺序与 Go 端逐项一致，跨语言黄金字节才成立。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    analysis: AgentRuntimeVisionAnalysis

    model_name: VisionSourceVersion

    prompt_version: VisionSourceVersion

    persistence_schema_version: VisionSourceVersion

    # 来源事实但不参与兼容判定：复用后必须原样保留。
    repaired: bool = Field(strict=True)


ClarificationSourceQuestionText: TypeAlias = Annotated[
    str,
    Field(
        min_length=1,
        max_length=MAX_MAIN_QUESTION_LENGTH,
    ),
    AfterValidator(_require_non_blank_vision_text),
]

ClarificationAnswerText: TypeAlias = Annotated[
    str,
    Field(
        min_length=1,
        max_length=MAX_CLARIFICATION_ANSWER_LENGTH,
    ),
    AfterValidator(_require_non_blank_vision_text),
]


class AgentRuntimeClarificationContext(
    AgentRuntimeContractModel
):
    """
    回答图片澄清、继续原始主线时携带的上下文。

    它不是一次新的独立提问：source_message_id 与 source_run_id 指向
    产生澄清的那次运行，source_question_content 是学生最初的问题，
    source_vision_analysis 是那次运行已经落库的完整分析。带上它，
    Python 才能把"原问题 + 用户澄清 + 当前结构化分析"一起交给规划，
    而不必重新下载图片或重跑读图。

    字段声明顺序与 Go 端结构体逐项一致，跨语言黄金字节才成立。

    hide_input_in_errors：
        来源分析可能夹带模型原始输出，与视觉事件同一口径关闭回显。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    id: CanonicalUUIDText

    source_message_id: CanonicalUUIDText

    source_run_id: CanonicalUUIDText

    source_question_content: (
        ClarificationSourceQuestionText
    )

    clarification_question: VisionQuestionText

    answer_content: ClarificationAnswerText

    source_vision_analysis: (
        AgentRuntimeReusableVisionAnalysis
    )

    @model_validator(mode="after")
    def validate_source_consistency(
        self,
    ) -> "AgentRuntimeClarificationContext":
        """
        来源分析必须是澄清结论，且问题与上下文逐字一致。

        两处各写一份问题会让提示词里出现两个不同的澄清问题，
        学生看到的和模型看到的就对不上了。
        """
        analysis = self.source_vision_analysis.analysis

        if analysis.status != "needs_clarification":
            raise ValueError(
                "来源视觉分析必须是 needs_clarification 结论"
            )

        if (
            analysis.clarification_question
            != self.clarification_question
        ):
            raise ValueError(
                "澄清问题必须与来源分析逐字一致"
            )

        return self


class AgentRuntimeContinuationContext(
    AgentRuntimeContractModel
):
    """
    通用补问继续主线的隐藏上下文。

    它与图片专用的 AgentRuntimeClarificationContext 是两件事：这里描述
    的是通用补问继续这次新运行所需的**来源关系镜像**（来源运行、原题、
    上一次补问、学生这次回答与必要消息身份）。业务权威来自 Go 已验收
    仓储，这里只做保留与校验，请求内容与来源镜像不得矛盾。

    字段声明顺序与 Go 端结构体逐项一致，跨语言黄金字节才成立。

    hide_input_in_errors：
        来源原题可能夹带用户正文，与视觉上下文同一口径关闭回显。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    source_run_id: CanonicalUUIDText

    source_message_id: CanonicalUUIDText

    source_question_content: ClarificationSourceQuestionText

    clarification_question: VisionQuestionText

    answer_content: ClarificationAnswerText

    required_message_ids: tuple[
        CanonicalUUIDText,
        ...,
    ] = Field(
        default=(),
        max_length=MAX_CONTINUATION_REQUIRED_MESSAGE_IDS,
    )

    @model_validator(mode="after")
    def validate_required_message_ids(
        self,
    ) -> "AgentRuntimeContinuationContext":
        """必要消息编号保序去重：重复编号即校验失败。"""
        if len(set(self.required_message_ids)) != len(
            self.required_message_ids
        ):
            raise ValueError(
                "continuation_context.required_message_ids 不能重复"
            )

        return self


# 请求模型在结构化视觉分析之前定义，复用候选的前向引用必须在这里
# 显式重建：模块导入完成时 AgentRuntimeReusableVisionAnalysis 已经
# 可用，重建后请求模型的前向引用解析为真实类型，而不是留到运行期。
AgentRuntimeRequest.model_rebuild()


class AgentRuntimeVisionAnalysisEvent(
    RequestScopedContract
):
    """
    初次读图完成后的结构化视觉事件。

    它不是 completed.output，也不复用复习模式的隐藏输出联合：
    只允许出现在确实携带图片的主线运行里，且分析结果必须与
    原始请求的图片编号、ordinal 和顺序完全一致。

    来源字段平铺在事件顶层（与 Go 端同序同名）：analysis 描述
    "图上有什么"，来源字段描述"这份结果由谁、按哪版提示词、
    按哪版持久化结构产生，是否经过一次格式修复"。两者缺一不可，
    都靠缺省值兜底就等于把未知来源伪装成已知来源。

    与请求一样关闭 input_value 回显：视觉分析是本协议里唯一
    可能夹带模型原始输出的结构。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    type: Literal["vision_analysis"]

    analysis: AgentRuntimeVisionAnalysis

    model_name: VisionSourceVersion

    prompt_version: VisionSourceVersion

    persistence_schema_version: VisionSourceVersion

    repaired: bool = Field(strict=True)


class AgentRuntimeStep(AgentRuntimeContractModel):
    """
    一条轻量步骤事实，与 model.AgentRunStep 逐项对齐。

    只承载受控角色／阶段／动作／状态、耗时、固定 code 与必要证据引用：
    这里没有也不允许出现原始推理、候选轨迹、工具正文、模型原始错误、
    签名地址或 Base64。duration_ms 未知时为 None——"未知"不写成 0。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    sequence: int = Field(ge=1, strict=True)

    role: AgentRunStepRole

    stage: AgentRunStepStage

    action: AgentRunStepAction | None = None

    status: AgentRunStepStatus

    duration_ms: int | None = Field(
        default=None,
        ge=0,
        strict=True,
    )

    code: str | None = Field(
        default=None,
        min_length=1,
        max_length=100,
        pattern=r"^[a-z][a-z0-9_]*$",
    )

    evidence_refs: tuple[str, ...] = Field(
        default=(),
        max_length=MAX_RUN_STEP_EVIDENCE_REFS,
    )

    @field_validator("evidence_refs")
    @classmethod
    def validate_evidence_refs(
        cls,
        value: tuple[str, ...],
    ) -> tuple[str, ...]:
        """证据引用保序去重且符合受控形状。"""
        seen: set[str] = set()

        for ref in value:
            if (
                not ref
                or len(ref)
                > MAX_RUN_STEP_EVIDENCE_REF_LENGTH
                or not re.fullmatch(
                    _EVIDENCE_REF_PATTERN,
                    ref,
                )
            ):
                raise ValueError(
                    "step.evidence_refs 取值不合法"
                )

            if ref in seen:
                raise ValueError(
                    "step.evidence_refs 不能重复"
                )

            seen.add(ref)

        return value

    @model_serializer(mode="wrap")
    def serialize_step(
        self,
        handler: Callable[[Any], dict[str, Any]],
    ) -> dict[str, Any]:
        """省略空值字段：与 Go 侧 omitempty 得到相同结果。"""
        return _drop_none_values(handler(self))


class AgentRuntimeStepEvent(
    RequestScopedContract
):
    """
    双路径主线的轻量步骤事件。

    只允许出现在明确选择 dual_path 的主线运行里，且必须晚于视觉闸门
    放行；它报告受控事实，不携带任何探索正文或候选内容。
    """

    type: Literal["step"]

    step: AgentRuntimeStep


AgentRuntimeEvent: TypeAlias = Annotated[
    (
        AgentRuntimeProgressEvent
        | AgentRuntimeDeltaEvent
        | AgentRuntimeNoticeEvent
        | AgentRuntimeCompletedEvent
        | AgentRuntimeErrorEvent
        | AgentRuntimeHeartbeatEvent
        | AgentRuntimeVisionAnalysisEvent
        | AgentRuntimeStepEvent
    ),
    Field(discriminator="type"),
]


# 判别联合由 TypeAdapter 渲染错误，它不继承任何事件模型的配置，
# 必须在适配器这一层显式关闭 input_value 回显，否则视觉事件的
# 未知字段会把地址一类的原始取值带进异常文本。
agent_runtime_event_adapter = TypeAdapter(
    AgentRuntimeEvent,
    config=ConfigDict(
        hide_input_in_errors=True,
    ),
)


def main_result_frame_fits(encoded: str) -> bool:
    """单帧编码后的**真实** UTF-8 字节数是否在单帧上限内。

    字符上限不等于字节上限：中文、多字节字符与转义都会放大实际字节数，元数据
    封装还有固定开销。调用方在输出前用它判定；超限时受控失败，**不截断**正文。
    """
    return len(encoded.encode("utf-8")) <= MAX_MAIN_RESULT_FRAME_BYTES


def validate_agent_runtime_event(
    payload: object,
) -> AgentRuntimeEvent:
    """
    根据 type 字段校验并解析一条内部运行事件。

    后续 Runtime 测试和 NDJSON 输出测试可以复用
    这个统一入口。
    """
    return agent_runtime_event_adapter.validate_python(
        payload
    )


def validate_agent_runtime_event_for_mode(
    payload: object,
    mode: AgentRunMode,
) -> AgentRuntimeEvent:
    """
    按运行模式校验一条内部运行事件。

    completed.output 受模式约束：
    main/side 必须没有输出，review_generate 必须带出题结构，
    review_evaluate 必须带评价结构。

    初次读图的进度与视觉事件只允许出现在主线运行里；
    它们是否真的对应一次带图请求，由请求级入口继续判断。
    Go 客户端会在收到事件后做同一套校验，
    这里在写出 NDJSON 之前先拦一次。
    """
    event = validate_agent_runtime_event(payload)

    if mode != "main":
        if isinstance(
            event,
            AgentRuntimeVisionAnalysisEvent,
        ):
            raise ValueError(
                "vision_analysis 事件只允许出现在主线运行中"
            )

        if isinstance(event, AgentRuntimeStepEvent):
            raise ValueError(
                "step 事件只允许出现在主线运行中"
            )

        if (
            isinstance(
                event,
                AgentRuntimeProgressEvent,
            )
            and event.stage == "analyzing_images"
        ):
            raise ValueError(
                "analyzing_images 进度只允许出现在"
                "主线运行中"
            )

    if not isinstance(
        event,
        AgentRuntimeCompletedEvent,
    ):
        return event

    if mode == "side":
        if event.output is not None:
            raise ValueError(
                "side 的 completed 事件不能携带 output"
            )

        return event

    if mode == "main":
        if event.output is not None and not isinstance(
            event.output,
            AgentRuntimeMainResultOutput,
        ):
            raise ValueError(
                "主线的 completed 事件只接受主结果载荷"
            )

        return event

    if event.output is None:
        raise ValueError(
            "复习模式的 completed 事件必须携带 output"
        )

    expected_type = (
        AgentRuntimeReviewGenerationOutput
        if mode == "review_generate"
        else AgentRuntimeReviewEvaluationOutput
    )

    if not isinstance(event.output, expected_type):
        raise ValueError(
            "completed.output 与运行模式不匹配"
        )

    return event


def validate_agent_runtime_event_for_request(
    payload: object,
    request: AgentRuntimeRequest,
) -> AgentRuntimeEvent:
    """
    按原始请求校验一条内部运行事件。

    在模式校验之外继续要求：事件与请求同属一个逻辑请求、
    请求确实携带图片，并且分析结果与请求图片逐项一致。

    比较必须按序逐项进行：只比较集合会让换序、换图或
    ordinal 漂移悄悄通过。
    """
    event = validate_agent_runtime_event_for_mode(
        payload,
        request.mode,
    )

    if event.request_id != request.request_id:
        raise ValueError(
            "事件 request_id 与原始请求不一致"
        )

    if isinstance(
        event,
        AgentRuntimeVisionAnalysisEvent,
    ):
        _require_request_images(request)
        _require_analysis_matches_request(
            event.analysis,
            request.images,
        )

        return event

    if (
        isinstance(
            event,
            AgentRuntimeProgressEvent,
        )
        and event.stage == "analyzing_images"
    ):
        _require_request_images(request)

        return event

    if isinstance(event, AgentRuntimeStepEvent):
        # 轻量步骤只属于明确选择双路径的主线运行。
        if request.execution_selection != "dual_path":
            raise ValueError(
                "step 事件只允许出现在 dual_path 主线运行中"
            )

        return event

    if isinstance(event, AgentRuntimeCompletedEvent):
        if request.execution_selection == "dual_path":
            result = event.output

            if result is None:
                # 受限例外：图片三态非充分结论的视觉提前完成**不含**主结果
                # 载荷（零下游调用、零答案）。单帧结构层不强制 main_result；
                # "只有已收到匹配的非充分视觉结果才允许空收尾"由流服务与 Go
                # 客户端的完整序列校验负责。
                return event

            if not isinstance(
                result,
                AgentRuntimeMainResultOutput,
            ):
                raise ValueError(
                    "dual_path 主线的 completed 事件只接受主结果载荷"
                )

            _require_main_result_matches_request(result, request)
        elif event.output is not None and not is_review_mode(
            request.mode
        ):
            raise ValueError(
                "该请求的 completed 事件不能携带结构化输出"
            )

    return event


def is_review_mode(mode: str) -> bool:
    """判断运行模式是否属于复习子 Agent。"""
    return mode in ("review_generate", "review_evaluate")


def _require_main_result_matches_request(
    result: AgentRuntimeMainResultOutput,
    request: AgentRuntimeRequest,
) -> None:
    """
    核对主结果载荷与原始请求的身份、选择、回答模式与来源镜像。

    运行编号、回答模式与来源运行必须与请求一致：结果不得改指别的运行，
    更不得重新指定或清空通用继续的来源。
    """
    if str(result.run_id) != str(request.run_id):
        raise ValueError(
            "main_result.run_id 与原始请求不一致"
        )

    if result.answer_mode != request.answer_mode:
        raise ValueError(
            "main_result.answer_mode 与原始请求不一致"
        )

    context = request.continuation_context

    if context is None:
        if result.source_run_id is not None:
            raise ValueError(
                "没有来源运行时 main_result 不能给出 source_run_id"
            )

        return

    if (
        result.source_run_id is None
        or str(result.source_run_id)
        != str(context.source_run_id)
    ):
        raise ValueError(
            "main_result.source_run_id 必须复用通用继续的来源运行"
        )


def _require_request_images(
    request: AgentRuntimeRequest,
) -> None:
    """视觉进度与视觉事件只允许用于确实携带图片的主线请求。"""
    if not request.images:
        raise ValueError(
            "视觉进度与视觉事件只允许用于携带图片的"
            "主线请求"
        )


def _require_analysis_matches_request(
    analysis: AgentRuntimeVisionAnalysis,
    images: tuple[AgentRuntimeImage, ...],
) -> None:
    """
    逐项按序比较分析结果与原始请求图片。

    编号、ordinal 和顺序必须完全一致；只比较集合或只比较
    编号会放过换序与 ordinal 漂移。
    """
    if len(analysis.images) != len(images):
        raise ValueError(
            "分析结果图片数量与原始请求不一致"
        )

    for expected, actual in zip(
        images,
        analysis.images,
    ):
        if (
            actual.id != expected.id
            or actual.ordinal != expected.ordinal
        ):
            raise ValueError(
                "分析结果图片与原始请求不一致"
            )
