"""Go 与 Python Runtime 间的只读记忆检索契约。"""

from datetime import datetime  # 为记忆来源提供可校验的发生时间。
from math import isfinite  # 拒绝无法安全序列化的非有限向量值。
from typing import Literal  # 限定记忆类型和会话作用域。
from uuid import UUID  # 校验用户、来源和记忆标识。

from pydantic import BaseModel, ConfigDict, Field, model_validator  # 定义严格的内部请求和响应结构。

from contracts.agent_runtime import (  # 复用协议 1.1 的公开题目与反馈长度上限。
    MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
    MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
)


MEMORY_EMBEDDING_MODEL = "text-embedding-v4"
MEMORY_EMBEDDING_DIMENSIONS = 1024
MEMORY_EMBEDDING_VERSION = "g7-v1"
MEMORY_SEARCH_DEFAULT_LIMIT = 3
MEMORY_SEARCH_MAX_LIMIT = 5
MEMORY_DETAIL_MAX_FRAGMENTS = 10
MEMORY_EXCLUSION_MAX_ITEMS = 100
MEMORY_QUERY_MAX_CHARACTERS = 2_000
# 冻结文档第 16 节：一场复习最多三题，因此复习来源最多三条。
MEMORY_REVIEW_EXCERPT_MAX_ITEMS = 3
# 冻结文档第 22 节：学生答案最多 10000 字符。
MEMORY_REVIEW_ANSWER_MAX_LENGTH = 10_000


class MemoryExcludedRange(BaseModel):
    """当前 Pin 或近期历史已经覆盖的主线/旁路位置范围。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    scope_type: Literal["main", "side"]

    scope_id: UUID

    start_position: int = Field(ge=1)

    end_position: int = Field(ge=1)

    @model_validator(mode="after")
    def validate_position_range(self) -> "MemoryExcludedRange":
        """拒绝倒置的排除范围。"""
        if self.end_position < self.start_position:
            raise ValueError("记忆排除位置范围无效")
        return self


class MemorySearchRequest(BaseModel):
    """由 Go 固定用户、课程范围和需要排除的当前上下文。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    user_id: UUID

    query: str = Field(min_length=1, max_length=MEMORY_QUERY_MAX_CHARACTERS)

    limit: int = Field(
        default=MEMORY_SEARCH_DEFAULT_LIMIT,
        ge=1,
        le=MEMORY_SEARCH_MAX_LIMIT,
    )

    subject: str | None = Field(default=None, min_length=1, max_length=100)

    education_stage: str | None = Field(default=None, min_length=1, max_length=100)

    knowledge_point_key: str | None = Field(default=None, min_length=1, max_length=200)

    # 冻结文档第 12 节：规范知识点编号是 G7.1 的唯一身份，
    # 文本键只保留为历史兼容快照。
    knowledge_point_id: UUID | None = None

    excluded_source_ids: tuple[UUID, ...] = Field(
        default=(),
        max_length=MEMORY_EXCLUSION_MAX_ITEMS,
    )

    excluded_ranges: tuple[MemoryExcludedRange, ...] = Field(
        default=(),
        max_length=MEMORY_EXCLUSION_MAX_ITEMS,
    )

    @model_validator(mode="after")
    def validate_search_values(self) -> "MemorySearchRequest":
        """拒绝空白查询和重复来源排除项。"""
        if not self.query.strip():
            raise ValueError("记忆搜索问题不能为空")
        if len(set(self.excluded_source_ids)) != len(self.excluded_source_ids):
            raise ValueError("排除来源不能重复")
        return self


class MemorySearchCandidate(BaseModel):
    """可供 Workflow 使用的精简候选，不包含向量原值。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    memory_id: UUID

    memory_type: Literal["learning_event", "context_summary_segment"]

    summary: str = Field(min_length=1, max_length=4_000)

    relevance: float = Field(ge=0.0, le=1.0)

    confidence: float | None = Field(default=None, ge=0.0, le=1.0)

    source_type: str = Field(min_length=1, max_length=50)

    source_id: UUID | None = None

    conversation_id: UUID | None = None

    source_agent_run_id: UUID | None = None

    scope_type: Literal["main", "side"] | None = None

    scope_id: UUID | None = None

    start_position: int | None = Field(default=None, ge=1)

    end_position: int | None = Field(default=None, ge=1)

    occurred_at: datetime

    @model_validator(mode="after")
    def validate_candidate_source(self) -> "MemorySearchCandidate":
        """保证候选来源字段符合其来源类别。"""
        if self.memory_type == "context_summary_segment":
            if (
                self.scope_type is None
                or self.scope_id is None
                or self.start_position is None
                or self.end_position is None
                or self.end_position < self.start_position
            ):
                raise ValueError("摘要候选来源范围无效")
        elif self.scope_type is not None or self.scope_id is not None:
            raise ValueError("学习事件不能携带摘要作用域字段")
        return self


class MemorySearchResponse(BaseModel):
    """受限数量的精简记忆候选。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    candidates: tuple[MemorySearchCandidate, ...] = Field(
        max_length=MEMORY_SEARCH_MAX_LIMIT
    )


class MemoryEmbeddingRequest(BaseModel):
    """供 Go 写入前请求的有界文档向量生成输入。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    texts: tuple[str, ...] = Field(min_length=1, max_length=10)

    @model_validator(mode="after")
    def validate_texts(self) -> "MemoryEmbeddingRequest":
        """拒绝空白文档向量输入。"""
        if any(not text.strip() for text in self.texts):
            raise ValueError("向量文本不能为空")
        return self


class MemoryEmbeddingResponse(BaseModel):
    """仅供受信任 Go 后端持久化的向量及版本元数据。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    model: Literal["text-embedding-v4"]

    version: str = Field(min_length=1, max_length=100)

    dimensions: Literal[1024]

    vectors: tuple[tuple[float, ...], ...] = Field(min_length=1, max_length=10)

    @model_validator(mode="after")
    def validate_vectors(self) -> "MemoryEmbeddingResponse":
        """保证每条向量维数固定且只含有限数值。"""
        for vector in self.vectors:
            if len(vector) != MEMORY_EMBEDDING_DIMENSIONS:
                raise ValueError("记忆向量维数不匹配")
            if any(not isfinite(value) for value in vector):
                raise ValueError("记忆向量包含无效数值")
        return self


class MemoryDetailRequest(BaseModel):
    """Go 通过已授权的候选 ID 请求对应来源详情。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    user_id: UUID

    memory_id: UUID


class MemorySourceFragment(BaseModel):
    """一段通过用户与来源归属校验的原始问答。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    position: int = Field(ge=1)

    user_content: str = Field(max_length=60_000)

    assistant_content: str = Field(max_length=60_000)


class MemoryReviewExcerpt(BaseModel):
    """复习来源中经过白名单校验的公开题目、学生答案和公开反馈。

    字段白名单就是安全边界：隐藏标准答案、评分规则、内部理由和
    模型原始结果不属于本结构，因此无法通过记忆详情泄漏。
    """

    model_config = ConfigDict(extra="forbid", frozen=True)

    ordinal: int = Field(ge=1, le=MEMORY_REVIEW_EXCERPT_MAX_ITEMS)

    question_content: str = Field(
        min_length=1,
        max_length=MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
    )

    student_answer: str = Field(max_length=MEMORY_REVIEW_ANSWER_MAX_LENGTH)

    public_feedback: str = Field(
        min_length=1,
        max_length=MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
    )


class MemoryDetailResponse(BaseModel):
    """授权记忆详情及有限数量的原始主线或旁路片段。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    memory_id: UUID

    memory_type: Literal["learning_event", "context_summary_segment"]

    summary: str = Field(min_length=1, max_length=20_000)

    source_type: str = Field(min_length=1, max_length=50)

    source_id: UUID | None = None

    conversation_id: UUID | None = None

    source_agent_run_id: UUID | None = None

    scope_type: Literal["main", "side"] | None = None

    scope_id: UUID | None = None

    start_position: int | None = Field(default=None, ge=1)

    end_position: int | None = Field(default=None, ge=1)

    fragments: tuple[MemorySourceFragment, ...] = Field(
        default=(),
        max_length=MEMORY_DETAIL_MAX_FRAGMENTS,
    )

    review_excerpts: tuple[MemoryReviewExcerpt, ...] = Field(
        default=(),
        max_length=MEMORY_REVIEW_EXCERPT_MAX_ITEMS,
    )
