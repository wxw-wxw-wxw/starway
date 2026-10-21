"""流式模型客户端与视觉客户端的请求策略测试。"""

import traceback
from types import SimpleNamespace

import httpx
import openai  # 使用真实的 SDK 异常类型验证错误映射
import pytest

from agent.clients.llm_client import (
    OpenAICompatibleLLMClient,
    OpenAICompatibleVisionLLMClient,
    VisionAnalysisError,
    VisionModelOutputError,
    VisionModelTimeoutError,
    VisionModelUnavailableError,
)


class FakeCompletions:
    """记录模型调用参数并返回一个流式文本片段。"""

    def __init__(self) -> None:
        self.received_arguments = None

    async def create(self, **kwargs):
        self.received_arguments = kwargs
        return self._stream()

    @staticmethod
    async def _stream():
        yield SimpleNamespace(
            choices=[
                SimpleNamespace(
                    delta=SimpleNamespace(
                        content="回答",
                    )
                )
            ]
        )


class FakeModelClient:
    """提供与异步模型 SDK 相同的最小属性结构。"""

    def __init__(self) -> None:
        self.completions = FakeCompletions()
        self.chat = SimpleNamespace(
            completions=self.completions,
        )


async def collect_stream(
    client: OpenAICompatibleLLMClient,
) -> list[str]:
    """消费流式回答，确保实际触发模型调用。"""

    return [
        content
        async for content in client.stream_chat(
            messages=[
                {
                    "role": "user",
                    "content": "测试问题",
                }
            ],
            model="test-model",
            temperature=0.2,
        )
    ]


@pytest.mark.asyncio
async def test_main_stream_enables_high_reasoning():
    """主回答应显式启用高强度思考。"""

    model_client = FakeModelClient()
    client = OpenAICompatibleLLMClient(
        model_client,
        thinking_enabled=True,
        reasoning_effort="high",
    )

    contents = await collect_stream(client)

    assert contents == ["回答"]

    arguments = (
        model_client.completions.received_arguments
    )
    assert arguments["model"] == "test-model"
    assert arguments["temperature"] == 0.2
    assert arguments["stream"] is True
    assert arguments["reasoning_effort"] == "high"
    assert arguments["extra_body"] == {
        "thinking": {
            "type": "enabled",
        }
    }


@pytest.mark.asyncio
async def test_side_stream_disables_thinking():
    """旁路回答应关闭思考且不发送推理强度。"""

    model_client = FakeModelClient()
    client = OpenAICompatibleLLMClient(
        model_client,
        thinking_enabled=False,
    )

    contents = await collect_stream(client)

    assert contents == ["回答"]

    arguments = (
        model_client.completions.received_arguments
    )
    assert arguments["extra_body"] == {
        "thinking": {
            "type": "disabled",
        }
    }
    assert "reasoning_effort" not in arguments


@pytest.mark.asyncio
async def test_legacy_stream_preserves_default_request():
    """未指定策略时应保持旧调用方式。"""

    model_client = FakeModelClient()
    client = OpenAICompatibleLLMClient(
        model_client
    )

    contents = await collect_stream(client)

    assert contents == ["回答"]

    arguments = (
        model_client.completions.received_arguments
    )
    assert "extra_body" not in arguments
    assert "reasoning_effort" not in arguments


# --------------------------------------------------------------------------
# 视觉客户端（非流式）
# --------------------------------------------------------------------------


VISION_MESSAGES = [
    {"role": "system", "content": "系统提示词"},
    {
        "role": "user",
        "content": [
            {"type": "text", "text": "用户问题"},
            {
                "type": "image_url",
                "image_url": {"url": "data:image/png;base64,AAAA", "detail": "high"},
            },
        ],
    },
]


class FakeVisionCompletions:
    """记录视觉调用参数，并按需返回响应或抛错。"""

    def __init__(self, *, response=None, error: BaseException | None = None) -> None:
        self.received_arguments = None
        self.call_count = 0
        self._response = response
        self._error = error

    async def create(self, **kwargs):
        self.received_arguments = kwargs
        self.call_count += 1

        if self._error is not None:
            raise self._error

        return self._response


class FakeVisionModelClient:
    def __init__(self, *, response=None, error: BaseException | None = None) -> None:
        self.completions = FakeVisionCompletions(response=response, error=error)
        self.chat = SimpleNamespace(completions=self.completions)


def vision_response_with(content):
    return SimpleNamespace(
        choices=[SimpleNamespace(message=SimpleNamespace(content=content))]
    )


async def complete_vision(
    model_client: FakeVisionModelClient,
    *,
    temperature: float = 0.0,
) -> str:
    client = OpenAICompatibleVisionLLMClient(model_client)
    return await client.complete_vision(
        messages=VISION_MESSAGES,
        model="test-vision-model",
        temperature=temperature,
    )


@pytest.mark.asyncio
async def test_vision_request_is_non_streaming_json_zero_temperature():
    """视觉调用固定非流式、JSON object、temperature=0。"""

    model_client = FakeVisionModelClient(response=vision_response_with('{"a":1}'))

    content = await complete_vision(model_client, temperature=0.7)

    assert content == '{"a":1}'

    arguments = model_client.completions.received_arguments
    assert arguments["model"] == "test-vision-model"
    assert arguments["stream"] is False
    assert arguments["temperature"] == 0, "适配器必须钉住 temperature=0"
    assert arguments["response_format"] == {"type": "json_object"}
    assert arguments["messages"] == VISION_MESSAGES
    assert "extra_body" not in arguments
    assert "reasoning_effort" not in arguments


@pytest.mark.asyncio
async def test_vision_request_preserves_multimodal_message_shape():
    """多模态消息按原样透传，顺序不变。"""

    model_client = FakeVisionModelClient(response=vision_response_with("{}"))
    await complete_vision(model_client)

    messages = model_client.completions.received_arguments["messages"]
    assert messages[0]["role"] == "system"
    assert isinstance(messages[0]["content"], str)
    parts = messages[1]["content"]
    assert [part["type"] for part in parts] == ["text", "image_url"]
    assert parts[1]["image_url"]["detail"] == "high"


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "response",
    [
        SimpleNamespace(choices=[]),
        SimpleNamespace(choices=None),
        SimpleNamespace(),
        SimpleNamespace(choices=[SimpleNamespace()]),
        SimpleNamespace(choices=[SimpleNamespace(message=None)]),
        SimpleNamespace(choices=[SimpleNamespace(message=SimpleNamespace(content=None))]),
        SimpleNamespace(choices=[SimpleNamespace(message=SimpleNamespace())]),
        SimpleNamespace(choices=[SimpleNamespace(message=SimpleNamespace(content=""))]),
        SimpleNamespace(choices=[SimpleNamespace(message=SimpleNamespace(content="   \n  "))]),
        SimpleNamespace(choices=[SimpleNamespace(message=SimpleNamespace(content=123))]),
        SimpleNamespace(
            choices=[SimpleNamespace(message=SimpleNamespace(content=[{"type": "text"}]))]
        ),
    ],
)
async def test_vision_invalid_response_shape_is_rejected(response) -> None:
    """空 choices、缺 message、非字符串或空白 content 统一拒绝。"""

    model_client = FakeVisionModelClient(response=response)

    with pytest.raises(VisionModelOutputError) as excinfo:
        await complete_vision(model_client)

    assert isinstance(excinfo.value, VisionAnalysisError)
    assert excinfo.value.__cause__ is None


VISION_ENDPOINT = "https://vision.example.invalid/v1/chat/completions"
VISION_SENTINEL = "SENTINEL-SIGNATURE-VALUE"


def sdk_timeout_error() -> openai.APITimeoutError:
    """构造真实的 SDK 超时异常，而不是用内置超时假冒。

    openai==2.37.0 的 APITimeoutError 继承 APIConnectionError 而不是内置
    TimeoutError，所以只有真实类型才能触发"超时先判"的映射分支。异常对象
    内部持有 httpx.Request，其 URL 带签名查询参数——这正是不能把它留在
    cause 或 context 里的原因。
    """

    return openai.APITimeoutError(
        request=httpx.Request("POST", f"{VISION_ENDPOINT}?sig={VISION_SENTINEL}")
    )


@pytest.mark.asyncio
async def test_vision_real_sdk_timeout_is_mapped_to_timeout():
    """真实 openai.APITimeoutError 必须映射成超时，而不是不可用。"""

    error = sdk_timeout_error()
    assert not isinstance(error, TimeoutError), "前提：SDK 超时不是内置 TimeoutError"
    assert isinstance(error, openai.APIConnectionError), "前提：SDK 超时继承连接错误"

    model_client = FakeVisionModelClient(error=error)

    with pytest.raises(VisionModelTimeoutError) as excinfo:
        await complete_vision(model_client)

    assert type(excinfo.value) is VisionModelTimeoutError
    assert isinstance(excinfo.value, VisionAnalysisError)
    assert model_client.completions.call_count == 1, "超时不得触发第二次调用"


@pytest.mark.asyncio
async def test_vision_real_sdk_timeout_leaks_no_url_in_text_or_chain():
    """文本、repr、格式化后的异常链都不得出现请求 URL 或签名参数。"""

    model_client = FakeVisionModelClient(error=sdk_timeout_error())

    with pytest.raises(VisionModelTimeoutError) as excinfo:
        await complete_vision(model_client)

    raised = excinfo.value
    rendered = f"{raised!s} {raised!r}"
    assert VISION_ENDPOINT not in rendered
    assert VISION_SENTINEL not in rendered
    assert "sig=" not in rendered

    # 关键断言：SDK 异常对象内部持有 httpx.Request（URL 带签名查询参数），
    # 只要它留在 cause 或 context 里，任何异常链格式化都可能把 URL 带出去。
    assert raised.__cause__ is None
    assert raised.__context__ is None, "不得保留 SDK 异常作为 context"

    formatted = "".join(traceback.format_exception(raised))
    assert VISION_ENDPOINT not in formatted
    assert VISION_SENTINEL not in formatted


@pytest.mark.asyncio
async def test_vision_builtin_timeout_is_still_mapped():
    """内置超时（传输层直接抛出）仍然映射成超时。"""

    model_client = FakeVisionModelClient(error=TimeoutError())

    with pytest.raises(VisionModelTimeoutError) as excinfo:
        await complete_vision(model_client)

    assert type(excinfo.value) is VisionModelTimeoutError
    assert excinfo.value.__cause__ is None
    assert excinfo.value.__context__ is None
    assert model_client.completions.call_count == 1


@pytest.mark.asyncio
async def test_vision_real_sdk_connection_error_is_mapped_to_unavailable():
    """真实的非超时传输失败仍然映射成不可用，两种技术失败不混淆。"""

    error = openai.APIConnectionError(
        request=httpx.Request("POST", f"{VISION_ENDPOINT}?sig={VISION_SENTINEL}")
    )
    assert not isinstance(error, openai.APITimeoutError)

    model_client = FakeVisionModelClient(error=error)

    with pytest.raises(VisionModelUnavailableError) as excinfo:
        await complete_vision(model_client)

    assert type(excinfo.value) is VisionModelUnavailableError
    assert excinfo.value.__cause__ is None
    assert excinfo.value.__context__ is None
    assert model_client.completions.call_count == 1


@pytest.mark.asyncio
async def test_vision_sdk_failure_is_mapped_without_leaking_details():
    """SDK 异常不得把 endpoint、密钥或请求正文带进错误文本或异常链。"""

    error = RuntimeError(
        "endpoint=https://api.example.invalid/v1 key=sk-not-a-real-key request={...}"
    )
    model_client = FakeVisionModelClient(error=error)

    with pytest.raises(VisionModelUnavailableError) as excinfo:
        await complete_vision(model_client)

    raised = excinfo.value
    assert isinstance(raised, VisionAnalysisError)
    assert raised.__cause__ is None
    if raised.__context__ is not None:
        assert raised.__suppress_context__ is True

    rendered = f"{raised!s} {raised!r}"
    assert "example.invalid" not in rendered
    assert "sk-not-a-real-key" not in rendered
    assert "request=" not in rendered