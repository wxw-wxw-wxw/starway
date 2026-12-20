"""
Agent 回答生成节点测试。

覆盖：
1. 结构化答案优先输出；
2. 结构化答案不可用时回退旧模型；
3. 完整回答写回 AgentState；
4. 预生成文本分块行为。
"""

from typing import Any

import pytest

from agent.nodes.generate_answer import (
    _chunk_prebuilt_answer,
    stream_generate_answer,
)
from agent.schemas import AgentState


class FakeStreamingLLMClient:
    """
    测试使用的流式模型客户端。

    可以记录调用次数，并返回预设文本片段。
    """

    def __init__(
        self,
        chunks: list[str],
    ) -> None:
        self._chunks = chunks
        self.call_count = 0
        self.received_arguments: dict[str, Any] | None = None

    async def stream_chat(
        self,
        *,
        messages,
        model: str,
        temperature: float,
    ):
        """
        记录调用参数并依次返回预设文本片段。
        """
        self.call_count += 1
        self.received_arguments = {
            "messages": messages,
            "model": model,
            "temperature": temperature,
        }

        for chunk in self._chunks:
            yield chunk


async def collect_answer_chunks(
    state: AgentState,
    client: FakeStreamingLLMClient,
) -> list[str]:
    """
    执行回答节点并收集全部字符串片段。
    """
    return [
        content
        async for content in stream_generate_answer(
            state=state,
            messages=[
                {
                    "role": "user",
                    "content": state.question,
                }
            ],
            llm_client=client,
            model="test-model",
            temperature=0.2,
        )
    ]


@pytest.mark.asyncio
async def test_structured_answer_is_preferred():
    """
    有结构化 Markdown 时不应调用旧回答模型。
    """
    markdown = (
        "## 解题过程\n\n"
        "### 第 1 步：计算导数\n\n"
        "- **处理后：** `2*x`\n\n"
        "## 最终答案\n\n"
        "导数为 2*x。\n"
    )

    state = AgentState(
        username="student_a",
        question="求 x² 的导数",
        structured_answer_markdown=markdown,
    )

    client = FakeStreamingLLMClient(
        chunks=["不应被输出的旧模型回答"]
    )

    chunks = await collect_answer_chunks(
        state,
        client,
    )

    assert "".join(chunks) == markdown
    assert client.call_count == 0
    assert state.draft_answer == markdown
    assert state.final_answer == markdown


@pytest.mark.asyncio
async def test_missing_structured_answer_uses_legacy_model():
    """
    没有结构化 Markdown 时应调用原有流式模型。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    client = FakeStreamingLLMClient(
        chunks=[
            "导数表示",
            "瞬时变化率。",
        ]
    )

    chunks = await collect_answer_chunks(
        state,
        client,
    )

    assert chunks == [
        "导数表示",
        "瞬时变化率。",
    ]

    assert client.call_count == 1
    assert state.draft_answer == "导数表示瞬时变化率。"
    assert state.final_answer == "导数表示瞬时变化率。"


@pytest.mark.asyncio
async def test_blank_structured_answer_uses_legacy_model():
    """
    只有空白字符的结构化答案不能阻止降级路径。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        structured_answer_markdown="   ",
    )

    client = FakeStreamingLLMClient(
        chunks=["自由文本降级回答"]
    )

    chunks = await collect_answer_chunks(
        state,
        client,
    )

    assert chunks == ["自由文本降级回答"]
    assert client.call_count == 1
    assert state.final_answer == "自由文本降级回答"


@pytest.mark.asyncio
async def test_diagnostic_outlet_matches_actual_generation_branch(monkeypatch):
    import json

    from services.answer_diagnostics import AnswerDiagnostics

    class Sink:
        def __init__(self):
            self.messages = []

        def info(self, message):
            self.messages.append(message)

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    client = FakeStreamingLLMClient(["fallback"])
    structured = AgentState(
        username="student_a", question="synthetic", structured_answer_markdown="safe answer"
    )
    diagnostics = AnswerDiagnostics("not-a-uuid", None)
    async for _ in stream_generate_answer(
        structured, messages=[], llm_client=FakeStreamingLLMClient([]),
        model="test-model", temperature=0.0, diagnostics=diagnostics,
    ):
        pass
    fallback = AgentState(username="student_a", question="synthetic")
    # A draft exists, but the structured renderer did not produce a publishable
    # answer. The actual generator therefore still takes the free-text outlet.
    from agent.schemas import SolutionDraft, SolutionStep
    fallback.solution_draft = SolutionDraft(
        steps=[SolutionStep(step_id=1, description="draft", justification="test")],
        final_answer="draft",
    )
    async for _ in stream_generate_answer(
        fallback, messages=[], llm_client=client, model="test-model",
        temperature=0.0, diagnostics=diagnostics,
        fallback_reasons=("draft_unavailable",),
    ):
        pass

    events = [json.loads(line) for line in sink.messages]
    assert [item["outlet"] for item in events] == [
        "legacy_structured", "legacy_free_text"
    ]
    assert events[1]["fallback_reasons"] == ["draft_unavailable"]
    assert client.call_count == 1


def test_chunk_prebuilt_answer_keeps_full_content():
    """
    分块前后拼接结果必须与原始文本完全相同。
    """
    answer = (
        "## 解题过程\n\n"
        "第一步内容\n\n"
        "第二步内容\n\n"
        "## 最终答案\n\n"
        "测试答案\n"
    )

    chunks = list(
        _chunk_prebuilt_answer(
            answer,
            max_chunk_size=12,
        )
    )

    assert "".join(chunks) == answer
    assert all(chunks)


def test_chunk_prebuilt_answer_rejects_invalid_size():
    """
    分块大小必须是正整数。
    """
    with pytest.raises(
        ValueError,
        match="必须是正整数",
    ):
        list(
            _chunk_prebuilt_answer(
                "测试内容",
                max_chunk_size=0,
            )
        )
