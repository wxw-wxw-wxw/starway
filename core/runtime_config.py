"""Python Agent Runtime 专用配置，旧 Web 应用配置独立管理。"""

import os
from collections.abc import Mapping
from typing import Literal  # 固定 G7 第一版实际使用的向量模型。
from urllib.parse import urlparse, urlsplit  # 校验受控服务来源，不回显连接凭据。

from pydantic import (
    BaseModel,
    ConfigDict,
    Field,
    SecretStr,
    field_validator,
    model_validator,
)


AGENT_RUNTIME_SHARED_SECRET_ENV = (
    "AGENT_RUNTIME_SHARED_SECRET"
)

MIN_RUNTIME_SHARED_SECRET_LENGTH = 32

MAX_RUNTIME_SHARED_SECRET_LENGTH = 512

AGENT_RUNTIME_DATABASE_URL_ENV = (
    "AGENT_RUNTIME_DATABASE_URL"
)

AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE_ENV = (
    "AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE"
)

AGENT_RUNTIME_DATABASE_MAX_POOL_SIZE_ENV = (
    "AGENT_RUNTIME_DATABASE_MAX_POOL_SIZE"
)

AGENT_RUNTIME_DATABASE_COMMAND_TIMEOUT_ENV = (
    "AGENT_RUNTIME_DATABASE_COMMAND_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_MODEL_API_KEY_ENV = (
    "AGENT_RUNTIME_MODEL_API_KEY"
)

AGENT_RUNTIME_MODEL_BASE_URL_ENV = (
    "AGENT_RUNTIME_MODEL_BASE_URL"
)

AGENT_RUNTIME_INTERNAL_API_BASE_URL_ENV = (
    "AGENT_RUNTIME_INTERNAL_API_BASE_URL"
)

AGENT_RUNTIME_MODEL_TIMEOUT_SECONDS_ENV = (
    "AGENT_RUNTIME_MODEL_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_MAIN_MODEL_ENV = (
    "AGENT_RUNTIME_MAIN_MODEL"
)

AGENT_RUNTIME_SIDE_MODEL_ENV = (
    "AGENT_RUNTIME_SIDE_MODEL"
)

AGENT_RUNTIME_RAG_ENABLED_ENV = (
    "AGENT_RUNTIME_RAG_ENABLED"
)

# G7.1 复习子 Agent 的独立模型与超时配置。
AGENT_RUNTIME_REVIEW_GENERATION_MODEL_ENV = (
    "AGENT_RUNTIME_REVIEW_GENERATION_MODEL"
)

AGENT_RUNTIME_REVIEW_EVALUATION_MODEL_ENV = (
    "AGENT_RUNTIME_REVIEW_EVALUATION_MODEL"
)

AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_ENV = (
    "AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_ENV = (
    "AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_ENV = (
    "AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_ENV = (
    "AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_SECONDS"
)

# AI 图片输入专用配置：图片模型、版本、体积上限和下载来源白名单。
AGENT_RUNTIME_VISION_MODEL_ENV = (
    "AGENT_RUNTIME_VISION_MODEL"
)

AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV = (
    "AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV = (
    "AGENT_RUNTIME_VISION_PROMPT_VERSION"
)

AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV = (
    "AGENT_RUNTIME_VISION_SCHEMA_VERSION"
)

AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV = (
    "AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES"
)

AGENT_RUNTIME_VISION_MAX_IMAGES_ENV = (
    "AGENT_RUNTIME_VISION_MAX_IMAGES"
)

AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV = (
    "AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES"
)

AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV = (
    "AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV = (
    "AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS"
)

AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV = (
    "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS"
)

DEFAULT_RUNTIME_DATABASE_MIN_POOL_SIZE = 1

DEFAULT_RUNTIME_DATABASE_MAX_POOL_SIZE = 5

DEFAULT_RUNTIME_DATABASE_COMMAND_TIMEOUT_SECONDS = 5.0

MAX_RUNTIME_DATABASE_POOL_SIZE = 50

MAX_RUNTIME_DATABASE_COMMAND_TIMEOUT_SECONDS = 60.0

DEFAULT_RUNTIME_MODEL_BASE_URL = "https://api.deepseek.com"

DEFAULT_RUNTIME_MAIN_MODEL = "deepseek-flash"

DEFAULT_RUNTIME_SIDE_MODEL = "deepseek-flash"

DEFAULT_RUNTIME_MODEL_TIMEOUT_SECONDS = 90.0

MAX_RUNTIME_MODEL_TIMEOUT_SECONDS = 300.0

# 复习默认模型与主线一致，但超时独立：冻结文档第 22 节要求
# 出题和评价各 120 秒，不能沿用主线模型的 90 秒。
DEFAULT_RUNTIME_REVIEW_GENERATION_MODEL = "deepseek-flash"

DEFAULT_RUNTIME_REVIEW_EVALUATION_MODEL = "deepseek-flash"

DEFAULT_RUNTIME_REVIEW_CONNECT_TIMEOUT_SECONDS = 10.0

DEFAULT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_SECONDS = 120.0

DEFAULT_RUNTIME_REVIEW_GENERATION_TIMEOUT_SECONDS = 120.0

DEFAULT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_SECONDS = 120.0

MAX_RUNTIME_REVIEW_CONNECT_TIMEOUT_SECONDS = 60.0

MAX_RUNTIME_REVIEW_TIMEOUT_SECONDS = 600.0

AGENT_RUNTIME_REDIS_URL_ENV = (
    "AGENT_RUNTIME_REDIS_URL"
)

DEFAULT_RUNTIME_REDIS_CONNECT_TIMEOUT_SECONDS = 0.25

DEFAULT_RUNTIME_REDIS_READ_TIMEOUT_SECONDS = 0.5

DEFAULT_MEMORY_EMBEDDING_MODEL = "text-embedding-v4"

DEFAULT_MEMORY_EMBEDDING_DIMENSIONS = 1024

DEFAULT_MEMORY_EMBEDDING_TIMEOUT_SECONDS = 20.0

DEFAULT_MEMORY_EMBEDDING_BATCH_SIZE = 10

DEFAULT_MEMORY_EMBEDDING_MAX_INPUT_TOKENS = 8192

DEFAULT_MEMORY_MAIN_CONTEXT_WINDOW_TOKENS = 1_048_576

DEFAULT_MEMORY_MAIN_CONTEXT_SOFT_LIMIT_TOKENS = 14_000

DEFAULT_MEMORY_MAIN_CONTEXT_HARD_LIMIT_TOKENS = 18_000

DEFAULT_MEMORY_MAIN_OUTPUT_RESERVE_TOKENS = 6_000

DEFAULT_MEMORY_MAIN_RECENT_TURN_LIMIT = 5

DEFAULT_MEMORY_MAIN_RECENT_HISTORY_SOFT_LIMIT_TOKENS = 4_000

DEFAULT_MEMORY_MAIN_RECENT_HISTORY_HARD_LIMIT_TOKENS = 5_000

DEFAULT_MEMORY_SIDE_CONTEXT_WINDOW_TOKENS = 1_048_576

DEFAULT_MEMORY_SIDE_CONTEXT_SOFT_LIMIT_TOKENS = 6_000

DEFAULT_MEMORY_SIDE_CONTEXT_HARD_LIMIT_TOKENS = 8_000

DEFAULT_MEMORY_SIDE_OUTPUT_RESERVE_TOKENS = 3_000

DEFAULT_MEMORY_SIDE_RECENT_TURN_LIMIT = 5

DEFAULT_MEMORY_OVERVIEW_SUMMARY_TARGET_TOKENS = 900

DEFAULT_MEMORY_OVERVIEW_SUMMARY_MAX_TOKENS = 1200

DEFAULT_MEMORY_SEGMENT_SUMMARY_TARGET_TOKENS = 450

DEFAULT_MEMORY_SEGMENT_SUMMARY_MAX_TOKENS = 600

DEFAULT_MEMORY_SEGMENT_SOURCE_MAX_TOKENS = 12_000

DEFAULT_MEMORY_SEGMENT_MAX_TURNS = 10

DEFAULT_MEMORY_SEGMENT_CHECK_EVERY_TURNS = 5

DEFAULT_MEMORY_PROFILE_CACHE_TTL_SECONDS = 2700

DEFAULT_MEMORY_PIN_CACHE_TTL_SECONDS = 2700

DEFAULT_MEMORY_OVERVIEW_CACHE_TTL_SECONDS = 1800

DEFAULT_MEMORY_MAIN_RECENT_CACHE_TTL_SECONDS = 1200

DEFAULT_MEMORY_SIDE_RECENT_CACHE_TTL_SECONDS = 1200

DEFAULT_RUNTIME_VISION_MODEL = "deepseek-flash"

# 图片模型名上限与数据库 message_vision_analyses.model_name VARCHAR(100)
# 对齐：通用模型配置放宽到 200，本项若跟随 200 会出现服务正常启动、
# 运行到写库时才失败的跨层约束不一致。
MAX_RUNTIME_VISION_MODEL_LENGTH = 100

DEFAULT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS = 120.0

MIN_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS = 1.0

MAX_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS = 300.0

DEFAULT_RUNTIME_VISION_PROMPT_VERSION = "vision-initial-v1"

DEFAULT_RUNTIME_VISION_SCHEMA_VERSION = "vision-analysis-v1"

MIN_RUNTIME_VISION_VERSION_LENGTH = 1

MAX_RUNTIME_VISION_VERSION_LENGTH = 100

DEFAULT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES = 65536

MIN_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES = 1024

MAX_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES = 65536

DEFAULT_RUNTIME_VISION_MAX_IMAGES = 3

MIN_RUNTIME_VISION_MAX_IMAGES = 1

MAX_RUNTIME_VISION_MAX_IMAGES = 3

DEFAULT_RUNTIME_VISION_MAX_IMAGE_BYTES = 10_485_760

MIN_RUNTIME_VISION_MAX_IMAGE_BYTES = 1

MAX_RUNTIME_VISION_MAX_IMAGE_BYTES = 10_485_760

DEFAULT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS = 3.0

MIN_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS = 0.1

MAX_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS = 30.0

DEFAULT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS = 30.0

MIN_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS = 1.0

MAX_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS = 120.0

MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS = 16

MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGIN_LENGTH = 512


def _normalize_vision_image_origin(raw_origin: str) -> str:
    """
    把单项来源规范化为 scheme://host[:port]，非法时抛固定错误。

    规范化只做小写与末尾斜杠处理，不改写主机名本身：白名单条目要能与
    签名下载地址按字符串精确比对，任何猜测式改写在比对时都会变成漏洞。
    错误文本只说明规则，绝不回显传入的原值。
    """
    candidate = raw_origin.strip()
    if candidate.endswith("/"):
        candidate = candidate[:-1]

    if not candidate or any(
        character.isspace() or ord(character) < 32
        for character in candidate
    ):
        raise ValueError(
            "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS "
            "不能包含空项或空白字符"
        )

    parsed = urlparse(candidate)
    if parsed.scheme not in {"http", "https"} or not parsed.hostname:
        raise ValueError(
            "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS "
            "只接受 http 或 https 来源"
        )
    if (
        parsed.username
        or parsed.password
        or parsed.path
        or parsed.query
        or parsed.fragment
    ):
        raise ValueError(
            "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS "
            "不能包含凭据、路径、查询参数或片段"
        )

    try:
        port = parsed.port
    except ValueError:
        # urlparse 访问非法端口时抛出的异常会带上原值：这里连同端口 0 一起
        # 交给下面的范围判断，统一换成不回显取值的固定错误。
        port = 0
    if port is not None and not 1 <= port <= 65535:
        raise ValueError(
            "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS 的端口不合法"
        )

    scheme = parsed.scheme.lower()
    host = parsed.hostname.lower()
    normalized = (
        f"{scheme}://{host}"
        if port is None
        else f"{scheme}://{host}:{port}"
    )

    if len(normalized) > MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGIN_LENGTH:
        raise ValueError(
            "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS "
            "的单个来源不能超过 512 个字符"
        )

    return normalized


def _parse_vision_allowed_image_origins(
    raw_value: str,
) -> tuple[str, ...]:
    """
    解析逗号分隔的图片来源白名单。

    空值表示不允许任何网络来源：默认失败关闭，既不放宽下载行为，也不
    阻止 Runtime 启动。返回值去重并按字典序排序，便于稳定比对和测试。
    """
    if not raw_value.strip():
        return ()

    origins: list[str] = []
    for raw_origin in raw_value.split(","):
        origin = _normalize_vision_image_origin(raw_origin)
        if origin not in origins:
            origins.append(origin)

    if len(origins) > MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS:
        raise ValueError(
            "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS "
            "最多允许 16 个来源"
        )

    return tuple(sorted(origins))


def _validated_internal_api_base_url(value: str | None) -> str | None:
    """Validate the optional Go API base without exposing its value in errors."""
    if value is None:
        return None
    message = "AGENT_RUNTIME_INTERNAL_API_BASE_URL 必须是受控 HTTP(S) 基址"
    if type(value) is not str or not value or any(ch.isspace() for ch in value):
        raise ValueError(message)
    try:
        parsed = urlsplit(value)
        _ = parsed.port
    except ValueError:
        raise ValueError(message) from None
    if (
        parsed.scheme not in {"http", "https"}
        or not parsed.hostname
        or parsed.username is not None
        or parsed.password is not None
        or parsed.query
        or parsed.fragment
        or parsed.path not in {"", "/"}
    ):
        raise ValueError(message)
    if parsed.scheme == "http" and parsed.hostname not in {"127.0.0.1", "::1"}:
        raise ValueError(message)
    return value.rstrip("/")


class AgentRuntimeSettings(BaseModel):
    """
    Agent Runtime 启动配置。

    SecretStr 会在日志和 repr 中隐藏密钥明文。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    shared_secret: SecretStr

    model_api_key: SecretStr | None = Field(
        default=None,
        repr=False,
    )

    model_base_url: str = DEFAULT_RUNTIME_MODEL_BASE_URL

    # 未配置时只禁用需要 Go 内部复核的 observe_image，不影响其它路径。
    internal_api_base_url: str | None = Field(default=None, repr=False)
    # Optional-feature parse errors must not prevent legacy Runtime startup.
    internal_api_base_url_invalid: bool = Field(default=False, repr=False)

    main_model: str = DEFAULT_RUNTIME_MAIN_MODEL

    side_model: str = DEFAULT_RUNTIME_SIDE_MODEL

    model_timeout_seconds: float = Field(
        default=DEFAULT_RUNTIME_MODEL_TIMEOUT_SECONDS,
        gt=0,
        le=MAX_RUNTIME_MODEL_TIMEOUT_SECONDS,
    )

    review_generation_model: str = (
        DEFAULT_RUNTIME_REVIEW_GENERATION_MODEL
    )

    review_evaluation_model: str = (
        DEFAULT_RUNTIME_REVIEW_EVALUATION_MODEL
    )

    review_connect_timeout_seconds: float = Field(
        default=(
            DEFAULT_RUNTIME_REVIEW_CONNECT_TIMEOUT_SECONDS
        ),
        gt=0,
        le=MAX_RUNTIME_REVIEW_CONNECT_TIMEOUT_SECONDS,
    )

    review_first_byte_timeout_seconds: float = Field(
        default=(
            DEFAULT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_SECONDS
        ),
        gt=0,
        le=MAX_RUNTIME_REVIEW_TIMEOUT_SECONDS,
    )

    review_generation_timeout_seconds: float = Field(
        default=(
            DEFAULT_RUNTIME_REVIEW_GENERATION_TIMEOUT_SECONDS
        ),
        gt=0,
        le=MAX_RUNTIME_REVIEW_TIMEOUT_SECONDS,
    )

    review_evaluation_timeout_seconds: float = Field(
        default=(
            DEFAULT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_SECONDS
        ),
        gt=0,
        le=MAX_RUNTIME_REVIEW_TIMEOUT_SECONDS,
    )

    rag_enabled: bool = False

    vision_model: str = DEFAULT_RUNTIME_VISION_MODEL

    vision_model_timeout_seconds: float = Field(
        default=DEFAULT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS,
        ge=MIN_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS,
        le=MAX_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS,
    )

    vision_prompt_version: str = (
        DEFAULT_RUNTIME_VISION_PROMPT_VERSION
    )

    vision_schema_version: str = (
        DEFAULT_RUNTIME_VISION_SCHEMA_VERSION
    )

    vision_max_structured_output_bytes: int = Field(
        default=(
            DEFAULT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES
        ),
        ge=MIN_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES,
        le=MAX_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES,
    )

    vision_max_images: int = Field(
        default=DEFAULT_RUNTIME_VISION_MAX_IMAGES,
        ge=MIN_RUNTIME_VISION_MAX_IMAGES,
        le=MAX_RUNTIME_VISION_MAX_IMAGES,
    )

    vision_max_image_bytes: int = Field(
        default=DEFAULT_RUNTIME_VISION_MAX_IMAGE_BYTES,
        ge=MIN_RUNTIME_VISION_MAX_IMAGE_BYTES,
        le=MAX_RUNTIME_VISION_MAX_IMAGE_BYTES,
    )

    vision_download_connect_timeout_seconds: float = Field(
        default=(
            DEFAULT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS
        ),
        ge=MIN_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS,
        le=MAX_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS,
    )

    vision_download_read_timeout_seconds: float = Field(
        default=(
            DEFAULT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS
        ),
        ge=MIN_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS,
        le=MAX_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS,
    )

    vision_allowed_image_origins: tuple[str, ...] = ()

    @field_validator("shared_secret")
    @classmethod
    def validate_shared_secret(
        cls,
        value: SecretStr,
    ) -> SecretStr:
        """
        共享密钥必须足够长，并适合放入 HTTP 请求头。
        """
        raw_value = value.get_secret_value()

        if not (
            MIN_RUNTIME_SHARED_SECRET_LENGTH
            <= len(raw_value)
            <= MAX_RUNTIME_SHARED_SECRET_LENGTH
        ):
            raise ValueError(
                "AGENT_RUNTIME_SHARED_SECRET 长度"
                "必须在 32 到 512 个字符之间"
            )

        if (
            not raw_value.isascii()
            or any(
                not 33 <= ord(character) <= 126
                for character in raw_value
            )
        ):
            raise ValueError(
                "AGENT_RUNTIME_SHARED_SECRET "
                "只能包含不带空白的可打印 ASCII 字符"
            )

        return value

    @field_validator("model_api_key")
    @classmethod
    def validate_model_api_key(
        cls,
        value: SecretStr | None,
    ) -> SecretStr | None:
        """模型密钥存在时禁止空白，且不让明文出现在配置表示中。"""
        if value is None:
            return None
        raw_value = value.get_secret_value().strip()
        if not raw_value:
            raise ValueError(
                "AGENT_RUNTIME_MODEL_API_KEY 不能为空"
            )
        return SecretStr(raw_value)

    @field_validator("model_base_url")
    @classmethod
    def validate_model_base_url(cls, value: str) -> str:
        """模型地址必须是绝对 HTTP(S) 地址，禁止携带凭据和查询参数。"""
        from urllib.parse import urlparse

        parsed = urlparse(value)
        if parsed.scheme not in {"http", "https"} or not parsed.netloc:
            raise ValueError(
                "AGENT_RUNTIME_MODEL_BASE_URL 必须是 HTTP(S) 地址"
            )
        if parsed.username or parsed.password or parsed.query or parsed.fragment:
            raise ValueError(
                "AGENT_RUNTIME_MODEL_BASE_URL 不能包含凭据、查询或片段"
            )
        return value.rstrip("/")

    @field_validator("internal_api_base_url")
    @classmethod
    def validate_internal_api_base_url(cls, value: str | None) -> str | None:
        """只接受 Go 内部 API 的纯基址；明文 HTTP 仅限明确回环地址。"""
        return _validated_internal_api_base_url(value)

    @field_validator(
        "main_model",
        "side_model",
        "review_generation_model",
        "review_evaluation_model",
    )
    @classmethod
    def validate_model_name(cls, value: str) -> str:
        """模型名称必须是非空短文本，避免把控制字符传给 SDK。"""
        normalized = value.strip()
        if not normalized or any(ord(character) < 32 for character in normalized):
            raise ValueError("模型名称不能为空或包含控制字符")
        if len(normalized) > 200:
            raise ValueError("模型名称过长")
        return normalized

    # vision_model 有意不加入上面的通用模型校验：它必须与数据库
    # message_vision_analyses.model_name 的 VARCHAR(100) 同宽。
    @field_validator("vision_model")
    @classmethod
    def validate_vision_model(cls, value: str) -> str:
        """
        图片模型名必须与数据库列同宽。

        通用模型配置允许 200 个字符，但图片模型名最终要写入
        VARCHAR(100) 列：这里放宽会让服务正常启动、写库时才失败。
        """
        normalized = value.strip()
        if not normalized or any(
            ord(character) < 32 for character in normalized
        ):
            raise ValueError(
                "图片模型名称不能为空或包含控制字符"
            )
        if len(normalized) > MAX_RUNTIME_VISION_MODEL_LENGTH:
            raise ValueError(
                "图片模型名称不能超过 100 个字符"
            )
        return normalized

    @field_validator(
        "vision_prompt_version",
        "vision_schema_version",
    )
    @classmethod
    def validate_vision_version(cls, value: str) -> str:
        """提示词版本和结构版本必须是非空短文本。"""
        normalized = value.strip()
        if not (
            MIN_RUNTIME_VISION_VERSION_LENGTH
            <= len(normalized)
            <= MAX_RUNTIME_VISION_VERSION_LENGTH
        ):
            raise ValueError(
                "提示词版本和结构版本长度必须在 1 到 100 个字符之间"
            )
        if any(ord(character) < 32 for character in normalized):
            raise ValueError(
                "提示词版本和结构版本不能包含控制字符"
            )
        return normalized

    @field_validator(
        "vision_allowed_image_origins",
        mode="before",
    )
    @classmethod
    def validate_vision_allowed_image_origins(
        cls,
        value: object,
    ) -> object:
        """
        图片来源白名单只接受纯来源，非法取值的错误不回显原值。

        环境变量传入逗号分隔字符串；直接构造时允许传入序列，两者走同一条
        规范化路径，避免两个入口产生不同结果。
        """
        if isinstance(value, str):
            return _parse_vision_allowed_image_origins(value)
        if isinstance(value, (list, tuple)):
            return _parse_vision_allowed_image_origins(
                ",".join(str(item) for item in value)
            )
        return value

    @model_validator(mode="after")
    def validate_review_timeouts(
        self,
    ) -> "AgentRuntimeSettings":
        """
        首字节超时不能小于生成或评价的总超时。

        出题和评价都是非流式请求：响应只有在模型生成完成后
        才出现首个字节。首字节超时更短会在总超时之前中止
        合法的慢生成，直接违反冻结文档的 120 秒承诺。
        """
        if (
            self.review_first_byte_timeout_seconds
            < max(
                self.review_generation_timeout_seconds,
                self.review_evaluation_timeout_seconds,
            )
        ):
            raise ValueError(
                "AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_SECONDS "
                "不能小于生成和评价总超时"
            )

        return self

    @classmethod
    def from_environment(
        cls,
        environment: Mapping[str, str] | None = None,
    ) -> "AgentRuntimeSettings":
        """
        从指定环境或当前进程环境读取配置。

        environment 参数用于测试注入，
        避免测试直接修改真实系统环境。
        """
        source = (
            os.environ
            if environment is None
            else environment
        )

        values: dict[str, object] = {}
        internal_api_invalid = False

        shared_secret = source.get(
            AGENT_RUNTIME_SHARED_SECRET_ENV
        )

        if shared_secret is not None:
            values["shared_secret"] = shared_secret

        model_api_key = source.get(
            AGENT_RUNTIME_MODEL_API_KEY_ENV
        )
        if model_api_key is not None:
            values["model_api_key"] = model_api_key
        
        model_timeout_seconds = source.get(
            AGENT_RUNTIME_MODEL_TIMEOUT_SECONDS_ENV
        )
        if model_timeout_seconds is not None:
            values["model_timeout_seconds"] = (
                model_timeout_seconds
            )
        
        for field_name, environment_name in (
            ("model_base_url", AGENT_RUNTIME_MODEL_BASE_URL_ENV),
            ("main_model", AGENT_RUNTIME_MAIN_MODEL_ENV),
            ("side_model", AGENT_RUNTIME_SIDE_MODEL_ENV),
            (
                "review_generation_model",
                AGENT_RUNTIME_REVIEW_GENERATION_MODEL_ENV,
            ),
            (
                "review_evaluation_model",
                AGENT_RUNTIME_REVIEW_EVALUATION_MODEL_ENV,
            ),
            (
                "review_connect_timeout_seconds",
                AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_ENV,
            ),
            (
                "review_first_byte_timeout_seconds",
                AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_ENV,
            ),
            (
                "review_generation_timeout_seconds",
                AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_ENV,
            ),
            (
                "review_evaluation_timeout_seconds",
                AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_ENV,
            ),
            (
                "vision_model",
                AGENT_RUNTIME_VISION_MODEL_ENV,
            ),
            (
                "vision_model_timeout_seconds",
                AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV,
            ),
            (
                "vision_prompt_version",
                AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV,
            ),
            (
                "vision_schema_version",
                AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV,
            ),
            (
                "vision_max_structured_output_bytes",
                AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV,
            ),
            (
                "vision_max_images",
                AGENT_RUNTIME_VISION_MAX_IMAGES_ENV,
            ),
            (
                "vision_max_image_bytes",
                AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV,
            ),
            (
                "vision_download_connect_timeout_seconds",
                AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV,
            ),
            (
                "vision_download_read_timeout_seconds",
                AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV,
            ),
            (
                "vision_allowed_image_origins",
                AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV,
            ),
        ):
            raw_value = source.get(environment_name)
            if raw_value is not None:
                values[field_name] = raw_value

        raw_internal_api_base_url = source.get(
            AGENT_RUNTIME_INTERNAL_API_BASE_URL_ENV
        )
        if raw_internal_api_base_url is not None:
            try:
                values["internal_api_base_url"] = _validated_internal_api_base_url(
                    raw_internal_api_base_url
                )
            except ValueError:
                # Keep only a boolean state; never retain or log the raw URL.
                internal_api_invalid = True
        values["internal_api_base_url_invalid"] = internal_api_invalid

        rag_enabled = source.get(AGENT_RUNTIME_RAG_ENABLED_ENV)
        if rag_enabled is not None:
            normalized_rag = rag_enabled.strip().lower()
            if normalized_rag not in {"0", "1", "true", "false", "yes", "no"}:
                raise ValueError(
                    "AGENT_RUNTIME_RAG_ENABLED 必须是布尔值"
                )
            values["rag_enabled"] = normalized_rag in {"1", "true", "yes"}

        return cls.model_validate(values)


class AgentRuntimeMemorySettings(BaseModel):
    """Agent Runtime 专用的只读缓存、记忆和上下文参数。"""

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
        hide_input_in_errors=True,
    )

    redis_url: SecretStr | None = Field(
        default=None,
        repr=False,
    )

    redis_connect_timeout_seconds: float = Field(
        default=DEFAULT_RUNTIME_REDIS_CONNECT_TIMEOUT_SECONDS,
        ge=0.01,
        le=5.0,
    )

    redis_read_timeout_seconds: float = Field(
        default=DEFAULT_RUNTIME_REDIS_READ_TIMEOUT_SECONDS,
        ge=0.01,
        le=10.0,
    )

    embedding_model: Literal["text-embedding-v4"] = (
        DEFAULT_MEMORY_EMBEDDING_MODEL
    )

    embedding_dimensions: int = Field(
        default=DEFAULT_MEMORY_EMBEDDING_DIMENSIONS,
        ge=DEFAULT_MEMORY_EMBEDDING_DIMENSIONS,
        le=DEFAULT_MEMORY_EMBEDDING_DIMENSIONS,
    )

    embedding_timeout_seconds: float = Field(
        default=DEFAULT_MEMORY_EMBEDDING_TIMEOUT_SECONDS,
        ge=1.0,
        le=120.0,
    )

    embedding_batch_size: int = Field(
        default=DEFAULT_MEMORY_EMBEDDING_BATCH_SIZE,
        ge=1,
        le=10,
    )

    embedding_max_input_tokens: int = Field(
        default=DEFAULT_MEMORY_EMBEDDING_MAX_INPUT_TOKENS,
        ge=1,
        le=8192,
    )

    main_context_window_tokens: int = Field(
        default=DEFAULT_MEMORY_MAIN_CONTEXT_WINDOW_TOKENS,
        ge=16_000,
        le=2_000_000,
    )

    main_context_soft_limit_tokens: int = Field(
        default=DEFAULT_MEMORY_MAIN_CONTEXT_SOFT_LIMIT_TOKENS,
        ge=1_000,
        le=DEFAULT_MEMORY_MAIN_CONTEXT_HARD_LIMIT_TOKENS,
    )

    main_context_hard_limit_tokens: int = Field(
        default=DEFAULT_MEMORY_MAIN_CONTEXT_HARD_LIMIT_TOKENS,
        ge=1_000,
        le=DEFAULT_MEMORY_MAIN_CONTEXT_HARD_LIMIT_TOKENS,
    )

    main_output_reserve_tokens: int = Field(
        default=DEFAULT_MEMORY_MAIN_OUTPUT_RESERVE_TOKENS,
        ge=1_000,
        le=32_000,
    )

    main_recent_turn_limit: int = Field(
        default=DEFAULT_MEMORY_MAIN_RECENT_TURN_LIMIT,
        ge=1,
        le=5,
    )

    main_recent_history_soft_limit_tokens: int = Field(
        default=DEFAULT_MEMORY_MAIN_RECENT_HISTORY_SOFT_LIMIT_TOKENS,
        ge=100,
        le=DEFAULT_MEMORY_MAIN_RECENT_HISTORY_HARD_LIMIT_TOKENS,
    )

    main_recent_history_hard_limit_tokens: int = Field(
        default=DEFAULT_MEMORY_MAIN_RECENT_HISTORY_HARD_LIMIT_TOKENS,
        ge=100,
        le=DEFAULT_MEMORY_MAIN_RECENT_HISTORY_HARD_LIMIT_TOKENS,
    )

    side_context_window_tokens: int = Field(
        default=DEFAULT_MEMORY_SIDE_CONTEXT_WINDOW_TOKENS,
        ge=16_000,
        le=2_000_000,
    )

    side_context_soft_limit_tokens: int = Field(
        default=DEFAULT_MEMORY_SIDE_CONTEXT_SOFT_LIMIT_TOKENS,
        ge=1_000,
        le=DEFAULT_MEMORY_SIDE_CONTEXT_HARD_LIMIT_TOKENS,
    )

    side_context_hard_limit_tokens: int = Field(
        default=DEFAULT_MEMORY_SIDE_CONTEXT_HARD_LIMIT_TOKENS,
        ge=1_000,
        le=DEFAULT_MEMORY_SIDE_CONTEXT_HARD_LIMIT_TOKENS,
    )

    side_output_reserve_tokens: int = Field(
        default=DEFAULT_MEMORY_SIDE_OUTPUT_RESERVE_TOKENS,
        ge=1_000,
        le=32_000,
    )

    side_recent_turn_limit: int = Field(
        default=DEFAULT_MEMORY_SIDE_RECENT_TURN_LIMIT,
        ge=1,
        le=5,
    )

    overview_summary_target_tokens: int = Field(
        default=DEFAULT_MEMORY_OVERVIEW_SUMMARY_TARGET_TOKENS,
        ge=100,
        le=1200,
    )

    overview_summary_max_tokens: int = Field(
        default=DEFAULT_MEMORY_OVERVIEW_SUMMARY_MAX_TOKENS,
        ge=100,
        le=1200,
    )

    segment_summary_target_tokens: int = Field(
        default=DEFAULT_MEMORY_SEGMENT_SUMMARY_TARGET_TOKENS,
        ge=100,
        le=DEFAULT_MEMORY_SEGMENT_SUMMARY_MAX_TOKENS,
    )

    segment_summary_max_tokens: int = Field(
        default=DEFAULT_MEMORY_SEGMENT_SUMMARY_MAX_TOKENS,
        ge=100,
        le=DEFAULT_MEMORY_SEGMENT_SUMMARY_MAX_TOKENS,
    )

    segment_source_max_tokens: int = Field(
        default=DEFAULT_MEMORY_SEGMENT_SOURCE_MAX_TOKENS,
        ge=1_000,
        le=DEFAULT_MEMORY_SEGMENT_SOURCE_MAX_TOKENS,
    )

    segment_max_turns: int = Field(
        default=DEFAULT_MEMORY_SEGMENT_MAX_TURNS,
        ge=1,
        le=10,
    )

    segment_check_every_turns: int = Field(
        default=DEFAULT_MEMORY_SEGMENT_CHECK_EVERY_TURNS,
        ge=1,
        le=10,
    )

    profile_cache_ttl_seconds: int = Field(
        default=DEFAULT_MEMORY_PROFILE_CACHE_TTL_SECONDS,
        ge=60,
        le=3600,
    )

    pin_cache_ttl_seconds: int = Field(
        default=DEFAULT_MEMORY_PIN_CACHE_TTL_SECONDS,
        ge=60,
        le=3600,
    )

    overview_cache_ttl_seconds: int = Field(
        default=DEFAULT_MEMORY_OVERVIEW_CACHE_TTL_SECONDS,
        ge=60,
        le=3600,
    )

    main_recent_cache_ttl_seconds: int = Field(
        default=DEFAULT_MEMORY_MAIN_RECENT_CACHE_TTL_SECONDS,
        ge=60,
        le=3600,
    )

    side_recent_cache_ttl_seconds: int = Field(
        default=DEFAULT_MEMORY_SIDE_RECENT_CACHE_TTL_SECONDS,
        ge=60,
        le=3600,
    )

    @field_validator("redis_url")
    @classmethod
    def normalize_optional_redis_url(
        cls,
        value: SecretStr | str | None,
    ) -> SecretStr | None:
        """空 Redis 地址表示禁用可选缓存，非空值转为保密类型。"""
        if value is None:
            return None

        raw_value = (
            value.get_secret_value()
            if isinstance(value, SecretStr)
            else value
        ).strip()
        if not raw_value:
            return None

        return SecretStr(raw_value)

    @field_validator("redis_url")
    @classmethod
    def validate_redis_url(
        cls,
        value: SecretStr | None,
    ) -> SecretStr | None:
        """Redis 地址可选，若配置则只接受合法的 Redis DSN。"""
        if value is None:
            return None

        raw_value = value.get_secret_value().strip()
        parsed = urlparse(raw_value)
        if (
            parsed.scheme not in {"redis", "rediss"}
            or not parsed.hostname
            or parsed.fragment
        ):
            raise ValueError(
                "AGENT_RUNTIME_REDIS_URL 必须是合法 Redis URL"
            )

        if parsed.path not in {"", "/"}:
            database_index = parsed.path.removeprefix("/")
            if not database_index.isdigit():
                raise ValueError(
                    "AGENT_RUNTIME_REDIS_URL 必须包含非负数据库编号"
                )

        return SecretStr(raw_value)

    @model_validator(mode="after")
    def validate_memory_limits(
        self,
    ) -> "AgentRuntimeMemorySettings":
        """确保软硬预算、摘要边界和真实模型窗口彼此一致。"""
        if (
            self.main_context_soft_limit_tokens
            > self.main_context_hard_limit_tokens
            or self.side_context_soft_limit_tokens
            > self.side_context_hard_limit_tokens
            or self.main_recent_history_soft_limit_tokens
            > self.main_recent_history_hard_limit_tokens
            or self.main_recent_history_hard_limit_tokens
            > self.main_context_hard_limit_tokens
            or self.overview_summary_target_tokens
            > self.overview_summary_max_tokens
            or self.segment_summary_target_tokens
            > self.segment_summary_max_tokens
            or self.segment_check_every_turns
            > self.segment_max_turns
        ):
            raise ValueError(
                "G7 记忆软硬预算、摘要目标或分段周期配置不一致"
            )

        if (
            self.main_context_hard_limit_tokens
            + self.main_output_reserve_tokens
            >= self.main_context_window_tokens
            or self.side_context_hard_limit_tokens
            + self.side_output_reserve_tokens
            >= self.side_context_window_tokens
        ):
            raise ValueError(
                "G7 上下文预算和输出预留必须小于模型真实窗口"
            )

        return self

    @classmethod
    def from_environment(
        cls,
        environment: Mapping[str, str] | None = None,
    ) -> "AgentRuntimeMemorySettings":
        """从 Runtime 环境读取 G7 设置，并允许测试显式注入配置。"""
        source = (
            os.environ
            if environment is None
            else environment
        )

        values: dict[str, object] = {}
        for field_name, environment_name in (
            ("redis_url", AGENT_RUNTIME_REDIS_URL_ENV),
            (
                "redis_connect_timeout_seconds",
                "REDIS_CONNECT_TIMEOUT_SECONDS",
            ),
            (
                "redis_read_timeout_seconds",
                "REDIS_READ_TIMEOUT_SECONDS",
            ),
            ("embedding_model", "MEMORY_EMBEDDING_MODEL"),
            ("embedding_dimensions", "MEMORY_EMBEDDING_DIMENSIONS"),
            ("embedding_timeout_seconds", "MEMORY_EMBEDDING_TIMEOUT_SECONDS"),
            ("embedding_batch_size", "MEMORY_EMBEDDING_BATCH_SIZE"),
            ("embedding_max_input_tokens", "MEMORY_EMBEDDING_MAX_INPUT_TOKENS"),
            ("main_context_window_tokens", "MEMORY_MAIN_CONTEXT_WINDOW_TOKENS"),
            ("main_context_soft_limit_tokens", "MEMORY_MAIN_CONTEXT_SOFT_LIMIT_TOKENS"),
            ("main_context_hard_limit_tokens", "MEMORY_MAIN_CONTEXT_HARD_LIMIT_TOKENS"),
            ("main_output_reserve_tokens", "MEMORY_MAIN_OUTPUT_RESERVE_TOKENS"),
            ("main_recent_turn_limit", "MEMORY_MAIN_RECENT_TURN_LIMIT"),
            ("main_recent_history_soft_limit_tokens", "MEMORY_MAIN_RECENT_HISTORY_SOFT_LIMIT_TOKENS"),
            ("main_recent_history_hard_limit_tokens", "MEMORY_MAIN_RECENT_HISTORY_HARD_LIMIT_TOKENS"),
            ("side_context_window_tokens", "MEMORY_SIDE_CONTEXT_WINDOW_TOKENS"),
            ("side_context_soft_limit_tokens", "MEMORY_SIDE_CONTEXT_SOFT_LIMIT_TOKENS"),
            ("side_context_hard_limit_tokens", "MEMORY_SIDE_CONTEXT_HARD_LIMIT_TOKENS"),
            ("side_output_reserve_tokens", "MEMORY_SIDE_OUTPUT_RESERVE_TOKENS"),
            ("side_recent_turn_limit", "MEMORY_SIDE_RECENT_TURN_LIMIT"),
            ("overview_summary_target_tokens", "MEMORY_OVERVIEW_SUMMARY_TARGET_TOKENS"),
            ("overview_summary_max_tokens", "MEMORY_OVERVIEW_SUMMARY_MAX_TOKENS"),
            ("segment_summary_target_tokens", "MEMORY_SEGMENT_SUMMARY_TARGET_TOKENS"),
            ("segment_summary_max_tokens", "MEMORY_SEGMENT_SUMMARY_MAX_TOKENS"),
            ("segment_source_max_tokens", "MEMORY_SEGMENT_SOURCE_MAX_TOKENS"),
            ("segment_max_turns", "MEMORY_SEGMENT_MAX_TURNS"),
            ("segment_check_every_turns", "MEMORY_SEGMENT_CHECK_EVERY_TURNS"),
            ("profile_cache_ttl_seconds", "MEMORY_PROFILE_CACHE_TTL_SECONDS"),
            ("pin_cache_ttl_seconds", "MEMORY_PIN_CACHE_TTL_SECONDS"),
            ("overview_cache_ttl_seconds", "MEMORY_OVERVIEW_CACHE_TTL_SECONDS"),
            ("main_recent_cache_ttl_seconds", "MEMORY_MAIN_RECENT_CACHE_TTL_SECONDS"),
            ("side_recent_cache_ttl_seconds", "MEMORY_SIDE_RECENT_CACHE_TTL_SECONDS"),
        ):
            raw_value = source.get(environment_name)
            if raw_value is not None:
                values[field_name] = raw_value

        return cls.model_validate(values)


class AgentRuntimeDatabaseSettings(BaseModel):
    """
    Runtime 专用的 PostgreSQL 只读连接配置。

    该配置只描述连接池边界，不在模块导入阶段建立网络连接。
    database_url 使用 SecretStr，避免 DSN 中的密码出现在日志或 repr。
    """

    model_config = ConfigDict(
        extra="forbid",
        frozen=True,
    )

    database_url: SecretStr = Field(
        repr=False,
    )

    min_pool_size: int = Field(
        default=DEFAULT_RUNTIME_DATABASE_MIN_POOL_SIZE,
        ge=1,
        le=MAX_RUNTIME_DATABASE_POOL_SIZE,
    )

    max_pool_size: int = Field(
        default=DEFAULT_RUNTIME_DATABASE_MAX_POOL_SIZE,
        ge=1,
        le=MAX_RUNTIME_DATABASE_POOL_SIZE,
    )

    command_timeout_seconds: float = Field(
        default=DEFAULT_RUNTIME_DATABASE_COMMAND_TIMEOUT_SECONDS,
        gt=0,
        le=MAX_RUNTIME_DATABASE_COMMAND_TIMEOUT_SECONDS,
    )

    @field_validator("database_url")
    @classmethod
    def validate_database_url(
        cls,
        value: SecretStr,
    ) -> SecretStr:
        """
        只接受 PostgreSQL DSN，避免误把旧 MySQL URL 注入 Runtime。
        """
        raw_value = value.get_secret_value().strip()
        if not raw_value:
            raise ValueError(
                "AGENT_RUNTIME_DATABASE_URL 不能为空"
            )

        if not raw_value.startswith(
            ("postgresql://", "postgres://")
        ):
            raise ValueError(
                "AGENT_RUNTIME_DATABASE_URL 必须是 PostgreSQL DSN"
            )

        return SecretStr(raw_value)

    @model_validator(mode="after")
    def validate_pool_range(
        self,
    ) -> "AgentRuntimeDatabaseSettings":
        """
        连接池最大值不能小于最小值，避免启动时才发现配置矛盾。
        """
        if self.max_pool_size < self.min_pool_size:
            raise ValueError(
                "max_pool_size 不能小于 min_pool_size"
            )

        return self

    @classmethod
    def from_environment(
        cls,
        environment: Mapping[str, str] | None = None,
    ) -> "AgentRuntimeDatabaseSettings":
        """
        从显式环境映射读取 Runtime PostgreSQL 配置。

        显式传入 environment 便于测试，不会污染测试进程环境。
        """
        source = (
            os.environ
            if environment is None
            else environment
        )

        values: dict[str, object] = {}
        database_url = source.get(
            AGENT_RUNTIME_DATABASE_URL_ENV
        )
        if database_url is not None:
            values["database_url"] = database_url

        for field_name, environment_name in (
            (
                "min_pool_size",
                AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE_ENV,
            ),
            (
                "max_pool_size",
                AGENT_RUNTIME_DATABASE_MAX_POOL_SIZE_ENV,
            ),
            (
                "command_timeout_seconds",
                AGENT_RUNTIME_DATABASE_COMMAND_TIMEOUT_ENV,
            ),
        ):
            raw_value = source.get(environment_name)
            if raw_value is not None:
                values[field_name] = raw_value

        return cls.model_validate(values)


# RuntimeDatabaseSettings 保留一个短名称，便于连接模块和测试导入。
RuntimeDatabaseSettings = AgentRuntimeDatabaseSettings
