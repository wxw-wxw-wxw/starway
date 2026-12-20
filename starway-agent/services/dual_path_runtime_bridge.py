"""任务 14：双路径领域释放 → Runtime 协议结果的薄桥接。

只做一件事：把**真实**领域释放结果转换成协议 1.5 的主结果载荷与轻量步骤事件。
它不驱动领域、不调用模型、不读写数据库。

边界与承诺：

- **只有真实可发布结果能形成正文**：结果必须携带领域在释放时刻产出的公开只读
  **权威释放绑定**，且该绑定与执行器交来的**期望运行身份**（运行编号、回答模式、
  原预算、原执行器）逐项同一；"对象类型正确"不是放行证明。``UpgradeResult``、
  解题侧补问结果、裸候选、原始模型 JSON、普通字符串一律固定拒绝。
- **真实事实核验**：控制器分支还读取借用 loop 的**现场**绑定，要求已封存、
  阶段为 candidate_pending_check、候选代次/编号一致、候选权威指纹一致、
  放行时的冻结正文未被改写；简化分支核对强度与检查项数来自真实报表。
- **首个 await 前冻结**：本模块的转换函数全部同步、零 await，正文与元数据从
  公开字段独立重建为冻结协议对象。
- 计量与版本只报告真实事实：缺失就是 ``None``，绝不伪造 0，也不合并覆盖不同
  角色的版本标识。
- 步骤编号由 :class:`StepRecorder` 在请求范围内稳定递增地分配。
"""

from __future__ import annotations

import collections
import sys
from dataclasses import dataclass, field
from typing import Callable, NoReturn
from uuid import UUID

from agent.dual_path.agent_loop import (
    AgentLoopClarificationResult,
    candidate_content_fingerprint,
    freeze_candidate_text,
)
from agent.dual_path.revision_controller import (
    ControllerClarification,
    ControllerRelease,
    ControllerReleaseBinding,
    is_issued_release as controller_release_is_issued,
    issued_release_for_run as controller_issued_for_run,
    retire_issued_release as retire_controller_release,
)
from agent.dual_path.simple_workflow import (
    CheckedCandidateResult,
    ClarificationResult,
    SimpleReleaseBinding,
    UpgradeResult,
    is_issued_release as simple_release_is_issued,
    issued_release_for_run as simple_issued_for_run,
    retire_issued_release as retire_simple_release,
)
from agent.dual_path.types import (
    AnswerCandidate,
    ClarificationRequest,
)
from contracts.agent_runtime import (
    AGENT_RUNTIME_CONTRACT_VERSION,
    AgentRuntimeImage,
    AgentRuntimeMainResultOutput,
    AgentRuntimeRequest,
    AgentRuntimeStep,
)

PROTOCOL_VERSION = AGENT_RUNTIME_CONTRACT_VERSION

# 桥接固定错误：只携带固定错误码与安全中文消息，不含正文或模型输出。
_MESSAGES: dict[str, str] = {
    "dual_path_result_invalid": "双路径结果无法形成受控的协议载荷。",
    "dual_path_release_unbound": "结果没有真实释放绑定，不能作为放行证据。",
    "dual_path_release_unissued": "释放绑定不是由真实生产对象签发，不能作为放行证据。",
    "dual_path_release_mismatch": "释放绑定与本次运行身份不一致。",
    "dual_path_observation_incomplete": "本次运行的真实行动观察不完整，不能按成功报告。",
    "dual_path_step_invalid": "轻量步骤编号必须稳定递增且不重复。",
    "dual_path_step_role_invalid": "轻量步骤角色与阶段组合不受控。",
}


class DualPathBridgeError(ValueError):
    """桥接层固定错误：错误码 + 固定中文消息，不回显任何正文。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


def _fail(code: str) -> NoReturn:
    raise DualPathBridgeError(_MESSAGES[code], code=code)


@dataclass(frozen=True)
class DualPathRunBinding:
    """执行器交给桥接的**期望运行身份**。

    任务 16 的正式装配在这里放入真实的运行编号、回答模式、原预算与原执行器；
    测试显式构造同一份身份。桥接据此核对领域释放绑定是否真的来自**这一次运行**，
    而不是同类型的另一份对象。
    """

    run_id: UUID
    answer_mode: str
    budget: object = field(repr=False)
    executor: object = field(repr=False)


# ---------------------------------------------------------------------------
# 轻量步骤：受控记录器
# ---------------------------------------------------------------------------


# 真实工具名到轻量步骤阶段的封闭映射（记忆检索、Skill、课程检索、图片观察、
# 计算）：与 ProgressStage 受控字面量一一对应，不接受模型或调用方自报的新名字。
_TOOL_STAGE_BY_NAME: dict[str, str] = {
    "calculate": "calculating",
    "observe_image": "observing_image",
    "memory_search": "retrieving",
    "memory_detail": "retrieving",
    "course_search": "retrieving",
    "load_skill": "retrieving",
}


@dataclass(frozen=True)
class RecordedStep:
    """一条已登记的轻量步骤事实（不含任何探索正文）。"""

    sequence: int
    role: str
    stage: str
    action: str | None
    status: str
    duration_ms: int | None
    code: str | None
    evidence_refs: tuple[str, ...]


@dataclass
class StepRecorder:
    """请求范围内的轻量步骤登记器：稳定递增编号、受控角色/阶段组合。

    真实驱动领域的调用方在观察到一个受控行动事实时调用 :meth:`record`；
    本类只做结构校验与编号分配，不接受自由文本。
    """

    _steps: list[RecordedStep] = field(default_factory=list)
    _observer: Callable[[RecordedStep], None] | None = field(default=None, repr=False)
    _calculation_observer: Callable[..., None] | None = field(default=None, repr=False)

    def record(
        self,
        *,
        role: str,
        stage: str,
        status: str,
        action: str | None = None,
        duration_ms: int | None = None,
        code: str | None = None,
        evidence_refs: tuple[str, ...] = (),
    ) -> RecordedStep:
        """登记一条步骤事实；编号由本类在请求范围内稳定递增地分配。"""
        sequence = len(self._steps) + 1
        step = RecordedStep(
            sequence=sequence,
            role=role,
            stage=stage,
            action=action,
            status=status,
            duration_ms=duration_ms,
            code=code,
            evidence_refs=tuple(evidence_refs),
        )
        # 用协议模型严格校验：非法角色/阶段/动作/状态/耗时/证据引用在
        # 登记处即固定拒绝，绝不把非法步骤发出去。
        AgentRuntimeStep(
            sequence=step.sequence,
            role=step.role,  # type: ignore[arg-type]
            stage=step.stage,  # type: ignore[arg-type]
            action=step.action,  # type: ignore[arg-type]
            status=step.status,  # type: ignore[arg-type]
            duration_ms=step.duration_ms,
            code=step.code,
            evidence_refs=step.evidence_refs,
        )
        self._steps.append(step)
        if self._observer is not None:
            try:
                self._observer(step)
            except BaseException:
                # Observation is best-effort and must never alter validated
                # registration or the business execution path.
                try:
                    sys.stderr.write("answer_diagnostic_observer_failed\n")
                except Exception:
                    pass
        return step

    @property
    def steps(self) -> tuple[RecordedStep, ...]:
        return tuple(self._steps)

    def record_action(self, fact: object) -> RecordedStep | None:
        """把**真实工具执行**的受控事实映射成一条轻量步骤。

        映射是封闭的：角色由预算用途决定（work→solver、verification→checker；
        其余一律视为 system）；阶段由工具名决定（calculate→calculating、
        observe_image→observing_image、其余检索类工具→retrieving）；动作恒为
        call_tool；状态由观察状态决定；错误码与证据编号只在真实存在时携带。
        不认识的形状直接忽略（返回 None），绝不伪造一条步骤。
        """
        if getattr(fact, "is_domain_stage_fact", False) is True:
            role = getattr(fact, "role", None)
            stage = getattr(fact, "stage", None)
            status = getattr(fact, "status", None)
            if (role, stage, status) not in {
                ("classifier", "classifying", "started"),
                ("classifier", "classifying", "succeeded"),
                ("classifier", "classifying", "failed"),
                ("simple_generator", "generating_candidate", "started"),
                ("simple_generator", "generating_candidate", "succeeded"),
                ("simple_generator", "generating_candidate", "failed"),
                ("solver", "generating_candidate", "started"),
                ("solver", "generating_candidate", "succeeded"),
                ("solver", "generating_candidate", "failed"),
                ("solver", "generating_candidate", "skipped"),
                ("solver", "revising", "started"),
                ("solver", "revising", "succeeded"),
                ("solver", "revising", "failed"),
                ("solver", "revising", "skipped"),
                ("checker", "checking", "started"),
                ("checker", "checking", "succeeded"),
                ("checker", "checking", "failed"),
            }:
                return None
            return self.record(role=role, stage=stage, status=status)

        tool_name = getattr(fact, "tool_name", None)
        purpose = getattr(fact, "purpose", None)
        status = getattr(fact, "status", None)
        if not isinstance(tool_name, str) or not isinstance(purpose, str):
            return None
        if not isinstance(status, str):
            return None

        stage = _TOOL_STAGE_BY_NAME.get(tool_name)
        if stage is None:
            return None

        role = "solver" if purpose == "work" else (
            "checker" if purpose == "verification" else "system"
        )
        step_status = "succeeded" if status == "ok" else "failed"

        code = getattr(fact, "code", None)
        if not isinstance(code, str) or not code:
            code = None

        evidence_id = getattr(fact, "evidence_id", None)
        refs: tuple[str, ...] = ()
        if isinstance(evidence_id, str) and evidence_id:
            refs = (evidence_id,)

        duration = getattr(fact, "duration_seconds", None)
        duration_ms: int | None = None
        if isinstance(duration, (int, float)) and not isinstance(duration, bool):
            if duration >= 0:
                duration_ms = int(duration * 1000)

        recorded = self.record(
            role=role,
            stage=stage,
            status=step_status,
            action="call_tool",
            duration_ms=duration_ms,
            code=code,
            evidence_refs=refs,
        )
        failures = getattr(fact, "calculation_failures", ())
        if tool_name == "calculate" and failures and self._calculation_observer is not None:
            try:
                self._calculation_observer(role=role, sequence=recorded.sequence,
                    items=failures, replayed=getattr(fact, "replayed", False))
            except Exception:
                sys.stderr.write("answer_diagnostic_observer_failed\n")
        return recorded

    def to_protocol_steps(self) -> tuple[AgentRuntimeStep, ...]:
        """把已登记步骤转换为协议对象；编号必须仍然稳定递增。"""
        protocol: list[AgentRuntimeStep] = []
        expected = 1
        for step in self._steps:
            if step.sequence != expected:
                _fail("dual_path_step_invalid")
            expected += 1
            protocol.append(
                AgentRuntimeStep(
                    sequence=step.sequence,
                    role=step.role,  # type: ignore[arg-type]
                    stage=step.stage,  # type: ignore[arg-type]
                    action=step.action,  # type: ignore[arg-type]
                    status=step.status,  # type: ignore[arg-type]
                    duration_ms=step.duration_ms,
                    code=step.code,
                    evidence_refs=step.evidence_refs,
                )
            )
        return tuple(protocol)


# ---------------------------------------------------------------------------
# 版本与计量提取：只报告真实事实
# ---------------------------------------------------------------------------


def _unanimous_version(
    records: tuple[object, ...],
    attribute: str,
) -> str | None:
    """从真实调用记录里提取唯一版本标识；不一致或缺省返回 None。"""
    seen: set[str] = set()
    for record in records:
        value = getattr(record, attribute, None)
        if value is None:
            return None
        if not isinstance(value, str) or not value:
            return None
        seen.add(value)
    if len(seen) != 1:
        return None
    return next(iter(seen))


def _usage_estimated(records: tuple[object, ...]) -> bool | None:
    """任何一次结算采用保守估算即为 True；无记录时如实报告未知。"""
    if not records:
        return None
    estimated = False
    for record in records:
        charge = getattr(record, "charge", None)
        if charge is None:
            continue
        if getattr(charge, "is_estimated", False):
            estimated = True
    return estimated


def _snapshot_field(snapshot: object, name: str) -> int | None:
    """从真实预算快照取整数字段；缺失时返回 None（不伪造 0）。"""
    value = getattr(snapshot, name, None)
    if value is None:
        return None
    if isinstance(value, bool) or not isinstance(value, int):
        return None
    if value < 0:
        return None
    return value


def _common_versions(records: tuple[object, ...]) -> dict[str, str | None]:
    return {
        "config_version": _unanimous_version(records, "config_version"),
        "prompt_version": _unanimous_version(records, "prompt_version"),
        "schema_version": _unanimous_version(records, "schema_version"),
    }


# ---------------------------------------------------------------------------
# 真实运行身份核验
# ---------------------------------------------------------------------------


def _require_run_identity(
    *,
    request: AgentRuntimeRequest,
    binding: DualPathRunBinding | None,
    run_id: UUID,
    budget: object,
    executor: object,
    mode: str,
) -> None:
    """核对释放绑定确实来自本次运行：身份、回答模式、原预算与原执行器。"""
    if binding is None:
        _fail("dual_path_release_unbound")

    if request.run_id != binding.run_id:
        _fail("dual_path_release_mismatch")

    if request.answer_mode != binding.answer_mode:
        _fail("dual_path_release_mismatch")

    if run_id != request.run_id:
        _fail("dual_path_result_invalid")

    if budget is not binding.budget or executor is not binding.executor:
        _fail("dual_path_release_mismatch")

    if mode != request.answer_mode:
        _fail("dual_path_result_invalid")


def _require_simple_binding(
    binding: SimpleReleaseBinding | None,
    *,
    request: AgentRuntimeRequest,
    expected_kind: str,
    expected_strength: str | None,
    expected_items: int,
    run_binding: DualPathRunBinding | None,
) -> SimpleReleaseBinding:
    if type(binding) is not SimpleReleaseBinding:
        _fail("dual_path_release_unbound")

    # 释放来源证明：必须是本层真实释放点登记过的那一份对象。
    if not simple_release_is_issued(binding):
        _fail("dual_path_release_unissued")

    _require_run_identity(
        request=request,
        binding=run_binding,
        run_id=binding.run_id,
        budget=binding.budget,
        executor=binding.executor,
        mode=binding.mode,
    )

    if binding.release_kind != expected_kind:
        _fail("dual_path_result_invalid")

    if binding.strength != expected_strength:
        _fail("dual_path_result_invalid")

    if binding.checked_item_count != expected_items:
        _fail("dual_path_result_invalid")

    # 确定性强度必须来自真实检查项；结构强度不得伪造证据编号。
    if binding.strength == "deterministic":
        if binding.checked_item_count < 1 or not binding.calculation_evidence_id:
            _fail("dual_path_result_invalid")
    elif binding.calculation_evidence_id is not None:
        _fail("dual_path_result_invalid")

    return binding


def _require_controller_binding(
    binding: ControllerReleaseBinding | None,
    *,
    request: AgentRuntimeRequest,
    expected_kind: str,
    run_binding: DualPathRunBinding | None,
) -> ControllerReleaseBinding:
    if type(binding) is not ControllerReleaseBinding:
        _fail("dual_path_release_unbound")

    # 释放来源证明：必须是本层真实释放点登记过的那一份对象。
    if not controller_release_is_issued(binding):
        _fail("dual_path_release_unissued")

    _require_run_identity(
        request=request,
        binding=run_binding,
        run_id=binding.run_id,
        budget=binding.budget,
        executor=binding.executor,
        mode=binding.mode,
    )

    if binding.release_kind != expected_kind:
        _fail("dual_path_result_invalid")

    # 借用 loop 的**现场**绑定：封存事实与阶段不取过期快照。
    live = binding.loop.trusted_run_binding()
    if (
        live.run_id != request.run_id
        or live.budget is not binding.budget
        or live.executor is not binding.executor
    ):
        _fail("dual_path_release_mismatch")

    return binding


def _require_live_text_agrees(
    *,
    frozen: str,
    live_value: object,
) -> None:
    """冻结快照必须与释放后仍可见的正文一致：被改写即拒绝。"""
    if not isinstance(live_value, str) or live_value != frozen:
        _fail("dual_path_release_mismatch")


def _require_live_missing_agrees(
    *,
    frozen: tuple[str, ...],
    live_value: object,
) -> None:
    """冻结的缺项快照必须与释放后的缺项一致：被改写即拒绝。"""
    if not isinstance(live_value, (tuple, list)):
        _fail("dual_path_release_mismatch")
    if tuple(live_value) != frozen:
        _fail("dual_path_release_mismatch")


def _require_observations_complete(executor: object) -> None:
    """观察失败即失败关闭：只读诊断非空时不允许按成功发布。"""
    diagnostics = getattr(executor, "observation_diagnostics", None)
    if diagnostics is None:
        return
    try:
        failures = diagnostics()
    except Exception:
        _fail("dual_path_observation_incomplete")
    if failures:
        _fail("dual_path_observation_incomplete")


def _require_clarification(clarification: object) -> ClarificationRequest:
    if type(clarification) is not ClarificationRequest:
        _fail("dual_path_result_invalid")
    return clarification


# ---------------------------------------------------------------------------
# 领域结果 → 协议主结果载荷
# ---------------------------------------------------------------------------


def build_main_result_from_release(
    *,
    request: AgentRuntimeRequest,
    release: ControllerRelease,
    binding: DualPathRunBinding | None,
) -> AgentRuntimeMainResultOutput:
    """真实控制器释放 → 正式答案载荷（完整智能体路径、语义强度）。"""
    if type(release) is not ControllerRelease:
        _fail("dual_path_result_invalid")

    answer = release.answer
    release_binding = _require_controller_binding(
        release.binding,
        request=request,
        expected_kind="release",
        run_binding=binding,
    )

    # 正文一律取**冻结快照**，不从释放后可变对象重新取值；再核对现场对象
    # 是否仍与快照一致（被改写即拒绝）。
    body = release_binding.frozen_content
    if not isinstance(body, str) or not body.strip():
        _fail("dual_path_result_invalid")
    _require_live_text_agrees(
        frozen=body,
        live_value=release.answer.candidate.content,
    )

    # 封存事实与阶段：必须有真实封存，且借用实例仍停在待核查候选上。
    live = release_binding.loop.trusted_run_binding()
    if live.sealed is not True or live.stage != "candidate_pending_check":
        _fail("dual_path_release_mismatch")

    # 候选身份成对关系与权威指纹：全部取冻结快照，并与现场对象核对。
    if (
        release_binding.candidate_generation is None
        or release_binding.candidate_id is None
    ):
        _fail("dual_path_result_invalid")
    if (
        answer.candidate_generation != release_binding.candidate_generation
        or answer.candidate_id != release_binding.candidate_id
    ):
        _fail("dual_path_result_invalid")

    fingerprint = candidate_content_fingerprint(
        freeze_candidate_text(answer.candidate)
    )
    if (
        release_binding.candidate_fingerprint is None
        or fingerprint != release_binding.candidate_fingerprint
    ):
        _fail("dual_path_release_mismatch")

    if release_binding.frozen_missing_information:
        _fail("dual_path_result_invalid")

    snapshot = release.budget_snapshot
    records = tuple(release.call_records)
    versions = _common_versions(records)

    output = AgentRuntimeMainResultOutput(
        run_id=str(request.run_id),
        result_kind="answer",
        answer_mode=request.answer_mode,
        execution_path="agent",
        upgraded_from_simple=bool(release_binding.upgraded_from_simple),
        candidate_generation=release_binding.candidate_generation,
        candidate_id=str(release_binding.candidate_id),
        check_strength="semantic",
        termination_reason="answer_released",
        body=body,
        source_run_id=_source_run_id(request),
        solver_turns_started=_snapshot_field(snapshot, "solver_turns_started"),
        model_requests_started=_snapshot_field(snapshot, "model_requests_started"),
        tool_calls_started=_snapshot_field(snapshot, "tool_calls_started"),
        verification_turns_started=_snapshot_field(
            snapshot, "verification_turns_started"
        ),
        revision_count=release_binding.revision_count,
        charged_tokens=_snapshot_field(snapshot, "charged_tokens"),
        usage_estimated=_usage_estimated(records),
        config_version=versions["config_version"],
        prompt_version=versions["prompt_version"],
        schema_version=versions["schema_version"],
        protocol_version=PROTOCOL_VERSION,
    )
    retire_controller_release(release_binding)
    return output


def build_main_result_from_simple(
    *,
    request: AgentRuntimeRequest,
    checked: CheckedCandidateResult,
    binding: DualPathRunBinding | None,
) -> AgentRuntimeMainResultOutput:
    """真实简化放行 → 正式答案载荷（简化路径、结构或确定性强度）。"""
    if type(checked) is not CheckedCandidateResult:
        _fail("dual_path_result_invalid")

    report = checked.report
    strength = report.strength
    if strength not in ("structure", "deterministic"):
        _fail("dual_path_result_invalid")

    simple_binding = _require_simple_binding(
        checked.binding,
        request=request,
        expected_kind="candidate",
        expected_strength=strength,
        expected_items=report.checked_item_count,
        run_binding=binding,
    )

    # 正文一律取冻结快照，再核对现场候选是否仍一致。
    body = simple_binding.frozen_content
    if not isinstance(body, str) or not body.strip():
        _fail("dual_path_result_invalid")
    _require_live_text_agrees(
        frozen=body,
        live_value=checked.candidate.content,
    )
    if simple_binding.frozen_missing_information:
        _fail("dual_path_result_invalid")

    # 计量一律取**释放时刻的冻结副本**，不在桥接里重新读取活动预算。
    records = simple_binding.frozen_call_records
    versions = _common_versions(records)
    snapshot = simple_binding.frozen_budget_snapshot

    output = AgentRuntimeMainResultOutput(
        run_id=str(request.run_id),
        result_kind="answer",
        answer_mode=request.answer_mode,
        execution_path="simple_workflow",
        # 简化路径不得声称升级。
        upgraded_from_simple=False,
        check_strength=strength,
        termination_reason="answer_released",
        body=body,
        source_run_id=_source_run_id(request),
        solver_turns_started=(
            None if snapshot is None else _snapshot_field(snapshot, "solver_turns_started")
        ),
        model_requests_started=(
            None
            if snapshot is None
            else _snapshot_field(snapshot, "model_requests_started")
        ),
        tool_calls_started=(
            None if snapshot is None else _snapshot_field(snapshot, "tool_calls_started")
        ),
        verification_turns_started=(
            None
            if snapshot is None
            else _snapshot_field(snapshot, "verification_turns_started")
        ),
        charged_tokens=(
            None if snapshot is None else _snapshot_field(snapshot, "charged_tokens")
        ),
        usage_estimated=_usage_estimated(records),
        config_version=versions["config_version"],
        prompt_version=versions["prompt_version"],
        schema_version=versions["schema_version"],
        protocol_version=PROTOCOL_VERSION,
    )
    retire_simple_release(simple_binding)
    return output


def build_main_result_from_clarification(
    *,
    request: AgentRuntimeRequest,
    clarification: ClarificationResult | ControllerClarification,
    binding: DualPathRunBinding | None,
) -> AgentRuntimeMainResultOutput:
    """真实通用补问（简化或控制器）→ 补问载荷（无强度、无候选身份）。"""
    if isinstance(clarification, ClarificationResult):
        _require_clarification(clarification.clarification)
        simple_binding = _require_simple_binding(
            clarification.binding,
            request=request,
            expected_kind="clarification",
            expected_strength=None,
            expected_items=0,
            run_binding=binding,
        )
        released_binding = simple_binding
        execution_path = "simple_workflow"
        upgraded = False
        # 简化补问同样取释放时刻的冻结计量，而不是 snapshot=None。
        records = simple_binding.frozen_call_records
        snapshot = simple_binding.frozen_budget_snapshot
        live_value = clarification.clarification
        # 简化路径没有修正段：真实修正次数就是 0。
        revision_count: int | None = 0
    elif isinstance(clarification, ControllerClarification):
        _require_clarification(clarification.clarification)
        controller_binding = _require_controller_binding(
            clarification.binding,
            request=request,
            expected_kind="clarification",
            run_binding=binding,
        )
        if controller_binding.candidate_fingerprint is not None:
            _fail("dual_path_result_invalid")
        released_binding = controller_binding
        execution_path = "agent"
        upgraded = bool(controller_binding.upgraded_from_simple)
        records = tuple(clarification.call_records)
        snapshot = clarification.budget_snapshot
        live_value = clarification.clarification
        # 控制器补问如实映射真实权威释放事实里的修正次数，绝不写死。
        revision_count = controller_binding.revision_count
    else:
        _fail("dual_path_result_invalid")

    # 补问的正文与**完整、有序缺项**一律取冻结快照；现场对象被改写即拒绝。
    question = released_binding.frozen_content
    if not isinstance(question, str) or not question.strip():
        _fail("dual_path_result_invalid")
    missing = released_binding.frozen_missing_information
    if not missing:
        _fail("dual_path_result_invalid")

    _require_live_text_agrees(
        frozen=question,
        live_value=live_value.question,
    )
    _require_live_missing_agrees(
        frozen=missing,
        live_value=live_value.missing_information,
    )

    versions = _common_versions(records)

    output = AgentRuntimeMainResultOutput(
        run_id=str(request.run_id),
        result_kind="clarification",
        answer_mode=request.answer_mode,
        execution_path=execution_path,
        upgraded_from_simple=upgraded,
        termination_reason="clarification_released",
        body=question,
        missing_information=missing,
        source_run_id=_source_run_id(request),
        solver_turns_started=(
            None
            if snapshot is None
            else _snapshot_field(snapshot, "solver_turns_started")
        ),
        model_requests_started=(
            None
            if snapshot is None
            else _snapshot_field(snapshot, "model_requests_started")
        ),
        tool_calls_started=(
            None
            if snapshot is None
            else _snapshot_field(snapshot, "tool_calls_started")
        ),
        verification_turns_started=(
            None
            if snapshot is None
            else _snapshot_field(snapshot, "verification_turns_started")
        ),
        # 修正次数取真实权威释放事实，绝不写死。
        revision_count=revision_count,
        charged_tokens=(
            None if snapshot is None else _snapshot_field(snapshot, "charged_tokens")
        ),
        usage_estimated=_usage_estimated(records),
        config_version=versions["config_version"],
        prompt_version=versions["prompt_version"],
        schema_version=versions["schema_version"],
        protocol_version=PROTOCOL_VERSION,
    )
    if isinstance(clarification, ClarificationResult):
        retire_simple_release(released_binding)
    else:
        retire_controller_release(released_binding)
    return output


def _source_run_id(request: AgentRuntimeRequest) -> str | None:
    """通用继续运行如实镜像来源运行；普通运行没有来源。"""
    context = request.continuation_context
    if context is None:
        return None
    return context.source_run_id


def build_main_result(
    *,
    request: AgentRuntimeRequest,
    result: object,
    binding: DualPathRunBinding | None,
    session_call_records: tuple[object, ...] | None = None,
) -> AgentRuntimeMainResultOutput:
    """把任一真实领域释放结果转换成协议主结果载荷。

    ``UpgradeResult`` 与 ``AgentLoopClarificationResult`` 不是可发布的最终结果：
    前者必须交到原预算的 Agent/核查控制器，后者是解题侧补问、缺候选身份，二者
    都在这里固定拒绝。
    """
    try:
        # 真实行动观察必须完整：观察失败（固定诊断、无正文）时失败关闭，
        # 不得静默丢失必需步骤后继续声称成功。它同样在撤销保护之内——
        # 任何终止性拒绝都必须立即撤销本次真实绑定的签发资格。
        if binding is not None:
            _require_observations_complete(binding.executor)

        output = _dispatch_main_result(
            request=request, result=result, binding=binding
        )
        if session_call_records is None:
            return output
        if type(session_call_records) is not tuple:
            _fail("dual_path_release_mismatch")
        from agent.dual_path.model_client import ModelCallRecord

        if any(type(record) is not ModelCallRecord for record in session_call_records):
            _fail("dual_path_release_mismatch")
        released_records: tuple[object, ...] = ()
        for name in ("call_records",):
            value = getattr(result, name, ())
            if isinstance(value, tuple):
                released_records += value
        frozen = getattr(getattr(result, "binding", None), "frozen_call_records", ())
        if isinstance(frozen, tuple):
            released_records += frozen
        if any(
            sum(existing is record for existing in session_call_records) != 1
            for record in released_records
        ):
            _fail("dual_path_release_mismatch")
        versions = _common_versions(session_call_records)
        return output.model_copy(
            update={
                **versions,
                "usage_estimated": _usage_estimated(session_call_records),
            }
        )
    except (KeyboardInterrupt, SystemExit):  # pragma: no cover - 解释器级信号
        raise
    except BaseException:
        # **所有失败出口统一保护**：桥接拒绝、读取真实绑定/预算/调用层产生的
        # RunBudgetError、ModelClientError，以及任何转换或校验异常，都在此撤销
        # 本次真实绑定的签发资格，不等 GC。
        #
        # 纪律：不吞错（原异常类型与固定码原样抛出）、取消与关闭信号原样传播
        # （CancelledError 属 BaseException，撤销后重新抛出）、撤销自身失败只记
        # 无正文固定诊断，绝不用它覆盖主故障，也绝不因此放行。
        _revoke_release_quietly(result)
        raise


def revoke_release(result: object) -> None:
    """按**对象同一性**撤销真实释放绑定的签发资格。

    伪造/替换的同类型绑定不在台账里，撤销它们不会影响任何真实签发记录；
    失败运行 A 的撤销也不可能触及合法运行 B（不同对象、不同运行编号）。
    不清空全局台账、不关闭借用资源。
    """
    binding = getattr(result, "binding", None)
    revoke_binding(binding)


def revoke_binding(binding: object) -> None:
    """按**对象同一性**撤销一个已签发的真实绑定（类型决定归属台账）。"""
    if type(binding) is SimpleReleaseBinding:
        retire_simple_release(binding)
    elif type(binding) is ControllerReleaseBinding:
        retire_controller_release(binding)


def _matching_issued_binding(*, run_id: object, budget: object, executor: object) -> object | None:
    """权威只读查找：本运行仍签发、且**预算与执行器对象同一**的那一个绑定。

    只按运行编号取出对象本身，再逐项核对同一性；不按运行编号批量清理台账，
    也不触碰其它运行。
    """
    for lookup in (simple_issued_for_run, controller_issued_for_run):
        binding = lookup(run_id)
        if binding is None:
            continue
        if getattr(binding, "budget", None) is not budget:
            continue
        if getattr(binding, "executor", None) is not executor:
            continue
        return binding
    return None


def run_has_issued_binding(*, run_id: object, budget: object, executor: object) -> bool:
    """只读：本运行是否仍有匹配身份的真实签发（不撤销、不改台账）。"""
    return _matching_issued_binding(run_id=run_id, budget=budget, executor=executor) is not None


def revoke_run_issued_bindings(
    *, run_id: object, budget: object, executor: object
) -> None:
    """撤销**本运行**已签发的真实绑定——**不依赖 runner 是否返回**。

    它从"真实签发时刻"的权威归属出发：runner 仍在等待时（尚未返回结果对象）
    也能立即撤销资格。身份不符（预算或执行器不是原对象）一律不动，因此
    不会误伤其它运行；失败只记固定诊断。
    """
    binding = _matching_issued_binding(run_id=run_id, budget=budget, executor=executor)
    if binding is None:
        return
    try:
        revoke_binding(binding)
    except BaseException:
        _quiet_diagnostic("revocation_failed")


# 撤销收口自身的失败诊断（**只放固定码**，无正文、无对象引用、有界）。
_REVOKE_DIAGNOSTICS: collections.deque[str] = collections.deque(maxlen=32)


def revocation_diagnostics() -> tuple[str, ...]:
    """只读诊断：撤销收口曾失败过的固定码（不含正文，不持有任何对象）。"""
    return tuple(_REVOKE_DIAGNOSTICS)


def settlement_diagnostics() -> tuple[str, ...]:
    """只读诊断：**全部收口出口**曾失败过的固定码（不含正文，不持有对象）。

    与 :func:`revocation_diagnostics` 读同一条有界通道；每个出口放**各自**
    的固定标签（如撤销失败 `revocation_failed`、预算关闭失败
    `budget_close_failed`），因此一种出口的失败不会被另一种的同名诊断掩盖。
    """
    return tuple(_REVOKE_DIAGNOSTICS)


def _quiet_diagnostic(code: str) -> None:
    _REVOKE_DIAGNOSTICS.append(code)


def record_settlement_failure(code: str) -> None:
    """登记一次收口失败（**只放固定码**，无正文、有界、不持有对象）。

    不重试、不放行、不改变控制流；也**不**因此宣称对应动作已完成。
    """
    _quiet_diagnostic(code)


def record_revocation_failure(code: str = "revocation_failed") -> None:
    """登记一次撤销收口失败（`record_settlement_failure` 的既有别名）。"""
    record_settlement_failure(code)


def revoke_release_quietly(result: object) -> None:
    """撤销但**绝不覆盖主故障**：失败只记固定诊断，不放行、不重试。"""
    try:
        revoke_release(result)
    except BaseException:
        _quiet_diagnostic("bridge_revoke_failed")


# 兼容既有内部调用名（第八轮起公开为 revoke_release_quietly）。
_revoke_release_quietly = revoke_release_quietly


def _dispatch_main_result(
    *,
    request: AgentRuntimeRequest,
    result: object,
    binding: DualPathRunBinding | None,
) -> AgentRuntimeMainResultOutput:
    if isinstance(result, ControllerRelease):
        return build_main_result_from_release(
            request=request, release=result, binding=binding
        )

    if isinstance(result, CheckedCandidateResult):
        return build_main_result_from_simple(
            request=request, checked=result, binding=binding
        )

    if isinstance(
        result,
        (ClarificationResult, ControllerClarification),
    ):
        return build_main_result_from_clarification(
            request=request, clarification=result, binding=binding
        )

    _fail("dual_path_result_invalid")


def image_identities(
    request: AgentRuntimeRequest,
) -> tuple[AgentRuntimeImage, ...]:
    """只读工具：请求携带的有序图片描述符（供真实验证/对账使用）。"""
    return tuple(request.images)
