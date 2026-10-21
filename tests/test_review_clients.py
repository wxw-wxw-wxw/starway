"""
复习结构化模型客户端的解析、超时和错误映射测试。
"""

import asyncio  # 验证总超时和取消不会被吞掉。
import json  # 构造模型返回的 JSON 文本。
from types import SimpleNamespace  # 模拟异步模型 SDK 的最小响应结构。

import httpx  # 构造 SDK 异常所需的请求对象。
import openai  # 使用真实的 SDK 异常类型验证错误映射。
import pytest  # 表驱动覆盖非法模型输出。

from agent.review.clients import (  # 测试结构化客户端和严格解析器。
    OpenAIReviewModelClient,
    ReviewModelTimeoutError,
    ReviewModelUnavailableError,
    ReviewOutputInvalidError,
    build_review_model_client,
    parse_review_model_json,
)
from agent.review.schemas import (  # 使用真实的复习结构作为校验目标。
    MAX_REVIEW_GRADING_RULE_ITEM_COUNT,
    ReviewEvaluationOutput,
    ReviewGenerationOutput,
)
from contracts.agent_runtime import (
    MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
)


SECRET_MARKER = "内部推理不应出现在安全消息里"


def valid_evaluation_text() -> str:
    """返回一份合法的评价 JSON 文本。"""
    return json.dumps(
        {
            "result": "partial",
            "confidence": 0.6,
            "feedback": "思路正确，但漏掉了单位换算。",
            "reason": "结论对，过程缺一步。",
        },
        ensure_ascii=False,
    )


def valid_generation_text() -> str:
    """返回一份合法的出题 JSON 文本。"""
    return json.dumps(
        {
            "question_content": "解方程 2x + 3 = 7。",
            "question_type": "calculation",
            "difficulty": "basic",
            "standard_answer": "x = 2",
            "grading_rules": {
                "version": 1,
                "items": [
                    {
                        "criterion": "解出 x = 2",
                        "points": 2,
                    }
                ],
            },
            "knowledge_points": ["一元一次方程"],
        },
        ensure_ascii=False,
    )


def completion_response(
    content: str | None,
) -> SimpleNamespace:
    """构造非流式补全响应。"""
    return SimpleNamespace(
        choices=[
            SimpleNamespace(
                message=SimpleNamespace(
                    content=content,
                )
            )
        ]
    )


class FakeCompletions:
    """记录调用参数并按需返回内容、延迟或异常。"""

    def __init__(
        self,
        *,
        content: str | None = None,
        error: Exception | None = None,
        response: SimpleNamespace | None = None,
        delay_seconds: float = 0.0,
    ) -> None:
        self.received_arguments: (
            dict[str, object] | None
        ) = None
        self.call_count = 0
        self._content = content
        self._error = error
        self._response = response
        self._delay_seconds = delay_seconds

    async def create(self, **kwargs):
        self.received_arguments = kwargs
        self.call_count += 1

        if self._delay_seconds:
            await asyncio.sleep(
                self._delay_seconds
            )

        if self._error is not None:
            raise self._error

        if self._response is not None:
            return self._response

        return completion_response(self._content)


class FakeModelClient:
    """提供与异步模型 SDK 相同的最小属性结构。"""

    def __init__(
        self,
        completions: FakeCompletions,
    ) -> None:
        self.completions = completions
        self.chat = SimpleNamespace(
            completions=completions,
        )


def build_client(
    completions: FakeCompletions,
) -> OpenAIReviewModelClient:
    """返回使用假 SDK 的结构化客户端。"""
    return OpenAIReviewModelClient(
        FakeModelClient(completions)
    )


async def complete_evaluation(
    completions: FakeCompletions,
) -> ReviewEvaluationOutput:
    """用固定参数调用一次结构化补全。"""
    return await build_client(
        completions
    ).complete_structured(
        schema=ReviewEvaluationOutput,
        messages=[
            {
                "role": "user",
                "content": "请评价学生答案",
            }
        ],
        model="review-model",
        max_output_tokens=1200,
        timeout_seconds=5.0,
    )


async def test_complete_structured_returns_validated_structure():
    """合法 JSON 直接返回校验通过的结构，并使用非流式请求。"""
    completions = FakeCompletions(
        content=valid_evaluation_text()
    )

    output = await complete_evaluation(completions)

    assert isinstance(output, ReviewEvaluationOutput)
    assert output.result == "partial"
    assert output.confidence == 0.6

    arguments = completions.received_arguments

    assert arguments is not None
    assert arguments["model"] == "review-model"
    assert arguments["temperature"] == 0
    assert arguments["max_tokens"] == 1200
    assert arguments["extra_body"] == {
        "thinking": {"type": "disabled"}
    }
    assert "stream" not in arguments
    # 不依赖供应商私有的结构化响应字段。
    assert "response_format" not in arguments


@pytest.mark.parametrize(
    "fence_language",
    ["", "json", "JSON"],
)
async def test_complete_structured_accepts_code_fence(
    fence_language: str,
):
    """整段包裹的合法代码围栏可以被去掉。"""
    content = (
        f"```{fence_language}\n"
        f"{valid_evaluation_text()}\n"
        "```"
    )

    output = await complete_evaluation(
        FakeCompletions(content=content)
    )

    assert output.result == "partial"


# 用例名单独作为 pytest id：模型返回文本可能长达上万字符，
# 直接拼进 id 会超过 Windows 环境变量长度上限。
INVALID_REVIEW_OUTPUTS: list[tuple[str, str]] = [
    (
        "畸形 JSON",
            '{"result": "partial", "confidence": 0.6',
        ),
        (
            "自然语言前缀",
            "好的，这是评价："
            + valid_evaluation_text(),
        ),
        (
            "JSON 之后的额外文本",
            valid_evaluation_text() + "\n希望有帮助。",
        ),
        (
            "围栏外还有说明文本",
            "如下：\n```json\n"
            + valid_evaluation_text()
            + "\n```",
        ),
        (
            "围栏语言标记非法",
            "```python\n"
            + valid_evaluation_text()
            + "\n```",
        ),
        (
            "围栏不闭合",
            "```json\n" + valid_evaluation_text(),
        ),
        (
            "顶层是数组",
            "[" + valid_evaluation_text() + "]",
        ),
        (
            "顶层是字符串",
            '"applied"',
        ),
        (
            "空对象",
            "{}",
        ),
        (
            "缺字段",
            '{"result": "partial", "confidence": 0.6}',
        ),
        (
            "额外字段",
            valid_evaluation_text()[:-1] + ',"points": 3}',
        ),
        (
            "非法评价枚举",
            json.dumps(
                {
                    "result": "unknown",
                    "confidence": 0.6,
                    "feedback": "反馈",
                    "reason": "",
                },
                ensure_ascii=False,
            ),
        ),
        (
            "置信度越界",
            json.dumps(
                {
                    "result": "passed",
                    "confidence": 1.5,
                    "feedback": "反馈",
                    "reason": "",
                },
                ensure_ascii=False,
            ),
        ),
        (
            "公开反馈超长",
            json.dumps(
                {
                    "result": "passed",
                    "confidence": 0.6,
                    "feedback": (
                        "反"
                        * (
                            MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH
                            + 1
                        )
                    ),
                    "reason": "",
                },
                ensure_ascii=False,
            ),
        ),
        (
            "重复字段",
            '{"result": "passed", "result": "failed",'
            ' "confidence": 0.6, "feedback": "反馈",'
            ' "reason": ""}',
        ),
        (
            "非法数值",
            '{"result": "passed", "confidence": NaN,'
            ' "feedback": "反馈", "reason": ""}',
        ),
]


@pytest.mark.parametrize(
    ("name", "content"),
    INVALID_REVIEW_OUTPUTS,
    ids=[name for name, _ in INVALID_REVIEW_OUTPUTS],
)
async def test_complete_structured_rejects_invalid_output(
    name: str,
    content: str,
):
    """非法 JSON、额外文本、额外字段和非法评价一律失败。"""
    with pytest.raises(
        ReviewOutputInvalidError
    ) as error:
        await complete_evaluation(
            FakeCompletions(content=content)
        )

    assert error.value.code == "review_output_invalid"
    assert error.value.retryable is True


async def test_complete_structured_does_not_retry_invalid_output():
    """非法输出只调用一次模型，不自动重试。"""
    completions = FakeCompletions(content="这不是 JSON")

    with pytest.raises(ReviewOutputInvalidError):
        await complete_evaluation(completions)

    assert completions.call_count == 1


async def test_complete_structured_hides_model_text_in_errors():
    """安全消息不包含模型原文和内部推理。"""
    completions = FakeCompletions(
        content=(
            "根据" + SECRET_MARKER + "，"
            "答案是：" + valid_generation_text()
        )
    )

    with pytest.raises(
        ReviewOutputInvalidError
    ) as error:
        await complete_evaluation(completions)

    assert SECRET_MARKER not in str(error.value)
    assert SECRET_MARKER not in error.value.safe_message


async def test_complete_structured_hides_model_text_in_exception_cause():
    """结构校验失败时异常链同样只保留字段定位，不保留隐藏字段正文。"""
    payload = json.loads(valid_evaluation_text())
    payload["reason"] = SECRET_MARKER * 400
    completions = FakeCompletions(
        content=json.dumps(payload, ensure_ascii=False)
    )

    with pytest.raises(
        ReviewOutputInvalidError
    ) as error:
        await complete_evaluation(completions)

    cause = error.value.__cause__
    assert cause is not None
    cause_text = str(cause)
    # 字段名和错误类型可以进日志，隐藏字段的正文不行。
    assert "reason" in cause_text
    assert "string_too_long" in cause_text
    assert "input_value" not in cause_text
    # Pydantic 默认只保留首尾片段，片段同样属于正文。
    assert SECRET_MARKER[:8] not in cause_text
    assert SECRET_MARKER[-6:] not in cause_text
    assert SECRET_MARKER not in repr(cause.args)


async def test_complete_structured_parses_generation_output():
    """出题结构同样通过统一入口解析。"""
    output = await build_client(
        FakeCompletions(content=valid_generation_text())
    ).complete_structured(
        schema=ReviewGenerationOutput,
        messages=[
            {
                "role": "user",
                "content": "请出题",
            }
        ],
        model="review-model",
        max_output_tokens=2000,
        timeout_seconds=5.0,
    )

    assert output.question_content == "解方程 2x + 3 = 7。"
    assert output.grading_rules.items[0].points == 2
    assert (
        len(output.grading_rules.items)
        <= MAX_REVIEW_GRADING_RULE_ITEM_COUNT
    )


async def test_complete_text_maps_provider_timeout():
    """供应商超时映射成 review_timeout。"""
    request = httpx.Request(
        "POST",
        "https://model.example/v1/chat/completions",
    )
    completions = FakeCompletions(
        error=openai.APITimeoutError(
            request=request
        )
    )

    with pytest.raises(
        ReviewModelTimeoutError
    ) as error:
        await complete_evaluation(completions)

    assert error.value.code == "review_timeout"


@pytest.mark.parametrize(
    "provider_error",
    [
        openai.APIConnectionError(
            request=httpx.Request(
                "POST",
                "https://model.example/v1/chat/completions",
            )
        ),
        openai.APIStatusError(
            "服务端错误",
            response=httpx.Response(
                503,
                request=httpx.Request(
                    "POST",
                    "https://model.example/v1/chat/completions",
                ),
            ),
            body=None,
        ),
    ],
)
async def test_complete_text_maps_provider_error(
    provider_error: Exception,
):
    """其余供应商错误映射成 review_model_unavailable。"""
    completions = FakeCompletions(
        error=provider_error
    )

    with pytest.raises(
        ReviewModelUnavailableError
    ) as error:
        await complete_evaluation(completions)

    assert error.value.code == "review_model_unavailable"
    assert error.value.retryable is True
    assert "503" not in str(error.value)


async def test_complete_text_applies_total_timeout():
    """超过总超时的调用被中止并映射成 review_timeout。"""
    completions = FakeCompletions(
        content=valid_evaluation_text(),
        delay_seconds=5.0,
    )

    with pytest.raises(ReviewModelTimeoutError):
        await build_client(
            completions
        ).complete_structured(
            schema=ReviewEvaluationOutput,
            messages=[
                {
                    "role": "user",
                    "content": "请评价学生答案",
                }
            ],
            model="review-model",
            max_output_tokens=1200,
            timeout_seconds=0.01,
        )


async def test_complete_text_propagates_cancellation():
    """上层取消必须原样传播，不能被当成模型错误。"""
    completions = FakeCompletions(
        content=valid_evaluation_text(),
        delay_seconds=5.0,
    )
    task = asyncio.create_task(
        complete_evaluation(completions)
    )

    await asyncio.sleep(0.01)
    task.cancel()

    with pytest.raises(asyncio.CancelledError):
        await task


@pytest.mark.parametrize(
    "response",
    [
        SimpleNamespace(choices=[]),
        completion_response(None),
        completion_response(""),
        completion_response("   "),
    ],
)
async def test_complete_text_rejects_empty_model_content(
    response: SimpleNamespace,
):
    """没有候选或没有正文时按供应商故障处理。"""
    completions = FakeCompletions(
        response=response
    )

    with pytest.raises(
        ReviewModelUnavailableError
    ):
        await complete_evaluation(completions)


def test_build_review_model_client_applies_review_timeouts():
    """复习客户端使用连接/首字节超时，并且不自动重试。"""
    client = build_review_model_client(
        api_key="test-key",
        base_url="https://model.example/v1",
        connect_timeout_seconds=10.0,
        first_byte_timeout_seconds=120.0,
    )

    assert client.max_retries == 0
    assert client.timeout.connect == 10.0
    assert client.timeout.pool == 10.0
    assert client.timeout.read == 120.0
    assert client.timeout.write == 120.0


def test_parse_review_model_json_is_strict_for_object_payloads():
    """解析器要求顶层是对象，空白文本直接失败。"""
    assert (
        parse_review_model_json(
            valid_evaluation_text(),
            ReviewEvaluationOutput,
        ).result
        == "partial"
    )

    for content in ("", "   ", "null", "42"):
        with pytest.raises(
            ReviewOutputInvalidError
        ):
            parse_review_model_json(
                content,
                ReviewEvaluationOutput,
            )
