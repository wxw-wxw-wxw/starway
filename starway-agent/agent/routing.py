"""
Agent 条件路由规则。

该模块只负责根据 QuestionPlan 判断工作流应该执行哪些能力。

当前第一阶段只实现知识库检索路由：
- 明确需要检索时执行 RAG；
- 明确不需要且置信度足够高时跳过 RAG；
- 计划缺失或置信度较低时保守执行 RAG。

后续可以继续增加：
- 数学工具路由；
- 答案验证路由；
- 引用检查路由。
"""

from agent.schemas import AgentState


DEFAULT_RETRIEVAL_CONFIDENCE_THRESHOLD = 0.7


def should_retrieve_context(
    state: AgentState,
    confidence_threshold: float = (
        DEFAULT_RETRIEVAL_CONFIDENCE_THRESHOLD
    ),
) -> bool:
    """
    判断本轮 Agent 是否应该执行知识库检索。

    Args:
        state:
            当前 Agent 状态，可能已经包含 QuestionPlan。

        confidence_threshold:
            允许规划器跳过 RAG 的最低置信度。

            只有当规划结果明确表示不需要检索，
            并且 confidence 大于等于该阈值时，
            才会真正跳过知识库。

    Returns:
        bool:
            True 表示执行向量检索；
            False 表示跳过向量检索。

    Raises:
        ValueError:
            confidence_threshold 不在 0～1 范围内。

    路由策略：
        1. 没有计划时，保守检索；
        2. 计划明确需要检索时，执行检索；
        3. 计划置信度不足时，保守检索；
        4. 只有高置信度且明确不需要检索时才跳过。
    """
    if not 0.0 <= confidence_threshold <= 1.0:
        raise ValueError(
            "confidence_threshold 必须位于 0～1 之间"
        )

    # 规划节点没有成功生成计划时，
    # 不能贸然跳过教材知识库。
    if state.plan is None:
        return True

    # 规划器明确要求查询教材、教辅或课程资料。
    if state.plan.needs_retrieval:
        return True

    # 当前 confidence 仍然只是模型自报告的置信度。
    # 在低置信度情况下采用保守策略，继续执行 RAG。
    if state.plan.confidence < confidence_threshold:
        return True

    # 只有高置信度且明确不需要检索时跳过 RAG。
    return False

def should_execute_calculation(
    state: AgentState,
) -> bool:
    """
    判断是否应该进入数学任务提取和执行流程。

    Args:
        state:
            当前 Agent 状态。

    Returns:
        bool:
            QuestionPlan 明确要求计算时返回 True；
            计划缺失或不需要计算时返回 False。

    说明：
        当前不使用 confidence 强制开启数学工具。

        原因是对非数学问题错误调用提取器没有明显收益，
        而且可能增加模型调用成本和误提取风险。
    """
    if state.plan is None:
        return False

    return state.plan.needs_calculation