"""
Agent 流式回答生成节点。

该节点负责：
1. 调用统一的大模型客户端；
2. 将模型文本片段逐段向上游输出；
3. 累积完整回答；
4. 将结果写入 AgentState。

该节点不负责：
- 构建 System Prompt；
- 查询 Redis、数据库或向量库；
- 保存对话记录；
- 把异常详情直接返回给前端。
"""

from collections.abc import AsyncIterator, Iterator

from agent.clients.llm_client import (
    ChatMessage,
    StreamingLLMClient,
)
from agent.schemas import AgentState
from core.logger import logger
from services.answer_diagnostics import AnswerDiagnostics

def _chunk_prebuilt_answer(
    answer: str,
    *,
    max_chunk_size: int = 120,
) -> Iterator[str]:
    """
    将已经生成完成的 Markdown 答案拆分为文本片段。

    Args:
        answer:
            Renderer 已经生成完成的 Markdown 答案。

        max_chunk_size:
            单个文本片段允许包含的最大字符数。

    Yields:
        str:
            非空的 Markdown 文本片段。

    Raises:
        ValueError:
            max_chunk_size 不是正整数。
    """
    if max_chunk_size <= 0:
        raise ValueError(
            "max_chunk_size 必须是正整数"
        )

    if not answer:
        return

    start = 0

    while start < len(answer):
        end = min(
            start + max_chunk_size,
            len(answer),
        )

        # 优先在换行处切分，尽量避免破坏 Markdown 结构。
        if end < len(answer):
            newline_index = answer.rfind(
                "\n",
                start,
                end,
            )

            if newline_index > start:
                end = newline_index + 1

        chunk = answer[start:end]

        if chunk:
            yield chunk

        start = end


async def stream_generate_answer(
    state: AgentState,
    *,
    messages: list[ChatMessage],
    llm_client: StreamingLLMClient,
    model: str,
    temperature: float,
    diagnostics: AnswerDiagnostics | None = None,
    fallback_reasons: tuple[str, ...] = (),
) -> AsyncIterator[str]:
    """
    流式生成教学回答并更新 AgentState。

    Args:
        state:
            当前 Agent 运行状态。

        messages:
            已经构建完成的聊天消息列表。

        llm_client:
            实现 StreamingLLMClient 协议的模型客户端。

        model:
            当前实际调用的模型名称。

        temperature:
            模型生成温度，继续沿用原项目配置。

    Yields:
        str: 模型生成的非空文本片段。

    Raises:
        Exception:
            模型调用失败时记录内部错误并继续向上抛出，
            由 Service 层决定返回给客户端的安全提示。
    """
    answer_chunks: list[str] = []

    # 如果前置节点已经成功生成结构化 Markdown，
    # 则直接复用当前字符串流式输出协议，不再调用回答模型。
    if (
        state.structured_answer_markdown
        and state.structured_answer_markdown.strip()
    ):
        if diagnostics is not None:
            diagnostics.outlet_selected("legacy_structured")
        complete_answer = (
            state.structured_answer_markdown
        )

        state.draft_answer = complete_answer
        state.final_answer = complete_answer

        logger.info(
            f"请求 {state.request_id} "
            "开始输出结构化解答，"
            f"回答长度为 {len(complete_answer)}"
        )

        for content in _chunk_prebuilt_answer(
            complete_answer
        ):
            yield content

        logger.info(
            f"请求 {state.request_id} "
            "完成结构化解答输出"
        )

        return

    if diagnostics is not None:
        diagnostics.outlet_selected("legacy_free_text", fallback_reasons)

    logger.info(
        f"请求 {state.request_id} 开始调用模型：{model}"
    )

    try:
        async for content in llm_client.stream_chat(
            messages=messages,
            model=model,
            temperature=temperature,
        ):
            answer_chunks.append(content)
            yield content

        complete_answer = "".join(answer_chunks)

        # 当前还没有答案验证和格式化步骤，
        # 因此 draft_answer 与 final_answer 暂时保持一致。
        state.draft_answer = complete_answer
        state.final_answer = complete_answer

        logger.info(
            f"请求 {state.request_id} 完成模型生成，"
            f"回答长度为 {len(complete_answer)}"
        )

    except Exception as exc:
        # error 只用于服务端排查，不能直接原样返回给前端。
        state.error = str(exc)

        # 只记类型名：异常原文可能夹带模型输出，落盘即泄露。
        logger.error(
            f"请求 {state.request_id} 调用模型失败（category=answer_generation_failed, "
            f"错误类型={type(exc).__name__}）"
        )

        raise
