"""
Agent 物理建模节点。

该节点负责：
1. 判断当前状态是否需要执行物理建模；
2. 构建 PhysicsModeler 所需的知识上下文；
3. 调用 PhysicsModeler；
4. 将 PhysicsModel 或安全错误写回 AgentState。

物理建模失败属于非致命错误，
后续 Workflow 可以继续降级执行。
"""

from agent.modelers.base import (
    PhysicsModeler,
    PhysicsModelingError,
)
from agent.nodes.build_prompt_context import (
    build_knowledge_context,
)
from agent.schemas import AgentState
from core.logger import logger
from services.token_budget import ContextBudgetExceeded


async def model_physics_problem(
    state: AgentState,
    modeler: PhysicsModeler,
) -> AgentState:
    """
    为当前物理计算问题建立结构化 PhysicsModel。

    Args:
        state:
            当前 Agent 状态。

            正常执行时应已经完成：
            - Question Planner；
            - 可选 RAG 检索。

        modeler:
            实现 PhysicsModeler 协议的物理建模器。

    Returns:
        AgentState:
            建模成功时写入 physics_model；

            当前没有适合 v1 的模型时，
            physics_model 保持 None，
            physics_modeling_error 保持 None；

            建模失败时记录安全错误，
            但不终止整个 Workflow。
    """
    # 每次执行前清理旧的 Physics Modeling 状态，
    # 避免 AgentState 被复用时残留上一轮结果。
    state.physics_model = None
    state.physics_modeling_error = None
    state.physics_model_context = ""

    if state.subject != "physics":
        logger.info(
            f"请求 {state.request_id} 不是物理问题，"
            "跳过 Physics Modeling"
        )

        return state

    if (
        state.plan is None
        or not state.plan.needs_calculation
    ):
        logger.info(
            f"请求 {state.request_id} "
            "不需要物理计算建模，"
            "跳过 Physics Modeling"
        )

        return state

    # Physics Modeling 发生在完整 build_prompt_context
    # 之前，因此这里提前使用统一纯函数构建教材上下文。
    #
    # 后续 build_prompt_context 再次执行时会使用
    # 同一函数，不会产生两套格式规则。
    state.knowledge_context = (
        build_knowledge_context(state)
    )

    logger.info(
        f"请求 {state.request_id} "
        "开始执行 Physics Modeling"
    )

    try:
        physics_model = await modeler.model(
            question=state.question,
            education_stage=(
                state.education_stage
            ),
            knowledge_context=(
                state.knowledge_context
            ),
            conversation_state=state,
        )

    except ContextBudgetExceeded:
        raise

    except PhysicsModelingError as exc:
        # 预期内的可降级错误，例如：
        # API 调用失败、非法 JSON、Schema 校验失败。
        state.physics_modeling_error = str(exc)

        logger.warning(
            f"请求 {state.request_id} "
            f"Physics Modeling 失败：{exc}"
        )

        return state

    except Exception as exc:
        # 未预期异常只记录服务端日志，
        # 不向用户暴露内部实现信息。
        state.physics_modeling_error = (
            "Physics Modeling 发生未预期错误"
        )

        # 只记类型名：异常原文可能夹带题目文本或模型输出，落盘即泄露。
        logger.error(
            f"请求 {state.request_id} "
            "Physics Modeling 发生未预期错误"
            f"（错误类型={type(exc).__name__}）"
        )

        return state

    if physics_model is None:
        logger.info(
            f"请求 {state.request_id} "
            "当前没有适合 v1 的 PhysicsModel"
        )

        return state

    state.physics_model = physics_model

    logger.info(
        f"请求 {state.request_id} "
        "Physics Modeling 完成："
        f"law={physics_model.law_name}, "
        "target="
        f"{physics_model.target_quantity.symbol}, "
        "has_calculation_expression="
        f"{physics_model.calculation_expression is not None}"
    )

    return state
