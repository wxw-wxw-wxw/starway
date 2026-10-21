"""摘要候选服务边界、输出上限和固定来源测试。"""

import pytest  # 编写异步服务、异常和参数化测试。
from pydantic import ValidationError  # 验证摘要请求边界在入口处被拒绝。

from contracts.context_summary import (
    ContextSummaryCandidateRequest,
    SummarySegmentSource,
    SummarySourceTurn,
)  # 使用真实的 Go/Python 摘要消息契约。
from core.runtime_config import AgentRuntimeMemorySettings, AgentRuntimeSettings  # 构造摘要预算和模型配置。
from services.context_summary_service import (
    ContextSummaryGenerationError,
    ContextSummaryService,
    OpenAIContextSummaryModel,
)  # 测试摘要生成、输出限制和安全异常。


class FakeSummaryModel:
    """记录模型输入并返回可控的摘要文本。"""

    def __init__(self, response: str = "摘要候选内容") -> None:
        self.response = response
        self.messages = []
        self.model_name = ""
        self.max_output_tokens = 0
        self.error: Exception | None = None

    async def complete(
        self,
        *,
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
    ) -> str:
        self.messages = messages
        self.model_name = model
        self.max_output_tokens = max_output_tokens
        if self.error is not None:
            raise self.error
        return self.response


class FakeSummaryModelClient:
    """记录 OpenAI 兼容摘要请求参数。"""

    def __init__(self) -> None:
        self.arguments = {}
        self.chat = type(
            "FakeChat",
            (),
            {"completions": self},
        )()

    async def create(self, **arguments):
        self.arguments = arguments
        message = type(
            "FakeMessage",
            (),
            {"content": "摘要正文"},
        )()
        choice = type(
            "FakeChoice",
            (),
            {"message": message},
        )()
        return type(
            "FakeResponse",
            (),
            {"choices": [choice]},
        )()


@pytest.mark.asyncio
async def test_openai_summary_model_disables_thinking():
    """摘要调用关闭思考模式，把输出预算留给正文。"""
    client = FakeSummaryModelClient()
    model = OpenAIContextSummaryModel(client)

    content = await model.complete(
        messages=[
            {"role": "user", "content": "生成摘要"},
        ],
        model="test-summary-model",
        max_output_tokens=600,
    )

    assert content == "摘要正文"
    assert client.arguments["extra_body"] == {
        "thinking": {
            "type": "disabled",
        }
    }


def segment_request() -> ContextSummaryCandidateRequest:
    return ContextSummaryCandidateRequest(
        scope_type="main",
        summary_type="segment",
        start_position=1,
        end_position=2,
        coverage_version=123,
        source_turns=(
            SummarySourceTurn(
                position=1,
                user_content="第一轮问题",
                assistant_content="第一轮回答",
                token_upper_bound=20,
            ),
            SummarySourceTurn(
                position=2,
                user_content="第二轮问题",
                assistant_content="第二轮回答",
                token_upper_bound=20,
            ),
        ),
        segment_summaries=(),
    )


@pytest.mark.asyncio
async def test_segment_summary_returns_candidate_for_exact_source_boundary():
    """分段候选保持 Go 指定的类型、边界和覆盖版本。"""
    model = FakeSummaryModel("学生讨论了速度与加速度的区别。")
    service = ContextSummaryService(
        model=model,
        model_name="test-summary-model",
    )

    candidate = await service.generate(segment_request())

    assert candidate.summary_type == "segment"
    assert candidate.start_position == 1
    assert candidate.end_position == 2
    assert candidate.coverage_version == 123
    assert candidate.content == "学生讨论了速度与加速度的区别。"
    assert candidate.source_token_count > 0
    assert candidate.summary_token_count > 0
    assert model.model_name == "test-summary-model"
    assert model.max_output_tokens == 600
    assert "第一轮问题" in model.messages[1]["content"]


def test_segment_request_rejects_invalid_source_boundaries_and_budget():
    """拒绝位置不一致、超轮数或超来源预算的分段输入。"""
    request = segment_request().model_dump()
    request["end_position"] = 3
    with pytest.raises(ValidationError):
        ContextSummaryCandidateRequest.model_validate(request)

    request = segment_request().model_dump()
    request["source_turns"] = [
        {
            "position": position,
            "user_content": "问题",
            "assistant_content": "回答",
            "token_upper_bound": 1,
        }
        for position in range(1, 12)
    ]
    request["end_position"] = 11
    with pytest.raises(ValidationError):
        ContextSummaryCandidateRequest.model_validate(request)

    request = segment_request().model_dump()
    request["source_turns"][0]["token_upper_bound"] = 12_001
    with pytest.raises(ValidationError):
        ContextSummaryCandidateRequest.model_validate(request)


@pytest.mark.asyncio
async def test_summary_output_is_rejected_not_truncated_when_too_long():
    """超限摘要拒绝整条候选，不截断语义内容。"""
    model = FakeSummaryModel("答" * 601)
    service = ContextSummaryService(
        model=model,
        model_name="test-summary-model",
    )

    with pytest.raises(ContextSummaryGenerationError):
        await service.generate(segment_request())


@pytest.mark.asyncio
async def test_model_failure_is_wrapped_without_source_text():
    """模型故障以安全摘要异常返回，不包含来源正文。"""
    model = FakeSummaryModel()
    model.error = RuntimeError("model transport failed")
    service = ContextSummaryService(
        model=model,
        model_name="test-summary-model",
    )

    with pytest.raises(ContextSummaryGenerationError) as error:
        await service.generate(segment_request())

    assert "第一轮问题" not in str(error.value)


@pytest.mark.asyncio
async def test_overview_rebuild_uses_only_versioned_segment_sources():
    """总览重建只用指定分段，并提示模型不依赖旧总览递归压缩。"""
    model = FakeSummaryModel("覆盖前十轮的会话总览。")
    service = ContextSummaryService(
        model=model,
        model_name="test-summary-model",
        memory_settings=AgentRuntimeMemorySettings(),
    )
    request = ContextSummaryCandidateRequest(
        scope_type="main",
        summary_type="overview",
        start_position=1,
        end_position=10,
        coverage_version=456,
        source_turns=(),
        segment_summaries=(
            SummarySegmentSource(
                start_position=1,
                end_position=5,
                content="前五轮总结",
                summary_token_count=100,
            ),
            SummarySegmentSource(
                start_position=6,
                end_position=10,
                content="后五轮总结",
                summary_token_count=120,
            ),
        ),
        rebuild=True,
    )

    candidate = await service.generate(request)

    assert candidate.summary_type == "overview"
    assert candidate.start_position == 1
    assert candidate.end_position == 10
    assert candidate.coverage_version == 456
    assert candidate.summary_token_count <= 1_200
    assert "总览重建任务" in model.messages[0]["content"]
    assert "前五轮总结" in model.messages[1]["content"]
    assert candidate.content == "覆盖前十轮的会话总览。"


def test_runtime_factory_requires_model_api_key():
    """未配置模型密钥时不创建摘要客户端。"""
    settings = AgentRuntimeSettings(
        shared_secret="test-runtime-secret-0123456789abcdef",
    )

    with pytest.raises(ValueError):
        ContextSummaryService.from_runtime_settings(settings)
