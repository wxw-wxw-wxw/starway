"""
SolutionDraft 的确定性 Markdown Renderer。

该模块只渲染用户可见的结构化解答步骤，
不会生成或补充新的推理内容。
"""

from agent.schemas import SolutionDraft


def render_solution_draft(
    draft: SolutionDraft,
) -> str:
    """
    将 SolutionDraft 渲染为用户可读的 Markdown。

    Args:
        draft:
            已经通过 Pydantic 校验的结构化解答草稿。

    Returns:
        str:
            包含解题步骤和最终答案的 Markdown 文本。

    Notes:
        Renderer 不调用大模型，不执行数学计算，
        也不会修改或补充 SolutionDraft 中不存在的内容。
    """
    lines: list[str] = [
        "## 解题过程",
        "",
    ]

    for step in draft.steps:
        description = _normalize_single_line(
            step.description
        )

        justification = _normalize_single_line(
            step.justification
        )

        lines.append(
            f"### 第 {step.step_id} 步：{description}"
        )
        lines.append("")

        if step.expression_before:
            lines.append(
                "- **处理前：** "
                + _render_inline_code(
                    step.expression_before
                )
            )

        if step.expression_after:
            lines.append(
                "- **处理后：** "
                + _render_inline_code(
                    step.expression_after
                )
            )

        lines.append(
            f"- **依据：** {justification}"
        )
        lines.append("")

    lines.extend(
        [
            "## 最终答案",
            "",
            draft.final_answer.strip(),
        ]
    )

    # 统一以一个换行结尾，方便 SSE、日志和文件输出处理。
    return "\n".join(lines).strip() + "\n"


def _normalize_single_line(
    value: str,
) -> str:
    """
    将标题或列表文本压缩为单行。

    模型偶尔可能在 description 或 justification 中返回换行。
    Renderer 将连续空白压缩为一个空格，避免破坏 Markdown 结构。
    """
    return " ".join(value.split())


def _render_inline_code(
    value: str,
) -> str:
    """
    将数学表达式渲染为 Markdown 行内代码。

    表达式中的换行会被压缩。反引号会进行转义，
    避免模型输出意外破坏 Markdown 结构。
    """
    normalized = _normalize_single_line(value)
    escaped = normalized.replace("`", "\\`")

    return f"`{escaped}`"