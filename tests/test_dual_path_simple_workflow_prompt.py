"""任务 9：简单工作流 Prompt/版本/schema 一致性测试（不含模型调用）。

只读固定规则文本、版本常量与程序生成的 JSON 要求；不读环境、不连数据库、
不调用模型。schema 与领域枚举的一致性以任务 9 判别联合为唯一来源核对。
"""

from __future__ import annotations

import ast
import importlib
import json
import re
from pathlib import Path
from typing import get_args

import pytest

from agent.dual_path.classifier import RiskFlag
from agent.dual_path.model_config import CallVersionMetadata
from agent.dual_path.simple_workflow import (
    ModelUpgradeReason,
    simple_generation_adapter,
)
from agent.dual_path.simple_workflow_prompt import (
    MODEL_UPGRADE_REASON_EXPLANATIONS,
    RISK_FLAG_EXPLANATIONS,
    SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES,
    SIMPLE_WORKFLOW_PROMPT_VERSION,
    SIMPLE_WORKFLOW_SCHEMA_VERSION,
    SIMPLE_WORKFLOW_SYSTEM_PROMPT,
    build_simple_workflow_json_requirement,
)

_IDENTIFIER_PATTERN = re.compile(r"^[A-Za-z0-9._-]{1,128}$")

# 旧规划/修订阶段的固定禁用词：简单路径 Prompt 不得出现任何一处。
_LEGACY_STAGE_MARKERS = ("Planner", "planner", "规划", "修订")


def _canonical_schema_json() -> str:
    schema = simple_generation_adapter.json_schema()
    return json.dumps(schema, sort_keys=True, ensure_ascii=False, separators=(",", ":"))


def _enum_values_in(node: object) -> set[str]:
    """收集 schema 子树里的固定字符串取值（enum 或判别联合分支的 const）。"""
    found: set[str] = set()

    def walk(current: object) -> None:
        if isinstance(current, dict):
            enum = current.get("enum")
            if isinstance(enum, list):
                found.update(value for value in enum if isinstance(value, str))
            const = current.get("const")
            if isinstance(const, str):
                found.add(const)
            for value in current.values():
                walk(value)
        elif isinstance(current, list):
            for value in current:
                walk(value)

    walk(node)
    return found


def test_version_constants_are_the_frozen_identifiers() -> None:
    # 表达偏好进入模型消息后正文变化：Prompt 版本如实递增，schema 未变。
    assert SIMPLE_WORKFLOW_PROMPT_VERSION == "simple-workflow-prompt.3"
    assert SIMPLE_WORKFLOW_SCHEMA_VERSION == "simple-workflow-schema.2"
    for value in (SIMPLE_WORKFLOW_PROMPT_VERSION, SIMPLE_WORKFLOW_SCHEMA_VERSION):
        assert _IDENTIFIER_PATTERN.fullmatch(value)
    metadata = CallVersionMetadata(
        config_version="run-config.1",
        prompt_version=SIMPLE_WORKFLOW_PROMPT_VERSION,
        schema_version=SIMPLE_WORKFLOW_SCHEMA_VERSION,
    )
    assert metadata.prompt_version == "simple-workflow-prompt.3"
    assert metadata.schema_version == "simple-workflow-schema.2"


def test_prompt_module_imports_are_standard_library_only() -> None:
    module = importlib.import_module("agent.dual_path.simple_workflow_prompt")
    source_path = Path(module.__file__)  # type: ignore[arg-type]
    tree = ast.parse(source_path.read_text(encoding="utf-8"))
    imported: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            imported.update(alias.name for alias in node.names)
        elif isinstance(node, ast.ImportFrom):
            imported.add(node.module or "")
    # 固定集合：不导入领域模块（无循环导入）、不导入 pydantic 或服务层。
    assert imported <= {"__future__", "json", "agent.calculation_contract"}


def test_system_prompt_lists_every_fixed_enumeration_with_explanation() -> None:
    text = SIMPLE_WORKFLOW_SYSTEM_PROMPT
    for code, explanation in RISK_FLAG_EXPLANATIONS.items():
        assert code in text, code
        assert explanation in text, code
    for code, explanation in MODEL_UPGRADE_REASON_EXPLANATIONS.items():
        assert code in text, code
        assert explanation in text, code
    for kind in ("candidate", "clarification", "upgrade"):
        assert kind in text, kind


def test_system_prompt_states_fixed_policy_and_boundary_rules() -> None:
    text = SIMPLE_WORKFLOW_SYSTEM_PROMPT
    # 唯一输出形式与三选一判别联合。
    assert "只输出一个 JSON 对象" in text
    assert "不要输出 JSON 之外的任何文字" in text
    assert "三选一判别联合" in text
    for kind in ("candidate", "clarification", "upgrade"):
        assert f'"{kind}"' in text, kind
    # 升级原因只允许两个封闭码，不确定时保守升级。
    assert "exploration_required" in text
    assert "outside_simple_coverage" in text
    # 风险标记数量与唯一性口径。
    assert "最多 8 项" in text
    assert "不得重复" in text
    # 数值核对边界：只证明所列等式，不写"数值通过即语义通过"。
    assert "数值通过即语义通过" not in text
    assert "不代表整题语义" in text
    # 澄清边界。
    assert "关键条件缺失" in text
    assert "只能输出 clarification" in text
    # 禁止事项：不调用工具、不输出推理过程、不伪造程序侧字段。
    assert "不要调用工具" in text
    assert "不要输出推理过程" in text
    assert "不得编造编号" in text


def test_system_prompt_contains_no_legacy_planning_or_revision_stage() -> None:
    text = SIMPLE_WORKFLOW_SYSTEM_PROMPT
    for marker in _LEGACY_STAGE_MARKERS:
        assert marker not in text, marker


def test_json_requirement_is_deterministic_and_single_source() -> None:
    from agent.calculation_contract import MATH_TOOL_CONTRACT

    canonical = _canonical_schema_json()
    first = build_simple_workflow_json_requirement(schema_json=canonical, mode="concise")
    second = build_simple_workflow_json_requirement(schema_json=canonical, mode="concise")
    assert first == second
    # 非规范化的同一 schema 输入必须生成逐字节一致的结果（程序侧规范化）。
    unordered = json.dumps(simple_generation_adapter.json_schema(), indent=2)
    assert (
        build_simple_workflow_json_requirement(schema_json=unordered, mode="concise")
        == first
    )
    # schema 文本原样嵌入：要求文本不是手写字段表。
    assert canonical in first
    assert MATH_TOOL_CONTRACT in first
    for kind in ("candidate", "clarification", "upgrade"):
        assert f'"{kind}"' in first
    for field in (
        "content",
        "calculation_checks",
        "evidence_ids",
        "risk_flags",
        "clarification",
        "missing_information",
        "reason",
        "claimed_expression",
    ):
        assert field in first, field
    for code in get_args(RiskFlag):
        assert code in first, code
    for code in get_args(ModelUpgradeReason):
        assert code in first, code


def test_mode_expression_rules_are_fixed_program_text_and_reach_the_requirement() -> None:
    # 表达偏好表：键集合与允许的回答模式一致，文案非空且彼此不同。
    assert set(SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES) == {"auto", "concise"}
    rules = list(SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES.values())
    assert all(type(rule) is str and rule.strip() for rule in rules)
    assert len(set(rules)) == len(rules)
    canonical = _canonical_schema_json()
    built: dict[str, str] = {}
    for mode, rule in SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES.items():
        text = build_simple_workflow_json_requirement(schema_json=canonical, mode=mode)
        built[mode] = text
        assert rule in text, mode
        # 同一模式只带自己的固定文案，不混入另一模式的文案。
        for other_mode, other_rule in SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES.items():
            if other_mode != mode:
                assert other_rule not in text, (mode, other_mode)
        # 要求文本声明表达偏好不改变判定门槛、风险标记与升级规则。
        assert "不改变检查门槛、风险标记与升级规则" in text
        # schema 正文仍然原样、逐字节不变。
        assert canonical in text
    assert built["auto"] != built["concise"]
    # 两个模式的差异只在表达偏好：去掉偏好段后文本完全一致。
    head = built["auto"].split("【本次表达偏好】")[0]
    assert built["concise"].split("【本次表达偏好】")[0] == head


def test_json_requirement_rejects_invalid_inputs() -> None:
    with pytest.raises(TypeError):
        build_simple_workflow_json_requirement(  # type: ignore[arg-type]
            schema_json=123, mode="concise"
        )
    with pytest.raises(ValueError):
        build_simple_workflow_json_requirement(schema_json="不是 JSON", mode="concise")
    with pytest.raises(ValueError):
        build_simple_workflow_json_requirement(schema_json='["不是对象"]', mode="concise")
    # 关键字专用签名：位置参数调用直接拒绝。
    with pytest.raises(TypeError):
        build_simple_workflow_json_requirement("{}")  # type: ignore[misc]
    # 模式缺失同样拒绝：没有任何调用点能不携带表达偏好。
    with pytest.raises(TypeError):
        build_simple_workflow_json_requirement(schema_json="{}")  # type: ignore[call-arg]
    # 非法模式一律拒绝，不静默取默认文案。
    for bad_mode in ("deep", "x", "", 1, None, True):
        with pytest.raises(ValueError):
            build_simple_workflow_json_requirement(
                schema_json=_canonical_schema_json(), mode=bad_mode  # type: ignore[arg-type]
            )


def test_prompt_explanations_match_domain_enumerations_and_schema() -> None:
    assert set(RISK_FLAG_EXPLANATIONS) == set(get_args(RiskFlag))
    assert set(MODEL_UPGRADE_REASON_EXPLANATIONS) == set(get_args(ModelUpgradeReason))
    schema = simple_generation_adapter.json_schema()
    enum_values = _enum_values_in(schema)
    assert set(get_args(RiskFlag)) <= enum_values
    assert set(get_args(ModelUpgradeReason)) <= enum_values
    assert {"candidate", "clarification", "upgrade"} <= enum_values
