"""
Agent 问题规划节点。

该节点负责：
1. 将用户问题传给 QuestionPlanner；
2. 获取结构化 QuestionPlan；
3. 将计划写入 AgentState。

该节点暂时不执行：
- 知识库检索；
- SymPy 计算；
- 条件路由；
- 最终回答生成。

当前阶段只建立规划能力，不改变原有工作流行为。
"""

from agent.planners.base import QuestionPlanner
from agent.schemas import AgentState
from core.logger import logger


async def plan_question(
    state: AgentState,
    planner: QuestionPlanner,
) -> AgentState:
    """
    为当前用户问题生成结构化执行计划。

    Args:
        state:
            当前 Agent 状态，必须包含 question。

        planner:
            实现 QuestionPlanner 协议的规划器。

    Returns:
        AgentState:
            plan 字段已完成填充的同一个状态对象。

    Raises:
        Exception:
            规划器调用或结构化结果校验失败时继续向上抛出。
            后续工作流会增加安全兜底计划。
    """
    logger.info(
        f"请求 {state.request_id} 开始生成问题计划"
    )

    plan = await planner.plan(
        question=state.question,
        subject=state.subject,
        conversation_state=state,
    )

    state.plan = plan

    logger.info(
        f"请求 {state.request_id} 完成问题规划："
        f"type={plan.question_type}, "
        f"retrieval={plan.needs_retrieval}, "
        f"calculation={plan.needs_calculation}, "
        f"verification={plan.needs_verification}"
    )

    return state
