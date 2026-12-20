from types import SimpleNamespace

from agent.conversation_context import freeze_conversation_context
from agent.planners.openai_planner import OpenAIQuestionPlanner
from agent.conversation_context import build_stage_messages
from agent.schemas import AgentState, SolutionDraft, SolutionStep
from services.token_budget import ContextBudgetExceeded
import pytest


def _assert_request_contains(messages, marker: str) -> None:
    assert marker in "\n".join(item["content"] for item in messages)


class _CapturingCompletions:
    def __init__(self, content: str):
        self.content = content
        self.arguments = None

    async def create(self, **kwargs):
        self.arguments = kwargs
        return SimpleNamespace(
            choices=[
                SimpleNamespace(
                    finish_reason="stop",
                    message=SimpleNamespace(content=self.content),
                )
            ]
        )


def _client(content: str):
    completions = _CapturingCompletions(content)
    return SimpleNamespace(
        chat=SimpleNamespace(completions=completions),
        completions=completions,
    )


async def test_planner_sdk_messages_include_frozen_history_as_messages():
    history = [
        {"role": "user", "content": "SYNTHETIC_ORIGINAL_QUESTION", "id": "m1", "version": 3, "sequence_number": 1, "status": "completed"},
        {"role": "assistant", "content": "SYNTHETIC_PRIOR_ANSWER", "id": "m2", "version": 2, "sequence_number": 2, "status": "completed"},
    ]
    state = AgentState(question="继续第二问", user_id="test-user", history=history)
    state.conversation_context_snapshot = freeze_conversation_context(state)
    state.history[0]["content"] = "MUTATED_AFTER_SNAPSHOT"
    client = _client('{"question_type":"other"}')

    await OpenAIQuestionPlanner(client=client, model="offline-test").plan(
        question=state.question,
        subject="math",
        conversation_state=state,
    )

    messages = client.completions.arguments["messages"]
    assert [(item["role"], item["content"]) for item in messages[-3:]] == [
        ("user", "SYNTHETIC_ORIGINAL_QUESTION"),
        ("assistant", "SYNTHETIC_PRIOR_ANSWER"),
        ("user", "继续第二问"),
    ]
    assert all(set(item) == {"role", "content"} for item in messages)


async def test_solution_generator_sdk_messages_include_history_and_stage_payload():
    from agent.solvers.openai_solution_generator import OpenAISolutionDraftGenerator

    state = AgentState(
        question="我是谁？",
        user_id="test-user",
        history=[
            {"role": "user", "content": "SYNTHETIC_I_AM_PROJECT_AUTHOR", "id": "u1", "version": 1, "sequence_number": 1, "status": "completed"},
            {"role": "assistant", "content": "先前回答", "id": "a1", "version": 1, "sequence_number": 2, "status": "completed"},
        ],
    )
    state.conversation_context_snapshot = freeze_conversation_context(state)
    draft_json = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="基于已有上下文回答",
                justification="引用本轮对话事实",
            )
        ],
        final_answer="基于上下文的测试回答",
    ).model_dump_json()
    client = _client(draft_json)

    await OpenAISolutionDraftGenerator(client=client, model="offline-test").generate(
        question=state.question,
        subject="math",
        education_stage=None,
        memory_context="",
        knowledge_context="",
        physics_model_context="",
        calculation_context="",
        conversation_state=state,
    )

    messages = client.completions.arguments["messages"]
    _assert_request_contains(messages, "SYNTHETIC_I_AM_PROJECT_AUTHOR")
    _assert_request_contains(messages, "我是谁？")
    assert [item["role"] for item in messages[-3:]] == [
        "user", "assistant", "user"
    ]
    assert all(set(item) == {"role", "content"} for item in messages)


async def test_solution_generator_sends_and_budgets_all_stage_material():
    from agent.solvers.openai_solution_generator import OpenAISolutionDraftGenerator

    state = AgentState(
        question="综合题",
        user_id="test-user",
        memories=["SYNTHETIC_LONG_TERM_MEMORY"],
    )
    state.conversation_context_snapshot = freeze_conversation_context(state)
    client = _client(
        SolutionDraft(
            steps=[SolutionStep(step_id=1, description="步骤", justification="依据")],
            final_answer="答案",
        ).model_dump_json()
    )

    await OpenAISolutionDraftGenerator(client=client, model="offline-test").generate(
        question="综合题",
        subject="math",
        education_stage=None,
        memory_context="",  # snapshot memory must be sent by the shared builder
        knowledge_context="SYNTHETIC_TEXTBOOK_MATERIAL",
        physics_model_context="SYNTHETIC_PHYSICS_RESULT",
        calculation_context="SYNTHETIC_CALCULATION_RESULT",
        conversation_state=state,
    )

    messages = client.completions.arguments["messages"]
    body = "\n".join(item["content"] for item in messages)
    for marker in (
        "SYNTHETIC_LONG_TERM_MEMORY",
        "SYNTHETIC_TEXTBOOK_MATERIAL",
        "SYNTHETIC_PHYSICS_RESULT",
        "SYNTHETIC_CALCULATION_RESULT",
    ):
        assert body.count(marker) == 1
    assert all(set(item) == {"role", "content"} for item in messages)


async def test_runtime_adapter_unknown_history_version_does_not_drop_known_pin():
    from uuid import UUID

    from agent.runtime_adapter import build_history_messages
    from services.runtime_context_repository import RuntimePinnedMemory, RuntimeTurn

    unknown_version_turn = RuntimeTurn(
        user_message=SimpleNamespace(
            role="user", content="原问题", id=UUID("11111111-1111-4111-8111-111111111111"),
            sequence_number=1, status="completed",
        ),
        assistant_message=SimpleNamespace(
            role="assistant", content="SYNTHETIC_OLD_PIN_TEXT",
            id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
            sequence_number=2, status="completed",
        ),
    )
    pin = RuntimePinnedMemory(
        id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
        conversation_id=UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
        message_id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
        message_version=2,
        message_content="SYNTHETIC_KNOWN_PIN_TEXT",
        version=1,
    )
    state = AgentState(
        question="继续",
        user_id="test-user",
        history=build_history_messages((unknown_version_turn,)),
        runtime_context=SimpleNamespace(pin=pin),
    )
    state.conversation_context_snapshot = freeze_conversation_context(state)

    messages = build_stage_messages(
        state=state,
        system_prompt="teacher rules",
        current_payload=state.question,
    )
    body = "\n".join(item["content"] for item in messages)
    assert "SYNTHETIC_OLD_PIN_TEXT" in body
    assert "SYNTHETIC_KNOWN_PIN_TEXT" in body


def test_t6_pin_is_in_final_request_or_the_identity_assertion_fails():
    from uuid import UUID

    from services.runtime_context_repository import RuntimePinnedMemory

    pin = RuntimePinnedMemory(
        id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
        conversation_id=UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
        message_id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
        message_version=2,
        message_content="SYNTHETIC_PIN_SOURCE_CONTENT",
        version=1,
    )
    state = AgentState(
        question="继续",
        user_id="test-user",
        history=[
            {
                "role": "user",
                "content": "Pin 对应的问题",
                "id": "u1",
                "version": 1,
                "sequence_number": 1,
                "status": "completed",
            },
            {
                "role": "assistant",
                "content": pin.message_content,
                "id": str(pin.message_id),
                "version": pin.message_version,
                "sequence_number": 2,
                "status": "completed",
            },
        ],
        runtime_context=SimpleNamespace(pin=pin),
    )
    state.conversation_context_snapshot = freeze_conversation_context(state)

    messages = build_stage_messages(
        state=state,
        system_prompt="teacher rules",
        current_payload=state.question,
    )
    joined = "\n".join(item["content"] for item in messages)
    assert joined.count(pin.message_content) == 1
    _assert_request_contains(messages, pin.message_content)

    # The previous self-assertion was not a real counterexample; the actual
    # unknown-version Runtime adapter path is covered above.


def test_stage_builder_rejects_oversized_complete_payload_before_sdk_call():
    state = AgentState(question="q", user_id="test-user")
    state.conversation_context_snapshot = freeze_conversation_context(state)

    with pytest.raises(ContextBudgetExceeded):
        build_stage_messages(
            state=state,
            system_prompt="stage system",
            current_payload="x" * 250_000,
        )


def test_stage_builder_budgets_additional_context_before_sdk_call():
    state = AgentState(question="q", user_id="test-user")
    state.conversation_context_snapshot = freeze_conversation_context(state)

    with pytest.raises(ContextBudgetExceeded):
        build_stage_messages(
            state=state,
            system_prompt="stage system",
            current_payload="q",
            additional_contexts={"教材资料": "x" * 250_000},
        )


async def test_workflow_propagates_planner_budget_rejection_before_later_stages(monkeypatch):
    import agent.workflow as workflow

    state = AgentState(question="synthetic question", user_id="test-user")
    retrieval_calls = 0

    async def context_loader(current):
        return current

    async def planner_rejects(**kwargs):
        raise ContextBudgetExceeded("synthetic planner budget rejection")

    async def retrieval_must_not_run(current):
        nonlocal retrieval_calls
        retrieval_calls += 1
        return current

    monkeypatch.setattr(workflow, "plan_question", planner_rejects)

    async def consume():
        async for _ in workflow.run_agent_core_stream(
            state=state,
            context_loader=context_loader,
            memory_retrieval_loader=retrieval_must_not_run,
            model="offline-test",
            temperature=0.0,
            vector_store=None,
            llm_client=object(),
            question_planner=object(),
            math_task_extractor=object(),
            physics_modeler=object(),
            solution_draft_generator=object(),
            calculation_step_verifier=object(),
            solution_verification_agent=object(),
            solution_revision_agent=object(),
        ):
            pass

    with pytest.raises(ContextBudgetExceeded):
        await consume()
    assert retrieval_calls == 0


async def test_workflow_keeps_initial_history_snapshot_across_planner_await(monkeypatch):
    import asyncio
    import agent.workflow as workflow
    from uuid import UUID

    from services.runtime_context_repository import RuntimeRetrievalCandidate

    state = AgentState(
        question="继续",
        user_id="test-user",
        history=[
            {
                "role": "user",
                "content": "SYNTHETIC_FROZEN_HISTORY",
                "id": "history-u",
                "version": 1,
                "sequence_number": 1,
                "status": "completed",
            },
            {
                "role": "assistant",
                "content": "SYNTHETIC_FROZEN_ANSWER",
                "id": "history-a",
                "version": 1,
                "sequence_number": 2,
                "status": "completed",
            },
        ],
    )
    planner_entered = asyncio.Event()
    planner_release = asyncio.Event()
    captured = {}

    async def context_loader(current):
        return current

    async def barrier_planner(**kwargs):
        planner_entered.set()
        await planner_release.wait()
        current = kwargs["state"]
        current.plan = SimpleNamespace(
            question_type="other",
            needs_retrieval=False,
            needs_calculation=False,
            confidence=1.0,
        )
        return current

    async def retrieval_loader(current):
        current.runtime_retrieval_candidates = [
            RuntimeRetrievalCandidate(
                kind="segment_summary",
                id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
                content="SYNTHETIC_AUTHORIZED_RETRIEVAL",
                score=0.9,
            )
        ]
        return current

    monkeypatch.setattr(workflow, "plan_question", barrier_planner)
    monkeypatch.setattr(workflow, "should_retrieve_context", lambda current: False)
    monkeypatch.setattr(workflow, "should_execute_calculation", lambda current: False)
    async def noop_stage(current, **kwargs):
        return current

    monkeypatch.setattr(workflow, "generate_solution_draft", noop_stage)
    monkeypatch.setattr(workflow, "verify_solution_draft", noop_stage)
    monkeypatch.setattr(workflow, "verify_solution_with_agent", noop_stage)

    async def capture_stream(**kwargs):
        captured["messages"] = kwargs["messages"]
        yield "offline answer"

    monkeypatch.setattr(workflow, "stream_generate_answer", capture_stream)

    async def consume():
        return [
            item async for item in workflow.run_agent_core_stream(
                state=state,
                context_loader=context_loader,
                memory_retrieval_loader=retrieval_loader,
                model="offline-test",
                temperature=0.0,
                vector_store=None,
                llm_client=object(),
                question_planner=object(),
                math_task_extractor=object(),
                physics_modeler=object(),
                solution_draft_generator=object(),
                calculation_step_verifier=object(),
                solution_verification_agent=object(),
                solution_revision_agent=object(),
            )
        ]

    task = asyncio.create_task(consume())
    await planner_entered.wait()
    state.history[0]["content"] = "SYNTHETIC_MUTATED_HISTORY"
    planner_release.set()
    assert await task == ["offline answer"]

    body = "\n".join(item["content"] for item in captured["messages"])
    assert "SYNTHETIC_FROZEN_HISTORY" in body
    assert "SYNTHETIC_FROZEN_ANSWER" in body
    assert "SYNTHETIC_AUTHORIZED_RETRIEVAL" in body
    assert "SYNTHETIC_MUTATED_HISTORY" not in body


async def test_interleaved_workflows_keep_request_contexts_isolated(monkeypatch):
    import asyncio
    import agent.workflow as workflow
    from uuid import UUID

    from services.runtime_context_repository import RuntimeRetrievalCandidate

    states = {
        name: AgentState(
            question=f"question-{name}",
            user_id=f"user-{name}",
            history=[
                {"role": "user", "content": f"SYNTHETIC_{name}_SOURCE", "id": f"u-{name}", "version": 1, "sequence_number": 1, "status": "completed"},
                {"role": "assistant", "content": f"answer-{name}", "id": f"a-{name}", "version": 1, "sequence_number": 2, "status": "completed"},
            ],
        )
        for name in ("A", "B")
    }
    planner_entered = {name: asyncio.Event() for name in states}
    planner_release = asyncio.Event()
    captured = {}

    async def context_loader(current):
        return current

    async def barrier_planner(**kwargs):
        current = kwargs["state"]
        name = current.user_id[-1]
        planner_entered[name].set()
        await planner_release.wait()
        current.plan = SimpleNamespace(
            question_type="other",
            needs_retrieval=False,
            needs_calculation=False,
            confidence=1.0,
        )
        return current

    async def retrieval_loader(current):
        name = current.user_id[-1]
        suffix = "a" if name == "A" else "b"
        current.runtime_retrieval_candidates = [
            RuntimeRetrievalCandidate(
                kind="segment_summary",
                id=UUID(f"{suffix * 8}-{suffix * 4}-4{suffix * 3}-8{suffix * 3}-{suffix * 12}"),
                content=f"SYNTHETIC_{name}_RETRIEVAL",
                score=0.9,
            )
        ]
        return current

    monkeypatch.setattr(workflow, "plan_question", barrier_planner)
    monkeypatch.setattr(workflow, "should_retrieve_context", lambda current: False)
    monkeypatch.setattr(workflow, "should_execute_calculation", lambda current: False)

    async def noop_stage(current, **kwargs):
        return current

    monkeypatch.setattr(workflow, "generate_solution_draft", noop_stage)
    monkeypatch.setattr(workflow, "verify_solution_draft", noop_stage)
    monkeypatch.setattr(workflow, "verify_solution_with_agent", noop_stage)

    async def capture_stream(**kwargs):
        captured[kwargs["state"].user_id] = kwargs["messages"]
        yield "offline answer"

    monkeypatch.setattr(workflow, "stream_generate_answer", capture_stream)

    async def consume(name):
        state = states[name]
        return [
            item async for item in workflow.run_agent_core_stream(
                state=state,
                context_loader=context_loader,
                memory_retrieval_loader=retrieval_loader,
                model="offline-test",
                temperature=0.0,
                vector_store=None,
                llm_client=object(),
                question_planner=object(),
                math_task_extractor=object(),
                physics_modeler=object(),
                solution_draft_generator=object(),
                calculation_step_verifier=object(),
                solution_verification_agent=object(),
                solution_revision_agent=object(),
            )
        ]

    tasks = [asyncio.create_task(consume(name)) for name in states]
    await asyncio.gather(*(event.wait() for event in planner_entered.values()))
    states["A"].history[0]["content"] = "SYNTHETIC_A_MUTATED"
    states["B"].history[0]["content"] = "SYNTHETIC_B_MUTATED"
    planner_release.set()
    assert await asyncio.gather(*tasks) == [["offline answer"], ["offline answer"]]

    for name in states:
        body = "\n".join(item["content"] for item in captured[f"user-{name}"])
        assert f"SYNTHETIC_{name}_SOURCE" in body
        assert f"SYNTHETIC_{name}_RETRIEVAL" in body
        other = "B" if name == "A" else "A"
        assert f"SYNTHETIC_{other}_SOURCE" not in body
        assert f"SYNTHETIC_{other}_RETRIEVAL" not in body
        assert f"SYNTHETIC_{name}_MUTATED" not in body


async def test_all_context_aware_stage_clients_send_frozen_history():
    from agent.extractors.openai_math_extractor import OpenAIMathTaskExtractor
    from agent.modelers.openai_physics_modeler import OpenAIPhysicsModeler
    from agent.planners.openai_planner import OpenAIQuestionPlanner
    from agent.revisers.openai_solution_reviser import OpenAISolutionRevisionAgent
    from agent.schemas import (
        DeterministicVerificationReport,
        SolutionVerificationReport,
        VerificationIssue,
    )
    from agent.solvers.openai_solution_generator import OpenAISolutionDraftGenerator
    from agent.verifiers.openai_solution_verifier import OpenAISolutionVerificationAgent

    state = AgentState(
        question="继续求解",
        user_id="test-user",
        subject="math",
        history=[
            {"role": "user", "content": "SYNTHETIC_SHARED_SOURCE", "id": "u", "version": 1, "sequence_number": 1, "status": "completed"},
            {"role": "assistant", "content": "前序回答", "id": "a", "version": 1, "sequence_number": 2, "status": "completed"},
        ],
    )
    state.conversation_context_snapshot = freeze_conversation_context(state)

    draft = SolutionDraft(
        steps=[SolutionStep(step_id=1, description="步骤", justification="依据")],
        final_answer="答案",
    )
    draft_json = draft.model_dump_json()
    contexts = []

    planner_client = _client('{"question_type":"other"}')
    await OpenAIQuestionPlanner(client=planner_client, model="offline-test").plan(
        question=state.question, subject="math", conversation_state=state
    )
    contexts.append(planner_client.completions.arguments["messages"])

    math_client = _client(
        '{"operation":"simplify","expression":"x+x","variable":"x",'
        '"right_expression":"0","lower_bound":null,"upper_bound":null,"limit_point":null}'
    )
    await OpenAIMathTaskExtractor(client=math_client, model="offline-test").extract(
        question=state.question, subject="math", conversation_state=state
    )
    contexts.append(math_client.completions.arguments["messages"])

    physics_client = _client(
        '{"known_quantities":[{"name":"distance","symbol":"s","value":"120","unit":"km"},'
        '{"name":"time","symbol":"t","value":"2","unit":"h"}],'
        '"target_quantity":{"name":"speed","symbol":"v","value":null,"unit":"km/h"},'
        '"law_name":"average speed","law_expression":"v = s / t",'
        '"applicability_reason":"给定路程与时间","substitution_expression":"v = 120 / 2",'
        '"calculation_expression":"120 / 2"}'
    )
    await OpenAIPhysicsModeler(client=physics_client, model="offline-test").model(
        question=state.question,
        education_stage=None,
        knowledge_context="SYNTHETIC_PHYSICS_SOURCE",
        conversation_state=state,
    )
    contexts.append(physics_client.completions.arguments["messages"])

    generator_client = _client(draft_json)
    await OpenAISolutionDraftGenerator(client=generator_client, model="offline-test").generate(
        question=state.question,
        subject="math",
        education_stage=None,
        memory_context="",
        knowledge_context="",
        physics_model_context="",
        calculation_context="",
        conversation_state=state,
    )
    contexts.append(generator_client.completions.arguments["messages"])

    verifier_client = _client('{"decision":"approved","issues":[],"summary":"ok"}')
    await OpenAISolutionVerificationAgent(client=verifier_client, model="offline-test").verify(
        question=state.question,
        subject="math",
        education_stage=None,
        solution_draft=draft,
        deterministic_report=DeterministicVerificationReport(results=[]),
        knowledge_context="",
        conversation_state=state,
    )
    contexts.append(verifier_client.completions.arguments["messages"])

    revision_client = _client(draft_json)
    await OpenAISolutionRevisionAgent(client=revision_client, model="offline-test").revise(
        question=state.question,
        subject="math",
        education_stage=None,
        solution_draft=draft,
        verification_report=SolutionVerificationReport(
            decision="revision_required",
            issues=[VerificationIssue(step_id=1, issue_type="formula", message="需补充", suggestion="说明依据")],
            summary="需要修正",
        ),
        deterministic_report=None,
        knowledge_context="",
        conversation_state=state,
    )
    contexts.append(revision_client.completions.arguments["messages"])

    assert len(contexts) == 6
    for messages in contexts:
        body = "\n".join(item["content"] for item in messages)
        assert "SYNTHETIC_SHARED_SOURCE" in body
        assert all(set(item) == {"role", "content"} for item in messages)


async def test_actual_generator_counterprobe_detects_omitted_context_at_sdk_boundary(monkeypatch):
    from agent.solvers import openai_solution_generator as generator_module
    from agent.solvers.openai_solution_generator import OpenAISolutionDraftGenerator

    state = AgentState(
        question="我是谁？",
        user_id="test-user",
        history=[
            {"role": "user", "content": "SYNTHETIC_COUNTERPROBE_SOURCE", "id": "u", "version": 1, "sequence_number": 1, "status": "completed"},
            {"role": "assistant", "content": "answer", "id": "a", "version": 1, "sequence_number": 2, "status": "completed"},
        ],
    )
    state.conversation_context_snapshot = freeze_conversation_context(state)
    client = _client(
        SolutionDraft(
            steps=[SolutionStep(step_id=1, description="步骤", justification="依据")],
            final_answer="答案",
        ).model_dump_json()
    )

    # Deliberately break the real assembly seam, then execute the production
    # generator and inspect its actual SDK request (not a hand-built message).
    def omit_snapshot(**kwargs):
        return [
            {"role": "system", "content": kwargs["system_prompt"]},
            {"role": "user", "content": kwargs["current_payload"]},
        ]

    monkeypatch.setattr(generator_module, "build_stage_messages", omit_snapshot)
    await OpenAISolutionDraftGenerator(client=client, model="offline-test").generate(
        question=state.question,
        subject="math",
        education_stage=None,
        memory_context="",
        knowledge_context="",
        physics_model_context="",
        calculation_context="",
        conversation_state=state,
    )

    actual_messages = client.completions.arguments["messages"]
    with pytest.raises(AssertionError):
        _assert_request_contains(actual_messages, "SYNTHETIC_COUNTERPROBE_SOURCE")
