"""
Runtime 只读上下文仓储。

Go 负责写入业务数据，Python 只通过受限 SELECT 查询构建模型上下文。
"""

import asyncio  # 为 Redis 读取设置有界超时。
import json  # 解析 Go 写入的版本化 Redis JSON 信封。
from dataclasses import dataclass, field  # 定义不可变上下文 DTO 和空检索槽位。
from datetime import datetime
from typing import Any, Literal  # 描述 Redis 信封和缓存数据的稳定类型。
from uuid import UUID

from pydantic import (  # 校验时间戳及跨服务 JSON 缓存结构。
    AwareDatetime,
    BaseModel,
    ConfigDict,
    Field,
    ValidationError,
    model_validator,
)

from contracts.agent_runtime import AgentRuntimeRequest
from contracts.memory import (  # 复用任务 15 的复习公开来源白名单结构。
    MemoryReviewExcerpt,
)
from core.runtime_database import RuntimeDatabasePool
from core.runtime_redis import RuntimeRedisClient
from services.memory_detail_service import (  # 复习追问只复用公开来源查询。
    load_review_anchor,
)


PROJECTION_MAX_RUNES = 4000  # 与数据库 compact_projection 上限及 Go 校验一致。


class RuntimeContextError(RuntimeError):
    """数据库上下文不可用、资源不匹配或权限校验失败。"""


def _build_runtime_vision_context(
    status: Any,
    projection: Any,
) -> "RuntimeVisionContext | None":
    """把数据库或缓存读到的一行投影装配成领域值。

    未绑定分析的轮次返回 None。状态未知、投影为空、超长或含回车符时同样按
    “没有视觉上下文”处理，而不是把非法值拼进历史：Go 的下一轮预热查询对
    同一行必须得到相同结果。
    """
    if status is None or projection is None:
        return None
    try:
        value = _VisionContextCacheValue.model_validate(
            {"status": status, "compact_projection": projection}
        )
    except ValidationError:
        return None
    return RuntimeVisionContext(
        status=value.status,
        compact_projection=value.compact_projection,
    )


@dataclass(frozen=True)
class RuntimeMessage:
    """一条已经通过归属和状态校验的主线消息。"""

    id: UUID

    sequence_number: int

    role: str

    content: str

    status: str

    created_at: datetime


@dataclass(frozen=True)
class RuntimeVisionContext:
    """一轮历史图片的视觉状态与有界文本投影。

    只携带 Go 缓存契约允许的两个字段；完整分析 JSON、图片元数据、
    对象键和签名 URL 都不进入这个领域值。
    """

    status: str

    compact_projection: str


@dataclass(frozen=True)
class RuntimeTurn:
    """一轮已完成的主线用户问题和助手回答。"""

    user_message: RuntimeMessage

    assistant_message: RuntimeMessage

    vision_context: RuntimeVisionContext | None = None


@dataclass(frozen=True)
class RuntimeSideTurn:
    """一轮已完成的旁路问题和回答。"""

    turn_number: int

    question_content: str

    answer_content: str


@dataclass(frozen=True)
class RuntimePinnedMemory:
    """当前会话唯一 Pin 及其完整助手回答。"""

    id: UUID

    conversation_id: UUID

    message_id: UUID

    message_version: int

    message_content: str

    version: int

    message_sequence_number: int = 0


@dataclass(frozen=True)
class RuntimeLearningProfile:
    """已经通过用户作用域校验且允许个性化的精简画像。"""

    user_id: UUID

    education_stage: str | None

    grade_level: str | None

    primary_subject: str | None

    learning_goal: str | None

    detail_level: str

    guidance_mode: str

    prefer_examples: bool

    prefer_formulas: bool

    prefer_visuals: bool

    proactive_correction: bool

    review_reminders: bool

    personalization_enabled: bool

    version: int


@dataclass(frozen=True)
class RuntimeOverviewSummary:
    """当前主线或旁路线程的总览摘要。"""

    summary_type: str

    start_position: int

    end_position: int

    content: str

    coverage_version: int

    version: int


@dataclass(frozen=True)
class RuntimeRetrievalCandidate:
    """预留给按需记忆检索的统一候选；任务 11 不主动执行搜索。"""

    kind: Literal["segment_summary", "learning_event"]

    id: UUID

    content: str

    score: float

    source_id: UUID | None = None


@dataclass(frozen=True)
class RuntimeRetrievalCandidates:
    """上下文检索候选槽位；后续检索任务负责填充。"""

    items: tuple[RuntimeRetrievalCandidate, ...] = ()


@dataclass(frozen=True)
class MainRuntimeContext:
    """主回答模型可读取的有界历史。"""

    history: tuple[RuntimeTurn, ...]

    pin: RuntimePinnedMemory | None = None

    profile: RuntimeLearningProfile | None = None

    overview: RuntimeOverviewSummary | None = None

    retrieval_candidates: RuntimeRetrievalCandidates = field(
        default_factory=RuntimeRetrievalCandidates
    )

    personalization_enabled: bool = True


@dataclass(frozen=True)
class SideRuntimeContext:
    """旁路模型可读取的锚点主历史、摘要和成功旁路历史。"""

    anchor_message: RuntimeMessage

    main_history: tuple[RuntimeTurn, ...]

    summary_content: str | None

    side_history: tuple[RuntimeSideTurn, ...]

    review_anchor: MemoryReviewExcerpt | None = None

    pin: RuntimePinnedMemory | None = None

    profile: RuntimeLearningProfile | None = None

    overview: RuntimeOverviewSummary | None = None

    retrieval_candidates: RuntimeRetrievalCandidates = field(
        default_factory=RuntimeRetrievalCandidates
    )

    personalization_enabled: bool = True


@dataclass(frozen=True)
class RuntimeContext:
    """按请求模式返回的统一上下文结果。"""

    main: MainRuntimeContext | None = None

    side: SideRuntimeContext | None = None


class _RuntimeCacheModel(BaseModel):
    """拒绝未知字段，避免把不兼容的缓存协议当成有效上下文。"""

    model_config = ConfigDict(extra="forbid", frozen=True)


class _RuntimeCacheEnvelope(_RuntimeCacheModel):
    """Go 与 Python 共用的 Redis 缓存信封。"""

    schema_version: Literal[2]

    data_version: int = Field(ge=1)

    user_id: str

    resource_type: Literal["user", "main", "side"]

    resource_id: str

    conversation_id: str = ""

    side_thread_id: str = ""

    pin_id: str = ""

    boundary: int = Field(default=0, ge=0)

    limit: int = Field(default=0, ge=0)

    cached_at: AwareDatetime

    data: dict[str, Any]


class _ProfileCacheValue(_RuntimeCacheModel):
    user_id: UUID
    education_stage: str | None = None
    grade_level: str | None = None
    primary_subject: str | None = None
    learning_goal: str | None = None
    detail_level: str
    guidance_mode: str
    prefer_examples: bool
    prefer_formulas: bool
    prefer_visuals: bool
    proactive_correction: bool
    review_reminders: bool
    personalization_enabled: bool
    version: int = Field(ge=1)


class _PinCacheValue(_RuntimeCacheModel):
    id: UUID
    conversation_id: UUID
    message_id: UUID
    message_version: int = Field(ge=1)
    message_content: str = Field(min_length=1)
    version: int = Field(ge=1)
    message_sequence_number: int = Field(default=0, ge=0)


class _OverviewCacheValue(_RuntimeCacheModel):
    summary_type: Literal["overview"]
    start_position: int = Field(ge=1)
    end_position: int = Field(ge=1)
    content: str = Field(min_length=1)
    coverage_version: int = Field(ge=1)
    version: int = Field(ge=1)

    @model_validator(mode="after")
    def validate_position_range(self) -> "_OverviewCacheValue":
        """拒绝倒置的摘要覆盖范围。"""
        if self.end_position < self.start_position:
            raise ValueError("摘要位置范围无效")
        return self


class _MessageCacheValue(_RuntimeCacheModel):
    id: UUID
    sequence_number: int = Field(ge=1)
    role: Literal["user", "assistant"]
    content: str
    status: Literal["completed"]
    created_at: AwareDatetime


class _VisionContextCacheValue(_RuntimeCacheModel):
    """Go 与 Python 共用的单轮视觉投影，字段规则必须逐条对齐。"""

    status: Literal[
        "sufficient",
        "needs_clarification",
        "needs_reupload",
    ]
    compact_projection: str

    @model_validator(mode="after")
    def validate_projection(self) -> "_VisionContextCacheValue":
        """拒绝空、超长或含回车符的投影，非法值一律按缓存未命中处理。

        去首尾空白只用于判断投影是否为空；长度上限按原始字符串计算，
        既不放大四千字符口径，也不裁剪投影文本本身。
        """
        projection = self.compact_projection
        if not projection.strip() or len(projection) > PROJECTION_MAX_RUNES:
            raise ValueError("视觉投影长度无效")
        if "\r" in projection:
            raise ValueError("视觉投影不允许包含回车符")
        return self


class _TurnCacheValue(_RuntimeCacheModel):
    user_message: _MessageCacheValue
    assistant_message: _MessageCacheValue
    vision_context: _VisionContextCacheValue | None = None

    @model_validator(mode="after")
    def validate_roles(self) -> "_TurnCacheValue":
        """确保问答缓存中的角色顺序与 Go 仓储查询保持一致。"""
        if (
            self.user_message.role != "user"
            or self.assistant_message.role != "assistant"
        ):
            raise ValueError("近期主线缓存消息角色无效")
        return self


class _MainRecentCacheValue(_RuntimeCacheModel):
    history: tuple[_TurnCacheValue, ...]


class _SideTurnCacheValue(_RuntimeCacheModel):
    turn_number: int = Field(ge=1)
    question_content: str = Field(min_length=1)
    answer_content: str = Field(min_length=1)


class _SideRecentCacheValue(_RuntimeCacheModel):
    history: tuple[_SideTurnCacheValue, ...]


def _runtime_context_cache_key(
    *,
    kind: str,
    user_id: str,
    data_version: int,
    conversation_id: str = "",
    side_thread_id: str = "",
    pin_id: str = "",
    boundary: int = 0,
    limit: int = 0,
) -> str:
    """生成与 Go ContextCacheKey.RedisKey 完全一致的键。"""
    if not user_id or data_version < 1:
        raise ValueError("Redis 上下文缓存键缺少用户或有效版本")

    parts = ["starway:g7:context:v2", kind, user_id]
    if kind == "profile":
        if conversation_id or side_thread_id or pin_id or boundary or limit:
            raise ValueError("用户画像缓存键不能包含其他资源范围")
        resource_id = user_id
    elif kind == "pin":
        if not conversation_id or not pin_id or side_thread_id or boundary or limit:
            raise ValueError("Pin 缓存键资源范围无效")
        resource_id = conversation_id
    elif kind in {"main:overview", "main:recent"}:
        if not conversation_id or side_thread_id or pin_id:
            raise ValueError("主线缓存键资源范围无效")
        if kind == "main:recent" and (boundary < 1 or limit < 1):
            raise ValueError("主线近期缓存键缺少边界或数量")
        if kind == "main:overview" and (boundary or limit):
            raise ValueError("主线总览缓存键不能包含历史边界")
        resource_id = conversation_id
    elif kind in {"side:overview", "side:recent"}:
        if not conversation_id or not side_thread_id or pin_id:
            raise ValueError("旁线缓存键资源范围无效")
        if kind == "side:recent" and (boundary < 1 or limit < 1):
            raise ValueError("旁线近期缓存键缺少边界或数量")
        if kind == "side:overview" and (boundary or limit):
            raise ValueError("旁线总览缓存键不能包含历史边界")
        # 资源段与 Go ContextCacheKey.RedisKey 一致使用会话标识；
        # side_thread_id 只在后面额外追加一次，不能重复占用资源段。
        resource_id = conversation_id
    else:
        raise ValueError("未知的 Runtime 上下文缓存类型")

    parts.append(resource_id)
    if side_thread_id:
        parts.append(side_thread_id)
    if kind == "pin":
        parts.append(pin_id)
    if boundary > 0:
        parts.extend(("before", str(boundary), "limit", str(limit)))
    parts.extend(("v", str(data_version)))
    return ":".join(parts)


def _cache_envelope_matches(
    envelope: _RuntimeCacheEnvelope,
    *,
    kind: str,
    user_id: str,
    data_version: int,
    conversation_id: str,
    side_thread_id: str,
    pin_id: str,
    boundary: int,
    limit: int,
) -> bool:
    """逐字段校验缓存信封，拒绝跨用户、跨资源和过期版本内容。"""
    resource_id = (
        user_id
        if kind == "profile"
        else side_thread_id or conversation_id
    )
    resource_type = (
        "user"
        if kind == "profile"
        else "side"
        if kind.startswith("side:")
        else "main"
    )
    return (
        envelope.schema_version == 2
        and envelope.data_version == data_version
        and envelope.user_id == user_id
        and envelope.resource_type == resource_type
        and envelope.resource_id == resource_id
        and envelope.conversation_id == conversation_id
        and envelope.side_thread_id == side_thread_id
        and envelope.pin_id == pin_id
        and envelope.boundary == boundary
        and envelope.limit == limit
    )


class RuntimeContextRepository:
    """优先读取版本化 Redis 上下文缓存，失败时严格回退 PostgreSQL。"""

    def __init__(
        self,
        pool: RuntimeDatabasePool,
        *,
        redis_client: RuntimeRedisClient | None = None,
        redis_read_timeout_seconds: float = 0.5,
    ):
        self._pool = pool
        self._redis_client = redis_client
        self._redis_read_timeout_seconds = max(
            0.01,
            redis_read_timeout_seconds,
        )

    async def load(
        self,
        request: AgentRuntimeRequest,
    ) -> RuntimeContext:
        """根据 main/side 模式加载有界、已授权的上下文。"""
        if request.mode == "main":
            return RuntimeContext(
                main=await self._load_main(request),
            )

        return RuntimeContext(
            side=await self._load_side(request),
        )

    async def load_pin(
        self,
        request: AgentRuntimeRequest,
    ) -> RuntimePinnedMemory | None:
        """单独读取当前请求可见的 Pin，供并行偏离检测复用。"""
        return await self._load_pin(request)

    async def load_profile(
        self,
        request: AgentRuntimeRequest,
    ) -> RuntimeLearningProfile | None:
        """
        单独读取精简学习画像。

        复习运行没有主/旁路上下文策略，但仍需要同一份画像；
        这里复用既有的版本校验与只读 Redis 缓存实现，避免第二
        套画像查询。关闭个性化时与主线一致返回 None。
        """
        profile, _ = await self._load_profile_context(request)
        return profile

    async def _read_context_cache(
        self,
        *,
        kind: str,
        user_id: str,
        data_version: int,
        payload_type: Any,
        conversation_id: str = "",
        side_thread_id: str = "",
        pin_id: str = "",
        boundary: int = 0,
        limit: int = 0,
    ) -> Any | None:
        """仅读取并严格校验一个 Redis 信封；任意缓存问题都按未命中处理。"""
        if self._redis_client is None or data_version < 1:
            return None

        try:
            key = _runtime_context_cache_key(
                kind=kind,
                user_id=user_id,
                data_version=data_version,
                conversation_id=conversation_id,
                side_thread_id=side_thread_id,
                pin_id=pin_id,
                boundary=boundary,
                limit=limit,
            )
            raw = await asyncio.wait_for(
                self._redis_client.get(key),
                timeout=self._redis_read_timeout_seconds,
            )
        except Exception:
            return None
        if raw is None:
            return None

        try:
            encoded = raw.encode("utf-8") if isinstance(raw, str) else bytes(raw)
            envelope = _RuntimeCacheEnvelope.model_validate(
                json.loads(encoded.decode("utf-8"))
            )
            if not _cache_envelope_matches(
                envelope,
                kind=kind,
                user_id=user_id,
                data_version=data_version,
                conversation_id=conversation_id,
                side_thread_id=side_thread_id,
                pin_id=pin_id,
                boundary=boundary,
                limit=limit,
            ):
                return None
            value = payload_type.model_validate(envelope.data)
            if (
                hasattr(value, "version")
                and value.version != data_version
            ):
                return None
            return value
        except (UnicodeError, ValueError, TypeError, ValidationError):
            return None

    async def _load_profile_context(
        self,
        request: AgentRuntimeRequest,
    ) -> tuple[RuntimeLearningProfile | None, bool]:
        """按 PostgreSQL 当前画像版本读取缓存并返回个性化开关。"""
        user_id = str(request.user.id)
        for _ in range(2):
            authority = await self._pool.fetchrow(
                """
                SELECT
                    profile.version,
                    profile.personalization_enabled
                FROM user_learning_profiles AS profile
                INNER JOIN users AS user_account
                    ON user_account.id = profile.user_id
                WHERE profile.user_id = $1
                  AND user_account.status = 'active'
                """,
                request.user.id,
            )
            if authority is None:
                return None, True
            authority_row = _row_to_dict(authority)
            if not bool(authority_row["personalization_enabled"]):
                return None, False
            data_version = int(authority_row["version"])
            cached = await self._read_context_cache(
                kind="profile",
                user_id=user_id,
                data_version=data_version,
                payload_type=_ProfileCacheValue,
            )
            if (
                cached is not None
                and str(cached.user_id) == user_id
                and cached.personalization_enabled
            ):
                return _profile_cache_to_runtime(cached), True

            row = await self._pool.fetchrow(
                """
                SELECT
                    profile.user_id::text AS user_id,
                    profile.education_stage,
                    profile.grade_level,
                    profile.primary_subject,
                    profile.learning_goal,
                    profile.detail_level,
                    profile.guidance_mode,
                    profile.prefer_examples,
                    profile.prefer_formulas,
                    profile.prefer_visuals,
                    profile.proactive_correction,
                    profile.review_reminders,
                    profile.personalization_enabled,
                    profile.version
                FROM user_learning_profiles AS profile
                INNER JOIN users AS user_account
                    ON user_account.id = profile.user_id
                WHERE profile.user_id = $1
                  AND user_account.status = 'active'
                  AND profile.version = $2
                """,
                request.user.id,
                data_version,
            )
            if row is None:
                continue
            value = _ProfileCacheValue.model_validate(_row_to_dict(row))
            if not value.personalization_enabled:
                return None, False
            return _profile_cache_to_runtime(value), True
        return None, False

    async def _load_pin(
        self,
        request: AgentRuntimeRequest,
    ) -> RuntimePinnedMemory | None:
        """按会话 Pin ID 和版本读取完整固定回答，防止删建后复用旧键。"""
        user_id = str(request.user.id)
        conversation_id = str(request.conversation.id)
        for _ in range(2):
            authority = await self._pool.fetchrow(
                """
                SELECT
                    pin.id::text AS id,
                    pin.message_id::text AS message_id,
                    pin.message_version,
                    pin.version,
                    message.sequence_number AS message_sequence_number
                FROM conversation_pins AS pin
                INNER JOIN conversations AS conversation
                    ON conversation.id = pin.conversation_id
                INNER JOIN messages AS message
                    ON message.id = pin.message_id
                   AND message.conversation_id = pin.conversation_id
                   AND message.version = pin.message_version
                   AND message.role = 'assistant'
                   AND message.status = 'completed'
                INNER JOIN users AS user_account
                    ON user_account.id = conversation.user_id
                WHERE pin.conversation_id = $1
                  AND conversation.user_id = $2
                  AND conversation.deleted_at IS NULL
                  AND user_account.status = 'active'
                  AND message.sequence_number <= $3
                """,
                request.conversation.id,
                request.user.id,
                request.context_policy.before_sequence,
            )
            if authority is None:
                return None
            authority_row = _row_to_dict(authority)
            pin_id = str(authority_row["id"])
            data_version = int(authority_row["version"])
            cached = await self._read_context_cache(
                kind="pin",
                user_id=user_id,
                conversation_id=conversation_id,
                pin_id=pin_id,
                data_version=data_version,
                payload_type=_PinCacheValue,
            )
            if (
                cached is not None
                and str(cached.id) == pin_id
                and str(cached.conversation_id) == conversation_id
                and str(cached.message_id) == str(authority_row["message_id"])
                and cached.message_version == int(authority_row["message_version"])
            ):
                return _pin_cache_to_runtime(
                    cached,
                    message_sequence_number=int(
                        authority_row.get("message_sequence_number", 0)
                    ),
                )

            row = await self._pool.fetchrow(
                """
                SELECT
                    pin.id::text AS id,
                    pin.conversation_id::text AS conversation_id,
                    pin.message_id::text AS message_id,
                    pin.message_version,
                    message.content AS message_content,
                    pin.version,
                    message.sequence_number AS message_sequence_number
                FROM conversation_pins AS pin
                INNER JOIN conversations AS conversation
                    ON conversation.id = pin.conversation_id
                INNER JOIN messages AS message
                    ON message.id = pin.message_id
                   AND message.conversation_id = pin.conversation_id
                   AND message.version = pin.message_version
                   AND message.role = 'assistant'
                   AND message.status = 'completed'
                INNER JOIN users AS user_account
                    ON user_account.id = conversation.user_id
                WHERE pin.id = $1
                  AND pin.conversation_id = $2
                  AND conversation.user_id = $3
                  AND conversation.deleted_at IS NULL
                  AND user_account.status = 'active'
                  AND pin.version = $4
                  AND message.sequence_number <= $5
                """,
                UUID(pin_id),
                request.conversation.id,
                request.user.id,
                data_version,
                request.context_policy.before_sequence,
            )
            if row is None:
                continue
            value = _PinCacheValue.model_validate(_row_to_dict(row))
            return _pin_cache_to_runtime(
                value,
                message_sequence_number=int(
                    _row_to_dict(row).get("message_sequence_number", 0)
                ),
            )
        return None

    async def _load_overview(
        self,
        request: AgentRuntimeRequest,
        *,
        scope_type: Literal["main", "side"],
        before_position: int | None = None,
    ) -> RuntimeOverviewSummary | None:
        """读取满足当前用户、资源和历史边界的版本化总览摘要。"""
        user_id = str(request.user.id)
        conversation_id = str(request.conversation.id)
        if scope_type == "main":
            kind = "main:overview"
            side_thread_id = ""
            boundary = (
                request.context_policy.before_sequence
                if before_position is None
                else before_position
            )
            authority_query = """
                SELECT summary.version
                FROM context_summaries AS summary
                INNER JOIN conversations AS conversation
                    ON conversation.id = summary.conversation_id
                INNER JOIN users AS user_account
                    ON user_account.id = conversation.user_id
                WHERE summary.scope_type = 'main'
                  AND summary.summary_type = 'overview'
                  AND summary.conversation_id = $1
                  AND conversation.user_id = $2
                  AND conversation.deleted_at IS NULL
                  AND user_account.status = 'active'
                  AND summary.end_position < $3
            """
            full_query = """
                SELECT
                    summary.summary_type,
                    summary.start_position,
                    summary.end_position,
                    summary.content,
                    summary.coverage_version,
                    summary.version
                FROM context_summaries AS summary
                INNER JOIN conversations AS conversation
                    ON conversation.id = summary.conversation_id
                INNER JOIN users AS user_account
                    ON user_account.id = conversation.user_id
                WHERE summary.scope_type = 'main'
                  AND summary.summary_type = 'overview'
                  AND summary.conversation_id = $1
                  AND conversation.user_id = $2
                  AND conversation.deleted_at IS NULL
                  AND user_account.status = 'active'
                  AND summary.end_position < $3
                  AND summary.version = $4
            """
            scope_args = (request.conversation.id, request.user.id, boundary)
        else:
            kind = "side:overview"
            side_thread_id = str(request.side_thread_id)
            boundary = before_position
            if boundary is None:
                return None
            authority_query = """
                SELECT summary.version
                FROM context_summaries AS summary
                INNER JOIN side_threads AS thread
                    ON thread.id = summary.side_thread_id
                INNER JOIN conversations AS conversation
                    ON conversation.id = thread.conversation_id
                INNER JOIN users AS user_account
                    ON user_account.id = conversation.user_id
                WHERE summary.scope_type = 'side'
                  AND summary.summary_type = 'overview'
                  AND summary.side_thread_id = $1
                  AND conversation.user_id = $2
                  AND conversation.deleted_at IS NULL
                  AND thread.deleted_at IS NULL
                  AND user_account.status = 'active'
                  AND summary.end_position < $3
            """
            full_query = """
                SELECT
                    summary.summary_type,
                    summary.start_position,
                    summary.end_position,
                    summary.content,
                    summary.coverage_version,
                    summary.version
                FROM context_summaries AS summary
                INNER JOIN side_threads AS thread
                    ON thread.id = summary.side_thread_id
                INNER JOIN conversations AS conversation
                    ON conversation.id = thread.conversation_id
                INNER JOIN users AS user_account
                    ON user_account.id = conversation.user_id
                WHERE summary.scope_type = 'side'
                  AND summary.summary_type = 'overview'
                  AND summary.side_thread_id = $1
                  AND conversation.user_id = $2
                  AND conversation.deleted_at IS NULL
                  AND thread.deleted_at IS NULL
                  AND user_account.status = 'active'
                  AND summary.end_position < $3
                  AND summary.version = $4
            """
            scope_args = (request.side_thread_id, request.user.id, boundary)

        for _ in range(2):
            authority = await self._pool.fetchrow(
                authority_query,
                *scope_args,
            )
            if authority is None:
                return None
            data_version = int(_row_to_dict(authority)["version"])
            cached = await self._read_context_cache(
                kind=kind,
                user_id=user_id,
                conversation_id=conversation_id,
                side_thread_id=side_thread_id,
                data_version=data_version,
                payload_type=_OverviewCacheValue,
            )
            if (
                cached is not None
                and cached.end_position < boundary
            ):
                return _overview_cache_to_runtime(cached)

            row = await self._pool.fetchrow(
                full_query,
                *scope_args,
                data_version,
            )
            if row is None:
                continue
            value = _OverviewCacheValue.model_validate(_row_to_dict(row))
            return _overview_cache_to_runtime(value)
        return None

    async def _load_main(
        self,
        request: AgentRuntimeRequest,
    ) -> MainRuntimeContext:
        current = await self._pool.fetchrow(
            """
            SELECT
                run.id AS run_id,
                run.conversation_id AS run_conversation_id,
                run.user_message_id AS run_user_message_id,
                run.assistant_message_id AS run_assistant_message_id,
                run.mode AS run_mode,
                run.status AS run_status,
                conversation.version AS conversation_version,
                user_message.id AS user_message_id,
                user_message.sequence_number AS user_sequence_number,
                user_message.role AS user_message_role,
                user_message.content AS message_content,
                user_message.status AS user_message_status,
                user_message.created_at AS user_created_at,
                assistant_message.id AS assistant_message_id,
                assistant_message.sequence_number AS assistant_sequence_number,
                assistant_message.role AS assistant_message_role,
                assistant_message.content AS assistant_content,
                assistant_message.status AS assistant_message_status,
                assistant_message.created_at AS assistant_created_at
            FROM agent_runs AS run
            INNER JOIN conversations AS conversation
                ON conversation.id = run.conversation_id
            INNER JOIN users AS user_account
                ON user_account.id = conversation.user_id
            INNER JOIN messages AS user_message
                ON user_message.id = run.user_message_id
            INNER JOIN messages AS assistant_message
                ON assistant_message.id = run.assistant_message_id
            WHERE run.id = $1
              AND run.request_id = $2
              AND run.mode = 'main'
              AND run.status = 'running'
              AND run.conversation_id = $3
              AND conversation.user_id = $4
              AND conversation.deleted_at IS NULL
              AND user_account.status = 'active'
              AND user_message.conversation_id = run.conversation_id
              AND assistant_message.conversation_id = run.conversation_id
            """,
            request.run_id,
            request.request_id,
            request.conversation.id,
            request.user.id,
        )
        if current is None:
            raise RuntimeContextError("main runtime context not found")

        row = _row_to_dict(current)
        if not _main_current_row_matches(request, row):
            raise RuntimeContextError("main runtime context mismatch")

        profile, personalization_enabled = await self._load_profile_context(
            request
        )

        return MainRuntimeContext(
            history=await self._load_main_history(
                request,
                data_version=int(row.get("conversation_version", 0)),
                boundary=request.context_policy.before_sequence,
                limit=request.context_policy.history_turn_limit,
            ),
            pin=await self._load_pin(request),
            profile=profile,
            overview=await self._load_overview(
                request,
                scope_type="main",
            ),
            personalization_enabled=personalization_enabled,
        )

    async def _load_main_history(
        self,
        request: AgentRuntimeRequest,
        *,
        data_version: int,
        boundary: int,
        limit: int,
        assistant_boundary: bool = False,
    ) -> tuple[RuntimeTurn, ...]:
        """读取指定版本和边界的主线历史缓存，未命中时回退数据库。"""
        cached = await self._read_context_cache(
            kind="main:recent",
            user_id=str(request.user.id),
            conversation_id=str(request.conversation.id),
            data_version=data_version,
            boundary=boundary,
            limit=limit,
            payload_type=_MainRecentCacheValue,
        )
        if cached is not None:
            cached_turns = tuple(
                _cached_turn_to_runtime(item)
                for item in cached.history
            )
            if len(cached_turns) <= limit and all(
                (
                    turn.assistant_message.sequence_number < boundary
                    if assistant_boundary
                    else turn.user_message.sequence_number < boundary
                )
                for turn in cached_turns
            ):
                return cached_turns

        sequence_predicate = (
            "assistant_message.sequence_number < $3"
            if assistant_boundary
            else "user_message.sequence_number < $3"
        )
        history_rows = await self._pool.fetch(
            f"""
            SELECT
                user_message.id AS user_message_id,
                user_message.sequence_number AS user_sequence_number,
                user_message.role AS user_role,
                user_message.content AS user_content,
                user_message.status AS user_status,
                user_message.created_at AS user_created_at,
                assistant_message.id AS assistant_message_id,
                assistant_message.sequence_number AS assistant_sequence_number,
                assistant_message.role AS assistant_role,
                assistant_message.content AS assistant_content,
                assistant_message.status AS assistant_status,
                assistant_message.created_at AS assistant_created_at,
                vision_analysis.status AS vision_status,
                vision_analysis.compact_projection AS vision_compact_projection
            FROM agent_runs AS run
            INNER JOIN conversations AS conversation
                ON conversation.id = run.conversation_id
            INNER JOIN messages AS user_message
                ON user_message.id = run.user_message_id
            INNER JOIN messages AS assistant_message
                ON assistant_message.id = run.assistant_message_id
            LEFT JOIN message_vision_analyses AS vision_analysis
                ON vision_analysis.agent_run_id = run.id
                AND vision_analysis.message_id = user_message.id
            WHERE run.conversation_id = $1
              AND conversation.user_id = $2
              AND conversation.deleted_at IS NULL
              AND run.mode = 'main'
              AND run.status = 'completed'
              AND user_message.role = 'user'
              AND user_message.status = 'completed'
              AND assistant_message.role = 'assistant'
              AND assistant_message.status = 'completed'
              AND user_message.conversation_id = run.conversation_id
              AND assistant_message.conversation_id = run.conversation_id
              AND {sequence_predicate}
            ORDER BY user_message.sequence_number DESC, run.id DESC
            LIMIT $4
            """,
            request.conversation.id,
            request.user.id,
            boundary,
            limit,
        )
        return tuple(_parse_turn(item) for item in reversed(history_rows))

    async def _load_side(
        self,
        request: AgentRuntimeRequest,
    ) -> SideRuntimeContext:
        current = await self._pool.fetchrow(
            """
            SELECT
                run.id AS run_id,
                run.conversation_id AS run_conversation_id,
                run.side_interaction_id AS side_interaction_id,
                run.mode AS run_mode,
                run.status AS run_status,
                interaction.id AS interaction_id,
                interaction.side_thread_id AS side_thread_id,
                interaction.turn_number,
                interaction.question_content,
                interaction.answer_content,
                thread.id AS thread_id,
                thread.conversation_id AS thread_conversation_id,
                thread.anchor_message_id AS anchor_message_id,
                thread.version AS thread_version,
                conversation.version AS conversation_version,
                conversation.conversation_type AS conversation_type,
                thread.summary_content,
                anchor.id AS anchor_id,
                anchor.sequence_number AS anchor_sequence_number,
                anchor.role AS anchor_role,
                anchor.content AS anchor_content,
                anchor.status AS anchor_status,
                anchor.created_at AS anchor_created_at
            FROM agent_runs AS run
            INNER JOIN side_interactions AS interaction
                ON interaction.id = run.side_interaction_id
            INNER JOIN side_threads AS thread
                ON thread.id = interaction.side_thread_id
            INNER JOIN conversations AS conversation
                ON conversation.id = thread.conversation_id
            INNER JOIN users AS user_account
                ON user_account.id = conversation.user_id
            INNER JOIN messages AS anchor
                ON anchor.id = thread.anchor_message_id
            WHERE run.id = $1
              AND run.request_id = $2
              AND run.mode = 'side'
              AND run.status = 'running'
              AND run.conversation_id = conversation.id
              AND run.side_interaction_id = interaction.id
              AND interaction.id = $3
              AND interaction.answer_content = ''
              AND thread.id = $4
              AND thread.anchor_message_id = $5
              AND conversation.user_id = $6
              AND conversation.deleted_at IS NULL
              AND thread.deleted_at IS NULL
              AND user_account.status = 'active'
              AND anchor.conversation_id = conversation.id
              AND anchor.role = 'assistant'
              AND anchor.status = 'completed'
            """,
            request.run_id,
            request.request_id,
            request.message.id,
            request.side_thread_id,
            request.anchor_message_id,
            request.user.id,
        )
        if current is None:
            raise RuntimeContextError("side runtime context not found")

        row = _row_to_dict(current)
        if not _side_current_row_matches(request, row):
            raise RuntimeContextError("side runtime context mismatch")

        review_anchor = await self._load_review_anchor(request, row)

        anchor_sequence = int(row["anchor_sequence_number"])
        main_history = await self._load_main_history(
            request,
            data_version=int(row.get("conversation_version", 0)),
            boundary=anchor_sequence + 1,
            limit=request.context_policy.history_turn_limit,
            assistant_boundary=True,
        )
        side_history = await self._load_side_history(
            request,
            data_version=int(row.get("thread_version", 0)),
            boundary=int(row["turn_number"]),
            limit=5,
        )
        overview = await self._load_overview(
            request,
            scope_type="side",
            before_position=int(row["turn_number"]),
        )
        pin = await self._load_pin(request)
        profile, personalization_enabled = await self._load_profile_context(
            request
        )

        return SideRuntimeContext(
            anchor_message=RuntimeMessage(
                id=UUID(str(row["anchor_id"])),
                sequence_number=anchor_sequence,
                role=str(row["anchor_role"]),
                content=str(row["anchor_content"]),
                status=str(row["anchor_status"]),
                created_at=row["anchor_created_at"],
            ),
            main_history=main_history,
            summary_content=(
                overview.content
                if overview is not None
                else row["summary_content"]
            ),
            side_history=side_history,
            review_anchor=review_anchor,
            pin=pin,
            profile=profile,
            overview=overview,
            personalization_enabled=personalization_enabled,
        )

    async def _load_review_anchor(
        self,
        request: AgentRuntimeRequest,
        row: dict[str, Any],
    ) -> MemoryReviewExcerpt | None:
        """复习会话的追问按题目反馈锚点读取公开摘录。

        普通主会话没有复习锚点，行为完全不变；复习会话必须解析出公开题目、
        学生答案与公开反馈，读不出来就整体失败，绝不用残缺的上下文回答追问。
        """
        if str(row.get("conversation_type", "")) != "review":
            return None
        try:
            excerpt = await load_review_anchor(
                self._pool,
                user_id=request.user.id,
                conversation_id=UUID(str(row["thread_conversation_id"])),
                anchor_message_id=UUID(str(row["anchor_message_id"])),
            )
        except Exception as exc:
            raise RuntimeContextError(
                "review side anchor temporarily unavailable"
            ) from exc
        if excerpt is None:
            raise RuntimeContextError("review side anchor not found")
        return excerpt

    async def _load_side_history(
        self,
        request: AgentRuntimeRequest,
        *,
        data_version: int,
        boundary: int,
        limit: int,
    ) -> tuple[RuntimeSideTurn, ...]:
        """读取指定旁路线程版本和轮次边界的成功问答。"""
        side_thread_id = str(request.side_thread_id)
        cached = await self._read_context_cache(
            kind="side:recent",
            user_id=str(request.user.id),
            conversation_id=str(request.conversation.id),
            side_thread_id=side_thread_id,
            data_version=data_version,
            boundary=boundary,
            limit=limit,
            payload_type=_SideRecentCacheValue,
        )
        if cached is not None:
            cached_turns = tuple(
                _cached_side_turn_to_runtime(item)
                for item in cached.history
            )
            if len(cached_turns) <= limit and all(
                turn.turn_number < boundary
                and turn.answer_content.strip()
                for turn in cached_turns
            ):
                return cached_turns

        side_history_rows = await self._pool.fetch(
            """
            SELECT
                interaction.turn_number,
                interaction.question_content,
                interaction.answer_content
            FROM side_interactions AS interaction
            INNER JOIN side_threads AS thread
                ON thread.id = interaction.side_thread_id
            INNER JOIN conversations AS conversation
                ON conversation.id = thread.conversation_id
            WHERE interaction.side_thread_id = $1
              AND conversation.user_id = $2
              AND conversation.deleted_at IS NULL
              AND thread.deleted_at IS NULL
              AND interaction.turn_number < $3
              AND interaction.answer_content <> ''
            ORDER BY interaction.turn_number DESC
            LIMIT $4
            """,
            request.side_thread_id,
            request.user.id,
            boundary,
            limit,
        )
        return tuple(
            _parse_side_turn(item)
            for item in reversed(side_history_rows)
            if str(_row_to_dict(item)["answer_content"]).strip()
        )


def _row_to_dict(row: Any) -> dict[str, Any]:
    """兼容 asyncpg.Record 和测试字典，避免依赖 ORM 模型。"""
    if isinstance(row, dict):
        return row
    return dict(row)


def _profile_cache_to_runtime(
    value: _ProfileCacheValue,
) -> RuntimeLearningProfile:
    """把 Redis 或 PostgreSQL 的画像 DTO 转为内部不可变对象。"""
    return RuntimeLearningProfile(
        user_id=value.user_id,
        education_stage=value.education_stage,
        grade_level=value.grade_level,
        primary_subject=value.primary_subject,
        learning_goal=value.learning_goal,
        detail_level=value.detail_level,
        guidance_mode=value.guidance_mode,
        prefer_examples=value.prefer_examples,
        prefer_formulas=value.prefer_formulas,
        prefer_visuals=value.prefer_visuals,
        proactive_correction=value.proactive_correction,
        review_reminders=value.review_reminders,
        personalization_enabled=value.personalization_enabled,
        version=value.version,
    )


def _pin_cache_to_runtime(
    value: _PinCacheValue,
    *,
    message_sequence_number: int | None = None,
) -> RuntimePinnedMemory:
    """把 Redis 或 PostgreSQL 的 Pin DTO 转为内部不可变对象。"""
    return RuntimePinnedMemory(
        id=value.id,
        conversation_id=value.conversation_id,
        message_id=value.message_id,
        message_version=value.message_version,
        message_content=value.message_content,
        version=value.version,
        message_sequence_number=(
            value.message_sequence_number
            if message_sequence_number is None
            else message_sequence_number
        ),
    )


def _overview_cache_to_runtime(
    value: _OverviewCacheValue,
) -> RuntimeOverviewSummary:
    """把 Redis 或 PostgreSQL 的总览摘要 DTO 转为内部不可变对象。"""
    return RuntimeOverviewSummary(
        summary_type=value.summary_type,
        start_position=value.start_position,
        end_position=value.end_position,
        content=value.content,
        coverage_version=value.coverage_version,
        version=value.version,
    )


def _cached_turn_to_runtime(
    value: _TurnCacheValue,
) -> RuntimeTurn:
    """把 Redis 中的主线问答映射成与 PostgreSQL 查询相同的类型。"""
    return RuntimeTurn(
        user_message=_cached_message_to_runtime(value.user_message),
        assistant_message=_cached_message_to_runtime(value.assistant_message),
        vision_context=(
            None
            if value.vision_context is None
            else RuntimeVisionContext(
                status=value.vision_context.status,
                compact_projection=value.vision_context.compact_projection,
            )
        ),
    )


def _cached_message_to_runtime(
    value: _MessageCacheValue,
) -> RuntimeMessage:
    """把缓存消息对象转为 Runtime 消息 DTO。"""
    return RuntimeMessage(
        id=value.id,
        sequence_number=value.sequence_number,
        role=value.role,
        content=value.content,
        status=value.status,
        created_at=value.created_at,
    )


def _cached_side_turn_to_runtime(
    value: _SideTurnCacheValue,
) -> RuntimeSideTurn:
    """把 Redis 中的旁路问答转为 Runtime 旁路轮次 DTO。"""
    return RuntimeSideTurn(
        turn_number=value.turn_number,
        question_content=value.question_content,
        answer_content=value.answer_content,
    )


def _main_current_row_matches(
    request: AgentRuntimeRequest,
    row: dict[str, Any],
) -> bool:
    """再次确认 Go 请求中的当前问题确实对应数据库运行。"""
    return (
        str(row["run_id"]) == str(request.run_id)
        and str(row["run_conversation_id"]) == str(request.conversation.id)
        and str(row["run_user_message_id"]) == str(request.message.id)
        and int(row["user_sequence_number"]) == request.message.sequence_number
        and str(row["message_content"]) == request.message.content
        and row["run_mode"] == "main"
        and row["run_status"] == "running"
        and row["user_message_role"] == "user"
        and row["user_message_status"] == "completed"
    )


def _side_current_row_matches(
    request: AgentRuntimeRequest,
    row: dict[str, Any],
) -> bool:
    """再次确认 side 当前 interaction、线程和锚点完全匹配。"""
    return (
        str(row["run_id"]) == str(request.run_id)
        and str(row["run_conversation_id"]) == str(request.conversation.id)
        and str(row["side_interaction_id"]) == str(request.message.id)
        and str(row["side_thread_id"]) == str(request.side_thread_id)
        and str(row["anchor_message_id"]) == str(request.anchor_message_id)
        and str(row["question_content"]) == request.message.content
        and row["run_mode"] == "side"
        and row["run_status"] == "running"
        and row["anchor_role"] == "assistant"
        and row["anchor_status"] == "completed"
    )


def _parse_turn(row: Any) -> RuntimeTurn:
    """把一行主线历史转换为不可变的领域对象。"""
    values = _row_to_dict(row)
    return RuntimeTurn(
        user_message=RuntimeMessage(
            id=UUID(str(values["user_message_id"])),
            sequence_number=int(values["user_sequence_number"]),
            role=str(values["user_role"]),
            content=str(values["user_content"]),
            status=str(values["user_status"]),
            created_at=values["user_created_at"],
        ),
        assistant_message=RuntimeMessage(
            id=UUID(str(values["assistant_message_id"])),
            sequence_number=int(values["assistant_sequence_number"]),
            role=str(values["assistant_role"]),
            content=str(values["assistant_content"]),
            status=str(values["assistant_status"]),
            created_at=values["assistant_created_at"],
        ),
        vision_context=_build_runtime_vision_context(
            values.get("vision_status"),
            values.get("vision_compact_projection"),
        ),
    )


def _parse_side_turn(row: Any) -> RuntimeSideTurn:
    """把一行成功旁路历史转换为不可变对象。"""
    values = _row_to_dict(row)
    return RuntimeSideTurn(
        turn_number=int(values["turn_number"]),
        question_content=str(values["question_content"]),
        answer_content=str(values["answer_content"]),
    )
