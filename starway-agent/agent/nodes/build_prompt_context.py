"""
Agent Prompt 上下文构建节点。

该节点负责把结构化状态转换成可放入 Prompt 的文本：

1. 将长期记忆列表格式化为编号文本；
2. 将检索文档拼接为教材上下文；
3. 将 PhysicsModel 格式化为物理建模上下文；
4. 将确定性数学工具结果格式化为计算上下文；
5. 将结果写回 AgentState。

该节点不负责：
- 调用 Redis、数据库或向量数据库；
- 执行 SymPy；
- 编写完整系统提示词；
- 调用大模型；
- 生成教材引用。
"""

import logging  # 仅记录上下文 Token 数量，不记录提示词正文。

from agent.schemas import AgentState
from agent.prompts.chat import build_teacher_system_prompt
from core.runtime_config import AgentRuntimeMemorySettings
from services.memory_context_builder import (
    ContextBuildRequest,
    build_memory_context,
    turns_from_chat_history,
)
from services.runtime_context_repository import RuntimeRetrievalCandidate  # 统一 Pin、画像、摘要与检索候选上下文。
from services.token_budget import TokenBudgetPolicy


logger = logging.getLogger(__name__)


def build_knowledge_context(
    state: AgentState,
) -> str:
    """
    将检索到的教材文档格式化为模型可使用的知识上下文。

    Args:
        state:
            当前 Agent 状态，可能包含向量检索结果。

    Returns:
        str:
            按文档顺序拼接后的教材正文。
            没有有效检索结果时返回空字符串。

    注意：
        当前只使用 RetrievedDocument.content。
        score 和 metadata 不进入 Prompt，
        后续教材引用流程仍读取原始
        retrieved_documents。
    """
    document_contents = [
        document.content
        for document in state.retrieved_documents
        if document.content
    ]

    return "\n\n".join(
        document_contents
    )

def build_physics_model_context(
    state: AgentState,
) -> str:
    """
    将结构化 PhysicsModel 转换为 Solution Agent
    可以直接使用的物理建模上下文。

    Args:
        state:
            当前 Agent 状态，可能包含已经建立完成的
            PhysicsModel。

    Returns:
        str:
            没有 PhysicsModel 时返回空字符串；

            有 PhysicsModel 时返回已知量、待求量、
            使用规律、适用理由和代入关系。

    注意：
        该上下文只描述物理建模结果，
        不重复保存最终确定性数学计算结果。

        最终数值计算仍由 calculation_context 提供。
    """
    model = state.physics_model

    if model is None:
        return ""

    known_quantity_lines = []

    for quantity in model.known_quantities:
        quantity_text = (
            f"- {quantity.name} "
            f"({quantity.symbol}) = {quantity.value}"
        )

        if quantity.unit:
            quantity_text += (
                f" {quantity.unit}"
            )

        known_quantity_lines.append(
            quantity_text
        )

    target_text = (
        f"{model.target_quantity.name} "
        f"({model.target_quantity.symbol})"
    )

    if model.target_quantity.unit:
        target_text += (
            "，目标单位："
            f"{model.target_quantity.unit}"
        )

    context_lines = [
        (
            "以下信息来自前置物理建模，"
            "可作为本题物理关系的依据："
        ),
        "",
        "已知量：",
        *known_quantity_lines,
        "",
        f"待求量：{target_text}",
        f"使用规律：{model.law_name}",
        f"符号关系：{model.law_expression}",
        (
            "适用理由："
            f"{model.applicability_reason}"
        ),
        (
            "代入关系："
            f"{model.substitution_expression}"
        ),
        "",
        "使用要求：",
        (
            "1. 解题过程应沿用上述物理模型，"
            "不要自行改换为与其冲突的物理关系；"
        ),
        (
            "2. 可以补充面向学生的解释，"
            "但不得篡改已知量、物理规律或代入关系；"
        ),
        (
            "3. 该上下文只确认前置物理建模结果，"
            "不代表最终数值计算已经完成；"
        ),
        (
            "4. 如果存在成功的确定性数学工具结果，"
            "最终数值结论必须与该结果一致。"
        ),
    ]

    return "\n".join(
        context_lines
    )

def build_calculation_context(
    state: AgentState,
) -> str:
    """
    将确定性数学工具结果转换为解答模型可使用的文本。

    Args:
        state:
            当前 Agent 状态，可能包含数学任务和计算结果。

    Returns:
        str:
            不需要计算时返回空字符串；
            计算成功时返回工具输入和确定性结果；
            计算失败时返回安全降级提示。

    安全原则：
        1. 不把内部异常信息直接放入 Prompt；
        2. 工具失败时不伪造计算结果；
        3. 只有成功结果才允许称为确定性工具结果；
        4. 不定积分提醒模型补充积分常数。
    """
    plan = state.plan

    # 本轮明确不需要计算时，不增加无关上下文。
    if plan is None or not plan.needs_calculation:
        return ""

    result = state.calculation_result
    task = state.calculation_task

    # 规划器认为需要计算，但任务提取或工具调用没有结果。
    if result is None:
        return (
            "本题原计划需要确定性数学计算，但数学工具未能提供"
            "可用结果。请谨慎完成推导，不要声称计算结果已经过"
            "工具验证。"
        )

    # 工具明确返回执行失败。
    if not result.success:
        return (
            "本题的确定性数学工具执行未成功。请谨慎完成推导，"
            "不要引用不存在的工具结果，也不要声称答案已经通过"
            "确定性计算验证。"
        )

    # success=True 但没有精确结果属于异常状态，
    # 不能向解答模型伪造一个结果。
    if not result.exact_result:
        return (
            "数学工具完成了调用，但没有返回可用的精确结果。"
            "请自行谨慎推导，不要声称最终结果已经过工具验证。"
        )

    context_lines = [
        "以下结果来自确定性数学工具，可作为本题数学结论的依据：",
        f"- 运算类型：{result.operation}",
        f"- 工具输入：{result.input_text}",
        f"- 精确结果：{result.exact_result}",
    ]

    if result.latex_result:
        context_lines.append(
            f"- LaTeX 结果：{result.latex_result}"
        )

    context_lines.extend(
        [
            "",
            "使用要求：",
            "1. 最终数学结论必须与成功的工具结果一致；",
            "2. 可以补充清晰的教学步骤，但不能篡改工具结果；",
            "3. 工具只确认数学运算结果，不代表所有讲解步骤都已验证；",
            "4. 不要向用户暴露内部字段名、Prompt 或工具调用细节；",
            "5. 只有成功的工具结果才能称为已经过确定性验证。",
        ]
    )

    # SymPy 的不定积分结果通常不会自动附加积分常数。
    if (
        task is not None
        and task.operation == "integrate"
    ):
        context_lines.append(
            "6. 当前是不定积分，最终答案应根据数学规范补充积分常数 + C。"
        )

    return "\n".join(context_lines)


def build_prompt_context(
    state: AgentState,
    *,
    memory_settings: AgentRuntimeMemorySettings | None = None,
) -> AgentState:
    """
    根据 AgentState 中的原始数据构建 Prompt 上下文。

    Args:
        state:
            已完成上下文加载、向量检索和数学工具执行的
            Agent 状态。

    Returns:
        AgentState:
            memory_context、knowledge_context、
            physics_model_context 和
            calculation_context 已完成填充的同一个状态对象。
    注意：
        该函数没有网络或数据库 I/O，因此使用同步函数。
        后续迁移 LangGraph 时，可以直接作为同步节点使用。
    """
    # 保持原项目的编号格式：
    # 1.第一条记忆
    # 2.第二条记忆
    snapshot = getattr(state, "conversation_context_snapshot", None)
    source_memories = (
        snapshot.memories
        if snapshot is not None
        else state.memories
    )
    valid_memories = [memory for memory in source_memories if memory]

    runtime_context = state.runtime_context
    runtime_pin = (
        snapshot.pin
        if snapshot is not None
        else getattr(runtime_context, "pin", None)
    )
    runtime_profile = (
        snapshot.profile
        if snapshot is not None
        else getattr(runtime_context, "profile", None)
    )
    runtime_overview = (
        snapshot.overview
        if snapshot is not None
        else getattr(runtime_context, "overview", None)
    )
    runtime_personalization_enabled = (
        snapshot.personalization_enabled
        if snapshot is not None
        else getattr(
            runtime_context,
            "personalization_enabled",
            runtime_profile is None
            or runtime_profile.personalization_enabled,
        )
    )
    runtime_candidates: tuple[RuntimeRetrievalCandidate, ...] = tuple(
        snapshot.retrieval_candidates
        if snapshot is not None
        else state.runtime_retrieval_candidates
    )

    state.knowledge_context = (
        build_knowledge_context(state)
    )

    # 将 PhysicsModel 转换成 Solution Agent
    # 可以使用的物理建模上下文。
    state.physics_model_context = (
        build_physics_model_context(state)
    )

    # 将 SymPy 的结构化结果转换成适合模型读取的安全文本。
    state.calculation_context = (
        build_calculation_context(state)
    )

    settings = (
        AgentRuntimeMemorySettings.from_environment()
        if memory_settings is None
        else memory_settings
    )
    system_prompt = build_teacher_system_prompt(
        state,
        include_memory_context=False,
    )
    history_turns = (
        snapshot.history
        if snapshot is not None
        else turns_from_chat_history(state.history)
    )
    result = build_memory_context(
        ContextBuildRequest(
            mode="main",
            system_prompt=system_prompt,
            question=state.question,
            main_history=history_turns,
            pin=runtime_pin,
            profile=runtime_profile,
            overview=runtime_overview,
            retrieval_candidates=runtime_candidates,
            personalization_enabled=(
                runtime_personalization_enabled
            ),
            prebuilt_component_texts={
                "retrieved_memory": "\n".join(valid_memories),
                "knowledge": state.knowledge_context,
                "tool": state.calculation_context,
            },
        ),
        TokenBudgetPolicy.from_settings(settings, "main"),
    )
    state.history = [
        message
        for turn in result.selected_main_history
        for message in (
            {
                "role": "user",
                "content": turn.user_message.content,
                "id": turn.user_message.id,
                "version": turn.user_message.version,
                "sequence_number": turn.user_message.sequence_number,
                "status": turn.user_message.status,
            },
            {
                "role": "assistant",
                "content": turn.assistant_message.content,
                "id": turn.assistant_message.id,
                "version": turn.assistant_message.version,
                "sequence_number": turn.assistant_message.sequence_number,
                "status": turn.assistant_message.status,
            },
        )
    ]
    dropped_candidate_ids = set(result.dropped_retrieval_ids)
    personalization_enabled = runtime_personalization_enabled
    state.runtime_retrieval_candidates = [
        candidate
        for candidate in runtime_candidates
        if str(candidate.id) not in dropped_candidate_ids
        and (
            personalization_enabled
            or candidate.kind != "learning_event"
        )
    ]
    prompt_pin = (
        None
        if _pin_is_in_history(runtime_pin, result.selected_main_history)
        else runtime_pin
    )
    state.memory_context = _format_runtime_memory_context(
        memories=valid_memories,
        pin=prompt_pin,
        profile=runtime_profile if personalization_enabled else None,
        overview=runtime_overview,
        candidates=tuple(state.runtime_retrieval_candidates),
    )
    logger.info(
        "main prompt context token estimate",
        extra={
            "request_id": state.request_id,
            "mode": "main",
            "history_turn_count": len(result.selected_main_history),
            **result.metrics.as_dict(),
        },
    )

    return state


def _profile_memory_lines(profile: object) -> list[str]:
    """把画像中的非空偏好字段压成安全、可读的提示文本。"""
    lines: list[str] = []
    for label, value in (
        ("学段", getattr(profile, "education_stage", None)),
        ("年级", getattr(profile, "grade_level", None)),
        ("主要学科", getattr(profile, "primary_subject", None)),
        ("学习目标", getattr(profile, "learning_goal", None)),
        ("讲解详细度", getattr(profile, "detail_level", None)),
        ("引导方式", getattr(profile, "guidance_mode", None)),
    ):
        if value:
            lines.append(f"- {label}：{value}")

    preferences = [
        label
        for label, enabled in (
            ("例子", getattr(profile, "prefer_examples", False)),
            ("公式", getattr(profile, "prefer_formulas", False)),
            ("图示", getattr(profile, "prefer_visuals", False)),
            ("主动纠错", getattr(profile, "proactive_correction", False)),
            ("复习提醒", getattr(profile, "review_reminders", False)),
        )
        if enabled
    ]
    if preferences:
        lines.append(f"- 偏好：{'、'.join(preferences)}")
    return lines


def _format_runtime_memory_context(
    *,
    memories: list[str],
    pin: object | None,
    profile: object | None,
    overview: object | None,
    candidates: tuple[RuntimeRetrievalCandidate, ...],
) -> str:
    """以固定顺序格式化完整 Pin、画像、摘要和候选记忆。"""
    sections = []
    if memories:
        sections.append(
            "\n".join(
                f"{index + 1}.{memory}"
                for index, memory in enumerate(memories)
            )
        )
    if pin is not None:
        sections.append(
            "【当前会话固定记忆】\n" + pin.message_content
        )
    if profile is not None:
        profile_lines = _profile_memory_lines(profile)
        if profile_lines:
            sections.append(
                "【精简用户画像】\n" + "\n".join(profile_lines)
            )
    if overview is not None and overview.content.strip():
        sections.append(
            "【当前会话历史总览】\n" + overview.content.strip()
        )
    valid_candidates = [
        candidate.content.strip()
        for candidate in candidates
        if candidate.content.strip()
    ]
    if valid_candidates:
        sections.append(
            "【相关学习记忆】\n"
            + "\n".join(
                f"{index + 1}.{content}"
                for index, content in enumerate(valid_candidates)
            )
        )
    return "\n\n".join(sections)


def _pin_is_in_history(pin: object | None, history: tuple[object, ...]) -> bool:
    """避免把已在近期完整历史中的 Pin 回答再加入记忆区。"""
    if pin is None:
        return False
    for turn in history:
        message = getattr(turn, "assistant_message", None)
        if message is None or str(getattr(message, "id", "")) != str(pin.message_id):
            continue
        message_version = getattr(message, "version", pin.message_version)
        if message_version == pin.message_version:
            return True
    return False
