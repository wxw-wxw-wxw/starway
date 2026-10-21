"""
复习子 Agent 的结构化模型客户端。

设计边界：

1. 复用 Runtime 已有的 OpenAI-compatible SDK，不引入第二套 HTTP 客户端；
2. 非流式调用，先完成严格结构校验再把结构交给工作流；
3. 不假设供应商支持原生 JSON Schema：提示词要求只输出 JSON，
   必要时去掉整段合法代码围栏，再用 Pydantic 严格校验；
4. 非法 JSON、额外文本、额外字段和供应商错误一律显式失败，不自动重试。

该模块不负责：提示词构造、上下文加载、业务状态写入和用户可见文本。
"""

import asyncio
import json
from typing import Any, Protocol, TypeVar

from pydantic import BaseModel, ValidationError


ReviewOutputT = TypeVar(
    "ReviewOutputT",
    bound=BaseModel,
)


class ReviewModelError(RuntimeError):
    """
    复习模型调用可以交给上层的安全错误。

    code 会进入内部协议的错误事件；
    safe_message 可以直接展示给学生；
    原始异常通过异常链保留在服务端日志中，不进入消息文本；
    结构校验失败时链上只保留字段定位，模型正文一律不进异常链。
    """

    code = "review_model_error"

    # 三种失败都允许学生主动重试，但 Python 不自动重试。
    retryable = True

    def __init__(
        self,
        safe_message: str,
    ) -> None:
        super().__init__(safe_message)

        self.safe_message = safe_message


class ReviewModelUnavailableError(
    ReviewModelError
):
    """供应商不可用、连接失败或返回内容无法读取。"""

    code = "review_model_unavailable"

    def __init__(
        self,
        safe_message: str = (
            "复习模型暂时不可用，请稍后重试"
        ),
    ) -> None:
        super().__init__(safe_message)


class ReviewModelTimeoutError(
    ReviewModelError
):
    """连接、首字节或整次调用超时。"""

    code = "review_timeout"

    def __init__(
        self,
        safe_message: str = (
            "复习模型响应超时，可以重新发起本次复习"
        ),
    ) -> None:
        super().__init__(safe_message)


class ReviewOutputInvalidError(
    ReviewModelError
):
    """模型返回的不是合法 JSON 对象或不符合结构要求。"""

    code = "review_output_invalid"

    def __init__(
        self,
        safe_message: str = (
            "复习模型返回的内容不符合要求，"
            "请重新发起本次复习"
        ),
    ) -> None:
        super().__init__(safe_message)


class ReviewStructuredModel(Protocol):
    """
    出题与评价工作流依赖的最小结构化模型能力。

    自动化测试可以替换成假模型，不消耗真实模型额度。
    """

    async def complete_structured(
        self,
        *,
        schema: type[ReviewOutputT],
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
        timeout_seconds: float,
    ) -> ReviewOutputT:
        """请求一次非流式补全，并返回通过严格校验的结构。"""
        ...


def build_review_model_client(
    *,
    api_key: str,
    base_url: str,
    connect_timeout_seconds: float,
    first_byte_timeout_seconds: float,
) -> Any:
    """
    创建复习专用的 OpenAI-compatible 异步客户端。

    连接和首字节超时在 SDK 的 HTTP 层生效；
    生成与评价的总超时由 complete_structured 的调用方显式传入。

    max_retries=0：非法结构必须显式失败并由 Go 决定是否重试，
    Python 不能自动重复调用模型。

    write 使用首字节超时，避免较大的提示词在慢链路上
    被连接超时误杀。
    """
    from openai import (  # 延迟导入，避免模块导入期加载模型 SDK。
        AsyncOpenAI,
        Timeout,
    )

    return AsyncOpenAI(
        api_key=api_key,
        base_url=base_url,
        timeout=Timeout(
            connect=connect_timeout_seconds,
            read=first_byte_timeout_seconds,
            write=first_byte_timeout_seconds,
            pool=connect_timeout_seconds,
        ),
        max_retries=0,
    )


class OpenAIReviewModelClient:
    """
    非流式结构化模型客户端。

    它只持有一个已经配置好连接和首字节超时的 SDK 客户端，
    不访问数据库、Redis 或业务状态。
    """

    def __init__(
        self,
        client: Any,
    ) -> None:
        self._client = client

    async def complete_text(
        self,
        *,
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
        timeout_seconds: float,
    ) -> str:
        """
        请求一次非流式补全并返回原始文本。

        不使用供应商私有的结构化响应字段：
        提示词已经要求只输出 JSON，结构由 Pydantic 负责。
        """
        try:
            async with asyncio.timeout(
                timeout_seconds
            ):
                response = (
                    await self._client
                    .chat.completions.create(
                        model=model,
                        messages=messages,
                        temperature=0,
                        max_tokens=max_output_tokens,
                        extra_body={
                            "thinking": {
                                "type": "disabled",
                            },
                        },
                    )
                )
        except TimeoutError as exc:
            raise ReviewModelTimeoutError() from exc
        except Exception as exc:  # 供应商和传输层错误统一映射。
            raise _map_provider_error(exc) from exc

        return _extract_model_content(response)

    async def complete_structured(
        self,
        *,
        schema: type[ReviewOutputT],
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
        timeout_seconds: float,
    ) -> ReviewOutputT:
        """
        请求一次补全并立即做严格结构校验。

        结构非法时抛出 review_output_invalid，
        调用方不会拿到任何半成品结构。
        """
        content = await self.complete_text(
            messages=messages,
            model=model,
            max_output_tokens=max_output_tokens,
            timeout_seconds=timeout_seconds,
        )

        return parse_review_model_json(
            content,
            schema,
        )


def parse_review_model_json(
    content: str,
    schema: type[ReviewOutputT],
) -> ReviewOutputT:
    """
    严格解析模型返回的 JSON 文本。

    先去掉整段合法代码围栏，再要求顶层是 JSON 对象，
    最后按 schema 校验；任何一步不满足都是
    review_output_invalid，绝不返回部分结构。
    """
    payload = _load_json_object(content)

    try:
        return schema.model_validate(payload)
    except ValidationError as exc:
        raise ReviewOutputInvalidError() from (
            _sanitized_validation_error(exc)
        )


def _sanitized_validation_error(
    exc: ValidationError,
) -> ValueError:
    """
    把 Pydantic 校验错误压成只含字段路径与错误类型的说明。

    Pydantic 的默认文本会带上 input_value（模型原始输出的截断片段），
    隐藏参考答案和评分规则可能因此随异常链写进普通日志；这里只保留
    定位信息：异常链完整，但没有任何正文。
    """
    details: list[str] = []

    for error in exc.errors(
        include_input=False,
        include_url=False,
    ):
        location = ".".join(
            str(part) for part in error.get("loc") or ()
        )
        details.append(
            f"{location or '<model>'}：{error.get('type')}"
        )

    return ValueError(
        "复习输出结构不匹配："
        + "; ".join(details)
    )


def _extract_model_content(
    response: Any,
) -> str:
    """
    读取非流式响应的正文。

    没有候选或正文不是非空文本时按供应商故障处理，
    不把空内容当成“合法但空”的结构。
    """
    choices = getattr(response, "choices", None)

    if not choices:
        raise ReviewModelUnavailableError(
            "复习模型没有返回候选，请稍后重试"
        )

    content = getattr(
        choices[0].message,
        "content",
        None,
    )

    if (
        not isinstance(content, str)
        or not content.strip()
    ):
        raise ReviewModelUnavailableError(
            "复习模型没有返回可用内容，请稍后重试"
        )

    return content


def _map_provider_error(
    error: Exception,
) -> ReviewModelError:
    """
    把 SDK 和传输层异常映射成稳定的复习错误。

    只有超时可以被区分出来；其余供应商错误对上层
    都是“暂时不可用”，原始异常留在异常链里。
    """
    from openai import (  # 延迟导入模型 SDK 的异常类型。
        APITimeoutError,
    )

    if isinstance(error, APITimeoutError):
        return ReviewModelTimeoutError()

    return ReviewModelUnavailableError()


def _load_json_object(
    content: str,
) -> dict[str, Any]:
    """
    把模型文本解析成 JSON 对象。

    额外说明文本、截断的 JSON、重复字段、NaN 和
    顶层数组都在这里被拒绝。
    """
    text = _strip_review_code_fence(content)

    if not text.startswith("{"):
        raise ReviewOutputInvalidError(
            "复习模型返回的内容不是 JSON 对象，"
            "请重新发起本次复习"
        )

    try:
        payload = json.loads(
            text,
            object_pairs_hook=_reject_duplicate_keys,
            parse_constant=_reject_json_constant,
        )
    except json.JSONDecodeError as exc:
        raise ReviewOutputInvalidError() from exc

    if not isinstance(payload, dict):
        raise ReviewOutputInvalidError(
            "复习模型返回的 JSON 顶层必须是对象，"
            "请重新发起本次复习"
        )

    return payload


def _strip_review_code_fence(
    content: str,
) -> str:
    """
    去掉整段包裹的合法代码围栏。

    只有“整段恰好是一个围栏”才被接受：围栏外出现任何
    说明文本、围栏不闭合或使用未知语言标记都按非法输出处理。
    """
    text = content.strip()

    if not text.startswith("```"):
        return text

    lines = text.splitlines()

    language = (
        lines[0].strip()[3:].strip().lower()
    )

    if language not in {"", "json"}:
        raise ReviewOutputInvalidError(
            "复习模型返回的代码围栏语言标记不合法，"
            "请重新发起本次复习"
        )

    if (
        len(lines) < 2
        or lines[-1].strip() != "```"
    ):
        raise ReviewOutputInvalidError(
            "复习模型返回的代码围栏不完整，"
            "请重新发起本次复习"
        )

    return "\n".join(lines[1:-1]).strip()


def _reject_duplicate_keys(
    pairs: list[tuple[str, Any]],
) -> dict[str, Any]:
    """
    拒绝同一个对象里出现重复字段。

    重复字段的取值依赖解析器实现，
    JSON 结构校验必须在它进入业务之前失败。
    """
    payload: dict[str, Any] = {}

    for key, value in pairs:
        if key in payload:
            raise ReviewOutputInvalidError(
                "复习模型返回的 JSON 出现重复字段，"
                "请重新发起本次复习"
            )

        payload[key] = value

    return payload


def _reject_json_constant(
    constant: str,
) -> Any:
    """
    拒绝 JSON 标准之外的 NaN 和 Infinity。
    """
    raise ReviewOutputInvalidError(
        "复习模型返回的 JSON 含有非法数值，"
        "请重新发起本次复习"
    )
