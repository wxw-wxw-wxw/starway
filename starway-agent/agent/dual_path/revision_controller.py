"""任务 11：有限修正控制器 —— 原 Agent → 独立核查 → 有限退回 → 内部答案／补问。

控制器只做三段编排，不造第二个解题者、不复制活资源：

- 驱动**借用的** ``AgentLoop``（首次解题 + 至多两次受控恢复）；原实例由它的所有者
  最终关闭，控制器只调用同步 ``seal_candidate`` 封存候选；
- 为每次核查**自己创建**一个 ``IndependentChecker``，并在收口时关闭它；
- 原预算、执行器、共享模型调用层与连接全程不由控制器关闭（取消路径只按既有约定
  幂等关闭同一预算后原样传播取消信号）。

计数不变量：最多三次核查、两次合法恢复；``solver`` 侧补问与首次解题一致满足
``check_count == revision_count``，``checker`` 侧补问与通过发布满足
``check_count == revision_count + 1``。调用记录按真实发生顺序汇总：loop 的累计
记录取前缀增量，各 checker 段记录整段追加，既不遗漏也不重复计数。
"""

from __future__ import annotations

import asyncio
import weakref
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from typing import Literal, NoReturn, TypeVar
from uuid import UUID

from agent.dual_path.agent_loop import (
    AgentLoop,
    AgentLoopBinding,
    AgentLoopCandidateResult,
    AgentLoopClarificationResult,
    AgentLoopError,
    PendingCandidateSnapshot,
    candidate_content_fingerprint,
    freeze_candidate_text,
    materialize_candidate,
)
from agent.dual_path.budget import RunBudgetError, RunBudgetSnapshot
from agent.dual_path.checker import (
    CheckApprovedResult,
    CheckClarificationResult,
    CheckRevisionResult,
    DeterministicCheckDiagnostics,
    IndependentChecker,
)
from agent.dual_path.model_client import ModelCallRecord, RunRoleModelClient
from agent.dual_path.tool_executor import ReadOnlyToolExecutor
from agent.dual_path.types import AnswerCandidate, ClarificationRequest
from services.token_budget import TokenBudgetPolicy

_R = TypeVar("_R")

_MAX_CHECKS = 3
_MAX_REVISIONS = 2

# 收尾的有界等待上限（与任务 10 的取消收口同量级）：吞掉取消的清理依赖不能
# 让收尾无界等待，到限后保留归属登记、迟到结果只回收。
_TEARDOWN_LIMIT_SECONDS = 1.0

CheckOutcome = CheckApprovedResult | CheckRevisionResult | CheckClarificationResult

_MESSAGES: dict[str, str] = {
    "controller_already_started": "本实例只允许启动一次。",
    "controller_closed": "本实例已关闭，不能继续执行。",
    "controller_loop_type_invalid": "只接受完整智能体循环实例。",
    "controller_checker_client_invalid": "只接受严格角色模型调用层。",
    "controller_mode_invalid": "回答模式不在允许范围内。",
    "controller_stage_invalid": "驱动对象不处于可开始核查的阶段。",
    "controller_run_identity_mismatch": "循环、调用层与执行器不属于同一运行。",
    "controller_check_result_mismatch": "核查结论与当前待核查候选不一致。",
    "controller_revision_limit_exhausted": "第三次核查仍未通过，修正次数已达上限。",
    "controller_records_inconsistent": "累计调用记录前缀不一致。",
    "controller_seal_failed": "借用候选未能封存，不能按已封存报告结果。",
}


class RevisionControllerError(ValueError):
    """控制器固定错误：只携带固定错误码与安全中文消息，不含正文。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


def _fail(code: str) -> NoReturn:
    raise RevisionControllerError(_MESSAGES[code], code=code)


@dataclass(frozen=True, kw_only=True)
class ReleasedAnswer:
    """可发布的正式答案：只来自真实核查通过，正文不进默认 repr。"""

    run_id: UUID
    candidate_generation: int
    candidate_id: UUID
    candidate: AnswerCandidate = field(repr=False)
    used_skills: tuple[tuple[str, str], ...]
    path: Literal["direct", "upgraded"]
    upgraded_from_simple: bool
    check_strength: Literal["semantic"] = field(default="semantic", init=False)
    deterministic: DeterministicCheckDiagnostics
    evidence_ids: tuple[str, ...]
    call_records: tuple[ModelCallRecord, ...] = ()
    budget_snapshot: RunBudgetSnapshot = field(repr=False)


# 本层私有的**释放签发台账**：只有真实释放/补问点会写它。下游只能用它证明
# "这份绑定确实由真实生产对象签发"，不能凭同类型 DTO 自行声明。
#
# 用**弱值**字典：登记不构成长期强引用——绑定引用的预算、执行器与借用 loop
# 会随结果对象被放弃一起回收，避免长期进程按运行累积持有。
_ISSUED_RELEASES: "weakref.WeakValueDictionary[UUID, ControllerReleaseBinding]" = (
    weakref.WeakValueDictionary()
)


def is_issued_release(binding: object) -> bool:
    """该释放绑定是否由本控制器真实释放点签发（对象同一性，非字段一致性）。"""
    if type(binding) is not ControllerReleaseBinding:
        return False
    return _ISSUED_RELEASES.get(binding.run_id) is binding


def retire_issued_release(binding: object) -> None:
    """成功消费后撤销台账登记（单次消费语义）。"""
    if type(binding) is not ControllerReleaseBinding:
        return
    if _ISSUED_RELEASES.get(binding.run_id) is binding:
        _ISSUED_RELEASES.pop(binding.run_id, None)


def issued_release_for_run(run_id: object) -> object | None:
    """**只读权威入口**：本运行当前仍签发的真实释放绑定对象（或 None）。

    与简化路径同一形状：把"真实签发时刻"的归属暴露给请求级收口，使
    "已签发但尚未返回"的窗口也能按对象同一性撤销。只读、不改台账。
    """
    return _ISSUED_RELEASES.get(run_id)  # type: ignore[arg-type]


@dataclass(frozen=True, kw_only=True)
class ControllerReleaseBinding:
    """控制器在**真实释放时刻**产出的公开只读权威释放视图。

    它把"这次运行是谁、用哪份预算与执行器、哪个借用 loop、以什么密封事实放行了
    哪个候选代次／编号／权威指纹与哪段冻结正文"绑成一体。下游据此证明真实放行，
    而不是把"对象类型正确"当成放行证据；手工构造的同类型对象没有真实 binding，
    无法冒充。预算、执行器与 loop 只作身份核对，不进 repr、不作授权凭据。
    """

    run_id: UUID
    mode: str
    budget: RunBudget = field(repr=False)
    executor: ReadOnlyToolExecutor = field(repr=False)
    # 借用 loop 的引用：封存事实由下游在**发布前**通过 loop.trusted_run_binding()
    # 现读，不在这里拍一份会过期的快照。
    loop: AgentLoop = field(repr=False)
    release_kind: Literal["release", "clarification"]
    candidate_generation: int | None
    candidate_id: UUID | None
    candidate_fingerprint: str | None
    check_count: int
    revision_count: int
    upgraded_from_simple: bool
    frozen_content: str = field(repr=False)
    # 补问的完整、有序缺项快照；答案释放恒为空元组。
    frozen_missing_information: tuple[str, ...] = field(default=(), repr=False)


@dataclass(frozen=True, kw_only=True)
class ControllerRelease:
    """发布结果：正式答案 + 真实核查次数与计量视图。"""

    kind: Literal["controller_release"] = field(default="controller_release", init=False)
    answer: ReleasedAnswer = field(repr=False)
    check_count: int
    revision_count: int
    clarification_count: int
    call_records: tuple[ModelCallRecord, ...] = ()
    budget_snapshot: RunBudgetSnapshot = field(repr=False)
    binding: "ControllerReleaseBinding | None" = field(default=None, repr=False)


@dataclass(frozen=True, kw_only=True)
class ControllerClarification:
    """补问结果：解题侧（无候选）或核查侧（带候选身份），不产生答案。"""

    kind: Literal["controller_clarification"] = field(
        default="controller_clarification", init=False
    )
    run_id: UUID
    source_role: Literal["solver", "checker"]
    clarification: ClarificationRequest = field(repr=False)
    candidate_generation: int | None = None
    candidate_id: UUID | None = None
    check_count: int = 0
    revision_count: int = 0
    call_records: tuple[ModelCallRecord, ...] = ()
    budget_snapshot: RunBudgetSnapshot = field(repr=False)
    binding: "ControllerReleaseBinding | None" = field(default=None, repr=False)


class RevisionController:
    """一次主线编排：驱动借用 loop，创建并关闭自建 checker，封存借用候选。"""

    def __init__(
        self,
        *,
        loop: AgentLoop,
        checker_client: RunRoleModelClient,
        mode: str,
        policy: TokenBudgetPolicy,
        checker_policy: TokenBudgetPolicy | None = None,
        upgraded_from_simple: bool = False,
        on_stage_fact: Callable[[str, str, str], None] | None = None,
    ) -> None:
        if type(loop) is not AgentLoop:
            _fail("controller_loop_type_invalid")
        if type(checker_client) is not RunRoleModelClient:
            _fail("controller_checker_client_invalid")
        binding = loop.trusted_run_binding()
        if type(mode) is not str or mode not in ("auto", "concise", "deep"):
            _fail("controller_mode_invalid")
        if mode != binding.mode:
            _fail("controller_mode_invalid")
        if policy is not binding.policy:
            _fail("controller_run_identity_mismatch")
        checker_binding = checker_client.trusted_client_binding()
        if (
            checker_binding.run_id != binding.run_id
            or checker_binding.budget is not binding.budget
            or checker_binding.executor is not binding.executor
        ):
            _fail("controller_run_identity_mismatch")
        if not isinstance(binding.executor, ReadOnlyToolExecutor):
            _fail("controller_run_identity_mismatch")
        if binding.stage != "candidate_pending_check" and binding.stage != "ready":
            _fail("controller_stage_invalid")
        self._loop = loop
        self._checker_client = checker_client
        self._mode = mode
        self._policy = policy
        if checker_policy is not None and (
            type(checker_policy) is not TokenBudgetPolicy or checker_policy.mode != "main"
        ):
            _fail("controller_run_identity_mismatch")
        self._checker_policy = policy if checker_policy is None else checker_policy
        self._upgraded_from_simple = bool(upgraded_from_simple)
        self._on_stage_fact = on_stage_fact
        self._run_id = binding.run_id
        self._budget = binding.budget
        self._executor = binding.executor
        # 借用资源的身份在构造期冻结：发布前复查用，避免收尾期间被换掉或关闭。
        self._solver_client = binding.model_client
        self._started = False
        self._closed = False
        self._sealed = False
        self._seal_target: tuple[int, UUID] | None = None
        self._seal_diagnostics: list[str] = []
        self._checkers: list[IndependentChecker] = []
        self._all_records: list[ModelCallRecord] = []
        self._loop_records: tuple[ModelCallRecord, ...] = ()
        # 收尾有界等待的在册任务登记：到限未退出的关闭任务保留归属，迟到结果只回收。
        self._owned_tasks: set[asyncio.Task[object]] = set()

    # ------------------------------------------------------------------
    # 只读诊断
    # ------------------------------------------------------------------

    def seal_diagnostics(self) -> tuple[str, ...]:
        return tuple(self._seal_diagnostics)

    @property
    def active_owned_tasks(self) -> int:
        """Read-only aggregate of controller, loop, and checker-owned tasks."""
        current = asyncio.current_task()
        own = sum(
            not task.done() and task is not current
            for task in self._owned_tasks
        )
        nested = getattr(self._loop, "active_owned_tasks", 0)
        checker_tasks = sum(
            max(0, int(getattr(checker, "active_owned_tasks", 0)))
            for checker in self._checkers
        )
        return own + max(0, int(nested)) + checker_tasks

    async def aclose(self, timeout_seconds: float | None = None) -> None:
        """Boundedly observe controller-owned checker close tasks without losing them."""
        self._closed = True
        current = asyncio.current_task()
        pending = {
            task for task in self._owned_tasks
            if task is not current and not task.done()
        }
        if pending:
            await asyncio.wait(
                pending,
                timeout=(
                    _TEARDOWN_LIMIT_SECONDS
                    if timeout_seconds is None
                    else max(0.0, timeout_seconds)
                ),
            )

    @property
    def sealed(self) -> bool:
        """借用候选是否确实已封存：封存失败时保持 False，不伪称已封存。"""
        return self._sealed

    # ------------------------------------------------------------------
    # 主入口
    # ------------------------------------------------------------------

    async def run(self) -> ControllerRelease | ControllerClarification:
        """执行一次主线编排；取消保护覆盖驱动、封存、关闭自建 checker 与最终返回。

        收尾顺序：先同步封存借用候选（不外抛），再关闭自建 checker（**受取消保护**：
        取消时幂等关闭同一预算、有界收口后原样传播）。发布之前复查冻结的终态优先级：
        预算关闭、超额或总期限耗尽都不允许返回正式答案或补问成功。封存失败不会被
        一概吞掉：只有明确已关闭（真实不可恢复）才按原异常收口，其余以固定诊断
        受控报告，且不冒称已封存。
        """
        if self._started:
            _fail("controller_already_started")
        if self._closed:
            _fail("controller_closed")
        self._started = True
        error: BaseException | None = None
        outcome: ControllerRelease | ControllerClarification | None = None
        try:
            outcome = await self._guarded(self._drive())
        except BaseException as exc:
            error = exc

        # 收尾：封存借用候选（同步）→ 关闭全部自建 checker（有界、受取消保护）。
        #
        # 封存阶段的任何异常都不能跳过清理；取消叠加封存失败时，取消信号原样传播
        # （封存诊断与既有优先预算终态都不覆盖取消）。
        seal_failure: RevisionControllerError | None = None
        try:
            seal_failure = self._seal_borrowed(error)
        except asyncio.CancelledError:
            self._close_budget_suppressed()
            self._seal_diagnostics.append("seal_cancelled")
            # 取消：撤销已签发结果的资格后原样传播取消信号。
            self._revoke_issued_outcome(outcome)
            raise
        except BaseException as exc:
            self._seal_diagnostics.append(f"seal_raised:{type(exc).__name__}")
            seal_failure = RevisionControllerError(
                _MESSAGES["controller_seal_failed"], code="controller_seal_failed"
            )
        finally:
            try:
                await self._guarded(self._close_owned_checkers())
            except BaseException:
                self._closed = True
                self._revoke_issued_outcome(outcome)
                raise
            self._closed = True

        # 签发之后的**任何**失败出口都必须撤销已签发结果的资格：取消、预算终态、
        # 封存失败与最终可发布复核失败都算终止性收尾。撤销异常不覆盖原始错误。
        try:
            # 既有异常（取消、预算终态或驱动段任何受控失败）优先**原样传播**：封存失败
            # 只作为诊断记录，绝不覆盖它们；全部自建 checker 的有界关闭已在 finally 执行。
            if error is not None:
                raise error
            # 无既有异常时也先复核优先终态：封存失败不得覆盖已经成立的预算终态。
            terminal = self._terminal_priority_error()
            if terminal is not None:
                raise terminal
            if seal_failure is not None:
                raise seal_failure
            self._require_publishable()
        except BaseException:
            self._revoke_issued_outcome(outcome)
            raise

        assert outcome is not None
        return outcome

    def _revoke_issued_outcome(self, outcome: object) -> None:
        """签发后的失败出口：按**对象同一性**撤销已签发结果的签发资格。

        只撤销这一次控制器真实签发的那个绑定对象（不同运行、不同对象互不影响）；
        不清空全局台账、不关闭借用资源；撤销自身的异常不覆盖原始错误。
        """
        binding = getattr(outcome, "binding", None)
        try:
            if type(binding) is ControllerReleaseBinding:
                retire_issued_release(binding)
        except Exception:
            pass

    def _close_budget_suppressed(self) -> None:
        try:
            self._budget.close()
        except Exception:
            self._seal_diagnostics.append("budget_close_failed")

    def _terminal_priority_error(self) -> RunBudgetError | None:
        """既有优先预算终态（不越界抛出，供发布前判定优先级）。"""
        snapshot = self._budget.snapshot()
        if snapshot.closed_reason == "token_overdrawn":
            return RunBudgetError("运行预算已因 token 超限锁定", code="token_overdrawn")
        if snapshot.closed_reason is not None:
            return RunBudgetError("运行预算已关闭", code="budget_closed")
        if snapshot.seconds_remaining <= 0:
            return RunBudgetError("已到达运行截止时间", code="deadline_reached")
        return None

    def _require_publishable(self) -> None:
        """发布前复查：预算终态优先，其后是原运行、执行器与相关客户端的身份与关闭状态。

        封存是**本地冻结**而不是关闭：正常封存后的成功对照必须仍然可以发布，
        因此这里只核对身份、绑定与关闭标记，不看封存标记。
        """
        terminal = self._terminal_priority_error()
        if terminal is not None:
            raise terminal

        # 借用实例：绑定视图本身会复核运行编号、预算身份、执行器本地关闭标记与版本，
        # 关闭或身份不符按既有固定码报告。
        binding = self._loop.trusted_run_binding()
        if (
            binding.run_id != self._run_id
            or binding.budget is not self._budget
            or binding.executor is not self._executor
            or binding.model_client is not self._solver_client
        ):
            _fail("controller_run_identity_mismatch")

        # 相关调用层：求解侧与核查侧都必须在原运行上仍然可用。
        for client in (self._solver_client, self._checker_client):
            binding = client.trusted_client_binding()
            if (
                binding.run_id != self._run_id
                or binding.budget is not self._budget
                or binding.executor is not self._executor
            ):
                _fail("controller_run_identity_mismatch")

    async def _drive(self) -> ControllerRelease | ControllerClarification:
        self._emit_stage_fact("solver", "generating_candidate", "started")
        result = await self._loop.run()
        self._loop_records = tuple(result.call_records)
        self._all_records.extend(self._loop_records)
        if isinstance(result, AgentLoopClarificationResult):
            self._emit_stage_fact("solver", "generating_candidate", "skipped")
            # 解题侧补问：没有候选、没有核查，不变量 0 == 0。
            return ControllerClarification(
                run_id=self._run_id,
                source_role="solver",
                clarification=result.clarification,
                candidate_generation=None,
                candidate_id=None,
                check_count=0,
                revision_count=0,
                call_records=tuple(self._all_records),
                budget_snapshot=self._budget.snapshot(),
                binding=self._clarification_binding(
                    clarification=result.clarification,
                    candidate_generation=None,
                    candidate_id=None,
                    check_count=0,
                    revision_count=0,
                ),
            )
        self._emit_stage_fact("solver", "generating_candidate", "succeeded")
        current = result
        snapshot = self._loop.pending_check_snapshot()
        self._seal_target = (snapshot.candidate_generation, snapshot.candidate_id)
        checks = 0
        revisions = 0
        while True:
            self._emit_stage_fact("checker", "checking", "started")
            try:
                check = await self._check_once(snapshot)
            except asyncio.CancelledError:
                raise
            except Exception:
                self._emit_stage_fact("checker", "checking", "failed")
                raise
            # This records a completed checker decision, not approval. Approval
            # exists only when the controller issues a publishable release.
            self._emit_stage_fact("checker", "checking", "succeeded")
            checks += 1
            self._all_records.extend(check.call_records)
            self._cross_check(check, snapshot)
            if isinstance(check, CheckApprovedResult):
                answer, fingerprint = self._release(current, check, snapshot=snapshot)
                return ControllerRelease(
                    answer=answer,
                    check_count=checks,
                    revision_count=revisions,
                    clarification_count=0,
                    call_records=tuple(self._all_records),
                    budget_snapshot=self._budget.snapshot(),
                    binding=self._release_binding_for_answer(
                        snapshot=snapshot,
                        fingerprint=fingerprint,
                        answer=answer,
                        check_count=checks,
                        revision_count=revisions,
                    ),
                )
            if isinstance(check, CheckClarificationResult):
                return ControllerClarification(
                    run_id=self._run_id,
                    source_role="checker",
                    clarification=check.clarification,
                    candidate_generation=snapshot.candidate_generation,
                    candidate_id=snapshot.candidate_id,
                    check_count=checks,
                    revision_count=revisions,
                    call_records=tuple(self._all_records),
                    budget_snapshot=self._budget.snapshot(),
                    binding=self._clarification_binding(
                        clarification=check.clarification,
                        candidate_generation=snapshot.candidate_generation,
                        candidate_id=snapshot.candidate_id,
                        check_count=checks,
                        revision_count=revisions,
                    ),
                )
            if checks >= _MAX_CHECKS:
                # 第三次核查仍未通过：不再恢复，报固定上限错误（借用实例未被封存前
                # 由收口路径统一封存）。
                _fail("controller_revision_limit_exhausted")
            revisions += 1
            self._emit_stage_fact("solver", "revising", "started")
            try:
                resumed = await self._loop.resume_after_check(
                    candidate_generation=snapshot.candidate_generation,
                    candidate_id=snapshot.candidate_id,
                    verification=check.verification,
                    evidence_ids=tuple(check.revision_evidence_ids),
                    source_version=check.deterministic.evidence_id,
                )
            except asyncio.CancelledError:
                raise
            except Exception:
                self._emit_stage_fact("solver", "revising", "failed")
                raise
            self._emit_stage_fact(
                "solver", "revising",
                "skipped" if isinstance(resumed, AgentLoopClarificationResult) else "succeeded",
            )
            self._record_segment(resumed)
            if isinstance(resumed, AgentLoopClarificationResult):
                # 修正段产出解题侧补问：不变量 check_count == revision_count。
                return ControllerClarification(
                    run_id=self._run_id,
                    source_role="solver",
                    clarification=resumed.clarification,
                    candidate_generation=None,
                    candidate_id=None,
                    check_count=checks,
                    revision_count=revisions,
                    call_records=tuple(self._all_records),
                    budget_snapshot=self._budget.snapshot(),
                    binding=self._clarification_binding(
                        clarification=resumed.clarification,
                        candidate_generation=None,
                        candidate_id=None,
                        check_count=checks,
                        revision_count=revisions,
                    ),
                )
            current = resumed
            snapshot = self._loop.pending_check_snapshot()
            self._check_seal_target(snapshot)

    def _release_binding_for_answer(
        self,
        *,
        snapshot: PendingCandidateSnapshot,
        fingerprint: str,
        answer: ReleasedAnswer,
        check_count: int,
        revision_count: int,
    ) -> ControllerReleaseBinding:
        """在真实释放时刻构造**并登记**答案的公开只读权威释放视图（同步、零 await）。"""
        answer_binding = ControllerReleaseBinding(
            run_id=self._run_id,
            mode=self._mode,
            budget=self._budget,
            executor=self._executor,
            loop=self._loop,
            release_kind="release",
            candidate_generation=snapshot.candidate_generation,
            candidate_id=snapshot.candidate_id,
            candidate_fingerprint=fingerprint,
            check_count=check_count,
            revision_count=revision_count,
            upgraded_from_simple=self._upgraded_from_simple,
            frozen_content=answer.candidate.content,
        )
        _ISSUED_RELEASES[self._run_id] = answer_binding
        return answer_binding

    def _clarification_binding(
        self,
        *,
        clarification: ClarificationRequest,
        candidate_generation: int | None,
        candidate_id: UUID | None,
        check_count: int,
        revision_count: int,
    ) -> ControllerReleaseBinding:
        """在真实补问时刻构造**并登记**公开只读权威释放视图（同步、零 await）。"""
        clarification_binding = ControllerReleaseBinding(
            run_id=self._run_id,
            mode=self._mode,
            budget=self._budget,
            executor=self._executor,
            loop=self._loop,
            release_kind="clarification",
            candidate_generation=candidate_generation,
            candidate_id=candidate_id,
            candidate_fingerprint=None,
            check_count=check_count,
            revision_count=revision_count,
            upgraded_from_simple=self._upgraded_from_simple,
            frozen_content=clarification.question,
            frozen_missing_information=tuple(
                clarification.missing_information
            ),
        )
        _ISSUED_RELEASES[self._run_id] = clarification_binding
        return clarification_binding

    # ------------------------------------------------------------------
    # 核查、核对与记录
    # ------------------------------------------------------------------

    async def _check_once(self, snapshot: PendingCandidateSnapshot) -> CheckOutcome:
        checker = IndependentChecker(
            mode=self._mode,
            snapshot=snapshot,
            policy=self._checker_policy,
            run_id=self._run_id,
            budget=self._budget,
            executor=self._executor,
            model_client=self._checker_client,
        )
        self._checkers.append(checker)
        return await checker.check()

    def _emit_stage_fact(self, role: str, stage: str, status: str) -> None:
        callback = self._on_stage_fact
        if callback is not None:
            callback(role, stage, status)

    def _loop_binding(self) -> AgentLoopBinding:
        return self._loop.trusted_run_binding()

    def _record_segment(self, result: AgentLoopCandidateResult) -> None:
        """loop 的调用记录是累计式：按前缀性质只取增量，破坏前缀即内部不一致。"""
        records = tuple(result.call_records)
        prefix = self._loop_records
        if records[: len(prefix)] != prefix:
            _fail("controller_records_inconsistent")
        self._loop_records = records
        self._all_records.extend(records[len(prefix):])

    def _check_seal_target(self, snapshot: PendingCandidateSnapshot) -> None:
        self._seal_target = (snapshot.candidate_generation, snapshot.candidate_id)

    def _cross_check(self, check: object, snapshot: PendingCandidateSnapshot) -> None:
        """交叉核对：结论必须是三种受控类型，且与当前运行和当前候选严格同源。"""
        if not isinstance(
            check, (CheckApprovedResult, CheckRevisionResult, CheckClarificationResult)
        ):
            _fail("controller_check_result_mismatch")
        if (
            check.run_id != self._run_id
            or check.candidate_generation != snapshot.candidate_generation
            or check.candidate_id != snapshot.candidate_id
        ):
            _fail("controller_check_result_mismatch")

    def _release(
        self,
        result: AgentLoopCandidateResult,
        check: CheckOutcome,
        *,
        snapshot: PendingCandidateSnapshot,
    ) -> tuple[ReleasedAnswer, str]:
        """发布前的护栏：身份、确定性诊断一致性与生命周期复查。

        本护栏**不按结论类型分支**：类型同源由 ``_cross_check`` 负责；这里只核对
        运行身份、程序记录与生命周期，避免把"结论类型"偷偷当成放行条件。
        """
        # 发布核对：结果携带的候选内容与"实际受检的那一份"必须是同一份内容。
        #
        # 结果里的候选是程序从权威规范文本生成的新副本；指纹自校验拦下"结果对象被
        # 外部篡改"，与快照指纹的比较拦下"发布旧候选/别的候选"。发布出去的是重新
        # 物化的新副本，之后外部改 `result.candidate` 也影响不了已发布内容。
        result_canonical = freeze_candidate_text(result.candidate)
        if (
            candidate_content_fingerprint(result_canonical)
            != result.candidate_fingerprint
            or result.candidate_fingerprint != snapshot.candidate_fingerprint
        ):
            _fail("controller_check_result_mismatch")

        diagnostics = check.deterministic
        if diagnostics.declarations > 0:
            if (
                not diagnostics.executed
                or diagnostics.failed_items != 0
                or diagnostics.matched_items != diagnostics.declarations
            ):
                _fail("controller_check_result_mismatch")
        elif diagnostics.executed:
            _fail("controller_check_result_mismatch")
        binding = self._loop_binding()
        if binding.stage != "candidate_pending_check" or binding.sealed:
            _fail("controller_stage_invalid")
        answer = ReleasedAnswer(
            run_id=self._run_id,
            candidate_generation=snapshot.candidate_generation,
            candidate_id=snapshot.candidate_id,
            candidate=materialize_candidate(result_canonical),
            used_skills=tuple(result.used_skills),
            path="upgraded" if self._upgraded_from_simple else "direct",
            upgraded_from_simple=self._upgraded_from_simple,
            deterministic=diagnostics,
            evidence_ids=tuple(result.evidence_ids),
            call_records=tuple(self._all_records),
            budget_snapshot=self._budget.snapshot(),
        )
        return answer, result.candidate_fingerprint

    # ------------------------------------------------------------------
    # 收口：封存借用候选、关闭自建 checker、取消路径
    # ------------------------------------------------------------------

    def _seal_borrowed(
        self, error: BaseException | None
    ) -> RevisionControllerError | None:
        """同步封存借用的 loop：只置它的封存标记，不调用它的 ``aclose``。

        只有"明确已关闭"（``agent_loop_closed``，借用实例真实不可恢复）才允许按原
        卡片保留原异常继续收口；其余封存失败一律返回固定受控错误，由调用方以
        ``controller_seal_failed`` 报告，绝不伪称已封存。封存失败不影响随后的
        自建 checker 关闭（清理照做）。
        """
        target = self._seal_target
        if target is None:
            return None
        try:
            self._loop.seal_candidate(
                candidate_generation=target[0], candidate_id=target[1]
            )
            self._sealed = True
            return None
        except AgentLoopError as exc:
            self._seal_diagnostics.append(f"seal_failed:{exc.code}")
            if self._sealed or exc.code == "agent_loop_closed":
                # 已封存（幂等路径）或借用实例已关闭：都不是"封存失败"。
                _ = error
                return None

        # 目标可能已被推进（例如上一段恢复成功后旧候选作废）：以实例当前待核查的
        # 候选为准再封存一次——封存的语义是"当前候选不能再被恢复"。
        try:
            current = self._loop.pending_check_snapshot()
        except AgentLoopError as exc:
            self._seal_diagnostics.append(f"seal_current_unavailable:{exc.code}")
            if exc.code in ("agent_loop_closed", "agent_resume_not_allowed"):
                # 已关闭或阶段已终止（失败/补问/已封存）：候选本来就不可恢复，
                # 不是"封存失败"，按原异常继续收口。
                return None
            return RevisionControllerError(
                _MESSAGES["controller_seal_failed"], code="controller_seal_failed"
            )
        if (current.candidate_generation, current.candidate_id) == target:
            # 当前候选就是刚才封存失败的那一个：绝不伪称已封存。
            return RevisionControllerError(
                _MESSAGES["controller_seal_failed"],
                code="controller_seal_failed",
            )
        try:
            self._loop.seal_candidate(
                candidate_generation=current.candidate_generation,
                candidate_id=current.candidate_id,
            )
        except AgentLoopError as exc:
            self._seal_diagnostics.append(f"seal_failed:{exc.code}")
            return RevisionControllerError(
                _MESSAGES["controller_seal_failed"],
                code="controller_seal_failed",
            )
        self._seal_target = (current.candidate_generation, current.candidate_id)
        self._sealed = True
        return None

    async def _close_owned_checkers(self) -> None:
        """关闭**全部**自建 checker：先全部启动，再一次有界等待。

        逐个串行等待会在第一个对象上被取消时漏掉后面的对象，因此这里先为每个对象
        创建关闭任务并登记归属（迟到结果只回收），再统一做固定上限的等待；任何一个
        失败或被取消都不影响其余对象，到限未退出的保留归属并如实登记。
        """
        tasks: list[asyncio.Task[object]] = []
        for checker in self._checkers:
            task = asyncio.ensure_future(checker.aclose())
            self._owned_tasks.add(task)
            task.add_done_callback(self._reclaim_owned)
            tasks.append(task)
        if not tasks:
            return

        done, pending = await asyncio.wait(
            set(tasks), timeout=_TEARDOWN_LIMIT_SECONDS
        )
        for task in done:
            self._reclaim_owned(task)
            if task.cancelled():
                self._seal_diagnostics.append("checker_close_cancelled")
                continue
            failure = task.exception()
            if failure is not None:
                self._seal_diagnostics.append(
                    f"checker_close_failed:{type(failure).__name__}"
                )
        if pending:
            # 到限仍未退出：保留归属（迟到结果只回收），如实登记，不无界等待。
            self._seal_diagnostics.append("checker_close_bounded")

    def _reclaim_owned(self, task: asyncio.Task[object]) -> None:
        """回收在册任务：撤销登记并取走结果或异常（迟到结果不进入任何行动）。"""
        self._owned_tasks.discard(task)
        if task.cancelled():
            return
        try:
            task.exception()
        except Exception:
            pass

    async def _guarded(self, awaitable: Awaitable[_R]) -> _R:
        """控制器自己的等待出口：外部取消时按既有约定幂等关闭同一预算后原样传播。

        正常路径不关闭共享预算、执行器、连接或调用层；这里的关闭只发生在**取消**
        路径，且与内层各组件各自的取消收口幂等共存。
        """
        try:
            return await awaitable
        except asyncio.CancelledError:
            try:
                self._budget.close()
            except Exception:
                pass
            raise
