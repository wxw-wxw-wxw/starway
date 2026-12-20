"""
Physics Modeling Node 单元测试。

这里只测试：
PhysicsModeler
→ AgentState

不调用真实模型 API，
也不测试 Workflow Routing。
"""

import pytest

from agent.modelers.base import (
    PhysicsModelingError,
)
from services.token_budget import ContextBudgetExceeded
from agent.nodes.model_physics_problem import (
    model_physics_problem,
)
from agent.schemas import (
    AgentState,
    PhysicsModel,
    PhysicsQuantity,
    QuestionPlan,
    RetrievedDocument,
)


def build_calculation_plan() -> QuestionPlan:
    """
    构造需要确定性计算的测试计划。
    """
    return QuestionPlan(
        question_type="calculation",
        needs_retrieval=True,
        retrieval_target="formula",
        needs_calculation=True,
        needs_verification=True,
        confidence=0.95,
    )


def build_average_speed_model() -> PhysicsModel:
    """
    构造合法的平均速度 PhysicsModel。
    """
    return PhysicsModel(
        known_quantities=[
            PhysicsQuantity(
                name="distance",
                symbol="s",
                value="120",
                unit="km",
            ),
            PhysicsQuantity(
                name="time",
                symbol="t",
                value="2",
                unit="h",
            ),
        ],
        target_quantity=PhysicsQuantity(
            name="average_speed",
            symbol="v",
            value=None,
            unit="km/h",
        ),
        law_name="average speed definition",
        law_expression="v = s / t",
        applicability_reason=(
            "已知总路程和总时间，"
            "可以使用平均速度定义。"
        ),
        substitution_expression=(
            "v = 120 / 2"
        ),
        calculation_expression="120 / 2",
    )


class FakePhysicsModeler:
    """
    返回固定 PhysicsModel 的可观察 Fake。
    """

    def __init__(
        self,
        physics_model: PhysicsModel | None,
    ):
        self.physics_model = physics_model

        self.received_question = None
        self.received_education_stage = None
        self.received_knowledge_context = None

    async def model(
        self,
        *,
        question: str,
        education_stage,
        knowledge_context: str,
        conversation_state=None,
    ) -> PhysicsModel | None:
        """
        记录调用参数并返回固定结果。
        """
        self.received_question = question
        self.received_education_stage = (
            education_stage
        )
        self.received_knowledge_context = (
            knowledge_context
        )

        return self.physics_model


class FailingPhysicsModeler:
    """
    模拟可预期的 Physics Modeling 失败。
    """

    async def model(
        self,
        *,
        question: str,
        education_stage,
        knowledge_context: str,
        conversation_state=None,
    ) -> PhysicsModel | None:
        raise PhysicsModelingError(
            "模型返回非法 PhysicsModel"
        )


class UnexpectedFailingPhysicsModeler:
    """
    模拟未预期内部异常。
    """

    async def model(
        self,
        *,
        question: str,
        education_stage,
        knowledge_context: str,
        conversation_state=None,
    ) -> PhysicsModel | None:
        raise RuntimeError(
            "unexpected failure"
        )


async def test_model_physics_problem_writes_model_to_state():
    """
    物理计算题建模成功后，
    PhysicsModel 应写回 AgentState。
    """
    expected_model = (
        build_average_speed_model()
    )

    modeler = FakePhysicsModeler(
        expected_model
    )

    state = AgentState(
        username="student_a",
        question=(
            "一辆汽车 2 小时行驶 120 千米，"
            "平均速度是多少？"
        ),
        subject="physics",
        education_stage="middle",
        plan=build_calculation_plan(),
    )

    result = await model_physics_problem(
        state=state,
        modeler=modeler,
    )

    assert result is state

    assert (
        result.physics_model
        == expected_model
    )

    assert (
        result.physics_modeling_error
        is None
    )

    assert modeler.received_question == (
        "一辆汽车 2 小时行驶 120 千米，"
        "平均速度是多少？"
    )

    assert (
        modeler.received_education_stage
        == "middle"
    )


async def test_model_physics_problem_builds_knowledge_context():
    """
    Modeler 应收到 RAG 已检索文档形成的
    统一 knowledge_context。
    """
    modeler = FakePhysicsModeler(
        build_average_speed_model()
    )

    state = AgentState(
        username="student_a",
        question="求平均速度",
        subject="physics",
        plan=build_calculation_plan(),
        retrieved_documents=[
            RetrievedDocument(
                content="平均速度等于总路程除以总时间。"
            ),
            RetrievedDocument(
                content="平均速度公式为 v=s/t。"
            ),
        ],
    )

    result = await model_physics_problem(
        state=state,
        modeler=modeler,
    )

    expected_context = (
        "平均速度等于总路程除以总时间。"
        "\n\n"
        "平均速度公式为 v=s/t。"
    )

    assert (
        result.knowledge_context
        == expected_context
    )

    assert (
        modeler.received_knowledge_context
        == expected_context
    )


async def test_model_physics_problem_accepts_no_model():
    """
    PhysicsModeler 返回 None 是合法状态，
    不应记录建模错误。
    """
    modeler = FakePhysicsModeler(
        None
    )

    state = AgentState(
        username="student_a",
        question="什么是惯性？",
        subject="physics",
        plan=build_calculation_plan(),
    )

    result = await model_physics_problem(
        state=state,
        modeler=modeler,
    )

    assert result.physics_model is None

    assert (
        result.physics_modeling_error
        is None
    )


async def test_model_physics_problem_degrades_on_modeling_error():
    """
    可预期的 PhysicsModelingError
    应写入状态并安全降级。
    """
    state = AgentState(
        username="student_a",
        question="测试物理建模失败",
        subject="physics",
        plan=build_calculation_plan(),
    )

    result = await model_physics_problem(
        state=state,
        modeler=FailingPhysicsModeler(),
    )

    assert result.physics_model is None

    assert result.physics_modeling_error == (
        "模型返回非法 PhysicsModel"
    )


async def test_model_physics_problem_degrades_on_unexpected_error():
    """
    未预期异常不能泄露内部异常详情，
    应转换成安全错误状态。
    """
    state = AgentState(
        username="student_a",
        question="测试未预期错误",
        subject="physics",
        plan=build_calculation_plan(),
    )

    result = await model_physics_problem(
        state=state,
        modeler=(
            UnexpectedFailingPhysicsModeler()
        ),
    )

    assert result.physics_model is None

    assert result.physics_modeling_error == (
        "Physics Modeling 发生未预期错误"
    )


async def test_model_physics_problem_propagates_context_budget_rejection():
    class OverBudgetModeler:
        async def model(self, **kwargs):
            raise ContextBudgetExceeded("synthetic budget rejection")

    state = AgentState(
        username="student_a",
        question="求平均速度",
        subject="physics",
        plan=build_calculation_plan(),
    )

    with pytest.raises(ContextBudgetExceeded):
        await model_physics_problem(state=state, modeler=OverBudgetModeler())

    assert state.physics_modeling_error is None


async def test_model_physics_problem_skips_non_physics_subject():
    """
    非物理问题即使 Planner 认为需要计算，
    也不能调用 PhysicsModeler。
    """
    modeler = FakePhysicsModeler(
        build_average_speed_model()
    )

    state = AgentState(
        username="student_a",
        question="求 x 的导数",
        subject="math",
        plan=build_calculation_plan(),
    )

    result = await model_physics_problem(
        state=state,
        modeler=modeler,
    )

    assert result.physics_model is None
    assert modeler.received_question is None


async def test_model_physics_problem_skips_when_calculation_not_needed():
    """
    物理概念题不需要计算时，
    不应调用 PhysicsModeler。
    """
    modeler = FakePhysicsModeler(
        build_average_speed_model()
    )

    state = AgentState(
        username="student_a",
        question="什么是惯性？",
        subject="physics",
        plan=QuestionPlan(
            question_type="concept",
            needs_retrieval=True,
            retrieval_target="concept",
            needs_calculation=False,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    result = await model_physics_problem(
        state=state,
        modeler=modeler,
    )

    assert result.physics_model is None
    assert modeler.received_question is None
