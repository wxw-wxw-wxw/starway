"""
结构化解答接入主工作流的测试。

测试通过 Monkeypatch 隔离数据库、Redis、Chroma、
数学工具和真实大模型，只验证节点执行顺序和依赖传递。
"""

from typing import Any

import pytest

import agent.workflow as workflow_module
from agent.schemas import (
    QuestionPlan,
    SolutionDraft,
    SolutionStep,
    SolutionVerificationReport,
)


@pytest.mark.asyncio
async def test_workflow_generates_and_renders_before_answer(
    monkeypatch,
):
    """
    工作流应正确传递 subject，
    并依次完成生成、验证、渲染和统一回答输出。
    """
    execution_order: list[str] = []
    expected_generator = object()
    expected_calculation_verifier = object()
    expected_solution_verification_agent = object()
    expected_solution_revision_agent = object()
    expected_physics_modeler=object()
    
    async def fake_plan_question(
        *,
        state,
        planner,
    ):
        execution_order.append("plan_question")

        # run_agent_stream 接收到 physics 后，
        # 应已经把它写入 AgentState。
        assert state.subject == "physics"

        state.plan = QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=False,
            needs_verification=True,
            confidence=0.95,
        )

        return state

    async def fake_load_agent_context(
        *,
        state,
        db,
    ):
        execution_order.append("load_context")
        return state

    def fake_should_retrieve_context(state):
        return False

    def fake_should_execute_calculation(state):
        return False

    def fake_build_prompt_context(state):
        execution_order.append("build_prompt_context")

        state.memory_context = "测试记忆"
        state.knowledge_context = "测试教材"
        state.calculation_context = "测试计算结果"

        return state

    async def fake_generate_solution_draft(
        state,
        *,
        generator,
    ):
        execution_order.append(
            "generate_solution_draft"
        )

        assert generator is expected_generator
        assert state.memory_context == "测试记忆"
        assert state.knowledge_context == "测试教材"
        assert state.calculation_context == "测试计算结果"

        state.solution_draft = SolutionDraft(
            steps=[
                SolutionStep(
                    step_id=1,
                    description="计算导数",
                    expression_before="x**2",
                    expression_after="2*x",
                    justification="幂函数求导公式",
                    verification_type="calculation",
                    variable="x",
                    operation="differentiate",
                )
            ],
            final_answer="导数为 2*x。",
        )

        return state

    async def fake_verify_solution_draft(
        state,
        *,
        verifier,
    ):
        """
        模拟确定性步骤验证节点。

        当前测试只验证工作流顺序和依赖传递，
        不调用真实 SymPy。
        """
        execution_order.append(
            "verify_solution_draft"
        )

        assert verifier is expected_calculation_verifier
        assert state.solution_draft is not None

        return state

    def fake_render_solution_draft_node(state):
        execution_order.append(
            "render_solution_draft"
        )

        assert state.solution_draft is not None

        state.structured_answer_markdown = (
            "## 最终答案\n\n"
            "导数为 2*x。\n"
        )

        return state

    def fake_build_teacher_system_prompt(
        *,
        state,
        include_memory_context=True,
    ):
        execution_order.append(
            "build_teacher_system_prompt"
        )

        return "测试 System Prompt"

    def fake_build_stage_messages(
        *,
        state,
        system_prompt,
        current_payload,
        **kwargs,
    ):
        execution_order.append(
            "build_stage_messages"
        )

        return [
            {
                "role": "system",
                "content": system_prompt,
            },
            {
                "role": "user",
                "content": current_payload,
            },
        ]

    async def fake_stream_generate_answer(
        state,
        *,
        messages,
        llm_client,
        model,
        temperature,
    ):
        execution_order.append(
            "stream_generate_answer"
        )

        assert (
            state.structured_answer_markdown
            == "## 最终答案\n\n导数为 2*x。\n"
        )

        state.final_answer = (
            state.structured_answer_markdown
        )

        yield state.structured_answer_markdown

    async def fake_persist_conversation(state):
        execution_order.append(
            "persist_conversation"
        )

        state.conversation_persisted = True
        return state

    async def fake_verify_solution_with_agent(
        state,
        *,
        verifier,
    ):
        """
        模拟 Verification Agent 返回 approved。
        """
        execution_order.append(
            "verify_solution_with_agent"
        )

        assert (
            verifier
            is expected_solution_verification_agent
        )

        assert state.solution_draft is not None

        state.solution_verification_report = (
            SolutionVerificationReport(
                decision="approved",
                issues=[],
                summary="测试审查通过。",
            )
        )

        return state

    async def forbidden_revise_solution_draft(
        state,
        *,
        reviser,
    ):
        """
        approved 路径不允许进入 Revision。

        如果调用到这里，说明 workflow 的分支条件有误。
        """
        raise AssertionError(
            "approved 路径不应执行 revise_solution_draft"
        )

    monkeypatch.setattr(
        workflow_module,
        "revise_solution_draft",
        forbidden_revise_solution_draft,
    )

    monkeypatch.setattr(
        workflow_module,
        "plan_question",
        fake_plan_question,
    )

    monkeypatch.setattr(
        workflow_module,
        "load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        workflow_module,
        "should_retrieve_context",
        fake_should_retrieve_context,
    )

    monkeypatch.setattr(
        workflow_module,
        "should_execute_calculation",
        fake_should_execute_calculation,
    )

    monkeypatch.setattr(
        workflow_module,
        "build_prompt_context",
        fake_build_prompt_context,
    )

    monkeypatch.setattr(
        workflow_module,
        "generate_solution_draft",
        fake_generate_solution_draft,
    )

    monkeypatch.setattr(
        workflow_module,
        "verify_solution_draft",
        fake_verify_solution_draft,
    )

    monkeypatch.setattr(
        workflow_module,
        "render_solution_draft_node",
        fake_render_solution_draft_node,
    )

    monkeypatch.setattr(
        workflow_module,
        "build_teacher_system_prompt",
        fake_build_teacher_system_prompt,
    )

    from agent import conversation_context

    monkeypatch.setattr(
        conversation_context,
        "build_stage_messages",
        fake_build_stage_messages,
    )

    monkeypatch.setattr(
        workflow_module,
        "stream_generate_answer",
        fake_stream_generate_answer,
    )

    monkeypatch.setattr(
        workflow_module,
        "persist_conversation",
        fake_persist_conversation,
    )

    monkeypatch.setattr(
        workflow_module,
        "verify_solution_with_agent",
        fake_verify_solution_with_agent,
    )

    chunks = [
        content
        async for content in workflow_module.run_agent_stream(
            username="student_a",
            question="物体以 10 m/s 匀速运动 5 s，求位移",
            subject="physics",
            model="test-model",
            temperature=0.2,
            db=object(),
            vector_store=None,
            llm_client=object(),
            question_planner=object(),
            math_task_extractor=object(),
            solution_draft_generator=expected_generator,
            calculation_step_verifier=expected_calculation_verifier,
            solution_verification_agent=expected_solution_verification_agent,
            solution_revision_agent=expected_solution_revision_agent,
            physics_modeler=expected_physics_modeler,
        )
    ]

    assert chunks == [
        "## 最终答案\n\n导数为 2*x。\n"
    ]

    expected_execution_order = [
        "load_context",
        "plan_question",
        "build_prompt_context",
        "generate_solution_draft",
        "verify_solution_draft",
        "verify_solution_with_agent",
        "render_solution_draft",
        "stream_generate_answer",
        "persist_conversation",
    ]
    
    assert execution_order == expected_execution_order, (
        f"\n实际执行顺序：{execution_order}"
        f"\n预期执行顺序：{expected_execution_order}"
    )
