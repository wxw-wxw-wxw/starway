"""任务 16：领域适配层只把结算后的中立事实转换成调用记录。"""

from __future__ import annotations

import os
import subprocess
import sys
import time
from pathlib import Path
from uuid import uuid4

import pytest

from agent.dual_path.runtime_adapters import (
    build_run_role_clients,
    model_record_from_tool_settlement,
)
from agent.dual_path.budget import RunBudget, RunBudgetLimits
from agent.dual_path.model_config import (
    CallVersionMetadata,
    RoleModelSettings,
    RunModelConfigSnapshot,
    TEXT_ROLES,
    frozen_capability,
)
from agent.dual_path.tool_adapters import ModelAttemptSettlement
from agent.dual_path.usage import TokenCharge
from contracts.memory import MEMORY_EMBEDDING_MODEL
from services.token_budget import TokenBudgetPolicy


class _FakeSdk:
    def with_options(self, **_options):
        return self


class _BoundExecutor:
    def __init__(self, run_id, budget):
        self._run_id = run_id
        self._budget = budget

    def trusted_run_binding(self):
        return type(
            "Binding",
            (),
            {"run_id": self._run_id, "budget": self._budget, "closed": False},
        )()


def _base_snapshot() -> RunModelConfigSnapshot:
    capability = frozen_capability("deepseek-flash", "chat")
    assert capability is not None
    roles = {
        role: RoleModelSettings(
            role=role,
            model=capability.model,
            mode="chat",
            capability=capability,
            timeout_seconds=30.0,
            context_window_tokens=capability.context_window_tokens,
            output_reserve_tokens=6000,
            output_limit_tokens=4000,
            output_limit_parameter="max_tokens",
            temperature=None,
            thinking_enabled=False,
            reasoning_effort=None,
            response_format_json=True,
        )
        for role in TEXT_ROLES
    }
    policy = TokenBudgetPolicy(
        mode="main",
        context_window_tokens=200000,
        soft_limit_tokens=100000,
        hard_limit_tokens=120000,
        output_reserve_tokens=6000,
        recent_turn_limit=8,
        recent_soft_limit_tokens=4000,
        recent_hard_limit_tokens=6000,
    )
    return RunModelConfigSnapshot(
        enabled=True,
        _roles=roles,
        _policies={role: policy for role in TEXT_ROLES},
        _versions=CallVersionMetadata(
            "dual-path-config-v1", "unused-base-prompt.1", "unused-base-schema.1"
        ),
    )


def test_tool_settlement_keeps_the_exact_charge_and_does_not_invent_versions() -> None:
    charge = TokenCharge(
        charged_tokens=17,
        source="conservative",
        anomalies=("usage_missing",),
    )
    record = model_record_from_tool_settlement(
        ModelAttemptSettlement(
            operation="memory_embedding",
            outcome="timeout",
            charge=charge,
            attempt_number=2,
            duration_seconds=0.25,
            attempt_kind="technical_retry",
        )
    )

    assert record.charge is charge
    assert record.model == MEMORY_EMBEDDING_MODEL
    assert record.role == "memory_embedding"
    assert record.outcome == "timeout"
    assert record.attempt_kind == "technical_retry"
    assert record.usage_diagnostics == charge.anomalies
    assert record.config_version is None
    assert record.prompt_version is None


def test_model_client_and_tool_executor_import_in_both_orders_in_fresh_processes() -> None:
    root = Path(__file__).resolve().parents[1]
    orders = (
        "import agent.dual_path.model_client; import agent.dual_path.tool_executor; import agent.dual_path.runtime_adapters",
        "import agent.dual_path.tool_executor; import agent.dual_path.runtime_adapters; import agent.dual_path.model_client",
    )
    environment = dict(os.environ)
    for code in orders:
        completed = subprocess.run(
            [sys.executable, "-c", code],
            cwd=root,
            env=environment,
            capture_output=True,
            text=True,
            timeout=15,
            check=False,
        )
        assert completed.returncode == 0, completed.stderr


def test_role_client_facades_share_run_resources_and_keep_real_role_versions() -> None:
    run_id = uuid4()
    budget = RunBudget(
        deadline=time.monotonic() + 120,
        limits=RunBudgetLimits(),
    )
    executor = _BoundExecutor(run_id, budget)
    sdk = _FakeSdk()
    base = _base_snapshot()

    assembled = build_run_role_clients(
        sdk_client=sdk,
        run_id=run_id,
        budget=budget,
        executor=executor,
        base_snapshot=base,
    )

    assert set(assembled.clients) == {
        "classifier",
        "simple_generator",
        "solver",
        "checker",
    }
    assert set(assembled.transports) == set(TEXT_ROLES)
    with pytest.raises(TypeError):
        assembled.clients["solver"] = object()  # type: ignore[index]
    with pytest.raises(TypeError):
        assembled.transports["solver"] = object()  # type: ignore[index]
    assert all(
        assembled.transports[role].role_binding() is base.settings_for(role)
        for role in TEXT_ROLES
    )
    expected_versions = {
        "classifier": ("classifier-prompt.2", "classifier-schema.1"),
        "simple_generator": (
            "simple-workflow-prompt.5",
            "simple-workflow-schema.2",
        ),
        "solver": ("agent-loop-prompt.5", "agent-loop-schema.2"),
        "checker": ("checker-prompt.7", "checker-schema.2"),
    }
    client_views = {
        role: client.trusted_client_binding()  # type: ignore[attr-defined]
        for role, client in assembled.clients.items()
    }
    for role, view in client_views.items():
        assert view.run_id == run_id
        assert view.budget is budget
        assert view.executor is executor
        assert (view.versions.prompt_version, view.versions.schema_version) == (
            expected_versions[role]
        )


@pytest.mark.asyncio
async def test_initial_vision_physical_attempts_are_each_charged_and_observed() -> None:
    """初读与格式修复各有真实发送、同一预算确认/结算和独立记录。"""
    from tests.test_dual_path_model_transport import _response, _settings, _transport
    from tests.test_vision_analysis_service import (
        FakeLoader,
        analysis_json,
        build_request,
        loaded_images,
        settings as vision_runtime_settings,
    )
    from agent.dual_path.runtime_adapters import MeasuredInitialVisionClient
    from services.vision_analysis_service import VisionAnalysisService

    role_settings = _settings(role="vision", output_limit_tokens=2_000)
    responses = ["not-json", analysis_json()]

    async def handler(_requests, _kwargs):
        return _response(content=responses.pop(0))

    transport, sdk = _transport(
        handler=handler, settings=role_settings, role="vision"
    )
    budget = RunBudget(
        deadline=time.monotonic() + 60,
        limits=RunBudgetLimits(),
    )
    facts = []
    failures = []
    versions = CallVersionMetadata(
        "dual-path-config-v1", "vision-initial-v1", "vision-analysis-v1"
    )
    measured = MeasuredInitialVisionClient(
        transport=transport,
        settings=role_settings,
        versions=versions,
        budget=budget,
        image_dimensions=((8, 6),),
        prompt_version="vision-initial-v1",
        on_settled=facts.append,
        on_observation_failure=lambda: failures.append("incomplete"),
    )
    vision_service = VisionAnalysisService(
        settings=vision_runtime_settings(
            vision_model=role_settings.model,
            vision_prompt_version="vision-initial-v1",
            vision_schema_version="vision-analysis-v1",
        ),
        loader=FakeLoader(loaded_images()),
        client=measured,
    )

    result = None
    execution_error = None
    try:
        result = await vision_service.analyze(build_request())
    except Exception as exc:
        execution_error = exc

    snapshot = budget.snapshot()
    assert len(sdk.requests) >= 1, "the image request must physically reach the transport"
    assert snapshot.model_requests_started == len(sdk.requests), (
        "each physical image request must confirm exactly once in the same budget"
    )
    assert snapshot.in_flight_tokens == 0
    assert execution_error is None, f"safe failure type={type(execution_error).__name__}"
    assert result is not None

    assert result.analysis.status == "sufficient"
    assert len(sdk.requests) == 2
    image_part = next(
        part
        for message in sdk.requests[0]["messages"]
        for part in message.get("content", [])
        if isinstance(part, dict) and part.get("type") == "image_url"
    )
    assert image_part["image_url"]["url"].startswith("data:image/png;base64,")
    assert set(image_part["image_url"]) == {"url"}
    assert [fact.attempt_kind for fact in facts] == ["original", "format_repair"]
    assert all(fact.charge is not None for fact in facts)
    assert snapshot.model_requests_started == 2
    assert snapshot.model_requests_reserved == 0
    assert snapshot.in_flight_tokens == 0
    assert snapshot.charged_tokens > 0
    assert failures == []
