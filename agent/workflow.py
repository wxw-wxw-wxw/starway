"""
教学 Agent 普通 Python 工作流。

问题规划
→ 加载历史和长期记忆
→ 条件知识库检索
→ 条件确定性数学工具
→ 构建 Prompt 上下文
→ 生成 SolutionDraft v1
→ 确定性数学验证
→ Verification Agent 语义审查
→ revision_required 时最多执行一次 Revision
→ Revision 成功后重新执行两层验证
→ 最终 approved 时确定性渲染 Markdown
→ 仍未通过或任意关键阶段失败时回退自由文本回答
→ 保存对话

自动 Revision 最多执行一次，
避免形成无界 Agent 自修正循环。
"""
from collections.abc import AsyncIterator, Awaitable, Callable
from typing import Any

from sqlalchemy.ext.asyncio import AsyncSession

from agent.clients.llm_client import StreamingLLMClient
from agent.nodes.build_prompt_context import build_prompt_context
from agent.nodes.generate_answer import stream_generate_answer
from agent.nodes.retrieve_context import retrieve_agent_context
from agent.nodes.plan_question import plan_question
from agent.nodes.execute_calculation import execute_calculation
from agent.nodes.extract_calculation import extract_calculation_task
from agent.nodes.model_physics_problem import model_physics_problem
from agent.nodes.prepare_physics_calculation import (
    prepare_physics_calculation,
)
from agent.nodes.generate_solution_draft import generate_solution_draft
from agent.nodes.render_solution_draft import render_solution_draft_node
from agent.nodes.verify_solution_draft import verify_solution_draft
from agent.nodes.verify_solution_with_agent import verify_solution_with_agent
from agent.nodes.revise_solution_draft import revise_solution_draft
from agent.revisers.base import SolutionRevisionAgent
from agent.verifiers.solution_agent_base import SolutionVerificationAgent
from agent.verifiers.base import CalculationStepVerifier
from agent.prompts import build_teacher_system_prompt
from agent.schemas import AgentState,SubjectType,EducationStage,AgentExecutionTrace
from services.token_budget import ContextBudgetExceeded
from agent.vision_context import VISION_EVIDENCE_RULES
from agent.planners.base import QuestionPlanner
from agent.planners.fallback import build_fallback_question_plan
from agent.routing import should_retrieve_context,should_execute_calculation
from agent.extractors.base import MathTaskExtractor
from agent.modelers.base import PhysicsModeler
from agent.solvers.base import SolutionDraftGenerator


from core.logger import logger
from services.answer_diagnostics import AnswerDiagnostics

# 上下文加载器接收当前状态，
# 异步加载历史和记忆后返回 AgentState。
#
# 旧接口可以注入旧 Redis/MySQL 加载器；
# 正式 Runtime 后续可以注入只读 PostgreSQL/Redis 加载器。
AgentContextLoader = Callable[
    [AgentState],
    Awaitable[AgentState],
]

MemoryRetrievalLoader = Callable[
    [AgentState],
    Awaitable[AgentState],
]


async def load_agent_context(state: AgentState, db: AsyncSession) -> AgentState:
    """Load legacy storage only when the legacy HTTP adapter actually uses it.

    The formal Runtime injects a read-only context loader and must be importable
    without the old MySQL/Redis environment (or a development .env file).
    """
    from agent.nodes.load_context import load_agent_context as load_legacy_context

    return await load_legacy_context(state=state, db=db)


async def persist_conversation(state: AgentState) -> AgentState:
    """Keep the legacy entry point patchable without importing its global clients."""
    from agent.nodes.persist_conversation import persist_conversation as persist_legacy

    return await persist_legacy(state)


class AgentAnswerGenerationError(RuntimeError):
    """
    最终回答没有完整生成。

    该异常只表示用户最终能够看到的回答生成失败，
    不表示问题规划、RAG 或结构化解答等可降级步骤失败。
    """

async def run_agent_core_stream(
    *,
    state: AgentState,
    context_loader: AgentContextLoader,
    memory_retrieval_loader: MemoryRetrievalLoader | None = None,
    model: str,
    temperature: float,
    vector_store: Any,
    llm_client: StreamingLLMClient,
    question_planner: QuestionPlanner,
    math_task_extractor: MathTaskExtractor,
    physics_modeler: PhysicsModeler,
    solution_draft_generator: SolutionDraftGenerator,
    calculation_step_verifier: CalculationStepVerifier,
    solution_verification_agent: SolutionVerificationAgent,
    solution_revision_agent: SolutionRevisionAgent,
    top_k: int = 5,
    score_threshold: float = 0.75,
    execution_trace: AgentExecutionTrace | None = None,
    diagnostics: AnswerDiagnostics | None = None,
) -> AsyncIterator[str]:
    """
    执行与传输协议、身份来源和持久化方式无关的 Agent 核心工作流。

    调用方负责：

    1. 创建带有准确 request_id 和用户身份的 AgentState；
    2. 注入符合当前调用链的数据上下文加载器；
    3. 消费流式文本并决定如何转换成外部事件；
    4. 在完整成功后持久化回答和运行状态。

    核心工作流继续负责问题规划、上下文加载、RAG、
    数学工具、物理建模、结构化解答、验证、修正和最终生成。

    最终回答生成失败时抛出 AgentAnswerGenerationError，
    不返回看起来像正常回答的错误提示文本。
    """


    # Load the authorized request context before any model stage that needs
    # prior conversation. Plan-dependent memory retrieval remains below.
    state = await context_loader(state)
    from agent.conversation_context import (
        freeze_conversation_context,
        merge_retrieval_candidates,
    )

    request_context_snapshot = freeze_conversation_context(state)
    state.conversation_context_snapshot = request_context_snapshot

    # 第一步：分析问题类型和本轮需要的能力。
    # 后续知识库检索和数学工具链会根据该计划条件执行。
    try:
        state = await plan_question(
            state=state,
            planner=question_planner,
        )
    except ContextBudgetExceeded:
        raise
    except Exception as exc:
        # 问题规划属于辅助能力，失败时不能中断主问答流程。
        # 使用保守计划继续执行后续工作流。
        # 只记类型名：异常原文可能夹带用户问题，落盘即泄露。
        logger.error(
            f"请求 {state.request_id} 的问题规划失败，"
            f"使用兜底计划（category=planner_unavailable, 错误类型={type(exc).__name__}）"
        )

        state.plan = build_fallback_question_plan()

    # A planner implementation may return a new state object. Keep the base
    # snapshot captured before the planner await as the authoritative request
    # context in either case.
    state.conversation_context_snapshot = request_context_snapshot

    logger.info(
        f"请求 {state.request_id} 使用问题计划："
        f"type={state.plan.question_type}, "
        f"retrieval={state.plan.needs_retrieval}, "
        f"calculation={state.plan.needs_calculation}"
    )

    # 第二步：plan-dependent memory retrieval follows the initial planning.
    if memory_retrieval_loader is not None:
        state = await memory_retrieval_loader(state)
        # Retrieval depends on the plan, but the request's base history and
        # profile were frozen before the first model await. Merge only the
        # newly authorized retrieval candidates; never re-read mutable history.
        request_context_snapshot = merge_retrieval_candidates(
            request_context_snapshot,
            getattr(state, "runtime_retrieval_candidates", ()),
        )
        state.conversation_context_snapshot = request_context_snapshot

    # 第三步：根据问题计划决定是否查询知识库。
    # 计划缺失或置信度较低时采用保守策略，
    # 避免因为规划错误而遗漏教材、教辅或课程资料。
    knowledge_retrieval_required = should_retrieve_context(state)

    if (
        knowledge_retrieval_required
        and vector_store is not None
    ):
        logger.info(
            f"请求 {state.request_id} 执行知识库检索："
            f"needs_retrieval="
            f"{state.plan.needs_retrieval if state.plan else None}, "
            f"confidence="
            f"{state.plan.confidence if state.plan else None}"
        )

        state = await retrieve_agent_context(
            state=state,
            vector_store=vector_store,
            top_k=top_k,
            score_threshold=score_threshold,
        )

    else:
        # 显式清空检索结果，保证后续 Prompt 构建节点
        # 不会读取到之前运行遗留的数据。
        state.retrieved_documents = []

        if knowledge_retrieval_required:
            logger.warning(
                f"请求 {state.request_id} 需要知识库检索，"
                "但 RAG 当前未启用，跳过知识库检索"
            )

        else:
            logger.info(
                f"请求 {state.request_id} 跳过知识库检索："
                f"needs_retrieval=False, "
                f"confidence={state.plan.confidence}"
            )

    # 第四步：根据问题计划决定是否执行确定性计算工具链。
    #
    # 数学题直接使用 Calculation Extractor。
    #
    # 物理题优先执行：
    # Physics Modeling
    # → PhysicsModel
    # → 确定性 CalculationTask Adapter。
    #
    # 如果 Physics Modeling 没有建立 PhysicsModel，
    # 再回退到现有 Calculation Extractor，
    # 处理题目中已经明确存在的数学表达式。
    #
    # 如果 PhysicsModel 已经建立，
    # 但 calculation_expression=None，
    # 表示当前模型明确没有安全可执行的数学任务，
    # 不允许 Calculation Extractor 绕过该能力边界。
    if should_execute_calculation(state):
        if state.subject == "physics":
            state = await model_physics_problem(
                state=state,
                modeler=physics_modeler,
            )

            if execution_trace is not None:
                execution_trace.physics_model_created = (
                    state.physics_model is not None
                )

            state = prepare_physics_calculation(
                state
            )

            if state.calculation_task is not None:
                logger.info(
                    f"请求 {state.request_id} "
                    "已通过 PhysicsModel "
                    "形成 CalculationTask，"
                    "跳过 Calculation Extractor"
                )

            elif state.physics_model is None:
                logger.info(
                    f"请求 {state.request_id} "
                    "当前没有可用 PhysicsModel，"
                    "回退到 Calculation Extractor"
                )

                if execution_trace is not None:
                    execution_trace.calculation_extractor_used = (
                        True
                    )

                state = await extract_calculation_task(
                    state=state,
                    extractor=math_task_extractor,
                )

            else:
                logger.info(
                    f"请求 {state.request_id} "
                    "PhysicsModel 已建立，"
                    "但当前没有可安全执行的数学任务，"
                    "跳过 Calculation Extractor"
                )

        else:
            if execution_trace is not None:
                execution_trace.calculation_extractor_used = (
                    True
                )
        
            state = await extract_calculation_task(
                state=state,
                extractor=math_task_extractor,
            )

        if execution_trace is not None:
            execution_trace.calculation_task_created = (
                state.calculation_task is not None
            )
        
        state = await execute_calculation(
            state=state,
        )

    else:
        state.calculation_task = None
        state.calculation_result = None
        state.calculation_error = None

        logger.info(
            f"请求 {state.request_id} 跳过数学工具链："
            "needs_calculation=False"
        )

    # 第五步：将记忆、知识库资料和数学工具结果
    # 转换为后续节点可以直接使用的 Prompt 上下文。
    state = build_prompt_context(state)

    # 第六步：尝试生成结构化解答草稿。
    #
    # 生成失败时只记录安全错误，
    # 后续自动进入自由文本降级路径。
    state = await generate_solution_draft(
        state,
        generator=solution_draft_generator,
    )
    if diagnostics is not None:
        diagnostics.record_stage("draft_generation", "succeeded" if state.solution_draft is not None else "failed", attempt=1)

    # 第七步：对初始 SolutionDraft
    # 执行确定性数学验证。
    state = await verify_solution_draft(
        state,
        verifier=calculation_step_verifier,
    )
    if diagnostics is not None:
        report = state.deterministic_verification_report
        results = getattr(report, "results", ()) if report is not None else ()
        diagnostics.record_stage(
            "deterministic_verification",
            "skipped" if state.solution_draft is None else ("succeeded" if report is not None else "failed"),
            attempt=1,
            checks_total=len(results) if report is not None else None,
            checks_skipped=sum(1 for item in results if getattr(item, "status", None) == "skipped") if report is not None else None,
            blocked=(getattr(report, "has_blocking_calculation_issue", None) if report is not None else None),
        )

    # 第八步：对初始 SolutionDraft
    # 执行 Verification Agent 语义审查。
    state = await verify_solution_with_agent(
        state,
        verifier=solution_verification_agent,
    )
    if diagnostics is not None:
        report = state.solution_verification_report
        decision = getattr(report, "decision", None)
        if decision not in {"approved", "revision_required", "rejected"}:
            decision = "unavailable" if state.solution_verification_error else "not_applicable"
        diagnostics.record_stage(
            "semantic_verification",
            "skipped" if state.solution_draft is None else ("succeeded" if report is not None else "failed"),
            attempt=1, decision=decision,
        )

    # 第九步：如果 Verification Agent
    # 明确要求修正，则最多允许一次自动 Revision。
    verification_report = (
        state.solution_verification_report
    )

    if (
        verification_report is not None
        and verification_report.decision
        == "revision_required"
    ):
        revision_count_before = state.revision_count

        state = await revise_solution_draft(
            state,
            reviser=solution_revision_agent,
        )

        revision_succeeded = (
            state.revision_count
            > revision_count_before
        )
        if diagnostics is not None:
            diagnostics.record_stage(
                "revision",
                "succeeded" if revision_succeeded else (
                    "failed" if state.solution_revision_error is not None else "skipped"
                ),
                attempt=max(1, revision_count_before + 1),
            )

        # Revision 成功后，旧验证报告已经失效。
        # 必须对新的 SolutionDraft v2
        # 从头重新执行两层验证。
        if revision_succeeded:
            state = await verify_solution_draft(
                state,
                verifier=calculation_step_verifier,
            )
            if diagnostics is not None:
                report = state.deterministic_verification_report
                results = getattr(report, "results", ()) if report is not None else ()
                diagnostics.record_stage(
                    "deterministic_verification",
                    "succeeded" if report is not None else "failed",
                    attempt=2,
                    checks_total=len(results) if report is not None else None,
                    checks_skipped=sum(1 for item in results if getattr(item, "status", None) == "skipped") if report is not None else None,
                    blocked=(getattr(report, "has_blocking_calculation_issue", None) if report is not None else None),
                )

            state = await verify_solution_with_agent(
                state,
                verifier=solution_verification_agent,
            )
            if diagnostics is not None:
                report = state.solution_verification_report
                decision = getattr(report, "decision", None)
                if decision not in {"approved", "revision_required", "rejected"}:
                    decision = "unavailable" if state.solution_verification_error else "not_applicable"
                diagnostics.record_stage(
                    "semantic_verification",
                    "failed" if report is None else "succeeded",
                    attempt=2, decision=decision,
                )

    elif diagnostics is not None:
        diagnostics.record_stage(
            "revision", "skipped", attempt=max(1, state.revision_count + 1)
        )

    # 第十步：根据最终版本的验证状态
    # 判断是否允许展示结构化答案。
    deterministic_report = (
        state.deterministic_verification_report
    )

    solution_verification_report = (
        state.solution_verification_report
    )

    has_blocking_calculation_issue = (
        deterministic_report is not None
        and deterministic_report.has_blocking_calculation_issue
    )

    is_semantically_approved = (
        solution_verification_report is not None
        and solution_verification_report.decision
        == "approved"
    )

    if (
        state.solution_draft is not None
        and not has_blocking_calculation_issue
        and is_semantically_approved
    ):
        state = render_solution_draft_node(state)
        if diagnostics is not None:
            diagnostics.record_stage(
                "rendering",
                "succeeded" if state.structured_answer_markdown else "failed",
                attempt=1,
            )

    else:
        if diagnostics is not None:
            diagnostics.record_stage("rendering", "not_run", attempt=1)
        state.structured_answer_markdown = None
        state.solution_render_error = None

        logger.warning(
            "请求 {} 的结构化答案未通过最终展示条件，"
            "revision_count={} "
            "revision_error_present={} "
            "calculation_blocked={} "
            "verification_decision={} "
            "verification_error_present={}",
            state.request_id,
            state.revision_count,
            state.solution_revision_error is not None,
            has_blocking_calculation_issue,
            (
                solution_verification_report.decision
                if solution_verification_report is not None
                else None
            ),
            state.solution_verification_error is not None,
        )

    # Only prepare and budget-check free-text messages when that fallback will
    # actually call the model. A successful structured answer must not be
    # rejected because an unused fallback payload exceeds its budget.
    messages: list[dict[str, str]] = []
    if state.structured_answer_markdown is None:
        system_prompt = build_teacher_system_prompt(
            state=state,
            include_memory_context=False,
        )

        # 只有图片运行才追加固定的视觉证据规则：无视觉上下文时
        # 该分支不执行，生成的 System Prompt 与当前实现逐字符一致。
        if state.runtime_vision_context is not None:
            system_prompt = (
                f"{system_prompt}\n\n{VISION_EVIDENCE_RULES}"
            )

        from agent.conversation_context import build_stage_messages

        messages = build_stage_messages(
            state=state,
            system_prompt=system_prompt,
            current_payload=state.question,
        )

    fallback_reasons: list[str] = []
    if state.structured_answer_markdown is None:
        if state.solution_draft is None:
            fallback_reasons.append("draft_unavailable")
        if has_blocking_calculation_issue:
            fallback_reasons.append("deterministic_blocked")
        if not is_semantically_approved:
            fallback_reasons.append(
                "semantic_unavailable"
                if state.solution_verification_error is not None
                else "semantic_not_approved"
            )
        if state.solution_revision_error is not None:
            fallback_reasons.append("revision_failed")
        if state.solution_render_error is not None:
            fallback_reasons.append(
                "render_empty"
                if state.solution_render_error == "结构化解答草稿渲染结果为空"
                else "render_failed"
            )
        if not fallback_reasons:
            fallback_reasons.append("unclassified")

    try:
        # 第十三步：通过统一回答节点逐段输出最终答案。
        #
        # 存在 structured_answer_markdown 时直接输出结构化答案；
        # 否则调用自由文本模型完成降级回答。
        answer_kwargs = {
            "state": state,
            "messages": messages,
            "llm_client": llm_client,
            "model": model,
            "temperature": temperature,
        }
        if diagnostics is not None:
            answer_kwargs["diagnostics"] = diagnostics
            answer_kwargs["fallback_reasons"] = tuple(fallback_reasons)
        async for content in stream_generate_answer(**answer_kwargs):
            yield content

    except Exception as exc:
        # 最终回答没有完整生成时，
        # 必须把明确的失败信号交给上层 Runtime。
        #
        # 这里不能输出普通错误提示文本，
        # 否则 Go 会误以为本次回答已经成功完成。
        #
        # 只记类型名：异常原文可能夹带模型输出，落盘即泄露。
        logger.error(
            f"请求 {state.request_id} 的最终回答生成失败（"
            f"category=answer_generation_failed, 错误类型={type(exc).__name__}）"
        )

        raise AgentAnswerGenerationError(
            "最终回答生成失败"
        ) from exc

    logger.success(
        f"请求 {state.request_id} 的核心工作流生成完成"
    )

async def run_agent_stream(
    *,
    username: str,
    question: str,
    subject: SubjectType = "math",
    education_stage: EducationStage | None = None,
    model: str,
    temperature: float,
    db: AsyncSession,
    vector_store: Any,
    llm_client: StreamingLLMClient,
    question_planner: QuestionPlanner,
    math_task_extractor: MathTaskExtractor,
    physics_modeler: PhysicsModeler,
    solution_draft_generator: SolutionDraftGenerator,
    calculation_step_verifier: CalculationStepVerifier,
    solution_verification_agent: SolutionVerificationAgent,
    solution_revision_agent: SolutionRevisionAgent,
    top_k: int = 5,
    score_threshold: float = 0.75,
    execution_trace: AgentExecutionTrace | None = None,
) -> AsyncIterator[str]:
    """
    兼容旧 /ai/ask 接口的流式工作流入口。

    旧入口继续：

    1. 使用 username 创建 AgentState；
    2. 从旧 Redis/MySQL 加载上下文；
    3. 在成功后将对话保存到旧 Redis；
    4. 在最终模型失败时返回原有安全提示。

    新 Runtime 不应调用这个函数，
    而应直接调用 run_agent_core_stream。
    """
    state = AgentState(
        username=username,
        question=question,
        subject=subject,
        education_stage=education_stage,
    )

    async def load_legacy_context(
        current_state: AgentState,
    ) -> AgentState:
        """
        使用旧接口的数据库会话加载历史和长期记忆。
        """
        return await load_agent_context(
            state=current_state,
            db=db,
        )

    answer_chunks: list[str] = []

    try:
        async for content in run_agent_core_stream(
            state=state,
            context_loader=load_legacy_context,
            model=model,
            temperature=temperature,
            vector_store=vector_store,
            llm_client=llm_client,
            question_planner=question_planner,
            math_task_extractor=math_task_extractor,
            physics_modeler=physics_modeler,
            solution_draft_generator=solution_draft_generator,
            calculation_step_verifier=calculation_step_verifier,
            solution_verification_agent=solution_verification_agent,
            solution_revision_agent=solution_revision_agent,
            top_k=top_k,
            score_threshold=score_threshold,
            execution_trace=execution_trace,
        ):
            answer_chunks.append(content)
            yield content

    except AgentAnswerGenerationError:
        # 旧接口暂时保留原有表现，
        # 避免本轮重构破坏已有调用方。
        yield "\n\n[AI 服务暂时不可用，请稍后重试]"
        return

    # 核心工作流可能使用上下文加载器返回的新状态对象。
    # 兼容层重新根据实际输出组装完整回答，
    # 保证旧 Redis 持久化不依赖核心内部的对象引用。
    complete_answer = "".join(answer_chunks)
    state.draft_answer = complete_answer
    state.final_answer = complete_answer

    try:
        state = await persist_conversation(state)

    except Exception as exc:
        # 回答已经完整输出，旧 Redis 保存失败
        # 不应再向响应流追加错误内容。
        # 只记类型名：异常原文可能夹带回答正文，落盘即泄露。
        logger.error(
            f"请求 {state.request_id} 的对话保存失败（category=persistence_failed）"
        )
        return

    logger.success(
        f"请求 {state.request_id} 处理完成，"
        f"conversation_persisted="
        f"{state.conversation_persisted}"
    )
