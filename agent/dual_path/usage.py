"""任务 2：供应商无关的用量报告与去重计费口径。

只接收中立数字与受控标签：调用方提供完整输入估计（含反复传入 Pin 的数值），
本模块不解析供应商专属字段、不估算字符、不接触正文，也不发起任何外部调用。

冻结口径：
- ``ModelTokenEstimate.output_reserve_tokens`` 已包含推理，``reasoning_reserve_tokens``
  只是其中的一部分，合计恒为 ``input + output``，不重复相加。
- ``ReportedModelUsage`` 的 ``None`` 表示缺失（不得伪装成零）；构造只拒绝类型
  （bool/float/数字字符串/负数），分项关系矛盾留给结算函数分类。
- 可信总量要求：不低于已知合法消耗下界，且与明确的包含关系一致（可核对时）；
  缺失分项在计算下界时按零处理，但不得遗漏已知推理。
- 保守计入只在关系未知或分项矛盾时采用“全部已知分项之和”的更保守策略；
  包含关系明确且有效时（inc=True 且无矛盾），推理不因数据不完整而重复计入。
"""
from __future__ import annotations

from dataclasses import dataclass
from typing import Literal

UsageAmountSource = Literal["provider_total", "provider_components", "conservative"]

UsageAnomaly = Literal[
    "usage_missing",
    "usage_partial",
    "usage_inclusion_unknown",
    "usage_total_below_components",
    "usage_components_conflict",
]


def _require_non_negative_int(value: object, message: str) -> int:
    """严格非负整数：显式拒绝 bool、浮点与数字字符串。"""
    if type(value) is not int or value < 0:
        raise ValueError(message)
    return value


@dataclass(frozen=True)
class ModelTokenEstimate:
    """一次物理模型请求的完整输入估计与输出/推理预留。

    ``output_reserve_tokens`` 已包含 ``reasoning_reserve_tokens``；
    合计预留为 ``input_tokens + output_reserve_tokens``。
    """

    input_tokens: int
    output_reserve_tokens: int
    reasoning_reserve_tokens: int = 0

    def __post_init__(self) -> None:
        _require_non_negative_int(self.input_tokens, "预估输入 token 必须是非负整数")
        _require_non_negative_int(self.output_reserve_tokens, "预估输出预留 token 必须是非负整数")
        _require_non_negative_int(self.reasoning_reserve_tokens, "预估推理预留 token 必须是非负整数")
        if self.reasoning_reserve_tokens > self.output_reserve_tokens:
            raise ValueError("推理预留已包含在输出预留中，不得超过输出预留")
        if self.total_reserved_tokens <= 0:
            raise ValueError("模型请求预留合计必须大于零")

    @property
    def total_reserved_tokens(self) -> int:
        return self.input_tokens + self.output_reserve_tokens


@dataclass(frozen=True)
class ReportedModelUsage:
    """中立用量报告；所有字段为 None 表示未知，真实零与缺失严格区分。"""

    input_tokens: int | None = None
    output_tokens: int | None = None
    reasoning_tokens: int | None = None
    total_tokens: int | None = None
    reasoning_included_in_output: bool | None = None

    def __post_init__(self) -> None:
        for value in (
            self.input_tokens,
            self.output_tokens,
            self.reasoning_tokens,
            self.total_tokens,
        ):
            if value is not None:
                _require_non_negative_int(value, "用量分项必须是非负整数")
        if self.reasoning_included_in_output is not None and type(
            self.reasoning_included_in_output
        ) is not bool:
            raise ValueError("推理包含关系必须是布尔值或缺失")


@dataclass(frozen=True)
class TokenCharge:
    """一次结算的最终计入量；不含原始响应、正文或供应商字段。"""

    charged_tokens: int
    source: UsageAmountSource
    anomalies: tuple[UsageAnomaly, ...]

    @property
    def is_estimated(self) -> bool:
        return self.source == "conservative"


def _relation_conflict(usage: ReportedModelUsage) -> bool:
    """明确声明“推理包含于输出”时，reasoning 不得超过 output。"""
    return (
        usage.reasoning_included_in_output is True
        and usage.output_tokens is not None
        and usage.reasoning_tokens is not None
        and usage.reasoning_tokens > usage.output_tokens
    )


def _equality_mismatch(usage: ReportedModelUsage) -> bool:
    """包含关系明确且分项齐全时，总量必须等于按关系核对的和。"""
    total = usage.total_tokens
    if total is None:
        return False
    included = usage.reasoning_included_in_output
    input_tokens = usage.input_tokens
    output_tokens = usage.output_tokens
    if included is True:
        return (
            input_tokens is not None
            and output_tokens is not None
            and total != input_tokens + output_tokens
        )
    if included is False:
        return (
            input_tokens is not None
            and output_tokens is not None
            and usage.reasoning_tokens is not None
            and total != input_tokens + output_tokens + usage.reasoning_tokens
        )
    return False


def _lower_bound(usage: ReportedModelUsage) -> int:
    """已知合法消耗下界：缺失分项按零处理，但已知推理不得被遗漏。"""
    input_tokens = 0 if usage.input_tokens is None else usage.input_tokens
    output_tokens = 0 if usage.output_tokens is None else usage.output_tokens
    reasoning = 0 if usage.reasoning_tokens is None else usage.reasoning_tokens
    if usage.reasoning_included_in_output is False:
        return input_tokens + output_tokens + reasoning
    return input_tokens + max(output_tokens, reasoning)


def _trusted_total(usage: ReportedModelUsage) -> int | None:
    """可信总量：无可核对的矛盾，且不低于已知合法消耗下界。"""
    total = usage.total_tokens
    if total is None:
        return None
    if _relation_conflict(usage) or _equality_mismatch(usage):
        return None
    if total < _lower_bound(usage):
        return None
    return total


def _exact_components(usage: ReportedModelUsage) -> int | None:
    """无总量但分项完整且关系明确时的精确求和；否则 None。"""
    input_tokens = usage.input_tokens
    output_tokens = usage.output_tokens
    if input_tokens is None or output_tokens is None:
        return None
    included = usage.reasoning_included_in_output
    if included is True:
        if usage.reasoning_tokens is not None and usage.reasoning_tokens > output_tokens:
            return None
        return input_tokens + output_tokens
    if included is False:
        if usage.reasoning_tokens is None:
            return None
        return input_tokens + output_tokens + usage.reasoning_tokens
    return None


def _is_partial(usage: ReportedModelUsage) -> bool:
    if usage.input_tokens is None or usage.output_tokens is None:
        return True
    return usage.reasoning_included_in_output is False and usage.reasoning_tokens is None


def _inclusion_unknown(usage: ReportedModelUsage) -> bool:
    """包含关系未知这一事实本身即登记：与推理数值、总量是否缺失无关。"""
    return usage.reasoning_included_in_output is None


def _conservative_base(usage: ReportedModelUsage, *, contradiction: bool) -> int:
    """保守计入基数：关系未知或分项矛盾时取全部已知分项之和（更保守）；

    包含关系明确且有效时尊重该关系，推理不重复计入。
    """
    input_tokens = 0 if usage.input_tokens is None else usage.input_tokens
    output_tokens = 0 if usage.output_tokens is None else usage.output_tokens
    reasoning = 0 if usage.reasoning_tokens is None else usage.reasoning_tokens
    if usage.reasoning_included_in_output is True and not contradiction:
        return input_tokens + max(output_tokens, reasoning)
    return input_tokens + output_tokens + reasoning


def settle_model_tokens(
    *, reserved_tokens: int, usage: ReportedModelUsage | None
) -> TokenCharge:
    """把一次物理尝试的用量折算为最终计入量；本函数不抛用量异常。"""
    reserved = _require_non_negative_int(reserved_tokens, "预留 token 必须是非负整数")
    if usage is None:
        return TokenCharge(
            charged_tokens=reserved,
            source="conservative",
            anomalies=("usage_missing",),
        )
    trusted = _trusted_total(usage)
    if trusted is not None:
        return TokenCharge(charged_tokens=trusted, source="provider_total", anomalies=())
    if usage.total_tokens is None:
        exact = _exact_components(usage)
        if exact is not None:
            return TokenCharge(charged_tokens=exact, source="provider_components", anomalies=())
    relation_conflict = _relation_conflict(usage)
    equality_mismatch = _equality_mismatch(usage)
    contradiction = relation_conflict or equality_mismatch
    base = _conservative_base(usage, contradiction=contradiction)
    anomalies: list[UsageAnomaly] = []
    if _is_partial(usage):
        anomalies.append("usage_partial")
    if _inclusion_unknown(usage):
        anomalies.append("usage_inclusion_unknown")
    if usage.total_tokens is not None and not contradiction:
        if usage.total_tokens < _lower_bound(usage):
            anomalies.append("usage_total_below_components")
    if contradiction:
        anomalies.append("usage_components_conflict")
    return TokenCharge(
        charged_tokens=max(reserved, base),
        source="conservative",
        anomalies=tuple(anomalies),
    )
