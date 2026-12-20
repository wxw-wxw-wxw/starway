"""双路径任务 6：运行内结构化工作状态（绑定、原子替换、容量与释放）。

状态对象绑定唯一运行编号、同一预算实例与同一执行器；一次更新在总剩余时限内
串行完成"独立重校验 → 逐条引用读取 → 渲染估算 → 终态复查 → 一次提交"，
任何失败都不发布半快照。引用读取只读既有登记，不重跑工具、不新增工具尝试；
方法/策略来源不得作为事实引用。关闭只释放本状态持有的内容，不关闭共享预算、
执行器或连接；已发出的冻结副本如实保留、不撤回。

时限与取消语义：总时限在同一任务内用 `asyncio.timeout()` 包住"锁等待 + 引用
读取 + 渲染"，只有该上下文管理器的 `expired()` 为真才按终态改判；依赖自己
提前抛出的 `TimeoutError` 原样传播。取消区分两个阶段——仍在排队等待锁时被
取消，不关闭共享预算、也不影响已持锁执行的更新；已持锁执行阶段被取消，
关闭同一预算并把取消信号原样传下去。
"""

from __future__ import annotations

import asyncio
from dataclasses import dataclass, field
from typing import NoReturn
from uuid import UUID

from agent.dual_path.budget import RunBudget, RunBudgetError
from agent.dual_path.tool_executor import ReadOnlyToolExecutor
from agent.dual_path.tool_types import SKILL_SOURCE_TYPE, ToolEvidence
from agent.dual_path.types import WorkingUpdate
from services.token_budget import estimate_text_tokens

WORKING_STATE_TARGET_TOKENS = 2000
WORKING_STATE_HARD_TOKENS = 3000

_SECTION_FACTS = "当前工作事实（模型主张，未经核查）"
_SECTION_QUESTIONS = "待解决问题"
_SECTION_METHOD = "方法与探索"
_NO_EVIDENCE_LABEL = "无引用"


class WorkingStateError(ValueError):
    """工作状态固定错误：只携带固定码与安全中文消息，不含正文。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


@dataclass(frozen=True)
class WorkingFactSnapshot:
    """冻结的单条工作事实：正文不进默认 repr，引用编号为元组。"""

    fact: str = field(repr=False)
    evidence_ids: tuple[str, ...] = ()


@dataclass(frozen=True)
class WorkingStateSnapshot:
    """冻结的工作状态快照：内容字段不进默认 repr。"""

    run_id: UUID
    facts: tuple[WorkingFactSnapshot, ...]
    open_questions: tuple[str, ...] = field(repr=False)
    method_adjustments: tuple[str, ...] = field(repr=False)
    evidence_ids: tuple[str, ...]
    rendered_text: str = field(repr=False)
    estimated_tokens: int
    within_target: bool


def _render(
    facts: tuple[WorkingFactSnapshot, ...],
    open_questions: tuple[str, ...],
    method_adjustments: tuple[str, ...],
) -> str:
    """固定分节渲染：事实标注"模型主张、未经核查"，引用编号随正文保留。"""
    lines: list[str] = []
    if facts:
        lines.append(_SECTION_FACTS)
        for index, fact in enumerate(facts, start=1):
            references = "、".join(fact.evidence_ids) or _NO_EVIDENCE_LABEL
            lines.append(f"{index}. {fact.fact}（引用：{references}）")
    if open_questions:
        lines.append(_SECTION_QUESTIONS)
        for index, question in enumerate(open_questions, start=1):
            lines.append(f"{index}. {question}")
    if method_adjustments:
        lines.append(_SECTION_METHOD)
        for index, adjustment in enumerate(method_adjustments, start=1):
            lines.append(f"{index}. {adjustment}")
    return "\n".join(lines)


@dataclass
class _LockPhase:
    """锁阶段标记：排队等待中与已持锁执行的取消语义不同，只有后者关预算。"""

    held: bool = False


class RunWorkingState:
    """同一运行的工作状态：绑定校验、串行原子替换、容量硬限与幂等关闭。"""

    def __init__(
        self,
        *,
        run_id: UUID,
        budget: RunBudget,
        executor: ReadOnlyToolExecutor,
    ) -> None:
        if type(run_id) is not UUID:
            raise ValueError("运行编号必须是 UUID")
        if not isinstance(budget, RunBudget):
            raise ValueError("预算必须是运行预算实例")
        if not isinstance(executor, ReadOnlyToolExecutor):
            raise ValueError("执行器必须是只读工具执行器")
        binding = executor.trusted_run_binding()
        if binding.run_id != run_id or binding.budget is not budget:
            raise WorkingStateError(
                "工作状态必须绑定同一运行与同一预算实例",
                code="working_state_binding_mismatch",
            )
        self._run_id = run_id
        self._budget = budget
        self._executor = executor
        self._lock = asyncio.Lock()
        self._closed = False
        self._snapshot: WorkingStateSnapshot | None = self._empty_snapshot()

    # ------------------------------------------------------------------
    # 对外接口
    # ------------------------------------------------------------------

    async def apply_update(self, update: WorkingUpdate) -> WorkingStateSnapshot:
        """提交一次工作状态更新；失败不改变已发布快照。"""
        if type(update) is not WorkingUpdate:
            raise ValueError("工作状态更新必须是 WorkingUpdate")
        self._raise_if_unusable()
        locked = _LockPhase()
        timeout_cm = asyncio.timeout(self._seconds_remaining())
        try:
            async with timeout_cm:
                return await self._apply_serialized(update, locked)
        except TimeoutError:
            if not timeout_cm.expired():
                # 依赖自己提前抛出的超时：不属于本轮期限，原样传播、不按终态改判。
                raise
            self._raise_deadline_reached()
        except asyncio.CancelledError:
            # 已持锁执行阶段被取消：关闭同一预算再原样传播；
            # 仍在排队等待锁时被取消：不关闭预算，正在执行的更新不受影响。
            if locked.held:
                self._close_budget_on_cancel()
            raise

    async def snapshot(self) -> WorkingStateSnapshot:
        """读取当前冻结快照：不取锁、不读取证据、不改变状态。

        预算终态、本状态关闭与执行器关闭都拒绝新读取；执行器关闭不销毁
        此前已发出的冻结副本（外部仍可读），但不得再由此重新读取。
        """
        self._raise_if_unusable()
        current = self._snapshot
        if current is None:
            # 关闭竞态兜底：关闭后不再持有、不再发布。
            raise WorkingStateError(
                "工作状态已关闭，不再接受读取或更新", code="working_state_closed"
            )
        return current

    async def aclose(self) -> None:
        """幂等关闭：置关闭标记并释放内部临时内容；不关闭共享预算与执行器。

        关闭不等在途更新：在途更新在下一个检查点失败，晚到结果零提交；
        aclose 之前已返回的外部快照无法撤回，本状态只能保证"不再持有、不再发布"。
        """
        self._closed = True
        self._snapshot = None

    # ------------------------------------------------------------------
    # 内部：时限、终态与串行提交
    # ------------------------------------------------------------------

    async def _apply_serialized(
        self, update: WorkingUpdate, locked: _LockPhase
    ) -> WorkingStateSnapshot:
        async with self._lock:
            locked.held = True  # 持锁执行阶段开始：此后取消按"活跃"语义处理
            self._raise_if_unusable()  # 锁内复查
            validated = WorkingUpdate.model_validate(update.model_dump())
            facts = tuple(
                WorkingFactSnapshot(
                    fact=fact.fact, evidence_ids=tuple(fact.evidence_ids)
                )
                for fact in validated.facts
            )
            open_questions = tuple(validated.open_questions)
            method_adjustments = tuple(validated.method_adjustments)
            evidence_ids = _collect_evidence_ids(facts)
            await self._validate_references(facts)

            rendered = _render(facts, open_questions, method_adjustments)
            estimated = estimate_text_tokens(rendered)
            if estimated > WORKING_STATE_HARD_TOKENS:
                raise WorkingStateError(
                    "工作状态超过容量硬上限，本次更新未提交",
                    code="working_state_too_large",
                )
            self._raise_if_unusable()  # 最后运行检查
            snapshot = WorkingStateSnapshot(
                run_id=self._run_id,
                facts=facts,
                open_questions=open_questions,
                method_adjustments=method_adjustments,
                evidence_ids=evidence_ids,
                rendered_text=rendered,
                estimated_tokens=estimated,
                within_target=estimated <= WORKING_STATE_TARGET_TOKENS,
            )
            self._snapshot = snapshot
            return snapshot

    async def _validate_references(
        self, facts: tuple[WorkingFactSnapshot, ...]
    ) -> None:
        """逐条读取引用证据：未知/跨运行原样拒绝；策略来源一律不得作为事实引用。"""
        cache: dict[str, ToolEvidence] = {}
        for fact in facts:
            for evidence_id in fact.evidence_ids:
                evidence = cache.get(evidence_id)
                if evidence is None:
                    evidence = await self._executor.read_evidence(evidence_id)
                    cache[evidence_id] = evidence
                for source in evidence.sources:
                    if source.kind == "skill" or source.source_type == SKILL_SOURCE_TYPE:
                        raise WorkingStateError(
                            "工作状态不得引用方法/策略来源，请改为引用事实证据",
                            code="working_state_skill_reference",
                        )

    def _empty_snapshot(self) -> WorkingStateSnapshot:
        return WorkingStateSnapshot(
            run_id=self._run_id,
            facts=(),
            open_questions=(),
            method_adjustments=(),
            evidence_ids=(),
            rendered_text="",
            estimated_tokens=0,
            within_target=True,
        )

    def _raise_if_unusable(self) -> None:
        """入口与发布前的统一终态检查：预算终态 → 本状态关闭 → 执行器关闭。"""
        self._check_run_state()
        if self._closed:
            raise WorkingStateError(
                "工作状态已关闭，不再接受读取或更新", code="working_state_closed"
            )
        if self._executor.trusted_run_binding().closed:
            raise WorkingStateError(
                "运行执行器已关闭，工作状态不可读也不可更新",
                code="working_state_closed",
            )

    def _check_run_state(self) -> None:
        snapshot = self._budget.snapshot()
        if snapshot.closed_reason == "token_overdrawn":
            raise RunBudgetError(
                "运行预算已因 token 超限锁定，禁止工作状态更新",
                code="token_overdrawn",
            )
        if snapshot.closed_reason is not None:
            raise RunBudgetError(
                "运行预算已关闭，禁止工作状态更新", code="budget_closed"
            )
        if snapshot.seconds_remaining <= 0:
            raise RunBudgetError("已到达运行截止时间", code="deadline_reached")

    def _seconds_remaining(self) -> float:
        self._check_run_state()
        return self._budget.snapshot().seconds_remaining

    def _raise_deadline_reached(self) -> NoReturn:
        """总时限到达：关闭与超限优先按各自终态报告，否则按 deadline_reached。"""
        self._check_run_state()
        raise RunBudgetError("已到达运行截止时间", code="deadline_reached")

    def _close_budget_on_cancel(self) -> None:
        """活跃更新被取消：关闭同一预算再传播原取消信号；收口异常不覆盖取消。"""
        try:
            self._budget.close()
        except Exception:
            pass


def _collect_evidence_ids(
    facts: tuple[WorkingFactSnapshot, ...],
) -> tuple[str, ...]:
    """全局引用编号：稳定去重，保留首次出现顺序；逐条事实内保持原序。"""
    collected: list[str] = []
    for fact in facts:
        for evidence_id in fact.evidence_ids:
            if evidence_id not in collected:
                collected.append(evidence_id)
    return tuple(collected)