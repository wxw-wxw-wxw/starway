"""双路径任务 7：分角色模型配置、代码侧冻结能力记录与启用校验。

冻结口径：

- 能力语义（上下文窗口、单次输出上限、输出上限参数名、输出上限是否覆盖推理、
  usage 是否包含推理、温度是否生效）只来自本模块的代码侧冻结记录；环境变量只
  提供候选配置值，显式填写不会把"未确认"升级为"已核对"。
- 记录中语义仍为 ``None`` 的模式一律拒绝启用该模式：不自动关闭思考、不换模型、
  不静默降低输出；一次实验成功不构成依据，只接受权威文档或其他可靠依据。
- 未知输出约束不得伪装为已强制有界；窗口、输出上限与请求参数必须来自同一份
  冻结角色设置。
- 统一入口校验：构造、快照冻结、文字客户端与视觉桥接入口复用同一套能力核对
  （型号/模式匹配、窗口、参数名、输出上限、预留、推理边界与温度）；快照自行
  复制并冻结调用方容器，未知能力不得通过直接构造绕过。
- config/prompt/schema 版本标识必须由可信调用方显式提供、校验并冻结；快照与
  调用记录只保存版本标识，不保存 Prompt 或 schema 正文。
- 固定错误码与固定消息，不回显输入或秘密；本模块不读取环境文件、不导入旧
  ``core.database``/``ai_service``，环境映射由显式 ``Mapping`` 注入。
"""
from __future__ import annotations

import math
from dataclasses import dataclass, field, replace
from types import MappingProxyType
from typing import Literal, Mapping, NoReturn

from services.token_budget import TokenBudgetPolicy

Mode = Literal["chat", "chat_thinking"]
TextRole = Literal["classifier", "simple_generator", "solver", "checker"]
ModelRole = Literal["classifier", "simple_generator", "solver", "checker", "vision"]

TEXT_ROLES: tuple[TextRole, ...] = (
    "classifier",
    "simple_generator",
    "solver",
    "checker",
)
MODEL_ROLES: tuple[ModelRole, ...] = (*TEXT_ROLES, "vision")

_ENABLED_KEY = "AGENT_DUAL_PATH_ENABLED"
_PREFIX = "AGENT_DUAL_PATH_"

_ROLE_TOKENS: tuple[tuple[ModelRole, str], ...] = (
    ("simple_generator", "SIMPLE_GENERATOR"),
    ("classifier", "CLASSIFIER"),
    ("solver", "SOLVER"),
    ("checker", "CHECKER"),
    ("vision", "VISION"),
)

_COMMON_SUFFIXES = frozenset(
    {
        "MODEL",
        "TIMEOUT_SECONDS",
        "TEMPERATURE",
        "CONTEXT_WINDOW_TOKENS",
        "OUTPUT_RESERVE_TOKENS",
        "OUTPUT_LIMIT_TOKENS",
        "OUTPUT_LIMIT_PARAMETER",
        "RESPONSE_FORMAT_JSON_OBJECT",
    }
)
_TEXT_ONLY_SUFFIXES = frozenset({"THINKING_ENABLED", "REASONING_EFFORT"})

_TEXT_ALLOWED_SUFFIXES = _COMMON_SUFFIXES | _TEXT_ONLY_SUFFIXES

_REASONING_EFFORTS = frozenset({"low", "high", "max"})

# ---------------------------------------------------------------------------
# 固定错误：只带错误码与安全消息
# ---------------------------------------------------------------------------

_FIXED_MESSAGES: dict[str, str] = {
    "model_capability_missing": "该型号与模式没有已确认的能力记录",
    "model_capability_mismatch": "候选配置与能力记录不一致",
    "output_limit_missing": "启用时必须显式配置输出上限与输出上限参数",
    "output_limit_parameter_unsupported": "该输出上限参数未获能力记录支持",
    "output_limit_exceeds_capability": "请求的输出上限超过能力记录的最大输出",
    "output_limit_semantics_unknown": "输出上限是否覆盖推理仍未确认，拒绝启用该模式",
    "reasoning_bound_missing": "输出上限不覆盖推理但缺少有限推理上限",
    "output_reserve_below_allowed_total": "输出预留小于本次请求允许生成的总量",
    "temperature_ineffective_in_mode": "该模式下温度不生效，拒绝静默接受无效配置",
    "unknown_configuration_field": "存在未获支持的分角色配置项",
    "model_configuration_invalid": "分角色配置值无效",
    "role_not_configured": "该角色没有冻结配置",
    "version_metadata_missing": "启用时必须由可信调用方提供配置、提示与结构版本标识",
    "version_metadata_invalid": "配置、提示与结构版本标识无效",
}


class ModelConfigError(RuntimeError):
    """配置固定错误：只携带错误码与安全消息，不含输入回显与秘密。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


def _fail(code: str) -> NoReturn:
    raise ModelConfigError(_FIXED_MESSAGES[code], code=code)


# ---------------------------------------------------------------------------
# 代码侧冻结能力记录
# ---------------------------------------------------------------------------

_OFFICIAL_CHECK = "官方文档已核对（评审侧，2026-10-08），未做真实 API 验证"
_WINDOW_SOURCE = f"{_OFFICIAL_CHECK}：上下文窗口 1,048,576"
_MAX_OUTPUT_SOURCE = f"{_OFFICIAL_CHECK}：最大输出 393,216"
_LIMIT_PARAMETER_SOURCE = (
    f"{_OFFICIAL_CHECK}：Chat Completions 明确列出 max_tokens；"
    "max_completion_tokens 无依据，不作同受支持假设"
)
_TEMPERATURE_SOURCE = (
    "官方思考参数（评审侧，2026-10-08）：思考模式下 temperature 不生效"
)
_CHAT_MODE_SOURCE = "非思考模式不产生推理，输出上限即覆盖全部生成（按模式定义确定）"
_UNKNOWN_SOURCE = "未确认：无权威依据，保持拒绝启用该模式"
_THINKING_LIMIT_SOURCE = (
    "官方文档复核（2026-10-19）：https://api-docs.deepseek.com/api/create-chat-completion/ "
    "max_tokens 限制整个 generated completion；reasoning_tokens 是 completion_tokens_details 分项，"
    "因此该限制覆盖推理与正文。未以一次调用或测试替身推定供应商能力。"
)


@dataclass(frozen=True)
class ModelModeCapability:
    """一个(型号, 模式)的能力声明；每个事实带来源，语义未知用 None。

    ``output_limit_bounds_reasoning`` 为 None 表示"输出上限是否覆盖推理"尚未确认：
    此时既不能声明被强制有界，也不能计算本次请求允许生成的总量，一律拒绝启用。
    ``usage_reasoning_included_in_output`` 为 None 只影响结算口径（保守），不拒绝。
    """

    model: str
    mode: Mode
    context_window_tokens: int
    max_output_tokens: int
    supported_output_limit_parameters: frozenset[str]
    output_limit_bounds_reasoning: bool | None
    max_reasoning_tokens: int | None
    usage_reasoning_included_in_output: bool | None
    temperature_effective: bool | None
    provenance: tuple[str, ...] = ()

    def __post_init__(self) -> None:
        if type(self.model) is not str or not self.model:
            raise ValueError("能力记录型号必须是非空字符串")
        if self.mode not in ("chat", "chat_thinking"):
            raise ValueError("能力记录模式无效")
        if type(self.context_window_tokens) is not int or self.context_window_tokens <= 0:
            raise ValueError("能力记录窗口必须为正整数")
        if type(self.max_output_tokens) is not int or self.max_output_tokens <= 0:
            raise ValueError("能力记录最大输出必须为正整数")
        if self.max_output_tokens > self.context_window_tokens:
            raise ValueError("能力记录最大输出不得超过上下文窗口")
        if (
            type(self.supported_output_limit_parameters) is not frozenset
            or not self.supported_output_limit_parameters
            or any(
                type(item) is not str or not item
                for item in self.supported_output_limit_parameters
            )
        ):
            raise ValueError("能力记录输出上限参数集合无效")
        for value in (self.output_limit_bounds_reasoning, self.usage_reasoning_included_in_output, self.temperature_effective):
            if value is not None and type(value) is not bool:
                raise ValueError("能力记录语义字段必须是布尔值或未知")
        if self.max_reasoning_tokens is not None:
            if type(self.max_reasoning_tokens) is not int or self.max_reasoning_tokens <= 0:
                raise ValueError("能力记录推理上限必须为正整数")
            if self.output_limit_bounds_reasoning is not False:
                raise ValueError("推理上限只在输出上限不覆盖推理时有意义")
        if type(self.provenance) is not tuple or any(
            type(item) is not str or not item for item in self.provenance
        ):
            raise ValueError("能力记录来源必须是字符串元组")


# 代码侧冻结注册表：只读使用；新增或修改记录必须经审查改码（测试通过
# monkeypatch 注入已知语义记录，生产路径不允许运行时改写）。
_FROZEN_CAPABILITIES: dict[tuple[str, Mode], ModelModeCapability] = {
    ("deepseek-flash", "chat"): ModelModeCapability(
        model="deepseek-flash",
        mode="chat",
        context_window_tokens=1_048_576,
        max_output_tokens=393_216,
        supported_output_limit_parameters=frozenset({"max_tokens"}),
        output_limit_bounds_reasoning=True,
        max_reasoning_tokens=None,
        usage_reasoning_included_in_output=None,
        temperature_effective=True,
        provenance=(
            _WINDOW_SOURCE,
            _MAX_OUTPUT_SOURCE,
            _LIMIT_PARAMETER_SOURCE,
            _CHAT_MODE_SOURCE,
        ),
    ),
    ("deepseek-flash", "chat_thinking"): ModelModeCapability(
        model="deepseek-flash",
        mode="chat_thinking",
        context_window_tokens=1_048_576,
        max_output_tokens=393_216,
        supported_output_limit_parameters=frozenset({"max_tokens"}),
        output_limit_bounds_reasoning=True,
        max_reasoning_tokens=None,
        usage_reasoning_included_in_output=None,
        temperature_effective=False,
        provenance=(
            _WINDOW_SOURCE,
            _MAX_OUTPUT_SOURCE,
            _LIMIT_PARAMETER_SOURCE,
            _TEMPERATURE_SOURCE,
            _THINKING_LIMIT_SOURCE,
        ),
    ),
}


def frozen_capability(model: str, mode: str) -> ModelModeCapability | None:
    """按(型号, 模式)读取冻结能力记录；无记录返回 None（调用方拒绝启用）。"""
    if type(model) is not str or mode not in ("chat", "chat_thinking"):
        return None
    return _FROZEN_CAPABILITIES.get((model, mode))


# ---------------------------------------------------------------------------
# 可信版本元数据（只保存标识，不保存 Prompt/schema 正文）
# ---------------------------------------------------------------------------

_VERSION_FIELDS = ("config_version", "prompt_version", "schema_version")
_VERSION_IDENTIFIER_ALLOWED = frozenset(
    "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
)


def _validate_version_identifier(value: object) -> None:
    """版本标识只允许字母数字与 ``.``/``_``/``-``：既拒绝空值，也拒绝夹带正文。"""
    if type(value) is not str or not 0 < len(value) <= 128:
        _fail("version_metadata_invalid")
    if not set(value) <= _VERSION_IDENTIFIER_ALLOWED:
        _fail("version_metadata_invalid")


@dataclass(frozen=True)
class CallVersionMetadata:
    """一次调用的 config/prompt/schema 版本标识：由可信调用方显式提供并冻结。"""

    config_version: str
    prompt_version: str
    schema_version: str

    def __post_init__(self) -> None:
        for value in (
            self.config_version,
            self.prompt_version,
            self.schema_version,
        ):
            _validate_version_identifier(value)


def _freeze_versions(value: object) -> CallVersionMetadata:
    """复制并冻结版本元数据：只接受本类实例或恰好三键的显式映射，复制后与调用方容器隔离。"""
    if isinstance(value, CallVersionMetadata):
        return value
    if isinstance(value, Mapping):
        if frozenset(value.keys()) != frozenset(_VERSION_FIELDS):
            _fail("version_metadata_invalid")
        return CallVersionMetadata(
            config_version=value["config_version"],
            prompt_version=value["prompt_version"],
            schema_version=value["schema_version"],
        )
    _fail("version_metadata_invalid")


# ---------------------------------------------------------------------------
# 单角色冻结设置
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class RoleModelSettings:
    """单角色冻结设置：窗口/输出/请求参数同源，全部来自同一份能力记录。"""

    role: ModelRole
    model: str
    mode: Mode
    capability: ModelModeCapability
    timeout_seconds: float
    context_window_tokens: int
    output_reserve_tokens: int
    output_limit_tokens: int
    output_limit_parameter: str
    temperature: float | None
    thinking_enabled: bool
    reasoning_effort: str | None
    response_format_json: bool

    def __post_init__(self) -> None:
        if self.role not in MODEL_ROLES:
            raise ValueError("角色设置角色无效")
        if type(self.timeout_seconds) is not float or not math.isfinite(self.timeout_seconds) or self.timeout_seconds <= 0:
            raise ValueError("角色超时必须为正的有限数值")
        for value in (
            self.context_window_tokens,
            self.output_reserve_tokens,
            self.output_limit_tokens,
        ):
            if type(value) is not int or value <= 0:
                raise ValueError("角色窗口与输出数值必须为正整数")
        if type(self.output_limit_parameter) is not str or not self.output_limit_parameter:
            raise ValueError("输出上限参数名必须是非空字符串")
        if self.temperature is not None:
            if (
                type(self.temperature) is not float
                or not math.isfinite(self.temperature)
                or not 0.0 <= self.temperature <= 2.0
            ):
                raise ValueError("温度必须是 [0, 2] 的有限数值或未配置")
        if type(self.thinking_enabled) is not bool or type(self.response_format_json) is not bool:
            raise ValueError("思考与 JSON 开关必须是布尔值")
        if self.reasoning_effort is not None and self.reasoning_effort not in _REASONING_EFFORTS:
            raise ValueError("思考强度无效")
        if self.role == "vision":
            if self.thinking_enabled or self.mode != "chat":
                raise ValueError("视觉角色不启用思考模式")
        else:
            expected_mode = "chat_thinking" if self.thinking_enabled else "chat"
            if self.mode != expected_mode:
                raise ValueError("角色模式与思考开关不一致")
            if not self.thinking_enabled and self.reasoning_effort is not None:
                raise ValueError("未启用思考时不得配置思考强度")
        # 结构检查通过后立即执行完整能力校验：直接构造与工厂路径同一口径。
        validate_role_settings(self)

    @property
    def allowed_generation_total(self) -> int:
        """本次请求允许生成的总量：输出上限，加上不覆盖时的有限推理上限。"""
        if not self.thinking_enabled:
            return self.output_limit_tokens
        bounds = self.capability.output_limit_bounds_reasoning
        if bounds is None:
            _fail("output_limit_semantics_unknown")
        if bounds is True:
            return self.output_limit_tokens
        if self.capability.max_reasoning_tokens is None:
            _fail("reasoning_bound_missing")
        return self.output_limit_tokens + self.capability.max_reasoning_tokens


def validate_role_settings(settings: RoleModelSettings) -> None:
    """统一入口校验：型号/模式匹配、窗口、参数名、上限、推理边界、预留与温度。

    构造、快照冻结、文字客户端与视觉桥接入口都复用本函数：未知能力（语义为
    ``None``）一律拒绝，不得绕过，也不得宣称输出上限覆盖全部生成。
    """
    capability = settings.capability
    if not isinstance(capability, ModelModeCapability):
        _fail("model_capability_mismatch")
    if settings.model != capability.model or settings.mode != capability.mode:
        _fail("model_capability_mismatch")
    if settings.context_window_tokens != capability.context_window_tokens:
        _fail("model_capability_mismatch")
    if settings.output_limit_parameter not in capability.supported_output_limit_parameters:
        _fail("output_limit_parameter_unsupported")
    if settings.output_limit_tokens > capability.max_output_tokens:
        _fail("output_limit_exceeds_capability")
    if capability.output_limit_bounds_reasoning is None:
        # 未确认语义：不得启用该模式，也不得声称输出上限已覆盖全部生成。
        _fail("output_limit_semantics_unknown")
    if (
        settings.thinking_enabled
        and capability.output_limit_bounds_reasoning is False
        and capability.max_reasoning_tokens is None
    ):
        _fail("reasoning_bound_missing")
    if settings.output_reserve_tokens < settings.allowed_generation_total:
        _fail("output_reserve_below_allowed_total")
    if settings.temperature is not None and capability.temperature_effective is not True:
        _fail("temperature_ineffective_in_mode")


# ---------------------------------------------------------------------------
# 环境解析
# ---------------------------------------------------------------------------


def _require_raw_string(raw: object) -> str:
    if type(raw) is not str:
        _fail("model_configuration_invalid")
    return raw.strip()


def _parse_enabled(raw: object) -> bool:
    if raw is None:
        return False
    text = _require_raw_string(raw)
    if text == "true":
        return True
    if text == "false":
        return False
    _fail("model_configuration_invalid")


def _parse_bool(raw: object, *, default: bool) -> bool:
    if raw is None:
        return default
    text = _require_raw_string(raw)
    if text == "true":
        return True
    if text == "false":
        return False
    _fail("model_configuration_invalid")


def _parse_positive_int(raw: object, *, default: int | None) -> int:
    if raw is None:
        if default is None:
            _fail("model_configuration_invalid")
        return default
    text = _require_raw_string(raw)
    if not text.isdecimal():
        _fail("model_configuration_invalid")
    value = int(text)
    if value <= 0:
        _fail("model_configuration_invalid")
    return value


def _parse_positive_number(raw: object, *, default: float | None) -> float:
    if raw is None:
        if default is None:
            _fail("model_configuration_invalid")
        return default
    text = _require_raw_string(raw)
    try:
        value = float(text)
    except ValueError:
        _fail("model_configuration_invalid")
    if not math.isfinite(value) or value <= 0.0:
        _fail("model_configuration_invalid")
    return value


def _parse_temperature(raw: object) -> float | None:
    if raw is None:
        return None
    text = _require_raw_string(raw)
    try:
        value = float(text)
    except ValueError:
        _fail("model_configuration_invalid")
    if not math.isfinite(value) or not 0.0 <= value <= 2.0:
        _fail("model_configuration_invalid")
    return value


def _parse_optional_name(raw: object) -> str | None:
    if raw is None:
        return None
    text = _require_raw_string(raw)
    if not text or any(character.isspace() for character in text):
        _fail("model_configuration_invalid")
    return text


def _split_role_key(key: str) -> tuple[ModelRole | None, str | None]:
    for role, token in _ROLE_TOKENS:
        prefix = f"{_PREFIX}{token}_"
        if key.startswith(prefix):
            return role, key[len(prefix):]
    return None, None


def _reject_unknown_fields(environment: Mapping[str, object]) -> None:
    for key in environment:
        if type(key) is not str or not key.startswith(_PREFIX):
            continue
        if key == _ENABLED_KEY:
            continue
        role, suffix = _split_role_key(key)
        if role is None or suffix is None:
            _fail("unknown_configuration_field")
        allowed = _TEXT_ALLOWED_SUFFIXES if role != "vision" else _COMMON_SUFFIXES
        if suffix not in allowed:
            _fail("unknown_configuration_field")


def _raw(environment: Mapping[str, object], role: ModelRole, suffix: str) -> object:
    token = dict(_ROLE_TOKENS)[role]
    return environment.get(f"{_PREFIX}{token}_{suffix}")


def _require_field_defaults(runtime_settings: object, names: tuple[str, ...]) -> tuple[object, ...]:
    values: list[object] = []
    for name in names:
        value = getattr(runtime_settings, name, None)
        if value is None:
            _fail("model_configuration_invalid")
        values.append(value)
    return tuple(values)


def _build_text_role_settings(
    role: TextRole,
    *,
    environment: Mapping[str, object],
    runtime_settings: object,
    runtime_memory_settings: object,
) -> RoleModelSettings:
    default_model, default_timeout, default_window, default_reserve = _require_field_defaults(
        runtime_settings, ("main_model", "model_timeout_seconds")
    ) + _require_field_defaults(
        runtime_memory_settings,
        ("main_context_window_tokens", "main_output_reserve_tokens"),
    )
    model = _parse_optional_name(_raw(environment, role, "MODEL")) or default_model
    thinking_enabled = _parse_bool(_raw(environment, role, "THINKING_ENABLED"), default=True)
    reasoning_effort = (
        _parse_optional_name(_raw(environment, role, "REASONING_EFFORT")) or "high"
        if thinking_enabled
        else None
    )
    if reasoning_effort is not None and reasoning_effort not in _REASONING_EFFORTS:
        _fail("model_configuration_invalid")
    mode: Mode = "chat_thinking" if thinking_enabled else "chat"
    capability = frozen_capability(model, mode)
    if capability is None:
        _fail("model_capability_missing")
    limit_raw = _raw(environment, role, "OUTPUT_LIMIT_TOKENS")
    parameter_raw = _raw(environment, role, "OUTPUT_LIMIT_PARAMETER")
    if limit_raw is None or parameter_raw is None:
        _fail("output_limit_missing")
    parameter = _parse_optional_name(parameter_raw)
    if parameter is None:
        _fail("output_limit_missing")
    settings = RoleModelSettings(
        role=role,
        model=model,
        mode=mode,
        capability=capability,
        timeout_seconds=_parse_positive_number(
            _raw(environment, role, "TIMEOUT_SECONDS"), default=float(default_timeout)
        ),
        context_window_tokens=_parse_positive_int(
            _raw(environment, role, "CONTEXT_WINDOW_TOKENS"), default=int(default_window)
        ),
        output_reserve_tokens=_parse_positive_int(
            _raw(environment, role, "OUTPUT_RESERVE_TOKENS"), default=int(default_reserve)
        ),
        output_limit_tokens=_parse_positive_int(limit_raw, default=None),
        output_limit_parameter=parameter,
        temperature=_parse_temperature(_raw(environment, role, "TEMPERATURE")),
        thinking_enabled=thinking_enabled,
        reasoning_effort=reasoning_effort,
        # 文字首版为结构化 JSON 调用：默认开启受控 JSON 指令与 response_format；
        # 显式配置 false 时不注入（对照路径），由调用方自担结构化契约。
        response_format_json=_parse_bool(
            _raw(environment, role, "RESPONSE_FORMAT_JSON_OBJECT"), default=True
        ),
    )
    return settings


def _build_vision_role_settings(
    *,
    environment: Mapping[str, object],
    runtime_settings: object,
    runtime_memory_settings: object,
) -> RoleModelSettings:
    default_model, default_timeout = _require_field_defaults(
        runtime_settings, ("vision_model", "vision_model_timeout_seconds")
    )
    default_window = _require_field_defaults(
        runtime_memory_settings, ("main_context_window_tokens",)
    )[0]
    model = _parse_optional_name(_raw(environment, "vision", "MODEL")) or default_model
    capability = frozen_capability(model, "chat")
    if capability is None:
        _fail("model_capability_missing")
    limit_raw = _raw(environment, "vision", "OUTPUT_LIMIT_TOKENS")
    parameter_raw = _raw(environment, "vision", "OUTPUT_LIMIT_PARAMETER")
    if limit_raw is None or parameter_raw is None:
        _fail("output_limit_missing")
    parameter = _parse_optional_name(parameter_raw)
    if parameter is None:
        _fail("output_limit_missing")
    output_limit = _parse_positive_int(limit_raw, default=None)
    reserve_raw = _raw(environment, "vision", "OUTPUT_RESERVE_TOKENS")
    settings = RoleModelSettings(
        role="vision",
        model=model,
        mode="chat",
        capability=capability,
        timeout_seconds=_parse_positive_number(
            _raw(environment, "vision", "TIMEOUT_SECONDS"), default=float(default_timeout)
        ),
        context_window_tokens=_parse_positive_int(
            _raw(environment, "vision", "CONTEXT_WINDOW_TOKENS"), default=int(default_window)
        ),
        # 视觉桥接自身不预留（工具层已有原子预留）；预留数值仅用于统一校验，
        # 未显式配置时取本次请求允许生成的总量。
        output_reserve_tokens=(
            _parse_positive_int(reserve_raw, default=None)
            if reserve_raw is not None
            else output_limit
        ),
        output_limit_tokens=output_limit,
        output_limit_parameter=parameter,
        temperature=_parse_temperature(_raw(environment, "vision", "TEMPERATURE")),
        thinking_enabled=False,
        reasoning_effort=None,
        response_format_json=_parse_bool(
            _raw(environment, "vision", "RESPONSE_FORMAT_JSON_OBJECT"), default=True
        ),
    )
    return settings


# ---------------------------------------------------------------------------
# 运行快照
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class RunModelConfigSnapshot:
    """运行开始冻结的五角色配置、纯策略映射与版本标识；不保存密钥与正文。"""

    enabled: bool
    _roles: Mapping[ModelRole, RoleModelSettings] = field(repr=False, default_factory=dict)
    _policies: Mapping[str, TokenBudgetPolicy] = field(repr=False, default_factory=dict)
    _versions: "CallVersionMetadata | None" = field(repr=False, default=None)

    def __post_init__(self) -> None:
        # 自行复制并冻结调用方容器：不要求调用方先提供 MappingProxyType。
        roles = dict(self._roles)
        policies = dict(self._policies)
        object.__setattr__(self, "_roles", MappingProxyType(roles))
        object.__setattr__(self, "_policies", MappingProxyType(policies))
        if self._versions is not None:
            object.__setattr__(self, "_versions", _freeze_versions(self._versions))
        if not self.enabled:
            if roles or policies or self._versions is not None:
                raise ValueError("禁用快照不携带配置、策略与版本")
            return
        # 冻结入口再次执行统一能力校验：构造旁路对象不得进入运行。
        if self._versions is None:
            _fail("version_metadata_missing")
        for role, settings in roles.items():
            if role not in MODEL_ROLES or not isinstance(settings, RoleModelSettings):
                _fail("model_configuration_invalid")
            validate_role_settings(settings)
        for role, policy in policies.items():
            if role not in TEXT_ROLES or not isinstance(policy, TokenBudgetPolicy):
                _fail("model_configuration_invalid")

    @property
    def roles(self) -> Mapping[ModelRole, RoleModelSettings]:
        return self._roles

    @property
    def versions(self) -> "CallVersionMetadata | None":
        return self._versions

    def settings_for(self, role: ModelRole) -> RoleModelSettings:
        try:
            return self._roles[role]
        except KeyError:
            raise ModelConfigError(
                _FIXED_MESSAGES["role_not_configured"], code="role_not_configured"
            ) from None

    def policy_for(self, role: TextRole) -> TokenBudgetPolicy:
        try:
            return self._policies[role]
        except KeyError:
            raise ModelConfigError(
                _FIXED_MESSAGES["role_not_configured"], code="role_not_configured"
            ) from None


@dataclass(frozen=True)
class DualPathModelSettings:
    """环境解析后的候选配置；``freeze()`` 之后才成为运行快照。"""

    enabled: bool
    roles: Mapping[ModelRole, RoleModelSettings]
    policies: Mapping[TextRole, TokenBudgetPolicy]
    versions: "CallVersionMetadata | None" = None

    def freeze(self) -> RunModelConfigSnapshot:
        return RunModelConfigSnapshot(
            enabled=self.enabled,
            _roles=dict(self.roles),
            _policies=dict(self.policies),
            _versions=self.versions,
        )

    @classmethod
    def from_environment(
        cls,
        *,
        environment: Mapping[str, object],
        runtime_settings: object,
        runtime_memory_settings: object,
        versions: object = None,
    ) -> "DualPathModelSettings":
        """显式注入环境映射、既有配置与版本标识；默认禁用时零创建、不校验其余键。

        版本标识（config/prompt/schema）必须由可信调用方显式提供：启用时缺失即拒绝，
        不新增环境入口或注册表，冻结后只保存标识本身。
        """
        if not isinstance(environment, Mapping):
            _fail("model_configuration_invalid")
        if not _parse_enabled(environment.get(_ENABLED_KEY)):
            return cls(
                enabled=False,
                roles=MappingProxyType({}),
                policies=MappingProxyType({}),
            )
        if versions is None:
            _fail("version_metadata_missing")
        frozen_versions = _freeze_versions(versions)
        _reject_unknown_fields(environment)
        policy = TokenBudgetPolicy.from_settings(runtime_memory_settings, "main")
        roles: dict[ModelRole, RoleModelSettings] = {}
        for role in TEXT_ROLES:
            roles[role] = _build_text_role_settings(
                role,
                environment=environment,
                runtime_settings=runtime_settings,
                runtime_memory_settings=runtime_memory_settings,
            )
        roles["vision"] = _build_vision_role_settings(
            environment=environment,
            runtime_settings=runtime_settings,
            runtime_memory_settings=runtime_memory_settings,
        )
        # Keep memory input/history limits, but reserve the actual role's output
        # already during context assembly, not just at the final SDK boundary.
        policy_cache = {(policy.context_window_tokens, policy.output_reserve_tokens): policy}
        policies: dict[TextRole, TokenBudgetPolicy] = {}
        for role in TEXT_ROLES:
            settings = roles[role]
            key = (settings.context_window_tokens, settings.output_reserve_tokens)
            if key not in policy_cache:
                policy_cache[key] = replace(
                    policy,
                    context_window_tokens=settings.context_window_tokens,
                    output_reserve_tokens=settings.output_reserve_tokens,
                )
            policies[role] = policy_cache[key]
        return cls(
            enabled=True,
            roles=MappingProxyType(roles),
            policies=MappingProxyType(policies),
            versions=frozen_versions,
        )
