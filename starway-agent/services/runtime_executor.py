"""
Python Runtime 的正式工作流执行器。

按请求模式分派：main 进入核心图，side 进入简化图，
review_generate 和 review_evaluate 进入复习工作流。
复习模式不复用主线规划器链、检索判断链和答案生成链。

该模块只接收显式依赖：上下文仓储、核心工作流依赖和模型客户端。
它不导入旧的 services.ai_service 全局装配，也不在导入时建立网络连接。
"""

import asyncio
from collections.abc import AsyncIterator, Awaitable, Callable
from dataclasses import dataclass, field
from typing import Any, Protocol, TypeAlias
from uuid import UUID

from agent.clients.llm_client import StreamingLLMClient
from agent.review.clients import (
    ReviewModelError,
    ReviewStructuredModel,
)
from agent.review.evaluate_workflow import (
    run_review_evaluation_workflow,
)
from agent.review.generate_workflow import (
    run_review_generation_workflow,
)
from agent.runtime_adapter import (
    build_runtime_agent_state,
    build_runtime_context_loader,
)
from agent.side_workflow import run_side_workflow
from agent.workflow import run_agent_core_stream
from contracts.agent_runtime import (
    AgentRuntimeRequest,
    AgentRuntimeVisionAnalysis,
)
from services.review_context_repository import (
    ReviewContextRepository,
    ReviewContextError,
)
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeContext,
    RuntimeContextError,
    RuntimeContextRepository,
    SideRuntimeContext,
)
from services.memory_retrieval_policy import MemoryRetrievalPolicy  # 按 Go 固定模式选择是否读取长期记忆。
from services.memory_search_service import MemorySearchService  # 仅在策略触发时搜索向量记忆。
from services.runtime_stream_service import (
    RuntimeMainResult,
    RuntimeRunTerminalSettler,
    RuntimeStep,
    RuntimeStructuredCompletion,
    RuntimeWorkflowExecutionError,
)
from agent.dual_path.runtime_factory import DualPathRequestFactory
from services.dual_path_runtime_bridge import (
    DualPathBridgeError,
    DualPathRunBinding,
    StepRecorder,
    build_main_result,
    record_revocation_failure,
    record_settlement_failure,
    revoke_release_quietly,
    revoke_run_issued_bindings,
    run_has_issued_binding,
)
from services.vision_analysis_service import (
    VisionAnalysisError,
    VisionAnalysisResult,
    VisionAnalysisService,
    VisionModelOutputError,
    VisionModelTimeoutError,
    VisionModelUnavailableError,
    VisionOutputInvalidError,
    VisionRequestNotEligibleError,
)
from services.vision_image_loader import (
    VisionImageDownloadTimeoutError,
    VisionImageDownloadUnavailableError,
    VisionImageIntegrityError,
    VisionImageLoadError,
    VisionImageSourceNotAllowedError,
)
from services.answer_diagnostics import AnswerDiagnostics


REVIEW_MODES: tuple[str, ...] = (
    "review_generate",
    "review_evaluate",
)


class AsyncCloseable(Protocol):
    """可由 Runtime 生命周期统一关闭的外部资源。"""

    async def close(self) -> None:
        """释放底层连接或客户端。"""


@dataclass(frozen=True)
class MainWorkflowDependencies:
    """主核心图所需的全部显式依赖。"""

    model: str
    temperature: float
    vector_store: Any
    llm_client: StreamingLLMClient
    question_planner: Any
    math_task_extractor: Any
    physics_modeler: Any
    solution_draft_generator: Any
    calculation_step_verifier: Any
    solution_verification_agent: Any
    solution_revision_agent: Any
    top_k: int = 5
    score_threshold: float = 0.75


@dataclass(frozen=True)
class SideWorkflowDependencies:
    """旁路简化图所需的模型依赖。"""

    model: str
    temperature: float
    llm_client: StreamingLLMClient


@dataclass(frozen=True)
class ReviewWorkflowDependencies:
    """
    复习出题与评价共享的结构化模型依赖。

    出题和评价使用各自的模型名和总超时预算（默认各 120 秒），
    客户端本身由 Runtime 生命周期拥有并统一关闭。
    """

    model_client: ReviewStructuredModel
    generation_model: str
    evaluation_model: str
    generation_timeout_seconds: float
    evaluation_timeout_seconds: float


@dataclass(frozen=True)
class SharedResourceCloseReport:
    """共享资源逐项关闭的无正文报告。失败项保留供下一次 close 重试。"""

    complete: bool
    attempted: int
    closed: int
    failed_categories: tuple[str, ...] = ()


# 双路径主线运行器：真实驱动分类/简化/循环/控制器，并把受控步骤事实登记到
# recorder，最后交回一个**真实领域释放结果**（CheckedCandidateResult /
# ControllerRelease / ControllerClarification / ClarificationResult）。
#
# 正式装配（构造真实预算、模型客户端与领域依赖）留在任务 16：本卡只提供
# 类型化注入缝隙，默认不装配双路径运行时，未装配时固定受控失败。
DualPathRunner: TypeAlias = Callable[
    [
        AgentRuntimeRequest,
        StepRecorder,
        AgentRuntimeVisionAnalysis | None,
    ],
    Awaitable[object],
]


@dataclass(frozen=True)
class DualPathWorkflowDependencies:
    """双路径主线所需的显式依赖。

    ``binding`` 是**期望运行身份**（运行编号、回答模式、原预算、原执行器）：
    正式装配在任务 16 放入真实对象；本卡测试显式构造同一份身份，用于证明桥接
    只放行"来自这一次运行的真实释放"。
    """

    runner: DualPathRunner | None = None
    binding: DualPathRunBinding | None = None
    request_factory: DualPathRequestFactory | None = None


@dataclass
class RuntimeWorkflowDependencies:
    """一次 Runtime 应用实例拥有的工作流依赖集合。"""

    context_repository: RuntimeContextRepository
    main: MainWorkflowDependencies
    side: SideWorkflowDependencies
    vision_analysis_service: VisionAnalysisService | None = None
    memory_search_service: MemorySearchService | None = None
    review: ReviewWorkflowDependencies | None = None
    review_context_repository: (
        ReviewContextRepository | None
    ) = None
    # 双路径主线的注入缝隙：默认 None（正式装配留任务 16），未装配时
    # 明确选择 dual_path 的请求固定受控失败，不回落旧 runner。
    dual_path: DualPathWorkflowDependencies | None = None
    closeables: tuple[AsyncCloseable, ...] = field(default_factory=tuple)
    _closed: bool = field(default=False, init=False, repr=False)
    _closed_resource_ids: set[int] = field(default_factory=set, init=False, repr=False)
    _close_tasks: dict[int, asyncio.Task[Any]] = field(default_factory=dict, init=False, repr=False)
    _close_in_progress: bool = field(default=False, init=False, repr=False)
    _last_close_report: SharedResourceCloseReport = field(
        default_factory=lambda: SharedResourceCloseReport(True, 0, 0),
        init=False,
        repr=False,
    )

    async def close(self, *, timeout_seconds: float = 2.0) -> SharedResourceCloseReport:
        """Close in reverse order under one deadline, retaining late tasks."""
        if self._closed:
            return self._last_close_report
        if self._close_in_progress:
            return SharedResourceCloseReport(False, 0, 0, ("close_in_progress",))
        self._close_in_progress = True
        deadline = asyncio.get_running_loop().time() + max(0.0, timeout_seconds)
        attempted = 0
        newly_closed = 0
        failures: list[str] = []
        categories = {
            id(resource): f"resource_{index + 1}"
            for index, resource in enumerate(self.closeables)
        }
        try:
            for resource in reversed(self.closeables):
                identity = id(resource)
                if identity in self._closed_resource_ids:
                    continue
                late_task = self._close_tasks.get(identity)
                if late_task is not None:
                    if not late_task.done():
                        # An earlier close call timed out while this resource kept
                        # running. Do not double-close it or violate reverse order.
                        failures.append("close_incomplete")
                        break
                    self._close_tasks.pop(identity, None)
                    if not late_task.cancelled() and late_task.exception() is None:
                        self._closed_resource_ids.add(identity)
                        newly_closed += 1
                        continue
                    if late_task.cancelled():
                        failures.append(categories[identity])
                    else:
                        # Consume the late failure; a later call may retry it.
                        late_task.exception()
                attempted += 1
                task = asyncio.create_task(resource.close())
                self._close_tasks[identity] = task
                remaining = max(0.0, deadline - asyncio.get_running_loop().time())
                done, _ = await asyncio.wait({task}, timeout=remaining)
                if not done:
                    task.cancel()
                    failures.append("close_incomplete")
                    break
                self._close_tasks.pop(identity, None)
                if task.cancelled():
                    failures.append(categories[identity])
                    continue
                error = task.exception()
                if error is not None:
                    failures.append(categories[identity])
                    continue
                self._closed_resource_ids.add(identity)
                newly_closed += 1
            self._closed = len(self._closed_resource_ids) == len(self.closeables)
            self._last_close_report = SharedResourceCloseReport(
                complete=self._closed,
                attempted=attempted,
                closed=newly_closed,
                failed_categories=tuple(failures),
            )
            return self._last_close_report
        except asyncio.CancelledError:
            # The close task is retained and its result is consumed on the next
            # call; cancellation of the caller is never converted to success.
            raise
        finally:
            self._close_in_progress = False


class RuntimeWorkflowExecutor:
    """根据请求模式选择 main 核心图、side 简化图或复习工作流。"""

    def __init__(
        self,
        dependencies: RuntimeWorkflowDependencies,
        *,
        main_runner: Callable[..., AsyncIterator[str]] | None = None,
        side_runner: Callable[..., AsyncIterator[str]] | None = None,
        review_generation_runner: Callable[..., Any] | None = None,
        review_evaluation_runner: Callable[..., Any] | None = None,
    ):
        self._dependencies = dependencies
        self._main_runner = main_runner or run_main_workflow
        self._side_runner = side_runner or run_side_workflow
        self._review_generation_runner = (
            review_generation_runner
            or run_review_generation_workflow
        )
        self._review_evaluation_runner = (
            review_evaluation_runner
            or run_review_evaluation_workflow
        )
        # 重复交接守卫：只记录**本执行器**已经交出过入口的运行编号。
        # 它是防重复登记的判据，**不是**入口的搬运通道——入口本身由流服务
        # 持有在请求范围的局部变量里，绝不放进任何实例字段。
        self._handed_off_runs: set[UUID] = set()

    def begin_dual_path_request(
        self,
        request: AgentRuntimeRequest,
    ) -> RuntimeRunTerminalSettler:
        """**任何运行副作用之前**登记并返回本次请求的终止性收口入口。

        同步、无 await：流服务在交出第一帧之前调用它，因此"消费者停在第一帧"
        也能收口，不依赖消费者继续取事件队列。入口只绑定**本请求**的原预算与
        真实执行器，不借用其它运行的入口，也不写任何服务实例共享字段。

        身份核对（请求 run_id / answer_mode 与真实绑定）不通过时固定受控拒绝：
        零运行器调用、零模型/工具调用，且**不关闭**错误绑定的预算。
        """
        dependencies = self._dependencies.dual_path

        if dependencies is None:
            raise RuntimeWorkflowExecutionError(
                code="dual_path_unavailable",
                safe_message="双路径回答功能暂时不可用，请稍后重试",
                retryable=True,
            )

        if dependencies.request_factory is not None:
            try:
                session = dependencies.request_factory.begin(request)
            except RuntimeError as exc:
                code = str(exc)
                if code not in {
                    "deadline_reached",
                    "dual_path_settler_already_handed_off",
                    "dual_path_unavailable",
                }:
                    code = "dual_path_binding_mismatch"
                raise RuntimeWorkflowExecutionError(
                    code=code,
                    safe_message=(
                        "AI 回答处理超时，请重试"
                        if code == "deadline_reached"
                        else "双路径回答功能暂时不可用，请稍后重试"
                    ),
                    retryable=True,
                ) from None
            return session.terminal_settler()

        binding = dependencies.binding

        if (
            binding is None
            or binding.budget is None
            or binding.executor is None
            or binding.run_id != request.run_id
            or binding.answer_mode != request.answer_mode
        ):
            # 身份不符：固定受控拒绝。此刻尚未构造任何收口闭包，
            # 因此不会关闭（也不该关闭）任何绑定对象的预算。
            raise RuntimeWorkflowExecutionError(
                code="dual_path_binding_mismatch",
                safe_message="双路径回答生成失败，请稍后重试",
                retryable=True,
            )

        if request.run_id in self._handed_off_runs:
            # 同一运行的入口不得被重复登记静默覆盖。
            raise RuntimeWorkflowExecutionError(
                code="dual_path_settler_already_handed_off",
                safe_message="双路径回答生成失败，请稍后重试",
                retryable=True,
            )

        # **真实执行器绑定核对**：仅"非空"不能证明这份预算与这个执行器属于同一
        # 运行。用执行器**公开的只读视图** `trusted_run_binding()` 核对运行编号、
        # **同一预算对象**与本地关闭标记；不读私有字段，不采用"非空即可信"降级。
        # 缺失、抛错或返回 None 的视图一律固定受控拒绝。
        # 全部核对通过之前**不登记** `_handed_off_runs`：失败预检不占用登记名额。
        reader = getattr(binding.executor, "trusted_run_binding", None)
        if reader is None or not callable(reader):
            raise _binding_rejection("dual_path_binding_unverifiable")

        try:
            view = reader()
        except (KeyboardInterrupt, SystemExit):
            raise
        except BaseException:
            # 视图读取失败：固定拒绝，不回显任何内部细节。
            raise _binding_rejection("dual_path_binding_unverifiable") from None

        if view is None:
            raise _binding_rejection("dual_path_binding_unverifiable")

        if (
            getattr(view, "run_id", None) != binding.run_id
            or getattr(view, "run_id", None) != request.run_id
            or getattr(view, "budget", None) is not binding.budget
        ):
            raise _binding_rejection("dual_path_binding_mismatch")

        if getattr(view, "closed", None) is not False:
            raise _binding_rejection("run_binding_closed")

        self._handed_off_runs.add(request.run_id)

        run_id = binding.run_id
        budget = binding.budget
        executor = binding.executor

        def _settle_close_budget() -> None:
            # 关闭失败不静默：留下有界固定诊断，且绝不跳过紧随其后的撤销。
            _close_budget_quietly(budget)

        def _settle_revoke() -> None:
            # 从**真实签发时刻**的权威归属撤销：runner 尚未返回也能撤销。
            try:
                revoke_run_issued_bindings(
                    run_id=run_id,
                    budget=budget,
                    executor=executor,
                )
            except BaseException:
                record_revocation_failure("revocation_failed")

        return RuntimeRunTerminalSettler(
            run_id=run_id,
            close_budget=_settle_close_budget,
            revoke_release=_settle_revoke,
            has_release=lambda: run_has_issued_binding(
                run_id=run_id,
                budget=budget,
                executor=executor,
            ),
        )

    def __call__(
        self,
        request: AgentRuntimeRequest,
    ) -> AsyncIterator[
        str | RuntimeStructuredCompletion | VisionAnalysisResult
    ]:
        async def stream() -> AsyncIterator[
            str | RuntimeStructuredCompletion | VisionAnalysisResult
        ]:
            diagnostics = (
                AnswerDiagnostics.for_runtime_request(request)
                if request.mode == "main"
                else None
            )
            end_status = "failed"

            def successful_end_status() -> str:
                # A dependency may suppress CancelledError and return late.
                # Preserve the executor's business return semantics, but never
                # report that request as naturally finished.
                task = asyncio.current_task()
                if task is not None and task.cancelling() > 0:
                    return "cancelled"
                return "finished"

            try:
                if request.mode in REVIEW_MODES:
                    async for item in self._stream_review(request):
                        yield item
                    end_status = successful_end_status()
                    return

                if request.execution_selection == "dual_path":
                    async for item in self._stream_dual_path(
                        request, diagnostics=diagnostics
                    ):
                        yield item
                    end_status = successful_end_status()
                    return

                if request.mode == "main":
                    async for item in self._stream_main(
                        request, diagnostics=diagnostics
                    ):
                        yield item
                    end_status = successful_end_status()
                    return

                async for item in self._stream_side(request):
                    yield item
                end_status = successful_end_status()
            except asyncio.CancelledError:
                end_status = "cancelled"
                raise
            except GeneratorExit:
                end_status = "closed"
                raise
            except Exception as exc:
                end_status = "failed"
                if (
                    diagnostics is not None
                    and request.mode == "main"
                    and request.execution_selection == "dual_path"
                ):
                    diagnostics.dual_path_failure(exc)
                raise
            finally:
                if diagnostics is not None:
                    diagnostics.generation_end(end_status)  # type: ignore[arg-type]

        return stream()

    async def _stream_dual_path(
        self,
        request: AgentRuntimeRequest,
        *,
        diagnostics: AnswerDiagnostics | None = None,
    ) -> AsyncIterator[RuntimeStep | RuntimeMainResult | VisionAnalysisResult]:
        """
        双路径主线：先做缺装配准入检查，再过图片三状态闸门，最后进入注入的
        双路径运行器并用薄桥接把真实领域释放结果转成协议事件。

        缺装配准入检查排在**初读之前**：明确选择 dual_path 而依赖未装配时
        固定受控失败，零旧 runner 转发、零模型请求，不为了发现缺装配先发生
        一次付费初读。
        """
        dependencies = self._dependencies.dual_path

        if dependencies is None:
            raise RuntimeWorkflowExecutionError(
                code="dual_path_unavailable",
                safe_message="双路径回答功能暂时不可用，请稍后重试",
                retryable=True,
            )

        request_session = (
            dependencies.request_factory.session_for(request.run_id, request)
            if dependencies.request_factory is not None
            else None
        )
        vision_analysis: AgentRuntimeVisionAnalysis | None = None
        initial_vision_result: VisionAnalysisResult | None = None

        # 第八轮：收口入口**不再经事件队列交付**。它由流服务在交出第一帧之前
        # 同步取得（`begin_dual_path_request`），因此与消费者是否继续取队列无关。

        if request.images:
            result = (
                await request_session.analyze_initial_images()
                if request_session is not None
                else await self._analyze_images(request)
            )
            initial_vision_result = result
            yield result

            if result.analysis.status != "sufficient":
                # 图片不充分可以提前结束，但不能越过原请求预算已经锁存的
                # 终态；否则会在 token_overdrawn 后仍发布 completed。
                if request_session is not None:
                    snapshot = request_session.budget.snapshot()
                    if snapshot.closed_reason == "token_overdrawn":
                        raise _budget_runtime_error("token_overdrawn")
                    if snapshot.closed_reason is not None:
                        raise _budget_runtime_error("budget_closed")
                    if snapshot.seconds_remaining <= 0:
                        raise _budget_runtime_error("deadline_reached")
                # 非充分状态在任何下游调用之前结束：既不进分类器，也不
                # 进解题/核查，零答案增量，走既有视觉提前结束语义。
                return

            vision_analysis = result.analysis

        recorder = StepRecorder(
            _observer=(
                None if diagnostics is None
                else diagnostics.record_dual_path_stage
            ),
            _calculation_observer=(None if diagnostics is None else getattr(diagnostics, "record_calculation_failures", None)),
        )

        if request_session is not None:
            try:
                prepared = await request_session.prepare_context(
                    vision=initial_vision_result
                )
                request_session.bind_authorized_context(prepared)
                domain_result = await request_session.run(
                    on_step=recorder.record_action,
                )
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                code = getattr(exc, "code", None)
                if isinstance(code, str) and code in _BUDGET_TERMINAL_CODES:
                    raise _budget_runtime_error(code) from exc
                raise
            binding = getattr(request_session, "binding", None)
            if not isinstance(binding, DualPathRunBinding):
                _terminate_release_quietly(domain_result)
                raise RuntimeWorkflowExecutionError(
                    code="dual_path_binding_mismatch",
                    safe_message="双路径回答生成失败，请稍后重试",
                    retryable=True,
                )
            # Continue through the same real bridge and final publication guard as
            # the previously injected test seam.
            dependencies = DualPathWorkflowDependencies(
                runner=None,
                binding=binding,
            )
        else:
            binding = dependencies.binding

        if request_session is None:
            try:
                if dependencies.runner is None:
                    raise RuntimeWorkflowExecutionError(
                        code="dual_path_unavailable",
                        safe_message="双路径回答功能暂时不可用，请稍后重试",
                        retryable=True,
                    )
                domain_result = await dependencies.runner(
                    request,
                    recorder,
                    vision_analysis,
                )
            except asyncio.CancelledError:
                raise
            except DualPathBridgeError as exc:
                raise RuntimeWorkflowExecutionError(
                    code=exc.code,
                    safe_message="双路径回答生成失败，请稍后重试",
                    retryable=True,
                ) from exc
            except Exception as exc:
                code = getattr(exc, "code", None)
                if isinstance(code, str) and code in _BUDGET_TERMINAL_CODES:
                    raise _budget_runtime_error(code) from exc
                raise

        # **吞取消的依赖迟到返回**：本请求所在的驱动任务已被取消时，只回收这份
        # 结果——**先按对象同一性撤销**它（终止之后出现的迟到结果也必须撤销），
        # **不再**转换步骤、桥接主结果，也不安排新的模型/工具行动。
        current_task = asyncio.current_task()
        if current_task is not None and current_task.cancelling() > 0:
            _terminate_release_quietly(domain_result)
            return

        try:
            protocol_steps = recorder.to_protocol_steps()
        except Exception:
            # 步骤转换失败是终止性收尾：撤销已签发资格后原样抛出。
            # 撤销自身的失败**绝不覆盖**这里的原故障。
            _terminate_release_quietly(domain_result)
            raise

        for step in protocol_steps:
            yield RuntimeStep(step=step)

        try:
            main_result = build_main_result(
                request=request,
                result=domain_result,
                binding=dependencies.binding,
                session_call_records=(
                    None
                    if request_session is None
                    else request_session.call_records
                ),
            )
        except DualPathBridgeError as exc:
            raise RuntimeWorkflowExecutionError(
                code=exc.code,
                safe_message="双路径回答生成失败，请稍后重试",
                retryable=True,
            ) from exc

        # 领域等待结束后的第一道复核（防御纵深）：不放行已关闭/超期运行。
        # 复核失败是终止性收尾：显式撤销本次真实绑定的签发资格（不等 GC）。
        try:
            self._require_publishable_binding(dependencies.binding)
        except Exception:
            # 复核失败是终止性收尾：撤销资格后原样抛出，撤销失败不覆盖原故障。
            _terminate_release_quietly(domain_result)
            raise

        if diagnostics is not None:
            diagnostics.dual_path_result_prepared(main_result)

        # 把**同步**的发布前复核交给流服务：由它在最后一次异步等待（Pin 终局
        # 等待）之后、编码并发布成功终帧之前再查一次，之后不再插入任何等待。
        binding = binding or dependencies.binding
        if binding is None:
            _terminate_release_quietly(domain_result)
            raise RuntimeWorkflowExecutionError(
                code="dual_path_binding_mismatch",
                safe_message="双路径回答生成失败，请稍后重试",
                retryable=True,
            )

        def _publish_guard() -> None:
            self._require_publishable_binding(binding)

        def _close_own_budget() -> None:
            # 受控取消入口：幂等关闭**本次运行**的原共享预算（由类型化绑定取得），
            # 不新建预算、不关闭其它运行、不碰借用客户端/执行器/连接。
            # 与入口收口同源：关闭失败留下有界固定诊断，绝不静默。
            _close_budget_quietly(binding.budget)

        def _revoke_release() -> None:
            # 终止性收尾（取消/发布前复核失败）：按对象同一性撤销本次真实绑定
            # 的签发资格，不等待 GC；撤销失败只记固定诊断，不覆盖主故障。
            _terminate_release_quietly(domain_result)

        yield RuntimeMainResult(
            result=main_result,
            guard=_publish_guard,
            close_budget=_close_own_budget,
            revoke_release=_revoke_release,
        )

    @staticmethod
    def _require_publishable_binding(binding: DualPathRunBinding) -> None:
        """发布前终态复核：预算终态优先，其后核对执行器关闭状态与总期限。"""
        budget = binding.budget
        snapshot = budget.snapshot()

        if snapshot.closed_reason == "token_overdrawn":
            raise RuntimeWorkflowExecutionError(
                code="token_overdrawn",
                safe_message="本次回答的算力预算已用尽，请重试",
                retryable=True,
            )
        if snapshot.closed_reason is not None:
            raise RuntimeWorkflowExecutionError(
                code="budget_closed",
                safe_message="本次回答的运行预算已关闭，请重试",
                retryable=True,
            )
        if snapshot.seconds_remaining <= 0:
            raise RuntimeWorkflowExecutionError(
                code="deadline_reached",
                safe_message="AI 回答处理超时，请重试",
                retryable=True,
            )

        executor_binding = getattr(binding.executor, "trusted_run_binding", None)
        if executor_binding is not None:
            view = executor_binding()
            if getattr(view, "run_id", None) != binding.run_id:
                raise RuntimeWorkflowExecutionError(
                    code="dual_path_release_mismatch",
                    safe_message="双路径回答生成失败，请稍后重试",
                    retryable=True,
                )
            if getattr(view, "closed", False) is True:
                raise RuntimeWorkflowExecutionError(
                    code="run_binding_closed",
                    safe_message="本次回答的运行已关闭，请重试",
                    retryable=True,
                )

    async def _stream_main(
        self,
        request: AgentRuntimeRequest,
        *,
        diagnostics: AnswerDiagnostics | None = None,
    ) -> AsyncIterator[str | VisionAnalysisResult]:
        """
        主线运行：先过图片三状态闸门，再进入核心图。

        context_repository.load() 只在闸门放行之后调用，
        因此非充分状态连 Runtime 数据库上下文都不会读取。
        """
        vision_analysis: AgentRuntimeVisionAnalysis | None = None

        if request.images:
            result = await self._analyze_images(request)
            yield result

            if result.analysis.status != "sufficient":
                # 非充分状态在任何上下文读取之前结束：既不加载数据库
                # 上下文，也不进入规划、检索、记忆、计算、建模、
                # 解题、验证或修正。
                return

            vision_analysis = result.analysis

        context = await self._load_context(request)

        if context.main is None:
            raise RuntimeWorkflowExecutionError(
                code="runtime_context_invalid",
                safe_message="主回答上下文不可用，请重试",
                retryable=True,
            )

        runner_kwargs: dict[str, Any] = {
            "request": request,
            "context": context.main,
            "dependencies": self._dependencies.main,
            "memory_search_service": (
                self._dependencies.memory_search_service
            ),
        }

        if vision_analysis is not None:
            # 只有图片且状态为 sufficient 时才扩展调用参数：纯文字请求
            # 保持任务 9 之前的原参数集合，旧式可注入 main_runner 不会
            # 因为多出一个关键字而失败。
            runner_kwargs["vision_analysis"] = vision_analysis

        # Keep injected legacy runners source-compatible. Only the built-in
        # production runner understands the optional request-scoped recorder.
        if diagnostics is not None and self._main_runner is run_main_workflow:
            runner_kwargs["diagnostics"] = diagnostics

        async for content in self._main_runner(**runner_kwargs):
            yield content

    async def _stream_side(
        self,
        request: AgentRuntimeRequest,
    ) -> AsyncIterator[str]:
        """旁路运行：协议层已禁止图片，保持既有调用顺序不变。"""
        context = await self._load_context(request)

        if context.side is None:
            raise RuntimeWorkflowExecutionError(
                code="runtime_context_invalid",
                safe_message="旁路回答上下文不可用，请重试",
                retryable=True,
            )

        async for content in self._side_runner(
            request=request,
            context=context.side,
            llm_client=self._dependencies.side.llm_client,
            model=self._dependencies.side.model,
            temperature=self._dependencies.side.temperature,
            memory_search_service=(
                self._dependencies.memory_search_service
            ),
        ):
            yield content

    async def _load_context(
        self,
        request: AgentRuntimeRequest,
    ) -> RuntimeContext:
        """读取只读 Runtime 上下文；只在视觉闸门放行之后调用。"""
        return await (
            self._dependencies.context_repository.load(request)
        )

    async def _analyze_images(
        self,
        request: AgentRuntimeRequest,
    ) -> VisionAnalysisResult:
        """
        执行恰好一次初次读图，并把技术失败映射成安全运行错误。

        兼容候选的判断与生效都在读图服务内部：命中时下载器与视觉
        模型调用次数都是零，执行器不需要也不允许自己做版本比较。
        不兼容不是错误，服务会正常下载、读图。

        完整结果只在执行器与流服务之间传递：流服务在转换点把
        analysis 与四个来源字段一起写进协议 1.3 的视觉事件，
        Go 侧据此持久化并判断后续重试能否复用。
        """
        service = self._dependencies.vision_analysis_service

        if service is None:
            raise RuntimeWorkflowExecutionError(
                code="vision_dependency_unavailable",
                safe_message="图片分析服务暂时不可用，请稍后重试",
                retryable=True,
            )

        try:
            return await service.analyze(request)

        except asyncio.CancelledError:
            # 客户端取消必须原样传播，不能降级成普通错误事件。
            raise

        except (VisionAnalysisError, VisionImageLoadError) as exc:
            raise _vision_runtime_error(exc) from exc

        except Exception as exc:
            # 未预期的内部异常统一兜底：公开文本固定，
            # 原始异常只留在服务端异常链里。
            raise RuntimeWorkflowExecutionError(
                code="vision_analysis_failed",
                safe_message="图片分析失败，请稍后重试",
                retryable=True,
            ) from exc

    async def _stream_review(
        self,
        request: AgentRuntimeRequest,
    ) -> AsyncIterator[
        str | RuntimeStructuredCompletion
    ]:
        """
        执行一次复习运行。

        只读上下文由复习仓储按会话和题目加载，不复用主线上下文；
        公开题面或公开反馈按 delta 输出，隐藏结构只进入完成载荷。
        客户端断开或 Go 取消会传播进模型调用，不会留下悬挂任务。
        """
        review = self._dependencies.review
        repository = (
            self._dependencies.review_context_repository
        )

        if review is None or repository is None:
            raise RuntimeWorkflowExecutionError(
                code="runtime_dependency_unavailable",
                safe_message="复习功能暂时不可用，请稍后重试",
                retryable=True,
            )

        try:
            context = await repository.load(request)
            result = await self._run_review_workflow(
                request=request,
                context=context,
                review=review,
            )
        except ReviewModelError as exc:
            raise _review_runtime_error(exc) from exc
        except ReviewContextError as exc:
            raise _review_context_error() from exc
        except RuntimeContextError as exc:
            # 画像等 G7 依赖的硬失败同样按复习上下文不可用处理。
            raise _review_context_error() from exc

        yield _public_review_text(result)
        yield RuntimeStructuredCompletion(
            output=result.output
        )

    async def _run_review_workflow(
        self,
        *,
        request: AgentRuntimeRequest,
        context: Any,
        review: ReviewWorkflowDependencies,
    ) -> Any:
        """按复习模式选择工作流、模型名和总超时预算。"""
        if request.mode == "review_generate":
            return await self._review_generation_runner(
                request=request,
                context=context,
                model_client=review.model_client,
                model=review.generation_model,
                timeout_seconds=(
                    review.generation_timeout_seconds
                ),
            )

        return await self._review_evaluation_runner(
            request=request,
            context=context,
            model_client=review.model_client,
            model=review.evaluation_model,
            timeout_seconds=(
                review.evaluation_timeout_seconds
            ),
        )


def _public_review_text(result: Any) -> str:
    """
    取出复习结果里真正面向学生的公开文本。

    出题只有公开题面，评价只有公开反馈；
    标准答案、评分规则和内部理由都留在完成载荷里。
    """
    output = result.output

    if hasattr(output, "question"):
        return output.question

    return output.feedback


def _review_runtime_error(
    error: ReviewModelError,
) -> RuntimeWorkflowExecutionError:
    """把复习模型错误映射成可以安全交给 Go 的运行错误。"""
    return RuntimeWorkflowExecutionError(
        code=error.code,
        safe_message=error.safe_message,
        retryable=error.retryable,
    )


def _review_context_error() -> RuntimeWorkflowExecutionError:
    """复习上下文不可用时的固定安全错误，不泄露内部原因。"""
    return RuntimeWorkflowExecutionError(
        code="review_context_unavailable",
        safe_message="复习内容暂时不可用，请稍后重试",
        retryable=True,
    )


# 视觉技术错误到公开运行错误的冻结映射。
#
# 下载层与模型层是两个互不继承的错误层级：
# VisionImageLoadError 只覆盖下载与内容校验，
# VisionAnalysisError 只覆盖模型调用与结构化输出。
# 因此这里按具体类型逐条匹配，不假设存在共同基类。
_VISION_ERROR_MAPPING: tuple[
    tuple[type[BaseException], str, str, bool],
    ...,
] = (
    (
        VisionRequestNotEligibleError,
        "vision_request_invalid",
        "图片请求不符合处理要求，请重新提交",
        False,
    ),
    (
        VisionImageSourceNotAllowedError,
        "vision_image_unavailable",
        "图片暂时无法读取，请重试",
        True,
    ),
    (
        VisionImageDownloadTimeoutError,
        "vision_image_timeout",
        "图片读取超时，请重试",
        True,
    ),
    (
        VisionImageDownloadUnavailableError,
        "vision_image_unavailable",
        "图片暂时无法读取，请重试",
        True,
    ),
    (
        VisionImageIntegrityError,
        "vision_image_unavailable",
        "图片内容校验失败，请重试",
        True,
    ),
    (
        VisionModelTimeoutError,
        "vision_model_timeout",
        "图片分析超时，请重试",
        True,
    ),
    (
        VisionModelUnavailableError,
        "vision_model_unavailable",
        "图片分析服务暂时不可用，请稍后重试",
        True,
    ),
    (
        VisionModelOutputError,
        "vision_output_invalid",
        "图片分析结果无效，请重试",
        True,
    ),
    (
        VisionOutputInvalidError,
        "vision_output_invalid",
        "图片分析结果无效，请重试",
        True,
    ),
)


# 领域预算的三个终态固定码（按值判别，不导入台账模块）。
_BUDGET_TERMINAL_CODES: frozenset[str] = frozenset(
    {"token_overdrawn", "budget_closed", "deadline_reached"}
)


def _terminate_release_quietly(result: object) -> None:
    """终止性撤销：按对象同一性撤销已签发资格，**绝不覆盖主故障**。

    主异常类型、对象与固定码原样保留；取消原样传播。撤销自身失败只登记
    有界、无正文的固定诊断，不静默宣称撤销成功、不重试、不放行。
    """
    try:
        revoke_release_quietly(result)
    except BaseException:
        record_revocation_failure("revocation_failed")


def _close_budget_quietly(budget: object) -> None:
    """收口期关闭**本请求原预算**：失败绝不静默。

    与撤销出口同源：失败不覆盖正在传播的主异常/取消、不重试、不放行，也
    **不**据此宣称"预算已关闭"；但必须留下有界、无正文的**固定诊断**
    （`budget_close_failed`），使一次未完成的关闭不会被悄悄放过。
    该函数自身不抛异常（`KeyboardInterrupt`/`SystemExit` 除外），因此调用方
    的后续收口动作（撤销、任务登记、有界等待、迟到回收）不会被跳过。
    """
    try:
        budget.close()  # type: ignore[attr-defined]
    except (KeyboardInterrupt, SystemExit):
        raise
    except BaseException:
        record_settlement_failure("budget_close_failed")


def _binding_rejection(code: str) -> RuntimeWorkflowExecutionError:
    """绑定预检的固定受控拒绝：只带固定码与安全中文消息。"""
    messages = {
        "dual_path_binding_unverifiable": "双路径回答生成失败，请稍后重试",
        "dual_path_binding_mismatch": "双路径回答生成失败，请稍后重试",
        "run_binding_closed": "本次回答的运行已结束，请重试",
    }
    return RuntimeWorkflowExecutionError(
        code=code,
        safe_message=messages.get(code, "双路径回答生成失败，请稍后重试"),
        retryable=True,
    )


def _budget_runtime_error(
    code: str,
) -> RuntimeWorkflowExecutionError:
    """领域预算终态 → 同码受控运行错误（内部到期与预算关闭保持可区分）。"""
    mapping = {
        "token_overdrawn": "本次回答的算力预算已用尽，请重试",
        "budget_closed": "本次回答的运行预算已关闭，请重试",
        "deadline_reached": "AI 回答处理超时，请重试",
    }
    return RuntimeWorkflowExecutionError(
        code=code,
        safe_message=mapping.get(code, "本次回答的运行已结束，请重试"),
        retryable=True,
    )


def _vision_runtime_error(
    error: BaseException,
) -> RuntimeWorkflowExecutionError:
    """
    把视觉技术错误映射成稳定、可重试的公开运行错误。

    图片完整性失败属于下载或内容校验的技术错误，文案不得伪装成
    needs_reupload 业务状态：只有视觉模型成功分析并明确返回
    needs_reupload 时，才会进入"需要重新上传"。
    """
    for (
        error_type,
        code,
        safe_message,
        retryable,
    ) in _VISION_ERROR_MAPPING:
        if isinstance(error, error_type):
            return RuntimeWorkflowExecutionError(
                code=code,
                safe_message=safe_message,
                retryable=retryable,
            )

    return RuntimeWorkflowExecutionError(
        code="vision_analysis_failed",
        safe_message="图片分析失败，请稍后重试",
        retryable=True,
    )


def build_runtime_workflow_dependencies(
    *,
    context_repository: RuntimeContextRepository,
    main: MainWorkflowDependencies,
    side: SideWorkflowDependencies,
    vision_analysis_service: VisionAnalysisService | None = None,
    memory_search_service: MemorySearchService | None = None,
    review: ReviewWorkflowDependencies | None = None,
    review_context_repository: (
        ReviewContextRepository | None
    ) = None,
    dual_path: DualPathWorkflowDependencies | None = None,
    closeables: tuple[AsyncCloseable, ...] = (),
) -> RuntimeWorkflowDependencies:
    """通过显式参数组装 Runtime 依赖，避免隐藏全局客户端。"""
    return RuntimeWorkflowDependencies(
        context_repository=context_repository,
        main=main,
        side=side,
        vision_analysis_service=vision_analysis_service,
        memory_search_service=memory_search_service,
        review=review,
        review_context_repository=review_context_repository,
        dual_path=dual_path,
        closeables=closeables,
    )


def build_runtime_executor(
    dependencies: RuntimeWorkflowDependencies,
) -> RuntimeWorkflowExecutor:
    """从依赖集合创建可交给 RuntimeStreamService 的执行器。"""
    return RuntimeWorkflowExecutor(dependencies)


async def run_main_workflow(
    *,
    request: AgentRuntimeRequest,
    context: MainRuntimeContext,
    dependencies: MainWorkflowDependencies,
    memory_search_service: MemorySearchService | None = None,
    vision_analysis: AgentRuntimeVisionAnalysis | None = None,
    diagnostics: AnswerDiagnostics | None = None,
) -> AsyncIterator[str]:
    """
    把只读 Runtime 上下文交给已有核心图并流式输出。

    vision_analysis 只在图片请求且状态为 sufficient 时非空；
    纯文字请求保持 None，问题文本逐字符不变。
    """
    runtime_context = RuntimeContext(main=context)
    state = build_runtime_agent_state(
        request,
        context=runtime_context,
        vision_analysis=vision_analysis,
    )
    memory_policy = MemoryRetrievalPolicy(
        memory_search_service
    )

    async def retrieve_memory(current_state):
        current_state.runtime_retrieval_candidates = list(
            await memory_policy.retrieve(
                request=request,
                context=context,
                state=current_state,
            )
        )
        return current_state

    workflow_kwargs = dict(
        state=state,
        context_loader=build_runtime_context_loader(runtime_context),
        memory_retrieval_loader=retrieve_memory,
        model=dependencies.model,
        temperature=dependencies.temperature,
        vector_store=dependencies.vector_store,
        llm_client=dependencies.llm_client,
        question_planner=dependencies.question_planner,
        math_task_extractor=dependencies.math_task_extractor,
        physics_modeler=dependencies.physics_modeler,
        solution_draft_generator=dependencies.solution_draft_generator,
        calculation_step_verifier=dependencies.calculation_step_verifier,
        solution_verification_agent=dependencies.solution_verification_agent,
        solution_revision_agent=dependencies.solution_revision_agent,
        top_k=dependencies.top_k,
        score_threshold=dependencies.score_threshold,
    )
    if diagnostics is not None:
        workflow_kwargs["diagnostics"] = diagnostics
    async for content in run_agent_core_stream(**workflow_kwargs):
        yield content
