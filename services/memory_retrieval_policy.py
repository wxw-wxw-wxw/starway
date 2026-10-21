"""按固定规则决定主线是否检索长期学习记忆。"""

from typing import Any  # 描述只读 Runtime 上下文和可选服务依赖。

from contracts.memory import (  # 构造具有用户和来源边界的搜索请求。
    MEMORY_QUERY_MAX_CHARACTERS,
    MemoryExcludedRange,
    MemorySearchRequest,
)
from core.logger import logger  # 只记录请求编号和错误类型，不记录问题正文。
from services.memory_search_service import MemorySearchService  # 查询只读向量记忆。
from services.runtime_context_repository import (  # 使用已授权上下文生成去重边界。
    MainRuntimeContext,
    RuntimeRetrievalCandidate,
    SideRuntimeContext,
)
from services.runtime_stream_service import RuntimeWorkflowExecutionError  # 返回安全、可重试的 Runtime 错误。


_HISTORY_REFERENCE_CUES = (
    "上次",
    "之前",
    "刚才",
    "前面",
    "以前",
    "我们聊",
    "你还记得",
    "接着上",
    "上面说",
)

_PERSONAL_LEARNING_CUES = (
    "根据我的",
    "结合我的",
    "按我的",
    "我的学习",
    "我的基础",
    "我的错误",
    "我的薄弱",
    "错题",
    "犯错",
    "薄弱",
    "掌握情况",
    "学习记录",
    "复习",
)


class MemoryRetrievalPolicy:
    """执行 off/auto/force 三种明确检索策略。"""

    def __init__(
        self,
        memory_search_service: MemorySearchService | None,
    ) -> None:
        self._memory_search_service = memory_search_service

    async def retrieve(
        self,
        *,
        request: Any,
        context: MainRuntimeContext | SideRuntimeContext,
        state: Any | None = None,
        question: str | None = None,
        plan: Any = None,
    ) -> tuple[RuntimeRetrievalCandidate, ...]:
        """根据 Go 请求模式和问题意图返回有界、已去重的候选。"""
        mode = request.memory_search_mode
        if state is not None:
            question = state.question
            plan = state.plan
        if question is None:
            question = request.message.content

        if not context.personalization_enabled:
            return ()
        if mode == "off":
            return ()
        if mode == "auto" and not should_search_memory(question, plan):
            return ()

        if self._memory_search_service is None:
            return self._unavailable(request, mode, RuntimeError("unavailable"))

        search_request = _build_search_request(
            request,
            context,
            question,
            plan,
        )
        try:
            response = await self._memory_search_service.search(search_request)
        except Exception as exc:
            return self._unavailable(request, mode, exc)

        return tuple(
            RuntimeRetrievalCandidate(
                kind=(
                    "learning_event"
                    if candidate.memory_type == "learning_event"
                    else "segment_summary"
                ),
                id=candidate.memory_id,
                content=candidate.summary,
                score=candidate.relevance,
                source_id=(
                    candidate.source_id
                    or candidate.source_agent_run_id
                ),
            )
            for candidate in response.candidates
        )

    @staticmethod
    def _unavailable(
        request: Any,
        mode: str,
        error: Exception,
    ) -> tuple[RuntimeRetrievalCandidate, ...]:
        """force 失败可重试，auto 则退回已加载的普通上下文。"""
        if mode == "force":
            raise RuntimeWorkflowExecutionError(
                code="memory_search_unavailable",
                safe_message="个性化学习记忆暂不可用，请重试",
                retryable=True,
            ) from error

        logger.warning(
            f"请求 {request.request_id} 记忆检索不可用，"
            f"自动使用普通上下文降级（{type(error).__name__}）"
        )
        return ()


def should_search_memory(question: str, plan: Any = None) -> bool:
    """auto 只响应历史/个性化意图，不把题目复杂度当作触发条件。"""
    question = question.casefold()
    if any(cue in question for cue in _HISTORY_REFERENCE_CUES):
        return True
    if any(cue in question for cue in _PERSONAL_LEARNING_CUES):
        return True

    if plan is None:
        return False
    if plan.question_type == "error_analysis":
        return True
    return bool(plan.knowledge_points) and any(
        cue in question
        for cue in ("我总是", "我经常", "总是做错", "容易错")
    )


def _build_search_request(
    request: Any,
    context: MainRuntimeContext | SideRuntimeContext,
    question: str,
    plan: Any,
) -> MemorySearchRequest:
    """排除当前 Pin、总览、近期历史和正在回答的当前消息。"""
    query_parts = [question[:1_500]]
    knowledge_points = (
        [] if plan is None else plan.knowledge_points[:8]
    )
    if knowledge_points:
        query_parts.append("相关知识点：" + "、".join(knowledge_points))
    query = "\n".join(query_parts)[:MEMORY_QUERY_MAX_CHARACTERS]

    source_ids = {request.message.id}
    main_history = (
        context.history
        if isinstance(context, MainRuntimeContext)
        else context.main_history
    )
    side_history = (
        ()
        if isinstance(context, MainRuntimeContext)
        else context.side_history
    )
    for turn in main_history:
        source_ids.add(turn.user_message.id)
        source_ids.add(turn.assistant_message.id)
    if isinstance(context, SideRuntimeContext):
        source_ids.add(context.anchor_message.id)
    if context.pin is not None:
        source_ids.add(context.pin.message_id)

    conversation_id = request.conversation.id
    excluded_ranges: list[MemoryExcludedRange] = []
    history_sequences = [
        sequence
        for turn in main_history
        for sequence in (
            turn.user_message.sequence_number,
            turn.assistant_message.sequence_number,
        )
        if sequence >= 1
    ]
    if history_sequences:
        excluded_ranges.append(
            MemoryExcludedRange(
                scope_type="main",
                scope_id=conversation_id,
                start_position=min(history_sequences),
                end_position=max(history_sequences),
            )
        )

    if side_history:
        side_turn_numbers = [turn.turn_number for turn in side_history]
        excluded_ranges.append(
            MemoryExcludedRange(
                scope_type="side",
                scope_id=request.side_thread_id,
                start_position=min(side_turn_numbers),
                end_position=max(side_turn_numbers),
            )
        )

    if context.pin is not None and context.pin.message_sequence_number >= 1:
        pin_end = context.pin.message_sequence_number
        excluded_ranges.append(
            MemoryExcludedRange(
                scope_type="main",
                scope_id=conversation_id,
                start_position=max(1, pin_end - 1),
                end_position=pin_end,
            )
        )

    if context.overview is not None:
        overview_scope_type = (
            "side" if request.mode == "side" else "main"
        )
        overview_scope_id = (
            request.side_thread_id
            if request.mode == "side"
            else conversation_id
        )
        excluded_ranges.append(
            MemoryExcludedRange(
                scope_type=overview_scope_type,
                scope_id=overview_scope_id,
                start_position=context.overview.start_position,
                end_position=context.overview.end_position,
            )
        )

    return MemorySearchRequest(
        user_id=request.user.id,
        query=query,
        subject=request.conversation.subject,
        education_stage=request.conversation.education_stage,
        excluded_source_ids=tuple(sorted(source_ids, key=str)),
        excluded_ranges=tuple(excluded_ranges),
    )
