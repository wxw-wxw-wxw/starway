"""双路径任务 6：运行内结构化工作状态（绑定、冻结、原子替换、证据校验、容量与释放）。

全部用例纯内存、无网络、无模型、不读环境、不写数据库；证据来自真实执行器登记的真实
记录（calculate/load_skill），不复制第二套证据仓库。时序用例用事件与可控时钟，无随机 sleep。
"""

import asyncio
import dataclasses
from dataclasses import dataclass
from uuid import uuid4

import pytest

from agent.dual_path.budget import RunBudget, RunBudgetError, RunBudgetLimits
from agent.dual_path.context_state import (
    RunWorkingState,
    WorkingStateError,
    WorkingStateSnapshot,
)
from agent.dual_path.skills import RunSkillState
from agent.dual_path.tool_executor import ReadOnlyToolExecutor, ToolDependencies
from agent.dual_path.tool_types import (
    SKILL_SOURCE_TYPE,
    ToolEvidence,
    ToolReadError,
    ToolSource,
    TrustedToolContext,
)
from agent.dual_path.types import ToolCallIntent, WorkingFact, WorkingUpdate
from services.token_budget import estimate_text_tokens

# ---------------------------------------------------------------------------
# 共同构造
# ---------------------------------------------------------------------------


class _Clock:
    def __init__(self, now: float = 0.0) -> None:
        self.now = now

    def __call__(self) -> float:
        return self.now


def _context(**overrides: object) -> TrustedToolContext:
    values: dict[str, object] = {
        "user_id": uuid4(),
        "conversation_id": uuid4(),
        "run_id": uuid4(),
        "request_id": "req-0600",
        "personalization_enabled": True,
        "memory_search_mode": "auto",
        "subject": "math",
        "education_stage": "junior",
        "excluded_source_ids": (),
        "excluded_ranges": (),
        "authorized_course_ids": frozenset(),
    }
    values.update(overrides)
    return TrustedToolContext(**values)  # type: ignore[arg-type]


def _budget(
    *, deadline: float = 1000.0, clock: object = None, **limit_overrides: int
) -> RunBudget:
    limits: dict[str, int] = {
        "max_solver_turns": 12,
        "max_model_requests": 18,
        "max_tool_calls": 20,
        "max_verification_turns": 3,
        "max_total_tokens": 120_000,
    }
    limits.update(limit_overrides)
    return RunBudget(
        deadline=deadline,
        limits=RunBudgetLimits(**limits),  # type: ignore[arg-type]
        monotonic_clock=clock if callable(clock) else (lambda: 0.0),
    )


def _intent(tool_name: str, arguments: dict[str, object]) -> ToolCallIntent:
    return ToolCallIntent(tool_name=tool_name, arguments=arguments)  # type: ignore[arg-type]


def _executor(
    *,
    context: TrustedToolContext,
    budget: RunBudget,
    skill_state: object = None,
) -> ReadOnlyToolExecutor:
    return ReadOnlyToolExecutor(
        context=context,
        budget=budget,
        dependencies=ToolDependencies(skill_state=skill_state),
    )


@dataclass(frozen=True)
class _Harness:
    context: TrustedToolContext
    budget: RunBudget
    executor: ReadOnlyToolExecutor
    state: RunWorkingState


def _harness(
    *,
    deadline: float = 1000.0,
    clock: object = None,
    skill_state: object = None,
    context: TrustedToolContext | None = None,
) -> _Harness:
    context = context if context is not None else _context()
    budget = _budget(deadline=deadline, clock=clock)
    executor = _executor(context=context, budget=budget, skill_state=skill_state)
    state = RunWorkingState(run_id=context.run_id, budget=budget, executor=executor)
    return _Harness(context=context, budget=budget, executor=executor, state=state)


async def _register_calc_evidence(
    executor: ReadOnlyToolExecutor, expression: str = "x+1"
) -> str:
    observation = await executor.execute(
        _intent("calculate", {"tasks": [{"operation": "simplify", "expression": expression}]}),
        purpose="work",
    )
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    return observation.evidence_id


async def _register_skill_evidence(
    executor: ReadOnlyToolExecutor, skill_id: str = "algebra"
) -> str:
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": skill_id}), purpose="work"
    )
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    return observation.evidence_id


def _assert_snapshot_unchanged(
    before: WorkingStateSnapshot, after: WorkingStateSnapshot
) -> None:
    """逐字段核对旧快照未变：任何一次失败提交都不得发布半快照。"""
    assert after.run_id == before.run_id
    assert after.facts == before.facts
    assert after.open_questions == before.open_questions
    assert after.method_adjustments == before.method_adjustments
    assert after.evidence_ids == before.evidence_ids
    assert after.rendered_text == before.rendered_text
    assert after.estimated_tokens == before.estimated_tokens
    assert after.within_target == before.within_target


# ---------------------------------------------------------------------------
# 绑定与不可变
# ---------------------------------------------------------------------------


def test_binding_requires_same_run_id_and_same_budget_object() -> None:
    context = _context()
    budget = _budget()
    executor = _executor(context=context, budget=budget)

    with pytest.raises(WorkingStateError) as wrong_run:
        RunWorkingState(run_id=uuid4(), budget=budget, executor=executor)
    assert wrong_run.value.code == "working_state_binding_mismatch"

    other_budget = _budget()  # 上限数字完全相同，但不是同一对象
    with pytest.raises(WorkingStateError) as wrong_budget:
        RunWorkingState(run_id=context.run_id, budget=other_budget, executor=executor)
    assert wrong_budget.value.code == "working_state_binding_mismatch"

    ok = RunWorkingState(run_id=context.run_id, budget=budget, executor=executor)
    assert ok is not None


def test_constructor_type_guards() -> None:
    context = _context()
    budget = _budget()
    executor = _executor(context=context, budget=budget)
    with pytest.raises(ValueError):
        RunWorkingState(  # type: ignore[arg-type]
            run_id=str(context.run_id), budget=budget, executor=executor
        )
    with pytest.raises(ValueError):
        RunWorkingState(  # type: ignore[arg-type]
            run_id=context.run_id, budget=budget, executor=object()
        )


@pytest.mark.asyncio
async def test_working_states_are_isolated_between_runs() -> None:
    harness_a = _harness()
    harness_b = _harness()

    await harness_a.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="只属于运行 A")])
    )
    snapshot_b = await harness_b.state.snapshot()
    assert snapshot_b.facts == ()
    assert snapshot_b.rendered_text == ""
    # 关闭 A 不影响 B 的可用性与内容（只释放本状态）。
    await harness_a.state.aclose()
    assert (await harness_b.state.snapshot()).estimated_tokens == 0
    assert harness_a.executor is not harness_b.executor


@pytest.mark.asyncio
async def test_frozen_snapshot_ignores_later_mutation_of_source_objects() -> None:
    harness = _harness()
    update = WorkingUpdate(
        facts=[WorkingFact(fact="原始事实 x ≠ 0")],
        open_questions=["是否需要讨论边界"],
    )
    first = await harness.state.apply_update(update)
    # 构造成功后原地修改来源对象：事实正文、列表追加都不影响已冻结快照。
    update.facts[0].fact = "被改写的事实"
    update.facts.append(WorkingFact(fact="追加的新事实"))
    update.open_questions.append("追加的问题")

    again = await harness.state.snapshot()
    assert first == again
    assert again.facts[0].fact == "原始事实 x ≠ 0"
    assert again.open_questions == ("是否需要讨论边界",)


@pytest.mark.asyncio
async def test_fabricated_update_is_revalidated_and_old_snapshot_unchanged() -> None:
    harness = _harness()
    before = await harness.state.apply_update(WorkingUpdate(facts=[WorkingFact(fact="已提交事实")]))

    # model_construct 绕过构造期校验：伪造空事实与重复引用都必须在提交前被独立重校验拒绝。
    fabricated_empty = WorkingUpdate.model_construct(
        facts=[WorkingFact.model_construct(fact="   ", evidence_ids=[])]
    )
    with pytest.raises(ValueError):
        await harness.state.apply_update(fabricated_empty)
    _assert_snapshot_unchanged(before, await harness.state.snapshot())

    fabricated_duplicate = WorkingUpdate.model_construct(
        facts=[
            WorkingFact.model_construct(
                fact="重复引用的伪造更新", evidence_ids=["ev-x", "ev-x"]
            )
        ]
    )
    with pytest.raises(ValueError):
        await harness.state.apply_update(fabricated_duplicate)
    _assert_snapshot_unchanged(before, await harness.state.snapshot())

    fabricated_all_empty = WorkingUpdate.model_construct(
        facts=[], open_questions=[], method_adjustments=[]
    )
    with pytest.raises(ValueError):
        await harness.state.apply_update(fabricated_all_empty)
    _assert_snapshot_unchanged(before, await harness.state.snapshot())

    with pytest.raises(ValueError):
        await harness.state.apply_update(object())  # type: ignore[arg-type]
    _assert_snapshot_unchanged(before, await harness.state.snapshot())


# ---------------------------------------------------------------------------
# 状态语义：替换、去重、容量边界与渲染一致
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_update_replaces_instead_of_accumulating() -> None:
    harness = _harness()
    await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="第一次的事实")], open_questions=["旧问题"])
    )
    replaced = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="第二次的事实")])
    )
    assert [fact.fact for fact in replaced.facts] == ["第二次的事实"]
    assert replaced.open_questions == ()
    assert "第一次的事实" not in replaced.rendered_text
    assert "旧问题" not in replaced.rendered_text


@pytest.mark.asyncio
async def test_evidence_ids_deduplicate_stably_and_keep_per_fact_order() -> None:
    harness = _harness()
    first = await _register_calc_evidence(harness.executor, "x+1")
    second = await _register_calc_evidence(harness.executor, "y+2")

    snapshot = await harness.state.apply_update(
        WorkingUpdate(
            facts=[
                WorkingFact(fact="事实一", evidence_ids=[second, first]),
                WorkingFact(fact="事实二", evidence_ids=[first, second]),
            ]
        )
    )
    assert snapshot.evidence_ids == (second, first)  # 稳定去重：保留首次出现顺序
    assert snapshot.facts[0].evidence_ids == (second, first)
    assert snapshot.facts[1].evidence_ids == (first, second)  # 逐条保序，不去重重排


@pytest.mark.asyncio
async def test_within_target_flag_and_render_labels() -> None:
    harness = _harness()
    snapshot = await harness.state.apply_update(
        WorkingUpdate(
            facts=[WorkingFact(fact="定义域 x ≠ 0，单位 km/h，数值 3.14")],
            open_questions=["是否需要讨论边界情形"],
            method_adjustments=["改用分类讨论，原因：绝对值"],
        )
    )
    assert snapshot.within_target is True
    assert snapshot.estimated_tokens == estimate_text_tokens(snapshot.rendered_text)
    assert snapshot.estimated_tokens <= 2000
    # 渲染标题按修订：模型主张、未经核查；引用存在只证明可追溯。
    assert "当前工作事实（模型主张，未经核查）" in snapshot.rendered_text
    assert "定义域 x ≠ 0，单位 km/h，数值 3.14" in snapshot.rendered_text
    assert "是否需要讨论边界情形" in snapshot.rendered_text
    assert "改用分类讨论，原因：绝对值" in snapshot.rendered_text


@pytest.mark.asyncio
async def test_boundary_3000_tokens_passes() -> None:
    """正向对照：恰为 3000 完整渲染估算时保留完整并给出超软限指标。"""
    harness = _harness()
    # 单条事实上限 1000 字符，用四条事实分摊到 3000 估算；数值全用字面量，
    # 不引用常量，反证补丁改动常量时本用例仍按 3000 判定。
    probe = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="a") for _ in range(4)])
    )
    overhead = probe.estimated_tokens - 4  # 四条单字符事实渲染的非正文开销

    filler = 3000 - overhead - 740 * 3
    assert 0 <= filler <= 1000
    snapshot = await harness.state.apply_update(
        WorkingUpdate(
            facts=[WorkingFact(fact="字" * 740) for _ in range(3)]
            + [WorkingFact(fact="字" * filler)]
        )
    )
    assert snapshot.estimated_tokens == 3000
    assert snapshot.within_target is False
    assert "字" * filler in snapshot.rendered_text


@pytest.mark.asyncio
async def test_boundary_3001_tokens_rejected_and_old_snapshot_unchanged() -> None:
    """硬限单点锚点：3001 更新必须拒绝，且旧快照逐字段不变、不发布超限状态。"""
    harness = _harness()
    probe = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="a") for _ in range(4)])
    )
    overhead = probe.estimated_tokens - 4
    before = await harness.state.snapshot()

    rejected_filler = 3001 - overhead - 740 * 3
    assert 0 <= rejected_filler <= 1000
    with pytest.raises(WorkingStateError) as failure:
        await harness.state.apply_update(
            WorkingUpdate(
                facts=[WorkingFact(fact="字" * 740) for _ in range(3)]
                + [WorkingFact(fact="字" * rejected_filler)]
            )
        )
    assert failure.value.code == "working_state_too_large"
    assert "字" not in str(failure.value)
    _assert_snapshot_unchanged(before, await harness.state.snapshot())


@pytest.mark.asyncio
async def test_repr_hides_content_fields() -> None:
    harness = _harness()
    markup = "SENSITIVE-WORKING-CONTENT-MARKER"
    snapshot = await harness.state.apply_update(
        WorkingUpdate(
            facts=[WorkingFact(fact=markup)],
            open_questions=[f"{markup}-问题"],
            method_adjustments=[f"{markup}-调整"],
        )
    )
    assert markup not in repr(snapshot)
    assert markup not in repr(snapshot.facts[0])
    # open_questions / method_adjustments / rendered_text 是字段级 repr=False：
    # 快照自身的 repr 连字段名都不出现（元组自身的 repr 不属于本层承诺）。
    assert "open_questions" not in repr(snapshot)
    assert "rendered_text" not in repr(snapshot)


# === 生命周期组 ===


def _blocked_read(
    harness: _Harness, monkeypatch: pytest.MonkeyPatch
) -> tuple[asyncio.Event, asyncio.Event]:
    """把证据读取换成可控阻塞：标记已开始、可释放，释放后仍走真实读取。"""
    started = asyncio.Event()
    release = asyncio.Event()
    original = harness.executor.read_evidence

    async def blocked(evidence_id: str) -> ToolEvidence:
        started.set()
        await release.wait()
        return await original(evidence_id)

    monkeypatch.setattr(harness.executor, "read_evidence", blocked)
    return started, release


@pytest.mark.asyncio
async def test_deadline_covers_reference_reads(monkeypatch: pytest.MonkeyPatch) -> None:
    harness = _harness(deadline=0.05)
    evidence = await _register_calc_evidence(harness.executor)
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )
    _started, release = _blocked_read(harness, monkeypatch)

    with pytest.raises(RunBudgetError) as failure:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="在途更新", evidence_ids=[evidence])])
        )
    assert failure.value.code == "deadline_reached"
    release.set()
    _assert_snapshot_unchanged(before, await harness.state.snapshot())


@pytest.mark.asyncio
async def test_lock_wait_is_bounded_by_deadline(monkeypatch: pytest.MonkeyPatch) -> None:
    harness = _harness(deadline=0.05)
    evidence = await _register_calc_evidence(harness.executor)
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )
    started, release = _blocked_read(harness, monkeypatch)
    in_flight = asyncio.create_task(
        harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="在途更新", evidence_ids=[evidence])])
        )
    )
    try:
        await asyncio.wait_for(started.wait(), timeout=1.0)
        with pytest.raises(RunBudgetError) as failure:
            await harness.state.apply_update(
                WorkingUpdate(facts=[WorkingFact(fact="排队更新")])
            )
        assert failure.value.code == "deadline_reached"  # 锁等待到期，不无限等待
        # 总时限同样包住在途更新：它自行按期限结束，不无限等待、不提交。
        with pytest.raises(RunBudgetError) as in_flight_failure:
            await in_flight
        assert in_flight_failure.value.code == "deadline_reached"
    finally:
        release.set()
    # 期限终态：本次更新未提交，旧快照逐字段不变；期限到时不额外关闭预算。
    _assert_snapshot_unchanged(before, await harness.state.snapshot())
    assert harness.budget.snapshot().is_closed is False


@pytest.mark.asyncio
async def test_dependency_bare_timeout_is_not_masked_as_deadline(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    harness = _harness()
    evidence = await _register_calc_evidence(harness.executor)
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )

    async def broken(evidence_id: str) -> ToolEvidence:
        raise TimeoutError("依赖提前超时")

    monkeypatch.setattr(harness.executor, "read_evidence", broken)
    with pytest.raises(TimeoutError) as failure:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="在途更新", evidence_ids=[evidence])])
        )
    assert not isinstance(failure.value, RunBudgetError)
    assert not isinstance(failure.value, WorkingStateError)
    _assert_snapshot_unchanged(before, await harness.state.snapshot())
    assert harness.budget.snapshot().is_closed is False


@pytest.mark.asyncio
async def test_cancellation_closes_shared_budget_and_propagates(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    harness = _harness()
    evidence = await _register_calc_evidence(harness.executor)
    started, release = _blocked_read(harness, monkeypatch)
    task = asyncio.create_task(
        harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="在途更新", evidence_ids=[evidence])])
        )
    )
    await asyncio.wait_for(started.wait(), timeout=1.0)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    release.set()
    snapshot = harness.budget.snapshot()
    assert snapshot.is_closed is True
    assert snapshot.closed_reason == "closed"
    with pytest.raises(RunBudgetError) as closed:
        await harness.state.apply_update(WorkingUpdate(facts=[WorkingFact(fact="取消后的更新")]))
    assert closed.value.code == "budget_closed"
    with pytest.raises(RunBudgetError):
        await harness.state.snapshot()


@pytest.mark.asyncio
async def test_aclose_is_idempotent_and_releases_only_own_state() -> None:
    harness = _harness()
    evidence = await _register_calc_evidence(harness.executor)
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="关闭前事实", evidence_ids=[evidence])])
    )
    await harness.state.aclose()
    await harness.state.aclose()  # 幂等
    with pytest.raises(WorkingStateError) as closed:
        await harness.state.apply_update(WorkingUpdate(facts=[WorkingFact(fact="关闭后的更新")]))
    assert closed.value.code == "working_state_closed"
    with pytest.raises(WorkingStateError) as closed_read:
        await harness.state.snapshot()
    assert closed_read.value.code == "working_state_closed"
    # 已发出的冻结副本如实保留、内容仍可读；不关闭共享预算与执行器。
    assert before.facts[0].fact == "关闭前事实"
    assert harness.budget.snapshot().is_closed is False
    assert (await harness.executor.read_evidence(evidence)).evidence_id == evidence
    observation = await harness.executor.execute(
        _intent("calculate", {"tasks": [{"operation": "simplify", "expression": "x+1"}]}),
        purpose="work",
    )
    assert observation.status == "ok"


@pytest.mark.asyncio
async def test_late_result_after_state_close_is_not_published(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    harness = _harness()
    evidence = await _register_calc_evidence(harness.executor)
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )
    started, release = _blocked_read(harness, monkeypatch)
    task = asyncio.create_task(
        harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="晚到更新", evidence_ids=[evidence])])
        )
    )
    await asyncio.wait_for(started.wait(), timeout=1.0)
    await harness.state.aclose()  # 关闭不等在途：立即标记
    release.set()  # 晚到的读取随后完成
    with pytest.raises(WorkingStateError) as failure:
        await task
    assert failure.value.code == "working_state_closed"  # 晚到结果零提交
    assert before.facts[0].fact == "已提交事实"  # 完成的冻结旧副本不撤回


@pytest.mark.asyncio
async def test_late_result_after_executor_close_is_not_published(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    harness = _harness()
    evidence = await _register_calc_evidence(harness.executor)
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )
    started, release = _blocked_read(harness, monkeypatch)
    task = asyncio.create_task(
        harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="晚到更新", evidence_ids=[evidence])])
        )
    )
    await asyncio.wait_for(started.wait(), timeout=1.0)
    await harness.executor.aclose()
    release.set()
    with pytest.raises(ToolReadError) as failure:
        await task
    assert failure.value.code == "tool_evidence_not_found"  # 执行器关闭后不可再读
    # 执行器关闭后不得再从状态重新读取；此前已发出的冻结副本不撤回、内容仍可读。
    with pytest.raises(WorkingStateError) as closed_read:
        await harness.state.snapshot()
    assert closed_read.value.code == "working_state_closed"
    assert before.facts[0].fact == "已提交事实"


@pytest.mark.asyncio
async def test_closed_state_rejects_without_reading(monkeypatch: pytest.MonkeyPatch) -> None:
    harness = _harness()
    calls: list[str] = []

    async def counting(evidence_id: str) -> ToolEvidence:
        calls.append(evidence_id)
        raise AssertionError("关闭后的更新不得触达证据读取")

    monkeypatch.setattr(harness.executor, "read_evidence", counting)
    await harness.state.aclose()
    with pytest.raises(WorkingStateError) as failure:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="关闭后的更新", evidence_ids=["ev-0123"])])
        )
    assert failure.value.code == "working_state_closed"
    assert calls == []


@pytest.mark.asyncio
async def test_terminal_budget_blocks_update_and_snapshot() -> None:
    harness = _harness()
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="预算关闭前事实")])
    )
    harness.budget.close()
    with pytest.raises(RunBudgetError) as closed:
        await harness.state.apply_update(WorkingUpdate(facts=[WorkingFact(fact="关闭后的更新")]))
    assert closed.value.code == "budget_closed"
    with pytest.raises(RunBudgetError) as closed_read:
        await harness.state.snapshot()
    assert closed_read.value.code == "budget_closed"
    assert before.facts[0].fact == "预算关闭前事实"


@pytest.mark.asyncio
async def test_expired_clock_blocks_update_and_snapshot() -> None:
    clock = _Clock(0.0)
    harness = _harness(deadline=0.05, clock=clock)
    await harness.state.apply_update(WorkingUpdate(facts=[WorkingFact(fact="到期前事实")]))
    clock.now = 1.0
    with pytest.raises(RunBudgetError) as expired:
        await harness.state.apply_update(WorkingUpdate(facts=[WorkingFact(fact="到期后的更新")]))
    assert expired.value.code == "deadline_reached"
    with pytest.raises(RunBudgetError) as expired_read:
        await harness.state.snapshot()
    assert expired_read.value.code == "deadline_reached"


# ---------------------------------------------------------------------------
# 证据集合：只读真实登记、逐条拒绝策略来源、零新尝试
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_reading_references_registers_no_new_attempts() -> None:
    harness = _harness()
    first = await _register_calc_evidence(harness.executor, "x+1")
    second = await _register_calc_evidence(harness.executor, "y+2")
    stats_before = harness.executor.stats()

    snapshot = await harness.state.apply_update(
        WorkingUpdate(
            facts=[
                WorkingFact(fact="引用第一条", evidence_ids=[first]),
                WorkingFact(fact="引用第二条", evidence_ids=[second]),
            ]
        )
    )
    assert snapshot.evidence_ids == (first, second)
    assert first in snapshot.rendered_text  # 引用编号随实际发送内容保留，供后续核对
    assert harness.executor.stats() == stats_before  # 不执行新工具、不新增证据、不重放


@pytest.mark.asyncio
async def test_unknown_and_cross_run_references_rejected_without_change() -> None:
    harness = _harness()
    other = _harness()
    foreign = await _register_calc_evidence(other.executor, "z+3")
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )
    stats_before = harness.executor.stats()

    with pytest.raises(ToolReadError) as unknown:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="未知引用", evidence_ids=["ev-0123456789ab"])])
        )
    assert unknown.value.code == "tool_evidence_not_found"
    _assert_snapshot_unchanged(before, await harness.state.snapshot())

    with pytest.raises(ToolReadError) as foreign_failure:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="跨运行引用", evidence_ids=[foreign])])
        )
    assert foreign_failure.value.code == "tool_evidence_not_found"
    _assert_snapshot_unchanged(before, await harness.state.snapshot())
    assert harness.executor.stats() == stats_before


@pytest.mark.asyncio
async def test_skill_evidence_transfers_nothing_per_item(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    context = _context()
    skill_state = RunSkillState(run_id=context.run_id, path="simple_workflow")
    harness = _harness(context=context, skill_state=skill_state)
    skill_evidence = await _register_skill_evidence(harness.executor, "algebra")
    calc_evidence = await _register_calc_evidence(harness.executor, "x+1")
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )

    with pytest.raises(WorkingStateError) as single:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="引用策略", evidence_ids=[skill_evidence])])
        )
    assert single.value.code == "working_state_skill_reference"
    assert "引用策略" not in str(single.value)
    _assert_snapshot_unchanged(before, await harness.state.snapshot())

    # 一条正常事实加一条策略引用：整次更新拒绝，不部分发布。
    with pytest.raises(WorkingStateError) as mixed:
        await harness.state.apply_update(
            WorkingUpdate(
                facts=[
                    WorkingFact(fact="正常事实", evidence_ids=[calc_evidence]),
                    WorkingFact(fact="混入策略", evidence_ids=[skill_evidence]),
                ]
            )
        )
    assert mixed.value.code == "working_state_skill_reference"
    _assert_snapshot_unchanged(before, await harness.state.snapshot())

    # 单条证据内部混有技能与记忆来源：不能靠同载荷里的记忆来源掩护。
    original = harness.executor.read_evidence

    async def blended_sources(evidence_id: str) -> ToolEvidence:
        evidence = await original(evidence_id)
        return dataclasses.replace(
            evidence,
            sources=(
                ToolSource(kind="memory", identifier="mem-1", source_type="event"),
                ToolSource(
                    kind="skill",
                    identifier="algebra",
                    source_type=SKILL_SOURCE_TYPE,
                    version="1",
                ),
            ),
        )

    monkeypatch.setattr(harness.executor, "read_evidence", blended_sources)
    with pytest.raises(WorkingStateError) as blended:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="混合来源", evidence_ids=[calc_evidence])])
        )
    assert blended.value.code == "working_state_skill_reference"
    _assert_snapshot_unchanged(before, await harness.state.snapshot())


# === 第二闸门返工组 ===


async def _wait_for_queued_waiter(state: RunWorkingState) -> None:
    """等到确有更新停在锁等待上：用真实等待者判断，不用固定 sleep 制造时序假象。"""
    for _ in range(500):
        waiters = getattr(state._lock, "_waiters", None)
        if waiters:
            return
        await asyncio.sleep(0.005)
    raise AssertionError("排队更新未进入锁等待")


@pytest.mark.asyncio
async def test_queued_cancellation_leaves_budget_and_active_update_intact(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """排队等待被取消：不关预算、不终止已持锁执行的更新。"""
    harness = _harness()
    evidence = await _register_calc_evidence(harness.executor)
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="已提交事实")])
    )
    started, release = _blocked_read(harness, monkeypatch)
    active = asyncio.create_task(
        harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="活跃更新", evidence_ids=[evidence])])
        )
    )
    try:
        await asyncio.wait_for(started.wait(), timeout=1.0)  # 活跃更新已持锁，阻塞在读取
        queued = asyncio.create_task(
            harness.state.apply_update(WorkingUpdate(facts=[WorkingFact(fact="排队更新")]))
        )
        await _wait_for_queued_waiter(harness.state)
        queued.cancel()
        with pytest.raises(asyncio.CancelledError):
            await queued
        assert harness.budget.snapshot().is_closed is False  # 排队取消不关共享预算
        _assert_snapshot_unchanged(before, await harness.state.snapshot())
        release.set()
        published = await active  # 活跃更新不被排队者的取消连累
    finally:
        release.set()
    assert published.facts[0].fact == "活跃更新"
    assert harness.budget.snapshot().is_closed is False
    assert (await harness.state.snapshot()).facts[0].fact == "活跃更新"


@pytest.mark.asyncio
async def test_snapshot_rejects_new_reads_after_executor_close() -> None:
    """执行器关闭后不得再重新读取；已发出的冻结副本仍可读。"""
    harness = _harness()
    before = await harness.state.apply_update(
        WorkingUpdate(facts=[WorkingFact(fact="关闭前事实")])
    )
    await harness.executor.aclose()
    with pytest.raises(WorkingStateError) as closed_read:
        await harness.state.snapshot()
    assert closed_read.value.code == "working_state_closed"
    with pytest.raises(WorkingStateError) as closed_update:
        await harness.state.apply_update(
            WorkingUpdate(facts=[WorkingFact(fact="关闭后更新")])
        )
    assert closed_update.value.code == "working_state_closed"
    assert before.facts[0].fact == "关闭前事实"  # 旧副本内容仍在，不撤回
    assert before.rendered_text