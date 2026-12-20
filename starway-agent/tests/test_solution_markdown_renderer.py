"""
SolutionDraft Markdown Renderer 的单元测试。
"""

from agent.renderers.solution_markdown import (
    render_solution_draft,
)
from agent.schemas import (
    SolutionDraft,
    SolutionStep,
)


def test_render_calculation_step():
    """
    计算步骤应包含处理前表达式、处理后表达式和依据。
    """
    draft = SolutionDraft(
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

    markdown = render_solution_draft(draft)

    assert "## 解题过程" in markdown
    assert "### 第 1 步：计算多项式的导数" in markdown

    assert (
        "- **处理前：** `x**3 + 2*x`"
        in markdown
    )

    assert (
        "- **处理后：** `3*x**2 + 2`"
        in markdown
    )

    assert (
        "- **依据：** 幂函数求导公式和和函数求导法则"
        in markdown
    )

    assert "## 最终答案" in markdown
    assert "f'(x) = 3*x**2 + 2" in markdown


def test_render_logic_step_omits_expression_fields():
    """
    不包含数学表达式的逻辑步骤不应输出空占位内容。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="说明导数的几何意义",
                justification="导数表示函数图像切线的斜率",
                verification_type="logic",
            )
        ],
        final_answer="导数表示函数在某一点的瞬时变化率。",
    )

    markdown = render_solution_draft(draft)

    assert "说明导数的几何意义" in markdown
    assert "导数表示函数图像切线的斜率" in markdown

    assert "处理前" not in markdown
    assert "处理后" not in markdown
    assert "None" not in markdown


def test_render_multiple_steps_in_original_order():
    """
    多个步骤应按照 step_id 顺序渲染。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="写出原函数",
                justification="根据题目条件",
                verification_type="logic",
            ),
            SolutionStep(
                step_id=2,
                description="计算导数",
                expression_before="x**2",
                expression_after="2*x",
                justification="幂函数求导公式",
                verification_type="calculation",
                variable="x",
                operation="differentiate",
            ),
        ],
        final_answer="导数为 2*x。",
    )

    markdown = render_solution_draft(draft)

    first_step_index = markdown.index(
        "### 第 1 步"
    )

    second_step_index = markdown.index(
        "### 第 2 步"
    )

    assert first_step_index < second_step_index


def test_render_normalizes_multiline_step_text():
    """
    步骤标题和依据中的换行应压缩为空格。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="使用幂函数\n求导公式",
                justification="根据幂函数\n求导法则",
                verification_type="logic",
            )
        ],
        final_answer="测试答案",
    )

    markdown = render_solution_draft(draft)

    assert (
        "### 第 1 步：使用幂函数 求导公式"
        in markdown
    )

    assert (
        "- **依据：** 根据幂函数 求导法则"
        in markdown
    )


def test_render_escapes_expression_backticks():
    """
    表达式中的反引号不能破坏 Markdown 行内代码结构。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="展示测试表达式",
                expression_before="x`y",
                expression_after="z",
                justification="测试 Markdown 安全处理",
                verification_type="calculation",
                variable="x",
                operation="simplify",
            )
        ],
        final_answer="测试答案",
    )

    markdown = render_solution_draft(draft)

    assert "`x\\`y`" in markdown


def test_render_strips_final_answer_outer_whitespace():
    """
    最终答案首尾空白应被移除。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="解释问题",
                justification="测试依据",
                verification_type="logic",
            )
        ],
        final_answer="  最终答案内容  ",
    )

    markdown = render_solution_draft(draft)

    assert "最终答案内容" in markdown
    assert "  最终答案内容  " not in markdown


def test_render_result_ends_with_single_newline():
    """
    渲染结果应以一个换行结束。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="测试步骤",
                justification="测试依据",
                verification_type="logic",
            )
        ],
        final_answer="测试答案",
    )

    markdown = render_solution_draft(draft)

    assert markdown.endswith("\n")
    assert not markdown.endswith("\n\n")