"""
复习出题工作流。

流程固定为：校验请求 → 选择题目要求 → 生成结构化候选 →
检查题面、答案与评分规则 → 通过后返回出题结构。校验拒绝时只允许返修一次。

边界：

- 复用 `agent.review.clients` 的结构化客户端，以及 Runtime 已有的日志、
  超时和取消设施；不复用主线规划器链、检索判断链和答案生成链；
- 只读上下文由调用方通过 `ReviewContextRepository` 加载后传入，
  本模块不访问数据库、Redis 和业务状态；
- 一次运行只生成一道题，题数和下一题由 Go 的确定性规则决定；
- 不决定复习时间、阶段、结果，也不写入任何业务状态。

隐藏标准答案和评分规则只出现在返回的内部协议结构里，
由 Go 校验后入库，绝不直接进入面向学生的响应。
"""

import asyncio
import logging
from dataclasses import dataclass

from agent.review.clients import (
    ReviewModelError,
    ReviewModelTimeoutError,
    ReviewOutputInvalidError,
    ReviewStructuredModel,
)
from agent.review.prompts import (
    REVIEW_GENERATION_OPTIONAL_SECTIONS,
    REVIEW_GENERATION_TRIM_ORDER,
    REVIEW_STAGE_MEANINGS,
    ReviewQuestionRequirement,
    build_review_generation_check_messages,
    build_review_generation_messages,
)
from agent.review.schemas import ReviewGenerationCheckOutput, ReviewGenerationOutput
from contracts.agent_runtime import (
    AgentReviewDifficulty,
    AgentRuntimeRequest,
    AgentRuntimeReviewGenerationOutput,
)
from services.review_context_repository import ReviewContext
from services.token_budget import estimate_messages_tokens


logger = logging.getLogger(__name__)

# 出题只返回一题，4096 个输出 Token 远高于题目和参考答案的实际上限，
# 只用于阻止模型无限输出；被截断的 JSON 会稳定失败为 review_output_invalid。
REVIEW_GENERATION_MAX_OUTPUT_TOKENS = 4_096
REVIEW_GENERATION_CHECK_MAX_OUTPUT_TOKENS = 1_024

# 冻结文档第 21 节：复习上下文目标输入不超过 7000 Token。
#
# 上下文仓储已经按固定子预算裁剪过一次，这里是提示词层的二次确认：
# 加上 JSON 框架后仍然超预算时，按固定顺序整段丢弃可选区块。
MAX_REVIEW_GENERATION_PROMPT_TOKENS = 7_000

# Go 在开始出题运行前会把题目重置为这个状态，其他状态不允许出题。
REVIEW_GENERATION_ITEM_STATUS = "pending_generation"

# 一场复习最多三题，超出说明数据库状态异常。
MAX_REVIEW_SESSION_ITEM_COUNT = 3

REVIEW_DIFFICULTIES: tuple[AgentReviewDifficulty, ...] = (
    "basic",
    "medium",
    "advanced",
)


class ReviewGenerationStateError(ReviewModelError):
    """
    出题请求指向的题目不在可出题状态。

    这属于请求与数据库状态不一致：Go 保存生成结果时也会按状态拒绝，
    Python 提前失败是为了不白白消耗一次模型调用。
    """

    code = "review_state_invalid"

    def __init__(
        self,
        safe_message: str = (
            "本次复习的状态已经变化，请重新打开复习"
        ),
    ) -> None:
        super().__init__(safe_message)


@dataclass(frozen=True)
class ReviewGenerationResult:
    """一次出题的结果，只包含内部协议需要的结构。"""

    output: AgentRuntimeReviewGenerationOutput

    requirement: ReviewQuestionRequirement


def select_review_question_requirement(
    context: ReviewContext,
) -> ReviewQuestionRequirement:
    """
    从只读上下文里选出本次出题的确定性要求。

    难度只取数据库里已经写好的题目难度：Go 保存生成结果时会逐字比对
    这个字段，Python 不能自己按阶段推算一套难度。
    """
    item = context.target_item

    if item.status != REVIEW_GENERATION_ITEM_STATUS:
        raise ReviewGenerationStateError()

    if item.difficulty not in REVIEW_DIFFICULTIES:
        raise ReviewGenerationStateError(
            "本次复习的题目难度无效，请重新打开复习"
        )

    stage = context.plan.stage

    if stage not in REVIEW_STAGE_MEANINGS:
        raise ReviewGenerationStateError(
            "本次复习的阶段无效，请重新打开复习"
        )

    if not 1 <= item.ordinal <= (
        MAX_REVIEW_SESSION_ITEM_COUNT
    ):
        raise ReviewGenerationStateError(
            "本次复习的题号无效，请重新打开复习"
        )

    item_count = context.session.item_count

    # 数据库里的题数是"本场已经正式出过的题数"：Go 在保存生成结果时才推进它，
    # 所以第一题出题时它是 0；本场一共几题由 Go 按每次评价结果决定，Python
    # 不知道也不假设。这里只要求它与当前题号自洽。
    if item_count != item.ordinal - 1:
        raise ReviewGenerationStateError(
            "本次复习的题数无效，请重新打开复习"
        )

    return ReviewQuestionRequirement(
        difficulty=item.difficulty,
        item_ordinal=item.ordinal,
        generated_item_count=item_count,
        stage=stage,
        stage_meaning=REVIEW_STAGE_MEANINGS[stage],
        knowledge_point_name=(
            context.knowledge_point.display_name
        ),
        subject=context.knowledge_point.subject,
        education_stage=(
            context.knowledge_point.education_stage
        ),
    )


async def run_review_generation_workflow(
    *,
    request: AgentRuntimeRequest,
    context: ReviewContext,
    model_client: ReviewStructuredModel,
    model: str,
    timeout_seconds: float,
    max_output_tokens: int = (
        REVIEW_GENERATION_MAX_OUTPUT_TOKENS
    ),
) -> ReviewGenerationResult:
    """
    执行一次复习出题运行。

    调用方保证 request.mode 是 review_generate：
    请求契约已经按模式校验过字段组合，路由层也按模式分派。

    取消（asyncio.CancelledError）原样传播，
    被取消的模型调用不会再产生第二次请求。
    """
    if request.mode != "review_generate":
        raise ValueError(
            "复习出题工作流只接受 review_generate 请求"
        )

    requirement = (
        select_review_question_requirement(context)
    )
    check_feedback = None
    try:
        # 出题、校验和可能的返修共用一次运行的超时预算。
        async with asyncio.timeout(timeout_seconds):
            for attempt in (1, 2):
                messages, dropped_sections = _build_budgeted_generation_messages(
                    requirement=requirement,
                    context=context,
                    check_feedback=check_feedback,
                )
                output = await model_client.complete_structured(
                    schema=ReviewGenerationOutput,
                    messages=messages,
                    model=model,
                    max_output_tokens=max_output_tokens,
                    timeout_seconds=timeout_seconds,
                )
                _ensure_difficulty_matches(requirement=requirement, output=output)

                check_feedback = await model_client.complete_structured(
                    schema=ReviewGenerationCheckOutput,
                    messages=build_review_generation_check_messages(output),
                    model=model,
                    max_output_tokens=REVIEW_GENERATION_CHECK_MAX_OUTPUT_TOKENS,
                    timeout_seconds=timeout_seconds,
                )
                logger.info(
                    "review generation checked",
                    extra={
                        "request_id": request.request_id,
                        "mode": "review_generate",
                        "attempt": attempt,
                        "verdict": check_feedback.verdict,
                        "issue_kinds": [issue.kind for issue in check_feedback.issues],
                    },
                )
                if check_feedback.verdict == "pass":
                    break
            else:
                raise ReviewOutputInvalidError("本次生成的复习题未通过检查，请重试")
    except TimeoutError as exc:
        raise ReviewModelTimeoutError() from exc

    # 冻结文档第 26 节：日志只记录编号、模式、阶段、降级和结果枚举，
    # 不记录题面、参考答案、评分规则或模型原文。
    logger.info(
        "review generation completed",
        extra={
            "request_id": request.request_id,
            "mode": "review_generate",
            "review_session_id": str(
                context.session.id
            ),
            "review_item_id": str(
                context.target_item.id
            ),
            "item_ordinal": requirement.item_ordinal,
            "plan_stage": requirement.stage,
            "difficulty": requirement.difficulty,
            "dropped_sections": list(
                dropped_sections
            ),
            "degrade_reasons": list(
                context.degrade_reasons
            ),
            "prompt_tokens": estimate_messages_tokens(messages),
            "question_type": output.question_type,
            "knowledge_point_count": len(
                output.knowledge_points
            ),
        },
    )

    return ReviewGenerationResult(
        output=output.to_runtime_output(),
        requirement=requirement,
    )


def _build_budgeted_generation_messages(
    *,
    requirement: ReviewQuestionRequirement,
    context: ReviewContext,
    budget_tokens: int = (
        MAX_REVIEW_GENERATION_PROMPT_TOKENS
    ),
    check_feedback: ReviewGenerationCheckOutput | None = None,
) -> tuple[list[dict[str, str]], tuple[str, ...]]:
    """
    组装提示词，并在超预算时按固定顺序丢弃可选区块。

    固定要求、知识点和系统规则永远保留；
    被丢弃的区块名只有固定枚举，可以安全写进日志。
    """
    included = [
        section
        for section in REVIEW_GENERATION_OPTIONAL_SECTIONS
        if _has_section(section=section, context=context)
    ]
    droppable = [
        section for section in REVIEW_GENERATION_TRIM_ORDER
        if section in included
    ]
    dropped: list[str] = []

    while True:
        messages = build_review_generation_messages(
            requirement=requirement,
            context=context,
            included_sections=tuple(included),
            check_feedback=check_feedback,
        )

        if (
            estimate_messages_tokens(messages)
            <= budget_tokens
        ):
            return messages, tuple(dropped)

        if not droppable:
            # 只剩固定字段仍然超预算：不再调用模型，直接失败。
            raise ReviewGenerationStateError(
                "本次复习的上下文过长，请稍后重试"
            )

        section = droppable.pop(0)
        dropped.append(section)
        included.remove(section)


def _has_section(
    *,
    section: str,
    context: ReviewContext,
) -> bool:
    """判断可选区块在本次上下文里是否真的有内容。"""
    if section == "profile":
        return context.profile is not None

    if section == "learning_events":
        return bool(context.learning_events)

    if section == "source_excerpts":
        return bool(context.source_excerpts)

    return bool(context.completed_items)


def _ensure_difficulty_matches(
    *,
    requirement: ReviewQuestionRequirement,
    output: ReviewGenerationOutput,
) -> None:
    """
    确认模型回显的难度就是要求里的难度。

    Go 保存生成结果时会比对题目难度，提前失败可以避免
    难度不符的题目进入数据库。
    """
    if output.difficulty == requirement.difficulty:
        return

    raise ReviewOutputInvalidError(
        "复习模型返回的难度与要求不一致，"
        "请重新发起本次复习"
    )
