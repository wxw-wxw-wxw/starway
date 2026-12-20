"""
结构化解答草稿渲染节点测试。
"""

from agent.nodes.render_solution_draft import (
    render_solution_draft_node,
)
from agent.schemas import (
    AgentState,
    SolutionDraft,
    SolutionStep,
)


def build_solution_draft() -> SolutionDraft:
    """
    创建测试使用的合法结构化解答草稿。
    """
    return SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算多项式的导数",
                expression_before="x**3 + 2*x",
                expression_after="3*x**2 + 2",
                justification=(
                    "幂函数求导公式和和函数求导法则"
                ),
                verification_type="calculation",
                variable="x",
                operation="differentiate",
            )
        ],
        final_answer="f'(x) = 3*x**2 + 2",
    )


def test_render_node_writes_markdown_to_state():
    """
    存在合法草稿时应写入 Markdown。
    """
    state = AgentState(
        username="student_a",
        question="求 x³+2x 的导数",
        solution_draft=build_solution_draft(),
    )

    result = render_solution_draft_node(state)

    assert result is state
    assert result.structured_answer_markdown is not None
    assert "## 解题过程" in (
        result.structured_answer_markdown
    )
    assert "3*x**2 + 2" in (
        result.structured_answer_markdown
    )
    assert result.solution_render_error is None


def test_render_node_skips_when_draft_is_missing():
    """
    没有结构化草稿时应保留自由文本降级路径。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    result = render_solution_draft_node(state)

    assert result.structured_answer_markdown is None
    assert result.solution_render_error is None


def test_render_node_clears_stale_markdown():
    """
    没有新草稿时不能继续使用旧 Markdown。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=None,
        structured_answer_markdown="旧的解答内容",
        solution_render_error="旧错误",
    )

    result = render_solution_draft_node(state)

    assert result.structured_answer_markdown is None
    assert result.solution_render_error is None