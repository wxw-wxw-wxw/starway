"""Token 估算、配置映射和模型物理窗口边界测试。"""

import pytest

from core.runtime_config import AgentRuntimeMemorySettings
from services.token_budget import (
    ContextBudgetExceeded,
    PinnedContextTooLarge,
    TokenBudgetPolicy,
    TokenUsageMetrics,
    ensure_physical_window,
    estimate_message_tokens,
    estimate_messages_tokens,
    estimate_text_tokens,
)


def test_token_estimator_handles_chinese_latin_and_message_overhead():
    """统一估算器对中英文内容给出非零且稳定的保守估算。"""
    assert estimate_text_tokens("") == 0
    assert estimate_text_tokens("中文") == 2
    assert estimate_text_tokens("test") == 1
    assert estimate_text_tokens("x+2") == 3
    assert estimate_message_tokens("") == 0
    assert estimate_message_tokens("问") == 5
    assert estimate_messages_tokens(
        [
            {"role": "system", "content": "规则"},
            {"role": "user", "content": "问题"},
        ]
    ) == 12


def test_token_budget_policy_uses_frozen_main_and_side_limits():
    """预算从 Runtime 配置映射，并保留 G7 主线和旁路冻结值。"""
    settings = AgentRuntimeMemorySettings()

    main = TokenBudgetPolicy.from_settings(settings, "main")
    side = TokenBudgetPolicy.from_settings(settings, "side")

    assert main.recent_turn_limit == 5
    assert main.recent_soft_limit_tokens == 4_000
    assert main.recent_hard_limit_tokens == 5_000
    assert main.soft_limit_tokens == 14_000
    assert main.hard_limit_tokens == 18_000
    assert side.recent_turn_limit == 5
    assert side.recent_soft_limit_tokens == 3_000
    assert side.recent_hard_limit_tokens == 5_000
    assert side.soft_limit_tokens == 6_000
    assert side.hard_limit_tokens == 8_000


def test_token_usage_metrics_expose_only_numeric_values():
    """日志序列化只暴露指标字段，不接受或输出正文内容。"""
    metrics = TokenUsageMetrics(
        system_tokens=100,
        current_question_tokens=20,
        total_input_tokens=120,
        output_reserve_tokens=30,
        context_window_tokens=1_000,
    )

    assert metrics.total_with_output_reserve == 150
    assert metrics.as_dict()["total_input_tokens"] == 120
    assert all(type(value) is int for value in metrics.as_dict().values())
    assert "content" not in metrics.as_dict()


def test_physical_window_requires_strictly_less_than_window():
    """输入加输出预留等于物理窗口时也必须拒绝发送。"""
    policy = TokenBudgetPolicy(
        mode="main",
        context_window_tokens=100,
        soft_limit_tokens=70,
        hard_limit_tokens=80,
        output_reserve_tokens=20,
        recent_turn_limit=5,
        recent_soft_limit_tokens=40,
        recent_hard_limit_tokens=50,
    )

    with pytest.raises(ContextBudgetExceeded) as error:
        ensure_physical_window(
            total_input_tokens=80,
            policy=policy,
            has_pin=False,
        )

    assert error.value.code == "context_window_exceeded"


def test_pin_physical_window_failure_has_a_specific_safe_code():
    """Pin 占满真实模型窗口时返回专用错误而不是截断 Pin。"""
    policy = TokenBudgetPolicy(
        mode="main",
        context_window_tokens=100,
        soft_limit_tokens=70,
        hard_limit_tokens=80,
        output_reserve_tokens=20,
        recent_turn_limit=5,
        recent_soft_limit_tokens=40,
        recent_hard_limit_tokens=50,
    )

    with pytest.raises(PinnedContextTooLarge) as error:
        ensure_physical_window(
            total_input_tokens=80,
            policy=policy,
            has_pin=True,
        )

    assert error.value.code == "pinned_context_too_large"
