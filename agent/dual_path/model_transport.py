"""双路径任务 7：既有 SDK 的单次传输、受控参数、usage 逐字段消毒与视觉桥接。

冻结口径：

- 一次物理 ``create``；关闭 SDK/包装层隐式重试（共享连接的 ``max_retries=0``
  视图）；``stream=False``；请求只用受控参数，不接受任意 kwargs/extra_body。
- 思考模式显式声明：端点默认开启思考，因此开启时发送 ``thinking.type=enabled``
  与 ``reasoning_effort``，关闭时发送 ``thinking.type=disabled`` 且不发送
  ``reasoning_effort``（两者组合会被端点拒绝）。
- 传输入口与视觉桥接入口在构造时复用 ``validate_role_settings``：绕过构造校验的
  历史设置不得创建 SDK 视图或发出任何请求。
- 响应级问题（截断/拒绝/空/坏形状/未知结束/超限/编码失败）**不抛异常**，返回
  受控结果；只有传输层失败才抛 ``ModelTransportError``（固定码＋可重试标记，
  不保留原始异常作为 cause/context，不输出 SDK 原始文本）。
- usage 逐字段消毒：某字段类型非法只把该字段置为未知，其余合法字段保留；关系
  矛盾交给任务 2 的 ``settle_model_tokens`` 分类；本层诊断标签放在
  ``usage_diagnostics``，不进入 ``TokenCharge``。
- 视觉消息逐层校验并复制（顺序与多模态结构原样，不转字符串、不丢图片），未知
  嵌套字段固定拒绝；SDK 参数仍保留 list/dict 形状。
"""
from __future__ import annotations

import asyncio
from collections.abc import Mapping, Sequence
from dataclasses import dataclass, field
from typing import Literal

from openai import (
    APIConnectionError,
    APIStatusError,
    APITimeoutError,
    AuthenticationError,
    BadRequestError,
    InternalServerError,
    PermissionDeniedError,
    RateLimitError,
)

from agent.dual_path.image_observation import VisionObservationCapability
from agent.dual_path.model_config import (
    ModelModeCapability,
    ModelRole,
    RoleModelSettings,
    validate_role_settings,
)
from agent.dual_path.usage import ReportedModelUsage

OutcomeKind = Literal[
    "completed",
    "truncated",
    "refused",
    "empty",
    "bad_shape",
    "unknown_finish_reason",
]

MAX_ACCEPTED_BODY_BYTES = 65_536

# ---------------------------------------------------------------------------
# 固定错误与受控标签
# ---------------------------------------------------------------------------

_FIXED_MESSAGES: dict[str, str] = {
    "model_transport_timeout": "模型请求局部超时",
    "model_transport_connection": "模型请求连接失败",
    "model_transport_rate_limited": "模型请求被限流",
    "model_transport_server_error": "模型服务暂时不可用",
    "model_transport_authentication": "模型凭据未通过认证",
    "model_transport_permission": "模型访问被拒绝",
    "model_transport_bad_request": "模型请求参数被拒绝",
    "model_transport_status": "模型请求返回了未获支持的响应状态",
    "model_transport_unavailable": "模型传输失败",
    "model_message_unsupported": "消息结构不符合受控的多模态契约",
    "vision_model_output_invalid": "视觉模型未返回受控的完整正文",
}

_RETRYABLE_CODES = frozenset(
    {
        "model_transport_timeout",
        "model_transport_connection",
        "model_transport_rate_limited",
        "model_transport_server_error",
    }
)


class ModelTransportError(RuntimeError):
    """传输固定错误：只带错误码与安全消息；可重试标记由固定码决定。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code

    @property
    def retryable(self) -> bool:
        return self.code in _RETRYABLE_CODES


def _fail_transport(code: str) -> "ModelTransportError":
    return ModelTransportError(_FIXED_MESSAGES[code], code=code)


def _map_transport_error(exc: Exception) -> ModelTransportError:
    if isinstance(exc, APITimeoutError):
        return _fail_transport("model_transport_timeout")
    if isinstance(exc, APIConnectionError):
        return _fail_transport("model_transport_connection")
    if isinstance(exc, RateLimitError):
        return _fail_transport("model_transport_rate_limited")
    if isinstance(exc, InternalServerError):
        return _fail_transport("model_transport_server_error")
    if isinstance(exc, AuthenticationError):
        return _fail_transport("model_transport_authentication")
    if isinstance(exc, PermissionDeniedError):
        return _fail_transport("model_transport_permission")
    if isinstance(exc, BadRequestError):
        return _fail_transport("model_transport_bad_request")
    if isinstance(exc, APIStatusError):
        status = getattr(exc, "status_code", None)
        if status == 429:
            return _fail_transport("model_transport_rate_limited")
        if type(status) is int and 500 <= status < 600:
            return _fail_transport("model_transport_server_error")
        return _fail_transport("model_transport_status")
    return _fail_transport("model_transport_unavailable")


# ---------------------------------------------------------------------------
# 单次结果
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class SingleShotOutcome:
    """一次物理请求的受控结果：正文、用量与固定标签，不含原始响应。

    ``content`` 退出默认 ``repr``：正文可被内部流程读取，但不得出现在默认展示里。
    """

    outcome: OutcomeKind
    content: str | None = field(repr=False)
    usage: ReportedModelUsage | None
    usage_diagnostics: tuple[str, ...]
    finish_label: str


# ---------------------------------------------------------------------------
# usage 逐字段消毒（不进入 TokenCharge；关系矛盾留给 settle_model_tokens）
# ---------------------------------------------------------------------------


def _sanitize_amount(value: object) -> int | None:
    if type(value) is int and value >= 0:
        return value
    return None


def _map_usage(
    raw_usage: object, *, capability: ModelModeCapability
) -> tuple[ReportedModelUsage | None, tuple[str, ...]]:
    if raw_usage is None:
        return None, ("usage_absent",)
    details = getattr(raw_usage, "completion_tokens_details", None)
    reasoning_raw = getattr(details, "reasoning_tokens", None) if details is not None else None
    pairs: tuple[tuple[str, object], ...] = (
        ("prompt_tokens", getattr(raw_usage, "prompt_tokens", None)),
        ("completion_tokens", getattr(raw_usage, "completion_tokens", None)),
        ("total_tokens", getattr(raw_usage, "total_tokens", None)),
        ("reasoning_tokens", reasoning_raw),
    )
    sanitized: dict[str, int | None] = {}
    diagnostics: list[str] = []
    for name, raw in pairs:
        value = _sanitize_amount(raw)
        if raw is not None and value is None:
            diagnostics.append("usage_field_invalid")
        sanitized[name] = value
    if all(value is None for value in sanitized.values()):
        if not diagnostics:
            diagnostics.append("usage_absent")
        return None, tuple(diagnostics)
    usage = ReportedModelUsage(
        input_tokens=sanitized["prompt_tokens"],
        output_tokens=sanitized["completion_tokens"],
        reasoning_tokens=sanitized["reasoning_tokens"],
        total_tokens=sanitized["total_tokens"],
        reasoning_included_in_output=capability.usage_reasoning_included_in_output,
    )
    return usage, tuple(diagnostics)


# ---------------------------------------------------------------------------
# 消息逐层校验与复制
# ---------------------------------------------------------------------------

_MESSAGE_KEYS = frozenset({"role", "content"})
_TEXT_PART_KEYS = frozenset({"type", "text"})
_IMAGE_PART_KEYS = frozenset({"type", "image_url"})
_IMAGE_KEYS = frozenset({"url"})


def _reject_message() -> "ModelTransportError":
    return _fail_transport("model_message_unsupported")


def _freeze_parts(parts: Sequence[object]) -> list[dict[str, object]]:
    if not parts:
        raise _reject_message()
    frozen: list[dict[str, object]] = []
    for part in parts:
        if not isinstance(part, Mapping):
            raise _reject_message()
        part_type = part.get("type")
        if part_type == "text":
            if frozenset(part.keys()) != _TEXT_PART_KEYS:
                raise _reject_message()
            text = part["text"]
            if type(text) is not str:
                raise _reject_message()
            frozen.append({"type": "text", "text": text})
            continue
        if part_type == "image_url":
            if frozenset(part.keys()) != _IMAGE_PART_KEYS:
                raise _reject_message()
            image = part["image_url"]
            if not isinstance(image, Mapping) or frozenset(image.keys()) != _IMAGE_KEYS:
                raise _reject_message()
            url = image["url"]
            if type(url) is not str or not url:
                raise _reject_message()
            frozen.append({"type": "image_url", "image_url": {"url": url}})
            continue
        raise _reject_message()
    return frozen


def freeze_messages(messages: object) -> list[dict[str, object]]:
    """逐层校验并复制消息（首次 await 之前调用）：未知嵌套字段固定拒绝。"""
    if (
        not isinstance(messages, Sequence)
        or isinstance(messages, (str, bytes))
        or not messages
    ):
        raise _reject_message()
    frozen: list[dict[str, object]] = []
    for message in messages:
        if not isinstance(message, Mapping):
            raise _reject_message()
        if frozenset(message.keys()) != _MESSAGE_KEYS:
            raise _reject_message()
        role = message["role"]
        if type(role) is not str or not role:
            raise _reject_message()
        content = message["content"]
        if type(content) is str:
            frozen.append({"role": role, "content": content})
            continue
        if isinstance(content, Sequence) and not isinstance(content, (str, bytes)):
            frozen.append({"role": role, "content": _freeze_parts(content)})
            continue
        raise _reject_message()
    return frozen


# ---------------------------------------------------------------------------
# 请求与响应
# ---------------------------------------------------------------------------


def _build_request_kwargs(
    settings: RoleModelSettings, messages: list[dict[str, object]]
) -> dict[str, object]:
    kwargs: dict[str, object] = {
        "model": settings.model,
        "messages": messages,
        "stream": False,
        settings.output_limit_parameter: settings.output_limit_tokens,
    }
    if settings.response_format_json:
        kwargs["response_format"] = {"type": "json_object"}
    if settings.temperature is not None:
        kwargs["temperature"] = settings.temperature
    if settings.thinking_enabled:
        kwargs["extra_body"] = {"thinking": {"type": "enabled"}}
        kwargs["reasoning_effort"] = settings.reasoning_effort
    else:
        # 端点默认开启思考：非思考模式必须显式关闭（type 键必需），且关闭时
        # 不发送 reasoning_effort，保持与已验证的 chat 能力、输出预留和温度口径一致。
        kwargs["extra_body"] = {"thinking": {"type": "disabled"}}
    return kwargs


def _content_failure(content: str) -> SingleShotOutcome | None:
    try:
        encoded = content.encode("utf-8")
    except UnicodeEncodeError:
        return SingleShotOutcome(
            "bad_shape", None, None, (), "content_encoding_invalid"
        )
    if len(encoded) > MAX_ACCEPTED_BODY_BYTES:
        return SingleShotOutcome("bad_shape", None, None, (), "content_too_large")
    return None


def _classify_response(
    response: object, *, capability: ModelModeCapability
) -> SingleShotOutcome:
    usage, usage_diagnostics = _map_usage(getattr(response, "usage", None), capability=capability)
    choices = getattr(response, "choices", None)
    if (
        not isinstance(choices, Sequence)
        or isinstance(choices, (str, bytes))
        or not choices
    ):
        return SingleShotOutcome("bad_shape", None, usage, usage_diagnostics, "shape_invalid")
    choice = choices[0]
    finish_reason = getattr(choice, "finish_reason", None)
    message = getattr(choice, "message", None)
    content = getattr(message, "content", None)
    tool_calls = getattr(message, "tool_calls", None)
    refusal = getattr(message, "refusal", None)

    if tool_calls:
        return SingleShotOutcome(
            "bad_shape", None, usage, usage_diagnostics, "tool_calls_unsupported"
        )
    if finish_reason == "tool_calls":
        return SingleShotOutcome(
            "bad_shape", None, usage, usage_diagnostics, "tool_calls_unsupported"
        )
    if finish_reason == "length":
        return SingleShotOutcome("truncated", None, usage, usage_diagnostics, "length")
    if finish_reason == "content_filter":
        return SingleShotOutcome(
            "refused", None, usage, usage_diagnostics, "content_filter"
        )
    if type(refusal) is str and refusal:
        return SingleShotOutcome("refused", None, usage, usage_diagnostics, "refusal")
    if finish_reason == "stop":
        if content is None:
            return SingleShotOutcome("empty", None, usage, usage_diagnostics, "empty_content")
        if type(content) is not str:
            return SingleShotOutcome(
                "bad_shape", None, usage, usage_diagnostics, "shape_invalid"
            )
        if not content.strip():
            return SingleShotOutcome("empty", None, usage, usage_diagnostics, "empty_content")
        failure = _content_failure(content)
        if failure is not None:
            return SingleShotOutcome(
                failure.outcome, None, usage, usage_diagnostics, failure.finish_label
            )
        return SingleShotOutcome(
            "completed", content, usage, usage_diagnostics, "stop"
        )
    if finish_reason is None or type(finish_reason) is not str:
        return SingleShotOutcome("bad_shape", None, usage, usage_diagnostics, "shape_invalid")
    # 未知结束原因：只给固定标签，不把原字符串放进错误、repr 或调用记录。
    return SingleShotOutcome(
        "unknown_finish_reason", None, usage, usage_diagnostics, "unknown_finish_reason"
    )


# ---------------------------------------------------------------------------
# 单次传输
# ---------------------------------------------------------------------------


class SingleShotModelTransport:
    """同一共享 SDK 连接上的单角色单次视图：不预留/结算/重试/修复/发布。"""

    def __init__(
        self, *, client: object, role: ModelRole, settings: RoleModelSettings
    ) -> None:
        if not callable(getattr(client, "with_options", None)):
            raise ValueError("模型 SDK 客户端无效")
        if role != settings.role:
            raise ValueError("传输角色与设置不一致")
        # 入口复用统一校验：绕过构造校验的设置不得创建视图或发出请求。
        validate_role_settings(settings)
        self._settings = settings
        # 共享连接只创建关闭隐式重试的视图，不修改原客户端全局参数。
        self._client = client.with_options(max_retries=0)

    @property
    def role(self) -> ModelRole:
        return self._settings.role

    def role_binding(self) -> RoleModelSettings:
        """只读角色视图：供调用层核对"传输与角色快照同源"。"""
        return self._settings

    async def complete_once(
        self, *, messages: object, deadline: float | None = None
    ) -> SingleShotOutcome:
        settings = self._settings
        frozen = freeze_messages(messages)
        kwargs = _build_request_kwargs(settings, frozen)
        kwargs["timeout"] = settings.timeout_seconds if deadline is None else deadline
        response: object = None
        failure: ModelTransportError | None = None
        try:
            response = await self._client.chat.completions.create(**kwargs)
        except asyncio.CancelledError:
            raise
        except Exception as exc:
            # 只映射受控类别；原始异常不保留为 cause/context（在 except 之外抛出）。
            failure = _map_transport_error(exc)
        if failure is not None:
            raise failure
        return _classify_response(response, capability=settings.capability)


# ---------------------------------------------------------------------------
# 视觉桥接
# ---------------------------------------------------------------------------


class VisionModelBridge:
    """任务 4 视觉依赖的单次适配：capability + complete_observation(messages=...)。

    内部只调用一次单次传输并返回字符串；不追加恢复循环、不预留/结算
    （工具层已有原子预留与恰一次结算），也不改旧视觉路径。
    """

    def __init__(
        self, *, transport: SingleShotModelTransport, settings: RoleModelSettings
    ) -> None:
        if settings.role != "vision":
            raise ValueError("视觉桥接只接受视觉角色设置")
        # 桥接入口同样执行统一校验：未知输出上限语义不得宣称“输出上限被强制”。
        validate_role_settings(settings)
        if transport.role_binding() is not settings:
            raise ValueError("视觉桥接的传输与角色设置不同源")
        self._transport = transport
        self._settings = settings

    @property
    def capability(self) -> VisionObservationCapability:
        return VisionObservationCapability(
            max_output_tokens=self._settings.output_limit_tokens,
            single_request_guaranteed=True,
            output_limit_enforced=True,
        )

    async def complete_observation(self, *, messages: object) -> str:
        outcome = await self._transport.complete_once(messages=messages)
        if outcome.outcome != "completed" or outcome.content is None:
            raise _fail_transport("vision_model_output_invalid")
        return outcome.content
