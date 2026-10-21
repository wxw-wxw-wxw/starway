"""
Agent Prompt 构建模块。

为了保持现有调用兼容，
这里重新导出常用的 Prompt 构建函数。
"""

from agent.prompts.chat import (
    build_chat_messages,
    build_teacher_system_prompt,
)
from agent.prompts.side import (
    build_side_messages,
    build_side_system_prompt,
)

__all__ = [
    "build_chat_messages",
    "build_teacher_system_prompt",
    "build_side_messages",
    "build_side_system_prompt",
]
