"""
Agent 状态模型测试。

这些测试用于固定 AgentState 的基础行为，
防止后续重构工作流时出现状态共享或字段初始化错误。
"""

import pytest
from pydantic import ValidationError
from agent.schemas import AgentState,RetrievedDocument

def test_agent_state_initializes_default_fields():
    """
    创建最小 AgentState 时，各集合字段应自动初始化为空，
    并生成唯一的 request_id。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )
    assert state.request_id
    assert state.username == "student_a"
    assert state.user_id is None
    assert state.question == "什么是导数？"

    assert state.history == []
    assert state.memories == []
    assert state.plan is None
    assert state.calculation_task is None
    assert state.calculation_result is None
    assert state.retrieved_documents == []
    
    assert state.memory_context == ""
    assert state.knowledge_context == ""

    assert state.draft_answer is None
    assert state.final_answer is None
    assert state.conversation_persisted is False
    assert state.error is None

def test_agent_states_do_not_share_mutable_fields():
    """
    不同 Agent 请求之间不能共享历史记录、记忆或检索结果。

    如果可变字段错误地使用 [] 作为类级默认值，
    一个请求修改列表后可能影响另一个请求。
    """

    first_state = AgentState(
        username="student_a",
        question="问题一",
    )

    second_state = AgentState(
        username="student_b",
        question="问题二",
    )

    first_state.memories.append("用户 A 的长期记忆")
    first_state.history.append(
        {
            "role": "user",
            "content": "问题一",
        }
    )

    assert first_state.memories == [
        "用户 A 的长期记忆",
    ]

    assert first_state.history == [
        {
            "role": "user",
            "content": "问题一",
        }
    ]

    # 用户 A 修改自己的状态后，用户 B 的状态仍应保持为空。
    assert second_state.memories == []
    assert second_state.history == []

def test_agent_state_defaults_vision_context_to_none():
    """
    视觉上下文默认必须是 None。

    纯文字 Runtime、side、复习和旧 /ai/ask 都不设置它，
    因此"是否为图片运行"完全由这一个字段区分。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    assert state.runtime_vision_context is None


def test_agent_states_do_not_share_vision_context():
    """
    视觉上下文不能作为类级默认值在请求之间共享。
    """
    first_state = AgentState(
        username="student_a",
        question="问题一",
    )

    second_state = AgentState(
        username="student_b",
        question="问题二",
    )

    first_state.runtime_vision_context = (
        '{"status":"sufficient"}'
    )

    assert first_state.runtime_vision_context == (
        '{"status":"sufficient"}'
    )
    assert second_state.runtime_vision_context is None


def test_retrieved_document_keeps_metadata():
    """
    检索文档应能够保存教材内容、检索分数和来源信息。

    这些 metadata 后续会用于生成课程级引用。
    """
    document = RetrievedDocument(
        content="导数表示函数在某一点的瞬时变化率。",
        score=0.82,
        metadata={
            "course_id": "calculus-01",
            "document_id": "book-001",
            "chapter": "第三章 导数",
            "page": 72,
        },
    )

    assert document.content == (
        "导数表示函数在某一点的瞬时变化率。"
    )

    assert document.score == 0.82
    assert document.metadata["course_id"] == "calculus-01"
    assert document.metadata["page"] == 72

def test_agent_state_accepts_runtime_user_id():
    """
    新 Runtime 可以只使用 Go 用户编号创建状态。
    """
    state = AgentState(
        request_id="go-request-001",
        user_id=(
            "5332dc36-9de8-42f4-b23d-818b0c9fc790"
        ),
        question="什么是动量守恒？",
        subject="physics",
        education_stage="high",
    )

    assert state.request_id == "go-request-001"
    assert state.username is None
    assert state.user_id == (
        "5332dc36-9de8-42f4-b23d-818b0c9fc790"
    )


@pytest.mark.parametrize(
    ("username", "user_id"),
    [
        (None, None),
        ("   ", None),
        (None, "   "),
    ],
    ids=[
        "both_missing",
        "blank_username",
        "blank_user_id",
    ],
)
def test_agent_state_rejects_missing_identity(
    username: str | None,
    user_id: str | None,
):
    """
    两种身份都不存在时必须拒绝创建状态。
    """
    with pytest.raises(ValidationError):
        AgentState(
            username=username,
            user_id=user_id,
            question="测试问题",
        )