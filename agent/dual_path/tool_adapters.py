"""双路径任务 3 受控依赖适配：失败分类、计量门面、只读服务薄适配与结果整形。

本模块不构造任何真实客户端、不读取环境、不写数据库。对旧服务的异常只沿
``__cause__/__context__`` 链做“识别”而不是“解释”：预算错误原样恢复，受控嵌入
失败类才允许重试，其余未知失败一律保守处理。摘录与证据整形是纯函数，便于单独
核对 4000 字符上限（含标题、遗漏提示与证据编号）与“不截断语义项”的口径。
"""

from __future__ import annotations

import asyncio
import json
import math
import time
from dataclasses import dataclass, replace
from typing import Any, Callable, Literal, Protocol
from uuid import UUID

from agent.dual_path.budget import ModelRequestReservation, RunBudget, RunBudgetError
from agent.dual_path.usage import TokenCharge
from agent.dual_path.tool_types import (
    MAX_TOOL_EXCERPT_CHARACTERS,
    CalculateArguments,
    CourseSearchItem,
    CourseSearchRequest,
    CourseSearchResponse,
    MemoryDetailArguments,
    MemorySearchArguments,
    ToolErrorCode,
    ToolObservationStatus,
    ToolSource,
    TrustedToolContext,
)
from agent.schemas import CalculationResult, CalculationTask
from agent.calculation_contract import CALCULATION_FAILURE_MESSAGES, calculation_failure_code
from agent.tools.calculation_domain import domain_covers
from agent.tools.safe_sympy import execute_calculation_task
from agent.verifiers.base import CalculationStepVerifier
from agent.verifiers.sympy_step_verifier import CalculationStepVerificationError
from contracts.memory import (
    MEMORY_EMBEDDING_DIMENSIONS,
    MEMORY_EMBEDDING_MODEL,
    MEMORY_EMBEDDING_VERSION,
    MemoryDetailRequest,
    MemoryDetailResponse,
    MemorySearchRequest,
    MemorySearchResponse,
)
from services.memory_detail_service import MemoryDetailService
from services.memory_search_service import MemorySearchService
from services.memory_embedding_service import MemoryEmbeddingResult
from services.token_budget import estimate_text_tokens

# ---------------------------------------------------------------------------
# 异常链识别：只做受控识别，不解释旧服务错误
# ---------------------------------------------------------------------------

_MAX_EXCEPTION_CHAIN_DEPTH = 32


def _exception_chain(exc: BaseException) -> tuple[BaseException, ...]:
    """沿 __cause__ 优先、__context__ 其次遍历异常链，带环检测与深度上限。"""
    chain: list[BaseException] = []
    seen: set[int] = set()
    current: BaseException | None = exc
    while current is not None and len(chain) < _MAX_EXCEPTION_CHAIN_DEPTH:
        if id(current) in seen:
            break
        seen.add(id(current))
        chain.append(current)
        if current.__cause__ is not None:
            current = current.__cause__
        elif not current.__suppress_context__:
            current = current.__context__
        else:
            current = None
    return tuple(chain)


def restore_budget_error(exc: BaseException) -> RunBudgetError | None:
    """预算错误即使被旧服务包装也恢复原实例；只识别，不重写错误码或消息。"""
    for link in _exception_chain(exc):
        if isinstance(link, RunBudgetError):
            return link
    return None


class EmbeddingAttemptFailure(RuntimeError):
    """受控的嵌入尝试失败基类：只有本类及其子类才允许按上限重试。"""


class EmbeddingAttemptTimeout(EmbeddingAttemptFailure):
    """单次嵌入尝试超时：物理请求可能已经发出，必须按已用结算且不假定未收费。"""


class EmbeddingAttemptTransient(EmbeddingAttemptFailure):
    """依赖明确声明的瞬时失败（如限流或连接抖动）。"""


class EmbeddingContractViolation(RuntimeError):
    """嵌入依赖违反单次调用/输入绑定/向量形状契约；确定性问题，不允许重试。"""


class CalculationExecutionTimeout(RuntimeError):
    """本地数学计算超出运行剩余时间；不自动重启计算（线程无法确认已停止）。"""


def find_in_exception_chain(exc: BaseException, kind: type) -> BaseException | None:
    """在异常链中查找指定类型的首个环节；只识别类型，不解释内容。"""
    for link in _exception_chain(exc):
        if isinstance(link, kind):
            return link
    return None


def find_embedding_attempt_failure(exc: BaseException) -> EmbeddingAttemptFailure | None:
    """在异常链中寻找受控嵌入失败类；任意异常自带 retryable 属性不放行。"""
    found = find_in_exception_chain(exc, EmbeddingAttemptFailure)
    return found if isinstance(found, EmbeddingAttemptFailure) else None


def find_embedding_contract_violation(
    exc: BaseException,
) -> EmbeddingContractViolation | None:
    """在异常链中寻找嵌入契约违约（即使旧服务把异常包装或吞掉）。"""
    found = find_in_exception_chain(exc, EmbeddingContractViolation)
    return found if isinstance(found, EmbeddingContractViolation) else None


# ---------------------------------------------------------------------------
# 依赖协议与纯输入预检（无 IO、不读环境）
# ---------------------------------------------------------------------------


class SingleShotQueryEmbedding(Protocol):
    """单次查询向量依赖：每次真实尝试只允许一次物理请求，不内部重试。"""

    @property
    def timeout_seconds(self) -> float | None:
        """依赖声明的单次超时；None 表示只用运行剩余时间。"""

    @property
    def max_input_tokens(self) -> int | None:
        """依赖声明的输入 token 上限；None 表示依赖不声明。"""

    async def embed_query(self, text: str) -> tuple[float, ...]:
        """生成查询向量；受控失败必须抛 EmbeddingAttemptFailure 子类。"""


class CourseSearchDependency(Protocol):
    """课程只读检索依赖：必须按授权范围过滤后才返回结果。"""

    @property
    def uses_query_embedding(self) -> bool:
        """True 表示检索过程需要查询向量，必须且仅可经计量门面获取。"""

    async def search(
        self,
        request: CourseSearchRequest,
        *,
        embedding: MeasuredQueryEmbedding | None,
    ) -> CourseSearchResponse:
        """按请求与授权范围返回课程片段。"""


def embedding_dependency_precheck(
    dependency: object, *, query: str
) -> ToolErrorCode | None:
    """在工具开始前的纯输入预检：依赖声明合法且查询在依赖上限内。

    只读固定属性名、不做 IO、不读取环境；返回 None 表示通过，否则返回固定错误码。
    """
    if dependency is None:
        return "tool_dependency_unavailable"
    try:
        timeout = getattr(dependency, "timeout_seconds")
        max_input_tokens = getattr(dependency, "max_input_tokens")
        embed_query = getattr(dependency, "embed_query")
    except AttributeError:
        return "tool_dependency_unavailable"
    if not callable(embed_query):
        return "tool_dependency_unavailable"
    if timeout is not None:
        if (
            type(timeout) is bool
            or not isinstance(timeout, (int, float))
            or not math.isfinite(float(timeout))
            or float(timeout) <= 0
        ):
            return "tool_dependency_unavailable"
    if max_input_tokens is not None:
        if type(max_input_tokens) is not int or max_input_tokens <= 0:
            return "tool_dependency_unavailable"
    estimate = estimate_text_tokens(query)
    if estimate <= 0:
        return "tool_arguments_invalid"
    if max_input_tokens is not None and estimate > max_input_tokens:
        return "tool_arguments_invalid"
    return None


def course_dependency_precheck(dependency: object) -> tuple[bool, ToolErrorCode | None]:
    """在转发前核对课程依赖的受控形状；返回 (是否使用向量, 错误码)。"""
    if dependency is None:
        return (False, "tool_dependency_unavailable")
    uses_query_embedding = getattr(dependency, "uses_query_embedding", None)
    if type(uses_query_embedding) is not bool:
        return (False, "tool_dependency_unavailable")
    if not callable(getattr(dependency, "search", None)):
        return (False, "tool_dependency_unavailable")
    return (uses_query_embedding, None)


# ---------------------------------------------------------------------------
# 模型计量：恰好一次结算、未开始只释放、清理不覆盖原错误
# ---------------------------------------------------------------------------


@dataclass(frozen=True, slots=True)
class ModelAttemptSettlement:
    """模型层无关的结算事实；不携带请求正文或调用层记录类型。"""

    operation: str
    outcome: str
    charge: TokenCharge
    attempt_number: int
    duration_seconds: float
    attempt_kind: Literal["original", "technical_retry", "format_repair"] = "original"
    finish_label: str | None = None
    failure_code: str | None = None
    usage_diagnostics: tuple[str, ...] = ()


class ModelAttemptMeter:
    """一次真实尝试的模型计量上下文；由门面与执行器共享。"""

    def __init__(
        self,
        *,
        budget: RunBudget,
        reservation: ModelRequestReservation,
        bound_text: str,
        operation: str = "model_tool",
        attempt_number: int = 1,
        attempt_kind: Literal["original", "technical_retry", "format_repair"] = "original",
        finish_label: str | None = None,
        failure_code: str | None = None,
        usage_diagnostics: tuple[str, ...] = (),
        on_settled: Callable[[ModelAttemptSettlement], None] | None = None,
        on_observation_failure: Callable[[], None] | None = None,
    ) -> None:
        self._budget = budget
        self._reservation = reservation
        self._bound_text = bound_text
        self._operation = operation
        self._attempt_number = attempt_number
        self._attempt_kind = attempt_kind
        self._finish_label = finish_label
        self._failure_code = failure_code
        self._usage_diagnostics = tuple(usage_diagnostics)
        self._on_settled = on_settled
        self._on_observation_failure = on_observation_failure
        self._settled_charge: TokenCharge | None = None
        self._started_at: float | None = None
        self.model_started = False
        self.settled = False
        self.contract_violation = False

    @property
    def bound_text(self) -> str:
        """本次尝试绑定的查询正文（门面据此拒绝换文调用）。"""
        return self._bound_text

    @property
    def settled_charge(self) -> TokenCharge | None:
        """预算真实结算返回的原 TokenCharge；未开始或结算失败时为 None。"""
        return self._settled_charge

    def begin_model_boundary(self) -> None:
        """确认模型开始边界；失败时保持“未开始”，由清理只做释放。"""
        if self.model_started:
            raise RuntimeError("模型开始边界只能确认一次")
        self._budget.confirm(self._reservation)
        self.model_started = True
        self._started_at = time.monotonic()

    def settle_once(self, *, outcome: str = "unknown") -> None:
        """恰好一次结算；清理阶段任何预算异常都不得覆盖正在传播的原始错误。"""
        if not self.model_started or self.settled:
            return
        self.settled = True
        try:
            charge = self._budget.settle_model_request(self._reservation, None)
        except Exception:
            # 清理不覆盖原错误：结算边界异常只做记录放弃，不再次抛出。
            if self._on_settled is not None:
                self._notify_observation_failure()
            return
        self._settled_charge = charge
        if self._on_settled is not None:
            try:
                self._on_settled(
                    ModelAttemptSettlement(
                        operation=self._operation,
                        outcome=outcome,
                        charge=charge,
                        attempt_number=self._attempt_number,
                        attempt_kind=self._attempt_kind,
                        finish_label=self._finish_label,
                        failure_code=self._failure_code,
                        usage_diagnostics=self._usage_diagnostics,
                        duration_seconds=(
                            0.0
                            if self._started_at is None
                            else max(0.0, time.monotonic() - self._started_at)
                        ),
                    )
                )
            except BaseException:
                # 预算已经结算；观察故障只记固定码，绝不回滚或覆盖原异常/取消。
                self._notify_observation_failure()

    def _notify_observation_failure(self) -> None:
        callback = self._on_observation_failure
        if callback is not None:
            try:
                callback()
            except BaseException:
                pass

    def release_unstarted(self) -> None:
        """未开始的模型分量只释放、不结算；幂等且不掩盖原始错误。"""
        if self.model_started:
            return
        try:
            self._budget.release(self._reservation)
        except RunBudgetError:
            pass


class MeasuredQueryEmbedding:
    """绑定一次尝试的查询正文与计量上下文的单次调用门面。

    公开方法只应被受控依赖调用一次；重复调用或换正文会在任何转发发生之前拒绝，
    并标记契约违约。该标记由执行器在登记前核对，即使依赖吞掉异常也不登记成功。
    """

    def __init__(
        self,
        *,
        dependency: SingleShotQueryEmbedding,
        meter: ModelAttemptMeter,
        check_run_state: Callable[[], None],
        seconds_remaining: Callable[[], float],
    ) -> None:
        self._dependency = dependency
        self._meter = meter
        self._check_run_state = check_run_state
        self._seconds_remaining = seconds_remaining
        self._used = False

    @property
    def used(self) -> bool:
        """是否已经发生过一次（可能被拒绝的）调用尝试。"""
        return self._used

    def _effective_timeout(self) -> float:
        declared = self._dependency.timeout_seconds
        remaining = self._seconds_remaining()
        if declared is None:
            return remaining
        return min(float(declared), remaining)

    @staticmethod
    def _build_result(raw: object) -> MemoryEmbeddingResult:
        if type(raw) is not tuple or len(raw) != MEMORY_EMBEDDING_DIMENSIONS:
            raise EmbeddingContractViolation("嵌入依赖返回的向量形状不符合契约")
        vector: list[float] = []
        for value in raw:
            if type(value) is bool or not isinstance(value, (int, float)):
                raise EmbeddingContractViolation("嵌入依赖返回的向量分量不是有限数值")
            number = float(value)
            if not math.isfinite(number):
                raise EmbeddingContractViolation("嵌入依赖返回的向量分量不是有限数值")
            vector.append(number)
        return MemoryEmbeddingResult(
            vector=tuple(vector),
            model=MEMORY_EMBEDDING_MODEL,
            version=MEMORY_EMBEDDING_VERSION,
            dimensions=MEMORY_EMBEDDING_DIMENSIONS,
        )

    async def embed_query(self, text: str) -> MemoryEmbeddingResult:
        """单次取向量：拒绝重复调用与换文，确认开始、恰一次结算、交付前复查。"""
        if self._used or type(text) is not str or text != self._meter.bound_text:
            self._meter.contract_violation = True
            raise EmbeddingContractViolation(
                "嵌入门面只接受本次尝试绑定的查询正文且只能调用一次"
            )
        self._used = True
        self._check_run_state()  # 纯预检：关闭/截止
        timeout = self._effective_timeout()  # 纯预检：合法超时与剩余时间
        self._meter.begin_model_boundary()  # 模型开始边界（失败则未开始）
        attempt_outcome = "failed"
        try:
            raw = await asyncio.wait_for(
                self._dependency.embed_query(text), timeout=timeout
            )
            attempt_outcome = "completed"
        except asyncio.CancelledError:
            attempt_outcome = "cancelled"
            raise
        except asyncio.TimeoutError:
            attempt_outcome = "timeout"
            raise EmbeddingAttemptTimeout("嵌入尝试超时") from None
        finally:
            # 已开始请求恰结算一次；未开始（确认失败）时本调用为空操作。
            self._meter.settle_once(outcome=attempt_outcome)
        # 结算后、向旧服务交付向量之前的复查：关闭/截止必须优先于交付。
        self._check_run_state()
        return self._build_result(raw)


class RunStateCheckedPool:
    """在每次只读查询开始前核对运行状态并限制等待时间的最小包装。

    只转发 fetch/fetchrow，不缓存、不解释结果；每次查询的等待不得超过本次运行的
    剩余时间，到期以 deadline_reached 结束而不是当作临时故障，退出后不再发起
    新的读取，迟到的返回也不会被登记。
    """

    def __init__(
        self,
        pool: Any,
        *,
        check_run_state: Callable[[], None],
        seconds_remaining: Callable[[], float],
    ) -> None:
        self._pool = pool
        self._check_run_state = check_run_state
        self._seconds_remaining = seconds_remaining

    async def fetch(self, query: str, *args: Any) -> Any:
        return await self._bounded_call(self._pool.fetch, query, *args)

    async def fetchrow(self, query: str, *args: Any) -> Any:
        return await self._bounded_call(self._pool.fetchrow, query, *args)

    async def _bounded_call(self, method: Any, query: str, *args: Any) -> Any:
        self._check_run_state()  # 纯预检：关闭/到期直接拒绝，不转发
        timeout = self._seconds_remaining()
        try:
            # 带 expired 标记的超时上下文：只有本层计时器到期才算 deadline_reached；
            # 依赖自身提前抛出的 TimeoutError 原样上抛，由调用方保守分类。
            async with asyncio.timeout(timeout) as limit:
                return await method(query, *args)
        except asyncio.TimeoutError:
            if not limit.expired():
                raise
            self._check_run_state()
            raise RunBudgetError(
                "已到达运行截止时间", code="deadline_reached"
            ) from None


# ---------------------------------------------------------------------------
# 结果整形：纯函数、bounded 摘录（含标题/遗漏提示/证据编号）与规范化载荷
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class PreparedToolResult:
    """工具尝试的整形结果；载荷由执行器立即序列化为规范 JSON 字符串。"""

    tool_name: str
    evidence_id: str | None
    status: ToolObservationStatus
    code: ToolErrorCode | None
    payload: dict[str, Any] | None
    sources: tuple[ToolSource, ...]
    excerpt: str
    excerpt_complete: bool
    omitted_items: int


@dataclass(frozen=True)
class _ExcerptPlan:
    excerpt: str
    excerpt_complete: bool
    omitted_items: int


def _build_excerpt(
    *,
    header: str,
    items: list[str],
    evidence_id: str,
    omitted_context: str | None = None,
) -> _ExcerptPlan:
    """贪心把完整语义项装入 4000 字符（含标题、遗漏提示与证据编号）；不截断项内文本。"""

    def notice(count: int) -> str:
        context = f"；{omitted_context}" if omitted_context else ""
        return f"（另有 {count} 项未展开{context}；完整内容见证据 {evidence_id}）"

    kept: list[str] = []
    for item in items:
        remaining_after = len(items) - len(kept) - 1
        tail = notice(remaining_after) if remaining_after else ""
        candidate = "\n".join([header, *kept, item] + ([tail] if tail else []))
        if len(candidate) <= MAX_TOOL_EXCERPT_CHARACTERS:
            kept.append(item)
            continue
        break
    omitted = len(items) - len(kept)
    if omitted == 0:
        return _ExcerptPlan("\n".join([header, *kept]), True, 0)
    text = "\n".join([header, *kept, notice(omitted)])
    if len(text) > MAX_TOOL_EXCERPT_CHARACTERS:
        # 连标题都在上限外：只保留带证据编号的遗漏提示，绝不截断语义项。
        text = notice(omitted)
    return _ExcerptPlan(text, False, omitted)


# 图片观察整形复用同一有界摘录实现；此处只加公共别名，不改变既有行为。
build_tool_excerpt = _build_excerpt


def _isoformat(value: Any) -> str | None:
    if value is None:
        return None
    return value.isoformat()


def _uuid_text(value: UUID | None) -> str | None:
    if value is None:
        return None
    return str(value)


# --------------------------- 数学批次整形 ---------------------------------


@dataclass(frozen=True)
class CalculationItemOutcome:
    """单个数学任务的运行内结果；失败只保留计数与标记，不含原始错误文本。"""

    index: int
    operation: str
    expression: str
    variable: str | None
    right_expression: str
    lower_bound: str | None
    upper_bound: str | None
    limit_point: str | None
    claimed_expression: str | None
    succeeded: bool
    exact_result: str | None
    latex_result: str | None
    matched: bool | None
    computed_expression: str | None
    requested_domain: str | None = None
    applicability_domain: str | None = None
    verified_domain: str | None = None
    failure_code: str | None = None
    reused_scope_failure: bool = False


@dataclass(frozen=True)
class CalculationBatchOutcome:
    """一次数学批次的完整运行内结果。"""

    items: tuple[CalculationItemOutcome, ...]

    @property
    def failed_count(self) -> int:
        return sum(1 for item in self.items if not item.succeeded)


def _task_from_item(item: Any) -> CalculationTask:
    """把工具参数还原为既有数学任务结构；六个条件字段原样照传。"""
    return CalculationTask(
        operation=item.operation,
        expression=item.expression,
        variable=item.variable,
        right_expression=item.right_expression,
        lower_bound=item.lower_bound,
        upper_bound=item.upper_bound,
        limit_point=item.limit_point,
        requested_domain=item.requested_domain,
    )


class CalculationBatchAdapter:
    """本地安全数学薄适配：只用既有确定性工具与验证器，无模型、无网络、无 IO。"""

    def __init__(self, verifier: CalculationStepVerifier) -> None:
        self._verifier = verifier
        self._scope_failures: dict[str, CalculationItemOutcome] = {}

    def all_scope_failures_known(self, arguments: CalculateArguments) -> bool:
        """仅匹配同一运行中已完成执行的单项范围核查失败。"""
        return bool(self._scope_failures) and all(
            item.model_dump_json() in self._scope_failures for item in arguments.tasks
        )

    async def _run_one(
        self, item: Any, timeout: float
    ) -> CalculationItemOutcome:
        task = _task_from_item(item)
        claimed = item.claimed_expression
        if claimed is None:
            try:
                result: CalculationResult = await asyncio.wait_for(
                    asyncio.to_thread(execute_calculation_task, task),
                    timeout=timeout,
                )
            except asyncio.TimeoutError:
                raise CalculationExecutionTimeout("本地数学计算超时") from None
            if not result.success:
                return CalculationItemOutcome(
                    index=0,
                    operation=item.operation,
                    expression=item.expression,
                    variable=item.variable,
                    right_expression=item.right_expression,
                    lower_bound=item.lower_bound,
                    upper_bound=item.upper_bound,
                    limit_point=item.limit_point,
                    claimed_expression=None,
                    succeeded=False,
                    exact_result=None,
                    latex_result=None,
                    matched=None,
                    computed_expression=None,
                    requested_domain=item.requested_domain,
                    failure_code="execution_failed",
                )
            return CalculationItemOutcome(
                index=0,
                operation=item.operation,
                expression=item.expression,
                variable=item.variable,
                right_expression=item.right_expression,
                lower_bound=item.lower_bound,
                upper_bound=item.upper_bound,
                limit_point=item.limit_point,
                claimed_expression=None,
                succeeded=True,
                exact_result=result.exact_result,
                latex_result=result.latex_result,
                matched=None,
                computed_expression=None,
                requested_domain=item.requested_domain,
                applicability_domain=result.applicability_domain,
            )
        try:
            outcome = await asyncio.wait_for(
                self._verifier.verify(task=task, claimed_expression=claimed),
                timeout=timeout,
            )
        except asyncio.TimeoutError:
            raise CalculationExecutionTimeout("本地数学核对超时") from None
        except CalculationStepVerificationError as error:
            return CalculationItemOutcome(
                index=0,
                operation=item.operation,
                expression=item.expression,
                variable=item.variable,
                right_expression=item.right_expression,
                lower_bound=item.lower_bound,
                upper_bound=item.upper_bound,
                limit_point=item.limit_point,
                claimed_expression=claimed,
                succeeded=False,
                exact_result=None,
                latex_result=None,
                matched=None,
                computed_expression=None,
                requested_domain=item.requested_domain,
                failure_code=calculation_failure_code(error.code),
            )
        if not outcome.succeeded:
            return CalculationItemOutcome(
                index=0,
                operation=item.operation,
                expression=item.expression,
                variable=item.variable,
                right_expression=item.right_expression,
                lower_bound=item.lower_bound,
                upper_bound=item.upper_bound,
                limit_point=item.limit_point,
                claimed_expression=claimed,
                succeeded=False,
                exact_result=None,
                latex_result=None,
                matched=None,
                computed_expression=None,
                requested_domain=item.requested_domain,
                failure_code=calculation_failure_code(outcome.failure_code),
            )
        return CalculationItemOutcome(
            index=0,
            operation=item.operation,
            expression=item.expression,
            variable=item.variable,
            right_expression=item.right_expression,
            lower_bound=item.lower_bound,
            upper_bound=item.upper_bound,
            limit_point=item.limit_point,
            claimed_expression=claimed,
            succeeded=True,
            exact_result=None,
            latex_result=None,
            matched=outcome.matched,
            computed_expression=outcome.computed_expression,
            requested_domain=item.requested_domain,
            applicability_domain=outcome.applicability_domain,
            verified_domain=outcome.verified_domain,
        )

    async def run(
        self,
        arguments: CalculateArguments,
        *,
        before_item: Callable[[], float],
        reuse_scope_failures: bool = False,
    ) -> CalculationBatchOutcome:
        """顺序处理批次，范围核查失败可按单项复用，整批完成后才记住新失败。"""
        outcomes: list[CalculationItemOutcome] = []
        new_scope_failures: dict[str, CalculationItemOutcome] = {}
        for index, item in enumerate(arguments.tasks, start=1):
            remaining = before_item()
            key = item.model_dump_json() if reuse_scope_failures else None
            if key is not None:
                previous = self._scope_failures.get(key) or new_scope_failures.get(key)
                if previous is not None:
                    outcomes.append(replace(previous, index=index, reused_scope_failure=True))
                    continue
            outcome = await self._run_one(item, remaining)
            outcomes.append(replace(outcome, index=index))
            if key is not None and outcome.failure_code == "scope_unproven":
                new_scope_failures[key] = outcome
        if new_scope_failures:
            before_item()
            self._scope_failures.update(new_scope_failures)
        return CalculationBatchOutcome(items=tuple(outcomes))


def prepare_calculation(
    outcome: CalculationBatchOutcome, *, evidence_id: str
) -> PreparedToolResult:
    """把数学批次整形为固定成功/失败语义：任一项失败即整批 error，逐项标记。"""
    total = len(outcome.items)
    failed = outcome.failed_count
    header = f"计算批次：共 {total} 项，成功 {total - failed} 项，失败 {failed} 项。"
    if failed:
        header += "存在未完成项；程序没有自动修改参数或重试。"
    items: list[str] = []
    for item in outcome.items:
        if not item.succeeded:
            if item.claimed_expression is None:
                items.append(f"{item.index}. {item.operation}：计算未能完成；本项没有可发布的计算结果。")
            else:
                items.append(
                    f"{item.index}. {item.operation}：未能完成声明核对；不能据此判定声明错误。"
                )
            reason = calculation_failure_code(item.failure_code)
            items[-1] += f"原因分类：{reason}；{CALCULATION_FAILURE_MESSAGES[reason]}"
            if item.reused_scope_failure:
                items[-1] += "本项沿用此前的范围核查反馈，未重复执行。"
            continue
        if item.claimed_expression is None:
            requested = item.requested_domain or "未指定"
            applicable = item.applicability_domain or "未知"
            if item.requested_domain is None:
                coverage = "未请求范围；声明核对未执行"
            elif item.applicability_domain is None:
                coverage = "结果范围未知；不得外推到请求范围"
            else:
                coverage = (
                    "请求范围包含于结果适用范围"
                    if domain_covers(item.applicability_domain, item.requested_domain)
                    else "请求范围未被结果适用范围覆盖；不得外推"
                )
            items.append(
                f"{item.index}. {item.operation}：{item.expression} → {item.exact_result}；"
                f"请求范围 {requested}；结果适用范围 {applicable}；{coverage}；"
                "本项仅计算，未核查声明。"
            )
        else:
            verdict = "在声明范围内一致" if item.matched else "已证明不一致"
            items.append(
                f"{item.index}. {item.operation}：核对{verdict}；要求范围 {item.requested_domain or '未指定'}；"
                f"适用范围 {item.applicability_domain}；"
                f"实际覆盖 {item.verified_domain}；复核结果 {item.computed_expression}。"
            )
    plan = _build_excerpt(
        header=header,
        items=items,
        evidence_id=evidence_id,
        omitted_context="范围条件可能未显示",
    )
    payload = {
        "tool": "calculate",
        "total_items": total,
        "failed_items": failed,
        "items": [
            {
                "index": item.index,
                "operation": item.operation,
                "expression": item.expression,
                "variable": item.variable,
                "right_expression": item.right_expression,
                "lower_bound": item.lower_bound,
                "upper_bound": item.upper_bound,
                "limit_point": item.limit_point,
                "requested_domain": item.requested_domain,
                "claimed_expression": item.claimed_expression,
                "succeeded": item.succeeded,
                "exact_result": item.exact_result,
                "latex_result": item.latex_result,
                "matched": item.matched,
                "computed_expression": item.computed_expression,
                "applicability_domain": item.applicability_domain,
                "verified_domain": item.verified_domain,
            }
            for item in outcome.items
        ],
    }
    status: ToolObservationStatus = "ok" if failed == 0 else "error"
    code: ToolErrorCode | None = None if failed == 0 else "tool_execution_failed"
    return PreparedToolResult(
        tool_name="calculate",
        evidence_id=evidence_id,
        status=status,
        code=code,
        payload=payload,
        sources=(),
        excerpt=plan.excerpt,
        excerpt_complete=plan.excerpt_complete,
        omitted_items=plan.omitted_items,
    )


# --------------------------- 记忆检索整形 --------------------------------


def prepare_memory_search(
    response: MemorySearchResponse, *, evidence_id: str
) -> PreparedToolResult:
    """记忆候选整形：摘要按完整语义项装入摘录，超限给遗漏提示与证据编号。"""
    candidates = response.candidates
    header = f"记忆检索：{len(candidates)} 条候选。"
    items = [
        f"{index}. [{candidate.memory_type}] {candidate.summary}"
        f"（相关度 {candidate.relevance:.2f}；来源 {candidate.source_type}；编号 {candidate.memory_id}）"
        for index, candidate in enumerate(candidates, start=1)
    ]
    plan = _build_excerpt(header=header, items=items, evidence_id=evidence_id)
    payload = {
        "tool": "memory_search",
        "candidates": [
            {
                "memory_id": _uuid_text(candidate.memory_id),
                "memory_type": candidate.memory_type,
                "summary": candidate.summary,
                "relevance": candidate.relevance,
                "confidence": candidate.confidence,
                "source_type": candidate.source_type,
                "source_id": _uuid_text(candidate.source_id),
                "conversation_id": _uuid_text(candidate.conversation_id),
                "source_agent_run_id": _uuid_text(candidate.source_agent_run_id),
                "scope_type": candidate.scope_type,
                "scope_id": _uuid_text(candidate.scope_id),
                "start_position": candidate.start_position,
                "end_position": candidate.end_position,
                "occurred_at": _isoformat(candidate.occurred_at),
            }
            for candidate in candidates
        ],
    }
    sources = tuple(
        ToolSource(
            kind="memory",
            identifier=str(candidate.memory_id),
            source_type=candidate.source_type,
            version=None,
        )
        for candidate in candidates
    )
    return PreparedToolResult(
        tool_name="memory_search",
        evidence_id=evidence_id,
        status="ok",
        code=None,
        payload=payload,
        sources=sources,
        excerpt=plan.excerpt,
        excerpt_complete=plan.excerpt_complete,
        omitted_items=plan.omitted_items,
    )


# --------------------------- 记忆详情整形 --------------------------------


def prepare_memory_detail(
    response: MemoryDetailResponse, *, evidence_id: str
) -> PreparedToolResult:
    """记忆详情整形：摘要超长时只给遗漏提示与证据编号，绝不截断摘要。"""
    header = f"记忆详情（{response.memory_type}，来源 {response.source_type}）："
    items: list[str] = [f"摘要：{response.summary}"]
    for fragment in response.fragments:
        items.append(
            f"第{fragment.position}轮：学生 {fragment.user_content}／助手 {fragment.assistant_content}"
        )
    for excerpt in response.review_excerpts:
        items.append(
            f"复习题{excerpt.ordinal}：{excerpt.question_content}；学生答案 {excerpt.student_answer}；公开反馈 {excerpt.public_feedback}"
        )
    plan = _build_excerpt(header=header, items=items, evidence_id=evidence_id)
    payload = {
        "tool": "memory_detail",
        "memory_id": str(response.memory_id),
        "memory_type": response.memory_type,
        "summary": response.summary,
        "source_type": response.source_type,
        "source_id": _uuid_text(response.source_id),
        "conversation_id": _uuid_text(response.conversation_id),
        "source_agent_run_id": _uuid_text(response.source_agent_run_id),
        "scope_type": response.scope_type,
        "scope_id": _uuid_text(response.scope_id),
        "start_position": response.start_position,
        "end_position": response.end_position,
        "fragments": [
            {
                "position": fragment.position,
                "user_content": fragment.user_content,
                "assistant_content": fragment.assistant_content,
            }
            for fragment in response.fragments
        ],
        "review_excerpts": [
            {
                "ordinal": excerpt.ordinal,
                "question_content": excerpt.question_content,
                "student_answer": excerpt.student_answer,
                "public_feedback": excerpt.public_feedback,
            }
            for excerpt in response.review_excerpts
        ],
    }
    sources = (
        ToolSource(
            kind="memory",
            identifier=str(response.memory_id),
            source_type=response.source_type,
            version=None,
        ),
    )
    return PreparedToolResult(
        tool_name="memory_detail",
        evidence_id=evidence_id,
        status="ok",
        code=None,
        payload=payload,
        sources=sources,
        excerpt=plan.excerpt,
        excerpt_complete=plan.excerpt_complete,
        omitted_items=plan.omitted_items,
    )


# --------------------------- 课程检索整形 --------------------------------


def prepare_course_search(
    response: CourseSearchResponse,
    *,
    request: CourseSearchRequest,
    evidence_id: str,
) -> PreparedToolResult:
    """课程结果整形；数量与范围核对由执行器在调用本函数之前完成。"""
    items = response.items
    header = (
        f"课程检索：{len(items)} 条结果（授权范围 {len(request.authorized_course_ids)} 门课程）。"
    )
    lines = [
        f"{index}. [{item.source_type}] {item.content}"
        f"（课程 {item.course_id}；片段 {item.chunk_id}；版本 {item.version}）"
        for index, item in enumerate(items, start=1)
    ]
    plan = _build_excerpt(header=header, items=lines, evidence_id=evidence_id)
    payload = {
        "tool": "course_search",
        "query": request.query,
        "limit": request.limit,
        "course_id": _uuid_text(request.course_id),
        "scope_size": len(request.authorized_course_ids),
        "items": [
            {
                "course_id": str(item.course_id),
                "chunk_id": item.chunk_id,
                "content": item.content,
                "source_type": item.source_type,
                "version": item.version,
            }
            for item in items
        ],
    }
    sources = tuple(
        ToolSource(
            kind="course",
            identifier=f"{item.course_id}/{item.chunk_id}",
            source_type=item.source_type,
            version=item.version,
        )
        for item in items
    )
    return PreparedToolResult(
        tool_name="course_search",
        evidence_id=evidence_id,
        status="ok",
        code=None,
        payload=payload,
        sources=sources,
        excerpt=plan.excerpt,
        excerpt_complete=plan.excerpt_complete,
        omitted_items=plan.omitted_items,
    )


# --------------------------- 只读服务薄适配 -------------------------------


class MemorySearchAdapter:
    """正式 MemorySearchService 的薄适配：身份与范围只来自可信上下文。"""

    def __init__(self, pool: Any) -> None:
        self._pool = pool

    async def run(
        self,
        *,
        context: TrustedToolContext,
        arguments: MemorySearchArguments,
        checked_pool: RunStateCheckedPool,
        embedding: MeasuredQueryEmbedding,
    ) -> MemorySearchResponse:
        request = MemorySearchRequest(
            user_id=context.user_id,
            query=arguments.query,
            limit=arguments.limit,
            subject=context.subject,
            education_stage=context.education_stage,
            excluded_source_ids=context.excluded_source_ids,
            excluded_ranges=context.excluded_ranges,
        )
        service = MemorySearchService(checked_pool, embedding)
        return await service.search(request)


class MemoryDetailAdapter:
    """正式 MemoryDetailService 的薄适配：只按可信身份与授权编号定位。"""

    def __init__(self, pool: Any) -> None:
        self._pool = pool

    async def run(
        self,
        *,
        context: TrustedToolContext,
        arguments: MemoryDetailArguments,
        checked_pool: RunStateCheckedPool,
    ) -> MemoryDetailResponse:
        service = MemoryDetailService(checked_pool)
        request = MemoryDetailRequest(
            user_id=context.user_id, memory_id=arguments.memory_id
        )
        return await service.get_detail(request)


# 说明：载荷序列化与解析使用规范紧凑 JSON；解析产生新鲜副本，不从存储对象共享引用。
def canonical_json(payload: Any) -> str:
    """规范紧凑 JSON：键排序、拒绝非有限数值。"""
    return json.dumps(
        payload, ensure_ascii=False, allow_nan=False, sort_keys=True, separators=(",", ":")
    )
