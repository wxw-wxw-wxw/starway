"""任务 7：分角色配置、代码侧能力记录、启用校验与快照冻结测试。

只用本机假运行时配置对象与环境映射；不读环境文件、不建真实客户端、不发请求。
"""
from __future__ import annotations

from dataclasses import FrozenInstanceError, replace
from types import MappingProxyType

import pytest

from agent.dual_path import model_config
from agent.dual_path.model_config import (
    CallVersionMetadata,
    DualPathModelSettings,
    ModelConfigError,
    ModelModeCapability,
    RoleModelSettings,
    RunModelConfigSnapshot,
    frozen_capability,
)

_FIXED_MODEL = "deepseek-flash"
_VERSIONS = CallVersionMetadata(
    config_version="cfg-test.1",
    prompt_version="prompt-test.1",
    schema_version="schema-test.1",
)
_TEXT_ROLE_TOKENS = ("CLASSIFIER", "SIMPLE_GENERATOR", "SOLVER", "CHECKER")


class _MemorySettings:
    """仿 AgentRuntimeMemorySettings 的主线预算属性（只读替身）。"""

    main_context_window_tokens = 1_048_576
    main_context_soft_limit_tokens = 100_000
    main_context_hard_limit_tokens = 120_000
    main_output_reserve_tokens = 6_000
    main_recent_turn_limit = 8
    main_recent_history_soft_limit_tokens = 4_000
    main_recent_history_hard_limit_tokens = 6_000


class _RuntimeSettings:
    """仿核心运行配置的型号与超时属性（只读替身）。"""

    main_model = _FIXED_MODEL
    model_timeout_seconds = 30.0
    vision_model = _FIXED_MODEL
    vision_model_timeout_seconds = 30.0


def _enabled_environment(**overrides: str) -> dict[str, str]:
    environment: dict[str, str] = {"AGENT_DUAL_PATH_ENABLED": "true"}
    for token in _TEXT_ROLE_TOKENS:
        environment[f"AGENT_DUAL_PATH_{token}_MODEL"] = _FIXED_MODEL
        environment[f"AGENT_DUAL_PATH_{token}_THINKING_ENABLED"] = "false"
        environment[f"AGENT_DUAL_PATH_{token}_OUTPUT_LIMIT_TOKENS"] = "4000"
        environment[f"AGENT_DUAL_PATH_{token}_OUTPUT_LIMIT_PARAMETER"] = "max_tokens"
    environment["AGENT_DUAL_PATH_VISION_MODEL"] = _FIXED_MODEL
    environment["AGENT_DUAL_PATH_VISION_OUTPUT_LIMIT_TOKENS"] = "4000"
    environment["AGENT_DUAL_PATH_VISION_OUTPUT_LIMIT_PARAMETER"] = "max_tokens"
    environment.update(overrides)
    return environment


def _resolve(
    environment: dict[str, str], versions: object = _VERSIONS
) -> DualPathModelSettings:
    return DualPathModelSettings.from_environment(
        environment=environment,
        runtime_settings=_RuntimeSettings(),
        runtime_memory_settings=_MemorySettings(),
        versions=versions,
    )


def _thinking_capability(
    *, bounds: bool, max_reasoning_tokens: int | None = None
) -> ModelModeCapability:
    """测试注入的思考模式能力记录：只验证语义已知时的装配路径。"""
    return ModelModeCapability(
        model=_FIXED_MODEL,
        mode="chat_thinking",
        context_window_tokens=1_048_576,
        max_output_tokens=393_216,
        supported_output_limit_parameters=frozenset({"max_tokens"}),
        output_limit_bounds_reasoning=bounds,
        max_reasoning_tokens=max_reasoning_tokens,
        usage_reasoning_included_in_output=True,
        temperature_effective=False,
        provenance=("测试注入：仅验证装配路径，不代表生产能力记录",),
    )


def _drop_thinking_keys(environment: dict[str, str]) -> dict[str, str]:
    for token in _TEXT_ROLE_TOKENS:
        environment.pop(f"AGENT_DUAL_PATH_{token}_THINKING_ENABLED")
    return environment


def test_disabled_default_creates_nothing_and_needs_no_other_configuration():
    config = DualPathModelSettings.from_environment(
        environment={},
        runtime_settings=None,
        runtime_memory_settings=None,
    )
    assert config.enabled is False
    assert dict(config.roles) == {}
    assert dict(config.policies) == {}
    snapshot = config.freeze()
    assert isinstance(snapshot, RunModelConfigSnapshot)
    assert snapshot.enabled is False
    with pytest.raises(ModelConfigError) as excinfo:
        snapshot.settings_for("solver")
    assert excinfo.value.code == "role_not_configured"


def test_disabled_flag_and_unrelated_keys_never_require_credentials():
    environment = {
        "AGENT_DUAL_PATH_ENABLED": "false",
        "OPENAI_API_KEY": "not-read-by-this-module",
        "DASHSCOPE_API_KEY": "not-read-either",
        "AGENT_DUAL_PATH_SOLVER_BOGUS": "ignored-while-disabled",
    }
    config = DualPathModelSettings.from_environment(
        environment=environment,
        runtime_settings=None,
        runtime_memory_settings=None,
    )
    assert config.enabled is False
    assert dict(config.roles) == {}


def test_enabled_builds_five_roles_with_same_model_and_independent_overrides():
    config = _resolve(
        _enabled_environment(
            AGENT_DUAL_PATH_SOLVER_TIMEOUT_SECONDS="12.5",
            AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_TOKENS="8000",
            AGENT_DUAL_PATH_SOLVER_OUTPUT_RESERVE_TOKENS="8000",
            AGENT_DUAL_PATH_CHECKER_OUTPUT_LIMIT_TOKENS="3000",
            AGENT_DUAL_PATH_VISION_TIMEOUT_SECONDS="7.0",
        )
    )
    assert config.enabled is True
    assert set(config.roles) == {
        "classifier",
        "simple_generator",
        "solver",
        "checker",
        "vision",
    }
    assert {settings.model for settings in config.roles.values()} == {_FIXED_MODEL}
    solver = config.roles["solver"]
    classifier = config.roles["classifier"]
    checker = config.roles["checker"]
    vision = config.roles["vision"]
    assert solver.timeout_seconds == 12.5
    assert classifier.timeout_seconds == 30.0
    assert vision.timeout_seconds == 7.0
    assert solver.output_limit_tokens == 8000
    assert classifier.output_limit_tokens == 4000
    assert checker.output_limit_tokens == 3000
    assert solver.output_limit_parameter == "max_tokens"
    assert solver.mode == "chat"
    assert solver.thinking_enabled is False
    assert solver.reasoning_effort is None
    assert solver.response_format_json is True
    assert vision.mode == "chat"
    assert vision.thinking_enabled is False
    assert vision.response_format_json is True
    assert vision.output_reserve_tokens == 4000
    assert config.policies["solver"] is not config.policies["classifier"]
    assert config.policies["solver"].output_reserve_tokens == 8000
    assert config.policies["classifier"].output_reserve_tokens == 6000


def test_response_format_json_can_be_disabled_per_role():
    config = _resolve(
        _enabled_environment(
            AGENT_DUAL_PATH_SOLVER_RESPONSE_FORMAT_JSON_OBJECT="false",
        )
    )
    assert config.roles["solver"].response_format_json is False
    assert config.roles["classifier"].response_format_json is True


def test_snapshot_is_deeply_frozen_and_next_run_rebuilds():
    first = _resolve(
        _enabled_environment(AGENT_DUAL_PATH_SOLVER_TIMEOUT_SECONDS="12.5")
    ).freeze()
    second = _resolve(
        _enabled_environment(AGENT_DUAL_PATH_SOLVER_TIMEOUT_SECONDS="20.0")
    ).freeze()
    assert first.settings_for("solver").timeout_seconds == 12.5
    assert second.settings_for("solver").timeout_seconds == 20.0
    with pytest.raises(TypeError):
        first.roles["solver"] = second.settings_for("solver")
    with pytest.raises(AttributeError):
        first.settings_for("solver").output_limit_tokens = 1


def test_shipped_capability_records_document_thinking_output_boundary():
    chat = frozen_capability(_FIXED_MODEL, "chat")
    thinking = frozen_capability(_FIXED_MODEL, "chat_thinking")
    assert chat is not None and thinking is not None
    assert chat.output_limit_bounds_reasoning is True
    assert chat.temperature_effective is True
    assert thinking.output_limit_bounds_reasoning is True
    assert any("2026-10-19" in source and "create-chat-completion" in source for source in thinking.provenance)
    assert thinking.temperature_effective is False
    assert chat.usage_reasoning_included_in_output is None
    assert frozen_capability("no-such-model", "chat") is None


def test_thinking_default_stays_on_when_documented_boundary_is_known():
    environment = _drop_thinking_keys(_enabled_environment())
    resolved = _resolve(environment)
    assert all(resolved.roles[role].thinking_enabled for role in model_config.TEXT_ROLES)
    assert resolved.roles["solver"].allowed_generation_total == 4000


def test_unknown_thinking_boundary_still_refuses_without_fallback(monkeypatch):
    capability = frozen_capability(_FIXED_MODEL, "chat_thinking")
    monkeypatch.setitem(model_config._FROZEN_CAPABILITIES, (_FIXED_MODEL, "chat_thinking"), replace(capability, output_limit_bounds_reasoning=None))
    with pytest.raises(ModelConfigError) as excinfo:
        _resolve(_drop_thinking_keys(_enabled_environment()))
    assert excinfo.value.code == "output_limit_semantics_unknown"


def test_solver_and_checker_keep_thinking_instead_of_silent_downgrade():
    environment = _enabled_environment()
    environment.pop("AGENT_DUAL_PATH_SOLVER_THINKING_ENABLED")
    environment.pop("AGENT_DUAL_PATH_CHECKER_THINKING_ENABLED")
    resolved = _resolve(environment)
    assert resolved.roles["solver"].thinking_enabled is True
    assert resolved.roles["checker"].thinking_enabled is True


def test_thinking_role_builds_when_capability_semantics_are_known(monkeypatch):
    monkeypatch.setitem(
        model_config._FROZEN_CAPABILITIES,
        (_FIXED_MODEL, "chat_thinking"),
        _thinking_capability(bounds=False, max_reasoning_tokens=1000),
    )
    environment = _drop_thinking_keys(_enabled_environment())
    for token in _TEXT_ROLE_TOKENS:
        environment[f"AGENT_DUAL_PATH_{token}_OUTPUT_RESERVE_TOKENS"] = "5000"
    config = _resolve(environment)
    solver = config.roles["solver"]
    assert solver.mode == "chat_thinking"
    assert solver.thinking_enabled is True
    assert solver.reasoning_effort == "high"
    assert solver.allowed_generation_total == 4000 + 1000
    assert config.roles["checker"].mode == "chat_thinking"


def test_output_reserve_below_allowed_generation_total_is_refused(monkeypatch):
    monkeypatch.setitem(
        model_config._FROZEN_CAPABILITIES,
        (_FIXED_MODEL, "chat_thinking"),
        _thinking_capability(bounds=False, max_reasoning_tokens=1000),
    )
    environment = _drop_thinking_keys(_enabled_environment())
    for token in _TEXT_ROLE_TOKENS:
        environment[f"AGENT_DUAL_PATH_{token}_OUTPUT_RESERVE_TOKENS"] = "5000"
    environment["AGENT_DUAL_PATH_SOLVER_OUTPUT_RESERVE_TOKENS"] = "4999"
    with pytest.raises(ModelConfigError) as excinfo:
        _resolve(environment)
    assert excinfo.value.code == "output_reserve_below_allowed_total"


def test_unbounded_reasoning_without_finite_bound_is_refused(monkeypatch):
    monkeypatch.setitem(
        model_config._FROZEN_CAPABILITIES,
        (_FIXED_MODEL, "chat_thinking"),
        _thinking_capability(bounds=False, max_reasoning_tokens=None),
    )
    environment = _drop_thinking_keys(_enabled_environment())
    with pytest.raises(ModelConfigError) as excinfo:
        _resolve(environment)
    assert excinfo.value.code == "reasoning_bound_missing"


def test_temperature_refused_when_ineffective_and_accepted_in_chat_mode(monkeypatch):
    monkeypatch.setitem(
        model_config._FROZEN_CAPABILITIES,
        (_FIXED_MODEL, "chat_thinking"),
        _thinking_capability(bounds=True),
    )
    environment = _drop_thinking_keys(_enabled_environment())
    environment["AGENT_DUAL_PATH_SOLVER_TEMPERATURE"] = "0.7"
    with pytest.raises(ModelConfigError) as excinfo:
        _resolve(environment)
    assert excinfo.value.code == "temperature_ineffective_in_mode"

    chat_config = _resolve(
        _enabled_environment(AGENT_DUAL_PATH_CLASSIFIER_TEMPERATURE="0.7")
    )
    assert chat_config.roles["classifier"].temperature == 0.7


@pytest.mark.parametrize(
    "overrides, expected_code",
    [
        ({"AGENT_DUAL_PATH_SOLVER_TEMPERATURE": "abc"}, "model_configuration_invalid"),
        ({"AGENT_DUAL_PATH_SOLVER_TEMPERATURE": "-1"}, "model_configuration_invalid"),
        ({"AGENT_DUAL_PATH_SOLVER_TEMPERATURE": "3"}, "model_configuration_invalid"),
        ({"AGENT_DUAL_PATH_SOLVER_TIMEOUT_SECONDS": "nan"}, "model_configuration_invalid"),
        ({"AGENT_DUAL_PATH_SOLVER_TIMEOUT_SECONDS": "0"}, "model_configuration_invalid"),
        ({"AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_TOKENS": "0"}, "model_configuration_invalid"),
        ({"AGENT_DUAL_PATH_SOLVER_BOGUS": "x"}, "unknown_configuration_field"),
        ({"AGENT_DUAL_PATH_UNKNOWN_MODEL": "x"}, "unknown_configuration_field"),
        ({"AGENT_DUAL_PATH_VISION_THINKING_ENABLED": "true"}, "unknown_configuration_field"),
        ({"AGENT_DUAL_PATH_VISION_REASONING_EFFORT": "high"}, "unknown_configuration_field"),
        (
            {"AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_TOKENS": "999999"},
            "output_limit_exceeds_capability",
        ),
        (
            {"AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_PARAMETER": "max_completion_tokens"},
            "output_limit_parameter_unsupported",
        ),
        (
            {"AGENT_DUAL_PATH_SOLVER_CONTEXT_WINDOW_TOKENS": "500000"},
            "model_capability_mismatch",
        ),
        ({"AGENT_DUAL_PATH_SOLVER_MODEL": "unknown-model-xyz"}, "model_capability_missing"),
        (
            {"AGENT_DUAL_PATH_SOLVER_RESPONSE_FORMAT_JSON_OBJECT": "maybe"},
            "model_configuration_invalid",
        ),
        ({"AGENT_DUAL_PATH_SOLVER_TIMEOUT_SECONDS": "true"}, "model_configuration_invalid"),
    ],
)
def test_invalid_values_and_unknown_fields_are_refused_without_echo(
    overrides: dict[str, str], expected_code: str
):
    with pytest.raises(ModelConfigError) as excinfo:
        _resolve(_enabled_environment(**overrides))
    assert excinfo.value.code == expected_code
    for value in overrides.values():
        assert value not in str(excinfo.value)


def test_missing_output_limit_or_parameter_is_refused():
    environment = _enabled_environment()
    environment.pop("AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_TOKENS")
    with pytest.raises(ModelConfigError) as excinfo:
        _resolve(environment)
    assert excinfo.value.code == "output_limit_missing"

    vision_environment = _enabled_environment()
    vision_environment.pop("AGENT_DUAL_PATH_VISION_OUTPUT_LIMIT_PARAMETER")
    with pytest.raises(ModelConfigError) as vision_error:
        _resolve(vision_environment)
    assert vision_error.value.code == "output_limit_missing"


def test_output_limit_at_capability_maximum_is_accepted_with_matching_reserve():
    config = _resolve(
        _enabled_environment(
            AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_TOKENS="393216",
            AGENT_DUAL_PATH_SOLVER_OUTPUT_RESERVE_TOKENS="393216",
        )
    )
    assert config.roles["solver"].output_limit_tokens == 393_216


def test_budget_policy_defaults_mirror_the_same_memory_source():
    snapshot = _resolve(_enabled_environment()).freeze()
    solver = snapshot.settings_for("solver")
    policy = snapshot.policy_for("solver")
    assert policy.mode == "main"
    assert policy.context_window_tokens == solver.context_window_tokens == 1_048_576
    assert policy.output_reserve_tokens == solver.output_reserve_tokens == 6_000
    assert policy.soft_limit_tokens == 100_000
    assert policy.hard_limit_tokens == 120_000
    assert policy.recent_turn_limit == 8
    assert snapshot.policy_for("checker") is policy


def test_role_reserve_override_updates_its_policy_without_mutating_other_roles():
    snapshot = _resolve(
        _enabled_environment(AGENT_DUAL_PATH_SOLVER_OUTPUT_RESERVE_TOKENS="7000")
    ).freeze()
    assert snapshot.settings_for("solver").output_reserve_tokens == 7_000
    assert snapshot.policy_for("solver").output_reserve_tokens == 7_000
    assert snapshot.settings_for("classifier").output_reserve_tokens == 6_000


# ---------------------------------------------------------------------------
# 返工（第二闸门）：构造入口统一校验与快照自冻结
# ---------------------------------------------------------------------------


def _settings_kwargs(**overrides: object) -> dict[str, object]:
    base: dict[str, object] = {
        "role": "solver",
        "model": _FIXED_MODEL,
        "mode": "chat",
        "capability": frozen_capability(_FIXED_MODEL, "chat"),
        "timeout_seconds": 30.0,
        "context_window_tokens": 1_048_576,
        "output_reserve_tokens": 6_000,
        "output_limit_tokens": 4_000,
        "output_limit_parameter": "max_tokens",
        "temperature": None,
        "thinking_enabled": False,
        "reasoning_effort": None,
        "response_format_json": True,
    }
    base.update(overrides)
    return base


@pytest.mark.parametrize(
    "overrides, expected_code",
    [
        ({"model": "other-model-zz"}, "model_capability_mismatch"),
        (
            {
                "mode": "chat_thinking",
                "thinking_enabled": True,
                "capability": replace(frozen_capability(_FIXED_MODEL, "chat_thinking"), output_limit_bounds_reasoning=None),
            },
            "output_limit_semantics_unknown",
        ),
        (
            {
                "capability": replace(
                    frozen_capability(_FIXED_MODEL, "chat"),
                    output_limit_bounds_reasoning=None,
                )
            },
            "output_limit_semantics_unknown",
        ),
        (
            {
                "capability": replace(
                    frozen_capability(_FIXED_MODEL, "chat"),
                    context_window_tokens=6_000,
                    max_output_tokens=6_000,
                )
            },
            "model_capability_mismatch",
        ),
        ({"output_limit_parameter": "max_completion_tokens"}, "output_limit_parameter_unsupported"),
        ({"output_limit_tokens": 393_217}, "output_limit_exceeds_capability"),
        ({"output_reserve_tokens": 3_999}, "output_reserve_below_allowed_total"),
        (
            {
                "temperature": 0.7,
                "capability": replace(
                    frozen_capability(_FIXED_MODEL, "chat"),
                    temperature_effective=False,
                ),
            },
            "temperature_ineffective_in_mode",
        ),
    ],
)
def test_direct_construction_runs_full_capability_validation(overrides, expected_code):
    with pytest.raises(ModelConfigError) as excinfo:
        RoleModelSettings(**_settings_kwargs(**overrides))
    assert excinfo.value.code == expected_code


def test_snapshot_freezes_containers_and_revalidates_roles():
    config = _resolve(_enabled_environment())
    roles = dict(config.roles)
    policies = dict(config.policies)
    snapshot = RunModelConfigSnapshot(
        enabled=True, _roles=roles, _policies=policies, _versions=_VERSIONS
    )
    original = roles["solver"]
    # 调用方容器继续被外部改写；快照必须已自行复制并冻结。
    roles["solver"] = config.roles["classifier"]
    policies.pop("solver")
    assert snapshot.settings_for("solver") is original
    assert snapshot.policy_for("solver") is not None
    with pytest.raises(TypeError):
        snapshot.roles["solver"] = original
    sneak = object.__new__(RoleModelSettings)
    for name, value in original.__dict__.items():
        object.__setattr__(sneak, name, value)
    object.__setattr__(sneak, "model", "other-model-zz")
    with pytest.raises(ModelConfigError) as excinfo:
        RunModelConfigSnapshot(
            enabled=True, _roles={"solver": sneak}, _policies={}, _versions=_VERSIONS
        )
    assert excinfo.value.code == "model_capability_mismatch"


def test_version_identifiers_are_validated_and_frozen():
    for bad in ("", "   ", "a b", "版本", 7, None, "x" * 129, "bad\nvalue"):
        with pytest.raises(ModelConfigError) as excinfo:
            CallVersionMetadata(
                config_version=bad, prompt_version="prompt-test.1", schema_version="schema-test.1"
            )
        assert excinfo.value.code == "version_metadata_invalid"
    metadata = CallVersionMetadata(
        config_version="cfg-2026.10.09",
        prompt_version="prompt-7",
        schema_version="schema.3",
    )
    assert (metadata.config_version, metadata.prompt_version, metadata.schema_version) == (
        "cfg-2026.10.09",
        "prompt-7",
        "schema.3",
    )
    with pytest.raises(FrozenInstanceError):
        metadata.config_version = "cfg-other.1"
    # 只保存版本标识：结构里没有 Prompt/schema 正文字段。
    assert set(CallVersionMetadata.__dataclass_fields__) == {
        "config_version",
        "prompt_version",
        "schema_version",
    }


def test_environment_resolution_requires_explicit_versions_and_freezes_them():
    with pytest.raises(ModelConfigError) as excinfo:
        _resolve(_enabled_environment(), versions=None)
    assert excinfo.value.code == "version_metadata_missing"

    # 调用方映射被复制并冻结：外部改写不污染快照；非法映射固定拒绝。
    caller_mapping = {
        "config_version": "cfg-test.1",
        "prompt_version": "prompt-test.1",
        "schema_version": "schema-test.1",
    }
    config = _resolve(_enabled_environment(), versions=caller_mapping)
    caller_mapping["config_version"] = "cfg-mutated.9"
    snapshot = config.freeze()
    assert snapshot.versions == _VERSIONS

    for bad_versions in ({}, {"config_version": "cfg-test.1"}, 7):
        with pytest.raises(ModelConfigError) as bad_info:
            _resolve(_enabled_environment(), versions=bad_versions)
        assert bad_info.value.code == "version_metadata_invalid"


def test_snapshot_requires_frozen_versions_when_enabled():
    config = _resolve(_enabled_environment())
    with pytest.raises(ModelConfigError) as excinfo:
        RunModelConfigSnapshot(
            enabled=True,
            _roles=dict(config.roles),
            _policies=dict(config.policies),
        )
    assert excinfo.value.code == "version_metadata_missing"
    disabled = DualPathModelSettings(
        enabled=False, roles=MappingProxyType({}), policies=MappingProxyType({})
    ).freeze()
    assert disabled.versions is None
