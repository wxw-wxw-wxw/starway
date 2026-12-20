"""统一估算 Prompt Token 并执行主线、旁路上下文预算约束。"""

import math  # 将字符估算向上取整，避免低估物理窗口用量。
import unicodedata  # 区分中日韩宽字符与拉丁字符的估算权重。
from dataclasses import dataclass  # 定义不可变预算策略和安全指标。
from typing import Literal  # 限定主线与旁路预算类型。

from core.runtime_config import AgentRuntimeMemorySettings


ContextMode = Literal["main", "side"]


@dataclass(frozen=True)
class TokenBudgetPolicy:
    """一次模型调用采用的输入、输出及近期历史预算。"""

    mode: ContextMode

    context_window_tokens: int

    soft_limit_tokens: int

    hard_limit_tokens: int

    output_reserve_tokens: int

    recent_turn_limit: int

    recent_soft_limit_tokens: int

    recent_hard_limit_tokens: int

    def __post_init__(self) -> None:
        if (
            self.context_window_tokens < 1
            or self.soft_limit_tokens < 1
            or self.hard_limit_tokens < 1
            or self.soft_limit_tokens > self.hard_limit_tokens
            or self.output_reserve_tokens < 0
            or self.recent_turn_limit < 1
            or self.recent_soft_limit_tokens < 1
            or self.recent_hard_limit_tokens < 1
            or self.recent_soft_limit_tokens
            > self.recent_hard_limit_tokens
        ):
            raise ValueError("Token 预算策略配置无效")

    @classmethod
    def from_settings(
        cls,
        settings: AgentRuntimeMemorySettings,
        mode: ContextMode,
    ) -> "TokenBudgetPolicy":
        """把 Runtime 配置映射为固定的主线或旁路预算。"""
        if mode == "main":
            return cls(
                mode=mode,
                context_window_tokens=settings.main_context_window_tokens,
                soft_limit_tokens=settings.main_context_soft_limit_tokens,
                hard_limit_tokens=settings.main_context_hard_limit_tokens,
                output_reserve_tokens=settings.main_output_reserve_tokens,
                recent_turn_limit=settings.main_recent_turn_limit,
                recent_soft_limit_tokens=(
                    settings.main_recent_history_soft_limit_tokens
                ),
                recent_hard_limit_tokens=(
                    settings.main_recent_history_hard_limit_tokens
                ),
            )

        return cls(
            mode=mode,
            context_window_tokens=settings.side_context_window_tokens,
            soft_limit_tokens=settings.side_context_soft_limit_tokens,
            hard_limit_tokens=settings.side_context_hard_limit_tokens,
            output_reserve_tokens=settings.side_output_reserve_tokens,
            recent_turn_limit=settings.side_recent_turn_limit,
            recent_soft_limit_tokens=min(
                3_000,
                settings.side_context_soft_limit_tokens,
            ),
            recent_hard_limit_tokens=min(
                5_000,
                settings.side_context_hard_limit_tokens,
            ),
        )


@dataclass(frozen=True)
class TokenUsageMetrics:
    """只含数量的上下文观测指标，不保存或输出任何正文。"""

    system_tokens: int = 0

    current_question_tokens: int = 0

    pinned_tokens: int = 0

    profile_tokens: int = 0

    overview_tokens: int = 0

    recent_history_tokens: int = 0

    retrieved_memory_tokens: int = 0

    tool_tokens: int = 0

    knowledge_tokens: int = 0

    anchor_tokens: int = 0

    total_input_tokens: int = 0

    output_reserve_tokens: int = 0

    context_window_tokens: int = 0

    @property
    def total_with_output_reserve(self) -> int:
        """返回估算输入加输出预留后的物理窗口占用。"""
        return self.total_input_tokens + self.output_reserve_tokens

    def as_dict(self) -> dict[str, int]:
        """转换为可安全记录的纯数字指标。"""
        return {
            "system_tokens": self.system_tokens,
            "current_question_tokens": self.current_question_tokens,
            "pinned_tokens": self.pinned_tokens,
            "profile_tokens": self.profile_tokens,
            "overview_tokens": self.overview_tokens,
            "recent_history_tokens": self.recent_history_tokens,
            "retrieved_memory_tokens": self.retrieved_memory_tokens,
            "tool_tokens": self.tool_tokens,
            "knowledge_tokens": self.knowledge_tokens,
            "anchor_tokens": self.anchor_tokens,
            "total_input_tokens": self.total_input_tokens,
            "output_reserve_tokens": self.output_reserve_tokens,
            "context_window_tokens": self.context_window_tokens,
            "total_with_output_reserve": self.total_with_output_reserve,
        }


class ContextBudgetExceeded(RuntimeError):
    """完整上下文无法在应用硬预算或模型真实窗口内安全容纳。"""

    def __init__(self, message: str, *, code: str = "context_budget_exceeded"):
        super().__init__(message)
        self.code = code


class PinnedContextTooLarge(ContextBudgetExceeded):
    """完整 Pin 与其他真实输入超过模型物理窗口。"""

    def __init__(self):
        super().__init__(
            "当前固定记忆超过模型可用上下文窗口，请调整固定内容后重试",
            code="pinned_context_too_large",
        )


def estimate_text_tokens(text: str) -> int:
    """使用保守的中英混合字符估算器估计 Token 数。"""
    if not text:
        return 0

    estimate = 0
    latin_run_length = 0

    def flush_latin_run() -> None:
        nonlocal estimate, latin_run_length
        if latin_run_length:
            estimate += math.ceil(latin_run_length / 4)
            latin_run_length = 0

    for character in text:
        if character.isascii() and character.isalnum():
            latin_run_length += 1
            continue

        flush_latin_run()
        if character.isspace():
            continue

        if not character.isascii() and unicodedata.east_asian_width(character) in {
            "F",
            "W",
        }:
            estimate += 1
        elif character.isascii() or unicodedata.category(character)[0] in {
            "P",
            "S",
        }:
            estimate += 1
        else:
            estimate += max(1, math.ceil(len(character.encode("utf-8")) / 3))

    flush_latin_run()
    return estimate


def estimate_message_tokens(content: str) -> int:
    """估算一条聊天消息正文和固定角色封装开销。"""
    if not content:
        return 0
    return estimate_text_tokens(content) + 4


def estimate_messages_tokens(messages: list[dict[str, str]]) -> int:
    """估算完整聊天消息列表的输入 Token。"""
    return sum(
        estimate_message_tokens(message.get("content", ""))
        for message in messages
    )


def ensure_physical_window(
    *,
    total_input_tokens: int,
    policy: TokenBudgetPolicy,
    has_pin: bool,
) -> None:
    """确保输入和输出预留严格小于模型上下文窗口。"""
    required_tokens = total_input_tokens + policy.output_reserve_tokens
    if required_tokens < policy.context_window_tokens:
        return
    if has_pin:
        raise PinnedContextTooLarge()
    raise ContextBudgetExceeded(
        "当前上下文超过模型可用窗口，请缩短问题或稍后重试",
        code="context_window_exceeded",
    )
