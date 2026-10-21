"""任务 8：任务分类领域契约与三种回答模式的选路入口。

- 领域：严格判别联合（route / clarification）；schema 只有一个生成入口
  ``classifier_decision_adapter.json_schema()``，不手写第二份字段表；
- 选路：公开纯函数 ``route_from_classification`` 按固定顺序收集全部触发码
  （内部程序理由上限 5，不静默截断），deep 不适用、非路线分支拒绝；
- 入口：``select_execution_path`` 先做回答模式与图片门禁（图片关卡先于 deep，
  deep 零分类零计量）；auto/concise 经任务 7 调用层完成一次受控分类调用。
  理由与安全字段矛盾属于领域输出不一致：走既有格式修复，仍矛盾即失败，
  不默认改判 Agent。

测试只用假依赖与本地 MockTransport 覆盖；本模块不读环境、不连外部服务。
"""

from __future__ import annotations

import json
import threading
import weakref
from dataclasses import dataclass, field, replace
from typing import Annotated, Literal, NoReturn, TypeAlias

from pydantic import (
    AfterValidator,
    ConfigDict,
    Field,
    TypeAdapter,
    model_validator,
)

from agent.dual_path.classifier_prompt import build_classifier_json_requirement
from agent.dual_path.context_builder import RoleContextRequest, RoleContextResult
from agent.dual_path.model_client import ModelCallRecord, RunRoleModelClient
from agent.dual_path.types import (
    AnswerMode,
    ClarificationRequest,
    DualPathModel,
    ExecutionPath,
)
from services.runtime_context_repository import MainRuntimeContext

# ---------------------------------------------------------------------------
# 封闭枚举（唯一程序来源；Prompt 说明表与其一致性由测试核对）
# ---------------------------------------------------------------------------

TaskType: TypeAlias = Literal[
    "calculation",
    "concept_explanation",
    "formula_substitution",
    "proof",
    "modeling",
    "mixed",
    "other",
]
ExecutionComplexity: TypeAlias = Literal["routine", "uncertain", "complex"]
ModelReasonCode: TypeAlias = Literal[
    "routine_calculation",
    "standard_concept",
    "given_formula_substitution",
    "requires_derivation",
    "requires_modeling",
    "exploration_required",
    "conditions_uncertain",
    "outside_simple_coverage",
]
RiskFlag: TypeAlias = Literal[
    "domain",
    "units",
    "formula_applicability",
    "graph_relation_inference",
    "reference_ambiguity",
    "multi_method_exploration",
    "cross_domain",
]
# 程序侧理由（封闭类型）：三个单例码各自独占分支，五个保守触发码按声明顺序组合。
RouteReason: TypeAlias = Literal[
    "deep_direct_agent",
    "clarification_requested",
    "safe_simple_route",
    "uncovered_task_type",
    "complexity_uncertain",
    "complexity_complex",
    "exploration_required",
    "risk_flagged",
    "model_suggested_agent",
]

# 首版三类简单任务；其余四类超出简单覆盖。
SAFE_TASK_TYPES: frozenset[str] = frozenset(
    {"calculation", "concept_explanation", "formula_substitution"}
)
# 保守侧模型理由：与"全部安全条件成立"同时出现即领域输出不一致。
CONSERVATIVE_MODEL_REASONS: frozenset[str] = frozenset(
    {
        "requires_derivation",
        "requires_modeling",
        "exploration_required",
        "conditions_uncertain",
        "outside_simple_coverage",
    }
)
# 内部程序理由上限：五个保守触发码可同时成立，按固定顺序全部收集，不截断。
MAX_PROGRAM_REASON_CODES = 5

_MODEL_REASON_MAX = 4
_RISK_FLAG_MAX = 8


def _require_unique_model_reasons(
    value: list[ModelReasonCode],
) -> list[ModelReasonCode]:
    if len(set(value)) != len(value):
        raise ValueError("模型理由不得重复")
    return value


def _require_unique_risk_flags(value: list[RiskFlag]) -> list[RiskFlag]:
    if len(set(value)) != len(value):
        raise ValueError("风险标记不得重复")
    return value


ModelReasonCodeList: TypeAlias = Annotated[
    list[ModelReasonCode],
    Field(min_length=1, max_length=_MODEL_REASON_MAX),
    AfterValidator(_require_unique_model_reasons),
]
RiskFlagList: TypeAlias = Annotated[
    list[RiskFlag],
    Field(max_length=_RISK_FLAG_MAX),
    AfterValidator(_require_unique_risk_flags),
]


# ---------------------------------------------------------------------------
# 领域模型：二选一判别联合
# ---------------------------------------------------------------------------


class RouteDecision(DualPathModel):
    """路线判别分支：只描述选路所需字段，不含答案与解题过程。"""

    kind: Literal["route"]
    task_type: TaskType
    execution_complexity: ExecutionComplexity
    needs_exploration: bool
    risk_flags: RiskFlagList
    suggested_path: ExecutionPath
    reason_codes: ModelReasonCodeList

    @model_validator(mode="after")
    def _reasons_must_not_contradict_safe_fields(self) -> "RouteDecision":
        """全部安全字段成立时携带保守侧理由：领域输出不一致，交给格式修复。"""
        fields_all_safe = (
            self.suggested_path == "simple_workflow"
            and self.execution_complexity == "routine"
            and self.needs_exploration is False
            and not self.risk_flags
            and self.task_type in SAFE_TASK_TYPES
        )
        if fields_all_safe and any(
            code in CONSERVATIVE_MODEL_REASONS for code in self.reason_codes
        ):
            raise ValueError("模型理由与安全选路字段不一致")
        return self


class ClarificationDecision(DualPathModel):
    """澄清判别分支：只补问缺失信息，不给出答案；正文不进默认展示。"""

    kind: Literal["clarification"]
    clarification: ClarificationRequest = Field(repr=False)


ClassifierDecision: TypeAlias = Annotated[
    RouteDecision | ClarificationDecision, Field(discriminator="kind")
]

# 联合 schema 的唯一生成入口：对其调用 json_schema()，不对手写字段表。
classifier_decision_adapter = TypeAdapter(
    ClassifierDecision, config=ConfigDict(hide_input_in_errors=True)
)

# 导入期生成一次：等价 schema 输入产生逐字节一致的要求文本。
_CLASSIFIER_JSON_REQUIREMENT = build_classifier_json_requirement(
    schema_json=json.dumps(
        classifier_decision_adapter.json_schema(),
        sort_keys=True,
        ensure_ascii=False,
        separators=(",", ":"),
    )
)


# ---------------------------------------------------------------------------
# 入口结果类型与固定错误
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class RouteSelection:
    """选路结论：路径、建议来源、覆盖事实、程序理由与本次调用记录。"""

    kind: Literal["route"] = field(default="route", init=False)
    mode: AnswerMode
    path: ExecutionPath
    suggested_path: ExecutionPath | None
    overrode_suggestion: bool
    reason_codes: tuple[RouteReason, ...]
    classification: RouteDecision | None
    records: tuple[ModelCallRecord, ...]


@dataclass(frozen=True)
class ClarificationSelection:
    """澄清结论：不进入任一路径，不发布答案；补问正文不进 repr。"""

    kind: Literal["clarification"] = field(default="clarification", init=False)
    mode: AnswerMode
    clarification: ClarificationRequest = field(repr=False)
    reason_codes: tuple[RouteReason, ...]
    records: tuple[ModelCallRecord, ...]


# A classifier clarification is not a publishable release by itself. Keep a weak,
# single-consumption proof that this exact selection came from select_execution_path
# with this exact run binding and frozen classifier context.
_ISSUED_CLARIFICATIONS: dict[int, tuple[weakref.ReferenceType, tuple[object, ...]]] = {}
_ISSUED_CLARIFICATIONS_LOCK = threading.Lock()


def _clarification_selection_fingerprint(
    selection: ClarificationSelection,
) -> tuple[object, ...]:
    clarification = selection.clarification
    return (
        selection.mode,
        clarification.question,
        tuple(clarification.missing_information),
        tuple(selection.reason_codes),
        tuple(id(record) for record in selection.records),
    )


def _register_clarification_selection(
    selection: ClarificationSelection,
    *,
    context: RoleContextResult,
    client: RunRoleModelClient,
    source_request: RoleContextRequest | None,
) -> None:
    binding = client.trusted_client_binding()
    key = id(selection)

    def remove(reference: weakref.ReferenceType) -> None:
        with _ISSUED_CLARIFICATIONS_LOCK:
            current = _ISSUED_CLARIFICATIONS.get(key)
            if current is not None and current[0] is reference:
                _ISSUED_CLARIFICATIONS.pop(key, None)

    reference = weakref.ref(selection, remove)
    issue = (
        binding.run_id,
        id(binding.budget),
        id(binding.executor),
        id(context),
        None if source_request is None else id(source_request),
        selection.mode,
        _clarification_selection_fingerprint(selection),
    )
    with _ISSUED_CLARIFICATIONS_LOCK:
        _ISSUED_CLARIFICATIONS[key] = (reference, issue)


def consume_issued_clarification_selection(
    selection: object,
    *,
    run_id: object,
    budget: object,
    executor: object,
    context: object,
    source_request: object,
) -> bool:
    """Consume the exact classifier-produced selection for its original run."""
    if type(selection) is not ClarificationSelection:
        return False
    key = id(selection)
    with _ISSUED_CLARIFICATIONS_LOCK:
        issued = _ISSUED_CLARIFICATIONS.pop(key, None)
    if issued is None or issued[0]() is not selection:
        return False
    if type(context) is not RoleContextResult:
        return False
    # The ids and exact source request are compared against values frozen at issuance.
    frozen = issued[1]
    return (
        frozen[0] == run_id
        and frozen[1] == id(budget)
        and frozen[2] == id(executor)
        and frozen[3] == id(context)
        and frozen[4] == (None if source_request is None else id(source_request))
        and frozen[5] == selection.mode
        and frozen[6] == _clarification_selection_fingerprint(selection)
    )


_PATH_SELECTION_MESSAGES: dict[str, str] = {
    "answer_mode_invalid": "回答模式无效：只允许 auto、concise、deep",
    "image_flag_invalid": "图片标记必须是布尔值",
    "vision_analysis_insufficient": "图片分析状态不足以继续，请补全信息后重试",
    "vision_state_unexpected": "未提供图片时不得携带图片分析状态",
    "classifier_context_required": "分类器上下文缺失或类型不符",
    "classifier_client_required": "分类器调用层缺失或类型不符",
    "classifier_context_mismatch": "上下文角色不是分类器",
}


class PathSelectionError(ValueError):
    """入口固定错误：错误码＋固定中文消息；不回显调用方原始输入。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


def _fail_selection(code: str) -> NoReturn:
    raise PathSelectionError(_PATH_SELECTION_MESSAGES[code], code=code)


# ---------------------------------------------------------------------------
# 纯选路：已校验领域对象 → 路径结论（固定顺序收集全部触发码）
# ---------------------------------------------------------------------------


def route_from_classification(
    *, mode: AnswerMode, decision: RouteDecision
) -> RouteSelection:
    """按固定顺序收集全部保守触发码；全部安全条件成立时走简单路径。

    模式严格只接受普通字符串 auto/concise（deep 与其它输入一律固定拒绝）。
    """
    if type(mode) is not str or mode not in ("auto", "concise"):
        _fail_selection("answer_mode_invalid")
    if type(decision) is not RouteDecision:
        raise TypeError("选路只接受 RouteDecision")
    triggers: list[RouteReason] = []
    if decision.task_type not in SAFE_TASK_TYPES:
        triggers.append("uncovered_task_type")
    if decision.execution_complexity == "uncertain":
        triggers.append("complexity_uncertain")
    elif decision.execution_complexity == "complex":
        triggers.append("complexity_complex")
    if decision.needs_exploration:
        triggers.append("exploration_required")
    if decision.risk_flags:
        triggers.append("risk_flagged")
    if decision.suggested_path == "agent":
        triggers.append("model_suggested_agent")
    if triggers:
        return RouteSelection(
            mode=mode,
            path="agent",
            suggested_path=decision.suggested_path,
            overrode_suggestion=decision.suggested_path == "simple_workflow",
            reason_codes=tuple(triggers),
            classification=decision,
            records=(),
        )
    return RouteSelection(
        mode=mode,
        path="simple_workflow",
        suggested_path=decision.suggested_path,
        overrode_suggestion=False,
        reason_codes=("safe_simple_route",),
        classification=decision,
        records=(),
    )


# ---------------------------------------------------------------------------
# 薄入口：模式/图片门禁 → deep 短路 → 一次受控分类调用
# ---------------------------------------------------------------------------


async def select_execution_path(
    *,
    mode: AnswerMode,
    has_images: bool,
    vision_state: str | None = None,
    context: RoleContextResult | None = None,
    client: RunRoleModelClient | None = None,
    source_request: RoleContextRequest | None = None,
) -> RouteSelection | ClarificationSelection:
    """三种回答模式的统一选路入口；图片关卡先于一切模式（含 deep）。

    模式严格只接受普通字符串 auto/concise/deep，其余输入固定拒绝且不回显。
    """
    if type(mode) is not str or mode not in ("auto", "concise", "deep"):
        _fail_selection("answer_mode_invalid")
    if type(has_images) is not bool:
        _fail_selection("image_flag_invalid")
    if has_images:
        if vision_state != "sufficient":
            _fail_selection("vision_analysis_insufficient")
    elif vision_state is not None:
        _fail_selection("vision_state_unexpected")
    if mode == "deep":
        # deep 直接 Agent：不分类、不计量，也不要求分类器依赖。
        return RouteSelection(
            mode="deep",
            path="agent",
            suggested_path=None,
            overrode_suggestion=False,
            reason_codes=("deep_direct_agent",),
            classification=None,
            records=(),
        )
    if type(context) is not RoleContextResult:
        _fail_selection("classifier_context_required")
    if context.role != "classifier":
        _fail_selection("classifier_context_mismatch")
    if source_request is not None and (
        type(source_request) is not RoleContextRequest
        or source_request.role != "classifier"
        or type(source_request.context) is not MainRuntimeContext
    ):
        _fail_selection("classifier_context_mismatch")
    if type(client) is not RunRoleModelClient:
        _fail_selection("classifier_client_required")

    result = await client.complete_structured(
        role="classifier",
        context=context,
        validator=classifier_decision_adapter.validate_json,
        purpose="work",
        json_requirement=_CLASSIFIER_JSON_REQUIREMENT,
    )
    decision = result.value
    if type(decision) is RouteDecision:
        selection = route_from_classification(mode=mode, decision=decision)
        return replace(selection, records=result.records)
    if type(decision) is ClarificationDecision:
        selection = ClarificationSelection(
            mode=mode,
            clarification=decision.clarification,
            reason_codes=("clarification_requested",),
            records=result.records,
        )
        _register_clarification_selection(
            selection,
            context=context,
            client=client,
            source_request=source_request,
        )
        return selection
    raise AssertionError("分类器校验器只应产生判别联合的两个分支")
