"""
复习子 Agent 的严格结构化输出模型。

这些模型只描述“模型必须返回什么”，不负责：

- 提示词构造；
- 模型调用、超时和错误映射；
- 上下文加载；
- 业务状态写入。

出题和评价的模型输出都要先经过这里的严格校验，
再由工作流转换成内部协议 1.1 的隐藏输出结构。

长度上限直接复用 `contracts.agent_runtime` 的协议常量：
Go 会在协议边界再次校验，两侧不能各自维护一套数字。
"""

from typing import Literal, TypeAlias

from pydantic import (
    BaseModel,
    ConfigDict,
    Field,
    field_validator,
    model_validator,
)

from contracts.agent_runtime import (  # 复用协议 1.1 的隐藏输出结构和长度上限。
    MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
    MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
    MAX_REVIEW_OUTPUT_REASON_LENGTH,
    MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH,
    AgentReviewDifficulty,
    AgentReviewResult,
    AgentRuntimeReviewEvaluationOutput,
    AgentRuntimeReviewGenerationOutput,
)


# 冻结文档第 22 节：评分项最多 8 项，每项最多 500 字符。
MAX_REVIEW_GRADING_RULE_ITEM_COUNT = 8

MAX_REVIEW_GRADING_RULE_CRITERION_LENGTH = 500

# 一道复习题只针对一个知识点，模型最多回显 5 个相关知识点。
MAX_REVIEW_KNOWLEDGE_POINT_COUNT = 5

MAX_REVIEW_KNOWLEDGE_POINT_LENGTH = 200


ReviewQuestionType: TypeAlias = Literal[
    "calculation",
    "proof",
    "concept",
    "application",
]


class ReviewSchemaModel(BaseModel):
    """
    复习结构化输出的共同基类。

    extra="forbid"：
        模型多写一个字段就失败，不允许静默忽略。
    frozen=True：
        校验通过的结构在后续环节不能被改写。
    allow_inf_nan=False：
        拒绝 NaN 和无穷，避免污染评分和置信度。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        allow_inf_nan=False,
    )


def _reject_blank_text(
    value: str,
    field_name: str,
) -> str:
    """
    拒绝只包含空白字符的文本。

    这里不修改原文，保证模型返回的正文原样进入数据库。
    """
    if not value.strip():
        raise ValueError(
            f"{field_name} 不能为空"
        )

    return value


class ReviewGradingRuleItem(
    ReviewSchemaModel
):
    """
    一条评分项。

    criterion 是评分依据，points 是该依据的分值。
    两者都属于隐藏内容，只入库、不公开。
    """

    criterion: str = Field(
        min_length=1,
        max_length=(
            MAX_REVIEW_GRADING_RULE_CRITERION_LENGTH
        ),
    )

    points: float = Field(
        ge=0,
    )

    @field_validator("criterion")
    @classmethod
    def validate_criterion(
        cls,
        value: str,
    ) -> str:
        """评分依据不能只包含空白。"""
        return _reject_blank_text(
            value,
            "评分项描述",
        )


class ReviewGradingRules(
    ReviewSchemaModel
):
    """
    隐藏评分规则。

    version 固定为 1：模型可以省略，但写出其他版本即失败，
    这样 Go 入库的 JSONB 结构始终可解释。
    """

    version: Literal[1] = 1

    items: tuple[
        ReviewGradingRuleItem,
        ...,
    ] = Field(
        min_length=1,
        max_length=(
            MAX_REVIEW_GRADING_RULE_ITEM_COUNT
        ),
    )


class ReviewGenerationOutput(
    ReviewSchemaModel
):
    """
    review_generate 的模型输出。

    question_content 是唯一会公开的题面；
    standard_answer 和 grading_rules 由 Go 写入
    review_items 的隐藏字段，不得进入学生接口。
    """

    question_content: str = Field(
        min_length=1,
        max_length=(
            MAX_REVIEW_OUTPUT_QUESTION_LENGTH
        ),
    )

    question_type: ReviewQuestionType

    difficulty: AgentReviewDifficulty

    standard_answer: str = Field(
        min_length=1,
        max_length=(
            MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH
        ),
    )

    grading_rules: ReviewGradingRules

    knowledge_points: tuple[str, ...] = Field(
        min_length=1,
        max_length=(
            MAX_REVIEW_KNOWLEDGE_POINT_COUNT
        ),
    )

    @field_validator(
        "question_content",
        "standard_answer",
    )
    @classmethod
    def validate_output_text(
        cls,
        value: str,
    ) -> str:
        """题面和参考答案都不能只包含空白。"""
        return _reject_blank_text(
            value,
            "复习题目与参考答案",
        )

    @field_validator("knowledge_points")
    @classmethod
    def validate_knowledge_points(
        cls,
        value: tuple[str, ...],
    ) -> tuple[str, ...]:
        """
        知识点名称必须非空、不重复且长度可控。
        """
        for item in value:
            _reject_blank_text(item, "知识点")

            if (
                len(item)
                > MAX_REVIEW_KNOWLEDGE_POINT_LENGTH
            ):
                raise ValueError(
                    "单个知识点不能超过 "
                    f"{MAX_REVIEW_KNOWLEDGE_POINT_LENGTH}"
                    " 个字符"
                )

        if len(set(value)) != len(value):
            raise ValueError(
                "知识点不能重复"
            )

        return value

    def to_runtime_output(
        self,
    ) -> AgentRuntimeReviewGenerationOutput:
        """
        转换成内部协议 1.1 的隐藏出题结构。

        题型和知识点只在 Python 内部使用，
        协议里只保留题目、参考答案、评分规则和难度。
        """
        return AgentRuntimeReviewGenerationOutput(
            question=self.question_content,
            standard_answer=self.standard_answer,
            grading_rules=(
                self.grading_rules.model_dump(
                    mode="json"
                )
            ),
            difficulty=self.difficulty,
        )


class ReviewGenerationCheckIssue(ReviewSchemaModel):
    """一道候选题需要返修的具体原因。"""

    kind: Literal["unsolvable", "answer_incorrect", "rubric_mismatch"]
    detail: str = Field(min_length=1, max_length=400)

    @field_validator("detail")
    @classmethod
    def validate_detail(cls, value: str) -> str:
        return _reject_blank_text(value, "复习题校验说明")


class ReviewGenerationCheckOutput(ReviewSchemaModel):
    """出题 Checker 的内部结论，附带返修所需的最少信息。"""

    rubric_coverage: str = Field(min_length=1, max_length=400)
    verdict: Literal["pass", "revise"]
    issues: tuple[ReviewGenerationCheckIssue, ...] = Field(max_length=3)

    @field_validator("rubric_coverage")
    @classmethod
    def validate_rubric_coverage(cls, value: str) -> str:
        return _reject_blank_text(value, "等价解法评分核对")

    @model_validator(mode="after")
    def validate_verdict(self) -> "ReviewGenerationCheckOutput":
        if (self.verdict == "revise") != bool(self.issues):
            raise ValueError("通过时问题必须为空，返修时必须给出具体问题")
        return self


class ReviewEvaluationOutput(
    ReviewSchemaModel
):
    """
    review_evaluate 的模型输出。

    feedback 是面向学生的公开反馈；
    reason 是只入库、不对外返回的内部理由。
    """

    result: AgentReviewResult

    confidence: float = Field(
        ge=0,
        le=1,
    )

    feedback: str = Field(
        min_length=1,
        max_length=(
            MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH
        ),
    )

    reason: str = Field(
        max_length=(
            MAX_REVIEW_OUTPUT_REASON_LENGTH
        ),
    )

    @field_validator("feedback")
    @classmethod
    def validate_feedback(
        cls,
        value: str,
    ) -> str:
        """公开反馈不能只包含空白。"""
        return _reject_blank_text(
            value,
            "公开反馈",
        )

    def to_runtime_output(
        self,
    ) -> AgentRuntimeReviewEvaluationOutput:
        """转换成内部协议 1.1 的隐藏评价结构。"""
        return AgentRuntimeReviewEvaluationOutput(
            result=self.result,
            confidence=self.confidence,
            feedback=self.feedback,
            reason=self.reason,
        )
