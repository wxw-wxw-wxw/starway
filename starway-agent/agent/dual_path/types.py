"""双路径重构内部领域类型：类型别名、最小数据模型与单轮行动联合。

本模块只做结构校验，不执行计算、不调用工具、不读写数据库或文件；候选提交不等于
发布，核查自报不等于程序放行，工具名进入枚举不代表工具已可用。所有模型启用严格
类型、拒绝未知字段，并只在错误展示层隐藏输入回显（结构化错误需 include_input=False）。
"""

import json
from pydantic_core import PydanticCustomError
from typing import Annotated, Any, Literal, TypeAlias

from pydantic import (
    AfterValidator,
    BaseModel,
    ConfigDict,
    Field,
    TypeAdapter,
    field_validator,
    model_validator,
)

from agent.schemas import CalculationTask

# ---------------------------------------------------------------------------
# 容量与结构常量（内部防膨胀边界，不是 Token 预算）
# ---------------------------------------------------------------------------

MAX_CANDIDATE_CONTENT_LENGTH = 100_000
MAX_CLARIFICATION_QUESTION_LENGTH = 2_000
MAX_TEXT_ITEM_LENGTH = 1_000
MAX_CALCULATION_CHECKS = 16
MAX_EVIDENCE_IDS = 32
MAX_EVIDENCE_ID_LENGTH = 64
MAX_MISSING_INFORMATION_ITEMS = 8
MAX_OPEN_QUESTIONS = 8
MAX_METHOD_ADJUSTMENTS = 8
MAX_WORKING_FACTS = 16
MAX_VERIFICATION_ISSUES = 16
MAX_TOOL_ARGUMENTS_JSON_BYTES = 8 * 1024
MAX_TOOL_ARGUMENTS_DEPTH = 16
MAX_PROGRESS_SEQUENCE = 2**63 - 1

# ---------------------------------------------------------------------------
# 独立维度的类型别名
# ---------------------------------------------------------------------------

AnswerMode: TypeAlias = Literal["auto", "concise", "deep"]
ExecutionPath: TypeAlias = Literal["simple_workflow", "agent"]
ToolName: TypeAlias = Literal[
    "calculate",
    "memory_search",
    "memory_detail",
    "observe_image",
    "course_search",
    "load_skill",
]
VerificationStrength: TypeAlias = Literal[
    "not_checked", "structure", "deterministic", "semantic"
]
ProgressRole: TypeAlias = Literal[
    "classifier", "simple_generator", "solver", "checker", "system"
]
ProgressStage: TypeAlias = Literal[
    "classifying",
    "retrieving",
    "observing_image",
    "calculating",
    "generating_candidate",
    "checking",
    "revising",
]
VerificationDecisionKind: TypeAlias = Literal[
    "approved", "revision_required", "clarification_required"
]
VerificationIssueCategory: TypeAlias = Literal[
    "calculation", "formula", "logic", "units", "domain", "reference", "relevance"
]

# ---------------------------------------------------------------------------
# 文本与证据引用
# ---------------------------------------------------------------------------


def _require_non_blank_text(value: str) -> str:
    """只按去空白判空，原样返回：不改写有效文本的换行、公式与单位。"""
    if not value.strip():
        raise ValueError("文本不能为空或只包含空白字符")
    return value


CandidateContent = Annotated[
    str,
    Field(min_length=1, max_length=MAX_CANDIDATE_CONTENT_LENGTH),
    AfterValidator(_require_non_blank_text),
]
ClarificationQuestion = Annotated[
    str,
    Field(min_length=1, max_length=MAX_CLARIFICATION_QUESTION_LENGTH),
    AfterValidator(_require_non_blank_text),
]
TextItem = Annotated[
    str,
    Field(min_length=1, max_length=MAX_TEXT_ITEM_LENGTH),
    AfterValidator(_require_non_blank_text),
]
EvidenceId = Annotated[
    str,
    Field(
        min_length=1,
        max_length=MAX_EVIDENCE_ID_LENGTH,
        pattern=r"^[A-Za-z0-9._:-]+$",
    ),
]


def _require_unique_evidence_ids(value: list[str]) -> list[str]:
    """重复编号即校验失败；合法列表保持输入原顺序，不做去重或重排。"""
    if len(set(value)) != len(value):
        raise ValueError("证据引用列表存在重复编号")
    return value


EvidenceRefList = Annotated[
    list[EvidenceId],
    Field(max_length=MAX_EVIDENCE_IDS),
    AfterValidator(_require_unique_evidence_ids),
]

# ---------------------------------------------------------------------------
# 工具参数：原始 JSON 数据树校验
# ---------------------------------------------------------------------------

FORBIDDEN_TOOL_ARGUMENT_KEY_NAMES: frozenset[str] = frozenset(
    {
        "user_id",
        "username",
        "conversation_id",
        "session_id",
        "run_id",
        "request_id",
        "account_id",
        "role",
        "roles",
        "permission",
        "permissions",
        "is_admin",
        "admin",
        "token",
        "access_token",
        "refresh_token",
        "api_key",
        "secret",
        "password",
        "authorization",
        "signature",
    }
)


def _is_forbidden_tool_argument_key(key: str) -> bool:
    if key in FORBIDDEN_TOOL_ARGUMENT_KEY_NAMES:
        return True
    return key in {"url", "uri"} or key.endswith(("_url", "_uri"))


def _validate_tool_argument_node(
    value: Any, depth: int, path: frozenset[int]
) -> None:
    """遍历转换前的原始参数树；只有容器计入深度（根对象为第 1 层）。"""
    value_type = type(value)
    if value_type is dict or value_type is list:
        if depth > MAX_TOOL_ARGUMENTS_DEPTH:
            raise ValueError("工具参数嵌套超过 16 层")
        if id(value) in path:
            raise ValueError("工具参数存在循环引用")
        child_path = path | {id(value)}
        if value_type is dict:
            for key, item in value.items():
                if type(key) is not str:
                    raise ValueError("工具参数对象键必须是字符串")
                if _is_forbidden_tool_argument_key(key):
                    raise ValueError("工具参数禁止身份、权限或下载地址字段")
                _validate_tool_argument_node(item, depth + 1, child_path)
        else:
            for item in value:
                _validate_tool_argument_node(item, depth + 1, child_path)
        return
    if value is None or value_type is bool or value_type is str or value_type is int:
        return
    if value_type is float:
        if value != value or value in (float("inf"), float("-inf")):
            raise ValueError("工具参数包含非有限数值")
        return
    raise ValueError("工具参数只接受普通 JSON 数据（对象、数组与基本值）")


def _validate_tool_arguments(value: Any) -> Any:
    """在类型转换前校验原始参数对象，并做紧凑 UTF-8 字节上限度量。"""
    if type(value) is not dict:
        raise ValueError("工具参数必须是 JSON 对象")
    _validate_tool_argument_node(value, 1, frozenset())
    try:
        compact = json.dumps(
            value, ensure_ascii=False, allow_nan=False, separators=(",", ":")
        )
        payload = compact.encode("utf-8")
    except (TypeError, ValueError) as exc:
        # 含孤立代理字符等编码异常（UnicodeEncodeError 属 ValueError）统一为固定消息。
        raise ValueError("工具参数无法编码为紧凑 JSON") from exc
    if len(payload) > MAX_TOOL_ARGUMENTS_JSON_BYTES:
        raise ValueError("工具参数紧凑 JSON 超过 8 KiB")
    return value


# ---------------------------------------------------------------------------
# 基类与领域模型
# ---------------------------------------------------------------------------


class DualPathModel(BaseModel):
    """双路径内部领域模型基类：严格类型、拒绝未知字段、错误展示不回显输入。"""

    model_config = ConfigDict(
        strict=True, extra="forbid", hide_input_in_errors=True
    )


class CalculationCheck(CalculationTask, DualPathModel):
    """计算检查：沿用既有数学任务字段与规范化，只附加模型自述等式。"""

    claimed_expression: TextItem


class AnswerCandidate(DualPathModel):
    """未发布、未获准通过的答案候选；构造成功不代表核查通过。"""

    content: CandidateContent
    calculation_checks: list[CalculationCheck] = Field(
        default_factory=list, max_length=MAX_CALCULATION_CHECKS
    )
    evidence_ids: EvidenceRefList = Field(default_factory=list)


class ClarificationRequest(DualPathModel):
    """通用补问：只描述缺少什么信息，不是候选答案，也不是核查成功标记。"""

    question: ClarificationQuestion
    missing_information: list[TextItem] = Field(
        min_length=1, max_length=MAX_MISSING_INFORMATION_ITEMS
    )


class ToolCallIntent(DualPathModel):
    """模型提出的单个工具请求；结构校验不代表工具可用、已授权或资源归属通过。"""

    tool_name: ToolName
    arguments: dict[str, Any]

    @field_validator("arguments", mode="before")
    @classmethod
    def _check_arguments(cls, value: Any) -> Any:
        return _validate_tool_arguments(value)


class WorkingFact(DualPathModel):
    """工作状态中的单条业务事实及其证据引用。"""

    fact: TextItem
    evidence_ids: EvidenceRefList = Field(default_factory=list)


class WorkingUpdate(DualPathModel):
    """最小工作状态更新：必要事实、待解决问题与简短方法调整；不接受原始推理字段。"""

    facts: list[WorkingFact] = Field(
        default_factory=list, max_length=MAX_WORKING_FACTS
    )
    open_questions: list[TextItem] = Field(
        default_factory=list, max_length=MAX_OPEN_QUESTIONS
    )
    method_adjustments: list[TextItem] = Field(
        default_factory=list, max_length=MAX_METHOD_ADJUSTMENTS
    )

    @model_validator(mode="after")
    def _require_not_all_empty(self) -> "WorkingUpdate":
        if not (self.facts or self.open_questions or self.method_adjustments):
            raise ValueError("工作更新不能全部为空")
        return self


class VerificationIssue(DualPathModel):
    """核查发现的一个具体问题：受控类别、非空描述与证据引用。"""

    category: VerificationIssueCategory
    description: TextItem
    evidence_ids: EvidenceRefList = Field(default_factory=list)


class VerificationResult(DualPathModel):
    """核查者提交的检查结果；模型自报决定不等于程序已完成核查。"""

    decision: VerificationDecisionKind
    strength: VerificationStrength
    issues: list[VerificationIssue] = Field(
        default_factory=list, max_length=MAX_VERIFICATION_ISSUES
    )
    clarification: ClarificationRequest | None = None

    @model_validator(mode="after")
    def _validate_combination(self) -> "VerificationResult":
        if self.decision == "approved":
            if self.issues:
                raise PydanticCustomError("checker_approved_has_issues", "批准决定不能携带具体问题")
            if self.clarification is not None:
                raise PydanticCustomError("checker_approved_has_clarification", "批准决定不能携带补问")
            if self.strength == "not_checked":
                raise PydanticCustomError("checker_not_checked", "未检查不能给出批准决定")
        elif self.decision == "revision_required":
            if not self.issues:
                raise PydanticCustomError("checker_revision_missing_issues", "修正决定必须携带至少一个具体问题")
            if self.clarification is not None:
                raise PydanticCustomError("checker_revision_has_clarification", "修正决定不能携带补问")
            if self.strength == "not_checked":
                raise PydanticCustomError("checker_not_checked", "未检查不能给出修正决定")
        else:
            if self.clarification is None:
                raise PydanticCustomError("checker_clarification_missing", "缺少信息决定必须携带通用补问")
            if self.issues:
                raise PydanticCustomError("checker_clarification_has_issues", "缺少信息决定不能携带具体问题")
        return self


PROGRESS_STAGE_DESCRIPTIONS: dict[ProgressStage, str] = {
    "classifying": "正在判断问题类型",
    "retrieving": "正在检索资料",
    "observing_image": "正在观察图片",
    "calculating": "正在执行计算",
    "generating_candidate": "正在生成候选答案",
    "checking": "正在核查答案",
    "revising": "正在修正答案",
}


class SafeProgress(DualPathModel):
    """可安全外发的进度事件：编号与受控角色/阶段，描述来自固定映射。"""

    sequence: int = Field(ge=1, le=MAX_PROGRESS_SEQUENCE)
    role: ProgressRole
    stage: ProgressStage

    @property
    def description(self) -> str:
        """高层中文描述（固定映射）；不接受模型填写的自由文本或百分比。"""
        return PROGRESS_STAGE_DESCRIPTIONS[self.stage]


# ---------------------------------------------------------------------------
# 单轮行动：一选一判别联合
# ---------------------------------------------------------------------------


class ToolCallAction(DualPathModel):
    """行动：最多一个工具请求（call_tool）。"""

    kind: Literal["call_tool"]
    request: ToolCallIntent


class WorkingUpdateAction(DualPathModel):
    """行动：工作状态更新（update_state）。"""

    kind: Literal["update_state"]
    update: WorkingUpdate


class SubmitCandidateAction(DualPathModel):
    """行动：提交候选交核查（submit_candidate），不是发布最终答案。"""

    kind: Literal["submit_candidate"]
    candidate: AnswerCandidate


class RequestClarificationAction(DualPathModel):
    """行动：请求程序生成通用补问（request_clarification）。"""

    kind: Literal["request_clarification"]
    clarification: ClarificationRequest


class SubmitVerificationAction(DualPathModel):
    """行动：核查者提交核查结果（submit_verification）。"""

    kind: Literal["submit_verification"]
    verification: VerificationResult


SolverDecision: TypeAlias = Annotated[
    ToolCallAction
    | WorkingUpdateAction
    | SubmitCandidateAction
    | RequestClarificationAction,
    Field(discriminator="kind"),
]

CheckerDecision: TypeAlias = Annotated[
    ToolCallAction | WorkingUpdateAction | SubmitVerificationAction,
    Field(discriminator="kind"),
]

solver_decision_adapter = TypeAdapter(
    SolverDecision, config=ConfigDict(hide_input_in_errors=True)
)
checker_decision_adapter = TypeAdapter(
    CheckerDecision, config=ConfigDict(hide_input_in_errors=True)
)
