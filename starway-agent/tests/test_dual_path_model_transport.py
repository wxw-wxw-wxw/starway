"""任务 7：单次传输、受控参数、响应分类、usage 逐字段消毒与视觉桥接测试。

假 SDK 与 httpx.MockTransport 都在本机进程内；不读凭据、不连真实端点。
"""
from __future__ import annotations

import asyncio
import traceback
from dataclasses import replace
from types import SimpleNamespace

import httpx
import pytest
from openai import (
    APIConnectionError,
    APIStatusError,
    APITimeoutError,
    AsyncOpenAI,
    AuthenticationError,
    BadRequestError,
    InternalServerError,
    PermissionDeniedError,
    RateLimitError,
)

from agent.dual_path.model_config import RoleModelSettings, frozen_capability
from agent.dual_path.model_transport import (
    MAX_ACCEPTED_BODY_BYTES,
    ModelTransportError,
    SingleShotModelTransport,
    VisionModelBridge,
    freeze_messages,
)

_FIXED_MODEL = "deepseek-flash"
_SDK_SECRET = "sdk secret marker zq17"

_BAD_PART_MARKER = "input_text"

_BODY_MARKER = "SYNTHETIC-BODY-MARKER-zq17"


# ---------------------------------------------------------------------------
# 假 SDK：with_options 返回自身并记录视图参数；create 记录每次请求 kwargs。
# ---------------------------------------------------------------------------


class _FakeCompletions:
    def __init__(self, sdk: "_FakeSdk") -> None:
        self._sdk = sdk

    async def create(self, **kwargs: object) -> object:
        self._sdk.requests.append(dict(kwargs))
        return await self._sdk.handler(self._sdk.requests, kwargs)


class _FakeSdk:
    def __init__(self, handler) -> None:
        self.handler = handler
        self.requests: list[dict[str, object]] = []
        self.options_views: list[dict[str, object]] = []
        self.chat = SimpleNamespace(completions=_FakeCompletions(self))

    def with_options(self, **kwargs: object) -> "_FakeSdk":
        self.options_views.append(dict(kwargs))
        return self


async def _completed(requests: list[dict[str, object]], kwargs: object) -> object:
    return _response()


def _response(
    content: object = "{}",
    *,
    finish_reason: object = "stop",
    usage: object = None,
    tool_calls: object = None,
    refusal: object = None,
) -> SimpleNamespace:
    message = SimpleNamespace(content=content, tool_calls=tool_calls, refusal=refusal)
    choice = SimpleNamespace(finish_reason=finish_reason, message=message)
    return SimpleNamespace(choices=[choice], usage=usage)


def _usage(**overrides: object) -> SimpleNamespace:
    values: dict[str, object] = {
        "prompt_tokens": 10,
        "completion_tokens": 5,
        "total_tokens": 15,
    }
    values.update(overrides)
    return SimpleNamespace(**values)


def _capability():
    capability = frozen_capability(_FIXED_MODEL, "chat")
    assert capability is not None
    return capability


def _settings(role: str = "solver", **overrides: object) -> RoleModelSettings:
    capability = overrides.pop("capability", None) or _capability()
    options: dict[str, object] = {
        "role": role,
        "model": capability.model,
        "mode": "chat",
        "capability": capability,
        "timeout_seconds": 30.0,
        "context_window_tokens": capability.context_window_tokens,
        "output_reserve_tokens": 6_000,
        "output_limit_tokens": 4_000,
        "output_limit_parameter": "max_tokens",
        "temperature": None,
        "thinking_enabled": False,
        "reasoning_effort": None,
        "response_format_json": True,
    }
    options.update(overrides)
    return RoleModelSettings(**options)


def _transport(handler=None, settings=None, role: str = "solver"):
    chosen = settings or _settings(role)
    sdk = _FakeSdk(handler or _completed)
    return SingleShotModelTransport(client=sdk, role=role, settings=chosen), sdk


def _bypassed_settings(template: RoleModelSettings, **overrides: object) -> RoleModelSettings:
    """按模板复制字段后改写单点，模拟绕过构造校验的历史对象（跳过 __post_init__）。"""
    bypassed = object.__new__(RoleModelSettings)
    for name, value in template.__dict__.items():
        object.__setattr__(bypassed, name, overrides.get(name, value))
    return bypassed


# ---------------------------------------------------------------------------
# 受控参数
# ---------------------------------------------------------------------------


async def test_request_uses_controlled_parameters_only():
    transport, sdk = _transport()
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "你好"}])
    assert outcome.outcome == "completed"
    assert outcome.content == "{}"
    assert sdk.requests == [
        {
            "model": _FIXED_MODEL,
            "messages": [{"role": "user", "content": "你好"}],
            "stream": False,
            "max_tokens": 4_000,
            "response_format": {"type": "json_object"},
            "timeout": 30.0,
            "extra_body": {"thinking": {"type": "disabled"}},
        }
    ]
    assert sdk.options_views == [{"max_retries": 0}]


async def test_temperature_is_sent_only_when_configured():
    transport, sdk = _transport(settings=_settings(temperature=0.0))
    await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert sdk.requests[0]["temperature"] == 0.0

    plain_transport, plain_sdk = _transport()
    await plain_transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert "temperature" not in plain_sdk.requests[0]


async def test_thinking_mode_sends_thinking_body_and_effort_without_temperature():
    capability = replace(_capability(), mode="chat_thinking", temperature_effective=False)
    settings = _settings(
        capability=capability,
        mode="chat_thinking",
        thinking_enabled=True,
        reasoning_effort="high",
    )
    transport, sdk = _transport(settings=settings)
    await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    kwargs = sdk.requests[0]
    assert kwargs["extra_body"] == {"thinking": {"type": "enabled"}}
    assert kwargs["reasoning_effort"] == "high"
    assert "temperature" not in kwargs


@pytest.mark.parametrize("role", ["solver", "vision"])
async def test_thinking_disabled_is_explicitly_sent_for_text_and_vision(role):
    settings = _settings(role=role)
    transport, sdk = _transport(settings=settings, role=role)
    await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    kwargs = sdk.requests[0]
    # 端点默认开启思考：关闭必须显式声明 disabled（type 键必需），且不得携带 reasoning_effort。
    assert kwargs["extra_body"] == {"thinking": {"type": "disabled"}}
    assert "reasoning_effort" not in kwargs


async def test_json_format_can_be_disabled_per_role():
    transport, sdk = _transport(settings=_settings(response_format_json=False))
    await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert "response_format" not in sdk.requests[0]


async def test_deadline_parameter_overrides_default_timeout():
    transport, sdk = _transport()
    await transport.complete_once(messages=[{"role": "user", "content": "x"}], deadline=1.25)
    assert sdk.requests[0]["timeout"] == 1.25

    default_transport, default_sdk = _transport()
    await default_transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert default_sdk.requests[0]["timeout"] == 30.0


# ---------------------------------------------------------------------------
# 传输入口校验：绕过构造的历史设置不得发出任何请求
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "overrides, expected_code",
    [
        (
            {"model": "other-model-zz"},
            "model_capability_mismatch",
        ),
        (
            {
                "mode": "chat_thinking",
                "thinking_enabled": True,
                "capability": replace(frozen_capability(_FIXED_MODEL, "chat_thinking"), output_limit_bounds_reasoning=None),
            },
            "output_limit_semantics_unknown",
        ),
    ],
)
async def test_transport_construction_rejects_settings_that_bypass_validation(
    overrides, expected_code
):
    template = _settings()
    sneaky = _bypassed_settings(template, **overrides)
    sdk = _FakeSdk(_completed)
    failure: BaseException | None = None
    outcome = None
    try:
        transport = SingleShotModelTransport(client=sdk, role="solver", settings=sneaky)
        outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    except BaseException as exc:
        failure = exc
    observed = {
        "requests": len(sdk.requests),
        "views": len(sdk.options_views),
        "code": getattr(failure, "code", None),
        "outcome": None if outcome is None else outcome.outcome,
    }
    # 非法情况零请求、零视图；红灯下会真实发出 1 次请求。
    assert observed == {"requests": 0, "views": 0, "code": expected_code, "outcome": None}


# ---------------------------------------------------------------------------
# 响应分类矩阵
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "factory, expected_outcome, expected_label",
    [
        (lambda: _response('{"a": 1}'), "completed", "stop"),
        (lambda: _response(None), "empty", "empty_content"),
        (lambda: _response("   "), "empty", "empty_content"),
        (lambda: _response("x", finish_reason="length"), "truncated", "length"),
        (lambda: _response(None, finish_reason="content_filter"), "refused", "content_filter"),
        (lambda: _response(None, refusal="I cannot help"), "refused", "refusal"),
        (
            lambda: _response(None, tool_calls=[SimpleNamespace(id="call-1")]),
            "bad_shape",
            "tool_calls_unsupported",
        ),
        (lambda: _response(None, finish_reason="tool_calls"), "bad_shape", "tool_calls_unsupported"),
        (lambda: _response("{}", finish_reason=None), "bad_shape", "shape_invalid"),
        (
            lambda: _response("{}", finish_reason="mystery_reason_zzz"),
            "unknown_finish_reason",
            "unknown_finish_reason",
        ),
        (lambda: _response(123), "bad_shape", "shape_invalid"),
    ],
)
async def test_response_classification_matrix(factory, expected_outcome, expected_label):
    async def handler(requests, kwargs, factory=factory):
        return factory()

    transport, sdk = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.outcome == expected_outcome
    assert outcome.finish_label == expected_label
    if expected_outcome != "completed":
        assert outcome.content is None
    if expected_outcome == "unknown_finish_reason":
        assert "mystery_reason_zzz" not in repr(outcome)
    assert len(sdk.requests) == 1


@pytest.mark.parametrize("choices", [[], None])
async def test_missing_or_empty_choices_are_bad_shape(choices):
    async def handler(requests, kwargs, choices=choices):
        return SimpleNamespace(choices=choices, usage=None)

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.outcome == "bad_shape"
    assert outcome.finish_label == "shape_invalid"


async def test_body_size_boundary_is_enforced():
    at_limit = "a" * MAX_ACCEPTED_BODY_BYTES
    over_limit = "a" * (MAX_ACCEPTED_BODY_BYTES + 1)

    async def handler_at(requests, kwargs):
        return _response(at_limit)

    transport, _ = _transport(handler=handler_at)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.outcome == "completed"
    assert outcome.content == at_limit

    async def handler_over(requests, kwargs):
        return _response(over_limit)

    over_transport, _ = _transport(handler=handler_over)
    over_outcome = await over_transport.complete_once(
        messages=[{"role": "user", "content": "x"}]
    )
    assert over_outcome.outcome == "bad_shape"
    assert over_outcome.finish_label == "content_too_large"
    assert over_outcome.content is None


async def test_unencodable_content_is_rejected_without_echo():
    async def handler(requests, kwargs):
        return _response("\ud800")

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.outcome == "bad_shape"
    assert outcome.finish_label == "content_encoding_invalid"
    assert outcome.content is None


async def test_single_shot_outcome_default_repr_never_carries_content():
    async def handler(requests, kwargs):
        return _response(_BODY_MARKER)

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    # 正文可被内部流程读取，但不得出现在默认展示里。
    assert outcome.content == _BODY_MARKER
    assert _BODY_MARKER not in repr(outcome)
    assert "completed" in repr(outcome)


# ---------------------------------------------------------------------------
# usage 逐字段消毒（不进入 TokenCharge）
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "raw_usage",
    [
        None,
        SimpleNamespace(prompt_tokens=None, completion_tokens=None, total_tokens=None),
    ],
)
async def test_absent_usage_is_reported_as_absent(raw_usage):
    async def handler(requests, kwargs, raw_usage=raw_usage):
        return _response(usage=raw_usage)

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.outcome == "completed"
    assert outcome.usage is None
    assert outcome.usage_diagnostics == ("usage_absent",)


async def test_illegal_usage_field_is_isolated_per_field():
    async def handler(requests, kwargs):
        return _response(usage=_usage(prompt_tokens="10"))

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.usage is not None
    assert outcome.usage.input_tokens is None
    assert outcome.usage.output_tokens == 5
    assert outcome.usage.total_tokens == 15
    assert outcome.usage_diagnostics == ("usage_field_invalid",)


async def test_float_and_negative_usage_fields_are_isolated():
    async def handler(requests, kwargs):
        return _response(usage=_usage(completion_tokens=5.0, total_tokens=-1))

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.usage is not None
    assert outcome.usage.input_tokens == 10
    assert outcome.usage.output_tokens is None
    assert outcome.usage.total_tokens is None
    assert outcome.usage_diagnostics == ("usage_field_invalid", "usage_field_invalid")


async def test_all_fields_illegal_reports_field_diagnostic_only():
    async def handler(requests, kwargs):
        return _response(usage=SimpleNamespace(prompt_tokens="a", completion_tokens="b"))

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.usage is None
    assert outcome.usage_diagnostics == ("usage_field_invalid", "usage_field_invalid")


async def test_reasoning_tokens_come_from_details_and_inclusion_from_capability():
    async def handler(requests, kwargs):
        return _response(
            usage=_usage(completion_tokens_details=SimpleNamespace(reasoning_tokens=3))
        )

    transport, _ = _transport(handler=handler)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.usage is not None
    assert outcome.usage.reasoning_tokens == 3
    assert outcome.usage.reasoning_included_in_output is None

    capability = replace(_capability(), usage_reasoning_included_in_output=True)
    settings = _settings(capability=capability)
    transport, _ = _transport(handler=handler, settings=settings)
    outcome = await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert outcome.usage is not None
    assert outcome.usage.reasoning_included_in_output is True


def test_usage_diagnostics_never_touch_token_charge_contract():
    from agent.dual_path import usage as usage_module

    assert "usage_field_invalid" not in usage_module.UsageAnomaly.__args__
    assert "usage_diagnostics" not in usage_module.TokenCharge.__dataclass_fields__


# ---------------------------------------------------------------------------
# 传输错误映射与异常链安全
# ---------------------------------------------------------------------------


def _sdk_error(factory):
    request = httpx.Request("POST", "https://example.invalid/v1/chat/completions")
    response = httpx.Response(500, request=request)
    if factory in (APITimeoutError, APIConnectionError):
        return factory(request=request)
    return factory(_SDK_SECRET, response=response, body=None)


@pytest.mark.parametrize(
    "factory, status, expected_code, expected_retryable",
    [
        (APITimeoutError, None, "model_transport_timeout", True),
        (APIConnectionError, None, "model_transport_connection", True),
        (RateLimitError, 429, "model_transport_rate_limited", True),
        (InternalServerError, 503, "model_transport_server_error", True),
        (AuthenticationError, 401, "model_transport_authentication", False),
        (PermissionDeniedError, 403, "model_transport_permission", False),
        (BadRequestError, 400, "model_transport_bad_request", False),
        (APIStatusError, 409, "model_transport_status", False),
        (APIStatusError, 429, "model_transport_rate_limited", True),
        (APIStatusError, 500, "model_transport_server_error", True),
    ],
)
async def test_transport_errors_map_to_fixed_codes_with_clean_chains(
    factory, status, expected_code, expected_retryable
):
    def build():
        request = httpx.Request("POST", "https://example.invalid/v1/chat/completions")
        if factory in (APITimeoutError, APIConnectionError):
            return factory(request=request)
        return factory(_SDK_SECRET, response=httpx.Response(status, request=request), body=None)

    async def handler(requests, kwargs):
        raise build()

    transport, _ = _transport(handler=handler)
    with pytest.raises(ModelTransportError) as excinfo:
        await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    error = excinfo.value
    assert error.code == expected_code
    assert error.retryable is expected_retryable
    assert _SDK_SECRET not in str(error)
    assert error.__cause__ is None
    assert error.__context__ is None
    formatted = "".join(traceback.format_exception(type(error), error, error.__traceback__))
    assert _SDK_SECRET not in formatted


async def test_unexpected_dependency_error_maps_to_unavailable():
    async def handler(requests, kwargs):
        raise RuntimeError(_SDK_SECRET)

    transport, _ = _transport(handler=handler)
    with pytest.raises(ModelTransportError) as excinfo:
        await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert excinfo.value.code == "model_transport_unavailable"
    assert excinfo.value.retryable is False
    assert excinfo.value.__context__ is None


async def test_cancelled_error_from_dependency_propagates_unchanged():
    async def handler(requests, kwargs):
        raise asyncio.CancelledError()

    transport, sdk = _transport(handler=handler)
    with pytest.raises(asyncio.CancelledError):
        await transport.complete_once(messages=[{"role": "user", "content": "x"}])
    assert len(sdk.requests) == 1


# ---------------------------------------------------------------------------
# 消息逐层冻结与拒绝
# ---------------------------------------------------------------------------


def test_freeze_messages_deep_copies_supported_structures():
    image = {"url": "https://example.invalid/a.png"}
    part_image = {"type": "image_url", "image_url": image}
    parts = [{"type": "text", "text": "看图"}, part_image]
    source = [{"role": "user", "content": parts}]
    frozen = freeze_messages(source)
    assert frozen == [
        {
            "role": "user",
            "content": [
                {"type": "text", "text": "看图"},
                {"type": "image_url", "image_url": {"url": "https://example.invalid/a.png"}},
            ],
        }
    ]
    image["url"] = "https://example.invalid/b.png"
    parts.append({"type": "text", "text": "追加"})
    source[0]["role"] = "assistant"
    assert frozen[0]["role"] == "user"
    assert frozen[0]["content"][1]["image_url"]["url"] == "https://example.invalid/a.png"
    assert len(frozen[0]["content"]) == 2


async def test_multimodal_structure_reaches_sdk_as_list_of_dicts():
    message = {
        "role": "user",
        "content": [
            {"type": "text", "text": "看图"},
            {"type": "image_url", "image_url": {"url": "https://example.invalid/a.png"}},
        ],
    }
    transport, sdk = _transport()
    await transport.complete_once(messages=[message, {"role": "assistant", "content": "好的"}])
    sent = sdk.requests[0]["messages"]
    assert isinstance(sent, list)
    assert sent[0] == message
    assert isinstance(sent[0]["content"], list)
    assert isinstance(sent[0]["content"][1]["image_url"], dict)


@pytest.mark.parametrize(
    "messages",
    [
        "not-a-list",
        [],
        ["plain-string"],
        [{"role": "user"}],
        [{"role": "user", "content": "x", "name": "n"}],
        [{"role": "user", "content": 123}],
        [{"role": "user", "content": []}],
        [{"role": "user", "content": [{"type": _BAD_PART_MARKER, "text": "x"}]}],
        [{"role": "user", "content": [{"type": "text", "text": "x", "extra": 1}]}],
        [{"role": "user", "content": [{"type": "text", "text": 7}]}],
        [{"role": "user", "content": [{"type": "image_url"}]}],
        [{"role": "user", "content": [{"type": "image_url", "image_url": {}}]}],
        [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": ""}}]}],
        [
            {
                "role": "user",
                "content": [
                    {"type": "image_url", "image_url": {"url": "u", "detail": "high"}}
                ],
            }
        ],
        [{"role": "", "content": "x"}],
    ],
)
def test_freeze_messages_rejects_unsupported_structures_without_echo(messages):
    with pytest.raises(ModelTransportError) as excinfo:
        freeze_messages(messages)
    assert excinfo.value.code == "model_message_unsupported"
    assert str(excinfo.value) == "消息结构不符合受控的多模态契约"
    assert _BAD_PART_MARKER not in str(excinfo.value)
    assert _BAD_PART_MARKER not in repr(excinfo.value)


async def test_invalid_message_shape_is_rejected_before_any_request():
    transport, sdk = _transport()
    with pytest.raises(ModelTransportError) as excinfo:
        await transport.complete_once(messages=[{"role": "user", "content": 123}])
    assert excinfo.value.code == "model_message_unsupported"
    assert sdk.requests == []


# ---------------------------------------------------------------------------
# 视觉桥接
# ---------------------------------------------------------------------------


async def test_vision_bridge_reports_capability_and_calls_exactly_once():
    settings = _settings(role="vision", output_limit_tokens=2_000)
    transport, sdk = _transport(settings=settings, role="vision")
    bridge = VisionModelBridge(transport=transport, settings=settings)
    capability = bridge.capability
    assert capability.max_output_tokens == 2_000
    assert capability.single_request_guaranteed is True
    assert capability.output_limit_enforced is True
    content = await bridge.complete_observation(messages=[{"role": "user", "content": "看图"}])
    assert content == "{}"
    assert len(sdk.requests) == 1


async def test_vision_bridge_rejects_mismatched_settings():
    settings = _settings(role="vision")
    transport, _ = _transport(settings=settings, role="vision")
    with pytest.raises(ValueError):
        VisionModelBridge(transport=transport, settings=_settings(role="vision"))
    with pytest.raises(ValueError):
        VisionModelBridge(transport=transport, settings=_settings())


class _StubRoleTransport:
    """只提供桥接初始化所需的同源视图；用于隔离桥接入口自身的校验。"""

    def __init__(self, *, settings: RoleModelSettings) -> None:
        self._settings = settings

    def role_binding(self) -> RoleModelSettings:
        return self._settings


def test_vision_bridge_refuses_unknown_capability_before_claiming_enforcement():
    template = _settings(role="vision")
    unknown = replace(_capability(), output_limit_bounds_reasoning=None)
    sneaky = _bypassed_settings(template, capability=unknown)
    claimed: bool | None = None
    failure: BaseException | None = None
    try:
        bridge = VisionModelBridge(
            transport=_StubRoleTransport(settings=sneaky), settings=sneaky
        )
        claimed = bridge.capability.output_limit_enforced
    except BaseException as exc:
        failure = exc
    observed = {"claimed": claimed, "code": getattr(failure, "code", None)}
    # 未知输出上限语义不得宣称“输出上限被强制”；红灯下 claimed=True 且无任何拒绝。
    assert observed == {"claimed": None, "code": "output_limit_semantics_unknown"}


@pytest.mark.parametrize(
    "factory",
    [
        lambda: _response("x", finish_reason="length"),
        lambda: _response(None),
        lambda: _response(None, tool_calls=[SimpleNamespace(id="call-1")]),
    ],
)
async def test_vision_bridge_failure_is_controlled_and_not_retried(factory):
    async def handler(requests, kwargs, factory=factory):
        return factory()

    settings = _settings(role="vision")
    transport, sdk = _transport(handler=handler, settings=settings, role="vision")
    bridge = VisionModelBridge(transport=transport, settings=settings)
    with pytest.raises(ModelTransportError) as excinfo:
        await bridge.complete_observation(messages=[{"role": "user", "content": "看图"}])
    assert excinfo.value.code == "vision_model_output_invalid"
    assert len(sdk.requests) == 1


# ---------------------------------------------------------------------------
# 共享真实 SDK 客户端：不关闭、不改全局、单次物理请求（反证锚点 CP②）
# ---------------------------------------------------------------------------


def _chat_payload(content: str) -> dict[str, object]:
    return {
        "id": "chatcmpl-mock",
        "object": "chat.completion",
        "created": 1,
        "model": _FIXED_MODEL,
        "choices": [
            {
                "index": 0,
                "finish_reason": "stop",
                "message": {"role": "assistant", "content": content},
            }
        ],
        "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
    }


async def test_shared_sdk_client_stays_open_and_unmodified():
    seen: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request)
        return httpx.Response(200, json=_chat_payload('{"ok": true}'))

    http_client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
    client = AsyncOpenAI(
        api_key="task7-fake-key",
        base_url="http://mock.invalid/v1",
        http_client=http_client,
        max_retries=2,
    )
    try:
        transport = SingleShotModelTransport(client=client, role="solver", settings=_settings())
        assert transport._client is not client
        outcome = await transport.complete_once(messages=[{"role": "user", "content": "你好"}])
        assert outcome.outcome == "completed"
        assert outcome.content == '{"ok": true}'
        assert len(seen) == 1
        assert client.is_closed() is False
        assert client.max_retries == 2
    finally:
        await http_client.aclose()


async def test_sdk_retry_is_disabled_so_a_failed_attempt_makes_one_http_request():
    seen: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request)
        if len(seen) == 1:
            return httpx.Response(
                503,
                json={"error": {"message": "upstream unavailable", "type": "server_error"}},
            )
        return httpx.Response(200, json=_chat_payload('{"ok": true}'))

    http_client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
    client = AsyncOpenAI(
        api_key="task7-fake-key",
        base_url="http://mock.invalid/v1",
        http_client=http_client,
        max_retries=2,
    )
    try:
        transport = SingleShotModelTransport(client=client, role="solver", settings=_settings())
        failure: ModelTransportError | None = None
        try:
            await transport.complete_once(messages=[{"role": "user", "content": "你好"}])
        except ModelTransportError as exc:  # 反证下 SDK 隐式重试会吞掉失败；先留住异常，计数断言优先。
            failure = exc
        # CP②：把 max_retries=0 改成 1 时，SDK 会重发第二次 HTTP 请求，此断言转红。
        assert len(seen) == 1
        assert failure is not None
        assert failure.code == "model_transport_server_error"
        assert failure.retryable is True
    finally:
        await http_client.aclose()
