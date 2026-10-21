"""主线和旁路共用的完整消息构建、去重与预算控制。"""

from dataclasses import dataclass, field  # 定义不可变输入、输出和来源片段。
from typing import Any, Literal, Mapping, Sequence  # 描述 Runtime DTO 与统一消息结构。

from services.runtime_context_repository import (
    RuntimeLearningProfile,
    RuntimeOverviewSummary,
    RuntimePinnedMemory,
    RuntimeRetrievalCandidate,
)
from services.token_budget import (
    ContextBudgetExceeded,
    ContextMode,
    TokenBudgetPolicy,
    TokenUsageMetrics,
    ensure_physical_window,
    estimate_message_tokens,
    estimate_messages_tokens,
    estimate_text_tokens,
)


@dataclass(frozen=True)
class ContextMessage:
    """可用于旧 AgentState 历史的通用消息 DTO。"""

    role: Literal["user", "assistant"]

    content: str

    id: str | None = None

    version: int | None = None

    sequence_number: int | None = None

    status: str = "completed"


@dataclass(frozen=True)
class ContextTurn:
    """一组完整的成功问答轮次；从不拆开预算或输出。"""

    user_message: Any

    assistant_message: Any


@dataclass(frozen=True)
class ContextBuildRequest:
    """构建主线或旁路模型输入所需的全部结构化上下文。"""

    mode: ContextMode

    system_prompt: str

    question: str

    main_history: Sequence[Any] = ()

    side_history: Sequence[Any] = ()

    anchor_message: Any | None = None

    pin: RuntimePinnedMemory | None = None

    profile: RuntimeLearningProfile | None = None

    overview: RuntimeOverviewSummary | None = None

    overview_context: str = ""

    retrieval_candidates: Sequence[RuntimeRetrievalCandidate] = ()

    tool_contexts: Sequence[str] = ()

    knowledge_context: str = ""

    additional_contexts: Mapping[str, str] = field(
        default_factory=dict
    )

    personalization_enabled: bool = True

    prebuilt_component_texts: Mapping[str, str] = field(
        default_factory=dict
    )


@dataclass(frozen=True)
class ContextBuildResult:
    """供模型调用的消息、保留轮次和无正文 Token 指标。"""

    messages: tuple[dict[str, str], ...]

    selected_main_history: tuple[Any, ...]

    selected_side_history: tuple[Any, ...]

    dropped_retrieval_ids: tuple[str, ...]

    metrics: TokenUsageMetrics


def turns_from_chat_history(
    history: Sequence[Any],
) -> tuple[ContextTurn, ...]:
    """把兼容旧 Runtime 的 user/assistant 字典配成完整轮次。"""
    turns: list[ContextTurn] = []
    pending_user: Mapping[str, Any] | None = None

    for message in history:
        if not isinstance(message, Mapping):
            continue
        role = message.get("role")
        content = message.get("content")
        if not isinstance(content, str) or not content.strip():
            continue
        if role == "user":
            pending_user = message
            continue
        if role == "assistant" and pending_user is not None:
            turns.append(
                ContextTurn(
                    user_message=_message_from_mapping(pending_user),
                    assistant_message=_message_from_mapping(message),
                )
            )
            pending_user = None

    return tuple(turns)


def build_memory_context(
    request: ContextBuildRequest,
    policy: TokenBudgetPolicy,
) -> ContextBuildResult:
    """统一拼装主线和旁路上下文并执行软、硬及物理窗口检查。"""
    if request.mode != policy.mode:
        raise ValueError("上下文模式与 Token 预算模式不一致")

    personalization_enabled = request.personalization_enabled
    profile = request.profile if personalization_enabled else None
    candidates = [
        item
        for item in request.retrieval_candidates
        if personalization_enabled or item.kind != "learning_event"
    ]
    main_history = _select_recent_history(
        request.main_history,
        limit=policy.recent_turn_limit,
        soft_limit=policy.recent_soft_limit_tokens,
        hard_limit=policy.recent_hard_limit_tokens,
        overview=request.overview,
        mode=request.mode,
        pin=request.pin,
    )
    side_history = _select_recent_history(
        request.side_history,
        limit=policy.recent_turn_limit,
        soft_limit=(
            policy.recent_soft_limit_tokens
            if request.mode == "side"
            else 0
        ),
        hard_limit=(
            min(5_000, policy.hard_limit_tokens)
            if request.mode == "side"
            else 0
        ),
        overview=request.overview,
        mode=request.mode,
        pin=request.pin,
    )
    dropped_retrieval_ids: list[str] = []

    while True:
        messages, metrics = _assemble_messages(
            request=request,
            policy=policy,
            main_history=main_history,
            side_history=side_history,
            profile=profile,
            candidates=candidates,
        )
        non_pin_tokens = max(
            0,
            metrics.total_input_tokens - metrics.pinned_tokens,
        )
        if non_pin_tokens <= policy.soft_limit_tokens:
            break

        if candidates:
            candidate = min(
                candidates,
                key=lambda item: (
                    float(item.score),
                    str(item.id),
                ),
            )
            candidates.remove(candidate)
            dropped_retrieval_ids.append(str(candidate.id))
            continue

        if side_history:
            side_history = side_history[1:]
            continue

        if len(main_history) > 1:
            main_history = main_history[1:]
            continue

        break

    non_pin_tokens = max(
        0,
        metrics.total_input_tokens - metrics.pinned_tokens,
    )
    if non_pin_tokens > policy.hard_limit_tokens:
        raise ContextBudgetExceeded(
            "必要上下文超过应用硬预算，无法安全生成回答",
            code="context_budget_exceeded",
        )

    ensure_physical_window(
        total_input_tokens=metrics.total_input_tokens,
        policy=policy,
        has_pin=request.pin is not None,
    )
    return ContextBuildResult(
        messages=tuple(messages),
        selected_main_history=tuple(main_history),
        selected_side_history=tuple(side_history),
        dropped_retrieval_ids=tuple(dropped_retrieval_ids),
        metrics=metrics,
    )


def _assemble_messages(
    *,
    request: ContextBuildRequest,
    policy: TokenBudgetPolicy,
    main_history: Sequence[Any],
    side_history: Sequence[Any],
    profile: RuntimeLearningProfile | None,
    candidates: Sequence[RuntimeRetrievalCandidate],
) -> tuple[list[dict[str, str]], TokenUsageMetrics]:
    system_sections = [request.system_prompt.strip()]
    component_tokens = {
        "profile": 0,
        "overview": 0,
        "pinned": 0,
        "retrieved_memory": 0,
        "tool": 0,
        "knowledge": 0,
        "anchor": 0,
    }

    pin = request.pin
    pin_message_id = str(pin.message_id) if pin is not None else None
    pin_version = pin.message_version if pin is not None else None
    main_contains_pin = (
        _history_contains_known_pin_version(
            main_history,
            pin_message_id,
            pin_version,
        )
        or _history_contains_exact_pin_content(
            main_history,
            pin_message_id,
            pin.message_content if pin is not None else None,
        )
    )
    side_contains_pin = _history_contains_known_pin_version(
        side_history,
        pin_message_id,
        pin_version,
    )
    anchor_is_pin = _same_identity(
        request.anchor_message,
        pin_message_id,
        pin_version,
    )
    pin_in_history = main_contains_pin or side_contains_pin

    if pin is not None and not pin_in_history:
        pin_section = (
            "【当前会话固定记忆；完整保留】\n"
            f"{pin.message_content}"
        )
        system_sections.append(pin_section)
        component_tokens["pinned"] = estimate_text_tokens(pin_section)
    elif pin is not None:
        component_tokens["pinned"] = estimate_text_tokens(
            pin.message_content
        )

    if profile is not None:
        profile_section = _format_profile(profile)
        if profile_section:
            system_sections.append(profile_section)
            component_tokens["profile"] = estimate_text_tokens(
                profile_section
            )

    overview_content = (
        request.overview.content
        if request.overview is not None
        else request.overview_context
    )
    if overview_content.strip():
        overview_section = (
            "【会话总览摘要】\n"
            f"{overview_content.strip()}"
        )
        system_sections.append(overview_section)
        component_tokens["overview"] = estimate_text_tokens(
            overview_section
        )

    included_message_identities = _history_message_identities(
        main_history,
        side_history,
    )
    if pin_message_id:
        included_message_identities.add((pin_message_id, pin_version))
    if request.anchor_message is not None:
        anchor_id = _message_id(request.anchor_message)
        if anchor_id:
            included_message_identities.add(
                (anchor_id, _message_version(request.anchor_message))
            )

    candidate_sections: list[str] = []
    seen_candidate_sources: set[tuple[str, int | None]] = set()
    seen_candidate_ids: set[tuple[str, int | None]] = set()
    for candidate in candidates:
        candidate_id = str(candidate.id)
        candidate_version = _optional_int(
            getattr(candidate, "version", None)
        )
        candidate_identity = (candidate_id, candidate_version)
        source_id = str(candidate.source_id) if candidate.source_id else ""
        source_version = _optional_int(
            getattr(candidate, "source_version", candidate_version)
        )
        source_identity = (source_id, source_version)
        if _identity_seen(seen_candidate_ids, candidate_identity):
            continue
        if source_id and _identity_seen(
            included_message_identities,
            (source_id, source_version),
        ):
            continue
        if source_id and _identity_seen(seen_candidate_sources, source_identity):
            continue
        seen_candidate_ids.add(candidate_identity)
        if source_id:
            seen_candidate_sources.add(source_identity)
        candidate_sections.append(
            f"【相关历史记忆：{candidate.kind}】\n{candidate.content}"
        )
    if candidate_sections:
        retrieval_section = "\n\n".join(candidate_sections)
        system_sections.append(retrieval_section)
        component_tokens["retrieved_memory"] = estimate_text_tokens(
            retrieval_section
        )

    tool_sections = [
        content.strip()
        for content in request.tool_contexts
        if isinstance(content, str) and content.strip()
    ]
    if tool_sections:
        tool_section = "\n\n".join(tool_sections)
        system_sections.append(tool_section)
        component_tokens["tool"] = estimate_text_tokens(tool_section)

    if request.knowledge_context.strip():
        knowledge_section = (
            "【教材与知识库参考资料】\n"
            f"{request.knowledge_context.strip()}"
        )
        system_sections.append(knowledge_section)
        component_tokens["knowledge"] = estimate_text_tokens(
            knowledge_section
        )

    for label, content in request.additional_contexts.items():
        if not isinstance(label, str) or not isinstance(content, str):
            continue
        if not label.strip() or not content.strip():
            continue
        system_sections.append(
            f"【{label.strip()}】\n{content.strip()}"
        )

    system_message = "\n\n".join(
        section for section in system_sections if section
    )
    messages = [{"role": "system", "content": system_message}]
    selected_main = tuple(main_history)
    selected_side = tuple(side_history)
    recent_history_tokens = 0

    for turn in selected_main:
        pair = _turn_to_messages(turn)
        if pair is None:
            continue
        messages.extend(pair)
        recent_history_tokens += sum(
            estimate_message_tokens(item["content"])
            for item in pair
        )
        if _history_turn_contains_pin(turn, request.pin):
            recent_history_tokens = max(
                0,
                recent_history_tokens
                - estimate_message_tokens(request.pin.message_content),
            )

    anchor_is_in_main_history = _history_contains_message(
        selected_main,
        _message_id(request.anchor_message),
        _message_version(request.anchor_message),
    )
    if (
        request.anchor_message is not None
        and not anchor_is_in_main_history
        and not anchor_is_pin
    ):
        anchor_content = _message_content(request.anchor_message)
        if anchor_content:
            messages.append(
                {"role": "assistant", "content": anchor_content}
            )
            component_tokens["anchor"] = estimate_message_tokens(
                anchor_content
            )

    for turn in selected_side:
        pair = _side_turn_to_messages(turn)
        if pair is None:
            continue
        messages.extend(pair)
        recent_history_tokens += sum(
            estimate_message_tokens(item["content"])
            for item in pair
        )

    question = request.question
    if not question.strip():
        raise ContextBudgetExceeded(
            "当前问题为空，无法构建模型上下文",
            code="empty_current_question",
        )
    messages.append({"role": "user", "content": question})
    total_input_tokens = estimate_messages_tokens(messages)

    prebuilt = request.prebuilt_component_texts
    prebuilt_tokens = {
        "profile": estimate_text_tokens(prebuilt.get("profile", "")),
        "overview": estimate_text_tokens(prebuilt.get("overview", "")),
        "pinned": estimate_text_tokens(prebuilt.get("pinned", "")),
        "retrieved_memory": estimate_text_tokens(
            prebuilt.get("retrieved_memory", "")
        ),
        "tool": estimate_text_tokens(prebuilt.get("tool", "")),
        "knowledge": estimate_text_tokens(prebuilt.get("knowledge", "")),
        "anchor": 0,
    }
    component_tokens = {
        name: max(component_tokens[name], prebuilt_tokens[name])
        for name in component_tokens
    }

    system_tokens = max(
        0,
        estimate_message_tokens(system_message)
        - sum(component_tokens.values()),
    )
    metrics = TokenUsageMetrics(
        system_tokens=system_tokens,
        current_question_tokens=estimate_message_tokens(question),
        pinned_tokens=component_tokens["pinned"],
        profile_tokens=component_tokens["profile"],
        overview_tokens=component_tokens["overview"],
        recent_history_tokens=recent_history_tokens,
        retrieved_memory_tokens=component_tokens["retrieved_memory"],
        tool_tokens=component_tokens["tool"],
        knowledge_tokens=component_tokens["knowledge"],
        anchor_tokens=component_tokens["anchor"],
        total_input_tokens=total_input_tokens,
        output_reserve_tokens=policy.output_reserve_tokens,
        context_window_tokens=policy.context_window_tokens,
    )
    return messages, metrics


def _select_recent_history(
    history: Sequence[Any],
    *,
    limit: int,
    soft_limit: int,
    hard_limit: int,
    overview: RuntimeOverviewSummary | None,
    mode: ContextMode,
    pin: RuntimePinnedMemory | None,
) -> tuple[Any, ...]:
    if not history or limit < 1:
        return ()

    candidates = list(history[-limit:])
    selected_newest_first: list[Any] = []
    selected_tokens = 0
    for turn in reversed(candidates):
        pair = _turn_to_messages(turn)
        if pair is None:
            continue
        cost = sum(estimate_message_tokens(item["content"]) for item in pair)
        if _history_turn_contains_pin(turn, pin):
            pin_content = pin.message_content if pin is not None else ""
            cost = max(0, cost - estimate_message_tokens(pin_content))

        if cost > hard_limit:
            if _overview_covers_turn(turn, overview, mode):
                continue
            raise ContextBudgetExceeded(
                "单个近期问答超过历史硬预算，且没有覆盖它的摘要",
                code="recent_history_too_large",
            )

        next_total = selected_tokens + cost
        if next_total > hard_limit:
            break
        if next_total > soft_limit and selected_newest_first:
            break

        selected_newest_first.append(turn)
        selected_tokens = next_total

    return tuple(reversed(selected_newest_first))


def _overview_covers_turn(
    turn: Any,
    overview: RuntimeOverviewSummary | None,
    mode: ContextMode,
) -> bool:
    if overview is None or not overview.content.strip():
        return False
    message = _turn_assistant_message(turn)
    position = _message_sequence_number(message)
    if mode == "side":
        position = _optional_int(getattr(turn, "turn_number", None))
    return position is not None and position <= overview.end_position


def _format_profile(profile: RuntimeLearningProfile) -> str:
    lines = ["【精简用户画像】"]
    for label, value in (
        ("学段", profile.education_stage),
        ("年级", profile.grade_level),
        ("主要学科", profile.primary_subject),
        ("学习目标", profile.learning_goal),
        ("讲解详细度", profile.detail_level),
        ("引导方式", profile.guidance_mode),
    ):
        if value:
            lines.append(f"- {label}：{value}")
    preferences = []
    for label, enabled in (
        ("例子", profile.prefer_examples),
        ("公式", profile.prefer_formulas),
        ("图示", profile.prefer_visuals),
        ("主动纠错", profile.proactive_correction),
        ("复习提醒", profile.review_reminders),
    ):
        if enabled:
            preferences.append(label)
    if preferences:
        lines.append(f"- 偏好：{'、'.join(preferences)}")
    return "\n".join(lines) if len(lines) > 1 else ""


def _history_contains_message(
    history: Sequence[Any],
    message_id: str | None,
    version: int | None,
) -> bool:
    if not message_id:
        return False
    for turn in history:
        for message in _turn_messages(turn):
            if _same_identity(message, message_id, version):
                return True
    return False


def _history_contains_known_pin_version(
    history: Sequence[Any],
    message_id: str | None,
    version: int | None,
) -> bool:
    """A known Pin revision is suppressed only by the same known revision."""
    if not message_id or version is None:
        return False
    for turn in history:
        for message in _turn_messages(turn):
            if (
                _message_id(message) == message_id
                and _message_version(message) == version
            ):
                return True
    return False


def _history_contains_exact_pin_content(
    history: Sequence[Any],
    message_id: str | None,
    content: str | None,
) -> bool:
    """Deduplicate only when the exact Pin text is already sent in history."""
    if not message_id or not isinstance(content, str):
        return False
    return any(
        _message_id(message) == message_id
        and _message_content(message) == content
        for turn in history
        for message in _turn_messages(turn)
    )


def _history_message_identities(
    main_history: Sequence[Any],
    side_history: Sequence[Any],
) -> set[tuple[str, int | None]]:
    result: set[tuple[str, int | None]] = set()
    for turn in (*main_history, *side_history):
        for message in _turn_messages(turn):
            message_id = _message_id(message)
            if message_id:
                result.add((message_id, _message_version(message)))
    return result


def _history_turn_contains_pin(
    turn: Any,
    pin: RuntimePinnedMemory | None,
) -> bool:
    if pin is None:
        return False
    assistant = _turn_assistant_message(turn)
    return (
        assistant is not None
        and _message_id(assistant) == str(pin.message_id)
        and (
            (
                pin.message_version is not None
                and _message_version(assistant) == pin.message_version
            )
            or _message_content(assistant) == pin.message_content
        )
    )


def _same_identity(
    message: Any | None,
    message_id: str | None,
    version: int | None,
) -> bool:
    if message is None or not message_id:
        return False
    if _message_id(message) != message_id:
        return False
    message_version = _message_version(message)
    return (
        message_version is None
        or version is None
        or message_version == version
    )


def _identity_seen(
    identities: set[tuple[str, int | None]],
    identity: tuple[str, int | None],
) -> bool:
    return identity in identities or any(
        seen_id == identity[0]
        and (seen_version is None or identity[1] is None)
        for seen_id, seen_version in identities
    )


def _turn_to_messages(turn: Any) -> list[dict[str, str]] | None:
    if hasattr(turn, "question_content"):
        return _side_turn_to_messages(turn)
    user_message = getattr(turn, "user_message", None)
    assistant_message = getattr(turn, "assistant_message", None)
    if user_message is None or assistant_message is None:
        return None
    user_content = _message_content(user_message)
    assistant_content = _message_content(assistant_message)
    if not user_content.strip() or not assistant_content.strip():
        return None
    if _message_status(user_message) != "completed":
        return None
    if _message_status(assistant_message) != "completed":
        return None
    return [
        {"role": "user", "content": user_content},
        {"role": "assistant", "content": assistant_content},
    ]


def _side_turn_to_messages(turn: Any) -> list[dict[str, str]] | None:
    question = getattr(turn, "question_content", "")
    answer = getattr(turn, "answer_content", "")
    if not isinstance(question, str) or not question.strip():
        return None
    if not isinstance(answer, str) or not answer.strip():
        return None
    return [
        {"role": "user", "content": question},
        {"role": "assistant", "content": answer},
    ]


def _turn_messages(turn: Any) -> tuple[Any, ...]:
    if hasattr(turn, "question_content"):
        return ()
    user_message = getattr(turn, "user_message", None)
    assistant_message = getattr(turn, "assistant_message", None)
    if user_message is None or assistant_message is None:
        return ()
    return user_message, assistant_message


def _turn_assistant_message(turn: Any) -> Any | None:
    return getattr(turn, "assistant_message", None)


def _message_from_mapping(message: Mapping[str, Any]) -> ContextMessage:
    return ContextMessage(
        role=message["role"],
        content=message["content"],
        id=_optional_string(message.get("id")),
        version=_optional_int(message.get("version")),
        sequence_number=_optional_int(message.get("sequence_number")),
        status=str(message.get("status", "completed")),
    )


def _message_content(message: Any) -> str:
    if isinstance(message, Mapping):
        value = message.get("content", "")
    else:
        value = getattr(message, "content", "")
    return value if isinstance(value, str) else ""


def _message_id(message: Any | None) -> str | None:
    if message is None:
        return None
    if isinstance(message, Mapping):
        value = message.get("id")
    else:
        value = getattr(message, "id", None)
    return str(value) if value is not None else None


def _message_version(message: Any | None) -> int | None:
    if message is None:
        return None
    if isinstance(message, Mapping):
        value = message.get("version")
    else:
        value = getattr(message, "version", None)
    return _optional_int(value)


def _message_sequence_number(message: Any | None) -> int | None:
    if message is None:
        return None
    if isinstance(message, Mapping):
        value = message.get("sequence_number")
    else:
        value = getattr(message, "sequence_number", None)
    return _optional_int(value)


def _message_status(message: Any) -> str:
    if isinstance(message, Mapping):
        value = message.get("status", "completed")
    else:
        value = getattr(message, "status", "completed")
    return str(value)


def _optional_string(value: Any) -> str | None:
    return str(value) if value is not None else None


def _optional_int(value: Any) -> int | None:
    try:
        return int(value) if value is not None else None
    except (TypeError, ValueError):
        return None
