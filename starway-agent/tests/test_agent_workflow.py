"""
教学 Agent 工作流编排测试。

测试使用 Fake 节点、Fake SolutionDraftGenerator
和 Fake LLM，不连接数据库、Redis、Chroma
或真实模型。

主要验证：

1. 问题规划、上下文加载和条件检索正确执行；
2. 结构化解答成功时优先输出 Markdown；
3. 结构化解答成功时不会重复调用旧模型；
4. 结构化解答失败时回退到旧模型；
5. 生成结束后会保存对话。
6. 核心工作流保留调用方身份和请求标识；
7. 核心工作流不负责旧对话持久化；
8. 核心错误向上抛出，旧入口保持兼容。
"""
import ast  # 静态检查核心工作流的导入方向。
from pathlib import Path
from uuid import UUID  # 为记忆候选构造稳定、合法的唯一标识。

import pytest
from agent import vision_context  # 纯领域模块，核心工作流只依赖它。
from agent.workflow import (
    AgentAnswerGenerationError,
    run_agent_core_stream,
    run_agent_stream,
)
from agent.schemas import (
     AgentState,
     QuestionPlan,
     CalculationTask,
     SolutionDraft,
     SolutionStep,
     SolutionVerificationReport,
     VerificationIssue,
     SubjectType,
     EducationStage,
     PhysicsModel,
     PhysicsQuantity,
     AgentExecutionTrace,
     )
from agent.vision_context import VISION_EVIDENCE_RULES
from agent.solvers.base import SolutionDraftGenerationError
from agent.verifiers.base import CalculationVerificationOutcome
from agent.modelers.base import PhysicsModelingError
from services.runtime_context_repository import RuntimeRetrievalCandidate  # 模拟 Runtime 加载的结构化记忆结果。

class FakeMathTaskExtractor:
    """
    工作流测试使用的数学任务提取器。
    """

    async def extract(
        self,
        *,
        question: str,
        subject:SubjectType,
        conversation_state=None,
    ) -> CalculationTask:
        return CalculationTask(
            operation="differentiate",
            expression="x**3 + 2*x",
            variable="x",
        )

class FakeQuestionPlanner:
    """
    返回固定计划的假问题规划器。
    """

    async def plan(
        self,
        *,
        subject:SubjectType,
        question: str,
        conversation_state=None,
    ) -> QuestionPlan:
        return QuestionPlan(
            question_type="concept",
            knowledge_points=["测试知识点"],
            needs_retrieval=True,
            retrieval_target="concept",
            needs_calculation=False,
            needs_verification=True,
            confidence=0.9,
            reason="测试计划",
        )

class NoRetrievalQuestionPlanner:
    """
    返回不需要知识库检索的固定计划。

    用于只关注后续 Agent 路由行为的测试，
    避免测试意外进入真实 RAG 分支。
    """

    async def plan(
        self,
        *,
        question: str,
        subject:SubjectType,
        conversation_state=None,
    ) -> QuestionPlan:
        """
        返回无需检索和预计算的测试计划。
        """
        return QuestionPlan(
            question_type="calculation",
            knowledge_points=["求导"],
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=False,
            needs_verification=True,
            confidence=0.9,
            reason="测试 Verification Agent 回退路径",
        )

class FakeSolutionDraftGenerator:
    """
    返回固定结构化解答草稿的假生成器。

    用于验证结构化解答成功时，
    工作流不会重复调用旧的自由文本模型。
    """

    async def generate(
        self,
        *,
        question: str,
        subject:SubjectType,
        education_stage:EducationStage,
        memory_context: str,
        knowledge_context: str,
        physics_model_context: str,
        calculation_context: str,
        conversation_state=None,
    ) -> SolutionDraft:
        """
        返回符合 SolutionDraft Schema 的固定结果。
        """
        return SolutionDraft(
                steps=[
                    SolutionStep(
                        step_id=1,
                        description="计算测试表达式",
                        expression_before="x**2",
                        expression_after="2*x",
                        justification="幂函数求导公式",
                        verification_type="calculation",
                        operation="differentiate",
                        variable="x",
                    )
                ],
                final_answer="导数为 2*x。",
            )

class FailingSolutionDraftGenerator:
    """
    模拟结构化解答草稿生成失败。

    用于验证失败后会回退到原有自由文本模型。
    """

    async def generate(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage:EducationStage,
        memory_context: str,
        knowledge_context: str,
        physics_model_context: str,
        calculation_context: str,
        conversation_state=None,
    ) -> SolutionDraft:
        """
        抛出可降级的结构化生成异常。
        """
        raise SolutionDraftGenerationError(
            "测试中的结构化解答生成失败"
        )

class FakeLLMClient:
    """
    返回固定文本片段并记录调用次数的假模型客户端。
    """

    def __init__(self) -> None:
        """
        初始化旧自由文本模型的调用计数。
        """
        self.call_count = 0

    async def stream_chat(
        self,
        *,
        messages,
        model,
        temperature,
    ):
        """
        记录模型调用，并返回固定文本片段。
        """
        self.call_count += 1

        yield "第一段"
        yield "第二段"

class FailingLLMClient:
    """
    输出一个片段后模拟最终回答模型中断。

    先输出片段再失败，可以验证核心工作流
    不会把部分回答错误地当成完整回答。
    """

    async def stream_chat(
        self,
        *,
        messages,
        model,
        temperature,
    ):
        yield "未完成的回答"

        raise RuntimeError(
            "测试中的模型流式生成失败"
        )

class FakeCalculationStepVerifier:
    """
    固定返回计算验证通过的假验证器。
    """

    def __init__(self) -> None:
        """
        初始化验证调用次数。
        """
        self.call_count = 0

    async def verify(
        self,
        *,
        task,
        claimed_expression: str,
    ) -> CalculationVerificationOutcome:
        """
        返回与草稿结果一致的确定性验证结果。
        """
        self.call_count += 1

        return CalculationVerificationOutcome(
            matched=True,
            computed_expression=claimed_expression,
        )

class FailingMatchCalculationStepVerifier:
    """
    固定返回数学结果不一致的假验证器。
    """

    async def verify(
        self,
        *,
        task,
        claimed_expression: str,
    ) -> CalculationVerificationOutcome:
        """
        模拟确定性工具发现草稿计算错误。
        """
        return CalculationVerificationOutcome(
            matched=False,
            computed_expression="正确的工具结果",
        )

class FakeSolutionVerificationAgent:
    """
    固定返回 approved 的 Verification Agent。
    """

    def __init__(self) -> None:
        self.call_count = 0

    async def verify(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionVerificationReport:
        """
        模拟结构化答案通过完整语义审查。
        """
        self.call_count += 1

        return SolutionVerificationReport(
            decision="approved",
            issues=[],
            summary="当前结构化答案通过审查。",
        )

class FakeSolutionRevisionAgent:
    """
    模拟成功执行一次定向 Revision。
    """

    def __init__(self) -> None:
        self.call_count = 0

    async def revise(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        verification_report,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionDraft:
        """
        返回已经修正公式依据的 SolutionDraft。
        """
        self.received_subject = None
        self.received_education_stage = None
        self.call_count += 1

        return SolutionDraft(
            steps=[
                SolutionStep(
                    step_id=1,
                    description="计算测试表达式",
                    expression_before="x**2",
                    expression_after="2*x",
                    justification="幂函数求导公式",
                    verification_type="calculation",
                    operation="differentiate",
                    variable="x",
                )
            ],
            final_answer="导数为 2*x。",
        )

class RevisionRequiredSolutionVerificationAgent:
    """
    固定要求修正的 Verification Agent。
    """

    def __init__(self):
        self.call_count = 0
    async def verify(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionVerificationReport:
        """
        模拟发现公式层面问题。
        """
        self.call_count+=1
        return SolutionVerificationReport(
            decision="revision_required",
            issues=[
                VerificationIssue(
                    step_id=1,
                    issue_type="formula",
                    message="公式依据需要修正",
                    suggestion="补充正确的幂函数求导依据",
                )
            ],
            summary="当前答案需要修正。",
        )

class RevisionThenApprovedSolutionVerificationAgent:
    """
    第一次要求 Revision，
    第二次批准修正后的答案。
    """

    def __init__(self) -> None:
        self.call_count = 0

    async def verify(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionVerificationReport:
        """
        根据调用次数返回不同验证结果。
        """
        self.call_count += 1

        if self.call_count == 1:
            return SolutionVerificationReport(
                decision="revision_required",
                issues=[
                    VerificationIssue(
                        step_id=1,
                        issue_type="formula",
                        message="公式依据错误",
                        suggestion=(
                            "将依据修改为幂函数求导公式"
                        ),
                    )
                ],
                summary="当前答案需要修正。",
            )

        return SolutionVerificationReport(
            decision="approved",
            issues=[],
            summary="修正后的答案通过审查。",
        )

def build_average_speed_physics_model(
    *,
    calculation_expression: str | None = "120 / 2",
) -> PhysicsModel:
    """
    构造 Workflow 测试使用的平均速度模型。

    calculation_expression=None 用于模拟：
    PhysicsModel 已建立，
    但当前没有安全可执行数学任务的能力边界。
    """
    return PhysicsModel(
        known_quantities=[
            PhysicsQuantity(
                name="distance",
                symbol="s",
                value="120",
                unit="km",
            ),
            PhysicsQuantity(
                name="time",
                symbol="t",
                value="2",
                unit="h",
            ),
        ],
        target_quantity=PhysicsQuantity(
            name="average_speed",
            symbol="v",
            value=None,
            unit="km/h",
        ),
        law_name="average speed definition",
        law_expression="v = s / t",
        applicability_reason=(
            "已知总路程和总时间，"
            "可以使用平均速度定义。"
        ),
        substitution_expression="v = 120 / 2",
        calculation_expression=(
            calculation_expression
        ),
    )


class FakePhysicsModeler:
    """
    返回固定 PhysicsModel 的可观察 Fake。
    """

    def __init__(
        self,
        physics_model: PhysicsModel | None,
    ):
        self.physics_model = physics_model
        self.call_count = 0

    async def model(
        self,
        *,
        question: str,
        education_stage,
        knowledge_context: str,
        conversation_state=None,
    ) -> PhysicsModel | None:
        self.call_count += 1
        return self.physics_model


class FailingPhysicsModeler:
    """
    模拟 Physics Modeling 可降级失败。
    """

    def __init__(self):
        self.call_count = 0

    async def model(
        self,
        *,
        question: str,
        education_stage,
        knowledge_context: str,
        conversation_state=None,
    ) -> PhysicsModel | None:
        self.call_count += 1

        raise PhysicsModelingError(
            "测试 Physics Modeling 失败"
        )


class ForbiddenPhysicsModeler:
    """
    当前测试中 Physics Modeler 不允许被调用。
    """

    async def model(
        self,
        *,
        question: str,
        education_stage,
        knowledge_context: str,
        conversation_state=None,
    ) -> PhysicsModel | None:
        raise AssertionError(
            "当前路径不应调用 Physics Modeler"
        )


class CountingMathTaskExtractor:
    """
    记录 Calculation Extractor 调用次数。
    """

    def __init__(self):
        self.call_count = 0

    async def extract(
        self,
        *,
        question: str,
        subject: SubjectType,
        conversation_state=None,
    ) -> CalculationTask:
        self.call_count += 1

        return CalculationTask(
            operation="simplify",
            expression="2 + 2",
            variable=None,
        )


class ForbiddenMathTaskExtractor:
    """
    当前测试中 Calculation Extractor 不允许被调用。
    """

    async def extract(
        self,
        *,
        question: str,
        subject: SubjectType,
        conversation_state=None,
    ) -> CalculationTask:
        raise AssertionError(
            "PhysicsModel 已形成任务时，"
            "不应再次调用 Calculation Extractor"
        )


class CalculationQuestionPlanner:
    """
    返回需要确定性计算、不需要 RAG 的计划。
    """

    async def plan(
        self,
        *,
        question: str,
        subject: SubjectType,
        conversation_state=None,
    ) -> QuestionPlan:
        return QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
            reason="测试计算路由",
        )

def build_core_workflow_arguments(
    *,
    state: AgentState,
    context_loader,
    llm_client,
) -> dict:
    """
    构造核心工作流测试使用的公共参数。

    使用结构化生成失败器，
    让测试稳定进入最终自由文本模型路径。
    """
    return {
        "state": state,
        "context_loader": context_loader,
        "model": "test-model",
        "temperature": 0.5,
        "vector_store": object(),
        "llm_client": llm_client,
        "question_planner": (
            NoRetrievalQuestionPlanner()
        ),
        "math_task_extractor": (
            FakeMathTaskExtractor()
        ),
        "physics_modeler": (
            ForbiddenPhysicsModeler()
        ),
        "solution_draft_generator": (
            FailingSolutionDraftGenerator()
        ),
        "calculation_step_verifier": (
            FakeCalculationStepVerifier()
        ),
        "solution_verification_agent": (
            FakeSolutionVerificationAgent()
        ),
        "solution_revision_agent": (
            FakeSolutionRevisionAgent()
        ),
    }

async def test_run_agent_core_stream_uses_injected_state_without_persisting(
    monkeypatch,
):
    """
    核心工作流应保留调用方提供的请求标识，
    只使用注入的上下文加载器，并且不持久化旧对话。
    """
    request_id = (
        "11111111-1111-4111-8111-111111111111"
    )

    state = AgentState(
        request_id=request_id,
        user_id=(
            "5332dc36-9de8-42f4-b23d-818b0c9fc790"
        ),
        question="什么是动量守恒？",
        subject="physics",
        education_stage="high",
    )

    loaded_states: list[AgentState] = []

    async def fake_context_loader(
        current_state: AgentState,
    ) -> AgentState:
        loaded_states.append(current_state)
        current_state.history = []
        current_state.memories = [
            "用户正在复习动量守恒",
        ]
        return current_state

    async def forbidden_persist_conversation(
        current_state,
    ):
        raise AssertionError(
            "核心工作流不允许写入旧 Redis 对话"
        )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        forbidden_persist_conversation,
    )

    received_chunks: list[str] = []

    async for chunk in run_agent_core_stream(
        **build_core_workflow_arguments(
            state=state,
            context_loader=fake_context_loader,
            llm_client=FakeLLMClient(),
        )
    ):
        received_chunks.append(chunk)

    assert received_chunks == [
        "第一段",
        "第二段",
    ]

    assert len(loaded_states) == 1
    assert loaded_states[0] is state
    assert loaded_states[0].request_id == request_id

    assert state.final_answer == (
        "第一段第二段"
    )


async def test_run_agent_core_stream_skips_unavailable_rag(
    monkeypatch,
):
    """
    计划需要知识库检索但 RAG 未启用时，
    工作流应安全跳过并继续生成回答。
    """
    state = AgentState(
        request_id=(
            "22222222-2222-4222-8222-222222222222"
        ),
        user_id=(
            "5332dc36-9de8-42f4-b23d-818b0c9fc790"
        ),
        question="请结合之前的记录解释牛顿第二定律。",
        subject="physics",
        education_stage="high",
    )

    async def fake_context_loader(
        current_state: AgentState,
    ) -> AgentState:
        current_state.history = []
        current_state.memories = [
            "用户正在复习牛顿第二定律",
        ]
        return current_state

    async def forbidden_retrieve_agent_context(
        **kwargs,
    ):
        raise AssertionError(
            "RAG 未启用时不应调用知识库检索节点"
        )

    monkeypatch.setattr(
        "agent.workflow.retrieve_agent_context",
        forbidden_retrieve_agent_context,
    )

    arguments = build_core_workflow_arguments(
        state=state,
        context_loader=fake_context_loader,
        llm_client=FakeLLMClient(),
    )
    arguments["vector_store"] = None
    arguments["question_planner"] = (
        FakeQuestionPlanner()
    )

    received_chunks: list[str] = []

    async for chunk in run_agent_core_stream(
        **arguments
    ):
        received_chunks.append(chunk)

    assert received_chunks == [
        "第一段",
        "第二段",
    ]
    assert state.retrieved_documents == []


@pytest.mark.asyncio
async def test_memory_retrieval_runs_after_context_loading():
    """固定 Workflow 先装载近期上下文，再执行显式记忆策略。"""
    state = AgentState(
        username="student_a",
        question="根据上次的错误帮我复习。",
    )
    calls: list[str] = []

    async def context_loader(current_state: AgentState) -> AgentState:
        calls.append("context")
        current_state.history = []
        return current_state

    async def memory_retrieval_loader(
        current_state: AgentState,
    ) -> AgentState:
        calls.append("memory")
        current_state.runtime_retrieval_candidates = [
            RuntimeRetrievalCandidate(
                kind="learning_event",
                id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
                content="candidate",
                score=0.9,
            )
        ]
        return current_state

    async for _ in run_agent_core_stream(
        **build_core_workflow_arguments(
            state=state,
            context_loader=context_loader,
            llm_client=FakeLLMClient(),
        ),
        memory_retrieval_loader=memory_retrieval_loader,
    ):
        pass

    assert calls == ["context", "memory"]
    assert len(state.runtime_retrieval_candidates) == 1
    assert state.runtime_retrieval_candidates[0].content == "candidate"

async def test_run_agent_core_stream_raises_when_final_stream_fails():
    """
    最终回答流中断时，
    核心工作流必须向上抛出明确异常。
    """
    state = AgentState(
        request_id=(
            "22222222-2222-4222-8222-222222222222"
        ),
        user_id=(
            "5332dc36-9de8-42f4-b23d-818b0c9fc790"
        ),
        question="解释机械能守恒。",
        subject="physics",
        education_stage="high",
    )

    async def fake_context_loader(
        current_state: AgentState,
    ) -> AgentState:
        current_state.history = []
        current_state.memories = []
        return current_state

    received_chunks: list[str] = []

    with pytest.raises(
        AgentAnswerGenerationError,
        match="最终回答生成失败",
    ) as exc_info:
        async for chunk in run_agent_core_stream(
            **build_core_workflow_arguments(
                state=state,
                context_loader=fake_context_loader,
                llm_client=FailingLLMClient(),
            )
        ):
            received_chunks.append(chunk)

    assert received_chunks == [
        "未完成的回答",
    ]

    assert isinstance(
        exc_info.value.__cause__,
        RuntimeError,
    )

    assert state.final_answer is None
    assert state.conversation_persisted is False

async def test_legacy_run_agent_stream_keeps_safe_failure_message(
    monkeypatch,
):
    """
    旧工作流入口应继续把最终模型异常
    转换成原有的安全提示文本。
    """
    async def fake_load_agent_context(
        state,
        db,
    ):
        state.history = []
        state.memories = []
        return state

    async def forbidden_persist_conversation(
        state,
    ):
        raise AssertionError(
            "不完整回答不允许写入旧 Redis"
        )

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        forbidden_persist_conversation,
    )

    received_chunks: list[str] = []

    async for chunk in run_agent_stream(
        username="student_a",
        question="解释机械能守恒。",
        subject="physics",
        education_stage="high",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=FailingLLMClient(),
        question_planner=(
            NoRetrievalQuestionPlanner()
        ),
        math_task_extractor=(
            FakeMathTaskExtractor()
        ),
        physics_modeler=(
            ForbiddenPhysicsModeler()
        ),
        solution_draft_generator=(
            FailingSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            FakeSolutionVerificationAgent()
        ),
        solution_revision_agent=(
            FakeSolutionRevisionAgent()
        ),
    ):
        received_chunks.append(chunk)

    assert received_chunks == [
        "未完成的回答",
        "\n\n[AI 服务暂时不可用，请稍后重试]",
    ]

async def test_run_agent_stream_executes_complete_pipeline(
    monkeypatch,
):
    """
    工作流应完成规划、加载、检索、结构化生成和保存。

    结构化解答成功时，应输出 Renderer 生成的 Markdown，
    并且不再调用旧的自由文本回答模型。
    """
    events = []

    async def fake_load_agent_context(state, db):
        events.append("load_context")
        state.history = []
        state.memories = ["测试记忆"]
        return state

    async def fake_retrieve_agent_context(
        state,
        vector_store,
        top_k,
        score_threshold,
    ):
        events.append("retrieve_context")
        return state

    async def fake_persist_conversation(state):
        events.append("persist_conversation")
        state.conversation_persisted = True
        return state

    async def fake_plan_question(state, planner):
        """
        模拟问题规划节点并记录执行顺序。
        """
        events.append("plan_question")
        state.plan = QuestionPlan(
            question_type="concept",
            needs_retrieval=True,
            retrieval_target="concept",
            needs_calculation=False,
            needs_verification=True,
            reason="工作流测试计划",
        )
        return state

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.retrieve_agent_context",
        fake_retrieve_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    monkeypatch.setattr(
        "agent.workflow.plan_question",
        fake_plan_question,
    )

    llm_client = FakeLLMClient()
    received_chunks: list[str] = []

    async for chunk in run_agent_stream(
        username="student_a",
        question="测试问题",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=llm_client,
        question_planner=FakeQuestionPlanner(),
        math_task_extractor=FakeMathTaskExtractor(),
        solution_draft_generator=FakeSolutionDraftGenerator(),
        calculation_step_verifier=FakeCalculationStepVerifier(),
        solution_verification_agent=FakeSolutionVerificationAgent(),
        solution_revision_agent=FakeSolutionRevisionAgent(),
        physics_modeler=ForbiddenPhysicsModeler(),
    ):
        received_chunks.append(chunk)

    expected_answer = (
        "## 解题过程\n\n"
        "### 第 1 步：计算测试表达式\n\n"
        "- **处理前：** `x**2`\n"
        "- **处理后：** `2*x`\n"
        "- **依据：** 幂函数求导公式\n\n"
        "## 最终答案\n\n"
        "导数为 2*x。\n"
    )

    assert "".join(received_chunks) == expected_answer

    # 结构化答案成功后，不应再次调用旧回答模型。
    assert llm_client.call_count == 0

    assert events == [
        "load_context",
        "plan_question",
        "retrieve_context",
        "persist_conversation",
    ]

async def test_run_agent_stream_skips_retrieval_when_not_needed(
    monkeypatch,
):
    """
    高置信度计划明确不需要知识库时，
    工作流不应调用向量检索节点。

    结构化解答生成失败时，
    工作流应回退到原有自由文本模型。
    """
    events = []

    async def fake_plan_question(state, planner):
        events.append("plan_question")

        state.plan = QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
            reason="用户明确要求不查询教材",
        )

        return state

    async def fake_load_agent_context(state, db):
        events.append("load_context")
        state.history = []
        state.memories = []
        return state

    async def forbidden_retrieve_agent_context(
        state,
        vector_store,
        top_k,
        score_threshold,
    ):
        """
        当前测试中检索节点不应该被调用。
        一旦调用就立即让测试失败。
        """
        raise AssertionError(
            "不需要 RAG 时不应调用检索节点"
        )

    async def fake_persist_conversation(state):
        events.append("persist_conversation")
        state.conversation_persisted = True
        return state

    monkeypatch.setattr(
        "agent.workflow.plan_question",
        fake_plan_question,
    )

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.retrieve_agent_context",
        forbidden_retrieve_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )
    llm_client = FakeLLMClient()
    received_chunks: list[str] = []

    async for chunk in run_agent_stream(
        username="student_a",
        question="计算 123×456，不查教材。",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=llm_client,
        question_planner=FakeQuestionPlanner(),
        math_task_extractor=FakeMathTaskExtractor(),
        solution_draft_generator=FailingSolutionDraftGenerator(),
        calculation_step_verifier=FailingMatchCalculationStepVerifier(),
        solution_verification_agent=FakeSolutionVerificationAgent(),
        solution_revision_agent=FakeSolutionRevisionAgent(),
        physics_modeler=ForbiddenPhysicsModeler(),
    ):
        received_chunks.append(chunk)

    assert received_chunks == [
        "第一段",
        "第二段",
    ]

    # 结构化生成失败后，应调用一次旧自由文本模型。
    assert llm_client.call_count == 1

    assert events == [
        "load_context",
        "plan_question",
        "persist_conversation",
    ]

async def test_run_agent_stream_falls_back_when_calculation_verification_fails(
    monkeypatch,
):
    """
    calculation 步骤确定性验证失败时，
    不应该输出结构化答案，
    而应该回退自由文本回答。
    """

    async def fake_load_agent_context(state, db):
        state.history = []
        state.memories = []
        return state


    async def fake_plan_question(state, planner):
        state.plan = QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.9,
            reason="测试验证失败回退",
        )
        return state


    async def fake_persist_conversation(state):
        return state


    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.plan_question",
        fake_plan_question,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )


    llm_client = FakeLLMClient()

    received_chunks = []


    async for chunk in run_agent_stream(
        username="student_a",
        question="求导测试",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=llm_client,
        question_planner=FakeQuestionPlanner(),
        math_task_extractor=FakeMathTaskExtractor(),

        # 正常生成结构化答案
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),

        # 但是验证失败
        calculation_step_verifier=(
            FailingMatchCalculationStepVerifier()
        ),
        solution_verification_agent=FakeSolutionVerificationAgent(),
        solution_revision_agent=FakeSolutionRevisionAgent(),
        physics_modeler=ForbiddenPhysicsModeler(),
    ):
        received_chunks.append(chunk)


    # 验证失败，不允许输出结构化答案
    assert received_chunks == [
        "第一段",
        "第二段",
    ]


    # 应调用旧自由文本模型
    assert llm_client.call_count == 1

async def test_run_agent_stream_revises_once_then_returns_structured_answer(
    monkeypatch,
):
    """
    Verification Agent 第一次要求修正时，
    工作流应执行一次 Revision。
    
    修正后的 SolutionDraft 再次通过验证后，
    应输出结构化答案，而不是回退自由文本模型。
    """

    async def fake_load_agent_context(state, db):
        state.history = []
        state.memories = []
        return state


    async def fake_plan_question(state, planner):
        state.plan = QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.9,
            reason="测试验证失败回退",
        )
        return state


    async def fake_persist_conversation(state):
        return state


    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.plan_question",
        fake_plan_question,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    llm_client = FakeLLMClient()
    verification_agent = (
        RevisionThenApprovedSolutionVerificationAgent()
    )

    revision_agent = FakeSolutionRevisionAgent()
    received_chunks = []

    async for chunk in run_agent_stream(
        username="student_a",
        question="求 x² 的导数",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=llm_client,
        question_planner=NoRetrievalQuestionPlanner(),
        math_task_extractor=FakeMathTaskExtractor(),
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            verification_agent
        ),
        solution_revision_agent=(
            revision_agent
        ),
        physics_modeler=ForbiddenPhysicsModeler(),
    ):
        received_chunks.append(chunk)

    answer = "".join(received_chunks)

    assert "## 解题过程" in answer
    assert "幂函数求导公式" in answer
    assert "导数为 2*x。" in answer

    assert verification_agent.call_count == 2
    assert revision_agent.call_count == 1

    # 最终成功输出结构化答案，
    # 不应调用旧自由文本模型。
    assert llm_client.call_count == 0

async def test_run_agent_stream_falls_back_after_single_failed_revision(
    monkeypatch,
):
    """
    Revision 一次后仍然 revision_required 时，
    不得再次 Revision，应进入自由文本 fallback。
    """

    async def fake_load_agent_context(state, db):
        """
        测试中跳过真实 Redis 和数据库上下文加载。
        """
        state.history = []
        state.memories = []
        return state


    async def forbidden_retrieve_agent_context(
        state,
        vector_store,
        top_k,
        score_threshold,
    ):
        """
        当前测试明确不需要 RAG。

        如果意外进入检索分支，应立即让测试失败。
        """
        raise AssertionError(
            "bounded revision 测试不应执行 RAG 检索"
        )


    async def fake_persist_conversation(state):
        """
        测试中跳过真实对话持久化。
        """
        state.conversation_persisted = True
        return state


    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.retrieve_agent_context",
        forbidden_retrieve_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    llm_client = FakeLLMClient()

    verification_agent = (
        RevisionRequiredSolutionVerificationAgent()
    )

    revision_agent = FakeSolutionRevisionAgent()

    received_chunks = []

    async for chunk in run_agent_stream(
        username="student_a",
        question="求 x² 的导数",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=llm_client,
        question_planner=NoRetrievalQuestionPlanner(),
        math_task_extractor=FakeMathTaskExtractor(),
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            verification_agent
        ),
        solution_revision_agent=(
            revision_agent
        ),
        physics_modeler=ForbiddenPhysicsModeler(),
    ):
        received_chunks.append(chunk)

    assert received_chunks == [
        "第一段",
        "第二段",
    ]

    # v1 验一次，v2 再验一次。
    assert verification_agent.call_count == 2

    # 自动 Revision 永远只能有一次。
    assert revision_agent.call_count == 1

    # 第二次仍未通过，因此 fallback。
    assert llm_client.call_count == 1

async def test_physics_workflow_skips_extractor_when_modeling_builds_task(
    monkeypatch,
):
    """
    Physics Modeling 已形成 CalculationTask 时，
    Workflow 不应再次调用 Calculation Extractor。
    """

    async def fake_load_agent_context(
        state,
        db,
    ):
        state.history = []
        state.memories = []
        return state

    async def fake_persist_conversation(
        state,
    ):
        return state

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    physics_modeler = FakePhysicsModeler(
        build_average_speed_physics_model()
    )

    execution_trace = AgentExecutionTrace()
    received_chunks = []

    async for chunk in run_agent_stream(
        username="student_a",
        question=(
            "汽车 2 小时行驶 120 千米，"
            "平均速度是多少？"
        ),
        subject="physics",
        education_stage="middle",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=FakeLLMClient(),
        question_planner=(
            CalculationQuestionPlanner()
        ),
        math_task_extractor=(
            ForbiddenMathTaskExtractor()
        ),
        physics_modeler=physics_modeler,
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            FakeSolutionVerificationAgent()
        ),
        solution_revision_agent=(
            FakeSolutionRevisionAgent()
        ),
        execution_trace=execution_trace,
    ):
        received_chunks.append(chunk)

    assert physics_modeler.call_count == 1
    assert (
        execution_trace.physics_model_created
        is True
    )

    assert (
        execution_trace.calculation_task_created
        is True
    )

    assert (
        execution_trace.calculation_extractor_used
        is False
    )

async def test_physics_workflow_falls_back_to_extractor_when_modeling_returns_none(
    monkeypatch,
):
    """
    PhysicsModeler 合法返回 None 时，
    Workflow 应尝试 Calculation Extractor fallback。
    """

    async def fake_load_agent_context(
        state,
        db,
    ):
        state.history = []
        state.memories = []
        return state

    async def fake_persist_conversation(
        state,
    ):
        return state

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    physics_modeler = FakePhysicsModeler(
        None
    )

    execution_trace = AgentExecutionTrace()
    extractor = CountingMathTaskExtractor()

    async for _ in run_agent_stream(
        username="student_a",
        question="测试显式数学关系的物理题",
        subject="physics",
        education_stage="middle",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=FakeLLMClient(),
        question_planner=(
            CalculationQuestionPlanner()
        ),
        math_task_extractor=extractor,
        physics_modeler=physics_modeler,
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            FakeSolutionVerificationAgent()
        ),
        solution_revision_agent=(
            FakeSolutionRevisionAgent()
        ),
        execution_trace=execution_trace,
    ):
        pass

    assert physics_modeler.call_count == 1
    assert extractor.call_count == 1
    assert (
        execution_trace.physics_model_created
        is False
    )

    assert (
        execution_trace.calculation_task_created
        is True
    )

    assert (
        execution_trace.calculation_extractor_used
        is True
    )

async def test_physics_workflow_falls_back_to_extractor_after_modeling_error(
    monkeypatch,
):
    """
    Physics Modeling 可降级失败后，
    Calculation Extractor 仍应获得 fallback 机会。
    """

    async def fake_load_agent_context(
        state,
        db,
    ):
        state.history = []
        state.memories = []
        return state

    async def fake_persist_conversation(
        state,
    ):
        return state

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    physics_modeler = (
        FailingPhysicsModeler()
    )

    extractor = CountingMathTaskExtractor()

    async for _ in run_agent_stream(
        username="student_a",
        question="测试建模失败后的物理题",
        subject="physics",
        education_stage="middle",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=FakeLLMClient(),
        question_planner=(
            CalculationQuestionPlanner()
        ),
        math_task_extractor=extractor,
        physics_modeler=physics_modeler,
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            FakeSolutionVerificationAgent()
        ),
        solution_revision_agent=(
            FakeSolutionRevisionAgent()
        ),
    ):
        pass

    assert physics_modeler.call_count == 1
    assert extractor.call_count == 1


async def test_math_workflow_never_calls_physics_modeler(
    monkeypatch,
):
    """
    数学计算题应保持原有 Calculation Extractor 路径，
    不得进入 Physics Modeling。
    """

    async def fake_load_agent_context(
        state,
        db,
    ):
        state.history = []
        state.memories = []
        return state

    async def fake_persist_conversation(
        state,
    ):
        return state

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    extractor = CountingMathTaskExtractor()

    async for _ in run_agent_stream(
        username="student_a",
        question="计算 2 + 2",
        subject="math",
        education_stage="middle",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=FakeLLMClient(),
        question_planner=(
            CalculationQuestionPlanner()
        ),
        math_task_extractor=extractor,
        physics_modeler=(
            ForbiddenPhysicsModeler()
        ),
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            FakeSolutionVerificationAgent()
        ),
        solution_revision_agent=(
            FakeSolutionRevisionAgent()
        ),
    ):
        pass

    assert extractor.call_count == 1

async def test_physics_workflow_does_not_fallback_when_model_exists_without_executable_task(
    monkeypatch,
):
    """
    PhysicsModel 已建立但没有可执行数学表达式时，
    Workflow 必须尊重该能力边界。

    此时：
    - 不调用 Calculation Extractor；
    - 不执行 Safe SymPy；
    - 后续 Agent 仍可继续生成教学回答。
    """

    async def fake_load_agent_context(
        state,
        db,
    ):
        state.history = []
        state.memories = []
        return state

    async def fake_persist_conversation(
        state,
    ):
        return state

    def forbidden_execute_calculation_task(
        task,
    ):
        raise AssertionError(
            "没有 CalculationTask 时不应执行 Safe SymPy"
        )

    monkeypatch.setattr(
        "agent.workflow.load_agent_context",
        fake_load_agent_context,
    )

    monkeypatch.setattr(
        "agent.workflow.persist_conversation",
        fake_persist_conversation,
    )

    monkeypatch.setattr(
        "agent.nodes.execute_calculation."
        "execute_calculation_task",
        forbidden_execute_calculation_task,
    )

    physics_modeler = FakePhysicsModeler(
        build_average_speed_physics_model(
            calculation_expression=None,
        )
    )

    execution_trace = AgentExecutionTrace()
    async for _ in run_agent_stream(
        username="student_a",
        question=(
            "自行车在 2 分钟内行驶 500 米，"
            "求平均速度是多少米每秒？"
        ),
        subject="physics",
        education_stage="middle",
        model="test-model",
        temperature=0.5,
        db=object(),
        vector_store=object(),
        llm_client=FakeLLMClient(),
        question_planner=(
            CalculationQuestionPlanner()
        ),
        math_task_extractor=(
            ForbiddenMathTaskExtractor()
        ),
        physics_modeler=physics_modeler,
        solution_draft_generator=(
            FakeSolutionDraftGenerator()
        ),
        calculation_step_verifier=(
            FakeCalculationStepVerifier()
        ),
        solution_verification_agent=(
            FakeSolutionVerificationAgent()
        ),
        solution_revision_agent=(
            FakeSolutionRevisionAgent()
        ),
        execution_trace=execution_trace,
    ):
        pass

    assert physics_modeler.call_count == 1
    assert (
        execution_trace.physics_model_created
        is True
    )

    assert (
        execution_trace.calculation_task_created
        is False
    )

    assert (
        execution_trace.calculation_extractor_used
        is False
    )


class RecordingLLMClient:
    """
    记录最终自由文本模型实际收到的完整消息列表。
    """

    def __init__(self) -> None:
        self.calls: list[list[dict]] = []

    async def stream_chat(
        self,
        *,
        messages,
        model,
        temperature,
    ):
        self.calls.append(list(messages))

        yield "第一段"
        yield "第二段"


VISION_CONTEXT_JSON = (
    '{"schema_version":"1","status":"sufficient"}'
)


def build_workflow_state(
    *,
    vision_context: str | None = None,
) -> AgentState:
    """
    构造核心工作流测试使用的最小状态。

    vision_context 是唯一的变量：不传时状态与纯文字路径完全一致。
    """
    state = AgentState(
        request_id=(
            "11111111-1111-4111-8111-111111111111"
        ),
        user_id=(
            "5332dc36-9de8-42f4-b23d-818b0c9fc790"
        ),
        question="什么是动量守恒？",
        subject="physics",
        education_stage="high",
    )

    if vision_context is not None:
        state.runtime_vision_context = vision_context

    return state


async def run_core_workflow_with_recording_client(
    *,
    state: AgentState,
    llm_client: RecordingLLMClient,
) -> list[dict]:
    """
    用固定 Fake 依赖跑完核心工作流，返回模型实际收到的消息。
    """

    async def fake_context_loader(
        current_state: AgentState,
    ) -> AgentState:
        current_state.history = []
        return current_state

    async for _ in run_agent_core_stream(
        **build_core_workflow_arguments(
            state=state,
            context_loader=fake_context_loader,
            llm_client=llm_client,
        )
    ):
        pass

    assert len(llm_client.calls) == 1

    return llm_client.calls[0]


async def test_core_workflow_keeps_system_prompt_without_vision_rules():
    """
    纯文字运行不追加视觉证据规则。

    追加视觉规则是本次实现里 System Prompt 的唯一增量，
    因此这里为空即说明纯文字提示词与改动前逐字符一致；
    同时问题文本也逐字符保持不变。
    """
    state = build_workflow_state()

    messages = (
        await run_core_workflow_with_recording_client(
            state=state,
            llm_client=RecordingLLMClient(),
        )
    )

    assert messages[0]["role"] == "system"

    assert (
        VISION_EVIDENCE_RULES
        not in messages[0]["content"]
    )

    assert messages[-1] == {
        "role": "user",
        "content": "什么是动量守恒？",
    }

    assert state.question == "什么是动量守恒？"
    assert state.runtime_vision_context is None


async def test_core_workflow_appends_vision_rules_once():
    """
    有视觉上下文时，System Prompt 只在末尾追加一次固定规则。

    两次运行的状态只有 runtime_vision_context 不同，
    因此提示词差异必须恰好是末尾这一段规则；
    工作流本身不重复注入视觉上下文。
    """
    plain_state = build_workflow_state()

    vision_state = build_workflow_state(
        vision_context=VISION_CONTEXT_JSON,
    )

    plain_messages = (
        await run_core_workflow_with_recording_client(
            state=plain_state,
            llm_client=RecordingLLMClient(),
        )
    )

    vision_messages = (
        await run_core_workflow_with_recording_client(
            state=vision_state,
            llm_client=RecordingLLMClient(),
        )
    )

    plain_system = plain_messages[0]["content"]
    vision_system = vision_messages[0]["content"]

    assert vision_system == (
        f"{plain_system}\n\n{VISION_EVIDENCE_RULES}"
    )

    assert (
        vision_system.count(VISION_EVIDENCE_RULES) == 1
    )

    assert vision_messages[-1] == {
        "role": "user",
        "content": vision_state.question,
    }


def collect_imported_modules(source_path: Path) -> list[str]:
    """解析源文件，收集它显式导入的模块名（含函数内导入）。"""
    tree = ast.parse(source_path.read_text(encoding="utf-8"))

    imported: list[str] = []

    for node in ast.walk(tree):
        if isinstance(node, ast.ImportFrom) and node.module:
            imported.append(node.module)

        elif isinstance(node, ast.Import):
            imported.extend(alias.name for alias in node.names)

    return imported


def test_core_workflow_does_not_import_runtime_adapter():
    """
    核心工作流不得反向依赖 Runtime 边界适配器。

    视觉证据规则必须来自纯领域模块 agent.vision_context：一旦有人把
    agent/workflow.py 重新指向 agent.runtime_adapter，这个静态检查
    会立即失败，避免分层方向再次被悄悄破坏。
    """
    imported = collect_imported_modules(
        Path(run_agent_core_stream.__code__.co_filename)
    )

    assert "agent.runtime_adapter" not in imported
    assert "agent.vision_context" in imported


def test_vision_context_module_has_no_outer_dependencies():
    """
    纯领域模块不得引入任何其他模块。

    它不能依赖 Runtime 服务、数据库、HTTP 客户端或模型 SDK，
    因此导入列表必须为空。
    """
    assert vision_context.__file__ is not None

    imported = collect_imported_modules(
        Path(vision_context.__file__)
    )

    assert imported == []

    assert vision_context.VISION_EVIDENCE_RULES
    assert callable(vision_context.build_vision_question)
