"""任务 8：分类器 Prompt/版本/schema 一致性测试（不含模型调用）。

只读固定规则文本、版本常量与程序生成的 JSON 要求；不读环境、不连数据库、
不调用模型。schema 与领域枚举的一致性以任务 1 判别联合为唯一来源核对。
"""

from __future__ import annotations

import ast
import importlib
import json
import re
from pathlib import Path
from typing import get_args

import pytest

from agent.dual_path.classifier import (
    ExecutionComplexity,
    ModelReasonCode,
    RiskFlag,
    TaskType,
    classifier_decision_adapter,
)
from agent.dual_path.classifier_prompt import (
    CLASSIFIER_PROMPT_VERSION,
    CLASSIFIER_SCHEMA_VERSION,
    CLASSIFIER_SYSTEM_PROMPT,
    MODEL_REASON_EXPLANATIONS,
    RISK_FLAG_EXPLANATIONS,
    build_classifier_json_requirement,
)
from agent.dual_path.model_config import CallVersionMetadata

_IDENTIFIER_PATTERN = re.compile(r"^[A-Za-z0-9._-]{1,128}$")


def _canonical_schema_json() -> str:
    schema = classifier_decision_adapter.json_schema()
    return json.dumps(schema, sort_keys=True, ensure_ascii=False, separators=(",", ":"))


def _enum_values_in(node: object) -> set[str]:
    """收集 schema 子树里出现的全部字符串 enum 值（字段枚举的唯一核对方式）。"""
    found: set[str] = set()

    def walk(current: object) -> None:
        if isinstance(current, dict):
            enum = current.get("enum")
            if isinstance(enum, list):
                found.update(value for value in enum if isinstance(value, str))
            for value in current.values():
                walk(value)
        elif isinstance(current, list):
            for value in current:
                walk(value)

    walk(node)
    return found


def test_version_constants_are_the_frozen_identifiers() -> None:
    assert CLASSIFIER_PROMPT_VERSION == "classifier-prompt.2"
    assert CLASSIFIER_SCHEMA_VERSION == "classifier-schema.1"
    for value in (CLASSIFIER_PROMPT_VERSION, CLASSIFIER_SCHEMA_VERSION):
        assert _IDENTIFIER_PATTERN.fullmatch(value)
    metadata = CallVersionMetadata(
        config_version="run-config.1",
        prompt_version=CLASSIFIER_PROMPT_VERSION,
        schema_version=CLASSIFIER_SCHEMA_VERSION,
    )
    assert metadata.prompt_version == "classifier-prompt.2"
    assert metadata.schema_version == "classifier-schema.1"


def test_prompt_module_imports_are_standard_library_only() -> None:
    module = importlib.import_module("agent.dual_path.classifier_prompt")
    source_path = Path(module.__file__)  # type: ignore[arg-type]
    tree = ast.parse(source_path.read_text(encoding="utf-8"))
    imported: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            imported.update(alias.name for alias in node.names)
        elif isinstance(node, ast.ImportFrom):
            imported.add(node.module or "")
    # 固定集合：不导入领域模块（无循环导入）、不导入 pydantic 或服务层。
    assert imported <= {"__future__", "json"}


def test_system_prompt_lists_every_fixed_enumeration_with_explanation() -> None:
    text = CLASSIFIER_SYSTEM_PROMPT
    for code, explanation in MODEL_REASON_EXPLANATIONS.items():
        assert code in text, code
        assert explanation in text, code
    for code, explanation in RISK_FLAG_EXPLANATIONS.items():
        assert code in text, code
        assert explanation in text, code
    for task_type in get_args(TaskType):
        assert task_type in text, task_type
    for complexity in get_args(ExecutionComplexity):
        assert complexity in text, complexity


def test_system_prompt_states_fixed_policy_and_boundary_rules() -> None:
    text = CLASSIFIER_SYSTEM_PROMPT
    # 二选一判别联合与 JSON 唯一输出。
    assert "只输出一个 JSON 对象" in text
    assert "不要输出 JSON 之外的任何文字" in text
    assert "route" in text and "clarification" in text
    # 安全简单条件与保守默认。
    assert "只有" in text and "全部安全条件成立" in text
    assert "保守选择 agent" in text
    assert "v=s/t 按已知路程与时间求速度，归为 formula_substitution" in text
    assert "再用共同约束联立求解，归为 modeling，建议 agent" in text
    # 理由/风险数量与唯一性口径。
    assert "1～4" in text and "不得重复" in text
    assert "最多 8 项" in text
    # 关键条件缺失/必要指代无法确定 → 只能澄清；不得用风险标记代替补问。
    assert "关键条件缺失" in text
    assert "必要指代无法确定" in text
    assert "只能输出 clarification" in text
    assert "不得用 route 加风险标记" in text
    assert "reference_ambiguity" in text
    # 理由与字段一致性规则（保守侧理由不得与全部安全字段同时出现）。
    assert "理由必须与字段一致" in text
    assert "requires_modeling" in text and "requires_derivation" in text
    # 禁止产出答案、证明步骤、工具调用与自由推理。
    assert "不要输出答案" in text
    assert "不要输出证明步骤" in text
    assert "不要调用工具" in text
    assert "不要输出推理过程" in text
    # 不是选路依据的因素。
    assert "题目长短" in text


def test_json_requirement_is_deterministic_and_single_source() -> None:
    canonical = _canonical_schema_json()
    first = build_classifier_json_requirement(schema_json=canonical)
    second = build_classifier_json_requirement(schema_json=canonical)
    assert first == second
    # 非规范化的同一 schema 输入必须生成逐字节一致的结果（程序侧规范化）。
    unordered = json.dumps(classifier_decision_adapter.json_schema(), indent=2)
    assert build_classifier_json_requirement(schema_json=unordered) == first
    # schema 文本原样嵌入：要求文本不是手写字段表。
    assert canonical in first
    for kind in ("route", "clarification"):
        assert f'"{kind}"' in first
    for field in (
        "task_type",
        "execution_complexity",
        "needs_exploration",
        "risk_flags",
        "suggested_path",
        "reason_codes",
        "clarification",
        "question",
        "missing_information",
    ):
        assert field in first, field
    for code in get_args(ModelReasonCode):
        assert code in first, code
    for code in get_args(RiskFlag):
        assert code in first, code


def test_json_requirement_rejects_invalid_inputs() -> None:
    with pytest.raises(TypeError):
        build_classifier_json_requirement(schema_json=123)  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        build_classifier_json_requirement(schema_json="不是 JSON")
    with pytest.raises(ValueError):
        build_classifier_json_requirement(schema_json='["不是对象"]')
    # 关键字专用签名：位置参数调用直接拒绝。
    with pytest.raises(TypeError):
        build_classifier_json_requirement("{}")  # type: ignore[misc]


def test_prompt_explanations_match_domain_enumerations_and_schema() -> None:
    assert set(MODEL_REASON_EXPLANATIONS) == set(get_args(ModelReasonCode))
    assert set(RISK_FLAG_EXPLANATIONS) == set(get_args(RiskFlag))
    schema = classifier_decision_adapter.json_schema()
    route_properties = schema["$defs"]["RouteDecision"]["properties"]
    assert _enum_values_in(route_properties["reason_codes"]) == set(
        get_args(ModelReasonCode)
    )
    assert _enum_values_in(route_properties["risk_flags"]) == set(get_args(RiskFlag))
    assert _enum_values_in(route_properties["task_type"]) == set(get_args(TaskType))
    assert _enum_values_in(route_properties["execution_complexity"]) == set(
        get_args(ExecutionComplexity)
    )
