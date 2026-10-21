"""
Agent 对话持久化节点测试。

测试使用 Fake 保存函数，不连接真实 Redis。
"""

import pytest

from agent.nodes.persist_conversation import (
    persist_conversation,
)
from agent.schemas import AgentState


async def test_persist_conversation_saves_user_and_assistant_messages():
    """
    存在完整回答时，应依次保存用户问题和助手回答，
    并将 conversation_persisted 设置为 True。
    """
    saved_messages = []

    async def fake_save_message(
        username: str,
        role: str,
        content: str,
    ):
        """
        模拟 Redis 消息保存函数。
        """
        saved_messages.append(
            {
                "username": username,
                "role": role,
                "content": content,
            }
        )

    state = AgentState(
        username="student_a",
        question="什么是导数？",
        final_answer="导数表示函数的瞬时变化率。",
    )

    result = await persist_conversation(
        state=state,
        save_message=fake_save_message,
    )

    assert result is state

    assert saved_messages == [
        {
            "username": "student_a",
            "role": "user",
            "content": "什么是导数？",
        },
        {
            "username": "student_a",
            "role": "assistant",
            "content": "导数表示函数的瞬时变化率。",
        },
    ]

    assert result.conversation_persisted is True


async def test_persist_conversation_skips_when_answer_is_empty():
    """
    final_answer 为空时，不应保存不完整的对话。
    """
    saved_messages = []

    async def fake_save_message(
        username: str,
        role: str,
        content: str,
    ):
        saved_messages.append(
            {
                "username": username,
                "role": role,
                "content": content,
            }
        )

    state = AgentState(
        username="student_a",
        question="测试问题",
        final_answer=None,
    )

    result = await persist_conversation(
        state=state,
        save_message=fake_save_message,
    )

    assert saved_messages == []
    assert result.conversation_persisted is False


async def test_persist_conversation_does_not_mark_success_on_failure():
    """
    Redis 保存过程中出现异常时，节点应继续抛出异常，
    并且不能错误地标记为保存成功。
    """
    call_count = 0

    async def failing_save_message(
        username: str,
        role: str,
        content: str,
    ):
        nonlocal call_count
        call_count += 1

        # 模拟用户问题保存成功，但助手回答保存失败。
        if role == "assistant":
            raise RuntimeError("模拟 Redis 保存失败")

    state = AgentState(
        username="student_a",
        question="测试保存失败",
        final_answer="模型已经完成回答",
    )

    with pytest.raises(
        RuntimeError,
        match="模拟 Redis 保存失败",
    ):
        await persist_conversation(
            state=state,
            save_message=failing_save_message,
        )

    assert call_count == 2
    assert state.conversation_persisted is False