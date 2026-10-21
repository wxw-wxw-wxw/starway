"""
Eval Agent Adapter 隔离行为测试。

这里只验证：
EvalCase
→ case-scoped username
→ production AI Service

不连接真实数据库、Redis 或模型 API。
"""

import pytest

import evals.agent_adapter as agent_adapter_module

from evals.agent_adapter import (
    build_current_agent_stream_factory,
    build_eval_case_username,
)
from evals.schemas import EvalCase

from agent.schemas import AgentExecutionTrace


def build_case(
    case_id: str,
) -> EvalCase:
    """
    构造 Adapter 测试使用的最小 EvalCase。
    """
    return EvalCase(
        case_id=case_id,
        subject="physics",
        education_stage="middle",
        question="测试问题",
        knowledge_point="测试知识点",
        expected_answer="测试答案",
        needs_calculation=False,
        notes="Eval isolation test",
    )


def test_build_eval_case_username_combines_run_and_case():
    """
    case username 必须同时包含
    Eval Run identity 和 case_id。
    """
    username = build_eval_case_username(
        username_prefix="eval_run_abc",
        case_id="physics_speed_001",
    )

    assert username == (
        "eval_run_abc__physics_speed_001"
    )


def test_same_case_in_different_runs_has_different_username():
    """
    同一个 case 在不同 Eval Run 中
    不能复用 conversation identity。
    """
    first_username = (
        build_eval_case_username(
            username_prefix="eval_run_a",
            case_id="physics_speed_001",
        )
    )

    second_username = (
        build_eval_case_username(
            username_prefix="eval_run_b",
            case_id="physics_speed_001",
        )
    )

    assert (
        first_username
        != second_username
    )


@pytest.mark.asyncio
async def test_agent_stream_factory_uses_case_scoped_username(
    monkeypatch,
):
    """
    同一次 Eval Run 中的不同 case
    必须以不同 username 调用 production AI Service。
    """
    received_usernames: list[str] = []

    async def fake_generate_ai_reply(
        *,
        username,
        question,
        db,
        subject,
        education_stage,
        execution_trace,
    ):
        received_usernames.append(
            username
        )

        assert isinstance(
            execution_trace,
            AgentExecutionTrace,
        )

        yield "ok"

    monkeypatch.setattr(
        agent_adapter_module,
        "generate_ai_reply",
        fake_generate_ai_reply,
    )

    factory = (
        build_current_agent_stream_factory(
            db=object(),
            username_prefix="eval_run_abc",
        )
    )

    first_case = build_case(
        "physics_speed_001"
    )

    second_case = build_case(
        "physics_power_001"
    )

    first_trace = AgentExecutionTrace()
    second_trace = AgentExecutionTrace()

    first_chunks = [
        chunk
        async for chunk
            in factory(
                first_case,
                first_trace,
            )
    ]

    second_chunks = [
        chunk
        async for chunk
            in factory(
                second_case,
                second_trace,
            )
    ]

    assert first_chunks == ["ok"]
    assert second_chunks == ["ok"]

    assert received_usernames == [
        (
            "eval_run_abc"
            "__physics_speed_001"
        ),
        (
            "eval_run_abc"
            "__physics_power_001"
        ),
    ]