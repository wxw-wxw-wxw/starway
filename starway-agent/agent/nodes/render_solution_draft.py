"""
结构化解答草稿渲染节点。

该节点将 SolutionDraft 转换为确定性的 Markdown。
渲染失败时不会终止请求，而是保留自由文本回答降级路径。
"""

import logging

from agent.renderers.solution_markdown import (
    render_solution_draft,
)
from agent.schemas import AgentState


logger = logging.getLogger(__name__)


def render_solution_draft_node(
    state: AgentState,
) -> AgentState:
    """
    将 AgentState 中的 SolutionDraft 渲染为 Markdown。

    Args:
        state:
            已完成结构化解答草稿生成的 Agent 状态。

    Returns:
        AgentState:
            成功时写入 structured_answer_markdown；
            没有草稿或渲染失败时保持该字段为空，
            后续回答节点将执行原有自由文本降级路径。
    """
    # 每次执行前清除旧结果，避免重试时使用过期内容。
    state.structured_answer_markdown = None
    state.solution_render_error = None

    if state.solution_draft is None:
        return state

    try:
        markdown = render_solution_draft(
            state.solution_draft
        )

    except Exception as exc:
        # 不将草稿内容或底层异常写入状态。
        state.solution_render_error = (
            "结构化解答草稿渲染失败"
        )

        # 这里用标准库 logging：logger.exception 会把异常原文写进回溯，
        # 草稿正文可能夹在其中，所以只记类型名。
        logger.error(
            "结构化解答草稿渲染失败：request_id=%s 错误类型=%s",
            getattr(state, "request_id", None),
            type(exc).__name__,
        )

        return state

    if not markdown.strip():
        state.solution_render_error = (
            "结构化解答草稿渲染结果为空"
        )

        logger.warning(
            "结构化解答草稿渲染结果为空：request_id=%s",
            getattr(state, "request_id", None),
        )

        return state

    state.structured_answer_markdown = markdown

    logger.info(
        "结构化解答草稿渲染成功：request_id=%s length=%d",
        getattr(state, "request_id", None),
        len(markdown),
    )

    return state