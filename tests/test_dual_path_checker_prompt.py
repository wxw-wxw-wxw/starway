"""任务 11：核查角色 Prompt、schema 与版本常量测试（无模型、无工具、无 IO）。"""

from __future__ import annotations

import json

import pytest

from agent.dual_path.checker_prompt import (
    CHECKER_PROMPT_VERSION,
    CHECKER_SCHEMA_VERSION,
    CHECKER_SYSTEM_PROMPT,
    build_checker_json_requirement,
)
from agent.dual_path.types import checker_decision_adapter


def _canonical_schema() -> str:
    return json.dumps(
        checker_decision_adapter.json_schema(),
        sort_keys=True,
        ensure_ascii=False,
        separators=(",", ":"),
    )


def test_versions_and_prompt_are_frozen_constants() -> None:
    assert CHECKER_PROMPT_VERSION == "checker-prompt.7"
    assert CHECKER_SCHEMA_VERSION == "checker-schema.2"
    assert isinstance(CHECKER_SYSTEM_PROMPT, str)
    for action in ("call_tool", "update_state", "submit_verification"):
        assert action in CHECKER_SYSTEM_PROMPT
    # 核查角色不接受表达偏好：提示词里不出现按回答模式分叉的文案。
    for mode_word in ("concise", "deep", "表达偏好"):
        assert mode_word not in CHECKER_SYSTEM_PROMPT


def test_json_requirement_embeds_the_single_frozen_schema() -> None:
    from agent.calculation_contract import MATH_TOOL_CONTRACT

    requirement = build_checker_json_requirement(schema_json=_canonical_schema())
    assert _canonical_schema() in requirement
    # 只输出一个 JSON 对象、不要其它文字：固定收口句。
    assert "只输出一个符合上述结构的 JSON 对象" in requirement
    assert "不因任何外部参数改变" in requirement
    assert MATH_TOOL_CONTRACT in requirement


def test_json_requirement_normalizes_any_legal_object() -> None:
    reordered = json.dumps(
        json.loads(_canonical_schema()), ensure_ascii=False, indent=2
    )
    assert build_checker_json_requirement(schema_json=reordered) == (
        build_checker_json_requirement(schema_json=_canonical_schema())
    )


def test_json_requirement_rejects_non_object_and_non_string() -> None:
    with pytest.raises(TypeError):
        build_checker_json_requirement(schema_json=1)  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        build_checker_json_requirement(schema_json="[1,2,3]")
    with pytest.raises(ValueError):
        build_checker_json_requirement(schema_json="{not json}")


def test_schema_covers_exactly_three_checker_actions() -> None:
    schema = checker_decision_adapter.json_schema()
    text = json.dumps(schema, ensure_ascii=False)
    for kind in ("call_tool", "update_state", "submit_verification"):
        assert kind in text
    assert "submit_candidate" not in text
    assert "request_clarification" not in text
