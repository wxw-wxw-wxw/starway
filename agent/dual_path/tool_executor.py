"""双路径任务 3／4 只读工具执行入口：授权、计量、复用、证据与串行边界。

执行器只接受程序提供的可信上下文、预算台账与受控依赖，不接受模型提供的身份、
范围或函数名。所有工具调用在单一 asyncio 锁内串行；同一语义键最多两次真实尝试，
临时故障才重试，确定性错误与成功结果按键复用。预算错误与取消原样传播，清理
（结算/释放）不得覆盖原始错误。本模块不读取环境、不写数据库、不接触真实客户端。
"""

from __future__ import annotations

import asyncio
import copy
import dataclasses
import json
import secrets
from dataclasses import dataclass
from typing import Any, Callable, NoReturn
from uuid import UUID

from pydantic import ValidationError

from agent.dual_path.budget import BudgetPurpose, RunBudget, RunBudgetError
from agent.dual_path.image_observation import (
    ImageAccessBatch,
    ImageAccessGrant,
    ImageAccessRequest,
    ImageObservationAccessDenied,
    ImageObservationAccessTimeout,
    ImageObservationDownloadFailed,
    ImageObservationDownloadTimeout,
    ImageObservationOriginNotAllowed,
    ImageObservationResult,
    ImageObservationResultInvalid,
    MeasuredVisionObservation,
    RunImageByteCache,
    VisionObservationAttemptTimeout,
    VisionObservationAttemptTransient,
    VisionObservationContractViolation,
    build_observation_messages,
    build_observation_prompt_text,
    estimate_observation_tokens,
    parse_image_observation_output,
    prepare_image_observation,
    vision_dependency_precheck,
)
from agent.dual_path.tool_adapters import (
    CalculationBatchAdapter,
    CalculationExecutionTimeout,
    MemoryDetailAdapter,
    MemorySearchAdapter,
    MeasuredQueryEmbedding,
    ModelAttemptMeter,
    ModelAttemptSettlement,
    PreparedToolResult,
    RunStateCheckedPool,
    course_dependency_precheck,
    embedding_dependency_precheck,
    find_embedding_attempt_failure,
    find_embedding_contract_violation,
    find_in_exception_chain,
    prepare_calculation,
    prepare_course_search,
    prepare_memory_detail,
    prepare_memory_search,
    restore_budget_error,
)
from agent.calculation_contract import calculation_failure_code
from agent.dual_path.skills import (
    LoadedSkill,
    RunSkillState,
    SkillLoadRejected,
    SkillStateSnapshot,
    skill_definition,
)
from agent.dual_path.tool_types import (
    MAX_STORED_EVIDENCE_JSON_BYTES,
    MAX_TOOL_RESULT_JSON_BYTES,
    SKILL_SOURCE_TYPE,
    TOOL_ALLOWLIST,
    CalculateArguments,
    CourseSearchArguments,
    CourseSearchRequest,
    CourseSearchResponse,
    LoadSkillArguments,
    MemoryDetailArguments,
    MemorySearchArguments,
    ObserveImageArguments,
    ToolErrorCode,
    ToolEvidence,
    ToolObservation,
    ToolObservationStatus,
    ToolReadError,
    ToolSource,
    TrustedImageReference,
    TrustedToolContext,
)
from agent.dual_path.types import ToolCallIntent
from agent.dual_path.usage import ModelTokenEstimate
from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier
from services.memory_detail_service import MemoryDetailNotFound
from services.token_budget import estimate_text_tokens

_ERROR_MESSAGES: dict[str, str] = {
    "tool_not_allowed": "工具不在允许清单内，本次未执行。",
    "tool_arguments_invalid": "工具参数未通过严格校验，本次未执行。",
    "tool_calculation_scope_repeated": "这些计算项此前均未能证明核查覆盖请求范围，本次未执行。",
    "tool_access_denied": "当前运行未获准执行该工具或访问该范围，本次未执行。",
    "tool_dependency_unavailable": "工具依赖当前不可用，本次未执行。",
    "tool_execution_failed": "工具执行失败，未登记成功结果。",
    "tool_temporary_failure": "工具临时故障且已达尝试上限，未登记成功结果。",
    "tool_result_invalid": "工具结果不符合契约，未登记成功结果。",
    "tool_result_too_large": "工具结果超过体积上限，未登记成功结果。",
    "tool_evidence_not_found": "证据编号不存在或不属于本次运行。",
}

_ARGUMENT_MODELS: dict[str, Any] = {
    "calculate": CalculateArguments,
    "memory_search": MemorySearchArguments,
    "memory_detail": MemoryDetailArguments,
    "course_search": CourseSearchArguments,
    "observe_image": ObserveImageArguments,
    "load_skill": LoadSkillArguments,
}


@dataclass(frozen=True)
class RunBinding:
    """执行器的只读运行绑定视图：运行编号、同一预算对象与本地关闭标记。

    这不是授权凭据：仅用于调用方核对"同一运行、同一预算实例"；关闭标记
    只表示执行器本地已关闭，预算终态仍需读取预算自身的快照。
    """

    run_id: UUID
    budget: RunBudget
    closed: bool


@dataclass
class ToolDependencies:
    """程序提供的受控依赖；None 表示该项能力未接线，预检会以不可用拒绝。

    图片观察的四项依赖必须同时接线或同时不接线：部分接线属于装配缺陷，
    构造即拒绝，避免半个接线状态一直潜伏到运行时才以别的错误面目暴露。
    """

    memory_pool: Any = None
    embedding_dependency: Any = None
    course_search_dependency: Any = None
    calculation_verifier: Any = None
    image_access_provider: Any = None
    image_downloader: Any = None
    image_vision_dependency: Any = None
    image_token_estimator: Any = None
    skill_state: Any = None

    def __post_init__(self) -> None:
        wired = (
            self.image_access_provider is not None,
            self.image_downloader is not None,
            self.image_vision_dependency is not None,
            self.image_token_estimator is not None,
        )
        if any(wired) and not all(wired):
            raise ValueError("图片观察依赖必须同时接线或同时不接线")
        if self.skill_state is not None and not isinstance(
            self.skill_state, RunSkillState
        ):
            raise ValueError("加载状态必须是 RunSkillState 或 None")


@dataclass(frozen=True)
class ToolExecutionStats:
    """不含正文的安全计数快照：仅用于内部断言与测试核对。"""

    evidence_count: int
    stored_bytes: int
    real_attempts: int
    replay_returns: int


class _AttemptFailure(Exception):
    """尝试结果信号：携带最终观察，由执行循环决定复用或重试。"""

    def __init__(self, observation: ToolObservation) -> None:
        super().__init__(str(observation.code))
        self.observation = observation


class _TemporaryAttemptFailure(_AttemptFailure):
    """受控瞬时失败：允许在尝试上限内重试。"""


class _DeterministicAttemptFailure(_AttemptFailure):
    """确定性失败：不重试，按键记录后复用。"""


class _UncachedAttemptFailure(Exception):
    """不写共享终态的拒绝信号：同键后续请求须按预算用途和运行状态重新判定。

    容量拒绝会随可信升级而变化，Solver 的计算项拒绝也不适用于 Checker。
    """

    def __init__(self, observation: ToolObservation) -> None:
        super().__init__(str(observation.code))
        self.observation = observation


@dataclass
class _KeyRecord:
    """同一语义键的运行内状态：真实尝试计数与已定局观察。"""

    real_attempts: int = 0
    terminal: bool = False
    final: ToolObservation | None = None
    last_failure: ToolObservation | None = None


@dataclass(frozen=True)
class ToolActionFact:
    """一次**真实工具执行**的受控事实（只读观察接口）。

    只承载受控字面量与固定错误码：工具名、预算用途、观察状态、错误码、证据编号、
    是否重放与真实单调耗时。这里没有也不允许出现工具参数、正文摘录、来源正文、
    图片地址或模型输出——它只是"真实发生过一次什么工具行动"的最小登记。
    """

    tool_name: str
    purpose: str
    status: str
    code: str | None
    evidence_id: str | None
    replayed: bool
    duration_seconds: float
    calculation_failures: tuple[tuple[int, str, str], ...] = ()


class ReadOnlyToolExecutor:
    """只读工具的唯一执行入口，含受控图片观察分支。"""

    def __init__(
        self,
        *,
        context: TrustedToolContext,
        budget: RunBudget,
        dependencies: ToolDependencies,
        on_action: "Callable[[ToolActionFact], None] | None" = None,
        settlement_observer: "Callable[[ModelAttemptSettlement], None] | None" = None,
    ) -> None:
        if type(context) is not TrustedToolContext:
            raise ValueError("可信上下文必须是 TrustedToolContext")
        if not isinstance(budget, RunBudget):
            raise ValueError("预算必须是 RunBudget 实例")
        if type(dependencies) is not ToolDependencies:
            raise ValueError("依赖必须是 ToolDependencies 实例")
        if on_action is not None and not callable(on_action):
            raise ValueError("行动观察回调必须可调用")
        if settlement_observer is not None and not callable(settlement_observer):
            raise ValueError("模型结算观察回调必须可调用")
        self._context = context
        self._budget = budget
        self._dependencies = dependencies
        # 只读行动观察：真实执行结束时同步回调一次受控事实（不改变任何行为）。
        # 回调异常不改写工具结果，但会留下固定诊断（见 observation_diagnostics）。
        self._on_action = on_action
        self._settlement_observer = settlement_observer
        self._observation_failures: list[str] = []
        self._evidence: dict[str, ToolEvidence] = {}
        self._calculation_failures: dict[str, tuple[tuple[int, str, str], ...]] = {}
        verifier = dependencies.calculation_verifier
        self._calculation = CalculationBatchAdapter(
            SympyCalculationStepVerifier() if verifier is None else verifier
        )
        self._records: dict[str, _KeyRecord] = {}
        self._lock = asyncio.Lock()
        # 运行内图片字节缓存：键绑定摘要与元数据，不以签名地址为键。
        self._image_cache = RunImageByteCache()
        self._closed = False
        # 实例级随机标识：降低跨实例编号碰撞概率；它不是授权凭据，不提供鉴权语义。
        self._evidence_token = secrets.token_hex(8)
        self._sequence = 0
        self._stored_bytes = 0
        self._real_attempts = 0
        self._replay_returns = 0
        # 按需加载的暂存通道：只放本次请求已通过全部校验的候选，登记成功后消费。
        self._pending_skill_load: LoadedSkill | None = None
        self._skill_state = dependencies.skill_state
        # 接管令牌是实例私有对象：run_id 相等只证明同一运行，接管校验单独存在。
        self._skill_owner_token = object()
        if self._skill_state is not None:
            if self._skill_state.run_id != context.run_id:
                raise ValueError("加载状态必须属于同一运行")
            # 全部构造校验完成之后才接管：构造失败不得占住状态。
            self._skill_state.claim_owner(self._skill_owner_token)

    async def aclose(self) -> None:
        """执行器本地关闭：幂等；停止新执行、丢弃字节缓存、使既有证据不可再读。

        只关闭执行器本地资源，不关闭共享预算，也不等待执行锁：正在进行的尝试
        会在下一个检查点失败，迟到的下载字节与模型结果都不得登记。
        """
        self._closed = True
        self._image_cache.close()

    def trusted_run_binding(self) -> RunBinding:
        """只读运行绑定视图：运行编号、同一预算对象与本地关闭标记。

        不取执行锁、不做预留、不改变任何状态；这不是授权凭据，仅用于调用方
        核对"同一运行、同一预算实例"，关闭标记只表示执行器本地已关闭。
        """
        return RunBinding(
            run_id=self._context.run_id,
            budget=self._budget,
            closed=self._closed,
        )

    async def snapshot_loaded_skills(self) -> SkillStateSnapshot | None:
        """按需加载状态的冻结快照；等待受同一剩余时限限制。

        未接线加载状态时返回 None（接线状态属于装配事实，不是授权）；
        运行关闭/超时后不可读，与既有的只读边界一致。
        """
        await self._acquire_lock_within_deadline()
        try:
            self._check_run_state()
            if self._closed:
                raise ValueError("执行器已关闭，不能读取加载快照")
            if self._skill_state is None:
                return None
            return self._skill_state.snapshot()
        finally:
            self._lock.release()

    async def upgrade_execution_path(self, target: str) -> str:
        """可信升级：同一执行器、同一执行锁、同一剩余时限内升为 agent。

        升级只改运行路径（simple_workflow → agent，重复升级幂等），复用原
        状态与原接管令牌，不新建第二个执行器或第二把锁；升级不计工具调用、
        不计模型请求，也不额外赠送策略槽位之外的任何额度。
        """
        if type(target) is not str:
            raise ValueError("升级目标必须是字符串")
        await self._acquire_lock_within_deadline()
        try:
            self._check_run_state()
            if self._closed:
                raise ValueError("执行器已关闭，不能升级执行路径")
            state = self._skill_state
            if state is None:
                raise ValueError("未接线加载状态，不能升级执行路径")
            return state.upgrade_path(target)
        finally:
            self._lock.release()

    # ------------------------------------------------------------------
    # 对外接口
    # ------------------------------------------------------------------

    async def execute(
        self, intent: ToolCallIntent, *, purpose: BudgetPurpose
    ) -> ToolObservation:
        """执行一次工具请求；预算错误与取消原样抛出，其余结果以观察返回。

        执行锁的等待受同一预算剩余时间限制：排队等待期间不做预留、不转发；
        活跃执行被取消时先关闭同一预算，再传播原取消信号；排队者被单独取消
        不关闭预算。
        """
        if type(intent) is not ToolCallIntent:
            raise ValueError("工具请求必须是 ToolCallIntent")
        if purpose not in ("work", "verification"):
            raise ValueError("预算用途必须是 work 或 verification")
        await self._acquire_lock_within_deadline()
        try:
            self._check_run_state()
            snapshot = self._revalidated_snapshot(intent)
            if snapshot is None:
                # 当前字段独立重跑严格校验未通过：任何预留与转发之前以固定观察拒绝。
                return self._error_observation("tool_arguments_invalid")
            # 真实单调时钟：用事件循环的单调计时，不引入新的时间依赖。
            started = asyncio.get_running_loop().time()
            try:
                observation = await self._execute_locked(snapshot, purpose)
            except asyncio.CancelledError:
                self._close_budget_on_cancel()
                raise
            # 观察事实一律取自**本次实际执行的冻结快照**（snapshot），
            # 不读等待期间可能被改写的原始 intent。
            self._observe_action(
                snapshot,
                purpose,
                observation,
                asyncio.get_running_loop().time() - started,
            )
            return observation
        finally:
            # 退出（含取消与预算错误）时清空暂存：任何候选都不能活过本次请求。
            self._pending_skill_load = None
            self._lock.release()

    def _observe_action(
        self,
        intent: ToolCallIntent,
        purpose: BudgetPurpose,
        observation: ToolObservation,
        duration_seconds: float,
    ) -> None:
        """把一次真实工具执行登记为受控行动事实；观察失败不影响工具结果。"""
        callback = self._on_action
        if callback is None:
            return
        try:
            callback(
                ToolActionFact(
                    tool_name=intent.tool_name,
                    purpose=purpose,
                    status=observation.status,
                    code=observation.code,
                    evidence_id=observation.evidence_id,
                    replayed=bool(observation.replayed),
                    duration_seconds=float(duration_seconds),
                    calculation_failures=self._calculation_failures.get(observation.evidence_id or "", ()),
                )
            )
        except Exception:
            # 观察回调失败：**不改写已经发生的计算事实**（工具结果照原样返回），
            # 但必须留下固定、无正文的诊断，让下游按明确策略处理——绝不静默
            # 丢失必需步骤后继续声称成功。异常原文不回显、不重试领域工作。
            self._observation_failures.append("observation_callback_failed")

    def observation_diagnostics(self) -> tuple[str, ...]:
        """只读诊断：本实例发生过的观察失败固定码（无正文、无异常原文）。"""
        return tuple(self._observation_failures)

    async def read_evidence(self, evidence_id: str) -> ToolEvidence:
        """按编号读取本实例已登记的证据；运行关闭/超时后不可再读。

        读取等待执行锁同样受剩余时间限制，到期以预算错误结束而不是无限等待。
        """
        await self._acquire_lock_within_deadline()
        try:
            self._check_run_state()
            if self._closed:
                # 本地关闭后不返回任何证据：既有的也不可再读。
                raise ToolReadError(
                    _ERROR_MESSAGES["tool_evidence_not_found"],
                    code="tool_evidence_not_found",
                )
            if type(evidence_id) is not str:
                raise ToolReadError(
                    _ERROR_MESSAGES["tool_evidence_not_found"],
                    code="tool_evidence_not_found",
                )
            evidence = self._evidence.get(evidence_id)
            if evidence is None:
                raise ToolReadError(
                    _ERROR_MESSAGES["tool_evidence_not_found"],
                    code="tool_evidence_not_found",
                )
            return evidence
        finally:
            self._lock.release()

    # ------------------------------------------------------------------
    # 入口边界：锁等待、参数快照与取消收口
    # ------------------------------------------------------------------

    async def _acquire_lock_within_deadline(self) -> None:
        """取得执行锁；等待不得超过本次运行的剩余时间。"""
        timeout = self._seconds_remaining()  # 纯预检：关闭/到期直接拒绝
        try:
            await asyncio.wait_for(self._lock.acquire(), timeout=timeout)
        except asyncio.TimeoutError:
            self._raise_deadline_reached()

    def _raise_deadline_reached(self) -> NoReturn:
        """总时限到达：关闭与超限优先按各自终态报告，否则按 deadline_reached。"""
        self._check_run_state()
        raise RunBudgetError("已到达运行截止时间", code="deadline_reached")

    def _close_budget_on_cancel(self) -> None:
        """活跃执行被取消：关闭同一预算再传播原取消信号；收口异常不覆盖取消。"""
        try:
            self._budget.close()
        except Exception:
            pass

    def _revalidated_snapshot(self, intent: ToolCallIntent) -> ToolCallIntent | None:
        """按当前字段独立重跑任务 1 的严格校验，并冻结一份深拷贝参数快照。

        以新构造的普通字典调用 model_validate，确保身份/权限/下载地址键、深度与
        紧凑 UTF-8 8 KiB 上界等参数校验必然重跑；校验通过后再深拷贝，执行期间
        外部对原对象的原地修改不得影响本次执行。校验失败返回 None，不抛原始异常。
        """
        try:
            probe = ToolCallIntent.model_validate(
                {"tool_name": intent.tool_name, "arguments": intent.arguments}
            )
            frozen = copy.deepcopy(probe.arguments)
        except Exception:
            return None
        return probe.model_copy(update={"arguments": frozen})

    def stats(self) -> ToolExecutionStats:
        """安全计数快照：不含正文、不含来源标识。"""
        return ToolExecutionStats(
            evidence_count=len(self._evidence),
            stored_bytes=self._stored_bytes,
            real_attempts=self._real_attempts,
            replay_returns=self._replay_returns,
        )

    # ------------------------------------------------------------------
    # 执行循环
    # ------------------------------------------------------------------

    async def _execute_locked(
        self, intent: ToolCallIntent, purpose: BudgetPurpose
    ) -> ToolObservation:
        # 每一条请求都从「无暂存候选」开始：上一请求的任何残留都不得被本次消费。
        self._pending_skill_load = None
        if self._closed:
            # 本地关闭后不再执行，也不复用既有结果（不返回缓存证据）。
            return self._error_observation("tool_execution_failed")
        tool_name = intent.tool_name
        if tool_name not in TOOL_ALLOWLIST:
            return self._error_observation("tool_not_allowed")
        parsed = self._parse_arguments(tool_name, intent.arguments)
        if parsed is None:
            return self._error_observation("tool_arguments_invalid")
        key = self._build_key(tool_name, parsed)
        if key is None:
            return self._error_observation("tool_arguments_invalid")
        record = self._records.get(key)
        if record is not None and record.terminal:
            self._replay_returns += 1
            assert record.final is not None
            return dataclasses.replace(record.final, replayed=True)
        if record is None:
            record = _KeyRecord()
            self._records[key] = record
        while True:
            if record.real_attempts >= 2:
                # 次数已尽（例如第二次尝试被取消或预算拒绝打断）：返回既有事实。
                self._replay_returns += 1
                fallback = (
                    record.last_failure
                    if record.last_failure is not None
                    else self._error_observation("tool_temporary_failure")
                )
                record.terminal = True
                record.final = fallback
                return dataclasses.replace(fallback, replayed=True)
            try:
                prepared = await self._run_attempt(
                    tool_name, parsed, purpose, record=record
                )
            except _TemporaryAttemptFailure as failure:
                record.last_failure = failure.observation
                if record.real_attempts < 2:
                    continue
                record.terminal = True
                record.final = failure.observation
                return failure.observation
            except _DeterministicAttemptFailure as failure:
                record.terminal = True
                record.final = failure.observation
                return failure.observation
            except _UncachedAttemptFailure as failure:
                # 当前状态或用途下的拒绝不写入共享终态，也不计工具执行。
                return failure.observation
            try:
                observation = self._register_result(prepared)
            except _DeterministicAttemptFailure as failure:
                # 登记失败：清空暂存候选并写失败终态，不留半成功残留。
                self._pending_skill_load = None
                record.terminal = True
                record.final = failure.observation
                return failure.observation
            if self._pending_skill_load is not None:
                # 插入 B：登记成功后的同一同步临界段消费本次暂存的已校验候选。
                # 此处与上面两处写入之间没有 await、没有让出、没有其他写入者。
                staged = self._pending_skill_load
                self._pending_skill_load = None
                assert isinstance(self._skill_state, RunSkillState)
                self._skill_state.commit_load(staged)
            record.terminal = True
            record.final = observation
            return observation

    def _parse_arguments(self, tool_name: str, arguments: dict[str, Any]) -> Any:
        model = _ARGUMENT_MODELS[tool_name]
        try:
            return model.model_validate(arguments)
        except ValidationError:
            return None

    def _build_key(self, tool_name: str, parsed: Any) -> str | None:
        try:
            canonical = json.dumps(
                parsed.model_dump(mode="json"),
                ensure_ascii=False,
                allow_nan=False,
                sort_keys=True,
                separators=(",", ":"),
            )
        except (TypeError, ValueError):
            return None
        scope = (
            f"{self._context.user_id}:{self._context.conversation_id}:"
            f"{self._context.run_id}"
        )
        return f"{scope}\u0000{tool_name}\u0000{canonical}"

    async def _run_attempt(
        self, tool_name: str, parsed: Any, purpose: BudgetPurpose, *, record: _KeyRecord
    ) -> PreparedToolResult:
        observation = self._precheck(tool_name, parsed)
        if observation is not None:
            raise _DeterministicAttemptFailure(observation)
        if tool_name == "calculate":
            return await self._run_calculate(parsed, purpose, record=record)
        if tool_name == "memory_search":
            return await self._run_memory_search(parsed, purpose, record=record)
        if tool_name == "memory_detail":
            return await self._run_memory_detail(parsed, purpose, record=record)
        if tool_name == "course_search":
            return await self._run_course_search(parsed, purpose, record=record)
        if tool_name == "load_skill":
            return await self._run_skill(parsed, purpose, record=record)
        return await self._run_observe_image(parsed, purpose, record=record)

    # ------------------------------------------------------------------
    # 授权预检（工具开始之前，纯检查、无预算动作、无转发）
    # ------------------------------------------------------------------

    def _precheck(self, tool_name: str, parsed: Any) -> ToolObservation | None:
        if tool_name == "calculate":
            return None
        if tool_name == "memory_search":
            if (
                not self._context.personalization_enabled
                or self._context.memory_search_mode == "off"
            ):
                return self._error_observation("tool_access_denied")
            if self._dependencies.memory_pool is None:
                return self._error_observation("tool_dependency_unavailable")
            code = embedding_dependency_precheck(
                self._dependencies.embedding_dependency, query=parsed.query
            )
            if code is not None:
                return self._error_observation(code)
            return None
        if tool_name == "memory_detail":
            # off 只禁个性化检索，不禁详情；personalization 关闭才拒绝详情。
            if not self._context.personalization_enabled:
                return self._error_observation("tool_access_denied")
            if self._dependencies.memory_pool is None:
                return self._error_observation("tool_dependency_unavailable")
            return None
        if tool_name == "observe_image":
            return self._precheck_observe_image(parsed)
        if tool_name == "load_skill":
            # 未接线加载状态即不可用；容量是动态判定，放在预留前的一次性检查里。
            if self._dependencies.skill_state is None:
                return self._error_observation("tool_dependency_unavailable")
            return None
        # course_search：范围在检索前校验，空范围与越界课程一律拒绝。
        if not self._context.authorized_course_ids:
            return self._error_observation("tool_access_denied")
        if (
            parsed.course_id is not None
            and parsed.course_id not in self._context.authorized_course_ids
        ):
            return self._error_observation("tool_access_denied")
        uses_embedding, code = course_dependency_precheck(
            self._dependencies.course_search_dependency
        )
        if code is not None:
            return self._error_observation(code)
        if uses_embedding:
            code = embedding_dependency_precheck(
                self._dependencies.embedding_dependency, query=parsed.query
            )
            if code is not None:
                return self._error_observation(code)
        return None

    # ------------------------------------------------------------------
    # 各工具的单次真实尝试（含预算边界与计量）
    # ------------------------------------------------------------------

    def _note_attempt_started(self, record: _KeyRecord) -> None:
        record.real_attempts += 1
        self._real_attempts += 1

    async def _run_calculate(
        self, parsed: CalculateArguments, purpose: BudgetPurpose, *, record: _KeyRecord
    ) -> PreparedToolResult:
        reuse_scope_failures = purpose == "work"
        if reuse_scope_failures and self._calculation.all_scope_failures_known(parsed):
            indexes = "、".join(str(index) for index in range(1, len(parsed.tasks) + 1))
            code = "tool_calculation_scope_repeated"
            raise _UncachedAttemptFailure(self._error_observation(
                code,
                excerpt=(
                    f"第 {indexes} 项：{_ERROR_MESSAGES[code]}"
                    "请用已有证据完成推导，或改用有数学依据的局部核对。"
                ),
            ))
        reservation = self._budget.reserve_tool_call(purpose=purpose)
        try:
            self._budget.confirm(reservation)
        except RunBudgetError:
            self._safe_release(reservation)
            raise
        self._note_attempt_started(record)
        try:
            outcome = await self._calculation.run(
                parsed, before_item=self._seconds_remaining,
                reuse_scope_failures=reuse_scope_failures,
            )
        except asyncio.CancelledError:
            raise
        except RunBudgetError:
            raise
        except CalculationExecutionTimeout:
            raise _DeterministicAttemptFailure(
                self._error_observation(
                    "tool_execution_failed",
                    excerpt="本地数学计算超时，未自动重启，未登记成功结果。",
                )
            )
        except Exception:
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_execution_failed")
            )
        self._check_run_state()
        prepared = prepare_calculation(outcome, evidence_id=self._allocate_evidence_id())
        if prepared.evidence_id is not None:
            self._calculation_failures[prepared.evidence_id] = tuple(
                (item.index, item.operation, calculation_failure_code(item.failure_code))
                for item in outcome.items if not item.succeeded
            )
        return prepared

    async def _run_memory_search(
        self, parsed: MemorySearchArguments, purpose: BudgetPurpose, *, record: _KeyRecord
    ) -> PreparedToolResult:
        estimate = estimate_text_tokens(parsed.query)
        reservation = self._budget.reserve_model_tool_call(
            purpose=purpose,
            estimate=ModelTokenEstimate(input_tokens=estimate, output_reserve_tokens=0),
        )
        try:
            self._budget.confirm(reservation.tool)
        except RunBudgetError:
            self._safe_release(reservation.tool)
            self._safe_release(reservation.model)
            raise
        self._note_attempt_started(record)
        meter = ModelAttemptMeter(
            budget=self._budget,
            reservation=reservation.model,
            bound_text=parsed.query,
            operation="memory_embedding",
            attempt_number=record.real_attempts,
            attempt_kind=(
                "original" if record.real_attempts <= 1 else "technical_retry"
            ),
            on_settled=(
                self._observe_model_settlement
                if self._settlement_observer is not None
                else None
            ),
            on_observation_failure=(
                self._note_settlement_observation_failure
                if self._settlement_observer is not None
                else None
            ),
        )
        facade = MeasuredQueryEmbedding(
            dependency=self._dependencies.embedding_dependency,
            meter=meter,
            check_run_state=self._check_run_state,
            seconds_remaining=self._seconds_remaining,
        )
        adapter = MemorySearchAdapter(self._dependencies.memory_pool)
        checked_pool = RunStateCheckedPool(
            self._dependencies.memory_pool,
            check_run_state=self._check_run_state,
            seconds_remaining=self._seconds_remaining,
        )
        try:
            response = await adapter.run(
                context=self._context,
                arguments=parsed,
                checked_pool=checked_pool,
                embedding=facade,
            )
        except asyncio.CancelledError:
            self._cleanup_model_component(meter)
            raise
        except Exception as exc:
            self._classify_transport_failure(exc, meter=meter)
        self._check_run_state()
        if meter.contract_violation or not facade.used:
            self._cleanup_model_component(meter)
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_invalid")
            )
        return prepare_memory_search(
            response, evidence_id=self._allocate_evidence_id()
        )

    async def _run_memory_detail(
        self, parsed: MemoryDetailArguments, purpose: BudgetPurpose, *, record: _KeyRecord
    ) -> PreparedToolResult:
        reservation = self._budget.reserve_tool_call(purpose=purpose)
        try:
            self._budget.confirm(reservation)
        except RunBudgetError:
            self._safe_release(reservation)
            raise
        self._note_attempt_started(record)
        adapter = MemoryDetailAdapter(self._dependencies.memory_pool)
        checked_pool = RunStateCheckedPool(
            self._dependencies.memory_pool,
            check_run_state=self._check_run_state,
            seconds_remaining=self._seconds_remaining,
        )
        try:
            response = await adapter.run(
                context=self._context, arguments=parsed, checked_pool=checked_pool
            )
        except asyncio.CancelledError:
            raise
        except Exception as exc:
            budget_error = restore_budget_error(exc)
            if budget_error is not None:
                raise budget_error
            if find_in_exception_chain(exc, MemoryDetailNotFound) is not None:
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_access_denied")
                )
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_dependency_unavailable")
            )
        self._check_run_state()
        return prepare_memory_detail(
            response, evidence_id=self._allocate_evidence_id()
        )

    async def _run_course_search(
        self, parsed: CourseSearchArguments, purpose: BudgetPurpose, *, record: _KeyRecord
    ) -> PreparedToolResult:
        uses_embedding, _ = course_dependency_precheck(
            self._dependencies.course_search_dependency
        )
        dependency = self._dependencies.course_search_dependency
        request = CourseSearchRequest(
            query=parsed.query,
            limit=parsed.limit,
            course_id=parsed.course_id,
            authorized_course_ids=self._context.authorized_course_ids,
        )
        if uses_embedding:
            estimate = estimate_text_tokens(parsed.query)
            reservation = self._budget.reserve_model_tool_call(
                purpose=purpose,
                estimate=ModelTokenEstimate(
                    input_tokens=estimate, output_reserve_tokens=0
                ),
            )
            try:
                self._budget.confirm(reservation.tool)
            except RunBudgetError:
                self._safe_release(reservation.tool)
                self._safe_release(reservation.model)
                raise
            self._note_attempt_started(record)
            meter = ModelAttemptMeter(
                budget=self._budget,
                reservation=reservation.model,
                bound_text=parsed.query,
                operation="course_embedding",
                attempt_number=record.real_attempts,
                attempt_kind=(
                    "original" if record.real_attempts <= 1 else "technical_retry"
                ),
                on_settled=(
                    self._observe_model_settlement
                    if self._settlement_observer is not None
                    else None
                ),
                on_observation_failure=(
                    self._note_settlement_observation_failure
                    if self._settlement_observer is not None
                    else None
                ),
            )
            facade = MeasuredQueryEmbedding(
                dependency=self._dependencies.embedding_dependency,
                meter=meter,
                check_run_state=self._check_run_state,
                seconds_remaining=self._seconds_remaining,
            )
            try:
                timeout = self._seconds_remaining()  # 纯预检：关闭/到期直接拒绝
                async with asyncio.timeout(timeout) as limit:
                    response = await dependency.search(request, embedding=facade)
            except asyncio.CancelledError:
                self._cleanup_model_component(meter)
                raise
            except asyncio.TimeoutError as exc:
                if not limit.expired():
                    # 依赖自身提前抛出的超时：走原有保守失败分类，不宣称总时限已到。
                    self._classify_transport_failure(exc, meter=meter)
                # 本层等待计时器到期：按 deadline_reached 结束，不作为临时故障重试。
                self._cleanup_model_component(meter)
                self._raise_deadline_reached()
            except Exception as exc:
                self._classify_transport_failure(exc, meter=meter)
            self._check_run_state()
            if meter.contract_violation or not facade.used:
                self._cleanup_model_component(meter)
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_result_invalid")
                )
        else:
            reservation = self._budget.reserve_tool_call(purpose=purpose)
            try:
                self._budget.confirm(reservation)
            except RunBudgetError:
                self._safe_release(reservation)
                raise
            self._note_attempt_started(record)
            try:
                timeout = self._seconds_remaining()  # 纯预检：关闭/到期直接拒绝
                async with asyncio.timeout(timeout) as limit:
                    response = await dependency.search(request, embedding=None)
            except asyncio.CancelledError:
                raise
            except asyncio.TimeoutError as exc:
                if not limit.expired():
                    # 依赖自身提前抛出的超时：走原有保守失败分类，不宣称总时限已到。
                    self._classify_transport_failure(exc, meter=None)
                # 本层等待计时器到期：按 deadline_reached 结束，不作为临时故障重试。
                self._raise_deadline_reached()
            except Exception as exc:
                self._classify_transport_failure(exc, meter=None)
            self._check_run_state()
        if type(response) is not CourseSearchResponse:
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_invalid")
            )
        if len(response.items) > parsed.limit:
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_invalid")
            )
        for item in response.items:
            if item.course_id not in self._context.authorized_course_ids:
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_result_invalid")
                )
        return prepare_course_search(
            response, request=request, evidence_id=self._allocate_evidence_id()
        )

    # ------------------------------------------------------------------
    # 图片细节观察（任务 4）：受控访问、状态再检、字节复用与单次视觉
    # ------------------------------------------------------------------

    def _precheck_observe_image(
        self, parsed: ObserveImageArguments
    ) -> ToolObservation | None:
        """纯预检：接线、目录身份、编号范围与顺序、能力与估算全在转发之前。"""
        dependencies = self._dependencies
        if (
            dependencies.image_access_provider is None
            or dependencies.image_downloader is None
            or dependencies.image_vision_dependency is None
            or dependencies.image_token_estimator is None
        ):
            # 依赖未接线（部分接线在构造时已拒绝）：不预留、不转发。
            return self._error_observation("tool_dependency_unavailable")
        directory = self._context.images
        if directory is None:
            return self._error_observation("tool_dependency_unavailable")
        if (
            directory.user_id != self._context.user_id
            or directory.conversation_id != self._context.conversation_id
            or directory.run_id != self._context.run_id
            or directory.request_id != self._context.request_id
        ):
            # 目录身份四项（用户/会话/运行/请求）与当前上下文必须完全一致。
            return self._error_observation("tool_access_denied")
        requested = tuple(str(item) for item in parsed.image_ids)
        by_id = {str(reference.image_id): reference for reference in directory.images}
        for image_id in requested:
            if image_id not in by_id:
                return self._error_observation("tool_access_denied")
        ordered = tuple(by_id[image_id] for image_id in requested)
        in_directory_order = tuple(
            reference
            for reference in directory.images
            if str(reference.image_id) in set(requested)
        )
        if ordered != in_directory_order:
            # 编号都在目录内但顺序与目录不一致：参数形状问题，不静默重排。
            return self._error_observation("tool_arguments_invalid")
        code = vision_dependency_precheck(dependencies.image_vision_dependency)
        if code is not None:
            return self._error_observation(code)
        if self._observation_input_tokens(parsed=parsed, selected=ordered) is None:
            # 估算非法与能力声明不达标同属依赖不达标：只做预检，零预留零转发。
            return self._error_observation("tool_dependency_unavailable")
        return None

    def _observation_input_tokens(
        self,
        *,
        parsed: ObserveImageArguments,
        selected: tuple[TrustedImageReference, ...],
    ) -> int | None:
        """估算一次观察请求的输入 token：实际提示词文本 + 所选图片输入。"""
        return estimate_observation_tokens(
            prompt_text=build_observation_prompt_text(
                target=parsed.target,
                labels=tuple(
                    (str(reference.image_id), reference.ordinal)
                    for reference in selected
                ),
            ),
            references=selected,
            estimator=self._dependencies.image_token_estimator,
        )

    def _observe_image_selection(
        self, parsed: ObserveImageArguments
    ) -> tuple[TrustedImageReference, ...]:
        """按请求顺序取出目录引用；预检已保证编号在目录内且顺序一致。"""
        directory = self._context.images
        if directory is None:
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_dependency_unavailable")
            )
        by_id = {str(reference.image_id): reference for reference in directory.images}
        selected: list[TrustedImageReference] = []
        for item in parsed.image_ids:
            reference = by_id.get(str(item))
            if reference is None:
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_access_denied")
                )
            selected.append(reference)
        return tuple(selected)

    async def _run_observe_image(
        self, parsed: ObserveImageArguments, purpose: BudgetPurpose, *, record: _KeyRecord
    ) -> PreparedToolResult:
        dependencies = self._dependencies
        selected = self._observe_image_selection(parsed)
        input_tokens = self._observation_input_tokens(parsed=parsed, selected=selected)
        if input_tokens is None:
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_dependency_unavailable")
            )
        capability = dependencies.image_vision_dependency.capability
        reservation = self._budget.reserve_model_tool_call(
            purpose=purpose,
            estimate=ModelTokenEstimate(
                input_tokens=input_tokens,
                output_reserve_tokens=capability.max_output_tokens,
            ),
        )
        try:
            self._budget.confirm(reservation.tool)
        except RunBudgetError:
            self._safe_release(reservation.tool)
            self._safe_release(reservation.model)
            raise
        self._note_attempt_started(record)
        meter: ModelAttemptMeter | None = None
        try:
            # 确认一：新观察尝试开始时的当前状态；无缓存才取得新签名并加载。
            renew = not self._image_cache.has_all(selected)
            grants = self._validate_image_batch(
                await self._check_image_access(selected=selected, renew=renew),
                selected=selected,
                renew=renew,
            )
            # 授权等待返回后：启动任何新下载或模型调用之前检查关闭与运行终态。
            self._fail_if_run_ended()
            missing = tuple(
                reference
                for reference in selected
                if self._image_cache.get(reference) is None
            )
            if missing:
                await self._download_missing(missing=missing, grants=grants)
            self._fail_if_closed()
            # 确认二：下载等待后、发模型前再次确认仍可访问。
            self._validate_image_batch(
                await self._check_image_access(selected=selected, renew=False),
                selected=selected,
                renew=False,
            )
            self._fail_if_closed()
            images = self._cached_images(selected)
            messages = build_observation_messages(target=parsed.target, images=images)
            labels = tuple((image.id, image.ordinal) for image in images)
            meter = ModelAttemptMeter(
                budget=self._budget,
                reservation=reservation.model,
                bound_text=parsed.target,
                operation="image_observation",
                attempt_number=record.real_attempts,
                attempt_kind=(
                    "original" if record.real_attempts <= 1 else "technical_retry"
                ),
                on_settled=(
                    self._observe_model_settlement
                    if self._settlement_observer is not None
                    else None
                ),
                on_observation_failure=(
                    self._note_settlement_observation_failure
                    if self._settlement_observer is not None
                    else None
                ),
            )
            facade = MeasuredVisionObservation(
                dependency=dependencies.image_vision_dependency,
                meter=meter,
                check_run_state=self._check_run_state,
                seconds_remaining=self._seconds_remaining,
                bound_fingerprint=_observation_fingerprint(
                    target=parsed.target, labels=labels
                ),
            )
            raw: str | None = None
            attempt_failure: _AttemptFailure | None = None
            try:
                raw = await facade.complete_observation(
                    messages=messages,
                    request_fingerprint=_observation_fingerprint(
                        target=parsed.target, labels=labels
                    ),
                )
            except asyncio.CancelledError:
                raise
            except RunBudgetError:
                raise
            except (VisionObservationAttemptTimeout, VisionObservationAttemptTransient):
                # 受控瞬时（局部超时/明确限流）：已开始恰结算一次，字节保留待重试。
                attempt_failure = _TemporaryAttemptFailure(
                    self._error_observation("tool_temporary_failure")
                )
            except VisionObservationContractViolation:
                attempt_failure = _DeterministicAttemptFailure(
                    self._error_observation("tool_result_invalid")
                )
            except Exception:
                # 其余受控错误与裸超时等不可控失败：不推定可重试。
                attempt_failure = _DeterministicAttemptFailure(
                    self._error_observation("tool_execution_failed")
                )
            if attempt_failure is not None:
                # 在 except 块之外抛出：错误链不携带依赖侧异常（可能含 SDK 文本）。
                raise attempt_failure from None
            assert raw is not None
            self._fail_if_closed()
            if meter.contract_violation:
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_result_invalid")
                )
            result: ImageObservationResult | None = None
            parse_failed = False
            try:
                result = parse_image_observation_output(raw, selected=selected)
            except ImageObservationResultInvalid:
                parse_failed = True
            if parse_failed:
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_result_invalid")
                ) from None
            assert result is not None
            # 确认三：模型返回后、登记证据前再确认来源与状态。
            self._validate_image_batch(
                await self._check_image_access(selected=selected, renew=False),
                selected=selected,
                renew=False,
            )
            self._fail_if_closed()
            return prepare_image_observation(
                result,
                target=parsed.target,
                selected=selected,
                evidence_id=self._allocate_evidence_id(),
            )
        finally:
            # 一次尝试的模型分量：已开始恰结算一次，未开始只释放（均幂等）。
            if meter is None:
                self._safe_release(reservation.model)
            else:
                self._cleanup_model_component(meter)

    async def _check_image_access(
        self, *, selected: tuple[TrustedImageReference, ...], renew: bool
    ) -> Any:
        """一次受控访问核对；等待受同一剩余时限约束，失败一律确定性分类。"""
        directory = self._context.images
        request = ImageAccessRequest(
            user_id=self._context.user_id,
            conversation_id=self._context.conversation_id,
            run_id=self._context.run_id,
            request_id=self._context.request_id,
            message_id=directory.source_message,
            image_ids=tuple(str(reference.image_id) for reference in selected),
            renew=renew,
        )
        timeout = self._seconds_remaining()  # 纯预检：关闭/截止直接拒绝
        accessed: Any = None
        failure: _AttemptFailure | None = None
        deadline_reached = False
        try:
            async with asyncio.timeout(timeout) as limit:
                accessed = await self._dependencies.image_access_provider.check_access(
                    request
                )
        except asyncio.CancelledError:
            raise
        except asyncio.TimeoutError:
            if limit.expired():
                # 本层等待计时器到期：按总时限结束，不作为依赖故障。
                deadline_reached = True
            else:
                # 裸超时不能推定可重试：保守归为依赖不可用。
                failure = _DeterministicAttemptFailure(
                    self._error_observation("tool_dependency_unavailable")
                )
        except ImageObservationAccessTimeout:
            # 受控局部超时（总时间仍有余量）：按受控局部故障处理，允许重试。
            failure = _TemporaryAttemptFailure(
                self._error_observation("tool_temporary_failure")
            )
        except ImageObservationAccessDenied:
            # 404／访问拒绝没有逐图事实：保守丢弃本次所选图片的全部缓存字节。
            self._discard_selected_bytes(selected)
            failure = _DeterministicAttemptFailure(
                self._error_observation("tool_access_denied")
            )
        except Exception:
            # 其余受控与不可控错误保守归为依赖不可用；确定性失败不重试。
            failure = _DeterministicAttemptFailure(
                self._error_observation("tool_dependency_unavailable")
            )
        if deadline_reached:
            self._raise_deadline_reached()
        if failure is not None:
            # 在 except 块之外抛出：错误链不携带 HTTP 层异常与原始正文。
            raise failure from None
        return accessed

    def _validate_image_batch(
        self,
        batch: Any,
        *,
        selected: tuple[TrustedImageReference, ...],
        renew: bool,
    ) -> tuple[Any, ...]:
        """整批校验：数量、顺序与逐项元数据必须与目录一致，状态必须可访问。"""
        if type(batch) is not ImageAccessBatch:
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_dependency_unavailable")
            )
        grants = batch.images
        if len(grants) != len(selected):
            # 数量不符：没有可信的逐图事实，保守丢弃本次所选的全部缓存字节。
            self._discard_selected_bytes(selected)
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_access_denied")
            )
        for reference, grant in zip(selected, grants):
            if (
                type(grant) is not ImageAccessGrant
                or grant.image_id != reference.image_id
                or grant.ordinal != reference.ordinal
                or grant.sha256 != reference.sha256
                or grant.mime_type != reference.mime_type
                or grant.size_bytes != reference.size_bytes
                or grant.width != reference.width
                or grant.height != reference.height
            ):
                # 响应与目录事实逐项不一致：按访问拒绝；逐图事实不可信，
                # 同样保守丢弃本次所选的全部缓存字节，不下载、不转发。
                self._discard_selected_bytes(selected)
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_access_denied")
                )
        denied = tuple(
            reference
            for reference, grant in zip(selected, grants)
            if grant.state != "accessible"
        )
        if denied:
            # 状态拒绝后清掉相关字节引用：之后不得再复用旧字节。
            self._image_cache.discard(
                tuple(reference.image_id for reference in denied)
            )
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_access_denied")
            )
        if renew and any(grant.fetch_url is None for grant in grants):
            # 需要新签名却整批没有地址：签名未取得，什么都不下载。
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_dependency_unavailable")
            )
        return grants

    async def _download_missing(
        self,
        *,
        missing: tuple[TrustedImageReference, ...],
        grants: tuple[Any, ...],
    ) -> None:
        """逐张下载缺失字节并登记校验结果；受控瞬时失败允许按尝试上限重试。"""
        by_id = {str(grant.image_id): grant for grant in grants}
        for reference in missing:
            grant = by_id[str(reference.image_id)]
            # 每次新下载开始前：本地关闭或运行终态后不得再启动新的下载。
            self._fail_if_run_ended()
            timeout = self._seconds_remaining()  # 纯预检：关闭/截止直接拒绝
            loaded: Any = None
            failure: _AttemptFailure | None = None
            deadline_reached = False
            try:
                async with asyncio.timeout(timeout) as limit:
                    loaded = await self._dependencies.image_downloader.fetch(
                        reference=reference, grant=grant
                    )
            except asyncio.CancelledError:
                raise
            except asyncio.TimeoutError:
                if limit.expired():
                    # 本层等待计时器到期：按总时限结束，不作为临时故障重试。
                    deadline_reached = True
                else:
                    failure = _DeterministicAttemptFailure(
                        self._error_observation("tool_execution_failed")
                    )
            except ImageObservationDownloadTimeout:
                failure = _TemporaryAttemptFailure(
                    self._error_observation("tool_temporary_failure")
                )
            except ImageObservationDownloadFailed:
                failure = _DeterministicAttemptFailure(
                    self._error_observation("tool_execution_failed")
                )
            except ImageObservationOriginNotAllowed:
                failure = _DeterministicAttemptFailure(
                    self._error_observation("tool_dependency_unavailable")
                )
            except Exception:
                failure = _DeterministicAttemptFailure(
                    self._error_observation("tool_execution_failed")
                )
            if deadline_reached:
                self._raise_deadline_reached()
            if failure is not None:
                # 在 except 块之外抛出：错误链不携带加载器与传输层异常。
                raise failure from None
            if self._closed or self._image_cache.is_closed:
                # 关闭后迟到的字节不登记、不重填缓存。
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_execution_failed")
                )
            if not self._image_cache.put(reference, loaded):
                # 与目录不一致的已校验内容或容量不允许：确定性失败，不重试。
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_execution_failed")
                )

    def _cached_images(
        self, selected: tuple[TrustedImageReference, ...]
    ) -> tuple[Any, ...]:
        """从运行内缓存取齐所选字节；前置校验后仍缺任何一张即确定性失败。"""
        images: list[Any] = []
        for reference in selected:
            entry = self._image_cache.get(reference)
            if entry is None:
                raise _DeterministicAttemptFailure(
                    self._error_observation("tool_execution_failed")
                )
            images.append(entry.as_loaded_image())
        return tuple(images)

    def _fail_if_closed(self) -> None:
        """本地关闭检查点：迟到的下载、模型结果与状态一律不再登记。"""
        if self._closed:
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_execution_failed")
            )

    def _fail_if_run_ended(self) -> None:
        """运行终态与本地关闭检查点：结束后不得启动新的下载或模型调用。"""
        self._check_run_state()
        self._fail_if_closed()

    def _discard_selected_bytes(
        self, selected: tuple[TrustedImageReference, ...]
    ) -> None:
        """丢弃本次所选图片的缓存字节：没有可信逐图事实时不得复用旧字节。"""
        self._image_cache.discard(
            tuple(reference.image_id for reference in selected)
        )

    async def _run_skill(
        self, parsed: LoadSkillArguments, purpose: BudgetPurpose, *, record: _KeyRecord
    ) -> PreparedToolResult:
        """按需加载：容量 → 预留确认 → 构造 → 纯校验 → 预检 → 核对 → 暂存。

        顺序是硬约束：所有可能失败的业务校验都排在两个写入（证据登记与状态
        提交）之前；本方法只把已校验对象放进暂存通道，正式提交由
        `_execute_locked` 在登记成功后的同一同步临界段完成。
        """
        # 入口防御：本次请求从「无暂存候选」开始，前次残留不得被本次消费。
        self._pending_skill_load = None
        state = self._skill_state
        assert isinstance(state, RunSkillState)  # 预检已确认接线
        if not state.has_capacity_for(parsed.skill_id):
            # 动态容量拒绝：不预留、不确认、不写终态，后续请求必须重新判定。
            raise _UncachedAttemptFailure(
                self._error_observation("tool_access_denied")
            )
        reservation = self._budget.reserve_tool_call(purpose=purpose)
        try:
            self._budget.confirm(reservation)
        except RunBudgetError:
            self._safe_release(reservation)
            raise
        self._note_attempt_started(record)
        definition = skill_definition(parsed.skill_id)
        loaded = LoadedSkill(
            skill_id=definition.skill_id,
            version=definition.version,
            rendered_text=definition.rendered_text,
            estimated_tokens=definition.estimated_tokens,
            evidence_id=self._allocate_evidence_id(),
        )
        prepared = self._prepare_skill_result(loaded)
        try:
            state.validate_load(loaded)
        except SkillLoadRejected:
            # 提交前校验失败：候选构造或状态已变化，本次不写任何状态。
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_execution_failed")
            )
        self._precheck_skill_registration(prepared)
        self._check_run_state()
        self._pending_skill_load = loaded
        return prepared

    def _prepare_skill_result(self, loaded: LoadedSkill) -> PreparedToolResult:
        """策略加载的整形结果：完整正文作摘录，载荷显式标注不是事实证据。"""
        return PreparedToolResult(
            tool_name="load_skill",
            evidence_id=loaded.evidence_id,
            status="ok",
            code=None,
            payload={
                "skill_id": loaded.skill_id,
                "version": loaded.version,
                "rendered_text": loaded.rendered_text,
                "estimated_tokens": loaded.estimated_tokens,
                "is_factual_evidence": False,
            },
            sources=(
                ToolSource(
                    kind="skill",
                    identifier=loaded.skill_id,
                    source_type=SKILL_SOURCE_TYPE,
                    version=loaded.version,
                ),
            ),
            excerpt=loaded.rendered_text,
            excerpt_complete=True,
            omitted_items=0,
        )

    def _precheck_skill_registration(self, prepared: PreparedToolResult) -> None:
        """登记前预检：按 `_register_result` 同款口径实际构造证据与观察的全部字段。

        这里构造的对象只用于验证、不写入任何状态：payload 的规范 JSON 序列化
        与字节上限、ToolEvidence 与 ToolObservation 的每个字段（含摘录上限、
        来源结构与证据编号）都在此实际过一遍。预检与随后正式登记之间不再有
        可失败的业务校验，也不出现 await。
        """
        assert prepared.payload is not None
        try:
            payload_json = json.dumps(
                prepared.payload,
                ensure_ascii=False,
                allow_nan=False,
                separators=(",", ":"),
            )
            payload_bytes = len(payload_json.encode("utf-8"))
        except (TypeError, ValueError):
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_invalid")
            )
        if (
            payload_bytes > MAX_TOOL_RESULT_JSON_BYTES
            or self._stored_bytes + payload_bytes > MAX_STORED_EVIDENCE_JSON_BYTES
        ):
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_too_large")
            )
        assert prepared.evidence_id is not None
        ToolEvidence(
            evidence_id=prepared.evidence_id,
            tool_name=prepared.tool_name,
            sequence=self._sequence,
            payload_json=payload_json,
            payload_bytes=payload_bytes,
            sources=prepared.sources,
            excerpt=prepared.excerpt,
            excerpt_complete=prepared.excerpt_complete,
            omitted_items=prepared.omitted_items,
        )
        ToolObservation(
            status=prepared.status,
            code=prepared.code,
            replayed=False,
            evidence_id=prepared.evidence_id,
            excerpt=prepared.excerpt,
            excerpt_complete=prepared.excerpt_complete,
            omitted_items=prepared.omitted_items,
            sources=prepared.sources,
        )

    # ------------------------------------------------------------------
    # 失败分类与清理
    # ------------------------------------------------------------------

    def _classify_transport_failure(
        self, exc: BaseException, *, meter: ModelAttemptMeter | None
    ) -> None:
        """预算错误原样恢复；受控嵌入失败才可重试；其余保守为确定性失败。"""
        budget_error = restore_budget_error(exc)
        self._cleanup_model_component(meter)
        if budget_error is not None:
            raise budget_error
        if find_embedding_contract_violation(exc) is not None or (
            meter is not None and meter.contract_violation
        ):
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_invalid")
            )
        if find_embedding_attempt_failure(exc) is not None:
            raise _TemporaryAttemptFailure(
                self._error_observation("tool_temporary_failure")
            )
        raise _DeterministicAttemptFailure(
            self._error_observation("tool_execution_failed")
        )

    def _cleanup_model_component(self, meter: ModelAttemptMeter | None) -> None:
        """已开始恰结算一次；未开始只释放；清理不覆盖正在传播的原始错误。"""
        if meter is None:
            return
        meter.settle_once()
        meter.release_unstarted()

    def _observe_model_settlement(self, fact: ModelAttemptSettlement) -> None:
        observer = self._settlement_observer
        if observer is not None:
            observer(fact)

    def _note_settlement_observation_failure(self) -> None:
        self._observation_failures.append("observation_callback_failed")

    def _safe_release(self, reservation: object) -> None:
        try:
            self._budget.release(reservation)
        except RunBudgetError:
            pass

    # ------------------------------------------------------------------
    # 证据登记与观察构造
    # ------------------------------------------------------------------

    def _allocate_evidence_id(self) -> str:
        self._sequence += 1
        return f"ev-{self._evidence_token}-{self._sequence:06d}"

    def _register_result(self, prepared: PreparedToolResult) -> ToolObservation:
        if prepared.payload is None:
            return ToolObservation(
                status=prepared.status,
                code=prepared.code,
                replayed=False,
                evidence_id=None,
                excerpt=prepared.excerpt,
                excerpt_complete=prepared.excerpt_complete,
                omitted_items=prepared.omitted_items,
                sources=prepared.sources,
            )
        try:
            payload_json = json.dumps(
                prepared.payload,
                ensure_ascii=False,
                allow_nan=False,
                separators=(",", ":"),
            )
            payload_bytes = len(payload_json.encode("utf-8"))
        except (TypeError, ValueError):
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_invalid")
            )
        if (
            payload_bytes > MAX_TOOL_RESULT_JSON_BYTES
            or self._stored_bytes + payload_bytes > MAX_STORED_EVIDENCE_JSON_BYTES
        ):
            raise _DeterministicAttemptFailure(
                self._error_observation("tool_result_too_large")
            )
        assert prepared.evidence_id is not None
        evidence = ToolEvidence(
            evidence_id=prepared.evidence_id,
            tool_name=prepared.tool_name,
            sequence=self._sequence,
            payload_json=payload_json,
            payload_bytes=payload_bytes,
            sources=prepared.sources,
            excerpt=prepared.excerpt,
            excerpt_complete=prepared.excerpt_complete,
            omitted_items=prepared.omitted_items,
        )
        self._evidence[evidence.evidence_id] = evidence
        self._stored_bytes += payload_bytes
        return ToolObservation(
            status=prepared.status,
            code=prepared.code,
            replayed=False,
            evidence_id=evidence.evidence_id,
            excerpt=prepared.excerpt,
            excerpt_complete=prepared.excerpt_complete,
            omitted_items=prepared.omitted_items,
            sources=prepared.sources,
        )

    def _error_observation(
        self, code: ToolErrorCode, *, excerpt: str | None = None
    ) -> ToolObservation:
        status: ToolObservationStatus
        if code == "tool_dependency_unavailable":
            status = "unavailable"
        elif code == "tool_temporary_failure":
            status = "temporary_failure"
        else:
            status = "error"
        return ToolObservation(
            status=status,
            code=code,
            replayed=False,
            evidence_id=None,
            excerpt=excerpt if excerpt is not None else _ERROR_MESSAGES[code],
            excerpt_complete=True,
            omitted_items=0,
            sources=(),
        )

    # ------------------------------------------------------------------
    # 运行状态核对
    # ------------------------------------------------------------------

    def _check_run_state(self) -> None:
        snapshot = self._budget.snapshot()
        if snapshot.closed_reason == "token_overdrawn":
            raise RunBudgetError(
                "运行预算已因 token 超限锁定，禁止新的工具执行",
                code="token_overdrawn",
            )
        if snapshot.closed_reason is not None:
            raise RunBudgetError(
                "运行预算已关闭，禁止新的工具执行", code="budget_closed"
            )
        if snapshot.seconds_remaining <= 0:
            raise RunBudgetError("已到达运行截止时间", code="deadline_reached")

    def _seconds_remaining(self) -> float:
        self._check_run_state()
        return self._budget.snapshot().seconds_remaining


def _observation_fingerprint(
    *, target: str, labels: tuple[tuple[str, int], ...]
) -> str:
    """本次观察请求的确定性指纹：绑定目标与按序编号，供单次门面核对。

    只在进程内做相等比较：不落日志、不进入模型参数、证据与错误链，也不是
    授权凭据；门面据此拒绝换目标或用另一批图片的迟到调用。
    """
    return json.dumps(
        {"target": target, "images": [[text, ordinal] for text, ordinal in labels]},
        ensure_ascii=False,
        separators=(",", ":"),
    )
