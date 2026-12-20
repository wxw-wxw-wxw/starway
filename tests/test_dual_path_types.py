"""双路径重构任务 1：领域类型与决策契约的聚焦测试。

覆盖新模块 agent.dual_path 的类型别名、最小数据模型、单轮行动联合的合法/非法
组合、容量边界、严格类型行为、工具参数原始 JSON 树校验与模块边界；同时固定旧
CalculationTask 未被修改的兼容行为。本文件不触发任何真实模型、数据库或网络调用。
"""

import ast
import datetime
import json
from enum import Enum, IntEnum, StrEnum
from pathlib import Path
from typing import Any, get_args

import pytest
from pydantic import TypeAdapter, ValidationError

from agent.dual_path import (
    AnswerCandidate,
    AnswerMode,
    CalculationCheck,
    CheckerDecision,
    ClarificationRequest,
    ExecutionPath,
    ProgressRole,
    ProgressStage,
    RequestClarificationAction,
    SafeProgress,
    SolverDecision,
    SubmitCandidateAction,
    SubmitVerificationAction,
    ToolCallAction,
    ToolCallIntent,
    ToolName,
    VerificationDecisionKind,
    VerificationIssue,
    VerificationIssueCategory,
    VerificationResult,
    VerificationStrength,
    WorkingFact,
    WorkingUpdate,
    WorkingUpdateAction,
    checker_decision_adapter,
    solver_decision_adapter,
)
from agent.dual_path import types as dp_types
from agent.schemas import CalculationTask

# ---------------------------------------------------------------------------
# 别名适配器（只用于验证 Literal 值域，不参与业务）
# ---------------------------------------------------------------------------

_ANSWER_MODE_ADAPTER = TypeAdapter(AnswerMode)
_EXECUTION_PATH_ADAPTER = TypeAdapter(ExecutionPath)
_TOOL_NAME_ADAPTER = TypeAdapter(ToolName)
_STRENGTH_ADAPTER = TypeAdapter(VerificationStrength)
_ROLE_ADAPTER = TypeAdapter(ProgressRole)
_STAGE_ADAPTER = TypeAdapter(ProgressStage)
_DECISION_KIND_ADAPTER = TypeAdapter(VerificationDecisionKind)
_ISSUE_CATEGORY_ADAPTER = TypeAdapter(VerificationIssueCategory)

_EXPECTED_EXPORTS = {
    "AnswerCandidate",
    "AnswerMode",
    "CalculationCheck",
    "CheckerDecision",
    "ClarificationRequest",
    "ExecutionPath",
    "ProgressRole",
    "ProgressStage",
    "RequestClarificationAction",
    "SafeProgress",
    "SolverDecision",
    "SubmitCandidateAction",
    "SubmitVerificationAction",
    "ToolCallAction",
    "ToolCallIntent",
    "ToolName",
    "VerificationDecisionKind",
    "VerificationIssue",
    "VerificationIssueCategory",
    "VerificationResult",
    "VerificationStrength",
    "WorkingFact",
    "WorkingUpdate",
    "WorkingUpdateAction",
    "checker_decision_adapter",
    "solver_decision_adapter",
}

_PROGRESS_STAGE_DESCRIPTIONS = {
    "classifying": "正在判断问题类型",
    "retrieving": "正在检索资料",
    "observing_image": "正在观察图片",
    "calculating": "正在执行计算",
    "generating_candidate": "正在生成候选答案",
    "checking": "正在核查答案",
    "revising": "正在修正答案",
}

_FORBIDDEN_IDENTITY_FIELD_NAMES = {
    "user_id",
    "conversation_id",
    "run_id",
    "request_id",
    "session_id",
    "permission",
    "permissions",
}

# ---------------------------------------------------------------------------
# 载荷夹具
# ---------------------------------------------------------------------------


def _valid_candidate_payload() -> dict[str, Any]:
    return {
        "content": "对 x**2 求导得到 2*x。",
        "calculation_checks": [
            {
                "operation": "differentiate",
                "expression": "x**2",
                "variable": "x",
                "claimed_expression": "2*x",
            }
        ],
        "evidence_ids": ["mem-1024"],
    }


def _valid_solver_payloads() -> list[dict[str, Any]]:
    return [
        {
            "kind": "call_tool",
            "request": {
                "tool_name": "memory_search",
                "arguments": {"query": "微积分基本定理", "memory_id": "mem-1024"},
            },
        },
        {
            "kind": "update_state",
            "update": {"open_questions": ["第二步是否需要对 t 讨论符号"]},
        },
        {"kind": "submit_candidate", "candidate": _valid_candidate_payload()},
        {
            "kind": "request_clarification",
            "clarification": {
                "question": "请问你指的是哪本教材？",
                "missing_information": ["教材名称"],
            },
        },
    ]


def _valid_checker_verification_payload() -> dict[str, Any]:
    return {
        "kind": "submit_verification",
        "verification": {
            "decision": "revision_required",
            "strength": "deterministic",
            "issues": [
                {
                    "category": "units",
                    "description": "积分结果缺少单位，与题目要求不一致",
                    "evidence_ids": ["tool-3", "mem-1024"],
                }
            ],
        },
    }


def _nested_dicts(layers: int, leaf: Any = None) -> dict[str, Any]:
    """构造 layers 层纯 dict 容器；leaf 不为 None 时放在最内层（第 layers+1 层）。"""
    node: dict[str, Any] = {}
    root = node
    for _ in range(layers - 1):
        child: dict[str, Any] = {}
        node["k"] = child
        node = child
    if leaf is not None:
        node["leaf"] = leaf
    return root


def _mixed_containers(layers: int, leaf: Any) -> Any:
    """构造 layers 层 dict/list 交替容器，最外层固定为 dict（arguments 根）。"""
    node: Any = leaf
    for index in range(layers):
        outer_rank = layers - 1 - index
        node = {"k": node} if outer_rank % 2 == 0 else [node]
    return node


def _error_types(exc: ValidationError) -> set[str]:
    return {item["type"] for item in exc.errors()}


def _compact_json_bytes(value: Any) -> int:
    text = json.dumps(
        value, ensure_ascii=False, allow_nan=False, separators=(",", ":")
    )
    return len(text.encode("utf-8"))


def _args_with_ascii_padding(total_bytes: int) -> dict[str, Any]:
    value = {"q": "a" * (total_bytes - 8)}
    assert _compact_json_bytes(value) == total_bytes
    return value


# 三份合法 JSON 示例（与第一闸门报告冻结版本一致，均需可 json.loads）。
_VALID_EXAMPLE_JSONS = [
    '{"kind": "call_tool", "request": {"tool_name": "memory_search", '
    '"arguments": {"query": "微积分基本定理", "memory_id": "mem-1024"}}}',
    '{"kind": "submit_verification", "verification": {"decision": "revision_required", '
    '"strength": "deterministic", "issues": [{"category": "units", '
    '"description": "积分结果缺少单位，与题目要求不一致", '
    '"evidence_ids": ["tool-3", "mem-1024"]}]}}',
    '{"kind": "submit_candidate", "candidate": {"content": "对 x**2 求导得到 2*x。", '
    '"calculation_checks": [{"operation": "differentiate", "expression": "x**2", '
    '"variable": "x", "claimed_expression": "2*x"}], "evidence_ids": ["mem-1024"]}}',
]

# 三份非法 JSON 示例（完整可解析；断言命中真实校验错误而非语法错误）。
_DOUBLE_ACTION_JSON = """
{
  "kind": "call_tool",
  "request": {"tool_name": "calculate", "arguments": {"expression": "1+1"}},
  "candidate": {"content": "答案是 2。", "calculation_checks": [], "evidence_ids": []}
}
"""

_APPROVED_WITH_ISSUE_JSON = """
{
  "kind": "submit_verification",
  "verification": {
    "decision": "approved",
    "strength": "deterministic",
    "issues": [
      {"category": "logic", "description": "中间步骤跳步，结论依据不足", "evidence_ids": []}
    ]
  }
}
"""

_CLARIFICATION_WITH_ANSWER_JSON = """
{
  "kind": "request_clarification",
  "clarification": {
    "question": "请问你指的是哪本教材？",
    "missing_information": ["教材名称"],
    "content": "先按人教版回答"
  }
}
"""


# ---------------------------------------------------------------------------
# 组 1：模式与路径
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("value", ["auto", "concise", "deep"])
def test_answer_mode_accepts_controlled_values(value: str) -> None:
    assert _ANSWER_MODE_ADAPTER.validate_python(value) == value


@pytest.mark.parametrize("value", ["simple_workflow", "agent"])
def test_execution_path_accepts_controlled_values(value: str) -> None:
    assert _EXECUTION_PATH_ADAPTER.validate_python(value) == value


@pytest.mark.parametrize("value", ["fast", "main", "side", "legacy", "", "AUTO"])
def test_answer_mode_rejects_unknown_or_legacy_values(value: str) -> None:
    with pytest.raises(ValidationError):
        _ANSWER_MODE_ADAPTER.validate_python(value)


@pytest.mark.parametrize("value", ["legacy", "main", "side", "workflow", ""])
def test_execution_path_rejects_unknown_or_legacy_values(value: str) -> None:
    with pytest.raises(ValidationError):
        _EXECUTION_PATH_ADAPTER.validate_python(value)


def test_answer_mode_and_execution_path_are_independent_dimensions() -> None:
    """模式与路径是两个独立维度；main/side/legacy 不冒充新双路径取值。"""
    assert set(get_args(AnswerMode)) == {"auto", "concise", "deep"}
    assert set(get_args(ExecutionPath)) == {"simple_workflow", "agent"}
    assert not set(get_args(AnswerMode)) & {"main", "side", "legacy"}
    assert not set(get_args(ExecutionPath)) & {"main", "side", "legacy"}


# ---------------------------------------------------------------------------
# 组 2：解题动作（SolverDecision）
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "payload",
    _valid_solver_payloads(),
    ids=["call_tool", "update_state", "submit_candidate", "request_clarification"],
)
def test_solver_decision_accepts_four_variants(payload: dict[str, Any]) -> None:
    decision = solver_decision_adapter.validate_python(payload)
    assert decision.kind == payload["kind"]


@pytest.mark.parametrize(
    "example",
    _VALID_EXAMPLE_JSONS,
    ids=["call_tool", "submit_verification", "submit_candidate"],
)
def test_frozen_valid_json_examples_all_parse_and_validate(example: str) -> None:
    """第一闸门冻结的三份合法示例必须完整可解析并通过校验。"""
    payload = json.loads(example)
    adapter = (
        checker_decision_adapter
        if payload["kind"] == "submit_verification"
        else solver_decision_adapter
    )
    adapter.validate_python(payload)


@pytest.mark.parametrize(
    "kind", ["publish_answer", "continue_thinking", "call_tools", "CALL_TOOL", ""]
)
def test_solver_decision_rejects_unknown_or_forbidden_kinds(kind: str) -> None:
    with pytest.raises(ValidationError) as excinfo:
        solver_decision_adapter.validate_python({"kind": kind})
    assert "union_tag_invalid" in _error_types(excinfo.value)


@pytest.mark.parametrize(
    "payload",
    [
        {"kind": "submit_candidate"},
        {"kind": "update_state"},
        {"kind": "request_clarification"},
        {"kind": "call_tool"},
    ],
)
def test_solver_decision_rejects_missing_payload(payload: dict[str, Any]) -> None:
    with pytest.raises(ValidationError) as excinfo:
        solver_decision_adapter.validate_python(payload)
    assert "missing" in _error_types(excinfo.value)


def test_solver_decision_rejects_double_payload() -> None:
    """完整可解析的双行动载荷必须命中"多余字段"，不能因语法错误提前失败。"""
    payload = json.loads(_DOUBLE_ACTION_JSON)
    with pytest.raises(ValidationError) as excinfo:
        solver_decision_adapter.validate_python(payload)
    assert "extra_forbidden" in _error_types(excinfo.value)


def test_solver_decision_rejects_field_mismatch() -> None:
    payload = {
        "kind": "update_state",
        "candidate": _valid_candidate_payload(),
    }
    with pytest.raises(ValidationError) as excinfo:
        solver_decision_adapter.validate_python(payload)
    types_found = _error_types(excinfo.value)
    assert "missing" in types_found
    assert "extra_forbidden" in types_found


def test_solver_decision_rejects_batch_tool_array() -> None:
    batch = [_valid_solver_payloads()[0], _valid_solver_payloads()[0]]
    assert isinstance(json.loads(json.dumps(batch)), list)
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_python(batch)


def test_solver_decision_rejects_extra_action_field() -> None:
    payload = dict(_valid_solver_payloads()[1])
    payload["signature"] = "x"
    with pytest.raises(ValidationError) as excinfo:
        solver_decision_adapter.validate_python(payload)
    assert "extra_forbidden" in _error_types(excinfo.value)


# ---------------------------------------------------------------------------
# 组 3：核查动作（CheckerDecision）
# ---------------------------------------------------------------------------


def test_checker_decision_accepts_tool_request_independently() -> None:
    """核查者必须能请求只读工具，不能被设计为只回一个布尔值。"""
    payload = _valid_solver_payloads()[0]
    decision = checker_decision_adapter.validate_python(payload)
    assert decision.kind == "call_tool"


def test_checker_decision_accepts_submit_verification() -> None:
    payload = _valid_checker_verification_payload()
    decision = checker_decision_adapter.validate_python(payload)
    assert decision.verification.decision == "revision_required"


@pytest.mark.parametrize("variant_index", [2, 3])
def test_checker_decision_rejects_candidate_and_clarification(
    variant_index: int,
) -> None:
    """提交候选/请求补问不能冒充核查动作。"""
    payload = _valid_solver_payloads()[variant_index]
    with pytest.raises(ValidationError) as excinfo:
        checker_decision_adapter.validate_python(payload)
    assert "union_tag_invalid" in _error_types(excinfo.value)


def test_solver_decision_rejects_submit_verification() -> None:
    payload = _valid_checker_verification_payload()
    with pytest.raises(ValidationError) as excinfo:
        solver_decision_adapter.validate_python(payload)
    assert "union_tag_invalid" in _error_types(excinfo.value)


def test_simple_generation_reuses_candidate_and_clarification_variants() -> None:
    """简化生成复用候选/补问两个变体，不需专用别名。"""
    candidate_action = SubmitCandidateAction.model_validate(
        {"kind": "submit_candidate", "candidate": _valid_candidate_payload()}
    )
    clarification_action = RequestClarificationAction.model_validate(
        _valid_solver_payloads()[3]
    )
    assert candidate_action.kind == "submit_candidate"
    assert clarification_action.kind == "request_clarification"


# ---------------------------------------------------------------------------
# 组 4：工具意图（ToolCallIntent）
# ---------------------------------------------------------------------------


class _ArgIntEnum(IntEnum):
    ONE = 1


class _ArgStrEnum(StrEnum):
    ALPHA = "alpha"


class _ArgPlainEnum(Enum):
    ALPHA = "alpha"


def test_tool_name_exact_value_set() -> None:
    assert set(get_args(ToolName)) == {
        "calculate",
        "memory_search",
        "memory_detail",
        "observe_image",
        "course_search",
        "load_skill",
    }


@pytest.mark.parametrize(
    "tool_name",
    [
        "calculate",
        "memory_search",
        "memory_detail",
        "observe_image",
        "course_search",
        "load_skill",
    ],
)
def test_tool_intent_accepts_controlled_tool_names(tool_name: str) -> None:
    intent = ToolCallIntent(tool_name=tool_name, arguments={})
    assert intent.tool_name == tool_name


@pytest.mark.parametrize("tool_name", ["delete_everything", "legacy_tool", "", "CALCULATE"])
def test_tool_intent_rejects_unknown_tool_names(tool_name: str) -> None:
    with pytest.raises(ValidationError):
        ToolCallIntent(tool_name=tool_name, arguments={})


def test_tool_intent_requires_arguments_object() -> None:
    with pytest.raises(ValidationError) as excinfo:
        ToolCallIntent(tool_name="calculate")
    assert "missing" in _error_types(excinfo.value)


def test_tool_intent_allows_empty_arguments_object() -> None:
    assert ToolCallIntent(tool_name="load_skill", arguments={}).arguments == {}


def test_tool_intent_allows_resource_ids() -> None:
    intent = ToolCallIntent(
        tool_name="observe_image",
        arguments={"image_id": "img-77", "memory_id": "mem-1024"},
    )
    assert intent.arguments["image_id"] == "img-77"


@pytest.mark.parametrize(
    "key",
    [
        "user_id",
        "username",
        "conversation_id",
        "session_id",
        "run_id",
        "request_id",
        "account_id",
        "role",
        "permission",
        "permissions",
        "is_admin",
        "token",
        "access_token",
        "api_key",
        "secret",
        "password",
        "authorization",
        "signature",
        "url",
        "uri",
        "download_url",
        "image_url",
    ],
)
def test_tool_intent_rejects_identity_permission_and_download_keys(key: str) -> None:
    with pytest.raises(ValidationError, match="禁止身份、权限或下载地址字段"):
        ToolCallIntent(tool_name="calculate", arguments={key: "x"})


def test_tool_intent_rejects_nested_forbidden_keys() -> None:
    with pytest.raises(ValidationError, match="禁止身份、权限或下载地址字段"):
        ToolCallIntent(
            tool_name="memory_search",
            arguments={"filter": {"user_id": "u-1"}},
        )


@pytest.mark.parametrize(
    "value",
    [
        {1, 2},
        (1, 2),
        b"bytes",
        bytearray(b"ba"),
        object(),
        datetime.datetime(2026, 10, 6),
    ],
    ids=["set", "tuple", "bytes", "bytearray", "object", "datetime"],
)
def test_tool_intent_rejects_non_json_values(value: Any) -> None:
    with pytest.raises(ValidationError, match="只接受普通 JSON 数据"):
        ToolCallIntent(tool_name="calculate", arguments={"a": value})


def test_tool_intent_rejects_int_enum_value() -> None:
    """IntEnum 编码后往返相等仍会丢失类型，必须在原始树阶段拒绝。"""
    with pytest.raises(ValidationError, match="只接受普通 JSON 数据"):
        ToolCallIntent(tool_name="calculate", arguments={"a": _ArgIntEnum.ONE})


def test_tool_intent_rejects_str_enum_value() -> None:
    with pytest.raises(ValidationError, match="只接受普通 JSON 数据"):
        ToolCallIntent(tool_name="calculate", arguments={"a": _ArgStrEnum.ALPHA})


def test_tool_intent_rejects_plain_enum_value() -> None:
    with pytest.raises(ValidationError, match="只接受普通 JSON 数据"):
        ToolCallIntent(tool_name="calculate", arguments={"a": _ArgPlainEnum.ALPHA})


@pytest.mark.parametrize(
    "key",
    [1, _ArgIntEnum.ONE, _ArgStrEnum.ALPHA, _ArgPlainEnum.ALPHA, (1, 2)],
    ids=["int", "int-enum", "str-enum", "plain-enum", "tuple"],
)
def test_tool_intent_rejects_non_string_keys(key: Any) -> None:
    with pytest.raises(ValidationError, match="键必须是字符串"):
        ToolCallIntent(tool_name="calculate", arguments={key: "x"})


@pytest.mark.parametrize(
    "value",
    [float("nan"), float("inf"), float("-inf")],
    ids=["nan", "inf", "-inf"],
)
def test_tool_intent_rejects_non_finite_floats(value: float) -> None:
    with pytest.raises(ValidationError, match="非有限数值"):
        ToolCallIntent(tool_name="calculate", arguments={"a": value})


def test_tool_intent_rejects_non_object_arguments() -> None:
    with pytest.raises(ValidationError, match="必须是 JSON 对象"):
        ToolCallIntent(tool_name="calculate", arguments=[1, 2])


def test_tool_intent_accepts_plain_json_tree() -> None:
    intent = ToolCallIntent(
        tool_name="calculate",
        arguments={
            "query": "微积分",
            "memory_id": "mem-1",
            "options": [1, 2.5, True, None, {"nested": "值"}],
        },
    )
    assert intent.arguments["options"][-1] == {"nested": "值"}


def test_tool_intent_accepts_arguments_at_exact_byte_limit() -> None:
    value = _args_with_ascii_padding(8192)
    assert ToolCallIntent(tool_name="calculate", arguments=value).arguments == value


def test_tool_intent_rejects_arguments_over_byte_limit() -> None:
    value = _args_with_ascii_padding(8193)
    with pytest.raises(ValidationError, match="超过 8 KiB"):
        ToolCallIntent(tool_name="calculate", arguments=value)


def test_tool_intent_boundary_counts_utf8_bytes_not_characters() -> None:
    """字符数与 UTF-8 字节数分开：同一字符数的载荷在字节上限两侧表现不同。"""
    ascii_value = {"q": "a" * 3000}
    chinese_value = {"q": "字" * 3000}
    assert len(ascii_value["q"]) == len(chinese_value["q"]) == 3000
    assert _compact_json_bytes(ascii_value) < 8192
    assert _compact_json_bytes(chinese_value) > 8192
    ToolCallIntent(tool_name="calculate", arguments=ascii_value)
    with pytest.raises(ValidationError, match="超过 8 KiB"):
        ToolCallIntent(tool_name="calculate", arguments=chinese_value)


def test_tool_intent_accepts_multibyte_at_exact_byte_limit() -> None:
    value = {"q": "字" * 2728}
    assert _compact_json_bytes(value) == 8192
    ToolCallIntent(tool_name="calculate", arguments=value)


def test_tool_intent_rejects_multibyte_over_byte_limit() -> None:
    value = {"q": "字" * 2729}
    assert _compact_json_bytes(value) > 8192
    with pytest.raises(ValidationError, match="超过 8 KiB"):
        ToolCallIntent(tool_name="calculate", arguments=value)


@pytest.mark.parametrize("placement", ["key", "value"])
def test_tool_intent_rejects_lone_surrogate_as_stable_failure(
    placement: str,
) -> None:
    """孤立代理字符（键/值）：编码异常统一为固定中文消息，且不回显输入。"""
    surrogate = "\ud800"
    arguments: dict[str, Any] = (
        {surrogate: "值"} if placement == "key" else {"q": surrogate}
    )
    with pytest.raises(ValidationError) as excinfo:
        ToolCallIntent(tool_name="calculate", arguments=arguments)
    assert "工具参数无法编码为紧凑 JSON" in str(excinfo.value)
    assert _error_types(excinfo.value) == {"value_error"}
    assert surrogate not in str(excinfo.value)


def test_tool_intent_accepts_sixteen_container_layers() -> None:
    assert ToolCallIntent(
        tool_name="calculate", arguments=_nested_dicts(16)
    ).arguments


def test_tool_intent_accepts_scalar_leaf_inside_sixteen_layers() -> None:
    """深度只计算容器层数：第 16 层容器可包含普通值。"""
    ToolCallIntent(tool_name="calculate", arguments=_nested_dicts(16, leaf=1))


def test_tool_intent_rejects_seventeen_container_layers() -> None:
    with pytest.raises(ValidationError, match="嵌套超过 16 层"):
        ToolCallIntent(tool_name="calculate", arguments=_nested_dicts(17))


@pytest.mark.parametrize("layers", [1, 16])
def test_tool_intent_accepts_mixed_container_nesting(layers: int) -> None:
    ToolCallIntent(tool_name="calculate", arguments=_mixed_containers(layers, 1))


def test_tool_intent_rejects_seventeenth_mixed_container() -> None:
    with pytest.raises(ValidationError, match="嵌套超过 16 层"):
        ToolCallIntent(tool_name="calculate", arguments=_mixed_containers(17, 1))


def test_tool_intent_rejects_cyclic_dict() -> None:
    cyclic: dict[str, Any] = {}
    cyclic["self"] = cyclic
    with pytest.raises(ValidationError, match="循环引用"):
        ToolCallIntent(tool_name="calculate", arguments=cyclic)


def test_tool_intent_rejects_cyclic_list() -> None:
    cyclic: list[Any] = [1]
    cyclic.append(cyclic)
    with pytest.raises(ValidationError, match="循环引用"):
        ToolCallIntent(tool_name="calculate", arguments={"a": cyclic})


def test_tool_intent_allows_shared_sibling_objects() -> None:
    """兄弟节点共享同一子对象不是循环引用，应当允许。"""
    shared = {"a": 1}
    intent = ToolCallIntent(
        tool_name="calculate", arguments={"x": shared, "y": shared}
    )
    assert intent.arguments["x"] == {"a": 1}


def test_tool_intent_error_does_not_echo_raw_input() -> None:
    with pytest.raises(ValidationError) as excinfo:
        ToolCallIntent(tool_name="calculate", arguments={"a": ("SECRET-MARKER",)})
    assert "SECRET-MARKER" not in str(excinfo.value)
    dumped = json.dumps(
        excinfo.value.errors(include_input=False), ensure_ascii=False, default=str
    )
    assert "SECRET-MARKER" not in dumped


# ---------------------------------------------------------------------------
# 组 5：候选与数学（AnswerCandidate / CalculationCheck）
# ---------------------------------------------------------------------------


def test_concept_candidate_is_valid() -> None:
    candidate = AnswerCandidate(
        content="导数是函数在某点处的瞬时变化率。",
        evidence_ids=["mem-7"],
    )
    assert candidate.calculation_checks == []
    assert candidate.evidence_ids == ["mem-7"]


def test_candidate_with_typed_calculation_check_is_valid() -> None:
    candidate = AnswerCandidate.model_validate(_valid_candidate_payload())
    check = candidate.calculation_checks[0]
    assert isinstance(check, CalculationCheck)
    assert check.operation == "differentiate"
    assert check.claimed_expression == "2*x"


def test_candidate_rejects_empty_or_blank_content() -> None:
    with pytest.raises(ValidationError, match="文本不能为空或只包含空白字符"):
        AnswerCandidate(content="   \n\t ")
    with pytest.raises(ValidationError):
        AnswerCandidate(content="")


@pytest.mark.parametrize("bad_field", ["approved", "verified", "published"])
def test_candidate_has_no_approval_or_publish_fields(bad_field: str) -> None:
    with pytest.raises(ValidationError) as excinfo:
        AnswerCandidate.model_validate(
            {"content": "内容", "calculation_checks": [], "evidence_ids": [], bad_field: True}
        )
    assert "extra_forbidden" in _error_types(excinfo.value)


def test_candidate_content_rejects_bytes_before_any_coercion() -> None:
    """模型级 strict：直接构造的 bytes 不能被隐式转成字符串。"""
    with pytest.raises(ValidationError):
        AnswerCandidate(content=b"SECRET")


def test_nested_bytes_content_rejected_through_decision_adapter() -> None:
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_python(
            {
                "kind": "submit_candidate",
                "candidate": {"content": b"SECRET", "calculation_checks": [], "evidence_ids": []},
            }
        )


def test_nested_tuple_checks_rejected_through_decision_adapter() -> None:
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_python(
            {
                "kind": "submit_candidate",
                "candidate": {"content": "ok", "calculation_checks": (), "evidence_ids": []},
            }
        )


def test_nested_math_payload_bytes_expression_rejected() -> None:
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_python(
            {
                "kind": "submit_candidate",
                "candidate": {
                    "content": "ok",
                    "calculation_checks": [
                        {
                            "operation": "simplify",
                            "expression": b"SECRET",
                            "claimed_expression": "x+1",
                        }
                    ],
                    "evidence_ids": [],
                },
            }
        )


def test_calculation_check_rejects_unknown_nested_field() -> None:
    with pytest.raises(ValidationError) as excinfo:
        CalculationCheck(
            operation="simplify",
            expression="x+1",
            claimed_expression="x+1",
            extra_field=1,
        )
    assert "extra_forbidden" in _error_types(excinfo.value)


def test_calculation_check_requires_non_blank_claimed_expression() -> None:
    with pytest.raises(ValidationError, match="不能为空或只包含空白字符"):
        CalculationCheck(
            operation="simplify", expression="x+1", claimed_expression="  "
        )
    with pytest.raises(ValidationError):
        CalculationCheck(operation="simplify", expression="x+1")


@pytest.mark.parametrize(
    ("payload", "message"),
    [
        (
            {"operation": "definite_integral", "expression": "x**2", "variable": "x"},
            "定积分任务必须提供",
        ),
        (
            {"operation": "limit", "expression": "sin(x)/x", "variable": "x"},
            "极限任务必须提供",
        ),
        (
            {"operation": "differentiate", "expression": "x**2"},
            "任务必须提供 variable",
        ),
        (
            {"operation": "simplify", "expression": "   "},
            "数学表达式不能为空",
        ),
    ],
)
def test_calculation_check_inherits_math_required_fields(
    payload: dict[str, Any], message: str
) -> None:
    payload = dict(payload)
    payload["claimed_expression"] = "x"
    with pytest.raises(ValidationError, match=message):
        CalculationCheck.model_validate(payload)


def test_calculation_check_inherits_expression_normalization() -> None:
    check = CalculationCheck(
        operation="simplify", expression=" x+1 ", claimed_expression="x+1"
    )
    assert check.expression == "x+1"


def test_calculation_check_freezes_strict_configuration() -> None:
    config = CalculationCheck.model_config
    assert config.get("strict") is True
    assert config.get("extra") == "forbid"
    assert config.get("hide_input_in_errors") is True
    assert issubclass(CalculationCheck, CalculationTask)


def test_legacy_calculation_task_behavior_is_unchanged() -> None:
    """旧 CalculationTask 未被修改：宽松解码 bytes 并保持未知字段忽略行为。"""
    assert CalculationTask.model_config.get("strict") is None
    legacy = CalculationTask(
        operation="simplify", expression=b" x+1 ", unknown_field=1
    )
    assert legacy.expression == "x+1"


def test_same_payload_strict_in_new_entry_lax_in_legacy() -> None:
    legacy = CalculationTask(operation="simplify", expression=b"x+1")
    assert legacy.expression == "x+1"
    with pytest.raises(ValidationError):
        CalculationCheck(
            operation="simplify", expression=b"x+1", claimed_expression="x+1"
        )


# ---------------------------------------------------------------------------
# 组 6：通用补问（ClarificationRequest）
# ---------------------------------------------------------------------------


def test_clarification_request_is_valid() -> None:
    clarification = ClarificationRequest(
        question="请问你指的是哪本教材？",
        missing_information=["教材名称"],
    )
    assert clarification.missing_information == ["教材名称"]


def test_clarification_rejects_blank_question() -> None:
    with pytest.raises(ValidationError, match="不能为空或只包含空白字符"):
        ClarificationRequest(question="   ", missing_information=["教材名称"])


def test_clarification_rejects_empty_missing_information() -> None:
    with pytest.raises(ValidationError):
        ClarificationRequest(question="请问你指的是哪本教材？", missing_information=[])
    with pytest.raises(ValidationError, match="不能为空或只包含空白字符"):
        ClarificationRequest(question="请问你指的是哪本教材？", missing_information=["  "])


def test_clarification_rejects_candidate_content_and_success_markers() -> None:
    base = {"question": "请问你指的是哪本教材？", "missing_information": ["教材名称"]}
    for smuggled in ({"content": "先按人教版回答"}, {"approved": True}):
        with pytest.raises(ValidationError) as excinfo:
            ClarificationRequest.model_validate({**base, **smuggled})
        assert "extra_forbidden" in _error_types(excinfo.value)


def test_clarification_rejects_trusted_source_fields() -> None:
    base = {"question": "请问你指的是哪本教材？", "missing_information": ["教材名称"]}
    for field_name in ("user_id", "conversation_id", "run_id"):
        with pytest.raises(ValidationError) as excinfo:
            ClarificationRequest.model_validate({**base, field_name: "x"})
        assert "extra_forbidden" in _error_types(excinfo.value)


def test_clarification_with_answer_json_hits_unknown_field() -> None:
    """非法示例③：补问混答案必须是完整 JSON，且命中未知字段而不是语法错误。"""
    payload = json.loads(_CLARIFICATION_WITH_ANSWER_JSON)
    with pytest.raises(ValidationError) as excinfo:
        solver_decision_adapter.validate_python(payload)
    assert "extra_forbidden" in _error_types(excinfo.value)


# ---------------------------------------------------------------------------
# 组 7：工作更新（WorkingUpdate）
# ---------------------------------------------------------------------------


def test_working_update_with_facts_units_and_evidence() -> None:
    update = WorkingUpdate(
        facts=[
            WorkingFact(
                fact="重力加速度 g=9.8 m/s^2（按题目默认条件）",
                evidence_ids=["mem-3"],
            )
        ],
        method_adjustments=["改用能量守恒验证落体结论"],
    )
    assert update.facts[0].evidence_ids == ["mem-3"]


def test_working_update_rejects_all_empty() -> None:
    with pytest.raises(ValidationError, match="工作更新不能全部为空"):
        WorkingUpdate()
    with pytest.raises(ValidationError, match="工作更新不能全部为空"):
        WorkingUpdate.model_validate(
            {"facts": [], "open_questions": [], "method_adjustments": []}
        )


@pytest.mark.parametrize(
    "field_name", ["thought", "chain_of_thought", "full_trace", "plan"]
)
def test_working_update_rejects_reasoning_fields(field_name: str) -> None:
    with pytest.raises(ValidationError) as excinfo:
        WorkingUpdate.model_validate({field_name: "推理内容"})
    assert "extra_forbidden" in _error_types(excinfo.value)


def test_working_update_field_set_has_no_merge_machinery() -> None:
    assert set(WorkingUpdate.model_fields) == {
        "facts",
        "open_questions",
        "method_adjustments",
    }
    assert set(WorkingFact.model_fields) == {"fact", "evidence_ids"}


def test_update_state_action_all_empty_rejected_through_adapter() -> None:
    with pytest.raises(ValidationError, match="工作更新不能全部为空"):
        solver_decision_adapter.validate_python(
            {"kind": "update_state", "update": {}}
        )


# ---------------------------------------------------------------------------
# 组 8：核查组合（VerificationResult）
# ---------------------------------------------------------------------------


def test_verification_result_three_decisions_all_valid() -> None:
    approved = VerificationResult(decision="approved", strength="semantic")
    revision = VerificationResult(
        decision="revision_required",
        strength="deterministic",
        issues=[
            VerificationIssue(
                category="calculation",
                description="第三步的乘法结果应为 2*x",
                evidence_ids=["tool-3"],
            )
        ],
    )
    clarification = VerificationResult(
        decision="clarification_required",
        strength="structure",
        clarification=ClarificationRequest(
            question="题目中的单位是米还是厘米？",
            missing_information=["单位"],
        ),
    )
    assert approved.issues == [] and approved.clarification is None
    assert len(revision.issues) == 1
    assert clarification.clarification is not None


def test_approved_with_issues_rejected() -> None:
    with pytest.raises(ValidationError, match="批准决定不能携带具体问题"):
        VerificationResult(
            decision="approved",
            strength="deterministic",
            issues=[VerificationIssue(category="logic", description="存在跳步")],
        )


def test_approved_with_issue_json_hits_combination_rule() -> None:
    """非法示例②：完整可解析的"失败却批准"必须命中组合规则。"""
    payload = json.loads(_APPROVED_WITH_ISSUE_JSON)
    with pytest.raises(ValidationError, match="批准决定不能携带具体问题"):
        checker_decision_adapter.validate_python(payload)


def test_revision_required_without_issue_rejected() -> None:
    with pytest.raises(ValidationError, match="修正决定必须携带至少一个具体问题"):
        VerificationResult(decision="revision_required", strength="deterministic")


@pytest.mark.parametrize("decision", ["approved", "revision_required"])
def test_not_checked_cannot_approve_or_require_revision(decision: str) -> None:
    payload: dict[str, Any] = {
        "decision": decision,
        "strength": "not_checked",
        "issues": [],
    }
    if decision == "revision_required":
        payload["issues"] = [
            {"category": "logic", "description": "存在跳步", "evidence_ids": []}
        ]
    with pytest.raises(ValidationError, match="未检查不能给出"):
        VerificationResult.model_validate(payload)


def test_clarification_required_must_carry_clarification() -> None:
    with pytest.raises(ValidationError, match="缺少信息决定必须携带通用补问"):
        VerificationResult(decision="clarification_required", strength="structure")


def test_clarification_required_cannot_carry_issues() -> None:
    with pytest.raises(ValidationError, match="缺少信息决定不能携带具体问题"):
        VerificationResult(
            decision="clarification_required",
            strength="structure",
            issues=[VerificationIssue(category="relevance", description="答非所问")],
            clarification=ClarificationRequest(
                question="请补充题目条件", missing_information=["题目条件"]
            ),
        )


def test_approved_cannot_carry_clarification() -> None:
    with pytest.raises(ValidationError, match="批准决定不能携带补问"):
        VerificationResult(
            decision="approved",
            strength="deterministic",
            clarification=ClarificationRequest(
                question="请补充题目条件", missing_information=["题目条件"]
            ),
        )


@pytest.mark.parametrize(
    "category",
    ["calculation", "formula", "logic", "units", "domain", "reference", "relevance"],
)
def test_issue_category_controlled_values(category: str) -> None:
    assert _ISSUE_CATEGORY_ADAPTER.validate_python(category) == category


@pytest.mark.parametrize("category", ["citation", "final_answer", "other", ""])
def test_issue_category_rejects_uncontrolled_values(category: str) -> None:
    with pytest.raises(ValidationError):
        _ISSUE_CATEGORY_ADAPTER.validate_python(category)


def test_issue_requires_non_blank_description() -> None:
    with pytest.raises(ValidationError, match="不能为空或只包含空白字符"):
        VerificationIssue(category="logic", description="   ")


# ---------------------------------------------------------------------------
# 组 9：安全进度（SafeProgress）
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    ("stage", "expected"),
    sorted(_PROGRESS_STAGE_DESCRIPTIONS.items()),
)
def test_safe_progress_uses_fixed_chinese_descriptions(
    stage: str, expected: str
) -> None:
    progress = SafeProgress(sequence=1, role="solver", stage=stage)
    assert progress.description == expected
    assert progress.description in dp_types.PROGRESS_STAGE_DESCRIPTIONS.values()


def test_safe_progress_allows_repeated_stages() -> None:
    first = SafeProgress(sequence=1, role="checker", stage="checking")
    second = SafeProgress(sequence=2, role="checker", stage="checking")
    assert first.stage == second.stage


@pytest.mark.parametrize("sequence", [1, 2**63 - 1])
def test_safe_progress_accepts_positive_sequences(sequence: int) -> None:
    assert SafeProgress(sequence=sequence, role="system", stage="classifying").sequence == sequence


@pytest.mark.parametrize(
    "sequence",
    [0, -1, 2**63, True, 1.0, "1"],
    ids=["zero", "negative", "overflow", "bool", "float", "str"],
)
def test_safe_progress_rejects_invalid_sequences(sequence: Any) -> None:
    with pytest.raises(ValidationError):
        SafeProgress(sequence=sequence, role="system", stage="classifying")


@pytest.mark.parametrize(
    "extra",
    [
        {"description": "正在核查答案"},
        {"percent": 50},
        {"content": "答案正文"},
        {"tool_result": {"a": 1}},
        {"signature_url": "https://example.invalid/x"},
        {"raw_reasoning": "推理"},
    ],
    ids=["description", "percent", "content", "tool_result", "signature_url", "raw_reasoning"],
)
def test_safe_progress_rejects_free_text_and_uncontrolled_fields(
    extra: dict[str, Any],
) -> None:
    payload = {"sequence": 1, "role": "checker", "stage": "checking", **extra}
    with pytest.raises(ValidationError) as excinfo:
        SafeProgress.model_validate(payload)
    assert "extra_forbidden" in _error_types(excinfo.value)


@pytest.mark.parametrize("role", ["classifier", "simple_generator", "solver", "checker", "system"])
def test_progress_role_controlled_values(role: str) -> None:
    assert _ROLE_ADAPTER.validate_python(role) == role


# ---------------------------------------------------------------------------
# 组 10：容量与边界
# ---------------------------------------------------------------------------


def test_candidate_content_boundary_is_exact() -> None:
    at_limit = AnswerCandidate(content="字" * 100_000)
    assert len(at_limit.content) == 100_000
    with pytest.raises(ValidationError) as excinfo:
        AnswerCandidate(content="字" * 100_001)
    assert "string_too_long" in _error_types(excinfo.value)


def test_clarification_question_boundary_is_exact() -> None:
    question_at_limit = "问" * 2000
    ClarificationRequest(
        question=question_at_limit, missing_information=["教材名称"]
    )
    with pytest.raises(ValidationError) as excinfo:
        ClarificationRequest(
            question="问" * 2001, missing_information=["教材名称"]
        )
    assert "string_too_long" in _error_types(excinfo.value)


def test_claimed_expression_boundary_is_exact() -> None:
    CalculationCheck(
        operation="simplify",
        expression="x+1",
        claimed_expression="=" + "a" * 999,
    )
    with pytest.raises(ValidationError) as excinfo:
        CalculationCheck(
            operation="simplify",
            expression="x+1",
            claimed_expression="=" + "a" * 1000,
        )
    assert "string_too_long" in _error_types(excinfo.value)


def test_missing_information_item_boundary_is_exact() -> None:
    ClarificationRequest(
        question="请补充信息", missing_information=["缺" * 1000]
    )
    with pytest.raises(ValidationError) as excinfo:
        ClarificationRequest(
            question="请补充信息", missing_information=["缺" * 1001]
        )
    assert "string_too_long" in _error_types(excinfo.value)


def test_open_question_item_boundary_is_exact() -> None:
    WorkingUpdate(open_questions=["问" * 1000])
    with pytest.raises(ValidationError) as excinfo:
        WorkingUpdate(open_questions=["问" * 1001])
    assert "string_too_long" in _error_types(excinfo.value)


def test_text_items_preserve_original_strings() -> None:
    """只用去空白判空，不改写有效原文：换行、公式与单位原样保留。"""
    content = "推导：\n2*x m/s\n（适用条件：x>0）"
    candidate = AnswerCandidate(content=content)
    assert candidate.content == content
    question = "请问\n这里的单位是 m/s 还是 cm/s？"
    clarification = ClarificationRequest(
        question=question, missing_information=["单位说明"]
    )
    assert clarification.question == question
    fact_text = "速度 v=2*x m/s，方向沿 x 轴正向"
    update = WorkingUpdate(facts=[WorkingFact(fact=fact_text)])
    assert update.facts[0].fact == fact_text


def test_evidence_ids_boundary_is_exact() -> None:
    ids = [f"mem-{index}" for index in range(32)]
    candidate = AnswerCandidate(content="内容", evidence_ids=ids)
    assert candidate.evidence_ids == ids
    with pytest.raises(ValidationError) as excinfo:
        AnswerCandidate(content="内容", evidence_ids=[*ids, "mem-32"])
    assert "too_long" in _error_types(excinfo.value)


def test_evidence_ids_reject_duplicates() -> None:
    with pytest.raises(ValidationError, match="证据引用列表存在重复编号"):
        AnswerCandidate(content="内容", evidence_ids=["mem-1", "mem-1"])
    with pytest.raises(ValidationError, match="证据引用列表存在重复编号"):
        VerificationIssue(
            category="logic",
            description="存在跳步",
            evidence_ids=["tool-3", "tool-3"],
        )


def test_evidence_ids_keep_original_order() -> None:
    unordered = ["m-9", "m-1", "m-5"]
    candidate = AnswerCandidate(content="内容", evidence_ids=unordered)
    assert candidate.evidence_ids == unordered


@pytest.mark.parametrize("bad_id", ["", "e" * 65, "mem 1", "证据-1", "mem-1/2"])
def test_evidence_ids_reject_invalid_ids(bad_id: str) -> None:
    with pytest.raises(ValidationError):
        AnswerCandidate(content="内容", evidence_ids=[bad_id])


def test_evidence_id_at_exact_length_limit_is_valid() -> None:
    candidate = AnswerCandidate(content="内容", evidence_ids=["e" * 64])
    assert candidate.evidence_ids == ["e" * 64]


def test_calculation_checks_boundary_is_exact() -> None:
    check = {
        "operation": "simplify",
        "expression": "x+1",
        "claimed_expression": "x+1",
    }
    AnswerCandidate(content="内容", calculation_checks=[dict(check) for _ in range(16)])
    with pytest.raises(ValidationError) as excinfo:
        AnswerCandidate(
            content="内容", calculation_checks=[dict(check) for _ in range(17)]
        )
    assert "too_long" in _error_types(excinfo.value)


def test_missing_information_list_boundary_is_exact() -> None:
    ClarificationRequest(
        question="请补充信息",
        missing_information=[f"缺失项{index}" for index in range(8)],
    )
    with pytest.raises(ValidationError) as excinfo:
        ClarificationRequest(
            question="请补充信息",
            missing_information=[f"缺失项{index}" for index in range(9)],
        )
    assert "too_long" in _error_types(excinfo.value)


def test_open_questions_and_method_adjustments_boundaries_are_exact() -> None:
    WorkingUpdate(open_questions=[f"问题{index}" for index in range(8)])
    with pytest.raises(ValidationError) as excinfo:
        WorkingUpdate(open_questions=[f"问题{index}" for index in range(9)])
    assert "too_long" in _error_types(excinfo.value)
    WorkingUpdate(method_adjustments=[f"调整{index}" for index in range(8)])
    with pytest.raises(ValidationError) as excinfo:
        WorkingUpdate(method_adjustments=[f"调整{index}" for index in range(9)])
    assert "too_long" in _error_types(excinfo.value)


def test_working_facts_boundary_is_exact() -> None:
    WorkingUpdate(facts=[{"fact": f"事实{index}"} for index in range(16)])
    with pytest.raises(ValidationError) as excinfo:
        WorkingUpdate(facts=[{"fact": f"事实{index}"} for index in range(17)])
    assert "too_long" in _error_types(excinfo.value)


def test_verification_issues_boundary_is_exact() -> None:
    def issues(count: int) -> list[dict[str, Any]]:
        return [
            {"category": "logic", "description": f"问题{index}", "evidence_ids": []}
            for index in range(count)
        ]

    VerificationResult(
        decision="revision_required", strength="deterministic", issues=issues(16)
    )
    with pytest.raises(ValidationError) as excinfo:
        VerificationResult(
            decision="revision_required", strength="deterministic", issues=issues(17)
        )
    assert "too_long" in _error_types(excinfo.value)


@pytest.mark.parametrize(
    "payload",
    [
        {"question": "请补充信息", "missing_information": ["   "]},
        {"question": "请补充信息", "missing_information": ["\t\n"]},
    ],
)
def test_all_blank_items_are_rejected(payload: dict[str, Any]) -> None:
    with pytest.raises(ValidationError, match="不能为空或只包含空白字符"):
        ClarificationRequest.model_validate(payload)


# ---------------------------------------------------------------------------
# 组 11：默认值、往返与 Schema
# ---------------------------------------------------------------------------


def test_mutable_defaults_are_isolated_between_instances() -> None:
    first = AnswerCandidate(content="第一份")
    second = AnswerCandidate(content="第二份")
    first.calculation_checks.append(
        CalculationCheck(
            operation="simplify", expression="x", claimed_expression="x"
        )
    )
    first.evidence_ids.append("mem-1")
    assert second.calculation_checks == []
    assert second.evidence_ids == []
    update_first = WorkingUpdate(open_questions=["问题一"])
    update_second = WorkingUpdate(open_questions=["问题二"])
    update_first.open_questions.append("追加")
    assert update_second.open_questions == ["问题二"]


@pytest.mark.parametrize(
    "payload",
    _valid_solver_payloads(),
    ids=["call_tool", "update_state", "submit_candidate", "request_clarification"],
)
def test_solver_decision_json_round_trip(payload: dict[str, Any]) -> None:
    decision = solver_decision_adapter.validate_python(payload)
    again = solver_decision_adapter.validate_json(solver_decision_adapter.dump_json(decision))
    assert again == decision


def test_checker_decision_json_round_trip() -> None:
    payload = _valid_checker_verification_payload()
    decision = checker_decision_adapter.validate_python(payload)
    again = checker_decision_adapter.validate_json(checker_decision_adapter.dump_json(decision))
    assert again == decision


def test_solver_json_schema_has_complete_discriminator_mapping() -> None:
    schema = solver_decision_adapter.json_schema()
    mapping = schema.get("discriminator", {}).get("mapping", {})
    assert set(mapping) == {
        "call_tool",
        "update_state",
        "submit_candidate",
        "request_clarification",
    }
    assert "submit_verification" not in json.dumps(schema)


def test_checker_json_schema_has_complete_discriminator_mapping() -> None:
    schema = checker_decision_adapter.json_schema()
    mapping = schema.get("discriminator", {}).get("mapping", {})
    assert set(mapping) == {"call_tool", "update_state", "submit_verification"}
    assert "submit_candidate" not in json.dumps(schema)


def test_serialized_candidate_contains_only_defined_fields() -> None:
    candidate = AnswerCandidate.model_validate(_valid_candidate_payload())
    dumped_keys = set(json.loads(candidate.model_dump_json()))
    assert dumped_keys == {"content", "calculation_checks", "evidence_ids"}


def test_unknown_fields_are_not_silently_dropped() -> None:
    with pytest.raises(ValidationError) as excinfo:
        AnswerCandidate.model_validate(
            {"content": "内容", "calculation_checks": [], "evidence_ids": [], "extra": 1}
        )
    assert "extra_forbidden" in _error_types(excinfo.value)


def test_decision_models_expose_no_trusted_identity_fields() -> None:
    models = [
        CalculationCheck,
        AnswerCandidate,
        ClarificationRequest,
        ToolCallIntent,
        WorkingFact,
        WorkingUpdate,
        VerificationIssue,
        VerificationResult,
        SafeProgress,
        ToolCallAction,
        WorkingUpdateAction,
        SubmitCandidateAction,
        RequestClarificationAction,
        SubmitVerificationAction,
    ]
    for model in models:
        assert not _FORBIDDEN_IDENTITY_FIELD_NAMES & set(model.model_fields), model


def test_decision_union_payload_field_names_are_exact() -> None:
    assert set(ToolCallAction.model_fields) == {"kind", "request"}
    assert set(WorkingUpdateAction.model_fields) == {"kind", "update"}
    assert set(SubmitCandidateAction.model_fields) == {"kind", "candidate"}
    assert set(RequestClarificationAction.model_fields) == {"kind", "clarification"}
    assert set(SubmitVerificationAction.model_fields) == {"kind", "verification"}


# ---------------------------------------------------------------------------
# 组 12：模块边界与导出
# ---------------------------------------------------------------------------


def _imported_modules(path: Path) -> set[str]:
    tree = ast.parse(path.read_text(encoding="utf-8"))
    modules: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            modules.update(alias.name for alias in node.names)
        elif isinstance(node, ast.ImportFrom) and node.module:
            modules.add(node.module)
    return modules


def test_types_module_has_only_pure_type_dependencies() -> None:
    modules = _imported_modules(Path(dp_types.__file__))
    # Pydantic's bundled error class adds stable value-free combination codes;
    # keep the dependency guard exact (still no service, model client or IO).
    assert modules == {"json", "typing", "pydantic", "pydantic_core", "agent.schemas"}


def test_package_init_only_imports_its_types_module() -> None:
    modules = _imported_modules(Path(dp_types.__file__).with_name("__init__.py"))
    assert modules == {"agent.dual_path.types"}


def test_package_exports_exact_public_surface() -> None:
    import agent.dual_path as dual_path

    assert set(dual_path.__all__) == _EXPECTED_EXPORTS
    for name in _EXPECTED_EXPORTS:
        assert hasattr(dual_path, name)
    assert isinstance(solver_decision_adapter, TypeAdapter)
    assert isinstance(checker_decision_adapter, TypeAdapter)


# ---------------------------------------------------------------------------
# 错误脱敏口径
# ---------------------------------------------------------------------------


def test_error_redaction_contract() -> None:
    """错误展示不回显输入；结构化错误需显式 include_input=False（默认仍含 input）。"""
    with pytest.raises(ValidationError) as excinfo:
        AnswerCandidate(content=b"SECRET-MARKER")
    assert "SECRET-MARKER" not in str(excinfo.value)
    default_items = excinfo.value.errors()
    assert any("input" in item for item in default_items)
    redacted_items = excinfo.value.errors(include_input=False)
    assert all("input" not in item for item in redacted_items)
    dumped = json.dumps(redacted_items, ensure_ascii=False, default=str)
    assert "SECRET-MARKER" not in dumped
