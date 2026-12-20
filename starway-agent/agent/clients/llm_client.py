"""
大模型流式调用客户端。

该模块定义统一的大模型调用协议，并封装当前项目使用的
OpenAI-compatible SDK。

Agent 节点只依赖 StreamingLLMClient 协议，
不会直接依赖 AsyncOpenAI。这样在自动化测试中，
可以使用 FakeLLMClient 替代真实模型，不消耗 API。
"""
from collections.abc import AsyncIterator
from typing import Any, Protocol


ChatMessage = dict[str, str]

class StreamingLLMClient(Protocol):
    """
    Agent 所依赖的流式大模型客户端协议。

    任何实现只要提供 stream_chat() 方法，
    就可以被回答生成节点使用。
    """
    def stream_chat(
        self,
        *,
        messages: list[ChatMessage],
        model: str,
        temperature: float,
    ) -> AsyncIterator[str]:
        """
        根据消息列表生成流式文本。

        Yields:
            str: 模型本次生成的非空文本片段。
        """
        ...

class OpenAICompatibleLLMClient:
    """
    基于 OpenAI-compatible SDK 的流式模型客户端。

    当前项目的模型服务只要兼容 OpenAI Chat Completions 接口，
    就可以通过这个适配器接入 Agent 工作流。

    Args:
        client:
            已经完成 base_url、api_key 等配置的异步 SDK 客户端。
        thinking_enabled:
            是否显式启用模型思考模式；None 表示不传递该配置。
        reasoning_effort:
            模型推理强度；旁路回答不需要设置。
    """
    
    def __init__(
        self,
        client: Any,
        *,
        thinking_enabled: bool | None = None,
        reasoning_effort: str | None = None,
    ) -> None:
        self._client = client
        self._thinking_enabled = thinking_enabled
        self._reasoning_effort = reasoning_effort

    async def stream_chat(
        self,
        *,
        messages: list[ChatMessage],
        model: str,
        temperature: float,
    ) -> AsyncIterator[str]:
        """
        调用模型并逐段返回生成文本。

        空 chunk、没有 choices 的 chunk 或没有文本的 delta
        会被忽略，不向上层输出。
        """
        request_options: dict[str, Any] = {
            "model": model,
            "messages": messages,
            "temperature": temperature,
            "stream": True,
        }

        if self._thinking_enabled is not None:
            request_options["extra_body"] = {
                "thinking": {
                    "type": (
                        "enabled"
                        if self._thinking_enabled
                        else "disabled"
                    ),
                }
            }

        if self._reasoning_effort is not None:
            request_options["reasoning_effort"] = (
                self._reasoning_effort
            )

        stream = await self._client.chat.completions.create(
            **request_options
        )

        async for chunk in stream:
            if not getattr(chunk, "choices", None):
                continue

            delta = chunk.choices[0].delta
            content = getattr(delta, "content", None)

            if content:
                yield content


VisionChatMessage = dict[str, Any]


class VisionAnalysisError(Exception):
    """
    视觉分析失败的基类，只携带固定安全消息。

    四个子类都可以被统一捕获；调用方不需要依赖错误文本判断类型。
    VisionOutputInvalidError 定义在视觉分析服务里，同样继承本类。
    """

    message = "视觉分析失败"

    def __init__(self) -> None:
        super().__init__(self.message)


class VisionModelUnavailableError(VisionAnalysisError):
    """模型调用在传输层失败：技术失败，不做格式修复。"""

    message = "视觉模型当前不可用"


class VisionModelTimeoutError(VisionAnalysisError):
    """模型调用超时：技术失败，不做格式修复。"""

    message = "视觉模型调用超时"


class VisionModelOutputError(VisionAnalysisError):
    """响应形状不可用：空 choices、缺 message、非字符串或空白 content。"""

    message = "视觉模型输出不可用"


def _require_message_content(response: Any) -> str:
    """
    取出第一个候选的非空文本内容。

    响应形状不合法时统一转成安全的模型输出错误，
    不把原始响应带进异常。
    """
    choices = getattr(response, "choices", None)

    if not choices:
        raise VisionModelOutputError

    message = getattr(choices[0], "message", None)

    if message is None:
        raise VisionModelOutputError

    content = getattr(message, "content", None)

    if not isinstance(content, str) or not content.strip():
        raise VisionModelOutputError

    return content


def _map_vision_provider_error(error: BaseException) -> VisionAnalysisError:
    """
    把 SDK 与传输层异常映射成稳定的视觉错误。

    超时必须先判：openai 的 APITimeoutError 继承 APIConnectionError，
    isinstance(..., TimeoutError) 为 False，若只判内置 TimeoutError 就会被
    误归入 unavailable，进而错失"技术失败不修复"的正确分流。
    """
    from openai import (  # 延迟导入模型 SDK 的异常类型。
        APITimeoutError,
    )

    if isinstance(error, (APITimeoutError, TimeoutError)):
        return VisionModelTimeoutError()

    return VisionModelUnavailableError()


class VisionLLMClient(Protocol):
    """
    Agent 所依赖的非流式视觉客户端协议。

    与流式协议分开：多模态和非流式行为不隐式塞进 stream_chat()。
    """

    async def complete_vision(
        self,
        *,
        messages: list[VisionChatMessage],
        model: str,
        temperature: float,
    ) -> str:
        """返回一次完整的多模态 JSON 文本响应。"""
        ...


class OpenAICompatibleVisionLLMClient:
    """
    基于 OpenAI-compatible SDK 的非流式视觉客户端。

    每次调用固定 stream=False、temperature=0、
    response_format={"type": "json_object"}。temperature 参数只为协议
    对称保留：适配器不接受调用方改写它。

    模型 SDK 异常统一转成不含 endpoint、密钥、请求正文或原始响应的
    安全错误，并且不保留 SDK 异常作为 cause 或 context：SDK 异常对象
    内部持有 httpx.Request，其 URL 带供应商地址与凭据。
    """

    def __init__(self, client: Any) -> None:
        self._client = client

    async def complete_vision(
        self,
        *,
        messages: list[VisionChatMessage],
        model: str,
        temperature: float,
    ) -> str:
        request_options: dict[str, Any] = {
            "model": model,
            "messages": messages,
            "temperature": 0,
            "stream": False,
            "response_format": {"type": "json_object"},
        }

        failure: VisionAnalysisError | None = None

        try:
            response = await self._client.chat.completions.create(
                **request_options
            )
        except VisionAnalysisError:
            raise
        except Exception as error:
            failure = _map_vision_provider_error(error)

        if failure is not None:
            # 在 except 块之外抛出：__cause__ 与 __context__ 都不再指向
            # SDK 异常，请求 URL 也就不会随异常链被格式化进日志或报告。
            raise failure

        return _require_message_content(response)