"""
Agent 对话持久化节点。

该节点负责：
1. 将本轮用户问题保存到 Redis；
2. 将本轮模型完整回答保存到 Redis；
3. 在两条消息都保存成功后更新 AgentState。

该节点不负责：
- 生成模型回答；
- 构建 Prompt；
- 向客户端输出流式内容；
- 查询历史消息。

当前沿用项目已有的 Redis DAO。
后续可以进一步改造成一次原子写入，避免只保存一半对话。
"""

from collections.abc import Awaitable, Callable

from agent.schemas import AgentState
from core.logger import logger
from DAO.redis_dao import save_chat_to_redis


# 对话保存函数的类型：
# username、role、content → 异步保存。
#
# 定义这个类型后，测试可以传入 Fake 保存函数，
# 不需要连接真实 Redis。
SaveMessageFunction = Callable[
    [str, str, str],
    Awaitable[None],
]


async def persist_conversation(
    state: AgentState,
    save_message: SaveMessageFunction = save_chat_to_redis,
) -> AgentState:
    """
    保存本轮用户问题和模型回答。

    Args:
        state:
            当前 Agent 运行状态。
            必须包含 username、question 和 final_answer。

        save_message:
            实际执行消息保存的异步函数。
            生产环境默认使用 save_chat_to_redis；
            自动化测试可以传入 Fake 函数。

    Returns:
        AgentState:
            保存成功后 conversation_persisted 会被设置为 True。

    Raises:
        Exception:
            Redis 保存失败时继续向上抛出，
            由上层 Service 记录异常。

    注意：
        如果 final_answer 为空，说明模型没有成功生成回答，
        此时不会保存不完整的对话。
    """
    if not state.final_answer:
        logger.warning(
            f"请求 {state.request_id} 没有完整回答，"
            "跳过对话持久化"
        )
        return state

    logger.info(
        f"请求 {state.request_id} 开始保存对话记录"
    )

    # 先保存用户本轮问题。
    await save_message(
        state.username,
        "user",
        state.question,
    )

    # 再保存模型最终回答。
    await save_message(
        state.username,
        "assistant",
        state.final_answer,
    )

    # 只有两条消息都保存成功后，才将状态标记为已持久化。
    state.conversation_persisted = True

    logger.success(
        f"请求 {state.request_id} 的对话记录保存成功"
    )

    return state