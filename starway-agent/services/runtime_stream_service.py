"""
Agent Runtime 的 NDJSON 流式传输编排服务。

该模块负责：

1. 启动注入的工作流执行器；
2. 将文本片段转换成 Runtime 事件；
3. 定时发送内部心跳；
4. 限制公开文本总长度和单个 delta 大小；
5. 处理截止时间、取消和安全错误；
6. 保证每次运行只有一个终止事件；
7. 校验复习完成载荷与运行模式匹配。

该模块不负责：

- 创建真实模型客户端；
- 读取数据库或 Redis；
- 决定 main、side 和复习模式的具体工作流；
- 保存消息、运行状态或记忆；
- 把隐藏标准答案、评分规则和内部理由交给学生。
"""

import asyncio
import collections
from collections.abc import (
    AsyncIterator,
    Awaitable,
    Callable,
    Iterator,
)
from contextlib import suppress
from dataclasses import dataclass, field
from datetime import UTC, datetime
from uuid import UUID
from typing import Literal, Protocol, TypeAlias

from contracts.agent_runtime import (
    MAX_DELTA_BYTES,
    MAX_MAIN_ANSWER_LENGTH,
    MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
    MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
    MAX_SIDE_ANSWER_LENGTH,
    AgentRuntimeCompletedEvent,
    AgentRuntimeDeltaEvent,
    AgentRuntimeErrorEvent,
    AgentRuntimeEvent,
    AgentRuntimeHeartbeatEvent,
    AgentRuntimeMainResultOutput,
    AgentRuntimeNoticeEvent,
    AgentRuntimeProgressEvent,
    AgentRuntimeRequest,
    AgentRuntimeReviewEvaluationOutput,
    AgentRuntimeReviewGenerationOutput,
    AgentRuntimeStep,
    AgentRuntimeStepEvent,
    AgentRuntimeVisionAnalysisEvent,
    main_result_frame_fits,
    validate_agent_runtime_event_for_mode,
    validate_agent_runtime_event_for_request,
)
from core.logger import logger
from services.vision_analysis_service import (
    VisionAnalysisResult,
)


DEFAULT_HEARTBEAT_INTERVAL_SECONDS = 10.0

DEFAULT_EVENT_QUEUE_SIZE = 32

DEFAULT_PIN_DRIFT_FINAL_WAIT_SECONDS = 1.0

# 流收口的有界等待上限：吞掉取消的依赖不能拖住关闭。到限未退出的任务保留
# 归属登记，迟到结果只回收，绝不清空登记伪称完成。
DEFAULT_TEARDOWN_LIMIT_SECONDS = 1.0


PinDriftAssessmentCode: TypeAlias = Literal[
    "pin_drift",
    "pin_related",
]


class RuntimePinDriftDetector(Protocol):
    """提供失败关闭的 Pin 偏离检测能力。"""

    async def assess(
        self,
        request: AgentRuntimeRequest,
    ) -> PinDriftAssessmentCode | None:
        """返回安全分类代码；检测不可用时返回空值。"""


class RuntimeWorkflowExecutionError(RuntimeError):
    """
    工作流执行器可以安全交给传输层的运行错误。

    safe_message 可以发送给 Go；
    原始异常应通过异常链保留在服务端日志中。
    """

    def __init__(
        self,
        *,
        code: str,
        safe_message: str,
        retryable: bool,
    ) -> None:
        super().__init__(safe_message)

        self.code = code
        self.safe_message = safe_message
        self.retryable = retryable


@dataclass(frozen=True)
class RuntimeStructuredCompletion:
    """
    复习工作流成功结束时给出的内部结构化载荷。

    output 只允许出现在内部 completed 事件里：它是 Go 的待提交候选，
    提交数据库事务之前不得转发给浏览器；隐藏字段因此不能进入
    delta、notice、error 或普通日志。main/side 不产生该载荷，
    回答文本仍然只由 delta 累积。
    """

    output: (
        AgentRuntimeReviewGenerationOutput
        | AgentRuntimeReviewEvaluationOutput
    )


@dataclass(frozen=True)
class RuntimeMainResult:
    """
    双路径新主线成功结束时给出的正式主结果载荷。

    它只在完成的终帧出现：正式正文与结果事实一起交给 Go 校验，
    绝不提前通过 delta 把候选正文交给回调。载荷是领域释放结果的
    冻结副本，构建后不再读取领域对象。

    ``guard`` 是**同步**的发布前复核：流服务在**最后一次异步等待之后、
    编码并发布成功终帧之前**调用它。它只读终态（预算、期限、借用资源
    绑定），自身不做任何等待；抛出受控错误时，流服务改为发送该错误帧。
    """

    result: AgentRuntimeMainResultOutput = field(repr=False)
    guard: Callable[[], None] | None = field(default=None, repr=False)
    # 受控的**取消入口**：外部取消时由流服务调用，幂等关闭**本次运行**的原共享
    # 预算。由执行器从类型化运行绑定构造；流服务不读闭包私有内容、不新建预算、
    # 不碰其它运行的预算。
    close_budget: Callable[[], None] | None = field(default=None, repr=False)
    # 终止性收尾（取消/发布前复核失败）时撤销**本次运行**真实绑定对象的签发资格。
    revoke_release: Callable[[], None] | None = field(default=None, repr=False)


@dataclass(frozen=True)
class RuntimeRunTerminalSettler:
    """一次请求的终止性收口入口（**请求范围**，由执行器从类型化绑定构造）。

    它在请求**开始**时就随流交出，因此"结果已签发但尚未交付给流服务"这一段
    窗口内的取消、提前关闭、截止与终止性失败，也能关闭本请求原预算并撤销
    本请求真实绑定的签发资格——不必等到 RuntimeMainResult 被消费。

    只持有本请求的原预算与已签发对象（经核验的运行归属：执行器由类型化绑定
    构造，`run_id` 用于归属核对），绝不借用其他请求的入口，不清空全局台账，
    不关闭借用资源。
    """

    run_id: UUID = field(repr=False)
    close_budget: Callable[[], None] = field(repr=False)
    revoke_release: Callable[[], None] = field(repr=False)
    has_release: Callable[[], bool] = field(default=lambda: False, repr=False)
    close_request: Callable[["TerminalReason", float], Awaitable["RequestCloseReport"]] | None = field(default=None, repr=False)


TerminalReason = Literal[
    "completed",
    "internal_deadline",
    "external_cancel",
    "runtime_error",
    "publish_failed",
    "application_shutdown",
]


@dataclass(frozen=True)
class RequestCloseReport:
    complete: bool
    reason: TerminalReason
    active_owned_tasks: int
    request_resources_closed: bool
    timed_out: bool


@dataclass(frozen=True)
class FactoryCloseReport:
    complete: bool
    active_sessions: int
    active_owned_tasks: int
    timed_out: bool


@dataclass(frozen=True)
class RuntimeLifecycleCloseReport:
    complete: bool
    factory: FactoryCloseReport
    shared_resources_closed: bool


@dataclass(frozen=True)
class _EncodedTerminal:
    """一次终帧编码的**真实结果**：帧文本 + 该帧是否携带成功语义。

    流服务据此在**交出该帧之前**就知道将要交付的是 completed 还是 error，
    因此"成功交付状态"既不依赖调用者再取一次生成器，也不会把编码失败
    误标为成功。
    """

    frame: str
    delivered: bool


# 终止性收口钩子自身的失败诊断（**只放固定码**，无正文、无对象引用、有界）。
_TERMINAL_SETTLE_DIAGNOSTICS: collections.deque[str] = collections.deque(maxlen=32)


def terminal_settle_diagnostics() -> tuple[str, ...]:
    """只读诊断：终止性收口钩子曾失败过的固定码（不含正文，不持有对象）。"""
    return tuple(_TERMINAL_SETTLE_DIAGNOSTICS)


@dataclass(frozen=True)
class RuntimeStep:
    """
    双路径主线的轻量步骤事件。

    只承载受控角色/阶段/动作/状态、耗时、固定 code 与证据引用；
    它报告事实，不携带任何探索正文或候选内容。
    """

    step: AgentRuntimeStep


def uses_pin_drift_notice(mode: str) -> bool:
    """
    判断本次运行是否需要并行启动 Pin 偏离检测。

    复习运行复用同一条流服务，但冻结文档要求复习不产生 Pin notice，
    因此按模式关闭检测，而不是给复习另建一条流或第二套设施。
    """
    return mode in ("main", "side")


RuntimeWorkflowExecutor: TypeAlias = Callable[
    [AgentRuntimeRequest],
    AsyncIterator[
        str
        | RuntimeStructuredCompletion
        | RuntimeMainResult
        | RuntimeStep
        | VisionAnalysisResult
    ],
]


@dataclass(frozen=True)
class _WorkflowFailure:
    """
    工作流生产任务传递给响应消费者的失败结果。
    """

    error: Exception


class _InternalProtocolViolation(RuntimeError):
    """
    流内部协议违规：事件与请求不匹配，或状态机被违反。

    它不携带任何可公开文本，只用于让 stream() 统一失败关闭，
    保证每次运行最多只有一个终止事件。
    """


_WORKFLOW_FINISHED = object()

# _safe_failure_classification 对无法归类的异常使用的稳定错误码。
_UNCLASSIFIED_FAILURE_CODE = "unclassified"


def _safe_failure_classification(error: BaseException) -> tuple[str, str]:
    """
    取出可以安全写进日志的失败分类。

    只回"稳定错误码 + 异常类型名"两项，两者都不含数据：
      * 已知运行错误回它自己在构造时声明的安全错误码；
      * 其余一律归到固定码。

    刻意不读异常消息、args 或 repr：这些字段可能夹带用户问题、模型正文、
    图片地址等本轮输入，是日志泄露的实际入口。
    """
    if isinstance(error, RuntimeWorkflowExecutionError):
        return error.code, type(error).__name__

    # Import only when classifying an actual failure. This keeps the normal
    # Runtime import graph independent from the model client implementation.
    try:
        from agent.dual_path.model_client import (
            MODEL_CLIENT_ERROR_CODES,
            ModelClientError,
        )
        if isinstance(error, ModelClientError):
            try:
                code = getattr(error, "code", None)
            except Exception:
                code = None
            if type(code) is str and code in MODEL_CLIENT_ERROR_CODES:
                return code, type(error).__name__
            return _UNCLASSIFIED_FAILURE_CODE, type(error).__name__
    except Exception:
        pass

    return _UNCLASSIFIED_FAILURE_CODE, type(error).__name__


def _encode_event(
    event: AgentRuntimeEvent,
) -> str:
    """
    将一个 Runtime 事件编码成一行 NDJSON。
    """
    return event.model_dump_json() + "\n"


def _split_utf8_chunks(
    content: str,
    *,
    max_bytes: int = MAX_DELTA_BYTES,
) -> Iterator[str]:
    """
    按 UTF-8 字节上限安全切分文本。

    逐个 Unicode 字符累计，
    不会从一个中文字符的编码中间截断。
    """
    if max_bytes <= 0:
        raise ValueError(
            "max_bytes 必须是正整数"
        )

    if not content:
        return

    characters: list[str] = []
    current_size = 0

    for character in content:
        character_size = len(
            character.encode("utf-8")
        )

        if (
            characters
            and current_size + character_size
            > max_bytes
        ):
            yield "".join(characters)

            characters = []
            current_size = 0

        characters.append(character)
        current_size += character_size

    if characters:
        yield "".join(characters)


class RuntimeStreamService:
    """
    将工作流文本输出转换成受约束的 NDJSON 事件流。
    """

    def __init__(
        self,
        executor: RuntimeWorkflowExecutor,
        *,
        heartbeat_interval_seconds: float = (
            DEFAULT_HEARTBEAT_INTERVAL_SECONDS
        ),
        event_queue_size: int = (
            DEFAULT_EVENT_QUEUE_SIZE
        ),
        pin_drift_detector: RuntimePinDriftDetector | None = None,
        pin_drift_final_wait_seconds: float = (
            DEFAULT_PIN_DRIFT_FINAL_WAIT_SECONDS
        ),
    ) -> None:
        if heartbeat_interval_seconds <= 0:
            raise ValueError(
                "heartbeat_interval_seconds "
                "必须大于 0"
            )

        if event_queue_size <= 0:
            raise ValueError(
                "event_queue_size 必须大于 0"
            )
        if pin_drift_final_wait_seconds < 0:
            raise ValueError(
                "pin_drift_final_wait_seconds 不能小于 0"
            )

        self._executor = executor
        self._heartbeat_interval_seconds = (
            heartbeat_interval_seconds
        )
        self._event_queue_size = event_queue_size
        self._pin_drift_detector = pin_drift_detector
        self._pin_drift_final_wait_seconds = (
            pin_drift_final_wait_seconds
        )
        # 收口期在册任务：到限未退出的保留归属，迟到结果只回收。
        self._owned_tasks: set["asyncio.Task[object]"] = set()
        # 只读诊断：当前停在 Pin 终局等待的请求编号。仅用于测试观测，
        # 不参与任何控制流（取消入口是每次 stream() 的局部状态，见下）。
        self._final_wait_request_ids: set[str] = set()

    async def stream(
        self,
        request: AgentRuntimeRequest,
    ) -> AsyncIterator[str]:
        """
        执行工作流并生成 NDJSON 事件。

        合法业务请求进入流以后，
        所有运行错误都通过 error 事件返回。

        图片请求比纯文字请求多一道视觉闸门：必须先收到一条与
        原请求逐项一致的视觉结果，sufficient 之后才继续回答；
        非充分状态是唯一允许"没有 delta 也正常完成"的主线分支。
        """
        if self._deadline_has_passed(request):
            yield self._encode_error(
                request_id=request.request_id,
                code="deadline_exceeded",
                message="AI 回答处理超时，请重试",
                retryable=True,
            )
            return

        has_images = bool(request.images)
        pin_drift_enabled = (
            self._pin_drift_detector is not None
            and uses_pin_drift_notice(request.mode)
        )

        # 双路径主线的正式正文只在完成终帧的主结果载荷里给出：
        # 这条分支全程不接受 delta 或普通文本。
        is_dual_path = request.execution_selection == "dual_path"

        # **请求范围收口入口：在产生任何运行副作用之前同步取得**。
        # 它不进事件队列——消费者停在第一帧、不再取用生成器时也能收口。
        # 身份核对不通过时固定受控拒绝，且不做任何运行器调用。
        request_settler: RuntimeRunTerminalSettler | None = None
        if is_dual_path:
            try:
                request_settler = self._executor.begin_dual_path_request(  # type: ignore[attr-defined]
                    request
                )
            except RuntimeWorkflowExecutionError as exc:
                yield self._encode_error(
                    request_id=request.request_id,
                    code=exc.code,
                    message=exc.safe_message,
                    retryable=exc.retryable,
                )
                return
            except Exception:
                logger.error(
                    f"请求 {request.request_id} 的双路径入口登记失败"
                )
                yield self._encode_error(
                    request_id=request.request_id,
                    code="agent_runtime_failed",
                    message="AI 服务暂时不可用，请稍后重试",
                    retryable=True,
                )
                return

        event_queue: asyncio.Queue[object] = (
            asyncio.Queue(
                maxsize=self._event_queue_size,
            )
        )

        producer_task = asyncio.create_task(
            self._produce_workflow_output(
                request=request,
                event_queue=event_queue,
            ),
            name=(
                "agent-runtime-"
                f"{request.request_id}"
            ),
        )
        pin_drift_task: asyncio.Task[
            PinDriftAssessmentCode | None
        ] | None = None
        # 图片主线在 sufficient 视觉结果之前不得启动 Pin 检测：
        # 读图阶段不应产生与图片内容无关的 Pin 事件。
        pin_drift_started = False
        if pin_drift_enabled and not has_images:
            pin_drift_task = asyncio.create_task(
                self._assess_pin_drift(request),
                name=(
                    "agent-runtime-pin-drift-"
                    f"{request.request_id}"
                ),
            )
            pin_drift_started = True

        answer_length = 0
        has_answer_delta = False
        completion: (
            RuntimeStructuredCompletion | None
        ) = None
        main_result: RuntimeMainResult | None = None
        vision_result: VisionAnalysisResult | None = None
        last_step_sequence = 0
        # **本次请求**的受控取消/撤销入口：请求范围局部状态，绝不放进服务实例
        # 字段——共用同一服务的并发请求会互相覆盖。没有取得入口时保持 None，
        # 不借用上一请求或其它运行的入口兜底。
        request_close_budget: Callable[[], None] | None = None
        request_revoke_release: Callable[[], None] | None = None
        # 成功终帧是否已交付：交付之后的正常关闭不得被误判为失败收口。
        # 它由**真实编码结果**决定，且在该帧被交出之前就已确定。
        terminal_delivered = False
        terminal_reason: TerminalReason = "runtime_error"

        try:
            yield self._encode_request_validated(
                request=request,
                event=AgentRuntimeProgressEvent(
                    type="progress",
                    request_id=request.request_id,
                    stage=(
                        "analyzing_images"
                        if has_images
                        else "planning"
                    ),
                ),
            )

            while True:
                remaining_seconds = (
                    self._remaining_seconds(
                        request
                    )
                )

                if remaining_seconds <= 0:
                    terminal_reason = "internal_deadline"
                    yield self._encode_error(
                        request_id=request.request_id,
                        code="deadline_exceeded",
                        message=(
                            "AI 回答处理超时，请重试"
                        ),
                        retryable=True,
                    )
                    return

                wait_seconds = min(
                    self._heartbeat_interval_seconds,
                    remaining_seconds,
                )

                try:
                    item = await asyncio.wait_for(
                        event_queue.get(),
                        timeout=wait_seconds,
                    )

                except TimeoutError:
                    if self._deadline_has_passed(
                        request
                    ):
                        terminal_reason = "internal_deadline"
                        yield self._encode_error(
                            request_id=(
                                request.request_id
                            ),
                            code="deadline_exceeded",
                            message=(
                                "AI 回答处理超时，"
                                "请重试"
                            ),
                            retryable=True,
                        )
                        return

                    yield _encode_event(
                        AgentRuntimeHeartbeatEvent(
                            type="heartbeat",
                            request_id=(
                                request.request_id
                            ),
                        )
                    )
                    continue

                if (
                    pin_drift_task is not None
                    and pin_drift_task.done()
                ):
                    try:
                        assessment_code = pin_drift_task.result()
                    except asyncio.CancelledError:
                        assessment_code = None
                    except Exception:
                        assessment_code = None
                    pin_drift_task = None
                    if assessment_code is not None:
                        yield self._encode_pin_drift_notice(
                            request_id=request.request_id,
                            code=assessment_code,
                        )

                if item is _WORKFLOW_FINISHED:
                    if has_images and vision_result is None:
                        # 图片请求必须恰好一条视觉结果：运行正常结束却没有
                        # 视觉事件，说明执行器绕过了视觉闸门。
                        logger.error(
                            f"请求 {request.request_id} "
                            "的图片运行缺少视觉分析结果"
                        )
                        raise _InternalProtocolViolation

                    if pin_drift_task is not None:
                        # 只读诊断：标记本请求正停在 Pin 终局等待（测试观测用）。
                        self._final_wait_request_ids.add(request.request_id)
                        try:
                            assessment_code = await asyncio.wait_for(
                                asyncio.shield(pin_drift_task),
                                timeout=(
                                    self._pin_drift_final_wait_seconds
                                ),
                            )
                        except TimeoutError:
                            # 超时取消同样走有界收口：登记归属、一次有界等待、
                            # 迟到结果只回收——吞掉取消的依赖拖不住关闭。
                            settled_task = pin_drift_task
                            settled_task.cancel()
                            self._owned_tasks.add(settled_task)
                            settled_task.add_done_callback(
                                self._reclaim_task
                            )
                            await self._settle_tasks([settled_task])
                            assessment_code = None
                        except asyncio.CancelledError:
                            if pin_drift_task.cancelled():
                                assessment_code = None
                            else:
                                raise
                        except Exception:
                            assessment_code = None
                        finally:
                            self._final_wait_request_ids.discard(
                                request.request_id
                            )
                        pin_drift_task = None
                        if assessment_code is not None:
                            yield self._encode_pin_drift_notice(
                                request_id=request.request_id,
                                code=assessment_code,
                            )

                    if is_dual_path:
                        # 双路径主线必须交出真实的主结果载荷：缺了就说明
                        # 本轮没有经过真实释放边界，绝不能当成成功放行。
                        if main_result is None:
                            # 受限例外：图片三态的非充分结论走既有视觉提前
                            # 完成语义（零下游调用、零答案、无主结果载荷）。
                            # 只有"确实已收到匹配的非充分视觉结果"才允许空收尾。
                            if (
                                has_images
                                and vision_result is not None
                                and vision_result.analysis.status
                                != "sufficient"
                            ):
                                terminal = self._encode_completed(
                                    request=request,
                                    completion=None,
                                )
                                # 先知道真实编码结果，再设置成功交付状态。
                                if terminal.delivered:
                                    terminal_delivered = True
                                    terminal_reason = "completed"
                                yield terminal.frame
                                return

                            logger.error(
                                f"请求 {request.request_id} "
                                "的双路径运行缺少主结果载荷"
                            )
                            raise _InternalProtocolViolation

                        # 发布前复核：在**最后一次异步等待之后、编码并发布成功
                        # 终帧之前**同步复查原预算终态与借用资源绑定。复核之后
                        # 到终帧之间不再插入任何未经复核的等待。
                        guard = main_result.guard
                        if guard is not None:
                            try:
                                guard()
                            except RuntimeWorkflowExecutionError as exc:
                                # 终止性收尾失败：显式撤销本次真实绑定的签发资格。
                                self._run_terminal_hook(request_revoke_release)
                                yield self._encode_error(
                                    request_id=request.request_id,
                                    code=exc.code,
                                    message=exc.safe_message,
                                    retryable=exc.retryable,
                                )
                                return
                            except Exception:
                                logger.error(
                                    f"请求 {request.request_id} "
                                    "的发布前终态复核失败"
                                )
                                yield self._encode_error(
                                    request_id=request.request_id,
                                    code="agent_runtime_failed",
                                    message=(
                                        "AI 服务暂时不可用，请稍后重试"
                                    ),
                                    retryable=True,
                                )
                                return

                        terminal = self._encode_completed(
                            request=request,
                            completion=None,
                            main_result=main_result.result,
                        )
                        if terminal.delivered:
                            terminal_delivered = True
                            terminal_reason = "completed"
                        yield terminal.frame
                        return

                    if not has_answer_delta:
                        # 非充分状态是唯一允许"没有 delta 也正常完成"的
                        # 主线分支：Go 依据该视觉事件给出澄清或重传提示，
                        # 本轮不产生任何上下文、Pin、检索或工具调用。
                        if (
                            has_images
                            and vision_result is not None
                            and vision_result.analysis.status
                            != "sufficient"
                        ):
                            terminal = self._encode_completed(
                                request=request,
                                completion=completion,
                            )
                            if terminal.delivered:
                                terminal_delivered = True
                                terminal_reason = "completed"
                            yield terminal.frame
                            return

                        yield self._encode_error(
                            request_id=(
                                request.request_id
                            ),
                            code=(
                                "answer_generation_failed"
                            ),
                            message=(
                                "AI 回答生成失败，"
                                "请稍后重试"
                            ),
                            retryable=True,
                        )
                        return

                    terminal = self._encode_completed(
                        request=request,
                        completion=completion,
                    )
                    if terminal.delivered:
                        terminal_delivered = True
                        terminal_reason = "completed"
                    yield terminal.frame
                    return

                if isinstance(item, RuntimeStructuredCompletion):
                    if main_result is not None:
                        # 混合结果（反向顺序）：主结果之后再出现复习结构化载荷
                        # 同样是内部协议违规。
                        logger.error(
                            f"请求 {request.request_id} "
                            "在主结果之后仍返回了结构化完成载荷"
                        )
                        raise _InternalProtocolViolation

                    if completion is not None:
                        # 一次运行只允许一个结构化完成载荷：
                        # 出现第二个说明执行器重复结束，属于内部错误。
                        logger.error(
                            f"请求 {request.request_id} "
                            "返回了重复的结构化完成载荷"
                        )
                        yield self._encode_error(
                            request_id=(
                                request.request_id
                            ),
                            code="agent_runtime_failed",
                            message=(
                                "AI 服务暂时不可用，"
                                "请稍后重试"
                            ),
                            retryable=True,
                        )
                        return

                    completion = item
                    continue

                if isinstance(item, RuntimeStep):
                    if main_result is not None:
                        # 终帧之后不得再出现步骤：报告已收口。
                        logger.error(
                            f"请求 {request.request_id} "
                            "在主结果之后仍返回了轻量步骤"
                        )
                        raise _InternalProtocolViolation

                    # 视觉闸门先行：带图运行在读图结论落定之前不允许下游步骤。
                    if has_images and vision_result is None:
                        logger.error(
                            f"请求 {request.request_id} "
                            "在读图结论之前输出了轻量步骤"
                        )
                        raise _InternalProtocolViolation

                    if (
                        vision_result is not None
                        and vision_result.analysis.status
                        != "sufficient"
                    ):
                        logger.error(
                            f"请求 {request.request_id} "
                            "在非充分视觉结论之后仍输出轻量步骤"
                        )
                        raise _InternalProtocolViolation

                    # 步骤编号必须稳定递增：重复或逆序一律拒绝，不把第二次
                    # 工作当成同一编号的重复上报。
                    if item.step.sequence <= last_step_sequence:
                        logger.error(
                            f"请求 {request.request_id} "
                            "的轻量步骤编号不是稳定递增"
                        )
                        raise _InternalProtocolViolation

                    last_step_sequence = item.step.sequence

                    yield self._encode_request_validated(
                        request=request,
                        event=AgentRuntimeStepEvent(
                            type="step",
                            request_id=request.request_id,
                            step=item.step,
                        ),
                    )
                    continue

                if isinstance(item, RuntimeRunTerminalSettler):
                    # 第八轮起：收口入口**不再经事件队列交付**，它由
                    # stream() 在副作用之前同步取得。任何队列里出现的
                    # 残留入口一律拒绝，不静默覆盖已登记的入口。
                    logger.error(
                        f"请求 {request.request_id} 在事件队列中收到了"
                        "终止性收口入口"
                    )
                    raise _InternalProtocolViolation

                if isinstance(item, RuntimeMainResult):
                    if not is_dual_path:
                        # 旧主线/旁路/复习不接新主线载荷。
                        logger.error(
                            f"请求 {request.request_id} "
                            "在非双路径运行中返回了主结果载荷"
                        )
                        raise _InternalProtocolViolation

                    if main_result is not None:
                        # 一次运行只允许一个主结果载荷：出现第二个说明
                        # 执行器重复结束，属于内部错误。
                        logger.error(
                            f"请求 {request.request_id} "
                            "返回了重复的主结果载荷"
                        )
                        raise _InternalProtocolViolation

                    if completion is not None:
                        # 混合结果：复习结构化载荷与主线主结果不得同时出现。
                        logger.error(
                            f"请求 {request.request_id} "
                            "同时返回了结构化完成载荷与主结果载荷"
                        )
                        raise _InternalProtocolViolation

                    if has_images and vision_result is None:
                        # 带图请求必须先通过视觉关卡：主结果不得先于视觉结果。
                        logger.error(
                            f"请求 {request.request_id} "
                            "在读图结论之前返回了主结果"
                        )
                        raise _InternalProtocolViolation

                    if (
                        vision_result is not None
                        and vision_result.analysis.status
                        != "sufficient"
                    ):
                        # 非充分视觉结论与主结果不得并存。
                        logger.error(
                            f"请求 {request.request_id} "
                            "在非充分视觉结论之后仍返回了主结果"
                        )
                        raise _InternalProtocolViolation

                    main_result = item
                    # 记下**本次请求**的取消/撤销入口（请求范围局部状态）。
                    request_close_budget = item.close_budget
                    request_revoke_release = item.revoke_release
                    continue

                if isinstance(item, VisionAnalysisResult):
                    if not has_images:
                        # 纯文字、side 和复习都不进入视觉闸门：
                        # 收到视觉结果说明执行器接错了分支。
                        logger.error(
                            f"请求 {request.request_id} "
                            "的非图片运行返回了视觉分析结果"
                        )
                        raise _InternalProtocolViolation

                    if vision_result is not None:
                        # 一次运行只允许一条视觉结果：
                        # 出现第二条说明执行器重复分析，属于内部错误。
                        logger.error(
                            f"请求 {request.request_id} "
                            "返回了重复的视觉分析结果"
                        )
                        raise _InternalProtocolViolation

                    # 转换点：把分析结果与四个来源字段一起写成协议
                    # 1.3 的视觉事件。新鲜分析与复用分析走同一条路径，
                    # 来源事实原样出发，由 Go 侧持久化。
                    encoded_vision = (
                        self._encode_request_validated(
                            request=request,
                            event=(
                                AgentRuntimeVisionAnalysisEvent(
                                    type="vision_analysis",
                                    request_id=(
                                        request.request_id
                                    ),
                                    analysis=item.analysis,
                                    model_name=item.model_name,
                                    prompt_version=(
                                        item.prompt_version
                                    ),
                                    persistence_schema_version=(
                                        item.persistence_schema_version
                                    ),
                                    repaired=item.repaired,
                                )
                            ),
                        )
                    )

                    vision_result = item
                    yield encoded_vision

                    if item.analysis.status == "sufficient":
                        # 视觉充分之后才允许出现回答文本：
                        # 这里补发 planning，并启动图片运行延迟的 Pin 检测。
                        yield self._encode_request_validated(
                            request=request,
                            event=AgentRuntimeProgressEvent(
                                type="progress",
                                request_id=(
                                    request.request_id
                                ),
                                stage="planning",
                            ),
                        )

                        if (
                            pin_drift_enabled
                            and not pin_drift_started
                        ):
                            pin_drift_task = (
                                asyncio.create_task(
                                    self._assess_pin_drift(
                                        request
                                    ),
                                    name=(
                                        "agent-runtime-"
                                        "pin-drift-"
                                        f"{request.request_id}"
                                    ),
                                )
                            )
                            pin_drift_started = True

                    continue

                if isinstance(
                    item,
                    _WorkflowFailure,
                ):
                    yield self._encode_failure(
                        request_id=request.request_id,
                        error=item.error,
                    )
                    return

                if not isinstance(item, str):
                    yield self._encode_error(
                        request_id=request.request_id,
                        code="agent_runtime_failed",
                        message=(
                            "AI 服务暂时不可用，"
                            "请稍后重试"
                        ),
                        retryable=True,
                    )
                    return

                if is_dual_path:
                    # 双路径主线不允许把候选正文当普通文本流出去：
                    # 正式答案只能来自真实释放边界的主结果载荷。
                    logger.error(
                        f"请求 {request.request_id} "
                        "的双路径运行在释放前输出了正文"
                    )
                    raise _InternalProtocolViolation

                if has_images and (
                    vision_result is None
                    or vision_result.analysis.status
                    != "sufficient"
                ):
                    # 先文本后视觉、缺少视觉结果，或非充分结果之后
                    # 继续输出文本，都属于状态机违规，必须失败关闭。
                    logger.error(
                        f"请求 {request.request_id} "
                        "的图片运行在视觉闸门放行前"
                        "输出了文本"
                    )
                    raise _InternalProtocolViolation

                if not item:
                    continue

                answer_limit = (
                    self._answer_limit(request)
                )

                if (
                    answer_length + len(item)
                    > answer_limit
                ):
                    yield self._encode_error(
                        request_id=request.request_id,
                        code="answer_too_large",
                        message=(
                            "AI 回答超过允许的大小"
                        ),
                        retryable=False,
                    )
                    return

                answer_length += len(item)

                if not has_answer_delta:
                    yield _encode_event(
                        AgentRuntimeProgressEvent(
                            type="progress",
                            request_id=(
                                request.request_id
                            ),
                            stage=(
                                "generating_answer"
                            ),
                        )
                    )

                    has_answer_delta = True

                for delta in _split_utf8_chunks(
                    item
                ):
                    yield _encode_event(
                        AgentRuntimeDeltaEvent(
                            type="delta",
                            request_id=(
                                request.request_id
                            ),
                            content=delta,
                        )
                    )

        except _InternalProtocolViolation:
            # 任何"事件与请求不匹配"或"状态机被违反"的情况都失败关闭：
            # 只回一条固定安全错误，不把内部细节写进响应。
            logger.error(
                f"请求 {request.request_id} 的流内部协议校验失败"
            )
            yield self._encode_error(
                request_id=request.request_id,
                code="agent_runtime_failed",
                message=(
                    "AI 服务暂时不可用，请稍后重试"
                ),
                retryable=True,
            )
            return

        except asyncio.CancelledError:
            # 外部取消：原样传播；终止性收口在 finally 统一执行。
            terminal_reason = "external_cancel"
            raise

        finally:
            # 终止性收口（成功终帧**未**交付时）：只处理本请求——关闭本请求原预算
            # 并撤销本请求真实绑定的签发资格。取消、GeneratorExit/提前关闭、终止性
            # 失败都走这里；成功终帧交付之后的正常关闭不误判为失败。收口自身失败
            # 只记固定诊断，不覆盖正在传播的异常/取消信号。
            if not terminal_delivered:
                if request_settler is not None:
                    self._run_terminal_hook(request_settler.close_budget)
                    self._run_terminal_hook(request_settler.revoke_release)
                else:
                    # 没有取得本请求入口：不得借用其他请求的入口兜底。
                    self._run_terminal_hook(request_close_budget)
                    self._run_terminal_hook(request_revoke_release)

            # 有界收口：先取消并登记归属，再一次有界等待。吞掉取消的依赖不能
            # 拖住关闭；到限未退出的保留在册，迟到结果只回收。
            pending: list[asyncio.Task[object]] = [producer_task]
            if pin_drift_task is not None:
                pending.append(pin_drift_task)

            for task in pending:
                task.cancel()
                self._owned_tasks.add(task)
                task.add_done_callback(self._reclaim_task)

            if request_settler is not None and request_settler.close_request is not None:
                teardown_task = asyncio.create_task(
                    self._finish_request_teardown(
                        pending=pending,
                        request_settler=request_settler,
                        terminal_reason=terminal_reason,
                    ),
                    name=f"agent-runtime-teardown-{request.request_id}",
                )

                self._owned_tasks.add(teardown_task)
                teardown_task.add_done_callback(self._reclaim_task)

                # 父请求再次被取消时，取消继续传播。
                # 独立收尾任务不被连带取消，仍由 _owned_tasks 持有和回收。
                await self._settle_tasks([teardown_task])
            else:
                # 未使用请求工厂的 legacy/side/review 保留原有收口路径。
                await self._settle_tasks(pending)

    async def _finish_request_teardown(
        self,
        *,
        pending,
        request_settler,
        terminal_reason,
    ) -> None:
        try:
            await self._settle_tasks(pending)
        finally:
            # 即使等待 producer 时发生异常，也必须安排请求所有者关闭。
            if request_settler is not None and request_settler.close_request is not None:
                try:
                    close_task = asyncio.create_task(
                        request_settler.close_request(
                            terminal_reason,
                            DEFAULT_TEARDOWN_LIMIT_SECONDS,
                        )
                    )
                except Exception:
                    _TERMINAL_SETTLE_DIAGNOSTICS.append("request_close_failed")
                else:
                    self._owned_tasks.add(close_task)
                    close_task.add_done_callback(self._reclaim_task)

                    await self._settle_tasks([close_task])

                    if close_task.done() and not close_task.cancelled():
                        try:
                            report = close_task.result()
                        except Exception:
                            _TERMINAL_SETTLE_DIAGNOSTICS.append(
                                "request_close_failed"
                            )
                        else:
                            if not report.complete:
                                _TERMINAL_SETTLE_DIAGNOSTICS.append(
                                    "request_close_incomplete"
                                )
                    else:
                        _TERMINAL_SETTLE_DIAGNOSTICS.append(
                            "request_close_incomplete"
                        )

    @staticmethod
    def _run_terminal_hook(hook: "Callable[[], None] | None") -> None:
        """执行本次请求携带的终止性收口钩子；异常不覆盖正在传播的取消。

        钩子自身失败只登记**有界、无正文的固定诊断**：不静默宣称撤销成功，
        不重试、不放行，也绝不用它覆盖正在传播的取消/主故障。
        """
        if hook is None:
            return
        try:
            hook()
        except (KeyboardInterrupt, SystemExit):
            raise
        except BaseException:
            _TERMINAL_SETTLE_DIAGNOSTICS.append("terminal_settle_failed")

    def _reclaim_task(self, task: "asyncio.Task[object]") -> None:
        """回收在册任务：撤销登记并取走结果或异常（迟到结果不进入任何行动）。"""
        self._owned_tasks.discard(task)
        if task.cancelled():
            return
        try:
            task.exception()
        except Exception:
            pass

    async def _settle_tasks(
        self,
        tasks: list["asyncio.Task[object]"],
    ) -> None:
        """有界等待收口：任何失败或被取消都不影响其余任务，绝不无界等待。"""
        if not tasks:
            return

        done, still_pending = await asyncio.wait(
            set(tasks),
            timeout=DEFAULT_TEARDOWN_LIMIT_SECONDS,
        )

        for task in done:
            if task.cancelled():
                continue
            try:
                task.exception()
            except Exception:
                pass

        if still_pending:
            # 到限仍未退出：保留归属（迟到结果只回收），如实登记，不无界等待。
            logger.warning("Runtime 流收口超过有界等待上限，保留在册任务待回收")

    async def _assess_pin_drift(
        self,
        request: AgentRuntimeRequest,
    ) -> PinDriftAssessmentCode | None:
        """检测失败时静默降级，不影响工作流的回答结果。"""
        if self._pin_drift_detector is None:
            return None
        try:
            result = await self._pin_drift_detector.assess(request)
        except asyncio.CancelledError:
            raise
        except Exception:
            logger.warning(
                f"请求 {request.request_id} 的 Pin 偏离检测暂不可用"
            )
            return None
        if result not in {"pin_drift", "pin_related"}:
            return None
        return result

    @staticmethod
    def _encode_pin_drift_notice(
        *,
        request_id: str,
        code: PinDriftAssessmentCode,
    ) -> str:
        """只编码固定代码，不传递模型判断文本或相似度。"""
        return _encode_event(
            AgentRuntimeNoticeEvent(
                type="notice",
                request_id=request_id,
                code=code,
            )
        )

    async def _produce_workflow_output(
        self,
        *,
        request: AgentRuntimeRequest,
        event_queue: asyncio.Queue[object],
    ) -> None:
        """
        在独立任务中消费工作流输出并写入有界队列。

        视觉结果整体入队、不在这里降级成文本：转换点必须能读到
        完整的 VisionAnalysisResult，才能把 analysis 与四个来源字段
        一起写进协议 1.3 的视觉事件。
        """
        try:
            async for content in self._executor(
                request
            ):
                if isinstance(
                    content,
                    RuntimeStructuredCompletion,
                ):
                    await event_queue.put(content)
                    continue

                if isinstance(
                    content,
                    VisionAnalysisResult,
                ):
                    await event_queue.put(content)
                    continue

                if isinstance(content, RuntimeRunTerminalSettler):
                    # 收口入口不经队列交付：执行器若仍产出它，属内部错误。
                    raise TypeError(
                        "终止性收口入口不得经事件队列交付"
                    )

                if isinstance(content, RuntimeStep):
                    await event_queue.put(content)
                    continue

                if isinstance(content, RuntimeMainResult):
                    await event_queue.put(content)
                    continue

                if not isinstance(content, str):
                    raise TypeError(
                        "Runtime 工作流只能输出文本、"
                        "结构化完成载荷、主结果载荷、"
                        "轻量步骤或视觉分析结果"
                    )

                if content:
                    await event_queue.put(content)

        except asyncio.CancelledError:
            raise

        except Exception as exc:
            code, kind = _safe_failure_classification(exc)

            # 只记录安全分类：稳定错误码、异常类型名与请求编号。
            # 不记录回溯——回溯展开会连同局部变量一起打印，把用户问题、
            # 视觉分析结果或内部地址写进日志；异常文本与 args 同样不回显，
            # 它们可能夹带模型正文。
            logger.error(
                f"请求 {request.request_id} "
                f"的 Runtime 工作流执行失败"
                f"（错误码={code}，错误类型={kind}）"
            )

            await event_queue.put(
                _WorkflowFailure(exc)
            )

        else:
            await event_queue.put(
                _WORKFLOW_FINISHED
            )

    def _encode_request_validated(
        self,
        *,
        request: AgentRuntimeRequest,
        event: AgentRuntimeEvent,
    ) -> str:
        """
        按原请求校验事件后再编码，校验失败即抛内部协议违规。

        它保证图片事件与请求图片逐项一致、
        analyzing_images 只会出现在带图片的请求里。
        """
        try:
            validated_event = (
                validate_agent_runtime_event_for_request(
                    event.model_dump(),
                    request,
                )
            )
        except ValueError as exc:
            raise _InternalProtocolViolation from exc

        return _encode_event(validated_event)

    def _encode_completed(
        self,
        *,
        request: AgentRuntimeRequest,
        completion: RuntimeStructuredCompletion | None,
        main_result: AgentRuntimeMainResultOutput | None = None,
    ) -> _EncodedTerminal:
        """
        构造成功完成事件，并在写出 NDJSON 之前做模式化校验。

        main/side 必须没有 output，复习模式必须带对应结构，双路径主线
        必须带主结果载荷：校验失败时不发送任何半成品结构，也不把隐藏
        字段混进其他事件。

        返回 :class:`_EncodedTerminal`：调用方据此在 **交出帧之前**就知道
        将要交付的是 completed 还是 error。两条真实拒绝分支
        （模式不匹配的 `agent_runtime_failed`、主结果超字节上限的
        `main_result_too_large`）返回 `delivered=False`，必须走失败收口。
        """
        if main_result is not None:
            output: object | None = main_result
        elif completion is not None:
            output = completion.output
        else:
            output = None

        event = AgentRuntimeCompletedEvent(
            type="completed",
            request_id=request.request_id,
            output=output,
        )

        try:
            validated_event = (
                validate_agent_runtime_event_for_request(
                    event.model_dump(),
                    request,
                )
            )
        except ValueError:
            logger.error(
                f"请求 {request.request_id} 的完成事件"
                "与运行模式不匹配"
            )
            return _EncodedTerminal(
                frame=self._encode_error(
                    request_id=request.request_id,
                    code="agent_runtime_failed",
                    message=(
                        "AI 服务暂时不可用，请稍后重试"
                    ),
                    retryable=True,
                ),
                delivered=False,
            )

        encoded = _encode_event(validated_event)

        # 主结果帧必须在**真实编码后**的 UTF-8 字节上受控失败：字符上限不等于
        # 字节上限，中文、多字节与转义会放大实际字节。超限时零答案回调，
        # 绝不截断权威正文，也不提高既有上限求绿。
        if (
            main_result is not None
            and not main_result_frame_fits(encoded)
        ):
            logger.error(
                f"请求 {request.request_id} 的主结果帧"
                "超过单帧字节上限"
            )
            return _EncodedTerminal(
                frame=self._encode_error(
                    request_id=request.request_id,
                    code="main_result_too_large",
                    message="AI 回答超过允许的大小",
                    retryable=False,
                ),
                delivered=False,
            )

        return _EncodedTerminal(frame=encoded, delivered=True)

    @staticmethod
    def _answer_limit(
        request: AgentRuntimeRequest,
    ) -> int:
        """
        根据运行模式返回公开文本的字符上限。

        复习模式的公开文本只有公开题面或公开反馈，
        隐藏标准答案、评分规则和内部理由不进入 delta。
        """
        if request.mode == "side":
            return MAX_SIDE_ANSWER_LENGTH

        if request.mode == "review_generate":
            return MAX_REVIEW_OUTPUT_QUESTION_LENGTH

        if request.mode == "review_evaluate":
            return MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH

        return MAX_MAIN_ANSWER_LENGTH

    @staticmethod
    def _deadline_has_passed(
        request: AgentRuntimeRequest,
    ) -> bool:
        """
        判断 Go 提供的截止时间是否已经到达。
        """
        return (
            datetime.now(UTC)
            >= request.deadline_at.astimezone(UTC)
        )

    @staticmethod
    def _remaining_seconds(
        request: AgentRuntimeRequest,
    ) -> float:
        """
        返回距离截止时间剩余的秒数。
        """
        remaining = (
            request.deadline_at.astimezone(UTC)
            - datetime.now(UTC)
        )

        return remaining.total_seconds()

    @staticmethod
    def _encode_error(
        *,
        request_id: str,
        code: str,
        message: str,
        retryable: bool,
    ) -> str:
        """
        构造并编码一条安全错误事件。
        """
        return _encode_event(
            AgentRuntimeErrorEvent(
                type="error",
                request_id=request_id,
                code=code,
                message=message,
                retryable=retryable,
            )
        )

    def _encode_failure(
        self,
        *,
        request_id: str,
        error: Exception,
    ) -> str:
        """
        将执行器异常转换成安全错误事件。
        """
        if isinstance(
            error,
            RuntimeWorkflowExecutionError,
        ):
            return self._encode_error(
                request_id=request_id,
                code=error.code,
                message=error.safe_message,
                retryable=error.retryable,
            )

        code, _ = _safe_failure_classification(error)
        if code == "model_output_truncated":
            return self._encode_error(
                request_id=request_id,
                code=code,
                message="本次回答达到输出长度限制，请重试",
                retryable=True,
            )

        return self._encode_error(
            request_id=request_id,
            code="agent_runtime_failed",
            message=(
                "AI 服务暂时不可用，请稍后重试"
            ),
            retryable=True,
        )
