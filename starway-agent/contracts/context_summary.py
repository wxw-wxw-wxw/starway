"""Go 与 Python Runtime 间的分层摘要候选契约。"""

from typing import Literal  # 限定摘要接口允许的范围类型和摘要类别。

from pydantic import BaseModel, ConfigDict, Field, model_validator  # 声明严格、不可变的内部摘要契约。


MAX_CONTEXT_SUMMARY_SOURCE_TOKENS = 12_000
MAX_CONTEXT_SUMMARY_SOURCE_CHARACTERS = 60_000
MAX_OVERVIEW_SEGMENTS = 256


class SummarySourceTurn(BaseModel):
    """一轮已经成功持久化的主线或旁路来源。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    position: int = Field(ge=1)

    user_content: str = Field(min_length=1, max_length=MAX_CONTEXT_SUMMARY_SOURCE_CHARACTERS)

    assistant_content: str = Field(min_length=1, max_length=MAX_CONTEXT_SUMMARY_SOURCE_CHARACTERS)

    token_upper_bound: int = Field(ge=0)


class SummarySegmentSource(BaseModel):
    """供总览重建使用的历史分段摘要。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    start_position: int = Field(ge=1)

    end_position: int = Field(ge=1)

    content: str = Field(min_length=1, max_length=MAX_CONTEXT_SUMMARY_SOURCE_CHARACTERS)

    summary_token_count: int = Field(ge=0)

    @model_validator(mode="after")
    def validate_position_range(self) -> "SummarySegmentSource":
        """拒绝无效或倒置的来源覆盖范围。"""
        if self.end_position < self.start_position:
            raise ValueError("分段摘要来源范围无效")
        return self


class ContextSummaryCandidateRequest(BaseModel):
    """只携带固定来源边界和摘要材料，不包含数据库写入权限。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    scope_type: Literal["main", "side"]

    summary_type: Literal["overview", "segment"]

    start_position: int = Field(ge=1)

    end_position: int = Field(ge=1)

    coverage_version: int = Field(ge=1)

    source_turns: tuple[SummarySourceTurn, ...] = Field(max_length=10)

    segment_summaries: tuple[SummarySegmentSource, ...] = Field(
        max_length=MAX_OVERVIEW_SEGMENTS
    )

    previous_overview: str | None = Field(
        default=None,
        max_length=MAX_CONTEXT_SUMMARY_SOURCE_CHARACTERS,
    )

    rebuild: bool = False

    @model_validator(mode="after")
    def validate_summary_sources(self) -> "ContextSummaryCandidateRequest":
        """确保摘要类型、边界和来源材料彼此一致。"""
        if self.end_position < self.start_position:
            raise ValueError("摘要来源范围无效")

        if self.summary_type == "segment":
            if not self.source_turns or self.segment_summaries:
                raise ValueError("分段摘要必须且只能包含成功问答来源")
            if self.previous_overview is not None:
                raise ValueError("分段摘要不能接收总览摘要")
            positions = [turn.position for turn in self.source_turns]
            if (
                positions != sorted(set(positions))
                or positions[0] != self.start_position
                or positions[-1] != self.end_position
            ):
                raise ValueError("分段摘要来源位置与固定边界不一致")
            source_upper_bound = sum(
                turn.token_upper_bound for turn in self.source_turns
            )
            if (
                source_upper_bound > MAX_CONTEXT_SUMMARY_SOURCE_TOKENS
                and len(self.source_turns) != 1
            ):
                raise ValueError("分段摘要来源超过 Token 上限")
            return self

        if not self.segment_summaries or self.source_turns:
            raise ValueError("总览摘要必须使用分段摘要而非原始问答")
        if self.previous_overview is not None and not self.previous_overview.strip():
            raise ValueError("已有总览摘要不能为空白")

        previous_end = 0
        for segment in self.segment_summaries:
            if (
                segment.start_position <= previous_end
                or segment.start_position < self.start_position
                or segment.end_position > self.end_position
            ):
                raise ValueError("总览分段来源重叠或超出固定边界")
            previous_end = segment.end_position
        return self


class ContextSummaryCandidate(BaseModel):
    """模型生成的摘要候选；最终校验与持久化由 Go 完成。"""

    model_config = ConfigDict(extra="forbid", frozen=True)

    summary_type: Literal["overview", "segment"]

    start_position: int = Field(ge=1)

    end_position: int = Field(ge=1)

    coverage_version: int = Field(ge=1)

    content: str = Field(min_length=1, max_length=MAX_CONTEXT_SUMMARY_SOURCE_CHARACTERS)

    source_token_count: int = Field(ge=0)

    summary_token_count: int = Field(ge=1)
