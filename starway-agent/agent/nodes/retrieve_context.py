"""
Agent 向量检索节点。

该节点负责：
1. 使用用户问题查询向量数据库；
2. 根据当前项目已有的分数阈值过滤结果；
3. 将 LangChain Document 转换成 RetrievedDocument；
4. 把结构化检索结果写入 AgentState。

该节点不负责：
- 构建 Prompt；
- 调用大模型；
- 生成教材引用；
- 判断用户是否有权访问某门课程。

课程隔离和引用功能将在后续阶段实现。
"""

import asyncio
from typing import Any

from agent.schemas import AgentState, RetrievedDocument
from core.logger import logger

async def retrieve_agent_context(
    state: AgentState,
    vector_store: Any,
    top_k: int = 5,
    score_threshold: float = 0.75,
) -> AgentState:
    """
    根据当前问题从向量数据库中检索相关教材片段。

    Args:
        state:
            当前 Agent 状态，必须包含 question。

        vector_store:
            提供 similarity_search_with_score() 方法的向量数据库对象。
            当前项目中传入的是 Chroma 实例。

        top_k:
            向量数据库最多返回的候选文档数量。

        score_threshold:
            当前项目沿用的 Chroma 距离阈值。

            目前的检索结果中，分数越低通常代表距离越小、
            语义越接近，因此只保留小于该阈值的结果。

            这个阈值目前只是沿用旧实现，后续需要通过
            RAG 评测集重新确定，不能长期写死。

    Returns:
        AgentState:
            retrieved_documents 已被填充的 Agent 状态。

    Raises:
        Exception:
            向量数据库查询失败时继续向上抛出，
            由现有 Agent 外层异常处理逻辑统一处理。
    """
    logger.info(
        f"开始为请求 {state.request_id} 检索向量资料"
    )

    # Chroma 当前的相似度查询是同步调用。
    # 放入线程执行，避免阻塞 FastAPI 的异步事件循环。
    raw_results = await asyncio.to_thread(
        vector_store.similarity_search_with_score,
        state.question,
        k=top_k,
    )

    retrieved_documents: list[RetrievedDocument] = []

    for document, score in raw_results or []:
        # 当前 Chroma 返回的 score 按距离理解：
        # 分数越小越相关，超过阈值的结果暂时过滤。
        if score is not None and score >= score_threshold:
            continue

        content = getattr(document, "page_content", "")

        # 空文档无法给模型提供有效上下文，直接跳过。
        if not content:
            continue

        metadata = getattr(document, "metadata", {}) or {}

        retrieved_documents.append(
            RetrievedDocument(
                content=content,
                score=float(score) if score is not None else None,
                metadata=dict(metadata),
            )
        )

    state.retrieved_documents = retrieved_documents

    logger.info(
        f"请求 {state.request_id} 完成向量检索，"
        f"保留 {len(retrieved_documents)} 个文档片段"
    )

    return state