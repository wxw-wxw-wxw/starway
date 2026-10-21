"""
Runtime PostgreSQL 只读配置测试。
"""

import pytest
from pydantic import ValidationError

from core.runtime_config import (
    AGENT_RUNTIME_DATABASE_COMMAND_TIMEOUT_ENV,
    AGENT_RUNTIME_DATABASE_MAX_POOL_SIZE_ENV,
    AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE_ENV,
    AGENT_RUNTIME_DATABASE_URL_ENV,
    AgentRuntimeDatabaseSettings,
    RuntimeDatabaseSettings,
)


VALID_DATABASE_URL = (
    "postgresql://runtime_reader:secret@localhost:5432/starway"
)


def test_runtime_database_settings_load_from_environment():
    """
    应读取独立的 PostgreSQL 环境变量和连接池边界。
    """
    settings = AgentRuntimeDatabaseSettings.from_environment(
        {
            AGENT_RUNTIME_DATABASE_URL_ENV: VALID_DATABASE_URL,
            AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE_ENV: "2",
            AGENT_RUNTIME_DATABASE_MAX_POOL_SIZE_ENV: "8",
            AGENT_RUNTIME_DATABASE_COMMAND_TIMEOUT_ENV: "3.5",
        }
    )

    assert settings.database_url.get_secret_value() == VALID_DATABASE_URL
    assert settings.min_pool_size == 2
    assert settings.max_pool_size == 8
    assert settings.command_timeout_seconds == 3.5
    assert "secret" not in repr(settings)
    assert RuntimeDatabaseSettings is AgentRuntimeDatabaseSettings


def test_runtime_database_settings_use_safe_defaults():
    """
    只提供 DSN 时应使用有界连接池和查询超时默认值。
    """
    settings = AgentRuntimeDatabaseSettings(
        database_url=VALID_DATABASE_URL
    )

    assert settings.min_pool_size == 1
    assert settings.max_pool_size == 5
    assert settings.command_timeout_seconds == 5.0


@pytest.mark.parametrize(
    "environment",
    [
        {},
        {AGENT_RUNTIME_DATABASE_URL_ENV: "mysql://legacy"},
        {AGENT_RUNTIME_DATABASE_URL_ENV: "   "},
        {
            AGENT_RUNTIME_DATABASE_URL_ENV: VALID_DATABASE_URL,
            AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE_ENV: "0",
        },
        {
            AGENT_RUNTIME_DATABASE_URL_ENV: VALID_DATABASE_URL,
            AGENT_RUNTIME_DATABASE_MAX_POOL_SIZE_ENV: "51",
        },
        {
            AGENT_RUNTIME_DATABASE_URL_ENV: VALID_DATABASE_URL,
            AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE_ENV: "8",
            AGENT_RUNTIME_DATABASE_MAX_POOL_SIZE_ENV: "2",
        },
        {
            AGENT_RUNTIME_DATABASE_URL_ENV: VALID_DATABASE_URL,
            AGENT_RUNTIME_DATABASE_COMMAND_TIMEOUT_ENV: "0",
        },
    ],
)
def test_runtime_database_settings_reject_invalid_environment(environment):
    """
    缺少 DSN、旧 MySQL DSN、池范围和超时错误都必须在配置阶段失败。
    """
    with pytest.raises(ValidationError):
        AgentRuntimeDatabaseSettings.from_environment(environment)


def test_runtime_database_settings_is_immutable():
    """
    配置冻结后不能在运行中被悄悄改写。
    """
    settings = AgentRuntimeDatabaseSettings(
        database_url=VALID_DATABASE_URL
    )

    with pytest.raises(ValidationError):
        settings.max_pool_size = 10
