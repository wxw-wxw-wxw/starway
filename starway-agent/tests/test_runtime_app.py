"""
独立 Python Agent Runtime 配置、鉴权和路由测试。
"""

import json
from datetime import UTC, datetime, timedelta
from collections.abc import AsyncIterator
from typing import Any

import pytest
import pytest_asyncio
from httpx import ASGITransport, AsyncClient
from pydantic import ValidationError

from core.runtime_config import (
    AGENT_RUNTIME_MODEL_API_KEY_ENV,
    AGENT_RUNTIME_MODEL_TIMEOUT_SECONDS_ENV,
    AGENT_RUNTIME_REDIS_URL_ENV,
    AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_ENV,
    AGENT_RUNTIME_REVIEW_EVALUATION_MODEL_ENV,
    AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_ENV,
    AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_ENV,
    AGENT_RUNTIME_REVIEW_GENERATION_MODEL_ENV,
    AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_ENV,
    AGENT_RUNTIME_SHARED_SECRET_ENV,
    AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV,
    AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV,
    AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV,
    AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV,
    AGENT_RUNTIME_VISION_MAX_IMAGES_ENV,
    AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV,
    AGENT_RUNTIME_VISION_MODEL_ENV,
    AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV,
    AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV,
    AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV,
    MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGIN_LENGTH,
    MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS,
    MAX_RUNTIME_VISION_MODEL_LENGTH,
    AgentRuntimeMemorySettings,
    AgentRuntimeSettings,
)
from core.runtime_security import (
    AGENT_RUNTIME_TOKEN_HEADER,
)
from contracts.context_summary import (  # 测试摘要接口的固定请求与候选契约。
    ContextSummaryCandidate,
    ContextSummaryCandidateRequest,
)
from contracts.learning_event import (  # 构造学习事件候选路由测试数据。
    LearningEventCandidate,
    LearningEventExtractionRequest,
    LearningEventExtractionResponse,
)
from contracts.agent_runtime import (  # 校验复习运行的模式化内部事件。
    AgentRuntimeReviewEvaluationOutput,
    AgentRuntimeReviewGenerationOutput,
    validate_agent_runtime_event_for_mode,
)
from runtime_app import create_runtime_app
from services.context_summary_service import (  # 构造摘要失败时的安全错误。
    ContextSummaryGenerationError,
)
from services.learning_event_extractor import (  # 验证模型失败时的安全接口响应。
    LearningEventExtractionError,
)
from services.runtime_stream_service import (
    RuntimeStreamService,
    RuntimeStructuredCompletion,
)
from services.runtime_dependencies import RuntimeHealthSnapshot

VALID_RUNTIME_SECRET = (
    "test-runtime-secret-0123456789abcdef"
)


def valid_runtime_request() -> dict[str, Any]:
    """
    返回合法的主回答 Runtime 请求。
    """
    return {
        "contract_version": "1.5",
        "request_id": "runtime-request-001",
        "run_id": (
            "11111111-1111-4111-8111-111111111111"
        ),
        "mode": "main",
        "user": {
            "id": (
                "22222222-2222-4222-8222-222222222222"
            ),
            "role": "student",
        },
        "conversation": {
            "id": (
                "33333333-3333-4333-8333-333333333333"
            ),
            "subject": "physics",
            "education_stage": "high",
        },
        "message": {
            "id": (
                "44444444-4444-4444-8444-444444444444"
            ),
            "sequence_number": 11,
            "content": "请解释动量守恒定律。",
        },
        "context_policy": {
            "before_sequence": 11,
            "history_turn_limit": 10,
            "memory_enabled": False,
        },
        "anchor_message_id": None,
        "locale": "zh-CN",
        "deadline_at": (
            datetime.now(UTC)
            + timedelta(minutes=5)
        ).isoformat(),
    }


@pytest_asyncio.fixture
async def runtime_client() -> AsyncIterator[
    AsyncClient
]:
    """
    创建不依赖旧 main.py 和数据库的 Runtime 客户端。
    """
    settings = AgentRuntimeSettings(
        shared_secret=VALID_RUNTIME_SECRET,
    )

    app = create_runtime_app(settings)

    transport = ASGITransport(app=app)

    async with AsyncClient(
        transport=transport,
        base_url="http://runtime-test",
    ) as client:
        yield client


def test_runtime_settings_loads_valid_secret():
    """
    应从显式环境映射中读取合法共享密钥。
    """
    settings = (
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: (
                    VALID_RUNTIME_SECRET
                ),
            }
        )
    )

    assert (
        settings.shared_secret.get_secret_value()
        == VALID_RUNTIME_SECRET
    )

    assert VALID_RUNTIME_SECRET not in repr(
        settings
    )
    assert settings.main_model == "deepseek-flash"
    assert settings.side_model == "deepseek-flash"
    assert settings.model_timeout_seconds == 90.0


def test_runtime_settings_loads_explicit_model_configuration():
    """模型密钥、地址和模型名应与内部共享密钥分开配置。"""
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_MODEL_API_KEY_ENV: "model-key",
            AGENT_RUNTIME_MODEL_TIMEOUT_SECONDS_ENV: "45",
            "AGENT_RUNTIME_MODEL_BASE_URL": "https://model.example/v1",
            "AGENT_RUNTIME_MAIN_MODEL": "main-model",
            "AGENT_RUNTIME_SIDE_MODEL": "side-model",
            "AGENT_RUNTIME_RAG_ENABLED": "false",
        }
    )

    assert settings.model_api_key.get_secret_value() == "model-key"
    assert settings.model_base_url == "https://model.example/v1"
    assert settings.main_model == "main-model"
    assert settings.side_model == "side-model"
    assert settings.rag_enabled is False
    assert settings.model_timeout_seconds == 45.0
    assert "model-key" not in repr(settings)


def test_runtime_memory_settings_uses_frozen_defaults():
    """G7 默认向量规格、上下文预算和可选缓存必须与设计一致。"""
    settings = AgentRuntimeMemorySettings.from_environment({})

    assert settings.redis_url is None
    assert settings.redis_connect_timeout_seconds == 0.25
    assert settings.redis_read_timeout_seconds == 0.5
    assert settings.embedding_model == "text-embedding-v4"
    assert settings.embedding_dimensions == 1024
    assert settings.embedding_timeout_seconds == 20.0
    assert settings.embedding_batch_size == 10
    assert settings.embedding_max_input_tokens == 8192
    assert settings.main_context_window_tokens == 1_048_576
    assert settings.main_context_soft_limit_tokens == 14_000
    assert settings.main_context_hard_limit_tokens == 18_000
    assert settings.main_output_reserve_tokens == 6_000
    assert settings.main_recent_turn_limit == 5
    assert settings.main_recent_history_soft_limit_tokens == 4_000
    assert settings.main_recent_history_hard_limit_tokens == 5_000
    assert settings.side_context_soft_limit_tokens == 6_000
    assert settings.side_context_hard_limit_tokens == 8_000
    assert settings.side_output_reserve_tokens == 3_000
    assert settings.side_recent_turn_limit == 5
    assert settings.overview_summary_target_tokens == 900
    assert settings.overview_summary_max_tokens == 1200
    assert settings.segment_summary_target_tokens == 450
    assert settings.segment_summary_max_tokens == 600
    assert settings.segment_source_max_tokens == 12_000
    assert settings.segment_max_turns == 10
    assert settings.segment_check_every_turns == 5
    assert settings.profile_cache_ttl_seconds == 2700
    assert settings.pin_cache_ttl_seconds == 2700
    assert settings.overview_cache_ttl_seconds == 1800
    assert settings.main_recent_cache_ttl_seconds == 1200
    assert settings.side_recent_cache_ttl_seconds == 1200


def test_runtime_memory_settings_loads_environment():
    """Runtime 应读取独立只读 Redis 地址和 G7 可调上下文配置。"""
    redis_url = (
        "redis://runtime-reader:example-password@localhost:6379/0"
    )
    settings = AgentRuntimeMemorySettings.from_environment(
        {
            AGENT_RUNTIME_REDIS_URL_ENV: redis_url,
            "REDIS_CONNECT_TIMEOUT_SECONDS": "0.4",
            "REDIS_READ_TIMEOUT_SECONDS": "0.8",
            "MEMORY_EMBEDDING_BATCH_SIZE": "4",
            "MEMORY_MAIN_RECENT_TURN_LIMIT": "3",
            "MEMORY_SIDE_RECENT_TURN_LIMIT": "2",
            "MEMORY_PROFILE_CACHE_TTL_SECONDS": "1800",
        }
    )

    assert settings.redis_url is not None
    assert settings.redis_url.get_secret_value() == redis_url
    assert settings.redis_connect_timeout_seconds == 0.4
    assert settings.redis_read_timeout_seconds == 0.8
    assert settings.embedding_batch_size == 4
    assert settings.main_recent_turn_limit == 3
    assert settings.side_recent_turn_limit == 2
    assert settings.profile_cache_ttl_seconds == 1800
    assert redis_url not in repr(settings)


@pytest.mark.parametrize("redis_url", ["", "   "])
def test_runtime_memory_settings_empty_redis_url_disables_cache(
    redis_url: str,
):
    """空 Redis 地址与 Go 一致，表示不启用可选缓存。"""
    settings = AgentRuntimeMemorySettings.from_environment(
        {AGENT_RUNTIME_REDIS_URL_ENV: redis_url}
    )

    assert settings.redis_url is None


@pytest.mark.parametrize(
    "overrides",
    [
        {"MEMORY_EMBEDDING_MODEL": "text-embedding-v3"},
        {"MEMORY_EMBEDDING_DIMENSIONS": "768"},
        {"MEMORY_EMBEDDING_BATCH_SIZE": "11"},
        {"MEMORY_EMBEDDING_MAX_INPUT_TOKENS": "8193"},
        {"MEMORY_EMBEDDING_TIMEOUT_SECONDS": "0"},
        {AGENT_RUNTIME_REDIS_URL_ENV: "http://reader:secret@localhost:6379/0"},
        {"MEMORY_MAIN_CONTEXT_SOFT_LIMIT_TOKENS": "18001"},
        {"MEMORY_MAIN_RECENT_HISTORY_SOFT_LIMIT_TOKENS": "5001"},
        {"MEMORY_OVERVIEW_SUMMARY_TARGET_TOKENS": "1201"},
        {"MEMORY_SEGMENT_SUMMARY_TARGET_TOKENS": "601"},
        {
            "MEMORY_SEGMENT_MAX_TURNS": "5",
            "MEMORY_SEGMENT_CHECK_EVERY_TURNS": "6",
        },
        {"MEMORY_MAIN_CONTEXT_WINDOW_TOKENS": "20000"},
    ],
    ids=[
        "unsupported_embedding_model",
        "wrong_embedding_dimensions",
        "batch_size_over_provider_limit",
        "input_tokens_over_provider_limit",
        "embedding_timeout_too_short",
        "invalid_redis_scheme",
        "main_soft_limit_over_hard_limit",
        "recent_history_soft_limit_over_hard_limit",
        "overview_target_over_maximum",
        "segment_target_over_maximum",
        "segment_check_interval_over_segment_length",
        "context_window_cannot_fit_budget",
    ],
)
def test_runtime_memory_settings_rejects_invalid_environment(
    overrides: dict[str, str],
):
    """拒绝超出模型接口和冻结预算边界的 Runtime 配置。"""
    with pytest.raises(ValidationError) as error:
        AgentRuntimeMemorySettings.from_environment(overrides)

    redis_url = overrides.get(AGENT_RUNTIME_REDIS_URL_ENV)
    if redis_url is not None:
        assert redis_url not in str(error.value)


@pytest.mark.parametrize(
    "model_timeout",
    [
        "0",
        "-1",
        "301",
        "not-a-number",
    ],
    ids=[
        "zero",
        "negative",
        "too_large",
        "not_numeric",
    ],
)
def test_runtime_settings_rejects_invalid_model_timeout(
    model_timeout: str,
):
    """单次模型调用超时必须处于安全范围内。"""
    with pytest.raises(ValidationError):
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: (
                    VALID_RUNTIME_SECRET
                ),
                AGENT_RUNTIME_MODEL_TIMEOUT_SECONDS_ENV: (
                    model_timeout
                ),
            }
        )


@pytest.mark.parametrize(
    "environment",
    [
        {},
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: (
                "too-short"
            ),
        },
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: (
                " "
                + "a" * 32
                + " "
            ),
        },
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: (
                "密" * 32
            ),
        },
    ],
    ids=[
        "missing",
        "too_short",
        "contains_whitespace",
        "non_ascii",
    ],
)
def test_runtime_settings_rejects_invalid_secret(
    environment: dict[str, str],
):
    """
    应拒绝缺失或不适合 HTTP 请求头的共享密钥。
    """
    with pytest.raises(ValidationError):
        AgentRuntimeSettings.from_environment(
            environment
        )


def test_runtime_settings_uses_frozen_review_defaults():
    """复习默认使用同一个 Flash 模型，但超时独立于主线。"""
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: (
                VALID_RUNTIME_SECRET
            ),
        }
    )

    assert (
        settings.review_generation_model
        == "deepseek-flash"
    )
    assert (
        settings.review_evaluation_model
        == "deepseek-flash"
    )
    assert settings.review_connect_timeout_seconds == 10.0
    assert (
        settings.review_first_byte_timeout_seconds
        == 120.0
    )
    assert (
        settings.review_generation_timeout_seconds
        == 120.0
    )
    assert (
        settings.review_evaluation_timeout_seconds
        == 120.0
    )
    # 冻结文档第 22 节：出题和评价各 120 秒，
    # 不能沿用主线单次模型调用的 90 秒。
    assert settings.review_generation_timeout_seconds != (
        settings.model_timeout_seconds
    )


def test_runtime_settings_loads_review_environment():
    """复习的模型与超时配置只从环境变量读取。"""
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: (
                VALID_RUNTIME_SECRET
            ),
            AGENT_RUNTIME_REVIEW_GENERATION_MODEL_ENV: (
                "review-generate-model"
            ),
            AGENT_RUNTIME_REVIEW_EVALUATION_MODEL_ENV: (
                "review-evaluate-model"
            ),
            AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_ENV: (
                "5"
            ),
            AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_ENV: (
                "180"
            ),
            AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_ENV: (
                "150"
            ),
            AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_ENV: (
                "180"
            ),
        }
    )

    assert (
        settings.review_generation_model
        == "review-generate-model"
    )
    assert (
        settings.review_evaluation_model
        == "review-evaluate-model"
    )
    assert settings.review_connect_timeout_seconds == 5.0
    assert (
        settings.review_first_byte_timeout_seconds
        == 180.0
    )
    assert (
        settings.review_generation_timeout_seconds
        == 150.0
    )
    assert (
        settings.review_evaluation_timeout_seconds
        == 180.0
    )


@pytest.mark.parametrize(
    "overrides",
    [
        {
            AGENT_RUNTIME_REVIEW_GENERATION_MODEL_ENV: (
                "   "
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_EVALUATION_MODEL_ENV: (
                " \t "
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_ENV: (
                "0"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_ENV: (
                "61"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_CONNECT_TIMEOUT_ENV: (
                "not-a-number"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_ENV: (
                "0"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_ENV: (
                "601"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_ENV: (
                "0"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_ENV: (
                "601"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_ENV: (
                "0"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT_ENV: (
                "601"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_FIRST_BYTE_TIMEOUT_ENV: (
                "60"
            ),
        },
        {
            AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT_ENV: (
                "300"
            ),
        },
    ],
    ids=[
        "blank_generation_model",
        "blank_evaluation_model",
        "zero_connect_timeout",
        "connect_timeout_too_large",
        "connect_timeout_not_numeric",
        "zero_first_byte_timeout",
        "first_byte_timeout_too_large",
        "zero_generation_timeout",
        "generation_timeout_too_large",
        "zero_evaluation_timeout",
        "evaluation_timeout_too_large",
        "first_byte_shorter_than_total",
        "total_longer_than_first_byte",
    ],
)
def test_runtime_settings_rejects_invalid_review_environment(
    overrides: dict[str, str],
):
    """复习配置必须满足范围和非流式首字节约束。"""
    environment = {
        AGENT_RUNTIME_SHARED_SECRET_ENV: (
            VALID_RUNTIME_SECRET
        ),
    }
    environment.update(overrides)

    with pytest.raises(ValidationError):
        AgentRuntimeSettings.from_environment(
            environment
        )


def test_runtime_vision_settings_uses_frozen_defaults():
    """图片输入默认配置必须与执行卡片冻结的规格一致。"""
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
        }
    )

    assert settings.vision_model == "deepseek-flash"
    assert settings.vision_model_timeout_seconds == 120.0
    assert settings.vision_prompt_version == "vision-initial-v1"
    assert settings.vision_schema_version == "vision-analysis-v1"
    assert settings.vision_max_structured_output_bytes == 65536
    assert settings.vision_max_images == 3
    assert settings.vision_max_image_bytes == 10_485_760
    assert settings.vision_download_connect_timeout_seconds == 3.0
    assert settings.vision_download_read_timeout_seconds == 30.0
    assert settings.vision_allowed_image_origins == ()
    assert MAX_RUNTIME_VISION_MODEL_LENGTH == 100

    with pytest.raises(ValidationError):
        settings.vision_max_images = 1


def test_runtime_vision_settings_loads_environment():
    """Runtime 应读取图片模型、版本、体积和下载超时配置。"""
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_MODEL_ENV: "  qwen-vl-max  ",
            AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV: "45",
            AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV: " vision-v2 ",
            AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV: (
                "vision-analysis-v2"
            ),
            AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV: (
                "4096"
            ),
            AGENT_RUNTIME_VISION_MAX_IMAGES_ENV: "2",
            AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV: "5242880",
            AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV: (
                "1.5"
            ),
            AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: (
                "15"
            ),
            AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: (
                "https://minio.example:9000"
            ),
        }
    )

    assert settings.vision_model == "qwen-vl-max"
    assert settings.vision_model_timeout_seconds == 45.0
    assert settings.vision_prompt_version == "vision-v2"
    assert settings.vision_schema_version == "vision-analysis-v2"
    assert settings.vision_max_structured_output_bytes == 4096
    assert settings.vision_max_images == 2
    assert settings.vision_max_image_bytes == 5_242_880
    assert settings.vision_download_connect_timeout_seconds == 1.5
    assert settings.vision_download_read_timeout_seconds == 15.0
    assert settings.vision_allowed_image_origins == (
        "https://minio.example:9000",
    )


def test_runtime_vision_settings_accepts_boundary_values():
    """体积与超时的下限和上限都必须可接受。"""
    minimum = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV: "1",
            AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV: (
                "1024"
            ),
            AGENT_RUNTIME_VISION_MAX_IMAGES_ENV: "1",
            AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV: "1",
            AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV: (
                "0.1"
            ),
            AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: "1",
        }
    )
    maximum = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV: "300",
            AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV: (
                "65536"
            ),
            AGENT_RUNTIME_VISION_MAX_IMAGES_ENV: "3",
            AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV: "10485760",
            AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV: (
                "30"
            ),
            AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: (
                "120"
            ),
        }
    )

    assert minimum.vision_model_timeout_seconds == 1.0
    assert minimum.vision_max_structured_output_bytes == 1024
    assert minimum.vision_max_images == 1
    assert minimum.vision_max_image_bytes == 1
    assert minimum.vision_download_connect_timeout_seconds == 0.1
    assert minimum.vision_download_read_timeout_seconds == 1.0

    assert maximum.vision_model_timeout_seconds == 300.0
    assert maximum.vision_max_structured_output_bytes == 65536
    assert maximum.vision_max_images == 3
    assert maximum.vision_max_image_bytes == 10_485_760
    assert maximum.vision_download_connect_timeout_seconds == 30.0
    assert maximum.vision_download_read_timeout_seconds == 120.0


@pytest.mark.parametrize(
    "overrides",
    [
        {
            AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV: "0",
        },
        {
            AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV: "0.5",
        },
        {
            AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV: "301",
        },
        {
            AGENT_RUNTIME_VISION_MODEL_TIMEOUT_SECONDS_ENV: (
                "not-a-number"
            ),
        },
        {
            AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV: (
                "1023"
            ),
        },
        {
            AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV: (
                "65537"
            ),
        },
        {
            AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV: "0",
        },
        {
            AGENT_RUNTIME_VISION_MAX_STRUCTURED_OUTPUT_BYTES_ENV: (
                "not-a-number"
            ),
        },
        {
            AGENT_RUNTIME_VISION_MAX_IMAGES_ENV: "0",
        },
        {
            AGENT_RUNTIME_VISION_MAX_IMAGES_ENV: "4",
        },
        {
            AGENT_RUNTIME_VISION_MAX_IMAGES_ENV: "not-a-number",
        },
        {
            AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV: "0",
        },
        {
            AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV: "10485761",
        },
        {
            AGENT_RUNTIME_VISION_MAX_IMAGE_BYTES_ENV: "not-a-number",
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV: (
                "0"
            ),
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV: (
                "0.05"
            ),
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV: (
                "31"
            ),
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_CONNECT_TIMEOUT_SECONDS_ENV: (
                "not-a-number"
            ),
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: "0",
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: (
                "0.5"
            ),
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: (
                "121"
            ),
        },
        {
            AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: (
                "not-a-number"
            ),
        },
    ],
    ids=[
        "zero_model_timeout",
        "model_timeout_below_minimum",
        "model_timeout_too_large",
        "model_timeout_not_numeric",
        "structured_output_below_minimum",
        "structured_output_too_large",
        "zero_structured_output",
        "structured_output_not_numeric",
        "zero_max_images",
        "max_images_over_message_limit",
        "max_images_not_numeric",
        "zero_max_image_bytes",
        "max_image_bytes_too_large",
        "max_image_bytes_not_numeric",
        "zero_connect_timeout",
        "connect_timeout_below_minimum",
        "connect_timeout_too_large",
        "connect_timeout_not_numeric",
        "zero_read_timeout",
        "read_timeout_below_minimum",
        "read_timeout_too_large",
        "read_timeout_not_numeric",
    ],
)
def test_runtime_vision_settings_rejects_out_of_range_numbers(
    overrides: dict[str, str],
):
    """图片体积与超时必须处于卡片冻结的范围内。"""
    environment = {
        AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
    }
    environment.update(overrides)

    with pytest.raises(ValidationError):
        AgentRuntimeSettings.from_environment(environment)


@pytest.mark.parametrize(
    "overrides",
    [
        {
            AGENT_RUNTIME_VISION_MODEL_ENV: "   ",
        },
        {
            AGENT_RUNTIME_VISION_MODEL_ENV: "\t",
        },
        {
            AGENT_RUNTIME_VISION_MODEL_ENV: "vision\nmodel",
        },
        {
            AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV: "",
        },
        {
            AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV: "   ",
        },
        {
            AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV: "v" * 101,
        },
        {
            AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV: "v1\nv2",
        },
        {
            AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV: "",
        },
        {
            AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV: "\x00",
        },
        {
            AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV: "s" * 101,
        },
    ],
    ids=[
        "blank_model",
        "control_only_model",
        "model_with_newline",
        "empty_prompt_version",
        "blank_prompt_version",
        "prompt_version_too_long",
        "prompt_version_with_newline",
        "empty_schema_version",
        "schema_version_with_nul",
        "schema_version_too_long",
    ],
)
def test_runtime_vision_settings_rejects_invalid_model_and_versions(
    overrides: dict[str, str],
):
    """图片模型名和版本号必须是非空、无控制字符的短文本。"""
    environment = {
        AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
    }
    environment.update(overrides)

    with pytest.raises(ValidationError):
        AgentRuntimeSettings.from_environment(environment)


def test_runtime_vision_model_length_boundary_matches_database_column():
    """图片模型名 100 个字符通过、101 个字符拒绝，且不回显原值。"""
    accepted_name = "v" * 100

    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_MODEL_ENV: accepted_name,
        }
    )

    assert settings.vision_model == accepted_name
    assert len(settings.vision_model) == 100

    rejected_name = "v" * 101

    with pytest.raises(ValidationError) as error:
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
                AGENT_RUNTIME_VISION_MODEL_ENV: rejected_name,
            }
        )

    message = str(error.value)
    assert rejected_name not in message
    assert "图片模型名称不能超过 100 个字符" in message


def test_runtime_vision_model_limit_is_vision_only():
    """
    通用模型名仍允许 200 个字符，收紧的只有图片模型。

    图片模型名要写入 VARCHAR(100) 列，沿用通用的 200 会让服务正常
    启动、运行到写库时才失败。
    """
    general_name = "m" * 101

    general = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            "AGENT_RUNTIME_MAIN_MODEL": general_name,
            "AGENT_RUNTIME_SIDE_MODEL": general_name,
        }
    )
    assert general.main_model == general_name
    assert general.side_model == general_name

    with pytest.raises(ValidationError) as error:
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
                AGENT_RUNTIME_VISION_MODEL_ENV: general_name,
            }
        )

    assert general_name not in str(error.value)


def test_runtime_vision_allowed_image_origins_normalizes_entries():
    """来源白名单允许末尾斜杠，并统一小写、去重、按字典序排序。"""
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: (
                " HTTPS://MinIO.Example:9000/, "
                "http://second.example, "
                "https://minio.example:9000, "
                " https://first.example/ "
            ),
        }
    )

    assert settings.vision_allowed_image_origins == (
        "http://second.example",
        "https://first.example",
        "https://minio.example:9000",
    )


@pytest.mark.parametrize(
    "raw_origins",
    ["", "   ", "\t\n"],
    ids=["empty", "spaces", "whitespace_only"],
)
def test_runtime_vision_allowed_image_origins_empty_disables_downloads(
    raw_origins: str,
):
    """空来源白名单表示不允许任何网络来源，而不是跳过校验。"""
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: (
                raw_origins
            ),
        }
    )

    assert settings.vision_allowed_image_origins == ()


def test_runtime_vision_allowed_image_origins_accepts_sixteen_entries():
    """白名单上限 16 项。"""
    raw_origins = ",".join(
        f"https://origin-{index}.example"
        for index in range(MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS)
    )

    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: (
                raw_origins
            ),
        }
    )

    assert len(settings.vision_allowed_image_origins) == 16
    assert MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS == 16
    assert settings.vision_allowed_image_origins[0] == (
        "https://origin-0.example"
    )


def test_runtime_vision_allowed_image_origins_rejects_seventeen_entries():
    """超过 16 项必须拒绝，白名单不能无界增长。"""
    raw_origins = ",".join(
        f"https://origin-{index}.example" for index in range(17)
    )

    with pytest.raises(ValidationError) as error:
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
                AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: (
                    raw_origins
                ),
            }
        )

    message = str(error.value)
    assert "origin-16.example" not in message
    assert raw_origins not in message


def test_runtime_vision_allowed_image_origin_length_boundary():
    """单项来源以 512 字符为界：恰好 512 通过，513 被拒绝且错误不回显原文。"""
    prefix = "https://"
    suffix = ".example"
    filler = (
        MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGIN_LENGTH
        - len(prefix)
        - len(suffix)
    )

    accepted = prefix + "a" * filler + suffix
    assert len(accepted) == MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGIN_LENGTH

    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: accepted,
        }
    )

    assert settings.vision_allowed_image_origins == (accepted,)

    sentinel = "sentinel-origin-too-long-5e27"
    rejected = (
        prefix
        + sentinel
        + "b"
        * (
            MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGIN_LENGTH
            + 1
            - len(prefix)
            - len(sentinel)
            - len(suffix)
        )
        + suffix
    )
    assert len(rejected) == MAX_RUNTIME_VISION_ALLOWED_IMAGE_ORIGIN_LENGTH + 1

    with pytest.raises(ValidationError) as error:
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
                AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: rejected,
            }
        )

    message = str(error.value)
    assert "单个来源不能超过 512 个字符" in message
    # 超长取值在 pydantic 渲染时本身会被截断，所以"完整原值/整段哨兵不在文本里"
    # 这两条对 hide_input_in_errors 不敏感，只作为兜底；真正兜住回显的是下面
    # 两条：关闭该开关时 pydantic 会渲染 input_value，并把原值前段带进文本。
    assert sentinel not in message
    assert rejected not in message
    assert "input_value" not in message
    assert rejected[:20] not in message
    assert sentinel not in repr(error.value.errors(include_input=False))


@pytest.mark.parametrize(
    ("raw_origins", "sentinel"),
    [
        (
            "ftp://sentinel-scheme-2c7a.example",
            "sentinel-scheme-2c7a",
        ),
        (
            "sentinel-host-4d1b.example",
            "sentinel-host-4d1b",
        ),
        (
            "//sentinel-relative-6f30.example",
            "sentinel-relative-6f30",
        ),
        (
            "http:/sentinel-typo-8a54.example",
            "sentinel-typo-8a54",
        ),
        (
            "http://user:sentinel-password-1e6f@sentinel-credential.example",
            "sentinel-password-1e6f",
        ),
        (
            "http://sentinel-userinfo-3b8c@example.test",
            "sentinel-userinfo-3b8c",
        ),
        (
            "https://sentinel-path-5a2d.example/objects",
            "sentinel-path-5a2d",
        ),
        (
            "https://sentinel-query-7c40.example?token=1",
            "sentinel-query-7c40",
        ),
        (
            "https://sentinel-fragment-9d13.example#part",
            "sentinel-fragment-9d13",
        ),
        (
            "https://sentinel-empty-0f26.example,",
            "sentinel-empty-0f26",
        ),
        (
            "https://sentinel-double-6e91.example,,https://other.example",
            "sentinel-double-6e91",
        ),
        (
            "https://sentinel-blank-4b75.example next",
            "sentinel-blank-4b75",
        ),
        (
            "https://sentinel-port-2a38.example:port",
            "sentinel-port-2a38",
        ),
        (
            "https://sentinel-zero-port-8c6d.example:0",
            "sentinel-zero-port-8c6d",
        ),
        (
            "http://sentinel-trailing-9e54.example//",
            "sentinel-trailing-9e54",
        ),
    ],
    ids=[
        "unsupported_scheme",
        "missing_scheme",
        "protocol_relative",
        "single_slash_scheme",
        "embedded_credentials",
        "username_without_password",
        "with_path",
        "with_query",
        "with_fragment",
        "trailing_empty_item",
        "empty_item_in_middle",
        "internal_whitespace",
        "non_numeric_port",
        "zero_port",
        "double_trailing_slash",
    ],
)
def test_runtime_vision_allowed_image_origins_rejects_invalid_entries(
    raw_origins: str,
    sentinel: str,
):
    """来源必须是纯 origin：不带凭据、路径、查询和片段。"""
    with pytest.raises(ValidationError) as error:
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
                AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: (
                    raw_origins
                ),
            }
        )

    message = str(error.value)
    assert sentinel not in message
    assert raw_origins not in message

    safe_entries = repr(error.value.errors(include_input=False))
    assert sentinel not in safe_entries
    assert raw_origins not in safe_entries


def test_runtime_vision_validation_error_hides_raw_input():
    """
    校验失败的错误文本不得回显传入的原值。

    hide_input_in_errors 只作用于异常文本和 repr；pydantic 的 errors()
    默认仍带 input 原值供调试，需要结构化输出时必须显式 include_input=False。
    """
    sentinel = "sentinel-model-key-5c2e-9a71"

    with pytest.raises(ValidationError) as error:
        AgentRuntimeSettings.from_environment(
            {
                AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
                AGENT_RUNTIME_VISION_MAX_IMAGES_ENV: sentinel,
            }
        )

    validation_error = error.value

    assert sentinel not in str(validation_error)
    assert sentinel not in repr(validation_error)

    safe_entries = validation_error.errors(include_input=False)
    assert sentinel not in repr(safe_entries)
    for entry in safe_entries:
        assert sentinel not in entry["msg"]


def test_runtime_vision_settings_repr_hides_secrets():
    """配置表示隐藏模型密钥，但保留规范化后的来源白名单。"""
    model_api_key = "sentinel-model-key-7b41-2f8d"
    settings = AgentRuntimeSettings.from_environment(
        {
            AGENT_RUNTIME_SHARED_SECRET_ENV: VALID_RUNTIME_SECRET,
            AGENT_RUNTIME_MODEL_API_KEY_ENV: model_api_key,
            AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: (
                "https://origin.example:9000"
            ),
        }
    )

    representation = repr(settings)
    assert model_api_key not in representation
    assert VALID_RUNTIME_SECRET not in representation
    assert settings.vision_model in representation
    assert "https://origin.example:9000" in representation


async def test_runtime_health_requires_internal_secret(
    runtime_client: AsyncClient,
):
    """
    健康检查必须使用内部凭证。
    """
    missing_response = await runtime_client.get(
        "/internal/v1/health"
    )
    wrong_response = await runtime_client.get(
        "/internal/v1/health",
        headers={
            AGENT_RUNTIME_TOKEN_HEADER: (
                "wrong-runtime-secret-0123456789abcdef"
            ),
        },
    )

    assert missing_response.status_code == 401
    assert wrong_response.status_code == 401
    assert missing_response.json() == wrong_response.json()


async def test_runtime_health_returns_degraded_status(
    runtime_client: AsyncClient,
):
    """核心依赖不可用时返回 503 和完整降级正文。"""
    response = await runtime_client.get(
        "/internal/v1/health",
        headers={
            AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET,
        },
    )

    assert response.status_code == 503
    assert response.json() == {
        "status": "degraded",
        "dependencies": {
            "database": "unavailable",
            "model": "unavailable",
            "workflow": "unavailable",
            "rag": "unavailable",
        },
        "service": "starway-agent-runtime",
        "contract_version": "1.5",
        "dual_path": {
            "status": "disabled",
            "assembly_version": "dual-path-main-assembly-v1",
            "checked_at": None,
        },
    }


@pytest.mark.parametrize(
    "path",
    [
        "/auth/login",
        "/ai/ask",
        "/memory",
        "/tasks",
        "/docs",
        "/openapi.json",
    ],
)
async def test_runtime_does_not_expose_old_routes(
    runtime_client: AsyncClient,
    path: str,
):
    """
    独立 Runtime 不得暴露旧应用及文档路由。
    """
    response = await runtime_client.get(path)

    assert response.status_code == 404


async def test_runtime_stream_rejects_missing_and_wrong_secret(
    runtime_client: AsyncClient,
):
    """
    缺失和错误凭证应返回完全相同的结果。
    """
    missing_response = await runtime_client.post(
        "/internal/v1/agent-runs/stream",
        json=valid_runtime_request(),
    )

    wrong_response = await runtime_client.post(
        "/internal/v1/agent-runs/stream",
        headers={
            AGENT_RUNTIME_TOKEN_HEADER: (
                "wrong-runtime-secret-0123456789abcdef"
            ),
        },
        json=valid_runtime_request(),
    )

    assert missing_response.status_code == 401
    assert wrong_response.status_code == 401

    assert (
        missing_response.json()
        == wrong_response.json()
        == {
            "detail": {
                "code": (
                    "invalid_internal_credential"
                ),
                "message": "内部服务认证失败",
            },
        }
    )


async def test_user_bearer_token_cannot_replace_internal_secret(
    runtime_client: AsyncClient,
):
    """
    用户 Authorization 令牌不能作为服务间凭证。
    """
    response = await runtime_client.post(
        "/internal/v1/agent-runs/stream",
        headers={
            "Authorization": (
                f"Bearer {VALID_RUNTIME_SECRET}"
            ),
        },
        json=valid_runtime_request(),
    )

    assert response.status_code == 401


async def test_runtime_stream_accepts_internal_secret(
    runtime_client: AsyncClient,
):
    """
    正确凭证和合法请求应进入尚未实现的工作流接口。
    """
    response = await runtime_client.post(
        "/internal/v1/agent-runs/stream",
        headers={
            AGENT_RUNTIME_TOKEN_HEADER: (
                VALID_RUNTIME_SECRET
            ),
        },
        json=valid_runtime_request(),
    )

    assert response.status_code == 501
    assert response.json() == {
        "detail": {
            "code": "agent_runtime_not_ready",
            "message": "Agent 工作流尚未接入",
        },
    }

async def test_runtime_stream_returns_ndjson_when_service_is_injected():
    """
    注入流式服务后，
    Runtime 接口应返回完整、合法的 NDJSON 事件流。
    """
    async def fake_executor(request):
        yield "第一段"
        yield "第二段"

    settings = AgentRuntimeSettings(
        shared_secret=VALID_RUNTIME_SECRET,
    )

    stream_service = RuntimeStreamService(
        fake_executor
    )

    app = create_runtime_app(
        settings,
        stream_service=stream_service,
    )

    # 防止同一个 POST 路由被重复注册。
    stream_routes = [
        route
        for route in app.routes
        if (
            getattr(route, "path", None)
            == "/internal/v1/agent-runs/stream"
            and "POST"
            in getattr(
                route,
                "methods",
                set(),
            )
        )
    ]

    assert len(stream_routes) == 1

    transport = ASGITransport(app=app)

    async with AsyncClient(
        transport=transport,
        base_url="http://runtime-test",
    ) as client:
        response = await client.post(
            "/internal/v1/agent-runs/stream",
            headers={
                AGENT_RUNTIME_TOKEN_HEADER: (
                    VALID_RUNTIME_SECRET
                ),
            },
            json=valid_runtime_request(),
        )

    assert response.status_code == 200

    assert response.headers[
        "content-type"
    ].startswith(
        "application/x-ndjson"
    )

    assert (
        response.headers["cache-control"]
        == "no-cache"
    )

    assert (
        response.headers["x-accel-buffering"]
        == "no"
    )

    events = [
        json.loads(line)
        for line in response.text.splitlines()
    ]

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "progress",
        "delta",
        "delta",
        "completed",
    ]

    assert events[0] == {
        "request_id": "runtime-request-001",
        "type": "progress",
        "stage": "planning",
    }

    assert events[1] == {
        "request_id": "runtime-request-001",
        "type": "progress",
        "stage": "generating_answer",
    }

    assert [
        event["content"]
        for event in events
        if event["type"] == "delta"
    ] == [
        "第一段",
        "第二段",
    ]

    assert events[-1] == {
        "request_id": "runtime-request-001",
        "type": "completed",
    }


@pytest.mark.asyncio
async def test_runtime_lifespan_builds_and_closes_dependencies():
    """应用启动和关闭应各调用一次显式依赖工厂与 close。"""
    calls: list[str] = []

    async def fake_executor(request):
        yield "ok"

    class FakeLifecycle:
        stream_service = RuntimeStreamService(fake_executor)

        async def snapshot(self):
            return RuntimeHealthSnapshot(
                database="available",
                model="available",
                workflow="available",
                rag="disabled",
            )

        async def close(self):
            calls.append("closed")

    async def factory():
        calls.append("built")
        return FakeLifecycle()

    settings = AgentRuntimeSettings(
        shared_secret=VALID_RUNTIME_SECRET,
    )
    app = create_runtime_app(
        settings,
        runtime_dependency_factory=factory,
    )

    async with app.router.lifespan_context(app):
        transport = ASGITransport(app=app)
        async with AsyncClient(
            transport=transport,
            base_url="http://runtime-test",
        ) as client:
            response = await client.get(
                "/internal/v1/health",
                headers={
                    AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET,
                },
            )
            assert response.status_code == 200
            assert response.json()["status"] == "ok"
            assert response.json()["dependencies"] == {
                "database": "available",
                "model": "available",
                "workflow": "available",
                "rag": "disabled",
            }

    assert calls == ["built", "closed"]

async def test_runtime_stream_validates_request_contract(
    runtime_client: AsyncClient,
):
    """
    正确凭证不能绕过 Runtime 请求契约。
    """
    response = await runtime_client.post(
        "/internal/v1/agent-runs/stream",
        headers={
            AGENT_RUNTIME_TOKEN_HEADER: (
                VALID_RUNTIME_SECRET
            ),
        },
        json={
            "contract_version": "2.0",
        },
    )

    assert response.status_code == 422


def context_summary_request() -> dict[str, Any]:
    """返回合法的单轮摘要候选请求。"""
    return {
        "scope_type": "main",
        "summary_type": "segment",
        "start_position": 1,
        "end_position": 1,
        "coverage_version": 123,
        "source_turns": [
            {
                "position": 1,
                "user_content": "问题内容",
                "assistant_content": "解答内容",
                "token_upper_bound": 20,
            }
        ],
        "segment_summaries": [],
    }


async def test_runtime_health_keeps_core_ready_when_redis_is_unavailable():
    """Redis 故障应报告降级详情，但不能让核心 Runtime 返回 503。"""

    class RedisUnavailableLifecycle:
        async def snapshot(self):
            return RuntimeHealthSnapshot(
                database="available",
                model="available",
                workflow="available",
                rag="disabled",
                redis="unavailable",
            )

    settings = AgentRuntimeSettings(
        shared_secret=VALID_RUNTIME_SECRET,
    )
    app = create_runtime_app(
        settings,
        runtime_lifecycle=RedisUnavailableLifecycle(),
    )
    transport = ASGITransport(app=app)
    async with AsyncClient(
        transport=transport,
        base_url="http://runtime-test",
    ) as client:
        response = await client.get(
            "/internal/v1/health",
            headers={
                AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET,
            },
        )

    assert response.status_code == 200
    assert response.json()["status"] == "degraded"
    assert response.json()["dependencies"]["redis"] == "unavailable"


class FakeContextSummaryService:
    """为 Runtime 路由测试生成固定摘要候选。"""

    def __init__(self, error: Exception | None = None) -> None:
        self.error = error
        self.request: ContextSummaryCandidateRequest | None = None

    async def generate(
        self,
        request: ContextSummaryCandidateRequest,
    ) -> ContextSummaryCandidate:
        self.request = request
        if self.error is not None:
            raise self.error
        return ContextSummaryCandidate(
            summary_type=request.summary_type,
            start_position=request.start_position,
            end_position=request.end_position,
            coverage_version=request.coverage_version,
            content="摘要候选",
            source_token_count=10,
            summary_token_count=5,
        )


@pytest.mark.asyncio
async def test_runtime_context_summary_requires_internal_secret():
    """摘要候选端点必须通过与 Runtime 相同的内部鉴权。"""
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
        context_summary_service=FakeContextSummaryService(),
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
    ) as client:
        response = await client.post(
            "/internal/v1/context-summaries/candidate",
            json=context_summary_request(),
        )

    assert response.status_code == 401
    assert response.json()["detail"]["code"] == "invalid_internal_credential"


@pytest.mark.asyncio
async def test_runtime_context_summary_returns_injected_candidate():
    """合法请求应将固定边界传给摘要服务并返回候选。"""
    summary_service = FakeContextSummaryService()
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
        context_summary_service=summary_service,
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET},
    ) as client:
        response = await client.post(
            "/internal/v1/context-summaries/candidate",
            json=context_summary_request(),
        )

    assert response.status_code == 200
    assert response.json()["content"] == "摘要候选"
    assert response.json()["coverage_version"] == 123
    assert summary_service.request is not None
    assert summary_service.request.source_turns[0].position == 1


@pytest.mark.asyncio
async def test_runtime_context_summary_returns_unavailable_without_service():
    """未配置摘要模型时保持 Runtime 可启动，端点显式降级。"""
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET},
    ) as client:
        response = await client.post(
            "/internal/v1/context-summaries/candidate",
            json=context_summary_request(),
        )

    assert response.status_code == 503
    assert response.json()["detail"]["code"] == "context_summary_unavailable"


@pytest.mark.asyncio
async def test_runtime_context_summary_failure_does_not_leak_provider_error():
    """摘要失败只返回稳定错误，不暴露供应商细节或来源文本。"""
    summary_service = FakeContextSummaryService(
        ContextSummaryGenerationError("摘要模型调用失败: secret-provider-detail")
    )
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
        context_summary_service=summary_service,
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET},
    ) as client:
        response = await client.post(
            "/internal/v1/context-summaries/candidate",
            json=context_summary_request(),
        )

    assert response.status_code == 503
    assert response.json()["detail"]["code"] == "context_summary_generation_failed"
    assert "secret-provider-detail" not in response.text
    assert "解答内容" not in response.text


def learning_event_extraction_request() -> dict[str, Any]:
    """返回有界且来源明确的学习事件提取请求。"""
    return {
        "source": {
            "user_id": "11111111-1111-4111-8111-111111111111",
            "conversation_id": "22222222-2222-4222-8222-222222222222",
            "agent_run_id": "33333333-3333-4333-8333-333333333333",
            "source_type": "main",
            "source_id": "44444444-4444-4444-8444-444444444444",
        },
        "subject": "物理",
        "education_stage": "高中",
        "question": "请解释匀变速直线运动。",
        "answer": "速度随时间均匀变化的直线运动。",
    }


class FakeLearningEventExtractor:
    """为内部 Runtime 路由返回固定来源与候选。"""

    def __init__(self, error: Exception | None = None) -> None:
        self.error = error
        self.request: LearningEventExtractionRequest | None = None

    async def extract(
        self,
        request: LearningEventExtractionRequest,
    ) -> LearningEventExtractionResponse:
        self.request = request
        if self.error is not None:
            raise self.error
        return LearningEventExtractionResponse(
            source=request.source,
            candidates=(
                LearningEventCandidate(
                    knowledge_point_key="physics.kinematics.uniform_acceleration",
                    knowledge_point_label="匀变速直线运动",
                    evidence_direction="neutral",
                    evidence_strength="low",
                    confidence=0.65,
                    summary="学生询问匀变速直线运动的概念。",
                ),
            ),
        )


@pytest.mark.asyncio
async def test_runtime_learning_event_extraction_requires_internal_secret():
    """候选提取接口只能由持有 Runtime 共享密钥的 Go 服务调用。"""
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
        learning_event_extractor=FakeLearningEventExtractor(),
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
    ) as client:
        response = await client.post(
            "/internal/v1/learning-events/extract",
            json=learning_event_extraction_request(),
        )

    assert response.status_code == 401
    assert response.json()["detail"]["code"] == "invalid_internal_credential"


@pytest.mark.asyncio
async def test_runtime_learning_event_extraction_returns_candidate_and_source():
    """有效请求返回模型候选，同时来源仍与 Go 请求完全一致。"""
    extractor = FakeLearningEventExtractor()
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
        learning_event_extractor=extractor,
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET},
    ) as client:
        response = await client.post(
            "/internal/v1/learning-events/extract",
            json=learning_event_extraction_request(),
        )

    assert response.status_code == 200
    assert response.json()["source"]["agent_run_id"] == (
        "33333333-3333-4333-8333-333333333333"
    )
    assert response.json()["candidates"][0]["evidence_direction"] == "neutral"
    assert extractor.request is not None
    assert extractor.request.question == "请解释匀变速直线运动。"


@pytest.mark.asyncio
async def test_runtime_learning_event_extraction_is_unavailable_without_model():
    """缺少提取模型时 Runtime 保持启动，接口返回明确降级错误。"""
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET},
    ) as client:
        response = await client.post(
            "/internal/v1/learning-events/extract",
            json=learning_event_extraction_request(),
        )

    assert response.status_code == 503
    assert response.json()["detail"]["code"] == "learning_event_extraction_unavailable"


@pytest.mark.asyncio
async def test_runtime_learning_event_extraction_hides_provider_error():
    """模型故障返回安全错误，不泄露供应商正文或问答内容。"""
    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=VALID_RUNTIME_SECRET),
        learning_event_extractor=FakeLearningEventExtractor(
            LearningEventExtractionError("provider-secret-and-source-text")
        ),
    )
    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={AGENT_RUNTIME_TOKEN_HEADER: VALID_RUNTIME_SECRET},
    ) as client:
        response = await client.post(
            "/internal/v1/learning-events/extract",
            json=learning_event_extraction_request(),
        )

    assert response.status_code == 503
    assert response.json()["detail"]["code"] == "learning_event_extraction_failed"
    assert "provider-secret-and-source-text" not in response.text
    assert "请解释匀变速直线运动" not in response.text


def review_generation_output_contract() -> (
    AgentRuntimeReviewGenerationOutput
):
    """构造带隐藏材料的复习出题结构。"""
    return AgentRuntimeReviewGenerationOutput.model_validate(
        {
            "question": "解方程 3x - 4 = 11，并写出检验步骤。",
            "standard_answer": "隐藏标准答案与内部理由",
            "grading_rules": {
                "version": 1,
                "items": [
                    {
                        "criterion": "隐藏标准答案与内部理由",
                        "points": 2,
                    },
                ],
            },
            "difficulty": "medium",
        }
    )


def review_evaluation_output_contract() -> (
    AgentRuntimeReviewEvaluationOutput
):
    """构造带内部理由的复习评价结构。"""
    return AgentRuntimeReviewEvaluationOutput.model_validate(
        {
            "result": "passed",
            "confidence": 0.9,
            "feedback": "移项和结论都正确。",
            "reason": "隐藏标准答案与内部理由",
        }
    )


def valid_review_runtime_request(
    mode: str = "review_generate",
) -> dict[str, Any]:
    """返回合法的复习 Runtime 请求。"""
    return {
        "contract_version": "1.5",
        "request_id": f"runtime-review-{mode}",
        "run_id": (
            "11111111-1111-4111-8111-111111111111"
        ),
        "mode": mode,
        "user": {
            "id": (
                "22222222-2222-4222-8222-222222222222"
            ),
            "role": "student",
        },
        "conversation": {
            "id": (
                "33333333-3333-4333-8333-333333333333"
            ),
            "subject": "math",
            "education_stage": "high",
        },
        "anchor_message_id": None,
        "review_session_id": (
            "77777777-7777-4777-8777-777777777777"
        ),
        "review_item_id": (
            "88888888-8888-4888-8888-888888888888"
        ),
        "locale": "zh-CN",
        "deadline_at": (
            datetime.now(UTC)
            + timedelta(minutes=5)
        ).isoformat(),
    }


@pytest.mark.parametrize(
    ("mode", "public_field", "public_text"),
    [
        (
            "review_generate",
            "question",
            "解方程 3x - 4 = 11，并写出检验步骤。",
        ),
        (
            "review_evaluate",
            "feedback",
            "移项和结论都正确。",
        ),
    ],
)
@pytest.mark.asyncio
async def test_runtime_stream_returns_review_output_over_ndjson(
    mode: str,
    public_field: str,
    public_text: str,
):
    """
    复习运行的内部 NDJSON 只公开题面或反馈，
    隐藏结构随 completed 的内部 output 一起返回给 Go。
    """
    hidden = "隐藏标准答案与内部理由"

    async def review_executor(request):
        assert request.mode == mode

        if mode == "review_generate":
            output = review_generation_output_contract()
        else:
            output = review_evaluation_output_contract()

        yield public_text
        yield RuntimeStructuredCompletion(output=output)

    app = create_runtime_app(
        AgentRuntimeSettings(
            shared_secret=VALID_RUNTIME_SECRET
        ),
        stream_service=RuntimeStreamService(
            review_executor
        ),
    )

    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={
            AGENT_RUNTIME_TOKEN_HEADER: (
                VALID_RUNTIME_SECRET
            )
        },
    ) as client:
        response = await client.post(
            "/internal/v1/agent-runs/stream",
            json=valid_review_runtime_request(mode),
        )

    assert response.status_code == 200

    lines = response.text.splitlines()
    events = [json.loads(line) for line in lines]

    for event in events:
        validate_agent_runtime_event_for_mode(
            event,
            mode,
        )

    assert [
        event["type"] for event in events
    ] == [
        "progress",
        "progress",
        "delta",
        "completed",
    ]

    assert events[2]["content"] == public_text
    assert (
        events[-1]["output"][public_field]
        == public_text
    )

    # 隐藏材料只允许出现在 completed 行里。
    for line, event in zip(lines, events):
        if event["type"] == "completed":
            continue

        assert hidden not in line


@pytest.mark.parametrize(
    ("review_status", "expected_overall_status"),
    [
        ("available", "ok"),
        ("unavailable", "degraded"),
    ],
)
@pytest.mark.asyncio
async def test_runtime_health_reports_review_availability(
    review_status: str,
    expected_overall_status: str,
):
    """
    健康检查如实报告复习模式是否可用。

    复习不可用不影响主线可用性，因此仍是 200，
    只在正文里标记 degraded；探测过程不调用收费模型。
    """

    class ReviewLifecycle:
        async def snapshot(self):
            return RuntimeHealthSnapshot(
                database="available",
                model="available",
                workflow="available",
                rag="disabled",
                review=review_status,
            )

        async def close(self):
            return None

    app = create_runtime_app(
        AgentRuntimeSettings(
            shared_secret=VALID_RUNTIME_SECRET
        ),
        runtime_lifecycle=ReviewLifecycle(),
    )

    async with AsyncClient(
        transport=ASGITransport(app=app),
        base_url="http://runtime-test",
        headers={
            AGENT_RUNTIME_TOKEN_HEADER: (
                VALID_RUNTIME_SECRET
            )
        },
    ) as client:
        response = await client.get(
            "/internal/v1/health"
        )

    assert response.status_code == 200
    assert (
        response.json()["status"]
        == expected_overall_status
    )
    assert (
        response.json()["dependencies"]["review"]
        == review_status
    )
