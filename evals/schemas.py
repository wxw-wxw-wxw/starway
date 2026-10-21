"""
Agent Eval 使用的数据模型。

EvalCase 描述一道用于评测 Agent 的固定测试题，
包括输入条件、预期结果和评测元数据。
"""

from pydantic import BaseModel, Field
from typing import Literal

from agent.schemas import (
    EducationStage,
    SubjectType,
)

EvalTestCategory = Literal[
    "basic",
    "concept",
    "boundary",
    "fallback",
    "regression",
]

class EvalExpectedBehavior(BaseModel):
    """
    描述 EvalCase 对 Agent 执行路径的预期行为。

    所有字段均为可选：
    只有当前 case 真正关心某个行为时才声明，
    避免把每个测试都绑定到完整内部实现。
    """

    physics_model_created: bool | None = None

    calculation_task_created: bool | None = None

    calculation_extractor_used: bool | None = None

class EvalObservedBehavior(BaseModel):
    """
    描述一次 Eval 实际观察到的
    Agent 执行行为。

    这些字段来自 production
    AgentExecutionTrace 的投影，
    不直接暴露完整 AgentState。
    """

    physics_model_created: bool = False

    calculation_task_created: bool = False

    calculation_extractor_used: bool = False

class EvalCase(BaseModel):
    """
    单个 Agent Eval 测试用例。

    测试用例本身只描述输入和预期结果，
    不负责实际调用 Agent 或计算评分。
    """

    case_id: str = Field(
        min_length=1,
        description="测试用例唯一标识",
    )

    subject: SubjectType

    education_stage: EducationStage

    question: str = Field(
        min_length=1,
    )

    knowledge_point: str = Field(
        min_length=1,
    )

    expected_answer: str = Field(
        min_length=1,
    )

    needs_calculation: bool = False

    test_category: EvalTestCategory = (
        "basic"
    )

    expected_behavior: (
        EvalExpectedBehavior | None
    ) = None

    notes: str = ""

EvalRunStatus = Literal[
    "completed",
    "error",
]


class EvalResult(BaseModel):
    """
    单个 EvalCase 的 Agent 执行结果。

    当前记录：
    - Agent 是否成功完成；
    - 最终输出；
    - 实际执行行为；
    - 预期行为是否匹配。

    暂不负责判断最终答案是否正确。
    """

    case_id: str

    subject: SubjectType

    education_stage: EducationStage

    question: str

    expected_answer: str

    actual_answer: str = ""

    observed_behavior: EvalObservedBehavior = Field(
        default_factory=EvalObservedBehavior,
    )

    behavior_match: bool | None = None

    status: EvalRunStatus

    error_message: str = ""

