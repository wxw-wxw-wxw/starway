"""
Runtime PostgreSQL 只读上下文仓储测试。

测试使用可控的异步池替身，不连接真实数据库；SQL 文本仍会被记录，
用来保证查询走的是 Runtime 专用只读路径。
"""

import asyncio  # 模拟 Redis 慢响应并验证读取超时回退。
import json  # 构造与 Go 兼容的 Redis 测试信封。
from datetime import UTC, datetime
from typing import Any
from uuid import UUID  # 断言复习锚点查询使用的授权参数。

import pytest

from contracts.agent_runtime import AgentRuntimeRequest
from services.runtime_context_repository import (
    RuntimeContextError,
    RuntimeContextRepository,
    _runtime_context_cache_key,
)


NOW = datetime(2026, 9, 10, 4, 0, tzinfo=UTC)


class FakeRuntimePool:
    """根据查询类型返回预设记录的异步连接池替身。"""

    def __init__(
        self,
        *,
        current: dict[str, Any] | None,
        history: list[dict[str, Any]],
        side_history: list[dict[str, Any]] | None = None,
        profile: dict[str, Any] | None = None,
        pin: dict[str, Any] | None = None,
        overview: dict[str, Any] | None = None,
        review_anchor: dict[str, Any] | None = None,
    ):
        self.current = current
        self.history = history
        self.side_history = side_history or []
        self.profile = profile
        self.pin = pin
        self.overview = overview
        self.review_anchor = review_anchor
        self.queries: list[tuple[str, tuple[Any, ...]]] = []
        self.closed = False

    async def fetchrow(self, query: str, *args: Any) -> dict[str, Any] | None:
        self.queries.append((query, args))
        if "FROM agent_runs AS run" in query:
            return self.current
        if "FROM user_learning_profiles AS profile" in query:
            return self.profile
        if "FROM conversation_pins AS pin" in query:
            return self.pin
        if "FROM context_summaries AS summary" in query:
            return self.overview
        if "FROM review_items AS item" in query:
            return self.review_anchor
        return None

    async def fetch(self, query: str, *args: Any) -> list[dict[str, Any]]:
        self.queries.append((query, args))
        if "side_interactions AS interaction" in query:
            return self.side_history
        return self.history

    async def close(self) -> None:
        self.closed = True


class FakeRedis:
    """记录只读 GET 并允许测试命中、未命中和连接故障。"""

    def __init__(self, values: dict[str, bytes] | None = None):
        self.values = values or {}
        self.keys: list[str] = []
        self.error: Exception | None = None
        self.delay_seconds = 0.0

    async def get(self, key: str) -> bytes | None:
        self.keys.append(key)
        if self.delay_seconds > 0:
            await asyncio.sleep(self.delay_seconds)
        if self.error is not None:
            raise self.error
        return self.values.get(key)


def cache_envelope(
    *,
    kind: str,
    user_id: str,
    data_version: int,
    data: dict[str, Any],
    conversation_id: str = "",
    side_thread_id: str = "",
    pin_id: str = "",
    boundary: int = 0,
    limit: int = 0,
    schema_version: int = 2,
) -> bytes:
    """生成与 Go JSON 信封相同的最小测试值。"""
    if kind == "profile":
        resource_type = "user"
        resource_id = user_id
    elif kind.startswith("side:"):
        resource_type = "side"
        resource_id = side_thread_id
    else:
        resource_type = "main"
        resource_id = conversation_id
    envelope: dict[str, Any] = {
        "schema_version": schema_version,
        "data_version": data_version,
        "user_id": user_id,
        "resource_type": resource_type,
        "resource_id": resource_id,
        "cached_at": NOW.isoformat(),
        "data": data,
    }
    for name, value in (
        ("conversation_id", conversation_id),
        ("side_thread_id", side_thread_id),
        ("pin_id", pin_id),
    ):
        if value:
            envelope[name] = value
    if boundary:
        envelope["boundary"] = boundary
    if limit:
        envelope["limit"] = limit
    return json.dumps(envelope).encode("utf-8")


def build_request(mode: str = "main") -> AgentRuntimeRequest:
    is_side = mode == "side"
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": f"runtime-{mode}-request",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": mode,
            "user": {
                "id": "22222222-2222-4222-8222-222222222222",
                "role": "student",
            },
            "conversation": {
                "id": "33333333-3333-4333-8333-333333333333",
                "subject": "physics",
                "education_stage": "high",
            },
            "message": {
                "id": (
                    "55555555-5555-4555-8555-555555555555"
                    if is_side
                    else "44444444-4444-4444-8444-444444444444"
                ),
                "sequence_number": 11,
                "content": "这个公式中的负号从哪里来？" if is_side else "请解释动量守恒定律。",
            },
            "context_policy": {
                "before_sequence": 10 if is_side else 11,
                "history_turn_limit": 3 if is_side else 10,
                "memory_enabled": False,
            },
            "anchor_message_id": (
                "66666666-6666-4666-8666-666666666666" if is_side else None
            ),
            "side_thread_id": (
                "77777777-7777-4777-8777-777777777777" if is_side else None
            ),
            "locale": "zh-CN",
            "deadline_at": "2026-09-10T05:00:00+00:00",
        }
    )


def main_current_row() -> dict[str, Any]:
    return {
        "run_id": "11111111-1111-4111-8111-111111111111",
        "run_conversation_id": "33333333-3333-4333-8333-333333333333",
        "run_user_message_id": "44444444-4444-4444-8444-444444444444",
        "run_mode": "main",
        "run_status": "running",
        "conversation_version": 12,
        "user_message_id": "44444444-4444-4444-8444-444444444444",
        "user_sequence_number": 11,
        "message_content": "请解释动量守恒定律。",
        "user_message_role": "user",
        "user_message_status": "completed",
    }


def history_row(sequence: int, suffix: str) -> dict[str, Any]:
    return {
        "user_message_id": f"88888888-8888-4888-8888-88888888888{suffix}",
        "user_sequence_number": sequence,
        "user_role": "user",
        "user_content": f"问题 {suffix}",
        "user_status": "completed",
        "user_created_at": NOW,
        "assistant_message_id": f"99999999-9999-4999-8999-99999999999{suffix}",
        "assistant_sequence_number": sequence + 1,
        "assistant_role": "assistant",
        "assistant_content": f"回答 {suffix}",
        "assistant_status": "completed",
        "assistant_created_at": NOW,
    }


def side_current_row() -> dict[str, Any]:
    return {
        "run_id": "11111111-1111-4111-8111-111111111111",
        "run_conversation_id": "33333333-3333-4333-8333-333333333333",
        "side_interaction_id": "55555555-5555-4555-8555-555555555555",
        "run_mode": "side",
        "run_status": "running",
        "conversation_version": 12,
        "interaction_id": "55555555-5555-4555-8555-555555555555",
        "side_thread_id": "77777777-7777-4777-8777-777777777777",
        "turn_number": 4,
        "question_content": "这个公式中的负号从哪里来？",
        "answer_content": "",
        "thread_id": "77777777-7777-4777-8777-777777777777",
        "thread_conversation_id": "33333333-3333-4333-8333-333333333333",
        "thread_version": 7,
        "anchor_message_id": "66666666-6666-4666-8666-666666666666",
        "summary_content": "前面讨论了动量方向。",
        "anchor_id": "66666666-6666-4666-8666-666666666666",
        "anchor_sequence_number": 10,
        "anchor_role": "assistant",
        "anchor_content": "主回答锚点",
        "anchor_status": "completed",
        "anchor_created_at": NOW,
    }


@pytest.mark.asyncio
async def test_runtime_context_repository_loads_main_history_in_time_order():
    """主线历史应按数据库倒序截取后恢复为时间正序。"""
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[history_row(9, "2"), history_row(7, "1")],
    )
    context = await RuntimeContextRepository(pool).load(build_request())

    assert context.main is not None
    assert [item.user_message.sequence_number for item in context.main.history] == [7, 9]
    assert len(pool.queries) == 5
    assert all("INSERT" not in query.upper() and "UPDATE" not in query.upper() for query, _ in pool.queries)


@pytest.mark.asyncio
async def test_runtime_context_repository_rejects_missing_or_mismatched_main_run():
    """删除会话、越权用户和错误 run/message 组合都不能加载上下文。"""
    pool = FakeRuntimePool(current=None, history=[])
    with pytest.raises(RuntimeContextError):
        await RuntimeContextRepository(pool).load(build_request())

    mismatched = main_current_row()
    mismatched["message_content"] = "另一条问题"
    pool.current = mismatched
    with pytest.raises(RuntimeContextError):
        await RuntimeContextRepository(pool).load(build_request())


@pytest.mark.asyncio
async def test_runtime_context_repository_loads_side_boundaries_and_filters_failed_history():
    """旁路必须校验锚点归属，并只返回成功回答的有界历史。"""
    pool = FakeRuntimePool(
        current=side_current_row(),
        history=[history_row(9, "2"), history_row(7, "1")],
        side_history=[
            {"turn_number": 3, "question_content": "问题 3", "answer_content": "回答 3"},
            {"turn_number": 2, "question_content": "失败问题", "answer_content": ""},
        ],
    )
    context = await RuntimeContextRepository(pool).load(build_request("side"))

    assert context.side is not None
    assert context.side.anchor_message.sequence_number == 10
    assert context.side.summary_content == "前面讨论了动量方向。"
    assert [item.user_message.sequence_number for item in context.side.main_history] == [7, 9]
    assert [item.turn_number for item in context.side.side_history] == [3]

    invalid_anchor = side_current_row()
    invalid_anchor["anchor_role"] = "user"
    pool.current = invalid_anchor
    with pytest.raises(RuntimeContextError):
        await RuntimeContextRepository(pool).load(build_request("side"))

@pytest.mark.asyncio
async def test_runtime_context_repository_side_main_history_uses_distinct_aliases():
    """旁路主历史查询必须为两类消息的同名字段设置不同别名。"""
    pool = FakeRuntimePool(
        current=side_current_row(),
        history=[],
        side_history=[],
    )

    await RuntimeContextRepository(pool).load(
        build_request("side")
    )

    main_history_query = next(
        query
        for query, _ in pool.queries
        if "assistant_message.sequence_number < $3" in query
    )

    expected_columns = (
        "user_message.id AS user_message_id",
        "user_message.sequence_number AS user_sequence_number",
        "user_message.role AS user_role",
        "user_message.content AS user_content",
        "user_message.status AS user_status",
        "user_message.created_at AS user_created_at",
        "assistant_message.id AS assistant_message_id",
        "assistant_message.sequence_number AS assistant_sequence_number",
        "assistant_message.role AS assistant_role",
        "assistant_message.content AS assistant_content",
        "assistant_message.status AS assistant_status",
        "assistant_message.created_at AS assistant_created_at",
    )

    for expected_column in expected_columns:
        assert expected_column in main_history_query


def test_runtime_context_cache_keys_match_go_scope_and_boundary_format():
    """Python 构造的 Redis 键必须与 Go 的 v2 版本、作用域和边界格式一致。"""
    assert _runtime_context_cache_key(
        kind="main:recent",
        user_id="user-a",
        conversation_id="conversation-a",
        data_version=18,
        boundary=20,
        limit=5,
    ) == (
        "starway:g7:context:v2:main:recent:user-a:conversation-a:"
        "before:20:limit:5:v:18"
    )
    assert _runtime_context_cache_key(
        kind="side:overview",
        user_id="user-a",
        conversation_id="conversation-a",
        side_thread_id="side-a",
        data_version=3,
    ) == ("starway:g7:context:v2:side:overview:user-a:conversation-a:side-a:v:3")
    assert _runtime_context_cache_key(
        kind="side:recent",
        user_id="user-a",
        conversation_id="conversation-a",
        side_thread_id="side-a",
        data_version=4,
        boundary=5,
        limit=3,
    ) == (
        "starway:g7:context:v2:side:recent:user-a:conversation-a:side-a:"
        "before:5:limit:3:v:4"
    )


@pytest.mark.asyncio
async def test_runtime_context_repository_uses_versioned_main_cache_components():
    """主线可从版本一致的画像、Pin、总览和近期历史缓存恢复完整 DTO。"""
    user_id = "22222222-2222-4222-8222-222222222222"
    conversation_id = "33333333-3333-4333-8333-333333333333"
    pin_id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
    profile = {
        "user_id": user_id,
        "education_stage": "high",
        "grade_level": "高二",
        "primary_subject": "physics",
        "learning_goal": None,
        "detail_level": "standard",
        "guidance_mode": "hint_first",
        "prefer_examples": True,
        "prefer_formulas": True,
        "prefer_visuals": False,
        "proactive_correction": False,
        "review_reminders": False,
        "personalization_enabled": True,
        "version": 2,
    }
    pin = {
        "id": pin_id,
        "conversation_id": conversation_id,
        "message_id": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
        "message_version": 3,
        "message_content": "固定保留的完整主回答。",
        "version": 4,
        "message_sequence_number": 8,
    }
    overview = {
        "summary_type": "overview",
        "start_position": 1,
        "end_position": 9,
        "content": "本会话正在讨论动量守恒。",
        "coverage_version": 2,
        "version": 5,
    }
    recent = {
        "history": [
            {
                "user_message": {
                    "id": "88888888-8888-4888-8888-888888888882",
                    "sequence_number": 9,
                    "role": "user",
                    "content": "问题 2",
                    "status": "completed",
                    "created_at": NOW.isoformat(),
                },
                "assistant_message": {
                    "id": "99999999-9999-4999-8999-999999999992",
                    "sequence_number": 10,
                    "role": "assistant",
                    "content": "回答 2",
                    "status": "completed",
                    "created_at": NOW.isoformat(),
                },
            }
        ]
    }
    values = {
        _runtime_context_cache_key(
            kind="profile",
            user_id=user_id,
            data_version=2,
        ): cache_envelope(
            kind="profile",
            user_id=user_id,
            data_version=2,
            data=profile,
        ),
        _runtime_context_cache_key(
            kind="pin",
            user_id=user_id,
            conversation_id=conversation_id,
            pin_id=pin_id,
            data_version=4,
        ): cache_envelope(
            kind="pin",
            user_id=user_id,
            conversation_id=conversation_id,
            pin_id=pin_id,
            data_version=4,
            data=pin,
        ),
        _runtime_context_cache_key(
            kind="main:overview",
            user_id=user_id,
            conversation_id=conversation_id,
            data_version=5,
        ): cache_envelope(
            kind="main:overview",
            user_id=user_id,
            conversation_id=conversation_id,
            data_version=5,
            data=overview,
        ),
        _runtime_context_cache_key(
            kind="main:recent",
            user_id=user_id,
            conversation_id=conversation_id,
            data_version=12,
            boundary=11,
            limit=10,
        ): cache_envelope(
            kind="main:recent",
            user_id=user_id,
            conversation_id=conversation_id,
            data_version=12,
            boundary=11,
            limit=10,
            data=recent,
        ),
    }
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[],
        profile=profile,
        pin={
            **pin,
            "message_content": "Pin SQL fallback",
        },
        overview=overview,
    )
    redis = FakeRedis(values)

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,  # type: ignore[arg-type]
    ).load(build_request())

    assert context.main is not None
    assert context.main.profile is not None
    assert context.main.profile.grade_level == "高二"
    assert context.main.pin is not None
    assert context.main.pin.message_content == "固定保留的完整主回答。"
    assert context.main.pin.message_sequence_number == 8
    assert context.main.overview is not None
    assert context.main.overview.content == "本会话正在讨论动量守恒。"
    assert context.main.history[0].assistant_message.content == "回答 2"
    assert context.main.retrieval_candidates.items == ()
    assert not any("FROM agent_runs AS run" in query for query, _ in pool.queries[1:])
    assert len(redis.keys) == 4


@pytest.mark.asyncio
async def test_runtime_context_repository_falls_back_to_scoped_postgres_components():
    """缓存未命中时从 PostgreSQL 返回 Pin、画像、摘要和有界历史。"""
    profile = {
        "user_id": "22222222-2222-4222-8222-222222222222",
        "education_stage": "high",
        "grade_level": "高二",
        "primary_subject": "physics",
        "learning_goal": "理解力学概念",
        "detail_level": "detailed",
        "guidance_mode": "hint_first",
        "prefer_examples": True,
        "prefer_formulas": True,
        "prefer_visuals": False,
        "proactive_correction": True,
        "review_reminders": True,
        "personalization_enabled": True,
        "version": 2,
    }
    pin = {
        "id": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
        "conversation_id": "33333333-3333-4333-8333-333333333333",
        "message_id": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
        "message_version": 3,
        "message_content": "数据库返回的完整 Pin。",
        "version": 4,
        "message_sequence_number": 8,
    }
    overview = {
        "summary_type": "overview",
        "start_position": 1,
        "end_position": 9,
        "content": "数据库返回的总览。",
        "coverage_version": 2,
        "version": 5,
    }
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[history_row(9, "2")],
        profile=profile,
        pin=pin,
        overview=overview,
    )
    redis = FakeRedis()

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,  # type: ignore[arg-type]
    ).load(build_request())

    assert context.main is not None
    assert context.main.profile is not None
    assert context.main.profile.learning_goal == "理解力学概念"
    assert context.main.pin is not None
    assert context.main.pin.message_content == "数据库返回的完整 Pin。"
    assert context.main.pin.message_sequence_number == 8
    assert context.main.overview is not None
    assert context.main.overview.content == "数据库返回的总览。"
    assert context.main.history[0].assistant_message.content == "回答 2"
    profile_query = next(
        (query, args)
        for query, args in pool.queries
        if "FROM user_learning_profiles AS profile" in query
    )
    pin_queries = [
        (query, args)
        for query, args in pool.queries
        if "FROM conversation_pins AS pin" in query
    ]
    summary_queries = [
        (query, args)
        for query, args in pool.queries
        if "FROM context_summaries AS summary" in query
    ]
    history_query = next(
        (query, args)
        for query, args in pool.queries
        if "user_message.sequence_number < $3" in query
    )
    assert "profile.user_id = $1" in profile_query[0]
    assert "pin.conversation_id = $1" in pin_queries[0][0]
    assert "message.sequence_number <= $3" in pin_queries[0][0]
    assert pin_queries[0][1][-1] == 11
    assert "conversation.user_id = $2" in summary_queries[0][0]
    assert "summary.end_position < $3" in summary_queries[0][0]
    assert summary_queries[0][1][-1] == 11
    assert tuple(str(value) for value in history_query[1][:2]) == (
        "33333333-3333-4333-8333-333333333333",
        "22222222-2222-4222-8222-222222222222",
    )
    assert history_query[1][2:] == (11, 10)


@pytest.mark.asyncio
async def test_runtime_context_repository_does_not_read_disabled_profile_cache():
    """用户关闭个性化后不读取画像缓存，也不把画像放入上下文。"""
    user_id = "22222222-2222-4222-8222-222222222222"
    profile_key = _runtime_context_cache_key(
        kind="profile",
        user_id=user_id,
        data_version=2,
    )
    redis = FakeRedis(
        {
            profile_key: cache_envelope(
                kind="profile",
                user_id=user_id,
                data_version=2,
                data={
                    "user_id": user_id,
                    "detail_level": "standard",
                    "guidance_mode": "hint_first",
                    "prefer_examples": False,
                    "prefer_formulas": False,
                    "prefer_visuals": False,
                    "proactive_correction": False,
                    "review_reminders": False,
                    "personalization_enabled": True,
                    "version": 2,
                },
            )
        }
    )
    disabled_profile = {
        "version": 2,
        "personalization_enabled": False,
    }
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[],
        profile=disabled_profile,
    )

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,  # type: ignore[arg-type]
    ).load(build_request())

    assert context.main is not None
    assert context.main.profile is None
    assert context.main.personalization_enabled is False
    assert profile_key not in redis.keys


@pytest.mark.asyncio
async def test_runtime_context_repository_ignores_stale_cache_and_falls_back_to_postgres():
    """缓存信封版本落后或用户作用域不匹配时不得覆盖 PostgreSQL 真相。"""
    user_id = "22222222-2222-4222-8222-222222222222"
    conversation_id = "33333333-3333-4333-8333-333333333333"
    key = _runtime_context_cache_key(
        kind="main:recent",
        user_id=user_id,
        conversation_id=conversation_id,
        data_version=12,
        boundary=11,
        limit=10,
    )
    redis = FakeRedis(
        {
            key: cache_envelope(
                kind="main:recent",
                user_id="aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
                conversation_id=conversation_id,
                data_version=11,
                boundary=11,
                limit=10,
                data={"history": []},
            )
        }
    )
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[history_row(9, "2")],
    )

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,  # type: ignore[arg-type]
    ).load(build_request())

    assert context.main is not None
    assert [item.user_message.sequence_number for item in context.main.history] == [9]
    history_queries = [query for query, _ in pool.queries if "FROM agent_runs AS run" in query]
    assert len(history_queries) == 2


@pytest.mark.asyncio
async def test_runtime_context_repository_falls_back_when_redis_is_unavailable():
    """Redis 读取异常不会中断回答，受限 PostgreSQL 查询继续返回历史。"""
    redis = FakeRedis()
    redis.error = OSError("redis offline")
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[history_row(9, "2")],
    )

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,  # type: ignore[arg-type]
    ).load(build_request())

    assert context.main is not None
    assert context.main.history[0].user_message.sequence_number == 9
    assert redis.keys
    assert any("FROM agent_runs AS run" in query for query, _ in pool.queries)


@pytest.mark.asyncio
async def test_runtime_context_repository_falls_back_when_redis_read_times_out():
    """Redis 超过读取时限时不阻塞上下文加载，改由 PostgreSQL 提供历史。"""
    redis = FakeRedis()
    redis.delay_seconds = 0.05
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[history_row(9, "2")],
    )

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,  # type: ignore[arg-type]
        redis_read_timeout_seconds=0.01,
    ).load(build_request())

    assert context.main is not None
    assert context.main.history[0].user_message.sequence_number == 9
    assert any("FROM agent_runs AS run" in query for query, _ in pool.queries)


@pytest.mark.asyncio
async def test_runtime_context_repository_uses_side_cache_boundaries_from_go():
    """旁路近期键采用 Go 的 anchor+1 边界，并分别缓存线程和主线历史。"""
    user_id = "22222222-2222-4222-8222-222222222222"
    conversation_id = "33333333-3333-4333-8333-333333333333"
    side_thread_id = "77777777-7777-4777-8777-777777777777"
    main_history = {
        "history": [
            {
                "user_message": {
                    "id": "88888888-8888-4888-8888-888888888881",
                    "sequence_number": 9,
                    "role": "user",
                    "content": "主线问题",
                    "status": "completed",
                    "created_at": NOW.isoformat(),
                },
                "assistant_message": {
                    "id": "99999999-9999-4999-8999-999999999991",
                    "sequence_number": 10,
                    "role": "assistant",
                    "content": "主线回答",
                    "status": "completed",
                    "created_at": NOW.isoformat(),
                },
            }
        ]
    }
    side_history = {
        "history": [
            {
                "turn_number": 3,
                "question_content": "前一旁路问题",
                "answer_content": "前一旁路回答",
            }
        ]
    }
    main_key = _runtime_context_cache_key(
        kind="main:recent",
        user_id=user_id,
        conversation_id=conversation_id,
        data_version=12,
        boundary=11,
        limit=3,
    )
    side_key = _runtime_context_cache_key(
        kind="side:recent",
        user_id=user_id,
        conversation_id=conversation_id,
        side_thread_id=side_thread_id,
        data_version=7,
        boundary=4,
        limit=5,
    )
    redis = FakeRedis(
        {
            main_key: cache_envelope(
                kind="main:recent",
                user_id=user_id,
                conversation_id=conversation_id,
                data_version=12,
                boundary=11,
                limit=3,
                data=main_history,
            ),
            side_key: cache_envelope(
                kind="side:recent",
                user_id=user_id,
                conversation_id=conversation_id,
                side_thread_id=side_thread_id,
                data_version=7,
                boundary=4,
                limit=5,
                data=side_history,
            ),
        }
    )
    pool = FakeRuntimePool(
        current=side_current_row(),
        history=[],
        side_history=[],
    )

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,  # type: ignore[arg-type]
    ).load(build_request("side"))

    assert context.side is not None
    assert context.side.main_history[0].assistant_message.content == "主线回答"
    assert context.side.side_history[0].answer_content == "前一旁路回答"
    assert redis.keys == [main_key, side_key]
    assert not any(
        "assistant_message.sequence_number < $3" in query
        or "interaction.turn_number < $3" in query
        for query, _ in pool.queries
    )


@pytest.mark.asyncio
async def test_runtime_context_repository_side_main_cache_and_database_agree_on_projection():
    """旁路快照的 main:recent 命中与 PostgreSQL 回退必须得到相同的视觉投影。

    Go 侧旁路回答完成后会把带视觉投影的主线历史写进 main:recent。这里用与旁路
    锚点相同的 conversation_version（12）与 anchor+1 边界（11）预置 v2 信封，
    验证 _load_side 命中缓存时能读出投影，并且与关掉 Redis 的 PG 回退逐字段一致。
    """
    user_id = "22222222-2222-4222-8222-222222222222"
    conversation_id = "33333333-3333-4333-8333-333333333333"
    side_thread_id = "77777777-7777-4777-8777-777777777777"
    projection = "视觉状态：sufficient\n题目：求角 A 的度数"
    row = vision_history_row(9, "2", status="sufficient", projection=projection)
    side_history = [
        {
            "turn_number": 3,
            "question_content": "前一旁路问题",
            "answer_content": "前一旁路回答",
        }
    ]
    main_key = _runtime_context_cache_key(
        kind="main:recent",
        user_id=user_id,
        conversation_id=conversation_id,
        data_version=12,
        boundary=11,
        limit=3,
    )
    side_key = _runtime_context_cache_key(
        kind="side:recent",
        user_id=user_id,
        conversation_id=conversation_id,
        side_thread_id=side_thread_id,
        data_version=7,
        boundary=4,
        limit=5,
    )
    redis = FakeRedis(
        {
            main_key: cache_envelope(
                kind="main:recent",
                user_id=user_id,
                conversation_id=conversation_id,
                data_version=12,
                boundary=11,
                limit=3,
                data={
                    "history": [
                        cached_turn_payload(
                            row,
                            vision_context={
                                "status": "sufficient",
                                "compact_projection": projection,
                            },
                        )
                    ]
                },
            ),
            side_key: cache_envelope(
                kind="side:recent",
                user_id=user_id,
                conversation_id=conversation_id,
                side_thread_id=side_thread_id,
                data_version=7,
                boundary=4,
                limit=5,
                data={"history": side_history},
            ),
        }
    )
    cached_pool = FakeRuntimePool(
        current=side_current_row(),
        history=[
            vision_history_row(
                9,
                "2",
                status="sufficient",
                projection="数据库投影不应被读取",
            )
        ],
        side_history=[],
    )
    fallback_pool = FakeRuntimePool(
        current=side_current_row(),
        history=[row],
        side_history=[dict(turn) for turn in side_history],
    )

    cached = await RuntimeContextRepository(
        cached_pool,
        redis_client=redis,  # type: ignore[arg-type]
    ).load(build_request("side"))
    fallback = await RuntimeContextRepository(fallback_pool).load(build_request("side"))

    assert cached.side is not None and fallback.side is not None

    # 命中缓存时必须读到 Go 写入的精简投影，而不是库里的占位值。
    assert cached.side.main_history[0].vision_context is not None
    assert cached.side.main_history[0].vision_context.status == "sufficient"
    assert (
        cached.side.main_history[0].vision_context.compact_projection == projection
    )

    # 与关掉 Redis 的 PostgreSQL 回退完全一致，两条路径可互换。
    assert cached.side.main_history == fallback.side.main_history

    # 命中缓存时不得再回 PostgreSQL 查主线历史。
    assert not any(
        "assistant_message.sequence_number < $3" in query
        or "interaction.turn_number < $3" in query
        for query, _ in cached_pool.queries
    )


@pytest.mark.asyncio
async def test_runtime_context_repository_rejects_side_ownership_mismatch():
    """线程、锚点或 interaction 编号不属于请求用户时必须拒绝。"""
    pool = FakeRuntimePool(current=side_current_row(), history=[])
    current = side_current_row()
    current["side_thread_id"] = "88888888-8888-4888-8888-888888888888"
    pool.current = current
    with pytest.raises(RuntimeContextError):
        await RuntimeContextRepository(pool).load(build_request("side"))


@pytest.mark.asyncio
async def test_runtime_context_repository_loads_review_anchor_for_review_side_thread():
    """复习会话的追问按公开反馈锚点读取白名单摘录。"""
    current = side_current_row()
    current["conversation_type"] = "review"
    pool = FakeRuntimePool(
        current=current,
        history=[],
        side_history=[],
        review_anchor={
            "ordinal": 2,
            "question_content": "解方程 3x - 4 = 11。",
            "student_answer": "x = 5",
            "public_feedback": "结果正确，注意写出移项依据。",
        },
    )

    context = await RuntimeContextRepository(pool).load(build_request("side"))

    assert context.side is not None
    excerpt = context.side.review_anchor
    assert excerpt is not None
    assert excerpt.ordinal == 2
    assert excerpt.question_content == "解方程 3x - 4 = 11。"
    assert excerpt.student_answer == "x = 5"
    assert excerpt.public_feedback == "结果正确，注意写出移项依据。"
    assert set(excerpt.model_dump()) == {
        "ordinal",
        "question_content",
        "student_answer",
        "public_feedback",
    }

    anchor_queries = [
        (query, args)
        for query, args in pool.queries
        if "FROM review_items AS item" in query
    ]
    assert len(anchor_queries) == 1
    anchor_query, anchor_args = anchor_queries[0]
    assert anchor_args == (
        UUID("22222222-2222-4222-8222-222222222222"),
        UUID(current["thread_conversation_id"]),
        UUID(current["anchor_message_id"]),
    )
    for hidden in (
        "standard_answer",
        "grading_rules",
        "evaluation_reason",
        "question_snapshot",
    ):
        assert hidden not in anchor_query


@pytest.mark.asyncio
async def test_runtime_context_repository_fails_closed_without_review_anchor():
    """复习会话读不出公开锚点时必须整体失败，普通会话不受影响。"""
    current = side_current_row()
    current["conversation_type"] = "review"
    pool = FakeRuntimePool(current=current, history=[], side_history=[])

    with pytest.raises(RuntimeContextError):
        await RuntimeContextRepository(pool).load(build_request("side"))

    assert any("FROM review_items AS item" in query for query, _ in pool.queries)

    # 普通主会话的追问没有复习锚点，也不会去读复习表。
    plain = FakeRuntimePool(current=side_current_row(), history=[], side_history=[])

    context = await RuntimeContextRepository(plain).load(build_request("side"))

    assert context.side is not None
    assert context.side.review_anchor is None
    assert not any(
        "FROM review_items AS item" in query for query, _ in plain.queries
    )


def vision_history_row(
    sequence: int,
    suffix: str,
    *,
    status: str | None,
    projection: str | None,
) -> dict[str, Any]:
    """在普通历史行上附加 LEFT JOIN 得到的视觉分析两列。"""
    row = history_row(sequence, suffix)
    row["vision_status"] = status
    row["vision_compact_projection"] = projection
    return row


def cached_turn_payload(
    row: dict[str, Any],
    *,
    vision_context: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """把一行历史转换为 Go 写入 Redis 的单轮缓存 JSON。"""
    turn: dict[str, Any] = {
        "user_message": {
            "id": row["user_message_id"],
            "sequence_number": row["user_sequence_number"],
            "role": row["user_role"],
            "content": row["user_content"],
            "status": row["user_status"],
            "created_at": NOW.isoformat(),
        },
        "assistant_message": {
            "id": row["assistant_message_id"],
            "sequence_number": row["assistant_sequence_number"],
            "role": row["assistant_role"],
            "content": row["assistant_content"],
            "status": row["assistant_status"],
            "created_at": NOW.isoformat(),
        },
    }
    if vision_context is not None:
        turn["vision_context"] = vision_context
    return turn


def main_recent_cache(
    recent: dict[str, Any],
    *,
    schema_version: int = 2,
) -> dict[str, bytes]:
    """构造主线近期历史的缓存信封，可指定错误的 schema_version。"""
    user_id = "22222222-2222-4222-8222-222222222222"
    conversation_id = "33333333-3333-4333-8333-333333333333"
    return {
        _runtime_context_cache_key(
            kind="main:recent",
            user_id=user_id,
            conversation_id=conversation_id,
            data_version=12,
            boundary=11,
            limit=10,
        ): cache_envelope(
            kind="main:recent",
            user_id=user_id,
            conversation_id=conversation_id,
            data_version=12,
            boundary=11,
            limit=10,
            data=recent,
            schema_version=schema_version,
        )
    }


@pytest.mark.asyncio
async def test_runtime_context_repository_reads_projection_by_run_and_message():
    """PostgreSQL 回退只能按运行与用户消息的双重关系装配视觉投影。"""
    projection = "视觉状态：sufficient\n题目：求角 A 的度数"
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[
            vision_history_row(9, "2", status="sufficient", projection=projection),
            history_row(7, "1"),
        ],
    )

    context = await RuntimeContextRepository(pool).load(build_request())

    assert context.main is not None
    assert context.main.history[0].vision_context is None
    turn = context.main.history[1]
    assert turn.vision_context is not None
    assert turn.vision_context.status == "sufficient"
    assert turn.vision_context.compact_projection == projection

    query, _ = next(
        (query, args)
        for query, args in pool.queries
        if "message_vision_analyses AS vision_analysis" in query
    )
    assert "LEFT JOIN message_vision_analyses AS vision_analysis" in query
    assert "vision_analysis.agent_run_id = run.id" in query
    assert "vision_analysis.message_id = user_message.id" in query
    assert all(
        "INSERT" not in query.upper() and "UPDATE" not in query.upper()
        for query, _ in pool.queries
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "status",
    ["sufficient", "needs_clarification", "needs_reupload"],
)
async def test_runtime_context_repository_reads_every_vision_status(status):
    """三种视觉状态都必须能从只读回退路径读出。"""
    projection = f"视觉状态：{status}\n投影正文"
    pool = FakeRuntimePool(
        current=main_current_row(),
        history=[
            vision_history_row(7, "1", status=status, projection=projection),
        ],
    )

    context = await RuntimeContextRepository(pool).load(build_request())

    assert context.main is not None
    turn = context.main.history[0]
    assert turn.vision_context is not None
    assert turn.vision_context.status == status
    assert turn.vision_context.compact_projection == projection


@pytest.mark.asyncio
async def test_runtime_context_repository_cache_and_database_agree_on_projection():
    """同一行的缓存命中与 PostgreSQL 回退必须得到相同 RuntimeTurn。"""
    projection = "视觉状态：needs_clarification\n待确认：求的是角 A 还是角 B"
    row = vision_history_row(
        9,
        "2",
        status="needs_clarification",
        projection=projection,
    )
    request = build_request()

    cached_pool = FakeRuntimePool(
        current=main_current_row(),
        history=[
            vision_history_row(
                9,
                "2",
                status="sufficient",
                projection="数据库投影不应被读取",
            )
        ],
    )
    cached = await RuntimeContextRepository(
        cached_pool,
        redis_client=FakeRedis(  # type: ignore[arg-type]
            main_recent_cache(
                {
                    "history": [
                        cached_turn_payload(
                            row,
                            vision_context={
                                "status": "needs_clarification",
                                "compact_projection": projection,
                            },
                        )
                    ]
                }
            )
        ),
    ).load(request)

    fallback = await RuntimeContextRepository(
        FakeRuntimePool(current=main_current_row(), history=[row]),
    ).load(request)

    assert cached.main is not None and fallback.main is not None
    assert cached.main.history == fallback.main.history
    assert cached.main.history[0].vision_context is not None
    assert cached.main.history[0].vision_context.compact_projection == projection
    assert not any(
        "message_vision_analyses AS vision_analysis" in query
        for query, _ in cached_pool.queries
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "label,vision_context,schema_version",
    [
        (
            "v1 信封",
            {"status": "sufficient", "compact_projection": "缓存投影"},
            1,
        ),
        (
            "未知字段",
            {
                "status": "sufficient",
                "compact_projection": "缓存投影",
                "analysis_json": {"combined_problem_text": "不应进入历史"},
            },
            2,
        ),
        (
            "非法状态",
            {"status": "unknown", "compact_projection": "缓存投影"},
            2,
        ),
        (
            "空投影",
            {"status": "sufficient", "compact_projection": "   "},
            2,
        ),
        (
            "超长投影",
            {"status": "sufficient", "compact_projection": "字" * 4001},
            2,
        ),
        (
            # 上限按原始字符串计算：去空白只用于判空，四千字符再加一个空格
            # 就是 4001 个字符，必须整体回退 PostgreSQL。
            "四千字符加尾随空格",
            {"status": "sufficient", "compact_projection": "字" * 4000 + " "},
            2,
        ),
        (
            "含回车符投影",
            {"status": "sufficient", "compact_projection": "第一行\r第二行"},
            2,
        ),
    ],
)
async def test_runtime_context_repository_rejects_invalid_projection_cache(
    label,
    vision_context,
    schema_version,
):
    """非法或旧版本的视觉投影必须整体按缓存未命中回退 PostgreSQL。"""
    row = vision_history_row(
        9,
        "2",
        status="sufficient",
        projection="数据库投影",
    )
    pool = FakeRuntimePool(current=main_current_row(), history=[row])
    redis = FakeRedis(  # type: ignore[arg-type]
        main_recent_cache(
            {"history": [cached_turn_payload(row, vision_context=vision_context)]},
            schema_version=schema_version,
        )
    )

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,
    ).load(build_request())

    assert redis.keys, f"{label} 应真实读取缓存键"
    assert context.main is not None
    turn = context.main.history[0]
    assert turn.vision_context is not None
    assert turn.vision_context.compact_projection == "数据库投影"


@pytest.mark.asyncio
async def test_runtime_context_repository_accepts_valid_projection_cache():
    """对照组：合法 v2 信封必须真的命中缓存，证明上面的回退不是空证明。"""
    row = vision_history_row(
        9,
        "2",
        status="needs_reupload",
        projection="数据库投影",
    )
    pool = FakeRuntimePool(current=main_current_row(), history=[row])
    redis = FakeRedis(  # type: ignore[arg-type]
        main_recent_cache(
            {
                "history": [
                    cached_turn_payload(
                        row,
                        vision_context={
                            "status": "sufficient",
                            "compact_projection": "缓存投影",
                        },
                    )
                ]
            }
        )
    )

    context = await RuntimeContextRepository(
        pool,
        redis_client=redis,
    ).load(build_request())

    assert redis.keys
    assert context.main is not None
    turn = context.main.history[0]
    assert turn.vision_context is not None
    assert turn.vision_context.status == "sufficient"
    assert turn.vision_context.compact_projection == "缓存投影"
    assert not any(
        "message_vision_analyses AS vision_analysis" in query
        for query, _ in pool.queries
    )


@pytest.mark.asyncio
async def test_runtime_context_repository_projection_limit_counts_raw_characters():
    """四千字符上限按原始字符串计算：去空白只用于判空，多字节按字符计数。"""
    row = vision_history_row(9, "2", status="sufficient", projection="数据库投影")
    for label, projection, expect_hit in (
        ("原始长度正好四千", "字" * 4000, True),
        ("多字节按字符计数", "中" * 2000 + "a" * 2000, True),
        ("四千再加一个空格", "字" * 4000 + " ", False),
    ):
        pool = FakeRuntimePool(current=main_current_row(), history=[row])
        redis = FakeRedis(  # type: ignore[arg-type]
            main_recent_cache(
                {
                    "history": [
                        cached_turn_payload(
                            row,
                            vision_context={
                                "status": "sufficient",
                                "compact_projection": projection,
                            },
                        )
                    ]
                }
            )
        )

        context = await RuntimeContextRepository(
            pool,
            redis_client=redis,
        ).load(build_request())

        assert redis.keys, f"{label} 应真实读取缓存键"
        assert context.main is not None
        turn = context.main.history[0]
        assert turn.vision_context is not None
        if expect_hit:
            assert turn.vision_context.compact_projection == projection, label
        else:
            assert turn.vision_context.compact_projection == "数据库投影", label


@pytest.mark.asyncio
async def test_runtime_context_repository_plain_turn_keeps_vision_context_none():
    """纯文字轮次在两条路径上都保持 vision_context 为 None。"""
    row = history_row(9, "2")
    pool = FakeRuntimePool(current=main_current_row(), history=[row])
    redis = FakeRedis(  # type: ignore[arg-type]
        main_recent_cache({"history": [cached_turn_payload(row)]})
    )

    cached = await RuntimeContextRepository(
        pool,
        redis_client=redis,
    ).load(build_request())
    fallback = await RuntimeContextRepository(
        FakeRuntimePool(current=main_current_row(), history=[history_row(9, "2")]),
    ).load(build_request())

    assert cached.main is not None and fallback.main is not None
    assert cached.main.history[0].vision_context is None
    assert fallback.main.history[0].vision_context is None


@pytest.mark.asyncio
async def test_runtime_context_repository_side_anchor_history_only_gets_projection():
    """旁路锚点主历史只得到有界投影，得不到完整分析或图片地址。"""
    projection = "视觉状态：sufficient\n题目：求角 A 的度数"
    pool = FakeRuntimePool(
        current=side_current_row(),
        history=[
            vision_history_row(9, "2", status="sufficient", projection=projection),
        ],
        side_history=[],
    )

    context = await RuntimeContextRepository(pool).load(build_request("side"))

    assert context.side is not None
    turn = context.side.main_history[0]
    assert turn.vision_context is not None
    assert turn.vision_context.compact_projection == projection
    assert set(vars(turn.vision_context)) == {"status", "compact_projection"}
    assert "object_key" not in repr(turn)
    assert "analysis_json" not in repr(turn)
    query, _ = next(
        (query, args)
        for query, args in pool.queries
        if "message_vision_analyses AS vision_analysis" in query
    )
    for hidden in ("analysis_json", "object_key", "source_fingerprint"):
        assert hidden not in query
