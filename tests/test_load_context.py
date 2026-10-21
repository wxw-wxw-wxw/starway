"""
Agent 上下文加载节点测试。

测试不会连接真实 Redis 或数据库，
而是使用 monkeypatch 替换底层 DAO 函数。

这样可以验证节点逻辑，同时保证测试：
- 运行稳定；
- 不依赖外部服务；
- 不污染开发数据；
- 不消耗模型 API。
"""

from agent.nodes.load_context import load_agent_context
from agent.schemas import AgentState


async def test_load_agent_context_fills_history_and_memories(
    monkeypatch,
):
    """
    上下文节点应将 Redis 历史和数据库长期记忆
    正确写入 AgentState。
    """
    fake_history = [
        {
            "role": "user",
            "content": "之前的问题",
        },
        {
            "role": "assistant",
            "content": "之前的回答",
        },
    ]

    fake_memories = [
        "回答时多举例子",
        "用户正在学习微积分",
    ]

    received = {}

    async def fake_get_chat_history(username: str):
        """
        模拟 Redis 历史记录查询。
        """
        received["history_username"] = username
        return fake_history

    async def fake_get_pinned_memory_contents(
        db,
        username: str,
    ):
        """
        模拟数据库长期记忆查询。
        """
        received["memory_username"] = username
        received["db"] = db
        return fake_memories

    monkeypatch.setattr(
        "agent.nodes.load_context.get_chat_history",
        fake_get_chat_history,
    )

    monkeypatch.setattr(
        "agent.nodes.load_context."
        "get_pinned_memory_contents",
        fake_get_pinned_memory_contents,
    )

    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    fake_db = object()

    result = await load_agent_context(
        state=state,
        db=fake_db,
    )

    assert result is state

    assert result.history == fake_history
    assert result.memories == fake_memories

    assert received["history_username"] == "student_a"
    assert received["memory_username"] == "student_a"
    assert received["db"] is fake_db


async def test_load_agent_context_handles_empty_results(
    monkeypatch,
):
    """
    Redis 或数据库没有数据时，
    AgentState 中应保存空列表，而不是 None。
    """

    async def fake_get_chat_history(username: str):
        return None

    async def fake_get_pinned_memory_contents(
        db,
        username: str,
    ):
        return None

    monkeypatch.setattr(
        "agent.nodes.load_context.get_chat_history",
        fake_get_chat_history,
    )

    monkeypatch.setattr(
        "agent.nodes.load_context."
        "get_pinned_memory_contents",
        fake_get_pinned_memory_contents,
    )

    state = AgentState(
        username="student_without_context",
        question="你好",
    )

    result = await load_agent_context(
        state=state,
        db=object(),
    )

    assert result.history == []
    assert result.memories == []