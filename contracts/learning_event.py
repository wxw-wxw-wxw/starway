"""定义 Go 与 Python Runtime 间的学习事件候选提取契约。"""

from typing import Literal  # 限定运行模式、证据方向和证据强度。
from uuid import UUID  # 验证学习事件来源所引用的业务编号。

from pydantic import BaseModel, ConfigDict, Field, field_validator  # 校验内部提取请求与响应。


class LearningEventSource(BaseModel):
    """由 Go 数据库读取并固定的精确学习来源。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    user_id: UUID
    conversation_id: UUID
    agent_run_id: UUID
    source_type: Literal["main", "side"]
    source_id: UUID


class LearningEventExtractionRequest(BaseModel):
    """要求模型只基于指定问答生成学习事件候选。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    source: LearningEventSource
    subject: str | None = Field(default=None, max_length=100)
    education_stage: str | None = Field(default=None, max_length=100)
    question: str = Field(min_length=1, max_length=20_000)
    answer: str = Field(min_length=1, max_length=20_000)
    anchor_question: str | None = Field(default=None, max_length=20_000)
    anchor_answer: str | None = Field(default=None, max_length=20_000)

    @field_validator("question", "answer")
    @classmethod
    def validate_required_text(cls, value: str) -> str:
        """拒绝空白来源，避免把无内容回答当作已成功证据。"""
        if not value.strip():
            raise ValueError("问答来源不能为空")
        return value


class LearningEventCandidate(BaseModel):
    """表示一个初步知识点信号；它不是知识掌握结论。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    knowledge_point_key: str = Field(min_length=1, max_length=200)
    knowledge_point_label: str = Field(min_length=1, max_length=200)
    evidence_direction: Literal["positive", "neutral", "negative"]
    evidence_strength: Literal["low", "medium", "high"]
    confidence: float = Field(ge=0, le=1)
    summary: str = Field(min_length=1, max_length=2000)

    @field_validator(
        "knowledge_point_key",
        "knowledge_point_label",
        "summary",
    )
    @classmethod
    def validate_nonblank_text(cls, value: str) -> str:
        """拒绝只有空白字符的候选文本。"""
        if not value.strip():
            raise ValueError("候选文本不能为空")
        return value.strip()


class LearningEventExtractionResponse(BaseModel):
    """返回固定来源和零到五条模型候选，空列表表示没有可靠信号。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    source: LearningEventSource
    candidates: tuple[LearningEventCandidate, ...] = Field(max_length=5)
