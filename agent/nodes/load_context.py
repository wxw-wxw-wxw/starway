"""
Agent 用户上下文加载节点。

该节点负责：
1. 从 Redis 读取用户的短期对话历史；
2. 从数据库读取用户的长期记忆；
3. 将结果写入统一的 AgentState。

该节点不负责向量检索、Prompt 组装或模型调用。
"""

from sqlalchemy.ext.asyncio import AsyncSession

from agent.schemas import AgentState
from core.logger import logger
from DAO.memory_dao import get_pinned_memory_contents
from DAO.redis_dao import get_chat_history

async def load_agent_context(
        state:AgentState,
        db:AsyncSession
)->AgentState:
    """
    加载当前用户的短期对话历史和长期记忆。

    Args:
        state:
            当前 Agent 运行状态，必须包含 username 和 question。

        db:
            当前请求使用的异步数据库会话。

    Returns:
        AgentState:
            已填充 history 和 memories 的 Agent 状态。

    注意：
        当前实现直接更新传入的 state，
        后续 LangGraph 节点也可以复用相同的数据结构。
    """
    logger.info(f"正在加载{state.username}的Agent上下文")

    history_messages = await get_chat_history(
        state.username,
    )
    # DAO 正常情况下应返回列表。
    # 如果 Redis 异常或旧实现意外返回 None，
    # 则统一转换为空列表，避免后续 len() 和遍历时报错。
    history_messages = list(history_messages or [])

    logger.debug(
        f"成功提取 {state.username} 的历史对话，"
        f"共 {len(history_messages)} 条"
    )

    user_memories = await get_pinned_memory_contents(
        db=db,
        username=state.username,
    )
    
    # 长期记忆 DAO 返回 None 时同样转换为空列表，
    # 保证 AgentState 中的 memories 始终是 list[str]。
    user_memories = list(user_memories or [])

    logger.debug(
        f"成功提取 {state.username} 的长期记忆，"
        f"共 {len(user_memories)} 条"
    )

    # DAO 正常情况下应返回列表。
    # 使用 list(... or []) 可以避免底层意外返回 None
    # 导致后续 Prompt 构建代码报错。
    state.history = list(history_messages or [])
    state.memories = list(user_memories or [])

    return state