import pytest
from pydantic import ValidationError

from agent.schemas import AgentState


def test_agent_state_defaults_to_math_subject():
    """
    旧调用未显式指定学科时，
    应继续默认使用数学模式。
    """
    state = AgentState(
        request_id="request-1",
        username="student_a",
        question="求 x**2 的导数",
    )

    assert state.subject == "math"


def test_agent_state_accepts_physics_subject():
    """
    AgentState 应支持显式物理学科模式。
    """
    state = AgentState(
        request_id="request-2",
        username="student_a",
        question="物体以 10 m/s 匀速运动 5 s，求位移",
        subject="physics",
    )

    assert state.subject == "physics"

def test_agent_state_rejects_unknown_subject():
    """
    AgentState 应拒绝当前未支持的学科类型。
    """
    with pytest.raises(ValidationError):
        AgentState(
            request_id="request-3",
            username="student_a",
            question="测试问题",
            subject="history",
        )

def test_agent_state_defaults_to_no_structured_education_stage():
    """
    旧调用没有显式学段时，
    不应强行附加某个学段规则。
    """
    state = AgentState(
        request_id="request-stage-1",
        username="student_a",
        question="测试问题",
    )

    assert state.education_stage is None

def test_agent_state_accepts_high_education_stage():
    """
    AgentState 应接受合法的高中学段。
    """
    state = AgentState(
        request_id="request-stage-2",
        username="student_a",
        question="测试问题",
        education_stage="high",
    )

    assert state.education_stage == "high"

def test_agent_state_rejects_unknown_education_stage():
    """
    AgentState 应拒绝未定义的教学学段。
    """
    with pytest.raises(ValidationError):
        AgentState(
            request_id="request-stage-3",
            username="student_a",
            question="测试问题",
            education_stage="university",
        )