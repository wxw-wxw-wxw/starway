"""
当前完整教学 Agent 与 EvalRunner 之间的适配层。

该模块不重复初始化 Planner、Extractor、Verifier 等依赖，
而是直接复用生产环境的 AI Service，
保证 Eval 与真实请求执行相同的 Agent Workflow。
"""

from collections.abc import AsyncIterator

from sqlalchemy.ext.asyncio import AsyncSession

from evals.runner import AgentStreamFactory
from evals.schemas import EvalCase
from services.ai_service import generate_ai_reply

from agent.schemas import AgentExecutionTrace

def build_eval_case_username(
    *,
    username_prefix: str,
    case_id: str,
) -> str:
    """
    为单个 EvalCase 构造隔离用户名。

    username_prefix 表示当前 Eval Run，
    case_id 表示当前测试样本。

    两者组合后可以同时隔离：
    - 同一次运行中的不同 case；
    - 不同运行中的同一个 case。
    """
    return (
        f"{username_prefix}__{case_id}"
    )

def build_current_agent_stream_factory(
    *,
    db: AsyncSession,
    username_prefix: str,
) -> AgentStreamFactory:
    """
    使用真实 AI Service 构建 EvalRunner 所需的流式执行函数。

    Args:
        db:
            当前 Eval 使用的数据库会话。

        username_prefix:
            当前 Eval Run 的用户名命名前缀。

            每个 EvalCase 会在此基础上
            追加自己的 case_id，
            形成独立的 production identity。

    Returns:
        AgentStreamFactory:
            接收 EvalCase 并流式返回 Agent 文本结果的函数。
    """

    async def stream_current_agent(
        case: EvalCase,
        execution_trace: AgentExecutionTrace,
    ) -> AsyncIterator[str]:
        """
        将 EvalCase 映射为真实 AI Service 请求。
    
        每个 case 使用独立 username，
        但仍完整复用 production
        generate_ai_reply() 执行链。
        """
        case_username = (
            build_eval_case_username(
                username_prefix=(
                    username_prefix
                ),
                case_id=case.case_id,
            )
        )
    
        async for chunk in generate_ai_reply(
            username=case_username,
            question=case.question,
            subject=case.subject,
            education_stage=(
                case.education_stage
            ),
            db=db,
            execution_trace=execution_trace,
        ):
            yield chunk

    return stream_current_agent