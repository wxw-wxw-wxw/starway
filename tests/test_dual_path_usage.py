"""任务 2：供应商无关用量报告与去重计费口径测试。

覆盖冻结判定表：可信总量（等值核对 + 已知合法消耗下界）、完整分项、
缺失/部分/关系未知/分项矛盾四类保守路径；含六条黄金示例与两条审查补充反例。
本模块不做字符估算、不解析供应商专属字段、不引入任何外部调用。
"""
from __future__ import annotations

import dataclasses

import pytest

from agent.dual_path.usage import (
    ModelTokenEstimate,
    ReportedModelUsage,
    TokenCharge,
    settle_model_tokens,
)

# ---------------------------------------------------------------------------
# 组 1：ModelTokenEstimate（输出预留已包含推理，不静默重复相加）
# ---------------------------------------------------------------------------


def test_estimate_total_is_input_plus_output_with_reasoning_inside() -> None:
    estimate = ModelTokenEstimate(
        input_tokens=100, output_reserve_tokens=50, reasoning_reserve_tokens=20
    )
    assert estimate.total_reserved_tokens == 150


def test_estimate_reasoning_default_is_zero() -> None:
    estimate = ModelTokenEstimate(input_tokens=10, output_reserve_tokens=5)
    assert estimate.reasoning_reserve_tokens == 0
    assert estimate.total_reserved_tokens == 15


def test_estimate_allows_reasoning_equal_to_output() -> None:
    estimate = ModelTokenEstimate(
        input_tokens=0, output_reserve_tokens=30, reasoning_reserve_tokens=30
    )
    assert estimate.total_reserved_tokens == 30


def test_estimate_rejects_reasoning_above_output() -> None:
    with pytest.raises(ValueError, match="推理预留已包含在输出预留中"):
        ModelTokenEstimate(
            input_tokens=0, output_reserve_tokens=10, reasoning_reserve_tokens=11
        )


def test_estimate_requires_positive_total() -> None:
    with pytest.raises(ValueError, match="合计必须大于零"):
        ModelTokenEstimate(input_tokens=0, output_reserve_tokens=0, reasoning_reserve_tokens=0)


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("input_tokens", True),
        ("input_tokens", -1),
        ("input_tokens", 1.5),
        ("input_tokens", "10"),
        ("output_reserve_tokens", False),
        ("output_reserve_tokens", 2.0),
        ("reasoning_reserve_tokens", -3),
        ("reasoning_reserve_tokens", "1"),
    ],
)
def test_estimate_rejects_non_strict_ints(field: str, value: object) -> None:
    payload = {"input_tokens": 10, "output_reserve_tokens": 5, "reasoning_reserve_tokens": 0}
    payload[field] = value
    with pytest.raises(ValueError):
        ModelTokenEstimate(**payload)


# ---------------------------------------------------------------------------
# 组 2：ReportedModelUsage（None 表示缺失，不伪装成零）
# ---------------------------------------------------------------------------


def test_reported_usage_defaults_all_none() -> None:
    usage = ReportedModelUsage()
    assert usage.input_tokens is None
    assert usage.output_tokens is None
    assert usage.reasoning_tokens is None
    assert usage.total_tokens is None
    assert usage.reasoning_included_in_output is None


def test_reported_usage_accepts_real_zeros_and_explicit_bool() -> None:
    usage = ReportedModelUsage(
        input_tokens=0,
        output_tokens=0,
        reasoning_tokens=0,
        total_tokens=0,
        reasoning_included_in_output=False,
    )
    assert usage.input_tokens == 0
    assert usage.reasoning_included_in_output is False


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("input_tokens", True),
        ("input_tokens", -1),
        ("input_tokens", 3.0),
        ("input_tokens", "3"),
        ("output_tokens", False),
        ("reasoning_tokens", -2),
        ("total_tokens", 1.0),
        ("reasoning_included_in_output", 1),
        ("reasoning_included_in_output", 0),
        ("reasoning_included_in_output", "true"),
    ],
)
def test_reported_usage_rejects_invalid_component_types(field: str, value: object) -> None:
    payload: dict[str, object] = {"input_tokens": 3}
    payload[field] = value
    with pytest.raises(ValueError):
        ReportedModelUsage(**payload)


def test_reported_usage_rejects_text_without_echoing() -> None:
    marker = "SECRET-PIN-正文"
    with pytest.raises(ValueError) as excinfo:
        ReportedModelUsage(input_tokens=marker)  # type: ignore[arg-type]
    assert marker not in str(excinfo.value)


# ---------------------------------------------------------------------------
# 组 3：六条黄金示例（冻结口径）
# ---------------------------------------------------------------------------


def test_golden_1_total_with_reasoning_inside_output() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
        total_tokens=150,
        reasoning_included_in_output=True,
    )
    charge = settle_model_tokens(reserved_tokens=500, usage=usage)
    assert charge.charged_tokens == 150
    assert charge.source == "provider_total"
    assert charge.anomalies == ()
    assert charge.is_estimated is False


def test_golden_2_total_with_reasoning_outside_output() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
        total_tokens=170,
        reasoning_included_in_output=False,
    )
    charge = settle_model_tokens(reserved_tokens=500, usage=usage)
    assert charge.charged_tokens == 170
    assert charge.source == "provider_total"
    assert charge.anomalies == ()


def test_golden_3_complete_components_without_total() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_included_in_output=True,
    )
    charge = settle_model_tokens(reserved_tokens=500, usage=usage)
    assert charge.charged_tokens == 150
    assert charge.source == "provider_components"
    assert charge.anomalies == ()
    assert charge.is_estimated is False


def test_golden_4_missing_usage_keeps_reservation() -> None:
    charge = settle_model_tokens(reserved_tokens=200, usage=None)
    assert charge.charged_tokens == 200
    assert charge.source == "conservative"
    assert charge.anomalies == ("usage_missing",)
    assert charge.is_estimated is True


def test_golden_5_partial_usage_never_below_known_consumption() -> None:
    usage = ReportedModelUsage(input_tokens=250)
    charge = settle_model_tokens(reserved_tokens=200, usage=usage)
    assert charge.charged_tokens == 250
    assert charge.source == "conservative"
    assert "usage_partial" in charge.anomalies


def test_golden_6_total_below_known_input_not_refunded() -> None:
    usage = ReportedModelUsage(input_tokens=250, total_tokens=100)
    charge = settle_model_tokens(reserved_tokens=200, usage=usage)
    assert charge.charged_tokens == 250
    assert "usage_total_below_components" in charge.anomalies
    assert charge.is_estimated is True


def test_trusted_total_with_only_total_reported() -> None:
    usage = ReportedModelUsage(total_tokens=120)
    charge = settle_model_tokens(reserved_tokens=500, usage=usage)
    assert charge.charged_tokens == 120
    assert charge.source == "provider_total"
    assert charge.anomalies == ()


# ---------------------------------------------------------------------------
# 组 4：审查补充反例（可信下界不得遗漏已知推理；保守计量尊重有效包含）
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("included", [True, None])
def test_reasoning_only_with_zero_total_is_rejected_as_below_components(
    included: bool | None,
) -> None:
    """只有 reasoning=50、total=0：下界必须计入已知推理，禁止精确采信 0。"""
    usage = ReportedModelUsage(
        reasoning_tokens=50,
        total_tokens=0,
        reasoning_included_in_output=included,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert "usage_total_below_components" in charge.anomalies
    assert charge.charged_tokens >= 50
    assert charge.charged_tokens == 50


def test_conservative_respects_explicit_inclusion_without_components() -> None:
    """输出预留已含推理时：缺 input/total 不构成把推理再加一遍的理由。"""
    usage = ReportedModelUsage(
        output_tokens=50,
        reasoning_tokens=20,
        reasoning_included_in_output=True,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert "usage_partial" in charge.anomalies
    assert "usage_inclusion_unknown" not in charge.anomalies
    assert charge.charged_tokens == 50
    assert charge.charged_tokens != 70


def test_unknown_inclusion_relation_is_labeled_even_without_reasoning_count() -> None:
    """包含关系未知这一事实必须标记，不因推理数值或总量缺失而省略。"""
    usage = ReportedModelUsage(input_tokens=100, output_tokens=50)
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert "usage_inclusion_unknown" in charge.anomalies
    assert "usage_partial" not in charge.anomalies
    assert charge.charged_tokens == 150
    assert charge.charged_tokens >= 10


def test_unknown_inclusion_relation_with_trusted_total_stays_clean() -> None:
    """总量可信时走精确路径，未知关系不得伪造异常标签。"""
    usage = ReportedModelUsage(input_tokens=100, output_tokens=50, total_tokens=150)
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "provider_total"
    assert charge.anomalies == ()
    assert charge.charged_tokens == 150


def test_reasoning_above_output_with_explicit_inclusion_is_conflict() -> None:
    usage = ReportedModelUsage(
        input_tokens=10,
        output_tokens=20,
        reasoning_tokens=30,
        reasoning_included_in_output=True,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert charge.anomalies == ("usage_components_conflict",)
    assert charge.charged_tokens == 10 + 20 + 30


def test_total_mismatching_explicit_inclusion_is_conflict() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
        total_tokens=160,
        reasoning_included_in_output=True,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert charge.anomalies == ("usage_components_conflict",)
    assert charge.charged_tokens == 170


def test_unknown_relation_with_full_components_is_not_exact() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert "usage_inclusion_unknown" in charge.anomalies
    assert charge.source != "provider_components"


def test_unknown_relation_total_below_combined_components_is_rejected() -> None:
    """关系未知时下界至少 input + max(output, reasoning)，不能遗漏推理。"""
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
        total_tokens=140,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert "usage_total_below_components" in charge.anomalies


def test_unknown_relation_total_at_lower_bound_is_trusted() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
        total_tokens=150,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "provider_total"
    assert charge.charged_tokens == 150


def test_total_below_single_output_component_is_rejected() -> None:
    usage = ReportedModelUsage(output_tokens=50, total_tokens=10)
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert "usage_total_below_components" in charge.anomalies
    assert charge.charged_tokens == 50

    with_reserve = settle_model_tokens(reserved_tokens=200, usage=usage)
    assert with_reserve.charged_tokens == 200
    assert with_reserve.charged_tokens != 10


# ---------------------------------------------------------------------------
# 组 5：保守路径的包含关系与缺失语义
# ---------------------------------------------------------------------------


def test_zero_components_are_exact_not_missing() -> None:
    usage = ReportedModelUsage(
        input_tokens=0,
        output_tokens=0,
        total_tokens=0,
        reasoning_included_in_output=True,
    )
    charge = settle_model_tokens(reserved_tokens=200, usage=usage)
    assert charge.charged_tokens == 0
    assert charge.source == "provider_total"
    assert charge.anomalies == ()


def test_components_path_zero_is_exact() -> None:
    usage = ReportedModelUsage(
        input_tokens=0, output_tokens=0, reasoning_included_in_output=True
    )
    charge = settle_model_tokens(reserved_tokens=200, usage=usage)
    assert charge.charged_tokens == 0
    assert charge.source == "provider_components"


def test_excluded_reasoning_components_path_is_additive() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
        reasoning_included_in_output=False,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.charged_tokens == 170
    assert charge.source == "provider_components"


def test_excluded_reasoning_missing_count_is_partial() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_included_in_output=False,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.source == "conservative"
    assert "usage_partial" in charge.anomalies
    assert charge.charged_tokens == 150


def test_unknown_relation_conservative_uses_worst_case_sum() -> None:
    usage = ReportedModelUsage(
        input_tokens=100,
        output_tokens=50,
        reasoning_tokens=20,
    )
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.charged_tokens == 170
    assert charge.anomalies == ("usage_inclusion_unknown",)


def test_anomaly_labels_follow_canonical_order() -> None:
    usage = ReportedModelUsage(reasoning_tokens=5, reasoning_included_in_output=None)
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert charge.anomalies == ("usage_partial", "usage_inclusion_unknown")
    assert charge.charged_tokens == 10


def test_anomalies_are_unique_and_tuple_typed() -> None:
    usage = ReportedModelUsage(output_tokens=50, total_tokens=10)
    charge = settle_model_tokens(reserved_tokens=10, usage=usage)
    assert isinstance(charge.anomalies, tuple)
    assert len(set(charge.anomalies)) == len(charge.anomalies)


def test_settle_rejects_invalid_reserved_tokens() -> None:
    with pytest.raises(ValueError):
        settle_model_tokens(reserved_tokens=True, usage=None)
    with pytest.raises(ValueError):
        settle_model_tokens(reserved_tokens=-1, usage=None)
    with pytest.raises(ValueError):
        settle_model_tokens(reserved_tokens=1.0, usage=None)


def test_token_charge_is_frozen() -> None:
    charge = TokenCharge(charged_tokens=1, source="conservative", anomalies=())
    with pytest.raises(dataclasses.FrozenInstanceError):
        charge.charged_tokens = 2  # type: ignore[misc]
