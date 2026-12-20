"""
复习评价工作流。

流程固定为：校验请求与作答 → 组装可信题面、学生作答和评分材料 →
调用结构化模型 → 严格校验 → 返回结论、置信度、公开反馈和内部理由。

边界：

- 复用 `agent.review.clients` 的结构化客户端，以及 Runtime 已有的日志、
  超时和取消设施；不复用主线规划器链、检索判断链和答案生成链；
- 评价依据来自只读上下文的题目快照、标准答案和评分规则，
  不按关键词匹配，也不读取主线历史；
- 模型输出只是业务建议：结论只能是 passed/partial/failed，
  状态转移、下一题和整场结论由 Go 再次校验并执行；
- 不写任何业务状态，不决定复习时间、阶段和题数；
- 第一版不自动重试、不做复杂置信度模型，也不接入作业或教师评价。

公开反馈会进入面向学生的反馈消息；内部理由只入库，
两者都不进入日志。
"""

import logging
from dataclasses import dataclass

from agent.review.clients import (
    ReviewModelError,
    ReviewStructuredModel,
)
from agent.review.prompts import (
    build_review_evaluation_messages,
)
from agent.review.schemas import ReviewEvaluationOutput
from contracts.agent_runtime import (
    AgentRuntimeRequest,
    AgentRuntimeReviewEvaluationOutput,
)
from services.review_context_repository import ReviewContext


logger = logging.getLogger(__name__)

# Go 在开始评价运行前会把题目重置为这个状态，其他状态不允许评价。
REVIEW_EVALUATION_ITEM_STATUS = "pending_evaluation"

# 评价同样只返回一个结构化对象，4096 个输出 Token 远高于反馈和理由的实际上限。
REVIEW_EVALUATION_MAX_OUTPUT_TOKENS = 4_096

# 冻结文档第 22 节：学生答案最多 10000 字符，与 Go 侧常量一致。
MAX_REVIEW_STUDENT_ANSWER_LENGTH = 10_000


class ReviewEvaluationStateError(ReviewModelError):
    """
    评价请求指向的题目或作答不满足评价前置条件。

    这属于请求与数据库状态不一致：Go 保存评价结果时也会按状态拒绝，
    Python 提前失败是为了不白白消耗一次模型调用。
    """

    code = "review_state_invalid"

    def __init__(
        self,
        safe_message: str = (
            "本题当前不能评价，请重新打开复习"
        ),
    ) -> None:
        super().__init__(safe_message)


@dataclass(frozen=True)
class ReviewEvaluationResult:
    """一次评价的结果，只包含内部协议需要的结构。"""

    output: AgentRuntimeReviewEvaluationOutput

    item_ordinal: int


def ensure_review_evaluation_ready(
    context: ReviewContext,
) -> str:
    """
    校验评价前置条件并返回学生作答原文。

    题面、标准答案和评分规则由上下文仓储保证非空；
    这里只补上仓储不判定的两点：题目状态和学生作答的长度与空值。
    """
    item = context.target_item

    if item.status != REVIEW_EVALUATION_ITEM_STATUS:
        raise ReviewEvaluationStateError()

    # 评分规则为空对象时没有任何可对照的评分项，
    # 与字段缺失一样无法评价，统一按缺少评价依据处理。
    if (
        item.question_content is None
        or item.standard_answer is None
        or not item.grading_rules
    ):
        raise ReviewEvaluationStateError(
            "本题缺少评价依据，请重新打开复习"
        )

    student_answer = item.student_answer

    if student_answer is None or not student_answer.strip():
        raise ReviewEvaluationStateError(
            "本题没有可评价的学生作答"
        )

    if (
        len(student_answer)
        > MAX_REVIEW_STUDENT_ANSWER_LENGTH
    ):
        raise ReviewEvaluationStateError(
            "本题的学生作答过长，无法评价"
        )

    return student_answer


async def run_review_evaluation_workflow(
    *,
    request: AgentRuntimeRequest,
    context: ReviewContext,
    model_client: ReviewStructuredModel,
    model: str,
    timeout_seconds: float,
    max_output_tokens: int = (
        REVIEW_EVALUATION_MAX_OUTPUT_TOKENS
    ),
) -> ReviewEvaluationResult:
    """
    执行一次复习评价运行。

    调用方保证 request.mode 是 review_evaluate：
    请求契约已经按模式校验过字段组合，路由层也按模式分派。

    取消（asyncio.CancelledError）原样传播，
    被取消的模型调用不会再产生第二次请求。
    """
    if request.mode != "review_evaluate":
        raise ValueError(
            "复习评价工作流只接受 review_evaluate 请求"
        )

    ensure_review_evaluation_ready(context)

    messages = build_review_evaluation_messages(
        context=context
    )

    output = await model_client.complete_structured(
        schema=ReviewEvaluationOutput,
        messages=messages,
        model=model,
        max_output_tokens=max_output_tokens,
        timeout_seconds=timeout_seconds,
    )

    # 冻结文档第 26 节：日志只记录编号、模式、阶段、降级和结果枚举，
    # 不记录作答、标准答案、评分规则、公开反馈和内部理由。
    logger.info(
        "review evaluation completed",
        extra={
            "request_id": request.request_id,
            "mode": "review_evaluate",
            "review_session_id": str(
                context.session.id
            ),
            "review_item_id": str(
                context.target_item.id
            ),
            "item_ordinal": (
                context.target_item.ordinal
            ),
            "plan_stage": context.plan.stage,
            "difficulty": (
                context.target_item.difficulty
            ),
            "degrade_reasons": list(
                context.degrade_reasons
            ),
            "student_answer_length": len(
                context.target_item.student_answer or ""
            ),
            "result": output.result,
        },
    )

    return ReviewEvaluationResult(
        output=output.to_runtime_output(),
        item_ordinal=context.target_item.ordinal,
    )
