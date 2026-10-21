"""
Agent Runtime 请求到内部 AgentState 的适配器。

该模块只完成数据转换，不读取数据库、
不执行工作流，也不保存业务数据。
"""

from typing import Any

from agent.schemas import AgentState
from agent.vision_context import (  # 纯领域拼装，与传输协议无关。
    build_clarification_question,
    build_vision_question,
)
from contracts.agent_runtime import (
    AgentRuntimeRequest,
    AgentRuntimeVisionAnalysis,
)


VISION_PROJECTION_HEADER = (
    "【历史图片视觉投影；仅用于理解该轮问题，不代表本轮重新查看原图】"
)


def _history_user_content(turn: Any) -> str:
    """按固定格式把有界投影追加到对应的历史用户消息。

    纯文字轮次逐字符保留原正文；每条用户消息最多追加一次；助手消息
    永远不经过这里。只拼接状态与有界投影，完整分析 JSON、来源字段和
    图片地址都不进入普通历史。
    """
    content = turn.user_message.content
    vision_context = getattr(turn, "vision_context", None)
    if vision_context is None:
        return content
    projection = getattr(vision_context, "compact_projection", None)
    if not projection:
        return content
    return f"{content}\n\n{VISION_PROJECTION_HEADER}\n{projection}"


def build_history_messages(history: Any) -> list[dict[str, Any]]:
    """
    把 Runtime 历史轮次转换为核心工作流使用的消息字典。

    这是历史进入 AgentState 的唯一转换边界：两条适配路径必须共用它，
    不允许各自复制一套格式化逻辑，否则投影只会在其中一条路径生效。
    """
    messages: list[dict[str, Any]] = []
    for turn in history:
        user = turn.user_message
        assistant = turn.assistant_message
        messages.append(
            {
                "role": user.role,
                "content": _history_user_content(turn),
                "id": str(user.id) if getattr(user, "id", None) is not None else None,
                "version": getattr(user, "version", None),
                "sequence_number": getattr(user, "sequence_number", None),
                "status": getattr(user, "status", "completed"),
            }
        )
        messages.append(
            {
                "role": assistant.role,
                "content": assistant.content,
                "id": str(assistant.id) if getattr(assistant, "id", None) is not None else None,
                "version": getattr(assistant, "version", None),
                "sequence_number": getattr(assistant, "sequence_number", None),
                "status": getattr(assistant, "status", "completed"),
            }
        )
    return messages


def build_runtime_agent_state(
    request: AgentRuntimeRequest,
    *,
    context: Any | None = None,
    vision_analysis: AgentRuntimeVisionAnalysis | None = None,
) -> AgentState:
    """
    根据 Go 发来的内部请求创建 AgentState。

    request_id 必须原样进入 AgentState，
    用于关联 Go、Python 和数据库日志。

    vision_analysis 只在主线图片请求、且视觉分析状态为 sufficient 时
    传入。传入时把完整分析按确定性紧凑 JSON 注入一次：完整文本进入
    question，使规划、检索、工具、解题和验证都能看到视觉信息；
    同一份紧凑 JSON 另存 runtime_vision_context，供教师 System Prompt
    判断是否需要附加视觉证据规则。

    澄清继续（request.clarification_context 非空）时 question 由原问题、
    学生的澄清回答与本次结构化分析三段拼成：新的用户消息只有一句回答，
    只看它会让规划与解题丢掉题目本身。

    question 在构造 AgentState 之前定稿：先建状态再覆盖 question 会让
    同一份状态在构造前后承载两个不同的问题文本。

    不传入时 question 逐字符等于原始问题，
    runtime_vision_context 保持 None。
    """
    compact_analysis: str | None = None

    if vision_analysis is not None:
        # 只序列化一次并只注入一次：来源字段（模型名、提示词版本、
        # 持久化结构版本、repaired）不进入这里。
        compact_analysis = vision_analysis.model_dump_json(
            exclude_none=True
        )

    clarification = request.clarification_context

    if clarification is not None:
        if compact_analysis is None:
            # 执行器只在视觉结论为 sufficient、即已经拿到本次分析之后
            # 才创建 AgentState；走到这里说明调用方漏传了分析。宁可
            # 响亮失败，也不要用半截问题继续解题。
            raise ValueError("澄清继续缺少本次结构化图片分析")

        question = build_clarification_question(
            source_question=clarification.source_question_content,
            answer=clarification.answer_content,
            compact_analysis=compact_analysis,
        )
    elif compact_analysis is not None:
        question = build_vision_question(
            request.message.content,
            compact_analysis,
        )
    else:
        question = request.message.content

    state = AgentState(
        request_id=request.request_id,
        user_id=str(request.user.id),
        question=question,
        subject=request.conversation.subject,
        education_stage=(
            request.conversation.education_stage
        ),
    )

    if compact_analysis is not None:
        state.runtime_vision_context = compact_analysis

    if context is not None:
        # RuntimeContext 只读对象在这里转换为工作流需要的消息字典。
        # 转换边界保证核心工作流不依赖 asyncpg 或 Runtime 数据库对象。
        main_context = getattr(context, "main", None)
        if main_context is not None:
            state.history = build_history_messages(main_context.history)
            from agent.conversation_context import freeze_conversation_context

            state.conversation_context_snapshot = freeze_conversation_context(state)

    return state


def build_runtime_context_loader(
    context: Any,
):
    """
    将已经通过 Runtime 归属校验的上下文适配成核心工作流加载器。

    核心图会在问题规划之后调用该加载器；这里不再次查询数据库，
    避免一次运行因为两次读取看到不一致的数据。
    """

    async def load_context(state: AgentState) -> AgentState:
        loaded_state = build_runtime_agent_state_from_context(
            state,
            context,
        )
        return loaded_state

    return load_context


def build_runtime_agent_state_from_context(
    state: AgentState,
    context: Any,
) -> AgentState:
    """
    把已加载 Runtime 上下文写入核心 AgentState。

    这里刻意不读写 question 与 runtime_vision_context：
    历史加载发生在视觉上下文注入之后，一旦在此追加视觉 JSON 就会
    重复注入，一旦在此清空又会让系统提示词丢失视觉证据规则。
    """
    main_context = getattr(context, "main", None)
    if main_context is None:
        state.history = []
        state.memories = []
        state.runtime_context = None
        state.runtime_retrieval_candidates = []
        state.conversation_context_snapshot = None
        return state

    state.history = build_history_messages(main_context.history)
    from agent.conversation_context import freeze_conversation_context

    state.conversation_context_snapshot = freeze_conversation_context(state)
    state.memories = []
    state.runtime_context = main_context
    state.runtime_retrieval_candidates = list(
        getattr(main_context.retrieval_candidates, "items", ())
    )
    return state
