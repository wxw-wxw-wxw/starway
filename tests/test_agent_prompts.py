"""
Agent 聊天消息构建测试。

测试只验证消息顺序和格式，
不调用真实大模型。
"""

from agent.prompts import build_chat_messages,build_teacher_system_prompt
from agent.schemas import AgentState



def test_build_chat_messages_keeps_correct_order():
    """
    消息顺序应为：
    System Prompt → 历史对话 → 当前问题。
    """
    state = AgentState(
        username="student_a",
        question="本次问题",
        history=[
            {
                "role": "user",
                "content": "历史问题",
            },
            {
                "role": "assistant",
                "content": "历史回答",
            },
        ],
    )

    messages = build_chat_messages(
        state=state,
        system_prompt="你是一名数学教师。",
    )

    assert messages == [
        {
            "role": "system",
            "content": "你是一名数学教师。",
        },
        {
            "role": "user",
            "content": "历史问题",
        },
        {
            "role": "assistant",
            "content": "历史回答",
        },
        {
            "role": "user",
            "content": "本次问题",
        },
    ]


def test_build_chat_messages_filters_invalid_history():
    """
    缺少 role、内容为空或角色非法的历史消息
    不应进入模型请求。
    """
    state = AgentState(
        username="student_a",
        question="有效问题",
        history=[
            {
                "role": "user",
                "content": "",
            },
            {
                "role": "invalid",
                "content": "非法角色",
            },
            {
                "content": "缺少角色",
            },
            {
                "role": "assistant",
                "content": "有效历史回答",
            },
        ],
    )

    messages = build_chat_messages(
        state=state,
        system_prompt="系统提示词",
    )

    assert messages == [
        {
            "role": "system",
            "content": "系统提示词",
        },
        {
            "role": "assistant",
            "content": "有效历史回答",
        },
        {
            "role": "user",
            "content": "有效问题",
        },
    ]

def test_build_teacher_system_prompt_includes_context():
    """
    智能教师 System Prompt 应包含角色提示词、
    教材上下文、用户长期记忆和确定性数学工具结果。
    """
    state = AgentState(
        username="student_a",
        question="求 x³+2x 的导数",
        memory_context="1.回答时多举例子",
        knowledge_context="幂函数求导公式为 (x^n)'=n*x^(n-1)。",
        calculation_context=(
            "以下结果来自确定性数学工具：\n"
            "- 精确结果：3*x**2 + 2"
        ),
    )

    system_prompt = build_teacher_system_prompt(
        state=state,
    )

    assert "幂函数求导公式" in system_prompt
    assert "回答时多举例子" in system_prompt

    assert "确定性数学工具结果" in system_prompt
    assert "3*x**2 + 2" in system_prompt

    assert "最终数学结论必须与工具结果一致" in system_prompt
    assert "绝对严禁胡编乱造" in system_prompt


def test_build_teacher_system_prompt_handles_empty_context():
    """
    没有长期记忆、教材资料和数学工具结果时，
    Prompt 应使用明确的降级说明，而不是插入空内容或 None。
    """
    state = AgentState(
        username="student_a",
        question="你好",
        education_stage="high",
        subject="physics",
        memory_context="",
        knowledge_context="",
        calculation_context="",
    )

    system_prompt = build_teacher_system_prompt(
        state=state,
    )

    assert "无特殊背景" in system_prompt

    assert (
        "本轮未提供教材或知识库参考资料"
        in system_prompt
    )

    assert (
        "本轮没有可用的确定性数学工具结果"
        in system_prompt
    )

    assert "物理教学" in system_prompt
    assert "较完整的数学和物理符号语言" in system_prompt
    assert "不要声称自己查询或引用了教材" in system_prompt
    assert "不得编造工具输出" in system_prompt
    assert "None" not in system_prompt

def test_build_chat_messages_uses_prompt_with_calculation_context():
    """
    包含数学工具结果的完整 System Prompt，
    应作为 messages 的第一条消息发送给解答模型。
    """
    state = AgentState(
        username="student_a",
        question="求 x³+2x 的导数",
        calculation_context=(
            "以下结果来自确定性数学工具：\n"
            "- 精确结果：3*x**2 + 2"
        ),
    )

    system_prompt = build_teacher_system_prompt(
        state=state,
    )

    messages = build_chat_messages(
        state=state,
        system_prompt=system_prompt,
    )

    assert messages[0]["role"] == "system"
    assert "确定性数学工具结果" in messages[0]["content"]
    assert "3*x**2 + 2" in messages[0]["content"]

    assert messages[-1] == {
        "role": "user",
        "content": "求 x³+2x 的导数",
    }