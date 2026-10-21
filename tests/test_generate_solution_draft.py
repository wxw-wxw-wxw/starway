"""
结构化解答草稿生成节点测试。
"""

from agent.nodes.generate_solution_draft import (
    generate_solution_draft,
)
from agent.schemas import (
    AgentState,
    SolutionDraft,
    SolutionStep,
    SubjectType,
    EducationStage,
)
from agent.solvers.base import (
    SolutionDraftGenerationError,
)


class FakeSolutionDraftGenerator:
    """
    返回固定解答草稿的假生成器。
    """

    def __init__(
        self,
        draft: SolutionDraft,
    ):
        self.draft = draft
        self.received_question = None
        self.received_subject = None
        self.received_education_stage = None
        self.received_physics_model_context = None
    async def generate(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage,
        memory_context: str,
        knowledge_context: str,
        physics_model_context: str,
        calculation_context: str,
        conversation_state=None,
    ) -> SolutionDraft:
        self.received_question = question
        self.received_subject = subject

        self.received_education_stage = (
            education_stage
        )

        self.received_physics_model_context = (
            physics_model_context
        )

        return self.draft


class FailingSolutionDraftGenerator:
    """
    模拟解答草稿生成失败。
    """

    async def generate(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage:EducationStage,
        memory_context: str,
        knowledge_context: str,
        calculation_context: str,
        physics_model_context: str,
        conversation_state=None,
    ) -> SolutionDraft:
        raise SolutionDraftGenerationError(
            "模型输出不是合法的 SolutionDraft"
        )


async def test_generate_solution_draft_writes_state():
    """
    成功生成的草稿应写入 AgentState。
    """
    expected_draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算导数",
                expression_before="x**3",
                expression_after="3*x**2",
                justification="幂函数求导公式",
                verification_type="calculation",
                variable="x",
                operation="differentiate",
            )
        ],
        final_answer="f'(x)=3*x**2",
    )

    generator = FakeSolutionDraftGenerator(
        expected_draft
    )

    state = AgentState(
        username="student_a",
        subject="physics",
        education_stage="high",
        question="求 x³ 的导数",
        physics_model_context=(
            "使用规律：测试物理规律\n"
            "符号关系：y = x**3"
        ),
        calculation_context="精确结果：3*x**2",
    )

    result = await generate_solution_draft(
        state,
        generator=generator,
    )

    assert result is state
    assert result.solution_draft == expected_draft
    assert result.solution_generation_error is None
    assert generator.received_question == (
        "求 x³ 的导数"
    )
    assert generator.received_subject == "physics"
    assert (
    generator.received_education_stage
    == "high"
)
    assert (
        generator.received_physics_model_context
        == (
            "使用规律：测试物理规律\n"
            "符号关系：y = x**3"
        )
    )

async def test_generate_solution_draft_degrades_on_failure():
    """
    解答草稿生成失败时，应记录错误而不是抛出。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
    )

    result = await generate_solution_draft(
        state,
        generator=FailingSolutionDraftGenerator(),
    )

    assert result is state
    assert result.solution_draft is None
    assert result.solution_generation_error == (
        "模型输出不是合法的 SolutionDraft"
    )
