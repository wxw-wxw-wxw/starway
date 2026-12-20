"""Build the exact, budget-checked messages for one legacy model stage."""

from collections.abc import Mapping, Sequence
from dataclasses import replace
from typing import Any

from services.memory_context_builder import (
    ContextBuildRequest,
    ContextTurn,
    build_memory_context,
    turns_from_chat_history,
)
from services.token_budget import TokenBudgetPolicy
from core.runtime_config import AgentRuntimeMemorySettings
from agent.schemas import AgentState, ConversationContextSnapshot


def freeze_history(history: Sequence[Any]) -> tuple[ContextTurn, ...]:
    """Copy accepted message mappings into immutable turns, retaining provenance."""
    copied: list[dict[str, Any]] = []
    for item in history:
        if isinstance(item, Mapping):
            copied.append(dict(item))
    return turns_from_chat_history(tuple(copied))


def freeze_conversation_context(state: AgentState) -> ConversationContextSnapshot:
    """Freeze context after its authorized async loader has completed."""
    runtime = getattr(state, "runtime_context", None)
    return ConversationContextSnapshot(
        history=freeze_history(getattr(state, "history", ())),
        pin=getattr(runtime, "pin", None),
        profile=getattr(runtime, "profile", None),
        overview=getattr(runtime, "overview", None),
        retrieval_candidates=tuple(
            getattr(state, "runtime_retrieval_candidates", ())
        ),
        memories=tuple(
            item for item in getattr(state, "memories", ())
            if isinstance(item, str)
        ),
        personalization_enabled=bool(
            getattr(runtime, "personalization_enabled", True)
        ),
    )


def merge_retrieval_candidates(
    snapshot: ConversationContextSnapshot,
    candidates: Sequence[Any],
) -> ConversationContextSnapshot:
    """Merge only the plan-authorized retrieval result into a frozen request.

    Base history, Pin, profile, overview, and legacy memory text remain the
    values captured by the initial request freeze; the mutable AgentState is
    never re-read for those fields after an await.
    """
    return replace(snapshot, retrieval_candidates=tuple(candidates))


def build_stage_messages(
    *,
    state: AgentState,
    system_prompt: str,
    current_payload: str,
    include_personalization: bool = True,
    include_retrieval_candidates: bool = True,
    prebuilt_component_texts: Mapping[str, str] | None = None,
    additional_contexts: Mapping[str, str] | None = None,
) -> list[dict[str, str]]:
    """Select context and budget-check the exact messages sent to the SDK.

    The caller supplies the complete stage-specific user payload. The returned
    messages are immutable-by-ownership snapshots (fresh dictionaries) and must
    be passed to the SDK without appending or replacing content afterward.
    """
    snapshot = getattr(state, "conversation_context_snapshot", None)
    if snapshot is None:
        snapshot = freeze_conversation_context(state)

    pin = snapshot.pin
    profile = snapshot.profile if include_personalization else None
    overview = snapshot.overview
    personalization_enabled = bool(
        include_personalization
        and snapshot.personalization_enabled
    )
    candidates = (
        snapshot.retrieval_candidates
        if include_retrieval_candidates and personalization_enabled
        else ()
    )
    settings = AgentRuntimeMemorySettings.from_environment()
    result = build_memory_context(
        ContextBuildRequest(
            mode="main",
            system_prompt=system_prompt,
            question=current_payload,
            main_history=snapshot.history,
            pin=pin,
            profile=profile,
            overview=overview,
            retrieval_candidates=candidates,
            personalization_enabled=personalization_enabled,
            additional_contexts={
                **(
                    {"学生长期记忆": "\n".join(snapshot.memories)}
                    if include_personalization
                    else {}
                ),
                **dict(additional_contexts or {}),
            },
            prebuilt_component_texts={
                **dict(prebuilt_component_texts or {}),
            },
        ),
        TokenBudgetPolicy.from_settings(settings, "main"),
    )
    return [dict(message) for message in result.messages]
