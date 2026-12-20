"""
Agent 数学任务提取节点测试。
"""

import pytest

from agent.nodes.extract_calculation import (
    extract_calculation_task,
)
from agent.schemas import AgentState,CalculationTask,QuestionPlan,SubjectType
from agent.extractors.base import MathTaskExtractionError
from services.token_budget import ContextBudgetExceeded

class FailingMathTaskExtractor:
    """
    模拟数学任务提取失败。
    """

    async def extract(
        self,
        *,
        question: str,
        subject:SubjectType,
        conversation_state=None,
    ) -> CalculationTask:
        raise MathTaskExtractionError(
            "模型返回的表达式不合法"
        )
    
class FakeMathTaskExtractor:
    """
    返回固定 CalculationTask 的假提取器。
    """

    def __init__(
        self,
        task: CalculationTask | None,
    ):
        self.task = task
        self.received_question = None
        self.received_subject = None

    async def extract(
        self,
        *,
        question: str,
        subject:SubjectType,
        conversation_state=None,
    ) -> CalculationTask | None :
        self.received_question = question
        self.received_subject = subject
        return self.task


async def test_extract_calculation_task_writes_task_to_state():
    """
    needs_calculation=True 时应调用提取器并写入任务。
    """
    expected_task = CalculationTask(
        operation="differentiate",
        expression="x**3 + 2*x",
        variable="x",
    )

    extractor = FakeMathTaskExtractor(
        expected_task
    )

    state = AgentState(
        username="student_a",
        question="求 x³+2x 的导数",
        subject="physics",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    result = await extract_calculation_task(
        state=state,
        extractor=extractor,
    )

    assert result is state
    assert extractor.received_subject == "physics"
    assert result.calculation_task == expected_task
    assert extractor.received_question == (
        "求 x³+2x 的导数"
    )


async def test_extract_calculation_task_skips_when_not_needed():
    """
    needs_calculation=False 时不应调用提取器。
    """
    expected_task = CalculationTask(
        operation="simplify",
        expression="x + x",
    )

    extractor = FakeMathTaskExtractor(
        expected_task
    )

    state = AgentState(
        username="student_a",
        question="什么是导数？",
        plan=QuestionPlan(
            question_type="concept",
            needs_retrieval=True,
            retrieval_target="concept",
            needs_calculation=False,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    result = await extract_calculation_task(
        state=state,
        extractor=extractor,
    )

    assert result.calculation_task is None
    assert extractor.received_question is None


async def test_extract_calculation_task_skips_without_plan():
    """
    没有 QuestionPlan 时暂时不执行数学任务提取。
    """
    extractor = FakeMathTaskExtractor(
        CalculationTask(
            operation="simplify",
            expression="x + x",
        )
    )

    state = AgentState(
        username="student_a",
        question="测试缺少计划",
        plan=None,
    )

    result = await extract_calculation_task(
        state=state,
        extractor=extractor,
    )

    assert result.calculation_task is None
    assert extractor.received_question is None

async def test_extract_calculation_task_degrades_on_failure():
    """
    数学任务提取失败时，应记录错误并继续工作流。
    """
    state = AgentState(
        username="student_a",
        question="求 x³ 的导数",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    result = await extract_calculation_task(
        state=state,
        extractor=FailingMathTaskExtractor(),
    )

    assert result is state
    assert result.calculation_task is None
    assert result.calculation_result is None
    assert result.calculation_error == (
        "模型返回的表达式不合法"
    )

async def test_extract_calculation_task_accepts_no_task():
    """
    Planner 判断最终需要计算，
    但当前没有可直接提取的数学任务时，
    应正常跳过而不是记录提取错误。
    """
    extractor = FakeMathTaskExtractor(
        None
    )

    state = AgentState(
        username="student_a",
        question=(
            "一辆汽车 2 小时行驶 120 千米，"
            "平均速度是多少？"
        ),
        subject="physics",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    result = await extract_calculation_task(
        state=state,
        extractor=extractor,
    )

    assert result is state
    assert result.calculation_task is None
    assert result.calculation_result is None
    assert result.calculation_error is None


async def test_extract_calculation_propagates_context_budget_rejection():
    class OverBudgetExtractor:
        async def extract(self, **kwargs):
            raise ContextBudgetExceeded("synthetic budget rejection")

    state = AgentState(
        username="student_a",
        question="求导",
        plan=QuestionPlan(
            question_type="calculation",
            needs_calculation=True,
            confidence=1.0,
        ),
    )

    with pytest.raises(ContextBudgetExceeded):
        await extract_calculation_task(state=state, extractor=OverBudgetExtractor())

    assert state.calculation_error is None
