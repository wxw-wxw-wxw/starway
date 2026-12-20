"""任务 9：简化工作流（simple_generator）与升级交接。

单次执行：构造期同步完成全部入口复核与来源冻结，``run()`` 至多执行一次。
判别对象先按公开字段严格重物化（非法枚举、理由矛盾一律固定拒绝），再进入既有
纯选路规则；请求按本层独立快照冻结（来源列表物化、必要引用逐项重建），上下文
装配、事实引用检查与交接全部读取这份快照。生成只经一次 ``simple_generator``
角色调用，模型消息里的表达偏好与 JSON 要求都由程序侧按模式取固定文案；模型结果
在解析出口冻结本层私有文本并按文本重物化——模型调用层交出的对象引用不进入
发布结果与交接包。

判定与交接：本地数学证据按完整回执形状逐项与冻结批次核对（键集、类型、位置、
数量与成功/失败形状全等），只有"检查项全通过"才是确定性强度；数值全对不抵扣
语义风险；任何业务缺口按固定顺序收集理由并升级交接，技术故障、预算错误与取消
原样传播，不伪装成升级。

终态与取消：统一遵守 ``token_overdrawn → budget_closed → deadline_reached →
run_binding_closed → run_binding_mismatch``；任何错误翻译前先复查终态，绑定错误
不覆盖已有预算终态，``upgrade_path_unavailable`` 只用于确实未接线等非终态故障。
模型调用层在外部取消时自行关闭同一预算并收口在途尝试，本层不重复关闭；本层发起
的其余等待点（上下文装配、工具执行与读取、路径升级、技能快照）取消时由本层兜底
关闭同一预算，再原样传播取消信号——工具执行层只在活跃执行被取消时自行关闭、
排队等待不关闭，兜底关闭幂等且不改变关闭首因。
"""

from __future__ import annotations

import asyncio
import json
import weakref
from collections.abc import Awaitable, Callable, Sequence
from dataclasses import dataclass, field
from typing import Annotated, Literal, NoReturn, TypeAlias, TypeVar
from uuid import UUID

from pydantic import ConfigDict, Field, TypeAdapter

from agent.dual_path.budget import RunBudget, RunBudgetError, RunBudgetSnapshot
from agent.tools.calculation_domain import domain_covers
from agent.dual_path.classifier import (
    ClarificationSelection,
    RiskFlagList,
    RouteDecision,
    RouteSelection,
    consume_issued_clarification_selection,
    route_from_classification,
)
from agent.dual_path.context_builder import (
    LabeledMaterial,
    RoleContextRequest,
    RoleContextResult,
    build_role_context,
    with_answer_guidance,
)
from agent.dual_path.context_state import WorkingStateSnapshot
from agent.dual_path.model_client import ModelCallRecord, RunRoleModelClient
from agent.dual_path.classifier_prompt import (
    CLASSIFIER_PROMPT_VERSION,
    CLASSIFIER_SCHEMA_VERSION,
    CLASSIFIER_SYSTEM_PROMPT,
)
from agent.dual_path.simple_workflow_prompt import (
    SIMPLE_WORKFLOW_SYSTEM_PROMPT,
    build_simple_workflow_json_requirement,
)
from agent.dual_path.skills import SkillStateSnapshot
from agent.dual_path.tool_executor import ReadOnlyToolExecutor
from agent.dual_path.tool_types import SKILL_SOURCE_TYPE, ToolEvidence, ToolReadError
from agent.dual_path.types import (
    AnswerCandidate,
    CalculationCheck,
    ClarificationRequest,
    DualPathModel,
    ToolCallIntent,
)
from services.runtime_context_repository import MainRuntimeContext

ModelUpgradeReason: TypeAlias = Literal["exploration_required", "outside_simple_coverage"]

ProgramUpgradeReason: TypeAlias = Literal[
    "exploration_required",
    "outside_simple_coverage",
    "required_calculation_missing",
    "calculation_mismatch",
    "calculation_not_completed",
    "semantic_risk_flagged",
]

MAX_UPGRADE_REASON_CODES = 6

# 需要本地数学证据的任务类型：安全覆盖内的两类数学题。
_MATH_TASK_TYPES: frozenset[str] = frozenset({"calculation", "formula_substitution"})

# 冻结的固定消息：不含调用方输入，也不复述错误码本身。
_MESSAGES: dict[str, str] = {
    "answer_mode_invalid": "回答模式不在允许范围内。",
    "image_flag_invalid": "图片标记必须是布尔值。",
    "vision_analysis_insufficient": "本轮图片的视觉分析未达到可信状态。",
    "vision_state_unexpected": "本轮没有图片，却携带了视觉分析状态。",
    "simple_selection_invalid": "选路结论不是可复核的简单路径结论。",
    "classification_invalid": "选路结论中的判别对象无法严格复核。",
    "simple_context_required": "简单路径只接受严格构造的上下文请求。",
    "simple_context_mismatch": "上下文请求与本次运行的冻结条件不一致。",
    "simple_candidate_not_allowed": "简单路径的上下文请求不得携带既有候选。",
    "simple_client_required": "简单路径只接受严格角色模型调用层。",
    "run_binding_closed": "本次运行已关闭，不能继续。",
    "run_binding_mismatch": "调用方提供的运行绑定与执行器不一致。",
    "workflow_already_executed": "本工作流实例只允许执行一次。",
    "simple_generation_invalid": "模型结果无法重物化为受控生成分支。",
    "evidence_reference_invalid": "候选引用的证据不在本次冻结的可引用范围内。",
    "calculation_tool_unavailable": "数学核对依赖当前不可用。",
    "calculation_tool_failed": "数学核对批次没有产生可用证据。",
    "calculation_batch_too_large": "数学核对批次超出工具参数上限。",
    "calculation_evidence_unreadable": "数学核对证据无法读取。",
    "calculation_evidence_invalid": "数学核对证据与冻结批次不一致。",
    "upgrade_path_unavailable": "升级交接路径当前不可用。",
}


class SimpleWorkflowError(ValueError):
    """简单路径的固定错误：只携带固定错误码与安全中文消息，不含正文。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


def _fail(code: str) -> NoReturn:
    raise SimpleWorkflowError(_MESSAGES[code], code=code)


# ---------------------------------------------------------------------------
# 受控生成：三选一判别联合（schema 单一来源）
# ---------------------------------------------------------------------------


class CandidateGeneration(DualPathModel):
    """候选分支：候选正文与语义风险标记。"""

    kind: Literal["candidate"]
    candidate: AnswerCandidate = Field(repr=False)
    risk_flags: RiskFlagList


class ClarificationGeneration(DualPathModel):
    """补问分支：关键条件缺失时的补问请求。"""

    kind: Literal["clarification"]
    clarification: ClarificationRequest = Field(repr=False)


class UpgradeGeneration(DualPathModel):
    """升级分支：只允许两个封闭的模型侧升级理由。"""

    kind: Literal["upgrade"]
    reason: ModelUpgradeReason


SimpleGeneration: TypeAlias = Annotated[
    CandidateGeneration | ClarificationGeneration | UpgradeGeneration,
    Field(discriminator="kind"),
]

simple_generation_adapter = TypeAdapter(
    SimpleGeneration, config=ConfigDict(hide_input_in_errors=True)
)

# 受控 JSON 要求：唯一权威来源是本判别联合的程序侧 schema；每个回答模式各生成
# 一次（schema 相同、表达偏好来自固定表），模型消息里带的永远是程序侧文本。
_SIMPLE_SCHEMA_JSON = json.dumps(
    simple_generation_adapter.json_schema(),
    sort_keys=True,
    ensure_ascii=False,
    separators=(",", ":"),
)
_SIMPLE_JSON_REQUIREMENTS: dict[str, str] = {
    mode: build_simple_workflow_json_requirement(
        schema_json=_SIMPLE_SCHEMA_JSON, mode=mode
    )
    for mode in ("auto", "concise")
}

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

# 结果字段：与九项任务字段、index 合计构成本层完整严格条目形状。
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


def _canonical_generation_text(generation: DualPathModel) -> str:
    """生成对象的规范化文本：字段顺序与空白固定，作为本层私有冻结副本。"""
    return json.dumps(
        generation.model_dump(), sort_keys=True, ensure_ascii=False, separators=(",", ":")
    )


# ---------------------------------------------------------------------------
# 结果与交接：全部冻结，正文与对象引用不进 repr
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class SimpleCheckReport:
    """本地检查报表：强度、批次证据编号与检查项数。"""

    strength: Literal["deterministic", "structure"]
    calculation_evidence_id: str | None
    checked_item_count: int


@dataclass(frozen=True)
class SimpleCalculationItemOutcome:
    """单个检查项的冻结结果：正文与复算结果不进 repr。"""

    index: int
    operation: str
    expression: str = field(repr=False)
    claimed_expression: str | None = field(repr=False)
    succeeded: bool
    matched: bool | None
    computed_expression: str | None = field(repr=False)
    requested_domain: str | None = None
    applicability_domain: str | None = None
    verified_domain: str | None = None


@dataclass(frozen=True)
class SimpleCalculationDiagnostics:
    """批次诊断：只供升级交接复核，不是可发布事实。"""

    evidence_id: str
    items: tuple[SimpleCalculationItemOutcome, ...]


@dataclass(frozen=True)
class SimpleContextSources:
    """冻结的上下文来源：升级后按原样重建同一题面，不接受事后补写。"""

    effective_question: str = field(repr=False)
    context: MainRuntimeContext = field(repr=False)
    materials: tuple[LabeledMaterial, ...] = field(default=(), repr=False)
    has_image: bool = False
    vision_state: str | None = None
    required_conditions: tuple[str, ...] = field(default=(), repr=False)
    required_message_ids: tuple[tuple[UUID, int | None], ...] = ()
    selected_evidence_ids: tuple[str, ...] = ()
    full_payload_evidence_ids: tuple[str, ...] = ()
    selected_skill_ids: tuple[str, ...] = ()
    working_snapshot: WorkingStateSnapshot | None = None


@dataclass(frozen=True)
class SimpleUpgradeHandoff:
    """升级交接包：同一预算与同一执行器，未通过候选只作诊断用途。"""

    run_id: UUID
    mode: str
    reason_codes: tuple[ProgramUpgradeReason, ...]
    context_sources: SimpleContextSources = field(repr=False)
    budget_snapshot: RunBudgetSnapshot
    budget: RunBudget = field(repr=False)
    executor: ReadOnlyToolExecutor = field(repr=False)
    unvalidated_candidate: AnswerCandidate | None = field(default=None, repr=False)
    calculation: SimpleCalculationDiagnostics | None = field(default=None, repr=False)
    skill_state_snapshot: SkillStateSnapshot | None = field(default=None, repr=False)
    working_snapshot: WorkingStateSnapshot | None = field(default=None, repr=False)
    call_records: tuple[ModelCallRecord, ...] = ()
    candidate_marker: str = field(
        default="not_passed_for_diagnostics_only", init=False
    )


# 本层私有的**释放签发台账**：只有真实释放点会写它。下游只能用它证明
# "这份绑定确实由真实生产对象签发"，不能凭同类型 DTO 自行声明。
#
# 用**弱值**字典：登记不构成长期强引用——一旦结果对象被放弃（失败运行、被
# 拒绝后未消费、取消、收尾失败），绑定与它引用的预算/执行器就随对象一起被
# 回收，不会在长期进程里按运行累积。撤销时点：成功消费（显式 retire）或
# 结果对象被回收（弱引用自动清除）。
_ISSUED_RELEASES: "weakref.WeakValueDictionary[UUID, SimpleReleaseBinding]" = (
    weakref.WeakValueDictionary()
)


def is_issued_release(binding: object) -> bool:
    """该释放绑定是否由本层真实释放点签发（对象同一性，非字段一致性）。

    手工构造的同类型对象、按字段复制的"替换绑定"都不在台账里，一律判否。
    """
    if type(binding) is not SimpleReleaseBinding:
        return False
    return _ISSUED_RELEASES.get(binding.run_id) is binding


def retire_issued_release(binding: object) -> None:
    """成功消费后撤销台账登记（单次消费语义）。"""
    if type(binding) is not SimpleReleaseBinding:
        return
    if _ISSUED_RELEASES.get(binding.run_id) is binding:
        _ISSUED_RELEASES.pop(binding.run_id, None)


def issued_release_for_run(run_id: object) -> object | None:
    """**只读权威入口**：本运行当前仍签发的真实释放绑定对象（或 None）。

    它把"真实签发时刻"的归属暴露给请求级收口：runner 尚未返回、正文仍在
    途中时也能按**对象同一性**找到已签发的绑定。只读——不改台账、不批量
    清理；调用方必须先按预算与执行器对象同一性核对后才允许撤销。
    """
    return _ISSUED_RELEASES.get(run_id)  # type: ignore[arg-type]


@dataclass(frozen=True)
class SimpleReleaseBinding:
    """简化路径的公开只读权威释放视图。

    只在**真实释放时刻**由本层产出并登记进本层私有的签发台账：它把"这次运行
    是谁、用哪份预算与执行器、以什么强度放行了哪段冻结正文/补问"绑成一体。
    下游必须用 :func:`is_issued_release` 核对签发来源，而不是把"对象类型正确"
    或"字段彼此一致"当成放行证据。补问同时冻结问题**与完整、有序的缺项列表**；
    预算与执行器只作身份核对，不进 repr、不作授权凭据。
    """

    run_id: UUID
    mode: str
    budget: RunBudget = field(repr=False)
    executor: ReadOnlyToolExecutor = field(repr=False)
    release_kind: Literal["candidate", "clarification"]
    strength: Literal["deterministic", "structure"] | None
    checked_item_count: int
    calculation_evidence_id: str | None
    frozen_content: str = field(repr=False)
    frozen_missing_information: tuple[str, ...] = field(default=(), repr=False)
    # 释放时刻的真实计量事实：预算快照与必要调用记录。下游只能读这份冻结副本，
    # 不得在等待之后重新读取活动预算来替代它。
    frozen_budget_snapshot: RunBudgetSnapshot | None = field(default=None, repr=False)
    frozen_call_records: tuple[ModelCallRecord, ...] = field(default=(), repr=False)


@dataclass(frozen=True)
class CheckedCandidateResult:
    """通过本地检查的候选：报表与候选同时交出，调用记录原样保留。

    ``binding`` 是本层在**真实释放时刻**产出的公开只读权威释放视图：它带着本次
    运行的身份、原预算与执行器、放行强度与放行时的冻结正文。下游只允许用它证明
    "这确实是一次真实运行释放"，而不是把"对象类型正确"当成放行证据；手工构造的
    同类型对象没有真实 binding，无法冒充。
    """

    kind: Literal["checked_candidate"]
    candidate: AnswerCandidate = field(repr=False)
    report: SimpleCheckReport
    call_records: tuple[ModelCallRecord, ...] = ()
    binding: "SimpleReleaseBinding | None" = field(default=None, repr=False)


@dataclass(frozen=True)
class UpgradeResult:
    """升级结果：理由与交接包同源同序，不含可发布候选字段。"""

    kind: Literal["upgrade"]
    reason_codes: tuple[ProgramUpgradeReason, ...]
    handoff: SimpleUpgradeHandoff = field(repr=False)


@dataclass(frozen=True)
class ClarificationResult:
    """补问结果：不升级路径、不产生候选。"""

    kind: Literal["clarification"]
    clarification: ClarificationRequest = field(repr=False)
    call_records: tuple[ModelCallRecord, ...] = ()
    binding: "SimpleReleaseBinding | None" = field(default=None, repr=False)


SimpleWorkflowResult: TypeAlias = (
    CheckedCandidateResult | UpgradeResult | ClarificationResult
)

_T = TypeVar("_T")


# ---------------------------------------------------------------------------
# 入口复核：冻结结构与终态（全部同步、零 await、零预算交互）
# ---------------------------------------------------------------------------


def _rematerialize_classification(classification: object) -> RouteDecision:
    """严格重物化判别对象：只从公开字段重建独立实例，非法值一律固定拒绝。

    只核对类型不够：同类对象可被原地篡改（模型默认可变），直接交给纯选路函数
    会带着被篡改的字段通过。这里用同一模型从公开字段独立重物化——非法枚举、
    理由组合矛盾、字段类型不符都在此拒绝，错误不回显输入；只有重建成功的对象
    才允许进入既有纯选路规则，后续判别字段一律取自重建结果。
    """
    if type(classification) is not RouteDecision:
        _fail("classification_invalid")
    try:
        # 安全序列化：被篡改字段会进入默认序列化警告的 input_value（正文泄漏到
        # 警告输出面），此处只在本边界关闭序列化警告；随后仍执行严格 model_validate，
        # 拒绝口径不变，也不全局屏蔽警告。
        rebuilt = RouteDecision.model_validate(
            classification.model_dump(warnings=False)
        )
    except (TypeError, ValueError):
        _fail("classification_invalid")
    return rebuilt


def _freeze_required_message_ids(
    raw_items: object,
) -> tuple[tuple[object, int | None], ...]:
    """必要引用的二元素结构与版本逐项严格校验，并重建为全新元组。

    只物化外层容器不够：内层若是可变序列，等待期间调用方的改动仍会被带进来。
    这里逐项要求恰为二元素结构、版本只接受省略或真正的整数（布尔不算整数），
    并把每一项重建为全新元组；结构与版本非法一律固定拒绝、不静默放宽。
    编号部分原样保留（与解析侧 `str()` 比较口径一致），只重建容器与校验版本。
    """
    if type(raw_items) is not tuple:
        _fail("simple_context_mismatch")
    frozen: list[tuple[object, int | None]] = []
    for item in raw_items:
        if isinstance(item, (str, bytes)) or not isinstance(item, Sequence):
            _fail("simple_context_mismatch")
        parts = tuple(item)
        if len(parts) != 2:
            _fail("simple_context_mismatch")
        version = parts[1]
        if version is not None and (
            isinstance(version, bool) or not isinstance(version, int)
        ):
            _fail("simple_context_mismatch")
        frozen.append((parts[0], version))
    return tuple(frozen)


def _freeze_context_request(request: RoleContextRequest) -> RoleContextRequest:
    """本层独立请求快照：来源列表物化为元组、必要引用逐项重建，候选恒为空。

    与任务 6 的装配冻结口径一致但彼此独立：本层不调用其它模块的私有 helper，
    也不复制预算或执行器。快照建立后，上下文装配、事实引用检查与升级交接全部
    读取这一份；等待期间调用方对原内层列表的改动不再影响本层任何读取点。
    """
    return RoleContextRequest(
        role=request.role,
        policy=request.policy,
        system_prompt=request.system_prompt,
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
        pin_required=request.pin_required,
        include_overview=request.include_overview,
    )


def _validate_context_request(
    request: RoleContextRequest, *, vision_state: str | None, run_id: UUID
) -> None:
    """上下文请求的结构复核：只接受按定义构造的元组与同运行冻结对象。"""
    if request.role != "simple_generator":
        _fail("simple_context_mismatch")
    if request.system_prompt != SIMPLE_WORKFLOW_SYSTEM_PROMPT:
        _fail("simple_context_mismatch")
    if request.vision_state != vision_state:
        _fail("simple_context_mismatch")
    materials = request.materials
    if type(materials) is not tuple or any(
        type(material) is not LabeledMaterial for material in materials
    ):
        _fail("simple_context_mismatch")
    for identifier_group in (
        request.selected_evidence_ids,
        request.full_payload_evidence_ids,
        request.selected_skill_ids,
    ):
        if type(identifier_group) is not tuple or any(
            type(identifier) is not str for identifier in identifier_group
        ):
            _fail("simple_context_mismatch")
    conditions = request.required_conditions
    if type(conditions) is not tuple or any(
        type(condition) is not str for condition in conditions
    ):
        _fail("simple_context_mismatch")
    if type(request.required_message_ids) is not tuple:
        _fail("simple_context_mismatch")
    working = request.working_snapshot
    if working is not None and (
        type(working) is not WorkingStateSnapshot or working.run_id != run_id
    ):
        _fail("simple_context_mismatch")


def _parse_calculation_payload(payload_json: str) -> dict:
    """读取通道每次给出新鲜副本：非 JSON 与非法形状按固定码区分。"""
    try:
        payload = json.loads(payload_json)
    except (TypeError, ValueError):
        _fail("calculation_evidence_unreadable")
    if type(payload) is not dict:
        _fail("calculation_evidence_invalid")
    return payload


def _require_calculation_result_shape(
    raw: dict, *, has_claim: bool, succeeded: bool
) -> None:
    """结果四字段按真实工具的成功/失败形状核对：成功核查必须有合法复算结果。

    真实失败形状是四个结果字段一律为 None；有声明等式的成功项必须有布尔判定与
    非空复算结果，且不混入直接计算结果；无声明等式的成功项必须有非空精确结果与
    LaTeX 结果，且不得伪造判定。部分回执（缺字段、错类型、错形状）一律拒绝。
    """
    exact_result = raw["exact_result"]
    latex_result = raw["latex_result"]
    matched = raw["matched"]
    computed = raw["computed_expression"]
    applicability = raw["applicability_domain"]
    verified = raw["verified_domain"]
    allowed_domains = {"real", "positive", "negative", "nonzero", "nonnegative", "nonpositive"}
    if not succeeded:
        if any(
            value is not None
            for value in (exact_result, latex_result, matched, computed, applicability, verified)
        ):
            _fail("calculation_evidence_invalid")
        return
    if has_claim:
        if type(matched) is not bool:
            _fail("calculation_evidence_invalid")
        if type(computed) is not str or not computed:
            _fail("calculation_evidence_invalid")
        if applicability not in allowed_domains or verified not in allowed_domains:
            _fail("calculation_evidence_invalid")
        if raw["requested_domain"] is not None and verified != raw["requested_domain"]:
            _fail("calculation_evidence_invalid")
        if not domain_covers(applicability, verified):
            _fail("calculation_evidence_invalid")
        if exact_result is not None or latex_result is not None:
            _fail("calculation_evidence_invalid")
        return
    if type(exact_result) is not str or not exact_result:
        _fail("calculation_evidence_invalid")
    if type(latex_result) is not str or not latex_result:
        _fail("calculation_evidence_invalid")
    if matched is not None or computed is not None:
        _fail("calculation_evidence_invalid")
    if applicability is not None and applicability not in allowed_domains:
        _fail("calculation_evidence_invalid")
    if verified is not None:
        _fail("calculation_evidence_invalid")


def _verify_calculation_batch(
    payload: dict, checks: Sequence[CalculationCheck]
) -> tuple[SimpleCalculationItemOutcome, ...]:
    """逐项核对批次证据与冻结声明：完整键集、严格类型、位置数量与形状全等才接受。

    条目必须正好是 17 键（九项任务字段 + index + 七个结果字段）：缺字段不再被
    当作合法的 None，多字段也不放行；整数位用严格类型核对，布尔与浮点冒充一律
    拒绝；任务字段逐项按值且按类型相等，错任务、错位置、错数量都拒绝。
    """
    if set(payload) != {"tool", "total_items", "failed_items", "items"}:
        _fail("calculation_evidence_invalid")
    if type(payload["tool"]) is not str or payload["tool"] != "calculate":
        _fail("calculation_evidence_invalid")
    raw_items = payload["items"]
    if type(raw_items) is not list or len(raw_items) != len(checks):
        _fail("calculation_evidence_invalid")
    total_items = payload["total_items"]
    claimed_failed = payload["failed_items"]
    if type(total_items) is not int or type(claimed_failed) is not int:
        _fail("calculation_evidence_invalid")
    outcomes: list[SimpleCalculationItemOutcome] = []
    failed_items = 0
    for position, (raw, check) in enumerate(zip(raw_items, checks), start=1):
        if type(raw) is not dict or set(raw) != _CALCULATION_ITEM_KEYS:
            _fail("calculation_evidence_invalid")
        if type(raw["index"]) is not int or raw["index"] != position:
            _fail("calculation_evidence_invalid")
        for field_name in _CALCULATION_ITEM_FIELDS:
            expected = getattr(check, field_name)
            actual = raw[field_name]
            # 严格相等：类型不符（如 1 与 True、1 与 1.0）与值不符同样拒绝。
            if type(actual) is not type(expected) or actual != expected:
                _fail("calculation_evidence_invalid")
        succeeded = raw["succeeded"]
        if type(succeeded) is not bool:
            _fail("calculation_evidence_invalid")
        _require_calculation_result_shape(
            raw,
            has_claim=check.claimed_expression is not None,
            succeeded=succeeded,
        )
        if succeeded is False:
            # 失败项只记录标记：既不是"不一致"，也不得伪造判定。
            failed_items += 1
        outcomes.append(
            SimpleCalculationItemOutcome(
                index=position,
                operation=check.operation,
                expression=check.expression,
                claimed_expression=check.claimed_expression,
                succeeded=succeeded,
                matched=raw["matched"],
                computed_expression=raw["computed_expression"],
                requested_domain=raw["requested_domain"],
                applicability_domain=raw["applicability_domain"],
                verified_domain=raw["verified_domain"],
            )
        )
    if total_items != len(raw_items) or claimed_failed != failed_items:
        _fail("calculation_evidence_invalid")
    return tuple(outcomes)


def _strength_report(
    diagnostics: SimpleCalculationDiagnostics | None,
) -> SimpleCheckReport:
    """强度只由检查事实决定：无批次为结构强度，全项通过才是确定性强度。"""
    if diagnostics is None:
        return SimpleCheckReport(
            strength="structure", calculation_evidence_id=None, checked_item_count=0
        )
    deterministic = all(
        item.succeeded is True and item.matched is True for item in diagnostics.items
    )
    return SimpleCheckReport(
        strength="deterministic" if deterministic else "structure",
        calculation_evidence_id=diagnostics.evidence_id,
        checked_item_count=len(diagnostics.items),
    )


class SimpleWorkflow:
    """简单路径工作流：一次入口复核、一次生成、一次本地核查与确定交接。"""

    def __init__(
        self,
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
        on_stage_fact: Callable[[str, str, str], None] | None = None,
    ) -> None:
        if type(mode) is not str or mode not in ("auto", "concise"):
            _fail("answer_mode_invalid")
        if type(has_image) is not bool:
            _fail("image_flag_invalid")
        if has_image:
            # 有图时可信上层必须已完成本轮分析，简单路径不重读图片、不看历史投影。
            if vision_state != "sufficient":
                _fail("vision_analysis_insufficient")
        elif vision_state is not None:
            _fail("vision_state_unexpected")
        if type(selection) is not RouteSelection:
            _fail("simple_selection_invalid")
        if selection.path != "simple_workflow" or selection.mode != mode:
            _fail("simple_selection_invalid")
        classification = selection.classification
        if classification is None:
            _fail("simple_selection_invalid")
        decision = _rematerialize_classification(classification)
        if (
            route_from_classification(mode=mode, decision=decision).path
            != "simple_workflow"
        ):
            _fail("simple_selection_invalid")
        if type(context_request) is not RoleContextRequest:
            _fail("simple_context_required")
        _validate_context_request(
            context_request, vision_state=vision_state, run_id=run_id
        )
        if context_request.candidate is not None:
            # 入口明确拒绝，不改写、不投喂、不复制既有候选。
            _fail("simple_candidate_not_allowed")
        if type(model_client) is not RunRoleModelClient:
            _fail("simple_client_required")
        if not isinstance(executor, ReadOnlyToolExecutor):
            # 运行绑定不可核对即视为不一致：本层不接受无法核对的执行入口。
            _fail("run_binding_mismatch")

        self._mode = mode
        # 判别字段一律取自严格重物化后的对象，不取调用方交出的实例。
        self._task_type = decision.task_type
        self._has_image = has_image
        self._vision_state = vision_state
        # 本层独立请求快照：装配、引用检查与交接共用同一份冻结请求。
        self._context_request = _freeze_context_request(context_request)
        self._run_id = run_id
        self._budget = budget
        self._executor = executor
        self._model_client = model_client
        self._on_stage_fact = on_stage_fact
        self._json_requirement = with_answer_guidance(
            _SIMPLE_JSON_REQUIREMENTS[mode], self._context_request.context
        )
        self._executed = False
        # 终态复核：预算终态（含 token_overdrawn／budget_closed／deadline_reached）
        # 一律优先于运行绑定终态，避免绑定错误覆盖已有预算终态。
        self._ensure_open_or_raise()

    @classmethod
    def release_classifier_clarification(
        cls,
        *,
        selection: object,
        context: RoleContextResult,
        source_request: RoleContextRequest,
        mode: str,
        run_id: UUID,
        budget: RunBudget,
        executor: ReadOnlyToolExecutor,
        model_client: RunRoleModelClient,
    ) -> ClarificationResult:
        """Issue a real simple-path clarification from one classifier invocation.

        The selection must be the unmodified, single-use object issued by
        ``select_execution_path`` for these exact run resources and context objects.
        This path freezes classifier records and budget at release time and performs
        no generator, checker, reservation, or additional model call.
        """
        if (
            type(selection) is not ClarificationSelection
            or type(context) is not RoleContextResult
            or type(source_request) is not RoleContextRequest
            or type(run_id) is not UUID
            or not isinstance(budget, RunBudget)
            or not isinstance(executor, ReadOnlyToolExecutor)
            or type(model_client) is not RunRoleModelClient
            or type(mode) is not str
            or mode not in ("auto", "concise")
            or selection.mode != mode
            or selection.reason_codes != ("clarification_requested",)
            or source_request.role != "classifier"
            or source_request.system_prompt != CLASSIFIER_SYSTEM_PROMPT
            or context.role != "classifier"
            or source_request.policy.mode != "main"
        ):
            _fail("simple_selection_invalid")

        if not consume_issued_clarification_selection(
            selection,
            run_id=run_id,
            budget=budget,
            executor=executor,
            context=context,
            source_request=source_request,
        ):
            _fail("simple_selection_invalid")

        client_binding = model_client.trusted_client_binding()
        executor_binding = executor.trusted_run_binding()
        if (
            client_binding.run_id != run_id
            or client_binding.budget is not budget
            or client_binding.executor is not executor
            or client_binding.closed is not False
            or executor_binding.run_id != run_id
            or executor_binding.budget is not budget
            or executor_binding.closed is not False
            or client_binding.versions.prompt_version != CLASSIFIER_PROMPT_VERSION
            or client_binding.versions.schema_version != CLASSIFIER_SCHEMA_VERSION
        ):
            _fail("run_binding_mismatch")

        if run_id in _ISSUED_RELEASES:
            _fail("workflow_already_executed")
        try:
            clarification = ClarificationRequest.model_validate(
                selection.clarification.model_dump(warnings=False)
            )
        except (TypeError, ValueError):
            _fail("simple_generation_invalid")
        records = selection.records
        if (
            type(records) is not tuple
            or not records
            or any(type(record) is not ModelCallRecord for record in records)
            or any(record.role != "classifier" for record in records)
        ):
            _fail("simple_selection_invalid")

        binding = SimpleReleaseBinding(
            run_id=run_id,
            mode=mode,
            budget=budget,
            executor=executor,
            release_kind="clarification",
            strength=None,
            checked_item_count=0,
            calculation_evidence_id=None,
            frozen_content=clarification.question,
            frozen_missing_information=tuple(clarification.missing_information),
            frozen_budget_snapshot=budget.snapshot(),
            frozen_call_records=tuple(records),
        )
        _ISSUED_RELEASES[run_id] = binding
        return ClarificationResult(
            kind="clarification",
            clarification=clarification,
            call_records=tuple(records),
            binding=binding,
        )

    # ------------------------------------------------------------------
    # 主入口
    # ------------------------------------------------------------------

    async def run(self) -> SimpleWorkflowResult:
        """执行一次简单路径：至多一次生成调用，结果按三分支之一交出。"""
        if self._executed:
            # 一次性边界：第二次与并发第二次都在任何预算交互之前拒绝。
            _fail("workflow_already_executed")
        self._executed = True
        self._ensure_open_or_raise()
        try:
            context = await self._guarded(
                build_role_context(request=self._context_request, executor=self._executor)
            )
        except ToolReadError:
            # 装配期读取失败：翻译/上报前先复查终态，预算与运行绑定终态优先；
            # 非终态时原样保留装配层故障，本层不新增故障码。
            self._ensure_open_or_raise()
            raise
        self._ensure_open_or_raise()
        self._budget.begin_solver_turn()
        captured: list[str] = []

        def _capture(text: str) -> object:
            """解析出口：通过校验即冻结本层私有副本，供后续重物化使用。"""
            parsed = simple_generation_adapter.validate_json(text)
            captured.append(_canonical_generation_text(parsed))
            return parsed

        # 模型调用层在外部取消时自行关闭同一预算并收口在途尝试，本层不重复关闭。
        outcome = await self._model_client.complete_structured(
            role="simple_generator",
            context=context,
            validator=_capture,
            purpose="work",
            json_requirement=self._json_requirement,
        )
        if not captured:
            _fail("simple_generation_invalid")
        # 重物化：只使用本层冻结的文本；模型调用层交出的对象引用不进入结果与交接包。
        generation = simple_generation_adapter.validate_json(captured[-1])
        self._ensure_open_or_raise()
        records = tuple(outcome.records)
        if type(generation) is CandidateGeneration:
            return await self._handle_candidate(generation, records)
        if type(generation) is UpgradeGeneration:
            return await self._upgrade_path(
                (generation.reason,), unvalidated=None, diagnostics=None, records=records
            )
        if type(generation) is ClarificationGeneration:
            self._ensure_open_or_raise()
            return ClarificationResult(
                kind="clarification",
                clarification=generation.clarification,
                call_records=records,
                binding=self._release_binding(
                    release_kind="clarification",
                    strength=None,
                    checked_item_count=0,
                    calculation_evidence_id=None,
                    frozen_content=generation.clarification.question,
                    frozen_missing_information=tuple(
                        generation.clarification.missing_information
                    ),
                    call_records=records,
                ),
            )
        _fail("simple_generation_invalid")

    # ------------------------------------------------------------------
    # 候选分支：证据边界 → 本地核查 → 理由收集
    # ------------------------------------------------------------------

    async def _handle_candidate(
        self, generation: CandidateGeneration, records: tuple[ModelCallRecord, ...]
    ) -> SimpleWorkflowResult:
        candidate = generation.candidate
        await self._validate_evidence_references(candidate.evidence_ids)
        diagnostics: SimpleCalculationDiagnostics | None = None
        if candidate.calculation_checks:
            self._emit_stage_fact("checker", "checking", "started")
            try:
                diagnostics = await self._run_calculation_checks(
                    candidate.calculation_checks
                )
            except asyncio.CancelledError:
                raise
            except Exception:
                self._emit_stage_fact("checker", "checking", "failed")
                raise
            self._emit_stage_fact("checker", "checking", "succeeded")
        reasons = self._collect_upgrade_reasons(generation, diagnostics)
        if reasons:
            return await self._upgrade_path(
                reasons,
                unvalidated=candidate,
                diagnostics=diagnostics,
                records=records,
            )
        self._ensure_open_or_raise()
        report = _strength_report(diagnostics)
        return CheckedCandidateResult(
            kind="checked_candidate",
            candidate=candidate,
            report=report,
            call_records=records,
            binding=self._release_binding(
                release_kind="candidate",
                strength=report.strength,
                checked_item_count=report.checked_item_count,
                calculation_evidence_id=report.calculation_evidence_id,
                frozen_content=candidate.content,
                call_records=records,
            ),
        )

    def _emit_stage_fact(self, role: str, stage: str, status: str) -> None:
        """Report an observed domain boundary; never infer it from report counters."""
        if self._on_stage_fact is not None:
            self._on_stage_fact(role, stage, status)

    def _release_binding(
        self,
        *,
        release_kind: Literal["candidate", "clarification"],
        strength: Literal["deterministic", "structure"] | None,
        checked_item_count: int,
        calculation_evidence_id: str | None,
        frozen_content: str,
        frozen_missing_information: tuple[str, ...] = (),
        call_records: tuple[ModelCallRecord, ...] = (),
    ) -> SimpleReleaseBinding:
        """在真实释放时刻构造并**登记**公开只读权威释放视图（同步、零 await）。

        同时冻结**释放时刻**的真实计量事实（预算快照 + 本次调用记录）：它们是
        权威副本，之后活动预算再发生任何变化都不影响发布事实。
        """
        binding = SimpleReleaseBinding(
            run_id=self._run_id,
            mode=self._mode,
            budget=self._budget,
            executor=self._executor,
            release_kind=release_kind,
            strength=strength,
            checked_item_count=checked_item_count,
            calculation_evidence_id=calculation_evidence_id,
            frozen_content=frozen_content,
            frozen_missing_information=tuple(frozen_missing_information),
            frozen_budget_snapshot=self._budget.snapshot(),
            frozen_call_records=tuple(call_records),
        )
        _ISSUED_RELEASES[self._run_id] = binding
        return binding

    def _collect_upgrade_reasons(
        self,
        generation: CandidateGeneration,
        diagnostics: SimpleCalculationDiagnostics | None,
    ) -> tuple[ProgramUpgradeReason, ...]:
        """按声明顺序收集升级理由：同源去重、不设数量上限（封顶由类型保证）。"""
        reasons: list[ProgramUpgradeReason] = []
        if diagnostics is None:
            if self._task_type in _MATH_TASK_TYPES:
                reasons.append("required_calculation_missing")
        else:
            if any(item.matched is False for item in diagnostics.items):
                reasons.append("calculation_mismatch")
            if any(item.succeeded is False for item in diagnostics.items):
                reasons.append("calculation_not_completed")
        if generation.risk_flags:
            # 数值全对不抵扣语义风险：候选携带非空风险标记即升级。
            reasons.append("semantic_risk_flagged")
        return tuple(reasons)

    async def _validate_evidence_references(self, evidence_ids: Sequence[str]) -> None:
        """候选引用必须先落在冻结集合内（无 IO 先查），再逐个核对可读与非方法来源。"""
        frozen = self._context_request.selected_evidence_ids
        for evidence_id in evidence_ids:
            if type(evidence_id) is not str or evidence_id not in frozen:
                _fail("evidence_reference_invalid")
        for evidence_id in evidence_ids:
            try:
                evidence = await self._guarded(
                    self._executor.read_evidence(evidence_id)
                )
            except ToolReadError:
                # 翻译前复查终态：预算终态与运行绑定终态优先于本层故障码。
                self._ensure_open_or_raise()
                _fail("evidence_reference_invalid")
            for source in evidence.sources:
                if source.kind == "skill" or source.source_type == SKILL_SOURCE_TYPE:
                    # 方法提示不是事实证据，不能支持候选的等式声明。
                    _fail("evidence_reference_invalid")
        self._ensure_open_or_raise()

    async def _run_calculation_checks(
        self, checks: Sequence[CalculationCheck]
    ) -> SimpleCalculationDiagnostics:
        """一次数学批次：一批一次核查用途工具调用，读取后逐项与冻结批次核对。"""
        try:
            intent = ToolCallIntent(
                tool_name="calculate",
                arguments={"tasks": [check.model_dump() for check in checks]},
            )
        except (TypeError, ValueError):
            # 合法候选的整批参数仍可能超过工具参数上限：固定拒绝，不拆批、不截断、
            # 不重新生成、也不转业务升级；裸校验错误不逃出本层。
            _fail("calculation_batch_too_large")
        observation = await self._guarded(
            self._executor.execute(intent, purpose="verification")
        )
        self._ensure_open_or_raise()
        if observation.status == "unavailable":
            self._ensure_open_or_raise()
            _fail("calculation_tool_unavailable")
        evidence_id = observation.evidence_id
        if evidence_id is None:
            # 超时或整批失败：观察没有证据编号，不重跑工具、不伪装成业务缺口。
            self._ensure_open_or_raise()
            _fail("calculation_tool_failed")
        try:
            evidence = await self._read_calculation_evidence(evidence_id)
        except ToolReadError:
            self._ensure_open_or_raise()
            _fail("calculation_evidence_unreadable")
        self._ensure_open_or_raise()
        if evidence.evidence_id != evidence_id or evidence.tool_name != "calculate":
            # 读取通道交出的证据必须与本次观察同源同工具，否则整体拒绝。
            _fail("calculation_evidence_invalid")
        payload = _parse_calculation_payload(evidence.payload_json)
        items = _verify_calculation_batch(payload, checks)
        return SimpleCalculationDiagnostics(evidence_id=evidence_id, items=items)

    async def _read_calculation_evidence(self, evidence_id: str) -> ToolEvidence:
        return await self._guarded(self._executor.read_evidence(evidence_id))

    # ------------------------------------------------------------------
    # 升级交接
    # ------------------------------------------------------------------

    async def _upgrade_path(
        self,
        reasons: tuple[ProgramUpgradeReason, ...],
        *,
        unvalidated: AnswerCandidate | None,
        diagnostics: SimpleCalculationDiagnostics | None,
        records: tuple[ModelCallRecord, ...],
    ) -> UpgradeResult:
        """路径恰一次升为 agent 并冻结技能快照；交接包与本次运行同源。"""
        skill_snapshot = await self._rebind_execution_path()
        self._ensure_open_or_raise()
        handoff = SimpleUpgradeHandoff(
            run_id=self._run_id,
            mode=self._mode,
            reason_codes=reasons,
            context_sources=self._context_sources(),
            budget_snapshot=self._budget.snapshot(),
            budget=self._budget,
            executor=self._executor,
            unvalidated_candidate=unvalidated,
            calculation=diagnostics,
            skill_state_snapshot=skill_snapshot,
            working_snapshot=self._context_request.working_snapshot,
            call_records=records,
        )
        result = UpgradeResult(
            kind="upgrade", reason_codes=handoff.reason_codes, handoff=handoff
        )
        self._ensure_open_or_raise()
        return result

    async def _rebind_execution_path(self) -> SkillStateSnapshot | None:
        """同一执行器、同一执行锁内升级；未接线加载状态时以固定码拒绝。"""
        try:
            await self._guarded(self._executor.upgrade_execution_path("agent"))
            return await self._guarded(self._executor.snapshot_loaded_skills())
        except RunBudgetError:
            raise
        except ValueError:
            # 执行入口的前置条件错误（未接线加载状态/执行器在升级阶段已关闭）：
            # 翻译成本层固定码，不让裸 ValueError 逃出承诺固定码的层边界。
            # 翻译前复查终态：预算终态与运行绑定终态优先于本层故障码，
            # `upgrade_path_unavailable` 只表示确实未接线等非终态故障。
            self._ensure_open_or_raise()
            _fail("upgrade_path_unavailable")

    def _context_sources(self) -> SimpleContextSources:
        """按原样冻结本次题面：读取本层请求快照，不补写、不重读图片、不用历史投影。"""
        request = self._context_request
        return SimpleContextSources(
            effective_question=request.effective_question,
            context=request.context,
            materials=tuple(request.materials),
            has_image=self._has_image,
            vision_state=self._vision_state,
            required_conditions=tuple(request.required_conditions),
            required_message_ids=tuple(request.required_message_ids),
            selected_evidence_ids=tuple(request.selected_evidence_ids),
            full_payload_evidence_ids=tuple(request.full_payload_evidence_ids),
            selected_skill_ids=tuple(request.selected_skill_ids),
            working_snapshot=request.working_snapshot,
        )

    # ------------------------------------------------------------------
    # 终态与取消
    # ------------------------------------------------------------------

    def _ensure_open_or_raise(self) -> None:
        """终态复核（同步零 await）：预算终态优先，其后核对运行绑定。"""
        snapshot = self._budget.snapshot()
        if snapshot.closed_reason == "token_overdrawn":
            raise RunBudgetError("运行预算已因 token 超限锁定", code="token_overdrawn")
        if snapshot.is_closed:
            raise RunBudgetError("运行预算已关闭", code="budget_closed")
        if snapshot.seconds_remaining <= 0:
            raise RunBudgetError("已到达运行截止时间", code="deadline_reached")
        binding = self._executor.trusted_run_binding()
        if binding.closed is True:
            _fail("run_binding_closed")
        if binding.run_id != self._run_id or binding.budget is not self._budget:
            _fail("run_binding_mismatch")

    async def _guarded(self, awaitable: Awaitable[_T]) -> _T:
        """本层发起的等待点：取消时先关闭同一预算再原样传播取消信号。

        关闭幂等且保留首因：内层（如工具执行层的活跃执行）若已自行关闭，
        重复关闭不改变终态，也不覆盖原始取消。
        """
        try:
            return await awaitable
        except asyncio.CancelledError:
            try:
                self._budget.close()
            except Exception:
                pass
            raise
