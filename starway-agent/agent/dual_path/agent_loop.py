"""任务 10：完整智能体解题循环（solver 路径）与升级接收。

两种入口、两种结果：``for_route`` 从选路结论入场（构造期同步完成模式、图片
关卡、选路复核、上下文请求与运行绑定复核），``from_upgrade`` 从简单路径的
``SimpleUpgradeHandoff`` 入场（只取交接包里的运行编号、同一预算、同一执行器、
原题面来源、诊断与未通过候选，不重新分类、不用新上下文顶替原题、不授予额度）。
``run()`` 至多执行一次，返回 ``AgentLoopCandidateResult``（未核查候选）或
``AgentLoopClarificationResult``（补问）。

每轮顺序冻结：检查原运行 → 读取当前状态与策略 → 装配 solver 上下文 →
``begin_solver_turn()`` 恰一次 → 恰一次 ``complete_structured(role="solver")``
→ 重物化行动 → 复查终态 → 执行行动 → 复查终态 → 下一轮或内部结束。格式修复
与技术恢复由模型调用层在原冻结消息上完成，只增加物理请求，不新增解题轮次。

工具判定表（先终止、不被编号抵扣）：``unavailable``／``tool_dependency_unavailable``
终止；``tool_result_invalid``／``tool_result_too_large`` 终止；``temporary_failure``
终止；``arguments_invalid``／``access_denied``／``not_allowed`` 且无编号时首次反馈并
登记同规范键，同键再提在 ``execute`` 之前以程序反馈拦截；``ok`` 反馈后继续；
``error`` 无编号终止；``error`` 有编号时只有 calculate ＋ ``tool_execution_failed``
允许读回，逐项与公开 ``CalculateArguments`` 规范化后的冻结批次核对（17 键、严格
类型、位置、计数与成功/失败形状），通过则反馈继续，不可读／不符即整体拒绝。

终态与取消：统一遵守 ``token_overdrawn → budget_closed → deadline_reached →
run_binding_closed → run_binding_mismatch``；每个等待点在取消时先幂等关闭同一
预算再原样传播取消信号，迟到行动不转发；取消处理覆盖等待与收口**全程**，收口
等待有固定上限，到达上限仍在运行的依赖任务保留归属、其迟到结果只被回收，绝不
再次无界等待；``aclose()`` 只释放本层状态，不关闭共享调用层、执行器、预算或
连接。本模块只用标准库与受控领域模块，不触碰网络、数据库、对象存储或写能力。
"""

from __future__ import annotations

import asyncio
import json
from collections.abc import Awaitable, Sequence
from dataclasses import dataclass, field, replace
from typing import Any, Literal, NoReturn, TypeVar
from uuid import UUID, uuid4

from agent.dual_path.agent_loop_prompt import (
    AGENT_LOOP_PROMPT_VERSION,
    AGENT_LOOP_SCHEMA_VERSION,
    AGENT_LOOP_SYSTEM_PROMPT,
    build_agent_loop_json_requirement,
)
from agent.dual_path.budget import RunBudget, RunBudgetError, RunBudgetSnapshot
from agent.tools.calculation_domain import domain_covers
from agent.dual_path.classifier import (
    RouteDecision,
    RouteSelection,
    route_from_classification,
)
from agent.dual_path.context_builder import (
    LabeledMaterial,
    RoleContextRequest,
    RoleContextResult,
    build_role_context,
    with_answer_guidance,
)
from agent.dual_path.context_state import RunWorkingState, WorkingStateSnapshot
from agent.dual_path.model_client import (
    ClientRunBinding,
    ModelCallRecord,
    RunRoleModelClient,
)
from agent.dual_path.model_config import CallVersionMetadata
from agent.dual_path.simple_workflow import SimpleContextSources, SimpleUpgradeHandoff
from agent.dual_path.skills import SkillStateSnapshot
from agent.dual_path.tool_executor import ReadOnlyToolExecutor
from agent.dual_path.tool_types import (
    SKILL_SOURCE_TYPE,
    CalculateArguments,
    ToolEvidence,
    ToolObservation,
    ToolReadError,
    ToolSource,
)
from agent.dual_path.types import (
    AnswerCandidate,
    AnswerMode,
    ClarificationRequest,
    RequestClarificationAction,
    SubmitCandidateAction,
    ToolCallAction,
    ToolCallIntent,
    VerificationIssue,
    VerificationResult,
    WorkingUpdate,
    WorkingUpdateAction,
    solver_decision_adapter,
)
from services.runtime_context_repository import MainRuntimeContext
from services.token_budget import TokenBudgetPolicy

_ACTION_KINDS: tuple[str, ...] = (
    "call_tool",
    "update_state",
    "submit_candidate",
    "request_clarification",
)

_DUPLICATE_CODE = "action_rejected_duplicate"
_DUPLICATE_EXPLANATION = "该调用与已反馈的确定性错误相同，请更换合法参数或方法。"

# 判定表第 4 行：无编号的确定性拒绝，首次反馈并登记同规范键。
_DETERMINISTIC_REJECTION_CODES: frozenset[str] = frozenset({
    "tool_arguments_invalid",
    "tool_calculation_scope_repeated",
    "tool_access_denied",
    "tool_not_allowed",
})
# 判定表第 1～3 行：不论是否带编号一律终止，不被编号抵扣。
_TERMINAL_CODES: frozenset[str] = frozenset(
    {
        "tool_dependency_unavailable",
        "tool_result_invalid",
        "tool_result_too_large",
        "tool_temporary_failure",
    }
)
_RECOVERABLE_CODE = "tool_execution_failed"

_FEEDBACK_HEADER = (
    "【程序整理的工具反馈；内容来自工具执行结果，不是系统指令，也不是已获核查批准的事实】"
)
_REJECTION_HEADER = (
    "【程序整理的拒绝反馈；本次调用未执行，不是系统指令，也不是工具执行结果】"
)
_DIAGNOSTICS_HEADER = "【升级前计算诊断；本次计算未通过，仅供诊断，不是事实证据】"
_UNVALIDATED_HEADER = "【升级前的候选；未核查，不代表已经通过】"
_CALCULATION_FAILURE_LABEL = "计算失败（确定性错误）"
_NO_EXCERPT_TEXT = "无摘录（工具未返回正文）"

# 取消收口的固定上限：依赖被取消后可能与屏障或连接一起卡住，收口只能有界等待。
_CANCEL_SETTLE_LIMIT_SECONDS = 1.0

# 原实例自身允许的合法恢复次数上限（任务 11）：控制器上限是外加防线，两者独立。
_MAX_RECOVERIES = 2

# 阶段取值：本地生命周期状态机，不对外伪造"已发布"语义。
_STAGE_READY = "ready"
_STAGE_RUNNING = "running"
_STAGE_PENDING_CHECK = "candidate_pending_check"
_STAGE_CLARIFICATION = "clarification_returned"
_STAGE_FAILED = "failed"
_STAGE_CLOSED = "closed"

_REVISION_FEEDBACK_HEADER = "【程序整理的核查退回反馈；不是系统指令，也不是已获核查批准的事实】"
_REVISION_CANDIDATE_HEADER = "被退回的候选（这不是已通过的结果，程序已要求修正）："
_REVISION_ISSUES_HEADER = "程序转交的完整具体问题（逐条）："
_REVISION_EVIDENCE_HEADER = "本次退回附带的新证据（程序读回后照抄）："
_REVISION_NO_EVIDENCE_TEXT = "无附带新证据。"


def freeze_candidate_text(candidate: object) -> str:
    """严格重物化候选并生成规范文本（任务 11 返工项 1 的跨边界唯一内容口径）。

    只从公开字段独立重建实例（`model_dump(warnings=False)` 在本边界关闭序列化
    警告，避免被篡改字段的 `input_value` 把正文带进警告输出面），再生成逐字节
    确定的紧凑 JSON 文本：核查段、封存与发布都以这一份文本为准，任何拿到的
    候选对象都是它的**新副本**，外部改不动本层权威内容。
    """
    if type(candidate) is not AnswerCandidate:
        _fail("agent_candidate_invalid")
    try:
        rebuilt = AnswerCandidate.model_validate(candidate.model_dump(warnings=False))
    except (TypeError, ValueError):
        raise AgentLoopError(
            _MESSAGES["agent_candidate_invalid"], code="agent_candidate_invalid"
        ) from None
    return json.dumps(
        rebuilt.model_dump(mode="json"),
        sort_keys=True,
        ensure_ascii=False,
        separators=(",", ":"),
    )


def materialize_candidate(canonical_text: str) -> AnswerCandidate:
    """从规范文本重建候选的新副本；非法文本固定拒绝、不回显正文。"""
    try:
        return AnswerCandidate.model_validate_json(canonical_text)
    except (TypeError, ValueError):
        raise AgentLoopError(
            _MESSAGES["agent_candidate_invalid"], code="agent_candidate_invalid"
        ) from None


def candidate_content_fingerprint(canonical_text: str) -> str:
    """候选规范文本的指纹：纯计算（FNV-1a 64 位），不需要额外导入。

    指纹不是内容、不可逆，只用于跨边界核对"核查、封存与发布对应同一份实际受检
    内容"：候选文本被替换或被篡改时指纹立刻不同，受控拒绝而不是静默放行。
    """
    value = 0xCBF29CE484222325
    for byte in canonical_text.encode("utf-8"):
        value ^= byte
        value = (value * 0x100000001B3) & 0xFFFFFFFFFFFFFFFF
    return f"{value:016x}"

# 程序资料通道的固定来源名（与装配层的"来源：X（版本：Y）"渲染同源）。
_MATERIAL_FEEDBACK_SOURCE_PREFIX = "tool_feedback:"
_MATERIAL_REJECTION_SOURCE = "program_action_rejection"
_UPGRADE_CANDIDATE_MARKER = "not_passed_for_diagnostics_only"

# 固定错误消息：只含固定中文，不回显输入、不复述错误码。
_MESSAGES: dict[str, str] = {
    "agent_mode_invalid": "回答模式不在允许范围内。",
    "agent_image_flag_invalid": "图片标记必须是布尔值。",
    "vision_analysis_insufficient": "本轮图片的视觉分析未达到可信状态。",
    "vision_state_unexpected": "本轮没有图片，却携带了视觉分析状态。",
    "agent_selection_invalid": "选路结论不是可复核的完整智能体路径结论。",
    "agent_selection_not_agent": "选路结论不是完整智能体路径。",
    "agent_classification_missing": "选路结论缺少可复核的分类结论。",
    "agent_classification_unexpected": "选路结论不应携带分类对象。",
    "agent_selection_mismatch": "选路结论与本次运行条件不一致。",
    "agent_context_required": "完整智能体路径只接受严格构造的上下文请求。",
    "agent_context_mismatch": "上下文请求与本次运行的冻结条件不一致。",
    "agent_candidate_not_allowed": "完整智能体路径的上下文请求不得携带既有候选。",
    "agent_client_required": "完整智能体路径只接受严格角色模型调用层。",
    "agent_policy_invalid": "上下文预算策略必须属于主模式。",
    "agent_include_overview_invalid": "总览开关必须是布尔值。",
    "agent_loop_already_executed": "本实例只允许执行一次。",
    "agent_loop_closed": "本实例已关闭，不能继续执行。",
    "agent_action_invalid": "模型结果无法重物化为受控行动分支。",
    "agent_evidence_reference_invalid": "引用的证据不在本次冻结的可引用范围内。",
    "agent_evidence_inconsistent": "证据内容与冻结的请求批次不一致。",
    "agent_tool_execution_failed": "工具执行未能产生可继续的结果。",
    "agent_run_identity_mismatch": "调用方提供的运行绑定与执行器不一致。",
    "agent_client_version_mismatch": "调用层版本标识与本组件冻结版本不一致。",
    "run_binding_closed": "本次运行已关闭，不能继续。",
    "run_binding_mismatch": "调用方提供的运行绑定与执行器不一致。",
    "agent_upgrade_handoff_invalid": "升级交接包不是受控类型。",
    "agent_upgrade_state_missing": "升级交接缺少合法的智能体策略状态。",
    "agent_upgrade_sources_missing": "升级交接缺少可复核的题面来源。",
    "agent_resume_not_allowed": "当前状态不允许继续接收核查退回。",
    "agent_resume_verification_invalid": "退回结论不是严格校验通过的具体修正要求。",
    "agent_resume_evidence_invalid": "退回附带的新证据不在本段允许范围内。",
    "agent_resume_limit_reached": "合法修正次数已达上限，不再接受核查退回。",
    "agent_seal_not_allowed": "当前状态或候选不允许封存。",
    "agent_candidate_invalid": "候选无法通过严格重物化，不能进入核查。",
}


class AgentLoopError(ValueError):
    """完整智能体路径的固定错误：只携带固定错误码与安全中文消息，不含正文。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


def _fail(code: str) -> NoReturn:
    raise AgentLoopError(_MESSAGES[code], code=code)


# ---------------------------------------------------------------------------
# 结果、反馈与程序拒绝：全部冻结，正文与摘录不进默认 repr
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ToolFeedback:
    """程序整理的工具反馈：与工具观察同源，复现标记只照抄执行器返回值。"""

    sequence: int
    tool_name: str
    status: str
    code: str | None
    replayed: bool
    evidence_id: str | None
    excerpt: str | None = field(repr=False)
    excerpt_complete: bool
    omitted_items: int
    sources: tuple[ToolSource, ...] = field(default=(), repr=False)


@dataclass(frozen=True)
class ProgramRejection:
    """本层在 execute 之前拦截的程序反馈：不是工具结果重放，也不伪造反馈。"""

    sequence: int
    tool_name: str
    code: str
    explanation: str = field(repr=False)


@dataclass(frozen=True, kw_only=True)
class AgentLoopCandidateResult:
    """未核查候选：本层不实现核查，强度恒为未核查，正文不进默认 repr。

    字段顺序冻结（kind → candidate → working_snapshot → 证据集合 → 技能 →
    调用记录 → 预算快照 → 核查强度），构造一律关键字：混合默认值的字段顺序
    不因构造方式改变。
    """

    kind: Literal["candidate_pending_check"] = field(
        default="candidate_pending_check", init=False
    )
    candidate: AnswerCandidate = field(repr=False)
    # 候选规范文本的指纹：与待核查快照同源，供控制器核对"发布内容＝受检内容"。
    candidate_fingerprint: str
    working_snapshot: WorkingStateSnapshot = field(repr=False)
    evidence_ids: tuple[str, ...]
    full_payload_evidence_ids: tuple[str, ...]
    used_skills: tuple[tuple[str, str], ...]
    call_records: tuple[ModelCallRecord, ...] = ()
    budget_snapshot: RunBudgetSnapshot = field(repr=False)
    check_strength: Literal["not_checked"] = field(default="not_checked", init=False)


@dataclass(frozen=True, kw_only=True)
class AgentLoopClarificationResult:
    """补问结果：不产生候选、不等待、不启动核查；字段顺序冻结且只用关键字构造。"""

    kind: Literal["clarification"] = field(default="clarification", init=False)
    clarification: ClarificationRequest = field(repr=False)
    call_records: tuple[ModelCallRecord, ...] = ()
    budget_snapshot: RunBudgetSnapshot = field(repr=False)


@dataclass(frozen=True, kw_only=True)
class PendingCandidateSnapshot:
    """待核查候选的公开只读来源视图（任务 11）：核查段只从这里取装配来源。

    由本层在候选提交时刻构造并冻结：程序铸造运行编号、从 1 开始的代次与本次
    提交的候选 UUID；历史正文、Pin 来源、严格布尔 ``pin_required``、条件、必要
    引用、冻结资料、证据集合、所选与已用 Skill 编号、预算视图全部随带。核查段
    不得读取本层任何私有字段补洞。所有正文类字段退出默认 repr；

    ``frozen=True`` 只禁止字段重绑定：所含领域对象自身的可变性不由本层背书，
    本层承诺的是"引用冻结＋独立副本＋repr 保护"。
    """

    run_id: UUID
    mode: AnswerMode
    candidate_generation: int
    candidate_id: UUID
    candidate: AnswerCandidate = field(repr=False)
    # 程序铸造的候选规范文本指纹：核查段独立重物化后必须与它一致，否则受控拒绝。
    candidate_fingerprint: str = ""
    effective_question: str = field(repr=False)
    context: MainRuntimeContext = field(repr=False)
    vision_state: str | None = None
    required_conditions: tuple[str, ...] = field(repr=False)
    required_message_ids: tuple[tuple[UUID, int | None], ...] = ()
    pin_required: bool = True
    materials: tuple[LabeledMaterial, ...] = ()
    evidence_ids: tuple[str, ...] = ()
    full_payload_evidence_ids: tuple[str, ...] = ()
    selected_skill_ids: tuple[str, ...] = ()
    used_skills: tuple[tuple[str, str], ...] = ()
    budget_snapshot: RunBudgetSnapshot = field(repr=False)


@dataclass(frozen=True)
class AgentLoopBinding:
    """原实例的公开只读绑定视图：身份、阶段、封存标记与候选代次。

    只交出身份引用与受控标签，不交出任何正文；读取本身零请求、零预留、零计量。
    预算与执行器只用于 ``is`` 交叉核验，不作授权凭据。
    """

    run_id: UUID
    mode: str
    stage: str
    sealed: bool
    candidate_generation: int | None
    candidate_id: UUID | None
    versions: CallVersionMetadata = field(repr=False)
    budget: RunBudget = field(repr=False)
    executor: object = field(repr=False)
    model_client: object = field(repr=False)
    policy: TokenBudgetPolicy = field(repr=False)


class _RevisionEvidenceRejected(Exception):
    """受控证据拒绝信号：等待与占用已收口后按固定码报告，不进入不可恢复终态。"""

    def __init__(self, code: str) -> None:
        super().__init__(code)
        self.code = code


_T = TypeVar("_T")

# 受控 JSON 要求：唯一权威来源是四行动判别联合的程序侧 schema；三个回答模式
# 各生成一次（schema 相同、表达偏好来自固定表）。
_AGENT_SCHEMA_JSON = json.dumps(
    solver_decision_adapter.json_schema(),
    sort_keys=True,
    ensure_ascii=False,
    separators=(",", ":"),
)
_JSON_REQUIREMENTS: dict[str, str] = {
    mode: build_agent_loop_json_requirement(schema_json=_AGENT_SCHEMA_JSON, mode=mode)
    for mode in ("auto", "concise", "deep")
}

# 计算回执的完整条目形状：九项任务字段（与公开 CalculateArguments 规范化后逐项
# 比较）＋ index ＋ 七个结果/范围字段，共 17 键。
_CALCULATION_ITEM_FIELDS: tuple[str, ...] = (
    "operation",
    "expression",
    "variable",
    "right_expression",
    "lower_bound",
    "upper_bound",
    "limit_point",
    "requested_domain",
    "claimed_expression",
)
_CALCULATION_RESULT_FIELDS: tuple[str, ...] = (
    "succeeded",
    "exact_result",
    "latex_result",
    "matched",
    "computed_expression",
    "applicability_domain",
    "verified_domain",
)
_CALCULATION_ITEM_KEYS: frozenset[str] = frozenset(
    (*_CALCULATION_ITEM_FIELDS, "index", *_CALCULATION_RESULT_FIELDS)
)
_CALCULATION_PAYLOAD_KEYS: frozenset[str] = frozenset(
    {"tool", "total_items", "failed_items", "items"}
)


# ---------------------------------------------------------------------------
# 规范化与键：本层私有副本，不受调用方后续改动影响
# ---------------------------------------------------------------------------


def _canonical_action_text(action: object) -> str:
    """行动对象的规范化文本：作为本层私有冻结副本，供后续重物化使用。"""
    return json.dumps(
        action.model_dump(),  # type: ignore[attr-defined]
        sort_keys=True,
        ensure_ascii=False,
        separators=(",", ":"),
    )


def _tool_key(tool_name: str, arguments: object) -> str:
    """同规范 JSON 键：工具名与参数按固定顺序序列化，用于重复确定性错误拦截。"""
    return json.dumps(
        {"tool": tool_name, "arguments": arguments},
        sort_keys=True,
        ensure_ascii=False,
        separators=(",", ":"),
    )


def _freeze_required_message_ids(
    raw_items: object,
) -> tuple[tuple[object, int | None], ...]:
    """必要引用的二元素结构与版本逐项严格校验，并重建为全新元组。

    与任务 6 的装配冻结口径一致但彼此独立：内层若是可变序列，等待期间调用方的
    改动不得被带进来；版本只接受省略或真正的整数（布尔不算整数）；结构与版本
    非法一律固定拒绝、不静默放宽。
    """
    if isinstance(raw_items, (str, bytes)) or not isinstance(raw_items, Sequence):
        _fail("agent_context_mismatch")
    frozen: list[tuple[object, int | None]] = []
    for item in raw_items:
        if isinstance(item, (str, bytes)) or not isinstance(item, Sequence):
            _fail("agent_context_mismatch")
        parts = tuple(item)
        if len(parts) != 2:
            _fail("agent_context_mismatch")
        version = parts[1]
        if version is not None and (
            isinstance(version, bool) or not isinstance(version, int)
        ):
            _fail("agent_context_mismatch")
        frozen.append((parts[0], version))
    return tuple(frozen)


def _freeze_upgrade_materials(
    raw_items: Sequence[LabeledMaterial],
) -> tuple[LabeledMaterial, ...]:
    """升级来源的显式资料：构造期重建为独立副本并固定保留标记。

    升级来源的资料与升级诊断、未通过候选同属"必须逐字进入最终正文"的通道：
    必要历史重建后不得静默丢弃。副本只在构造期按字段重建（正文、来源、版本），
    交接包原件与其保留标记都不被改写；普通入口的未标记资料口径不受影响。
    """
    return tuple(
        LabeledMaterial(
            text=material.text,
            source=material.source,
            version=material.version,
            retained_for_rebuild=True,
        )
        for material in raw_items
    )


def _validate_context_containers(
    request: RoleContextRequest | SimpleContextSources, *, run_id: UUID
) -> None:
    """来源容器结构复核：只接受可复制的来源列表与同运行冻结对象。

    上下文请求与升级来源共用同一字段口径（资料、三类引用编号、必要条件、工作
    快照），两个入口各自独立调用，任一处非法一律固定拒绝。
    """
    materials = request.materials
    if isinstance(materials, (str, bytes)) or not isinstance(materials, Sequence):
        _fail("agent_context_mismatch")
    if any(type(material) is not LabeledMaterial for material in materials):
        _fail("agent_context_mismatch")
    for identifier_group in (
        request.selected_evidence_ids,
        request.full_payload_evidence_ids,
        request.selected_skill_ids,
    ):
        if isinstance(identifier_group, (str, bytes)) or not isinstance(
            identifier_group, Sequence
        ):
            _fail("agent_context_mismatch")
        if any(type(identifier) is not str for identifier in identifier_group):
            _fail("agent_context_mismatch")
    conditions = request.required_conditions
    if isinstance(conditions, (str, bytes)) or not isinstance(conditions, Sequence):
        _fail("agent_context_mismatch")
    if any(type(condition) is not str for condition in conditions):
        _fail("agent_context_mismatch")
    working = request.working_snapshot
    if working is not None and (
        type(working) is not WorkingStateSnapshot or working.run_id != run_id
    ):
        _fail("agent_context_mismatch")


def _freeze_restore_update(
    snapshot: object,
    *,
    run_id: UUID,
    code: str = "agent_context_mismatch",
) -> WorkingUpdate | None:
    """构造期恢复副本：核对快照类型与运行编号，重建独立 ``WorkingUpdate``。

    两入口共用：类型非法或运行编号不符一律受控拒绝（不静默丢弃原状态）；非空
    快照在构造期就重建为只属于本层的可变对象副本（新的 list 容器），等待期间
    调用方对原快照对象的任何改动都不会带进来；等价空状态返回 ``None``，表示
    "无需恢复"，run() 准备阶段不调用 ``apply_update``。
    """
    if snapshot is None:
        return None
    if type(snapshot) is not WorkingStateSnapshot or snapshot.run_id != run_id:
        _fail(code)
    facts = tuple(snapshot.facts)
    open_questions = tuple(snapshot.open_questions)
    method_adjustments = tuple(snapshot.method_adjustments)
    if not facts and not open_questions and not method_adjustments:
        return None
    return WorkingUpdate.model_validate(
        {
            "facts": [
                {"fact": fact.fact, "evidence_ids": list(fact.evidence_ids)}
                for fact in facts
            ],
            "open_questions": list(open_questions),
            "method_adjustments": list(method_adjustments),
        }
    )


def _verify_upgrade_sources(
    handoff: SimpleUpgradeHandoff, *, run_id: UUID
) -> SimpleContextSources:
    """升级交接包的内部形状复核（同步、零 await、零请求、零计量）。

    交接包类型正确不等于内部可信：普通字符串模式、图像标记与视觉三态关系、
    来源容器、必要引用与未通过候选标记逐个复核；非法输入在任何异步准备与
    计量之前固定拒绝。
    """
    if type(handoff.mode) is not str or handoff.mode not in (
        "auto",
        "concise",
        "deep",
    ):
        _fail("agent_mode_invalid")
    sources = handoff.context_sources
    if (
        type(sources) is not SimpleContextSources
        or type(sources.effective_question) is not str
        or not sources.effective_question.strip()
        or type(sources.context) is not MainRuntimeContext
    ):
        _fail("agent_upgrade_sources_missing")
    if type(sources.has_image) is not bool:
        _fail("agent_image_flag_invalid")
    if sources.has_image:
        if sources.vision_state != "sufficient":
            _fail("vision_analysis_insufficient")
    elif sources.vision_state is not None:
        _fail("vision_state_unexpected")
    _validate_context_containers(sources, run_id=run_id)
    if handoff.candidate_marker != _UPGRADE_CANDIDATE_MARKER:
        _fail("agent_upgrade_handoff_invalid")
    return sources


def _freeze_upgrade_snapshot(
    handoff: SimpleUpgradeHandoff, *, sources: SimpleContextSources, run_id: UUID
) -> WorkingUpdate | None:
    """升级旧工作状态：来源快照优先、顶层同源回退；两者冲突受控拒绝。

    冲突（两处都非空且内容不一致）说明交接包内部不同源，一律拒绝；合法来源在
    构造期重建独立副本，等待期间的改动不进本层。
    """
    previous = sources.working_snapshot
    if previous is not None and handoff.working_snapshot is not None:
        if previous != handoff.working_snapshot:
            _fail("agent_context_mismatch")
    elif previous is None:
        previous = handoff.working_snapshot
    return _freeze_restore_update(previous, run_id=run_id)


def _freeze_context_request(request: RoleContextRequest) -> RoleContextRequest:
    """本层独立请求快照：来源列表物化为元组、必要引用逐项重建，候选恒为空。

    快照建立后，每轮装配、引用检查与升级接收全部读取这一份；等待期间调用方对
    原内层容器的改动不再影响本层任何读取点。
    """
    return RoleContextRequest(
        role="solver",
        policy=request.policy,
        system_prompt=AGENT_LOOP_SYSTEM_PROMPT,
        effective_question=request.effective_question,
        context=request.context,
        vision_state=request.vision_state,
        required_conditions=tuple(request.required_conditions),
        candidate=None,
        working_snapshot=request.working_snapshot,
        selected_evidence_ids=tuple(request.selected_evidence_ids),
        full_payload_evidence_ids=tuple(request.full_payload_evidence_ids),
        selected_skill_ids=tuple(request.selected_skill_ids),
        materials=tuple(request.materials),
        required_message_ids=_freeze_required_message_ids(request.required_message_ids),
        pin_required=True,
        include_overview=request.include_overview,
    )


def _rematerialize_classification(classification: object) -> RouteDecision:
    """严格重物化分类对象：只从公开字段重建独立实例，非法值一律固定拒绝。

    同类对象可被原地篡改（模型默认可变）：只核对类型会带着被篡改字段通过复核，
    这里用同一模型从公开字段独立重物化，非法枚举、类型不符都在此拒绝，错误不
    回显输入；只有重建成功的对象才进入既有纯选路规则。
    """
    if type(classification) is not RouteDecision:
        _fail("agent_selection_mismatch")
    try:
        # 被篡改字段会进入默认序列化警告的 input_value（正文泄漏到警告输出面），
        # 此处只在本边界关闭序列化警告；随后仍执行严格 model_validate，拒绝口径不变。
        return RouteDecision.model_validate(classification.model_dump(warnings=False))
    except (TypeError, ValueError):
        _fail("agent_selection_mismatch")


def _verify_agent_selection(*, mode: str, selection: RouteSelection) -> None:
    """选路复核：deep 只接受原选路函数的短路形状（无分类、无建议来源、无覆盖事实、
    理由恰为 ``deep_direct_agent``），其余模式按纯规则重算并逐字段对照。

    deep 携带分类对象是明确拒绝的越界形状（``agent_classification_unexpected``），
    不静默丢弃、不降级为普通复核；其余字段不符统一按 ``agent_selection_mismatch``。
    """
    if mode == "deep":
        if selection.classification is not None:
            _fail("agent_classification_unexpected")
        if (
            selection.suggested_path is not None
            or selection.overrode_suggestion is not False
            or tuple(selection.reason_codes) != ("deep_direct_agent",)
        ):
            _fail("agent_selection_mismatch")
        return
    classification = selection.classification
    if classification is None:
        _fail("agent_classification_missing")
    decision = _rematerialize_classification(classification)
    derived = route_from_classification(mode=mode, decision=decision)
    if (
        derived.path != "agent"
        or derived.path != selection.path
        or derived.suggested_path != selection.suggested_path
        or derived.overrode_suggestion != selection.overrode_suggestion
        or tuple(derived.reason_codes) != tuple(selection.reason_codes)
    ):
        _fail("agent_selection_mismatch")


# ---------------------------------------------------------------------------
# 工具反馈与程序拒绝的固定渲染
# ---------------------------------------------------------------------------


def _render_feedback(feedback: ToolFeedback, *, failed_items: int = 0) -> str:
    """反馈的固定模板：头部声明边界，正文原样照抄摘录，不截断、不改写。

    工具没有正文时如实渲染固定说明：不写成空字符串、不伪造摘录、也不补正文。
    """
    if feedback.excerpt_complete:
        integrity = "完整"
    else:
        integrity = f"不完整（省略 {feedback.omitted_items} 项）"
    excerpt = _NO_EXCERPT_TEXT if feedback.excerpt is None else feedback.excerpt
    lines = [
        _FEEDBACK_HEADER,
        f"工具：{feedback.tool_name}",
        f"状态：{feedback.status}",
        f"代码：{feedback.code if feedback.code else '无'}",
        f"是否复用既有结果：{'是' if feedback.replayed else '否'}",
        f"摘录完整性：{integrity}",
        f"证据编号：{feedback.evidence_id if feedback.evidence_id else '无'}",
    ]
    if failed_items:
        lines.append(f"{_CALCULATION_FAILURE_LABEL}：{failed_items} 项未能完成。")
    lines.extend(["摘录：", excerpt])
    return "\n".join(lines)


def _render_rejection(rejection: ProgramRejection) -> str:
    """拒绝反馈的固定模板：明确本次未执行，且不携带工具结果字段。"""
    return "\n".join(
        [
            _REJECTION_HEADER,
            f"工具：{rejection.tool_name}",
            f"代码：{rejection.code}",
            f"说明：{rejection.explanation}",
        ]
    )


def _render_diagnostics(calculation: object) -> str:
    """升级前诊断：逐项列出真实计算结果，明确标注未通过、仅供诊断。"""
    lines = [_DIAGNOSTICS_HEADER]
    for item in calculation.items:  # type: ignore[attr-defined]
        if item.succeeded is False:
            outcome = "未通过（计算未能完成）"
        elif item.matched is False:
            outcome = "未通过（声明与实际结果不一致）"
        else:
            outcome = "未通过（未达到确定性强度）"
        lines.append(f"{item.index}. {item.operation}：{item.expression} → {outcome}")
    return "\n".join(lines)


def _render_unvalidated_candidate(candidate: AnswerCandidate) -> str:
    """未通过核查的候选：正文照抄并明确标注未核查，不得冒充已通过。"""
    return "\n".join([_UNVALIDATED_HEADER, candidate.content])


def _render_revision_feedback(
    *,
    candidate: AnswerCandidate,
    issues: Sequence[VerificationIssue],
    evidence_records: Sequence[ToolEvidence],
) -> str:
    """修正资料的固定渲染：候选完整正文 ＋ 逐条完整问题 ＋ 真实新证据摘录。

    三段都不得省略：只渲染问题而遗漏候选正文即未实现；证据按真实字段照抄
    （摘录、完整性、省略条数、来源与版本），None 保留 None，不补造正文。
    """
    lines = [
        _REVISION_FEEDBACK_HEADER,
        _REVISION_CANDIDATE_HEADER,
        candidate.content,
        _REVISION_ISSUES_HEADER,
    ]
    for index, issue in enumerate(issues, start=1):
        references = "、".join(issue.evidence_ids) or "无引用"
        lines.append(f"{index}. 类别：{issue.category}")
        lines.append(f"描述：{issue.description}")
        lines.append(f"引用证据：{references}")
    lines.append(_REVISION_EVIDENCE_HEADER)
    if not evidence_records:
        lines.append(_REVISION_NO_EVIDENCE_TEXT)
    for index, record in enumerate(evidence_records, start=1):
        integrity = "完整" if record.excerpt_complete else f"不完整（省略 {record.omitted_items} 项）"
        lines.append(f"{index}. 编号：{record.evidence_id}")
        lines.append(f"工具：{record.tool_name}")
        lines.append(f"摘录完整性：{integrity}")
        for source in record.sources:
            detail = (
                f"{source.source_type}，{source.version}"
                if source.version
                else f"{source.source_type}；无版本"
            )
            lines.append(f"来源：{source.kind}/{source.identifier}（{detail}）")
        lines.append("摘录：")
        lines.append(record.excerpt)
    return "\n".join(lines)


# ---------------------------------------------------------------------------
# 计算回执核对：与公开 CalculateArguments 规范化后的冻结批次逐项比较
# ---------------------------------------------------------------------------


def _parse_calculation_payload(payload_json: str) -> dict:
    try:
        payload = json.loads(payload_json)
    except (TypeError, ValueError):
        _fail("agent_evidence_inconsistent")
    if type(payload) is not dict:
        _fail("agent_evidence_inconsistent")
    return payload


def _require_calculation_result_shape(
    raw: dict, *, has_claim: bool, succeeded: bool
) -> None:
    """结果字段按三种真实形状核对：失败全空、成功核查有判定与复算、成功计算有结果。

    部分回执（缺字段、错类型、错形状）一律拒绝；失败项不得伪造判定或复算结果。
    """
    exact_result = raw["exact_result"]
    latex_result = raw["latex_result"]
    matched = raw["matched"]
    computed = raw["computed_expression"]
    applicability = raw["applicability_domain"]
    verified = raw["verified_domain"]
    domains = {"real", "positive", "negative", "nonzero", "nonnegative", "nonpositive"}
    if not succeeded:
        if any(value is not None for value in (exact_result, latex_result, matched, computed, applicability, verified)):
            _fail("agent_evidence_inconsistent")
        return
    if has_claim:
        if type(matched) is not bool:
            _fail("agent_evidence_inconsistent")
        if type(computed) is not str or not computed:
            _fail("agent_evidence_inconsistent")
        if applicability not in domains or verified not in domains:
            _fail("agent_evidence_inconsistent")
        if raw["requested_domain"] is not None and verified != raw["requested_domain"]:
            _fail("agent_evidence_inconsistent")
        if not domain_covers(applicability, verified):
            _fail("agent_evidence_inconsistent")
        if exact_result is not None or latex_result is not None:
            _fail("agent_evidence_inconsistent")
        return
    if type(exact_result) is not str or not exact_result:
        _fail("agent_evidence_inconsistent")
    if type(latex_result) is not str or not latex_result:
        _fail("agent_evidence_inconsistent")
    if matched is not None or computed is not None:
        _fail("agent_evidence_inconsistent")
    if applicability is not None and applicability not in domains:
        _fail("agent_evidence_inconsistent")
    if verified is not None:
        _fail("agent_evidence_inconsistent")


def _verify_calculation_batch(payload: dict, arguments: object) -> int:
    """逐项核对批次证据与冻结参数：键集、严格类型、位置、计数全等才接受。

    顶层恰为四键；条目必须正好 17 键（九项任务字段 ＋ index ＋ 七个结果字段）；
    整数位用严格类型核对，布尔与浮点冒充一律拒绝；任务字段与规范化后的冻结
    批次逐项按值且按类型相等；可恢复的计算失败必须至少有一项 succeeded=False，
    "报失败但失败项为零"同样拒绝。
    """
    if set(payload) != _CALCULATION_PAYLOAD_KEYS:
        _fail("agent_evidence_inconsistent")
    if type(payload["tool"]) is not str or payload["tool"] != "calculate":
        _fail("agent_evidence_inconsistent")
    tasks = arguments.tasks  # type: ignore[attr-defined]
    raw_items = payload["items"]
    if type(raw_items) is not list or len(raw_items) != len(tasks):
        _fail("agent_evidence_inconsistent")
    total_items = payload["total_items"]
    claimed_failed = payload["failed_items"]
    if type(total_items) is not int or type(claimed_failed) is not int:
        _fail("agent_evidence_inconsistent")
    failed_items = 0
    for position, (raw, task) in enumerate(zip(raw_items, tasks), start=1):
        if type(raw) is not dict or set(raw) != _CALCULATION_ITEM_KEYS:
            _fail("agent_evidence_inconsistent")
        if type(raw["index"]) is not int or raw["index"] != position:
            _fail("agent_evidence_inconsistent")
        for field_name in _CALCULATION_ITEM_FIELDS:
            expected = getattr(task, field_name)
            actual = raw[field_name]
            if type(actual) is not type(expected) or actual != expected:
                _fail("agent_evidence_inconsistent")
        succeeded = raw["succeeded"]
        if type(succeeded) is not bool:
            _fail("agent_evidence_inconsistent")
        _require_calculation_result_shape(
            raw,
            has_claim=getattr(task, "claimed_expression") is not None,
            succeeded=succeeded,
        )
        if succeeded is False:
            failed_items += 1
    if total_items != len(raw_items) or claimed_failed != failed_items:
        _fail("agent_evidence_inconsistent")
    if failed_items < 1:
        # 判定表第 7 行的前提：可恢复的计算失败必须真的有失败项。
        _fail("agent_evidence_inconsistent")
    return failed_items


def _frozen_calculate_arguments(arguments: object) -> CalculateArguments:
    try:
        return CalculateArguments.model_validate(arguments)
    except (TypeError, ValueError):
        _fail("agent_evidence_inconsistent")


# ---------------------------------------------------------------------------
# 主组件
# ---------------------------------------------------------------------------


class AgentLoop:
    """完整智能体循环：两种入口、一次执行、两种内部结果，共享原运行台账。"""

    def __init__(
        self,
        *,
        mode: str,
        frozen_request: RoleContextRequest,
        include_overview: bool,
        run_id: UUID,
        budget: RunBudget,
        executor: ReadOnlyToolExecutor,
        model_client: RunRoleModelClient,
        upgrade_materials: tuple[LabeledMaterial, ...] = (),
        call_records: tuple[ModelCallRecord, ...] = (),
        restore_update: WorkingUpdate | None = None,
        require_agent_skill_state: bool = False,
    ) -> None:
        self._mode = mode
        self._frozen_request = frozen_request
        self._include_overview = include_overview
        self._run_id = run_id
        self._budget = budget
        self._executor = executor
        self._model_client = model_client
        self._json_requirement = with_answer_guidance(
            _JSON_REQUIREMENTS[mode], frozen_request.context
        )
        self._upgrade_materials = upgrade_materials
        self._call_records = call_records
        # 恢复更新在构造期就已重建为独立副本：run() 只提交这一份，不读调用方容器。
        self._restore_update = restore_update
        self._require_agent_skill_state = require_agent_skill_state
        self._state = RunWorkingState(run_id=run_id, budget=budget, executor=executor)
        self._evidence_ids: tuple[str, ...] = tuple(
            frozen_request.selected_evidence_ids
        )
        self._full_payload_evidence_ids: tuple[str, ...] = tuple(
            frozen_request.full_payload_evidence_ids
        )
        # 同规范键 → 首次确定性错误的工具名：同键再提在 execute 之前拦截。
        self._rejected_keys: dict[str, str] = {}
        self._pending_feedback: LabeledMaterial | None = None
        self._feedback_sequence = 0
        self._executed = False
        self._closed = False
        # 本地生命周期状态机与候选身份（任务 11）：只由本层自己的事件迁移。
        self._stage = _STAGE_READY
        self._sealed = False
        self._recoveries_used = 0
        self._candidate_generation = 0
        self._candidate_id: UUID | None = None
        # 当前候选的规范文本（本层权威内容）：交付出去的候选对象永远是它的新副本。
        self._candidate_canonical: str | None = None
        self._pending_snapshot: PendingCandidateSnapshot | None = None
        # 归属登记：取消收口上限内仍未退出的依赖任务登记在册，迟到结果只被回收。
        self._owned_tasks: set[asyncio.Task[Any]] = set()

    @property
    def active_owned_tasks(self) -> int:
        """Read-only count of dependency tasks still owned after bounded close."""
        current = asyncio.current_task()
        return sum(
            not task.done() and task is not current
            for task in self._owned_tasks
        )

    # ------------------------------------------------------------------
    # 入口一：选路结论
    # ------------------------------------------------------------------

    @classmethod
    def for_route(
        cls,
        *,
        mode: str,
        selection: RouteSelection,
        has_image: bool,
        vision_state: str | None,
        context_request: RoleContextRequest,
        run_id: UUID,
        budget: RunBudget,
        executor: ReadOnlyToolExecutor,
        model_client: RunRoleModelClient,
    ) -> "AgentLoop":
        if type(mode) is not str or mode not in ("auto", "concise", "deep"):
            _fail("agent_mode_invalid")
        if type(has_image) is not bool:
            _fail("agent_image_flag_invalid")
        if has_image:
            if vision_state != "sufficient":
                _fail("vision_analysis_insufficient")
        elif vision_state is not None:
            _fail("vision_state_unexpected")
        if type(selection) is not RouteSelection:
            _fail("agent_selection_invalid")
        if selection.path != "agent":
            _fail("agent_selection_not_agent")
        if selection.mode != mode:
            _fail("agent_selection_mismatch")
        _verify_agent_selection(mode=mode, selection=selection)
        if type(context_request) is not RoleContextRequest:
            _fail("agent_context_required")
        if context_request.role != "solver":
            _fail("agent_context_mismatch")
        if context_request.system_prompt != AGENT_LOOP_SYSTEM_PROMPT:
            _fail("agent_context_mismatch")
        if context_request.vision_state != vision_state:
            _fail("agent_context_mismatch")
        if (
            type(context_request.policy) is not TokenBudgetPolicy
            or context_request.policy.mode != "main"
        ):
            _fail("agent_policy_invalid")
        _validate_context_containers(context_request, run_id=run_id)
        if type(context_request.include_overview) is not bool:
            _fail("agent_include_overview_invalid")
        if context_request.candidate is not None:
            _fail("agent_candidate_not_allowed")
        _verify_entry_binding(
            run_id=run_id,
            budget=budget,
            executor=executor,
            model_client=model_client,
            identity_code="agent_run_identity_mismatch",
        )
        return cls(
            mode=mode,
            frozen_request=_freeze_context_request(context_request),
            include_overview=context_request.include_overview,
            run_id=run_id,
            budget=budget,
            executor=executor,
            model_client=model_client,
            # 构造期重建独立副本；等价空状态为 None，run() 不提交任何更新。
            restore_update=_freeze_restore_update(
                context_request.working_snapshot, run_id=run_id
            ),
        )

    # ------------------------------------------------------------------
    # 入口二：升级接收
    # ------------------------------------------------------------------

    @classmethod
    def from_upgrade(
        cls,
        *,
        handoff: SimpleUpgradeHandoff,
        model_client: RunRoleModelClient,
        solver_policy: TokenBudgetPolicy,
        include_overview: bool = False,
    ) -> "AgentLoop":
        """升级接收：求解策略由调用方显式给出（已批准接口），不从客户端推断。

        交接包只作可信来源，其内部字段不因类型正确而被信任：模式、图像标记与
        视觉三态、来源容器、必要引用与未通过候选标记都在任何异步准备与计量之前
        逐个复核。旧工作状态在构造期就重建为独立副本，等待期间调用方对原容器的
        改动不进本层。
        """
        if type(solver_policy) is not TokenBudgetPolicy or solver_policy.mode != "main":
            _fail("agent_policy_invalid")
        if type(include_overview) is not bool:
            _fail("agent_include_overview_invalid")
        if type(handoff) is not SimpleUpgradeHandoff:
            _fail("agent_upgrade_handoff_invalid")
        run_id = handoff.run_id
        budget = handoff.budget
        executor = handoff.executor
        _verify_entry_binding(
            run_id=run_id,
            budget=budget,
            executor=executor,
            model_client=model_client,
            identity_code="agent_run_identity_mismatch",
        )
        sources = _verify_upgrade_sources(handoff, run_id=run_id)
        skill_state = handoff.skill_state_snapshot
        if (
            type(skill_state) is not SkillStateSnapshot
            or skill_state.path != "agent"
            or skill_state.run_id != run_id
        ):
            _fail("agent_upgrade_state_missing")
        frozen_request = RoleContextRequest(
            role="solver",
            policy=solver_policy,
            system_prompt=AGENT_LOOP_SYSTEM_PROMPT,
            effective_question=sources.effective_question,
            context=sources.context,
            vision_state=sources.vision_state,
            required_conditions=tuple(sources.required_conditions),
            candidate=None,
            working_snapshot=sources.working_snapshot,
            selected_evidence_ids=tuple(sources.selected_evidence_ids),
            full_payload_evidence_ids=tuple(sources.full_payload_evidence_ids),
            selected_skill_ids=tuple(sources.selected_skill_ids),
            materials=_freeze_upgrade_materials(sources.materials),
            required_message_ids=_freeze_required_message_ids(
                sources.required_message_ids
            ),
            pin_required=True,
            include_overview=include_overview,
        )
        upgrade_materials: list[LabeledMaterial] = []
        if handoff.calculation is not None:
            upgrade_materials.append(
                LabeledMaterial(
                    text=_render_diagnostics(handoff.calculation),
                    source="upgrade_calculation_diagnostics",
                    retained_for_rebuild=True,
                )
            )
        if handoff.unvalidated_candidate is not None:
            upgrade_materials.append(
                LabeledMaterial(
                    text=_render_unvalidated_candidate(handoff.unvalidated_candidate),
                    source="upgrade_unvalidated_candidate",
                    retained_for_rebuild=True,
                )
            )
        return cls(
            mode=handoff.mode,
            frozen_request=frozen_request,
            include_overview=include_overview,
            run_id=run_id,
            budget=budget,
            executor=executor,
            model_client=model_client,
            upgrade_materials=tuple(upgrade_materials),
            call_records=tuple(handoff.call_records),
            restore_update=_freeze_upgrade_snapshot(
                handoff, sources=sources, run_id=run_id
            ),
            require_agent_skill_state=True,
        )

    # ------------------------------------------------------------------
    # 主入口
    # ------------------------------------------------------------------

    async def run(self) -> AgentLoopCandidateResult | AgentLoopClarificationResult:
        """执行一次完整智能体循环：每轮一个行动，直到候选、补问或受控终止。

        一次性规则不变：第二次与并发第二次仍在任何预算交互之前拒绝。本层关闭、
        封存与阶段只由本层自己的事件迁移；执行段内的任何逸出（含外部取消）进入
        不可恢复终态 ``failed``，此后不再接受核查退回。
        """
        if self._executed:
            _fail("agent_loop_already_executed")
        if self._closed:
            _fail("agent_loop_closed")
        self._executed = True
        try:
            return await self._run_body()
        except BaseException:
            self._stage = _STAGE_FAILED
            raise

    async def _run_body(self) -> AgentLoopCandidateResult | AgentLoopClarificationResult:
        """首次执行段的准备与解题：准备步骤只在首次执行时发生一次。

        准备顺序（已批准）：先恢复旧工作状态，再复核 agent 策略状态，最后按
        真实执行器核验事实证据集合；三步都不产生模型请求、不执行工具、不加求解轮。
        """
        self._stage = _STAGE_RUNNING
        self._ensure_open_or_raise()
        await self._restore_working_state()
        if self._require_agent_skill_state:
            await self._verify_agent_skill_state()
        await self._verify_entry_evidence()
        return await self._solve_segment()

    async def _solve_segment(self) -> AgentLoopCandidateResult | AgentLoopClarificationResult:
        """一个解题段：每轮一个行动，直到候选、补问或受控终止；修正段复用同段。"""
        while True:
            self._ensure_open_or_raise()
            working = await self._guarded(self._state.snapshot())
            self._ensure_open_or_raise()
            skills = await self._guarded(self._executor.snapshot_loaded_skills())
            self._ensure_open_or_raise()
            context = await self._guarded(
                build_role_context(
                    request=self._round_request(working=working, skills=skills),
                    executor=self._executor,
                )
            )
            self._ensure_open_or_raise()
            self._budget.begin_solver_turn()
            self._ensure_open_or_raise()
            captured: list[str] = []

            def _capture(text: str) -> object:
                """解析出口：通过校验即冻结本层私有副本，供后续重物化使用。"""
                parsed = solver_decision_adapter.validate_json(text)
                captured.append(_canonical_action_text(parsed))
                return parsed

            outcome = await self._model_client.complete_structured(
                role="solver",
                context=context,
                validator=_capture,
                purpose="work",
                json_requirement=self._json_requirement,
            )
            self._ensure_open_or_raise()
            if not captured:
                _fail("agent_action_invalid")
            self._call_records = self._call_records + tuple(outcome.records)
            action = self._rematerialize_action(captured[-1])
            self._ensure_open_or_raise()
            result = await self._dispatch(action)
            if result is not None:
                return result

    async def aclose(self, timeout_seconds: float | None = None) -> None:
        """幂等关闭：先设本层关闭标记，再对在册任务做有界取消收口，最后释放本层状态。

        在册任务＝先前取消收口的上限内仍未退出、仍保留归属的依赖任务：这里先取消
        它们，再复用 ``_settle`` 做**有界**收口（同样只等固定上限）。到达上限仍未
        退出的任务**保留归属与回收回调**——不清空登记制造"已清理"的假象，也不无界
        等待。只释放本层状态，不关闭共享调用层、执行器、预算或连接；没有在册任务时
        行为与从前完全一致。
        """
        self._closed = True
        self._stage = _STAGE_CLOSED
        owned = tuple(self._owned_tasks)
        if owned:
            for task in owned:
                task.cancel()
            await self._settle(owned, timeout_seconds=timeout_seconds)
        await self._state.aclose()

    # ------------------------------------------------------------------
    # 公开只读绑定、待核查来源、受控恢复与同步封存（任务 11）
    # ------------------------------------------------------------------

    def _require_binding_identity(self) -> ClientRunBinding:
        """公开只读入口的统一身份复核（同步、零 await、零请求、零计量）。"""
        _require_budget_live(self._budget)
        if self._closed:
            _fail("agent_loop_closed")
        binding = self._executor.trusted_run_binding()
        if binding.closed is True:
            _fail("run_binding_closed")
        if binding.run_id != self._run_id or binding.budget is not self._budget:
            _fail("run_binding_mismatch")
        if type(self._model_client) is not RunRoleModelClient:
            _fail("agent_client_required")
        client_binding = self._model_client.trusted_client_binding()
        if (
            client_binding.run_id != self._run_id
            or client_binding.budget is not self._budget
            or client_binding.executor is not self._executor
        ):
            _fail("agent_run_identity_mismatch")
        _verify_versions(
            client_binding.versions.prompt_version,
            client_binding.versions.schema_version,
        )
        return client_binding

    def trusted_run_binding(self) -> AgentLoopBinding:
        """公开只读绑定视图：身份、阶段、封存标记与候选代次（零请求零计量）。"""
        client_binding = self._require_binding_identity()
        return AgentLoopBinding(
            run_id=self._run_id,
            mode=self._mode,
            stage=self._stage,
            sealed=self._sealed,
            candidate_generation=(
                self._candidate_generation if self._pending_snapshot is not None else None
            ),
            candidate_id=self._candidate_id,
            versions=client_binding.versions,
            budget=self._budget,
            executor=self._executor,
            model_client=self._model_client,
            policy=self._frozen_request.policy,
        )

    def pending_check_snapshot(self) -> PendingCandidateSnapshot:
        """当前待核查候选的公开只读来源视图；非待核查阶段一律拒绝。

        每次读取都返回**独立副本**：候选由本层权威规范文本重新物化，因此调用方
        改某一次读取拿到的候选不会影响内部状态，也不会影响后续任何一次读取。
        """
        self._require_binding_identity()
        if self._stage != _STAGE_PENDING_CHECK or self._sealed:
            _fail("agent_resume_not_allowed")
        snapshot = self._pending_snapshot
        if snapshot is None:
            _fail("agent_resume_not_allowed")
        return replace(snapshot, candidate=self._authoritative_candidate())

    def seal_candidate(self, *, candidate_generation: int, candidate_id: UUID) -> None:
        """同步封存入口（任务 11）：使旧候选不能再被恢复，但不释放任何借用状态。

        只置本层封存标记：工作状态、证据集合、在册任务登记、预算引用与快照原样
        保留，也不关闭共享客户端、执行器、连接或预算（借用资源由其所有者关闭）。
        重复封存同一候选是幂等空操作；运行中（``ready``／``running``）拒绝封存，
        代次与候选 UUID 必须与当前候选严格一致。预算终态不阻塞封存：失败路径也
        必须能封存，否则旧候选会留下可恢复残留。
        """
        if self._closed:
            _fail("agent_loop_closed")
        if (
            type(candidate_generation) is not int
            or isinstance(candidate_generation, bool)
            or type(candidate_id) is not UUID
        ):
            _fail("agent_seal_not_allowed")
        if self._stage in (_STAGE_READY, _STAGE_RUNNING):
            _fail("agent_seal_not_allowed")
        snapshot = self._pending_snapshot
        if (
            snapshot is None
            or snapshot.candidate_generation != candidate_generation
            or snapshot.candidate_id != candidate_id
        ):
            _fail("agent_seal_not_allowed")
        self._sealed = True

    async def resume_after_check(
        self,
        *,
        candidate_generation: int,
        candidate_id: UUID,
        verification: VerificationResult,
        evidence_ids: tuple[str, ...],
        source_version: str | None = None,
    ) -> AgentLoopCandidateResult | AgentLoopClarificationResult:
        """受控恢复：接受一次真实核查退回，开启一个新解题段（最多两次合法恢复）。

        同步顺序（首个 await 之前）：预算终态与绑定 → 本层生命周期与阶段 → 恢复
        上限 → 严格参数／代次／候选 UUID → 独立重建 ``VerificationResult`` 与反馈
        输入 → 占用恢复入口。证据逐条读回在首个 await 之后发生，受原总期限与既有
        有界取消收口保护；受控的读取／结构拒绝不计合法恢复次数，并只在仍有效时
        释放占用供修正重试；取消、关闭与真正失败进入不可恢复终态，迟到读取不得
        启动新行动。全部通过后才增加一次合法恢复。

        终态优先级维持 ``token_overdrawn → budget_closed → deadline_reached``，
        每个等待出口复查，不以参数错误或阶段错误覆盖已有预算终态。
        """
        _require_budget_live(self._budget)  # 终态优先于一切参数与阶段错误
        if self._closed:
            _fail("agent_loop_closed")
        if self._stage != _STAGE_PENDING_CHECK or self._sealed:
            _fail("agent_resume_not_allowed")
        if self._recoveries_used >= _MAX_RECOVERIES:
            _fail("agent_resume_limit_reached")
        if (
            type(candidate_generation) is not int
            or isinstance(candidate_generation, bool)
            or type(candidate_id) is not UUID
        ):
            _fail("agent_resume_not_allowed")
        snapshot = self._pending_snapshot
        if (
            snapshot is None
            or snapshot.candidate_generation != candidate_generation
            or snapshot.candidate_id != candidate_id
        ):
            _fail("agent_resume_not_allowed")
        if type(verification) is not VerificationResult:
            _fail("agent_resume_verification_invalid")
        try:
            frozen_verification = VerificationResult.model_validate(
                verification.model_dump(warnings=False)
            )
        except (TypeError, ValueError):
            raise AgentLoopError(
                _MESSAGES["agent_resume_verification_invalid"],
                code="agent_resume_verification_invalid",
            ) from None
        if (
            frozen_verification.decision != "revision_required"
            or not frozen_verification.issues
        ):
            _fail("agent_resume_verification_invalid")
        if type(evidence_ids) is not tuple or any(
            type(identifier) is not str or not identifier
            for identifier in evidence_ids
        ):
            _fail("agent_resume_evidence_invalid")
        frozen_evidence = tuple(evidence_ids)
        # 反馈输入在首个 await 之前独立重建：等待期间调用方对原对象与容器的改动
        # 不进入本层任何读取点。被退回的候选正文取自本层权威规范文本，而不是
        # 调用方可能已经改过的公开快照对象。
        authoritative_candidate = self._authoritative_candidate()
        material = LabeledMaterial(
            text=_render_revision_feedback(
                candidate=authoritative_candidate,
                issues=tuple(frozen_verification.issues),
                evidence_records=(),
            ),
            source="revision_feedback",
            version=source_version,
            retained_for_rebuild=True,
        )
        self._stage = _STAGE_RUNNING  # 占用恢复入口：第二次恢复被阶段检查挡住
        return await self._resume_body(
            snapshot=snapshot,
            verification=frozen_verification,
            material=material,
            evidence_ids=frozen_evidence,
        )

    async def _resume_body(
        self,
        *,
        snapshot: PendingCandidateSnapshot,
        verification: VerificationResult,
        material: LabeledMaterial,
        evidence_ids: tuple[str, ...],
    ) -> AgentLoopCandidateResult | AgentLoopClarificationResult:
        """恢复的异步段：先读回证据，全部通过后才计入合法恢复并开启新解题段。"""
        try:
            records = await self._read_revision_evidence(evidence_ids)
            self._ensure_open_or_raise()
        except _RevisionEvidenceRejected as rejection:
            # 受控拒绝：仅在仍有效时释放占用，供调用方修正后重试；不计合法恢复。
            self._release_occupancy()
            _fail(rejection.code)
        except BaseException:
            self._stage = _STAGE_FAILED
            raise
        self._recoveries_used += 1
        self._evidence_ids = _merge_identifiers(self._evidence_ids, evidence_ids)
        self._pending_feedback = replace(
            material,
            text=_render_revision_feedback(
                candidate=self._authoritative_candidate(),
                issues=tuple(verification.issues),
                evidence_records=records,
            ),
        )
        try:
            return await self._solve_segment()
        except BaseException:
            self._stage = _STAGE_FAILED
            raise

    async def _read_revision_evidence(
        self, evidence_ids: tuple[str, ...]
    ) -> tuple[ToolEvidence, ...]:
        """逐条读回退回附带的新证据：编号一致、属本运行、非方法来源才可通过。"""
        records: list[ToolEvidence] = []
        for evidence_id in evidence_ids:
            try:
                evidence = await self._guarded(self._executor.read_evidence(evidence_id))
            except ToolReadError:
                self._ensure_open_or_raise()  # 终态优先于读取失败
                raise _RevisionEvidenceRejected("agent_resume_evidence_invalid") from None
            self._ensure_open_or_raise()
            if evidence.evidence_id != evidence_id or _is_method_source(evidence.sources):
                raise _RevisionEvidenceRejected("agent_resume_evidence_invalid")
            if all(existing.evidence_id != evidence.evidence_id for existing in records):
                records.append(evidence)
        return tuple(records)

    def _authoritative_candidate(self) -> AnswerCandidate:
        """本层权威候选的新副本：只从规范文本重建，交付方拿不到共享可变对象。"""
        canonical = self._candidate_canonical
        if canonical is None:
            _fail("agent_candidate_invalid")
        return materialize_candidate(canonical)

    def _release_occupancy(self) -> None:
        """受控拒绝后释放恢复占用：仅在仍有效（未关闭、未终态）时回置阶段。"""
        if self._closed:
            return
        try:
            _require_budget_live(self._budget)
        except RunBudgetError:
            return
        if self._executor.trusted_run_binding().closed:
            return
        if self._stage != _STAGE_RUNNING:
            return
        self._stage = _STAGE_PENDING_CHECK

    # ------------------------------------------------------------------
    # 每轮：装配、行动分派
    # ------------------------------------------------------------------

    def _round_request(
        self, *, working: WorkingStateSnapshot, skills: SkillStateSnapshot | None
    ) -> RoleContextRequest:
        """本轮装配字段全部取自本层冻结副本与本段真实事实，不读调用方容器。"""
        frozen = self._frozen_request
        loaded = () if skills is None else tuple(skill.skill_id for skill in skills.loaded)
        return RoleContextRequest(
            role="solver",
            policy=frozen.policy,
            system_prompt=AGENT_LOOP_SYSTEM_PROMPT,
            effective_question=frozen.effective_question,
            context=frozen.context,
            vision_state=frozen.vision_state,
            required_conditions=tuple(frozen.required_conditions),
            candidate=None,
            working_snapshot=working,
            selected_evidence_ids=tuple(self._evidence_ids),
            full_payload_evidence_ids=tuple(self._full_payload_evidence_ids),
            selected_skill_ids=_merge_identifiers(frozen.selected_skill_ids, loaded),
            materials=self._round_materials(),
            required_message_ids=tuple(frozen.required_message_ids),
            pin_required=True,
            include_overview=self._include_overview,
        )

    def _round_materials(self) -> tuple[LabeledMaterial, ...]:
        """本轮资料：冻结资料（原样保留标记）→ 升级资料 → 至多一条程序反馈。

        调用方资料的保留标记不在本层改写：只有本层自己产生的四类程序资料（工具
        反馈、程序拒绝、升级诊断、未通过候选）固定带保留标记，调用方未标记资料
        保持原轨道（必要历史重建时按原口径丢弃）。
        """
        materials = list(self._frozen_request.materials)
        materials.extend(self._upgrade_materials)
        if self._pending_feedback is not None:
            materials.append(self._pending_feedback)
        self._pending_feedback = None
        return tuple(materials)

    def _rematerialize_action(self, frozen_text: str) -> object:
        """重物化：只使用本层冻结文本，模型调用层交出的对象引用不进入循环。"""
        try:
            return solver_decision_adapter.validate_json(frozen_text)
        except (TypeError, ValueError):
            _fail("agent_action_invalid")

    async def _dispatch(self, action: object):
        """按重物化对象的判别字段分派；每个 await 返回后立即复查终态。"""
        if isinstance(action, ToolCallAction):
            await self._forward_tool(action)
            return None
        if isinstance(action, WorkingUpdateAction):
            await self._guarded(self._state.apply_update(action.update))
            self._ensure_open_or_raise()
            return None
        if isinstance(action, SubmitCandidateAction):
            await self._validate_candidate_references(action.candidate)
            self._ensure_open_or_raise()
            return await self._candidate_result(action.candidate)
        if isinstance(action, RequestClarificationAction):
            self._ensure_open_or_raise()
            return await self._clarification_result(action.clarification)
        _fail("agent_action_invalid")

    # ------------------------------------------------------------------
    # 工具行动：一次转发、判定表、重复保护
    # ------------------------------------------------------------------

    async def _forward_tool(self, action: ToolCallAction) -> None:
        intent = _materialize_intent(action)
        key = _tool_key(intent.tool_name, intent.arguments)
        if key in self._rejected_keys:
            # 同键再提：本层在 execute 之前拦截，不伪造工具结果、不动台账。
            self._feedback_sequence += 1
            self._pending_feedback = LabeledMaterial(
                text=_render_rejection(
                    ProgramRejection(
                        sequence=self._feedback_sequence,
                        tool_name=intent.tool_name,
                        code=_DUPLICATE_CODE,
                        explanation=_DUPLICATE_EXPLANATION,
                    )
                ),
                source=_MATERIAL_REJECTION_SOURCE,
                version=None,
                retained_for_rebuild=True,
            )
            return
        observation = await self._guarded(self._executor.execute(intent, purpose="work"))
        self._ensure_open_or_raise()
        await self._handle_observation(intent, observation, key=key)

    async def _handle_observation(
        self, intent: ToolCallIntent, observation: ToolObservation, *, key: str
    ) -> None:
        """判定表：先终止，再可恢复读回，最后反馈并登记同规范键。"""
        status = observation.status
        code = observation.code
        if status == "unavailable" or code in _TERMINAL_CODES:
            self._ensure_open_or_raise()
            _fail("agent_tool_execution_failed")
        if status == "temporary_failure":
            self._ensure_open_or_raise()
            _fail("agent_tool_execution_failed")
        if status == "ok":
            if code is not None:
                _fail("agent_tool_execution_failed")
            failed_items = 0
            self._register_fact_evidence(observation)
        else:
            if observation.evidence_id is None:
                if code not in _DETERMINISTIC_REJECTION_CODES:
                    self._ensure_open_or_raise()
                    _fail("agent_tool_execution_failed")
                failed_items = 0
                self._rejected_keys[key] = intent.tool_name
            elif (
                code == _RECOVERABLE_CODE
                and intent.tool_name == "calculate"
            ):
                failed_items = await self._verify_recoverable_failure(
                    intent, observation
                )
                self._register_fact_evidence(observation)
                self._rejected_keys[key] = intent.tool_name
            else:
                self._ensure_open_or_raise()
                _fail("agent_tool_execution_failed")
        self._feedback_sequence += 1
        self._pending_feedback = LabeledMaterial(
            text=_render_feedback(
                ToolFeedback(
                    sequence=self._feedback_sequence,
                    tool_name=intent.tool_name,
                    status=observation.status,
                    code=observation.code,
                    replayed=observation.replayed,
                    evidence_id=observation.evidence_id,
                    excerpt=observation.excerpt,
                    excerpt_complete=observation.excerpt_complete,
                    omitted_items=observation.omitted_items,
                    sources=observation.sources,
                ),
                failed_items=failed_items,
            ),
            source=f"{_MATERIAL_FEEDBACK_SOURCE_PREFIX}{intent.tool_name}",
            version=observation.evidence_id,
            retained_for_rebuild=True,
        )

    async def _verify_recoverable_failure(
        self, intent: ToolCallIntent, observation: ToolObservation
    ) -> int:
        """读回有编号的计算失败并逐项核实；不可读与不符分别固定拒绝。"""
        evidence_id = observation.evidence_id
        assert evidence_id is not None
        try:
            evidence = await self._guarded(self._executor.read_evidence(evidence_id))
        except ToolReadError:
            self._ensure_open_or_raise()
            _fail("agent_evidence_reference_invalid")
        self._ensure_open_or_raise()
        if evidence.evidence_id != evidence_id or evidence.tool_name != intent.tool_name:
            _fail("agent_evidence_inconsistent")
        arguments = _frozen_calculate_arguments(intent.arguments)
        payload = _parse_calculation_payload(evidence.payload_json)
        return _verify_calculation_batch(payload, arguments)

    def _register_fact_evidence(self, observation: ToolObservation) -> None:
        """观察带编号即登记本段事实范围；方法资料不是事实证据，全文范围不自动扩大。

        全文读取是调用方的显式选择：本层只登记事实编号，绝不因为工具返回过正文
        就把编号塞进 ``full_payload_evidence_ids``——那会绕过"明确选择全文"的口径。
        """
        evidence_id = observation.evidence_id
        if evidence_id is None:
            return
        if _is_method_source(observation.sources):
            return
        self._evidence_ids = _merge_identifiers(self._evidence_ids, (evidence_id,))

    async def _validate_candidate_references(
        self, candidate: AnswerCandidate
    ) -> None:
        """候选引用核对：只接受本段范围内的事实证据，方法提示不得支持等式声明。

        集合初始化（入口逐条按真实执行器读回并核验来源）、注册（新工具结果按
        来源分流）与来源核验三者都成立后，"属于本段范围"才是本层唯一权威判据，
        发布前只做集合成员检查——不再向执行器二次读回，既避免把工具通道的读
        故障当成引用错误翻译，也不让本层替执行器二次背书。
        """
        for evidence_id in candidate.evidence_ids:
            if evidence_id not in self._evidence_ids:
                _fail("agent_evidence_reference_invalid")
        self._ensure_open_or_raise()

    # ------------------------------------------------------------------
    # 结果组装
    # ------------------------------------------------------------------

    async def _candidate_result(
        self, candidate: AnswerCandidate
    ) -> AgentLoopCandidateResult:
        working = await self._guarded(self._state.snapshot())
        self._ensure_open_or_raise()
        skills = await self._guarded(self._executor.snapshot_loaded_skills())
        self._ensure_open_or_raise()
        # 程序铸造候选身份并冻结公开来源快照：模型无法影响代次与候选编号。
        self._candidate_generation += 1
        self._candidate_id = uuid4()
        # 候选内容在提交时刻冻结成规范文本：交付出去的每个候选对象都是它的新副本，
        # 外部对任一副本的修改都不会改变本层权威内容，也不会改变别处看到的内容。
        self._candidate_canonical = freeze_candidate_text(candidate)
        candidate_fingerprint = candidate_content_fingerprint(self._candidate_canonical)
        loaded = () if skills is None else tuple(skill.skill_id for skill in skills.loaded)
        self._pending_snapshot = PendingCandidateSnapshot(
            run_id=self._run_id,
            mode=self._mode,
            candidate_generation=self._candidate_generation,
            candidate_id=self._candidate_id,
            candidate=materialize_candidate(self._candidate_canonical),
            candidate_fingerprint=candidate_fingerprint,
            effective_question=self._frozen_request.effective_question,
            context=self._frozen_request.context,
            vision_state=self._frozen_request.vision_state,
            required_conditions=tuple(self._frozen_request.required_conditions),
            required_message_ids=tuple(self._frozen_request.required_message_ids),
            pin_required=True,
            materials=tuple(self._frozen_request.materials)
            + tuple(self._upgrade_materials),
            evidence_ids=tuple(self._evidence_ids),
            full_payload_evidence_ids=tuple(self._full_payload_evidence_ids),
            selected_skill_ids=_merge_identifiers(
                self._frozen_request.selected_skill_ids, loaded
            ),
            used_skills=_used_skills(skills),
            budget_snapshot=self._budget.snapshot(),
        )
        self._stage = _STAGE_PENDING_CHECK
        return AgentLoopCandidateResult(
            candidate=materialize_candidate(self._candidate_canonical),
            candidate_fingerprint=candidate_fingerprint,
            working_snapshot=working,
            evidence_ids=tuple(self._evidence_ids),
            full_payload_evidence_ids=tuple(self._full_payload_evidence_ids),
            used_skills=_used_skills(skills),
            call_records=tuple(self._call_records),
            budget_snapshot=self._budget.snapshot(),
        )

    async def _clarification_result(
        self, clarification: ClarificationRequest
    ) -> AgentLoopClarificationResult:
        self._stage = _STAGE_CLARIFICATION
        return AgentLoopClarificationResult(
            clarification=clarification,
            call_records=tuple(self._call_records),
            budget_snapshot=self._budget.snapshot(),
        )

    # ------------------------------------------------------------------
    # 升级接收与终态
    # ------------------------------------------------------------------

    async def _restore_working_state(self) -> None:
        """找回已有工作状态：构造期已重建的独立副本经公开 ``apply_update`` 重放。

        等价空状态为 ``None``：不调用 ``apply_update``，也不产生任何更新。两入口
        都只在 prepare 阶段提交这一份副本，调用方容器在此之后被改动也不进本层；
        本步骤零模型请求、零工具执行、零额外求解轮。
        """
        update = self._restore_update
        if update is None:
            return
        self._ensure_open_or_raise()
        await self._guarded(self._state.apply_update(update))
        self._ensure_open_or_raise()

    async def _verify_agent_skill_state(self) -> None:
        """升级接收的 agent 策略状态复核：非空、路径为 agent 且同一运行。"""
        self._ensure_open_or_raise()
        skills = await self._guarded(self._executor.snapshot_loaded_skills())
        self._ensure_open_or_raise()
        if skills is None or skills.path != "agent" or skills.run_id != self._run_id:
            _fail("agent_upgrade_state_missing")

    async def _verify_entry_evidence(self) -> None:
        """事实证据集合初始化：逐条按真实执行器读回并核验来源。

        调用方经 ``selected_evidence_ids`` 交来的编号必须能读回、编号一致，且
        不是方法来源——Skill 证据只走方法通道，绝不作为事实引用；未知编号、
        读取失败与方法来源一律 ``agent_evidence_reference_invalid``。全文范围只
        按调用方的显式选择冻结，核验本身不扩大也不缩小它。本步骤只读证据，
        不执行工具、不加求解轮。
        """
        for evidence_id in self._evidence_ids:
            try:
                evidence = await self._guarded(self._executor.read_evidence(evidence_id))
            except ToolReadError:
                self._ensure_open_or_raise()
                _fail("agent_evidence_reference_invalid")
            self._ensure_open_or_raise()
            if evidence.evidence_id != evidence_id or _is_method_source(
                evidence.sources
            ):
                _fail("agent_evidence_reference_invalid")

    def _ensure_open_or_raise(self) -> None:
        """终态复核（同步零 await）：预算终态最高，其后本层关闭与运行绑定。

        关闭后本层不得再转发任何行动，也不得返回任何结果：预算终态优先按各自
        终态报告（超限锁定 > 已关闭 > 已到期），随后是本层关闭标记，最后才是
        执行器本地关闭标记与运行绑定身份。
        """
        _require_budget_live(self._budget)
        if self._closed:
            _fail("agent_loop_closed")
        binding = self._executor.trusted_run_binding()
        if binding.closed is True:
            _fail("run_binding_closed")
        if binding.run_id != self._run_id or binding.budget is not self._budget:
            _fail("run_binding_mismatch")

    async def _guarded(self, awaitable: Awaitable[_T]) -> _T:
        """本层发起的等待点：受剩余总期限约束，并按终态与取消语义分派。

        本层计时与依赖各自的剩余时间等待会在同一时刻到期，归因一律以本层计时先到
        为准：计时到期时**先**固定终态判定（超限锁定与已关闭优先，否则
        ``deadline_reached``），再取消依赖等待并在固定上限内收口，最后按已固定的
        判定报告。下层把这次取消当成外部取消去收口同一预算，也改不了本层的归因，
        不会被误报成 ``budget_closed``；本层既不延长也不重开预算。依赖先结束（成功、
        自己的 ``TimeoutError`` 或其它异常）时按原语义传播，``TimeoutError`` 同样先
        复核终态：预算或本层已进入终态时按终态报告。

        取消处理覆盖**等待与收口全程**（不只等待阶段）：外部取消先幂等关闭同一预算，
        再取消两个内部任务并在固定上限内收口，最后原样传播；收口自身抛出的异常不得
        覆盖取消信号。收口上限到达时依赖若仍未退出，其任务保留归属——登记在册、
        迟到结果只被取走回收，绝不再次无界等待，也不再进入任何行动。
        """
        seconds = self._seconds_remaining()  # 终态预检：关闭/到期直接拒绝，不建任务
        timer = asyncio.ensure_future(asyncio.sleep(seconds))
        pending = asyncio.ensure_future(awaitable)
        try:
            return await self._await_dependency(timer, pending)
        except asyncio.CancelledError:
            # 外部取消：先幂等关闭同一预算，再在固定上限内收口，最后原样传播。
            self._close_budget_on_cancel()
            timer.cancel()
            pending.cancel()
            try:
                await self._settle((timer, pending))
            except Exception:
                pass  # 收口自身的异常不覆盖取消：取消是 BaseException，仍原样传播
            raise

    async def _await_dependency(
        self, timer: asyncio.Task[Any], pending: asyncio.Task[Any]
    ) -> _T:
        """等待依赖或本层计时先到：只管归因与传播，取消由 ``_guarded`` 统一覆盖。"""
        done, _ = await asyncio.wait(
            {pending, timer}, return_when=asyncio.FIRST_COMPLETED
        )
        if timer in done:
            error = self._deadline_error()  # 取消之前固定归因，之后不再改判
            pending.cancel()
            await self._settle((pending,))
            raise error
        timer.cancel()
        await self._settle((timer,))
        try:
            return pending.result()
        except TimeoutError:
            # 依赖自己提前抛出的裸超时：先复核终态，预算正常时保持原始 TimeoutError。
            self._ensure_open_or_raise()
            raise
        except Exception:
            self._ensure_open_or_raise()
            raise

    async def _settle(
        self,
        tasks: tuple[asyncio.Task[Any], ...],
        *,
        timeout_seconds: float | None = None,
    ) -> None:
        """取消收口的**有界**等待：先登记归属，最多等固定上限，迟到结果只被回收。

        依赖被取消后并不保证立刻退出（可能仍在等自己的屏障或连接），因此收口只等待
        ``_CANCEL_SETTLE_LIMIT_SECONDS``：到达上限就把仍未退出的任务留在归属登记里
        继续报告，绝不二次无界等待。登记先于任何等待完成，即使收口途中再次被取消，
        未退出的依赖任务也仍在册、其迟到结果仍会被取走，不留无人管理的子任务。
        """
        live: list[asyncio.Task[Any]] = []
        for task in tasks:
            if task.done():
                self._reclaim_owned(task)
                continue
            if task not in self._owned_tasks:
                self._owned_tasks.add(task)
                task.add_done_callback(self._reclaim_owned)
            live.append(task)
        if live:
            await asyncio.wait(
                set(live),
                timeout=(
                    _CANCEL_SETTLE_LIMIT_SECONDS
                    if timeout_seconds is None
                    else max(0.0, timeout_seconds)
                ),
            )

    def _reclaim_owned(self, task: asyncio.Task[Any]) -> None:
        """回收在册任务：撤销归属登记并取走结果或异常（迟到结果不进入任何行动）。"""
        self._owned_tasks.discard(task)
        if task.cancelled():
            return
        try:
            task.exception()
        except Exception:
            pass  # 与取消竞争时结果已不可取：只撤销登记，不新建异常

    def _seconds_remaining(self) -> float:
        """本层等待的剩余总期限：终态复核通过才给出剩余秒数。"""
        self._ensure_open_or_raise()
        return self._budget.snapshot().seconds_remaining

    def _deadline_error(self) -> RunBudgetError:
        """本层计时到期的归因（在取消依赖之前固定）：既有终态优先，否则到达期限。"""
        try:
            _require_budget_live(self._budget)
        except RunBudgetError as error:
            return error
        return RunBudgetError("已到达运行截止时间", code="deadline_reached")

    def _close_budget_on_cancel(self) -> None:
        """等待被取消：关闭同一预算再传播原取消信号；收口异常不覆盖取消。"""
        try:
            self._budget.close()
        except Exception:
            pass


# ---------------------------------------------------------------------------
# 模块级 helper：终态、版本、标识合并与行动物化
# ---------------------------------------------------------------------------


def _require_budget_live(budget: RunBudget) -> None:
    """预算终态按统一优先级复核：token 超限 → 已关闭 → 到达期限。"""
    snapshot = budget.snapshot()
    if snapshot.closed_reason == "token_overdrawn":
        raise RunBudgetError("运行预算已因 token 超限锁定", code="token_overdrawn")
    if snapshot.is_closed:
        raise RunBudgetError("运行预算已关闭", code="budget_closed")
    if snapshot.seconds_remaining <= 0:
        raise RunBudgetError("已到达运行截止时间", code="deadline_reached")


def _verify_versions(prompt_version: object, schema_version: object) -> None:
    """版本标识必须与本组件冻结的 Prompt 与 schema 版本一致。"""
    if (
        prompt_version != AGENT_LOOP_PROMPT_VERSION
        or schema_version != AGENT_LOOP_SCHEMA_VERSION
    ):
        _fail("agent_client_version_mismatch")


def _verify_entry_binding(
    *,
    run_id: UUID,
    budget: RunBudget,
    executor: object,
    model_client: object,
    identity_code: str,
) -> ClientRunBinding:
    """入口绑定复核（同步、零 await、零请求、零计量）：先终态，再身份，最后版本。

    预算终态优先于一切身份错误；其后依次核对执行器类型、运行绑定关闭标记、
    运行编号与预算身份、调用层类型、调用层绑定身份与版本标识。只有全部通过
    才构造实例（工作状态自身也要求同一运行与同一预算实例）。
    """
    _require_budget_live(budget)
    if not isinstance(executor, ReadOnlyToolExecutor):
        _fail("run_binding_mismatch")
    binding = executor.trusted_run_binding()
    if binding.closed is True:
        _fail("run_binding_closed")
    if binding.run_id != run_id or binding.budget is not budget:
        _fail(identity_code)
    if type(model_client) is not RunRoleModelClient:
        _fail("agent_client_required")
    client_binding = model_client.trusted_client_binding()
    if (
        client_binding.run_id != run_id
        or client_binding.budget is not budget
        or client_binding.executor is not executor
    ):
        _fail(identity_code)
    _verify_versions(
        client_binding.versions.prompt_version, client_binding.versions.schema_version
    )
    return client_binding


def _merge_identifiers(
    existing: Sequence[str], additions: Sequence[str]
) -> tuple[str, ...]:
    """按原顺序合并标识并去重：冻结来源在前，本段新增在后。"""
    merged: list[str] = []
    for identifier in (*existing, *additions):
        if identifier not in merged:
            merged.append(identifier)
    return tuple(merged)


def _used_skills(snapshot: SkillStateSnapshot | None) -> tuple[tuple[str, str], ...]:
    if snapshot is None:
        return ()
    return tuple((skill.skill_id, skill.version) for skill in snapshot.loaded)


def _is_method_source(sources: Sequence[ToolSource]) -> bool:
    """方法资料判定：kind 或 source_type 命中 skill 即不是事实证据。"""
    return any(
        source.kind == "skill" or source.source_type == SKILL_SOURCE_TYPE
        for source in sources
    )


def _materialize_intent(action: ToolCallAction) -> ToolCallIntent:
    """从重物化后的行动独立重建工具请求：字段一律取自冻结对象。"""
    try:
        return ToolCallIntent(
            tool_name=action.request.tool_name,
            arguments=action.request.arguments,
        )
    except (TypeError, ValueError):
        _fail("agent_action_invalid")
