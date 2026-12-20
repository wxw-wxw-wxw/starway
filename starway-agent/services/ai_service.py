"""
根据学科和教育学段启动流式教学 Agent。

Service 层只负责：
1. 根据 education_stage 选择模型运行策略；
2. 初始化当前 Workflow 所需 Agent / Tool；
3. 将运行依赖传入 Agent Workflow；
4. 把工作流产生的文本片段转发给 Router。

具体的上下文加载、检索、Prompt 构建、
模型调用和持久化由 Agent 层负责。
"""
from openai import AsyncOpenAI
import os

from agent.clients.llm_client import OpenAICompatibleLLMClient
from agent.workflow import run_agent_stream
from agent.planners.openai_planner import OpenAIQuestionPlanner
from agent.extractors.openai_math_extractor import OpenAIMathTaskExtractor
from agent.modelers.openai_physics_modeler import OpenAIPhysicsModeler
from agent.solvers.openai_solution_generator import OpenAISolutionDraftGenerator
from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier
from agent.verifiers.openai_solution_verifier import OpenAISolutionVerificationAgent
from agent.revisers.openai_solution_reviser import OpenAISolutionRevisionAgent
from agent.schemas import SubjectType,EducationStage,AgentExecutionTrace

from core.logger import logger
# TODO(rag-refactor):
# langchain-community 已停止积极维护。
# 在后续拆分 RAG 客户端时，改为基于 DashScope 官方 SDK
# 封装独立的 Embeddings 适配器，避免继续依赖该集成。
from langchain_community.embeddings import DashScopeEmbeddings
from langchain_chroma import Chroma
from sqlalchemy.ext.asyncio import AsyncSession


client = AsyncOpenAI(
    api_key=os.getenv("API_KEY"),
    base_url="https://api.deepseek.com"
)

# 将具体 SDK 客户端包装成 Agent 使用的统一模型客户端。
llm_client = OpenAICompatibleLLMClient(client)

try:
    logger.info('正在初始化Chroma向量知识库')
    embedding_model=DashScopeEmbeddings(model='text-embedding-v4')
    db_path='db/chroma_math_db'
    vector_db=Chroma(persist_directory=db_path,embedding_function=embedding_model)
    logger.success('知识库初始化成功')
except:
    logger.error('初始化失败')
    vector_db=None

STAGE_STRATEGY_CONFIG = {
    "primary": {
        'model': 'deepseek-v4-flash',
        'temperature': 0.6,
},
    "middle": {
        'model': 'deepseek-v4-flash',
        'temperature': 0.4,
},
    "high": {
        'model': 'deepseek-v4-pro',
        'temperature': 0.2,
},
}

async def generate_ai_reply(
    username: str,
    question: str,
    db: AsyncSession,
    subject: SubjectType ,
    education_stage: EducationStage ,
    execution_trace: (
        AgentExecutionTrace | None
    ) = None,
):
    """
    根据用户角色启动流式教学 Agent。

    Service 层只负责：
    1. 根据 role 选择模型策略；
    2. 将运行依赖传入 Agent 工作流；
    3. 把工作流产生的文本片段转发给 Router。

    具体的上下文加载、检索、Prompt、模型调用和持久化
    都由 agent.workflow 负责。
    """
    strategy = STAGE_STRATEGY_CONFIG.get(education_stage)

    if strategy is None:
        logger.warning(
            f"用户 {username} 使用了不支持的教育学段："
            f"{education_stage}"
        )

        yield "[不支持的智能教师角色]"
        return

    logger.info(
        f"正在为 {username} 启动教学 Agent："
        f"subject={subject}, "
        f"education_stage={education_stage}"
    )

    # 当前复用回答模型进行问题规划。
    # 规划属于结构化分类任务，因此使用低温度 0.0。
    #
    # 后续可以在配置中增加独立的 planner_model，
    # 使用更快、更便宜的模型完成规划。
    question_planner = OpenAIQuestionPlanner(
        client=client,
        model=strategy["model"],
        temperature=0.0,
    )

    math_task_extractor = OpenAIMathTaskExtractor(
        client=client,
        model=strategy["model"],
        temperature=0.0,
    )

    # Physics Modeling 属于结构化领域建模任务，
    # 使用低温度减少公式选择和 JSON 输出波动。
    physics_modeler = OpenAIPhysicsModeler(
        client=client,
        model=strategy["model"],
        temperature=0.0,
    )

        # 结构化输出任务使用较低温度，
    # 提高 JSON 格式和步骤结构的稳定性。
    solution_draft_generator = (
        OpenAISolutionDraftGenerator(
            client=client,
            model=strategy["model"],
            temperature=0.2,
        )
    )

    solution_verification_agent = (
        OpenAISolutionVerificationAgent(
            client=client,
            model=strategy["model"],
            temperature=0.1,
        )
    )

    solution_revision_agent = (
        OpenAISolutionRevisionAgent(
            client=client,
            model=strategy["model"],
            temperature=0.1,
        )
    )

    # 确定性验证器内部复用现有安全 SymPy 执行器。
    # 它不依赖外部服务，也不保存请求状态。
    calculation_step_verifier = (
        SympyCalculationStepVerifier()
    )

    async for content in run_agent_stream(
        username=username,
        question=question,
        subject=subject,
        education_stage=education_stage,
        model=strategy["model"],
        temperature=strategy["temperature"],
        db=db,
        vector_store=vector_db,
        llm_client=llm_client,
        question_planner=question_planner,
        top_k=5,
        score_threshold=0.75,
        math_task_extractor=math_task_extractor,
        physics_modeler=physics_modeler,
        solution_draft_generator=solution_draft_generator,
        calculation_step_verifier=calculation_step_verifier,
        solution_verification_agent=solution_verification_agent,
        solution_revision_agent=solution_revision_agent,
        execution_trace=execution_trace,
    ):
        yield content