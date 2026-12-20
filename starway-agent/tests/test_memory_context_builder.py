"""统一主线/旁路上下文选择、去重和预算边界测试。"""

from uuid import UUID

import pytest

from services.memory_context_builder import (
    ContextBuildRequest,
    ContextMessage,
    ContextTurn,
    SIDE_ANCHOR_LABEL,
    build_memory_context,
    turns_from_chat_history,
)
from services.runtime_context_repository import (
    RuntimeLearningProfile,
    RuntimeOverviewSummary,
    RuntimePinnedMemory,
    RuntimeRetrievalCandidate,
    RuntimeSideTurn,
)
from services.token_budget import (
    ContextBudgetExceeded,
    TokenBudgetPolicy,
)


USER_ID = UUID("22222222-2222-4222-8222-222222222222")
CONVERSATION_ID = UUID("33333333-3333-4333-8333-333333333333")


def policy(
    mode: str = "main",
    *,
    context_window: int = 100_000,
    output_reserve: int = 1_000,
    soft_limit: int = 50_000,
    hard_limit: int = 60_000,
    recent_soft: int = 4_000,
    recent_hard: int = 5_000,
    recent_turn_limit: int = 5,
) -> TokenBudgetPolicy:
    return TokenBudgetPolicy(
        mode=mode,
        context_window_tokens=context_window,
        soft_limit_tokens=soft_limit,
        hard_limit_tokens=hard_limit,
        output_reserve_tokens=output_reserve,
        recent_turn_limit=recent_turn_limit,
        recent_soft_limit_tokens=recent_soft,
        recent_hard_limit_tokens=recent_hard,
    )


def turn(
    number: int,
    *,
    user_content: str | None = None,
    assistant_content: str | None = None,
    user_id: str | None = None,
    assistant_id: str | None = None,
    user_version: int | None = None,
    assistant_version: int | None = None,
) -> ContextTurn:
    return ContextTurn(
        user_message=ContextMessage(
            role="user",
            content=user_content or f"问题{number}",
            id=user_id or f"user-{number}",
            version=user_version,
            sequence_number=number * 2 - 1,
        ),
        assistant_message=ContextMessage(
            role="assistant",
            content=assistant_content or f"回答{number}",
            id=assistant_id or f"assistant-{number}",
            version=assistant_version,
            sequence_number=number * 2,
        ),
    )


def pin(
    *,
    message_id: str = "pinned-message",
    version: int = 3,
    content: str = "完整固定回答内容。",
) -> RuntimePinnedMemory:
    return RuntimePinnedMemory(
        id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
        conversation_id=CONVERSATION_ID,
        message_id=UUID(message_id) if _is_uuid(message_id) else UUID(
            "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        ),
        message_version=version,
        message_content=content,
        version=4,
    )


def profile(enabled: bool = True) -> RuntimeLearningProfile:
    return RuntimeLearningProfile(
        user_id=USER_ID,
        education_stage="high",
        grade_level="高二",
        primary_subject="physics",
        learning_goal="理解力学概念",
        detail_level="detailed",
        guidance_mode="hint_first",
        prefer_examples=True,
        prefer_formulas=True,
        prefer_visuals=False,
        proactive_correction=True,
        review_reminders=True,
        personalization_enabled=enabled,
        version=2,
    )


def overview(
    *,
    content: str = "之前讨论了动量守恒。",
    end_position: int = 20,
) -> RuntimeOverviewSummary:
    return RuntimeOverviewSummary(
        summary_type="overview",
        start_position=1,
        end_position=end_position,
        content=content,
        coverage_version=2,
        version=3,
    )


def base_request(**overrides) -> ContextBuildRequest:
    values = {
        "mode": "main",
        "system_prompt": "你是认真负责的老师。",
        "question": "请继续解释。",
    }
    values.update(overrides)
    return ContextBuildRequest(**values)


def test_builder_constructs_all_context_sections_and_numeric_metrics():
    """完整组装 Pin、画像、总览、历史、检索和工具结果。"""
    candidate = RuntimeRetrievalCandidate(
        kind="learning_event",
        id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
        content="学生曾在动量方向判断上出错。",
        score=0.91,
        source_id=None,
    )
    result = build_memory_context(
        base_request(
            main_history=(turn(1),),
            pin=pin(content="完整固定回答不可截断。"),
            profile=profile(),
            overview=overview(),
            retrieval_candidates=(candidate,),
            tool_contexts=("工具验证结果：2+3=5。",),
            knowledge_context="教材说明动量守恒条件。",
        ),
        policy(),
    )

    joined = "\n".join(message["content"] for message in result.messages)
    assert "完整固定回答不可截断。" in joined
    assert "高二" in joined
    assert "之前讨论了动量守恒。" in joined
    assert "学生曾在动量方向判断上出错。" in joined
    assert "工具验证结果：2+3=5。" in joined
    assert "教材说明动量守恒条件。" in joined
    assert result.messages[-1] == {
        "role": "user",
        "content": "请继续解释。",
    }
    assert result.metrics.pinned_tokens > 0
    assert result.metrics.profile_tokens > 0
    assert result.metrics.overview_tokens > 0
    assert result.metrics.retrieved_memory_tokens > 0
    assert result.metrics.tool_tokens > 0
    assert result.metrics.knowledge_tokens > 0
    assert result.metrics.total_input_tokens > 0
    assert all(type(value) is int for value in result.metrics.as_dict().values())


def test_context_without_pin_keeps_pin_metrics_zero():
    """没有固定记忆时正常构建上下文并报告零 Pin Token。"""
    result = build_memory_context(base_request(), policy())

    assert result.metrics.pinned_tokens == 0
    assert "固定记忆" not in result.messages[0]["content"]
    assert result.messages[-1]["content"] == "请继续解释。"


def test_pin_is_complete_and_excluded_from_regular_soft_budget():
    """大 Pin 不受普通软预算裁剪，但完整计入物理上下文检查。"""
    content = "固定" * 80
    result = build_memory_context(
        base_request(pin=pin(content=content)),
        policy(
            soft_limit=20,
            hard_limit=30,
            context_window=2_000,
            output_reserve=100,
        ),
    )

    system_message = result.messages[0]["content"]
    assert content in system_message
    assert system_message.count(content) == 1
    assert result.metrics.pinned_tokens >= len(content)
    assert result.metrics.total_input_tokens > result.metrics.pinned_tokens


def test_pin_larger_than_physical_window_is_rejected_without_truncation():
    """Pin 无法与真实输入共存时返回专用错误，绝不截断 Pin。"""
    content = "固定" * 200
    with pytest.raises(ContextBudgetExceeded) as error:
        build_memory_context(
            base_request(pin=pin(content=content)),
            policy(
                context_window=100,
                output_reserve=20,
            ),
        )

    assert error.value.code == "pinned_context_too_large"


def test_pin_and_recent_history_are_deduplicated_by_message_and_version():
    """同一消息和版本只进入一次，Pin 正文不计入近期历史软预算。"""
    pinned = pin(
        message_id="bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
        version=3,
        content="固定的完整回答。",
    )
    pinned_turn = turn(
        1,
        user_content="问",
        assistant_content="固定的完整回答。",
        assistant_id="bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
        assistant_version=3,
    )
    result = build_memory_context(
        base_request(main_history=(pinned_turn,), pin=pinned),
        policy(),
    )

    serialized = "\n".join(message["content"] for message in result.messages)
    assert serialized.count("固定的完整回答。") == 1
    assert result.metrics.pinned_tokens > 0
    assert result.metrics.recent_history_tokens == 5


def test_different_message_version_is_not_treated_as_the_same_pin_source():
    """同 ID 的不同版本保留各自内容，避免旧版本冒充当前 Pin。"""
    result = build_memory_context(
        base_request(
            main_history=(
                turn(
                    1,
                    assistant_content="历史版本回答。",
                    assistant_id="bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
                    assistant_version=2,
                ),
            ),
            pin=pin(
                message_id="bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
                version=3,
                content="当前固定版本回答。",
            ),
        ),
        policy(),
    )

    serialized = "\n".join(message["content"] for message in result.messages)
    assert "历史版本回答。" in serialized
    assert "当前固定版本回答。" in serialized


def test_retrieval_candidate_with_included_source_is_deduplicated():
    """检索来源已在 Pin 或近期消息中时，不重复注入正文。"""
    candidate = RuntimeRetrievalCandidate(
        kind="segment_summary",
        id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
        content="这段旧回答已经出现在历史中。",
        score=0.99,
        source_id=UUID("dddddddd-dddd-4ddd-8ddd-dddddddddddd"),
    )
    result = build_memory_context(
        base_request(
            main_history=(
                turn(
                    1,
                    assistant_id="dddddddd-dddd-4ddd-8ddd-dddddddddddd",
                    assistant_version=5,
                ),
            ),
            retrieval_candidates=(candidate,),
        ),
        policy(),
    )

    assert "这段旧回答已经出现在历史中。" not in result.messages[0]["content"]


def test_extreme_non_pin_history_is_replaced_by_covering_overview_not_sliced():
    """超长完整轮次有摘要覆盖时由摘要承接，不截断半条消息。"""
    long_turn = turn(
        9,
        user_content="问题" * 100,
        assistant_content="详细回答" * 100,
    )
    result = build_memory_context(
        base_request(
            main_history=(long_turn,),
            overview=overview(content="覆盖这段较早讨论。", end_position=18),
        ),
        policy(
            recent_soft=100,
            recent_hard=120,
            hard_limit=2_000,
            soft_limit=1_500,
        ),
    )

    assert result.selected_main_history == ()
    assert "覆盖这段较早讨论。" in result.messages[0]["content"]
    assert all("详细回答" not in item["content"] for item in result.messages)


def test_extreme_non_pin_history_without_covering_summary_fails_whole():
    """没有覆盖摘要的超长轮次明确失败，不发送不完整历史。"""
    with pytest.raises(ContextBudgetExceeded) as error:
        build_memory_context(
            base_request(
                main_history=(
                    turn(
                        9,
                        user_content="问题" * 100,
                        assistant_content="详细回答" * 100,
                    ),
                )
            ),
            policy(recent_soft=100, recent_hard=120),
        )

    assert error.value.code == "recent_history_too_large"


def test_empty_overview_cannot_replace_an_oversized_history_turn():
    """覆盖位置有效但摘要正文为空时，不能静默丢弃完整轮次。"""
    with pytest.raises(ContextBudgetExceeded) as error:
        build_memory_context(
            base_request(
                main_history=(
                    turn(
                        9,
                        user_content="问题" * 100,
                        assistant_content="详细回答" * 100,
                    ),
                ),
                overview=overview(content="", end_position=18),
            ),
            policy(recent_soft=100, recent_hard=120),
        )

    assert error.value.code == "recent_history_too_large"


@pytest.mark.parametrize(
    ("answer_length", "history_hard", "expected_tokens"),
    [
        (3_991, 5_000, 4_000),
        (4_991, 5_000, 5_000),
    ],
)
def test_main_recent_history_soft_and_hard_boundaries(
    answer_length: int,
    history_hard: int,
    expected_tokens: int,
):
    """最近主线历史在恰好 4000/5000 Token 时按完整轮次保留。"""
    result = build_memory_context(
        base_request(
            main_history=(
                turn(
                    1,
                    user_content="问",
                    assistant_content="答" * answer_length,
                ),
            )
        ),
        policy(
            recent_soft=4_000,
            recent_hard=history_hard,
        ),
    )

    assert len(result.selected_main_history) == 1
    assert result.metrics.recent_history_tokens == expected_tokens


def test_history_hard_boundary_rejects_5001_tokens_without_splitting():
    """单轮超过 5000 Token 时拒绝整体轮次，不留下半条回答。"""
    with pytest.raises(ContextBudgetExceeded) as error:
        build_memory_context(
            base_request(
                main_history=(
                    turn(
                        1,
                        user_content="问",
                        assistant_content="答" * 4_992,
                    ),
                )
            ),
            policy(recent_soft=4_000, recent_hard=5_000),
        )

    assert error.value.code == "recent_history_too_large"


def test_main_history_keeps_only_five_newest_complete_turns():
    """主线近期窗口最多保留五个成功完整问答轮次。"""
    result = build_memory_context(
        base_request(main_history=tuple(turn(index) for index in range(1, 7))),
        policy(recent_turn_limit=5),
    )

    assert len(result.selected_main_history) == 5
    assert [item.user_message.content for item in result.selected_main_history] == [
        "问题2",
        "问题3",
        "问题4",
        "问题5",
        "问题6",
    ]
    history_roles = [
        message["role"]
        for message in result.messages[1:-1]
    ]
    assert history_roles.count("user") == history_roles.count("assistant") == 5


def test_side_history_keeps_at_most_five_completed_turns():
    """旁路历史最多保留五个已完成问答，并跳过空答案轮次。"""
    side_turns = tuple(
        RuntimeSideTurn(
            turn_number=number,
            question_content=f"旁路问题{number}",
            answer_content=("" if number == 2 else f"旁路回答{number}"),
        )
        for number in range(1, 8)
    )
    result = build_memory_context(
        base_request(
            mode="side",
            side_history=side_turns,
            anchor_message=ContextMessage(
                role="assistant",
                content="主回答锚点。",
                id="anchor-1",
                sequence_number=10,
            ),
        ),
        policy("side"),
    )

    assert len(result.selected_side_history) <= 5
    assert all(
        item.answer_content.strip()
        for item in result.selected_side_history
    )
    assert "主回答锚点。" in "\n".join(
        message["content"] for message in result.messages
    )


def test_side_history_respects_configured_recent_soft_limit():
    """旁路近期历史遵守传入策略的软预算，而非固定常量。"""
    result = build_memory_context(
        base_request(
            mode="side",
            side_history=(
                RuntimeSideTurn(
                    turn_number=1,
                    question_content="问",
                    answer_content="答",
                ),
                RuntimeSideTurn(
                    turn_number=2,
                    question_content="问",
                    answer_content="答",
                ),
            ),
        ),
        policy(
            "side",
            recent_soft=12,
            recent_hard=20,
        ),
    )

    assert len(result.selected_side_history) == 1


def test_side_anchor_and_pin_with_same_source_are_only_included_once():
    """旁路锚点与 Pin 指向同一消息时只完整保留一份。"""
    anchor_id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
    request = base_request(
        mode="side",
        anchor_message=ContextMessage(
            role="assistant",
            content="同一条完整锚点回答。",
            id=anchor_id,
            version=3,
            sequence_number=10,
        ),
        pin=pin(
            message_id=anchor_id,
            version=3,
            content="同一条完整锚点回答。",
        ),
    )
    result = build_memory_context(request, policy("side"))

    all_content = "\n".join(message["content"] for message in result.messages)
    assert all_content.count("同一条完整锚点回答。") == 1
    assert f"{SIDE_ANCHOR_LABEL}\n同一条完整锚点回答。" in result.messages[0]["content"]
    assert result.metrics.pinned_tokens > 0


def test_side_marks_only_the_selected_answer_in_main_history():
    earlier = turn(1, assistant_content="较早的另一份记录。")
    selected = turn(2, assistant_content="用户点选的记录。")
    result = build_memory_context(
        base_request(mode="side", main_history=(earlier, selected), anchor_message=selected.assistant_message),
        policy("side"),
    )

    assert [m["content"] for m in result.messages if m["role"] == "assistant"] == [
        "较早的另一份记录。",
        f"{SIDE_ANCHOR_LABEL}\n用户点选的记录。",
    ]
    assert selected.assistant_message.content == "用户点选的记录。"


def test_personalization_disabled_excludes_profile_and_learning_events():
    """关闭个性化时不加入画像和学习事件，但仍保留 Pin 与摘要。"""
    learning_event = RuntimeRetrievalCandidate(
        kind="learning_event",
        id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
        content="不应加载的学习事件。",
        score=0.99,
    )
    segment_summary = RuntimeRetrievalCandidate(
        kind="segment_summary",
        id=UUID("dddddddd-dddd-4ddd-8ddd-dddddddddddd"),
        content="历史分段摘要仍可使用。",
        score=0.80,
    )
    result = build_memory_context(
        base_request(
            pin=pin(),
            profile=profile(),
            overview=overview(),
            retrieval_candidates=(learning_event, segment_summary),
            personalization_enabled=False,
        ),
        policy(),
    )

    combined = "\n".join(message["content"] for message in result.messages)
    assert "精简用户画像" not in combined
    assert "不应加载的学习事件。" not in combined
    assert "历史分段摘要仍可使用。" in combined
    assert "完整固定回答内容。" in combined


def test_turns_from_legacy_chat_history_drops_unpaired_messages():
    """旧历史只转为完整 user/assistant 轮次，不传递半条消息。"""
    turns = turns_from_chat_history(
        [
            {"role": "assistant", "content": "没有配对的问题"},
            {"role": "user", "content": "尚未回答"},
            {"role": "user", "content": "完整问题"},
            {"role": "assistant", "content": "完整回答"},
        ]
    )

    assert len(turns) == 1
    assert turns[0].user_message.content == "完整问题"
    assert turns[0].assistant_message.content == "完整回答"


def _is_uuid(value: str) -> bool:
    try:
        UUID(value)
    except ValueError:
        return False
    return True
