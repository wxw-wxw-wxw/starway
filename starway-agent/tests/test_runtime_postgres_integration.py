"""可选的 Runtime PostgreSQL 只读集成测试。

默认不连接外部数据库；设置 AGENT_RUNTIME_DATABASE_URL 后显式运行。
"""

import os
from datetime import UTC, datetime, timedelta
from uuid import UUID

import pytest

from contracts.agent_runtime import AgentRuntimeRequest
from contracts.memory import (  # 定义真实 pgvector 集成测试的记忆请求。
    MemoryDetailRequest,
    MemoryExcludedRange,
    MemorySearchRequest,
)
from core.runtime_config import AgentRuntimeDatabaseSettings
from core.runtime_database import create_runtime_database_pool
from services.memory_detail_service import (  # 验证授权 ID 可读取主线和旁路来源。
    MemoryDetailService,
    MemoryDetailNotFound,
)
from services.memory_embedding_service import (  # 注入固定查询向量以避免外部模型调用。
    MemoryEmbeddingResult,
)
from services.memory_search_service import (  # 在真实 PostgreSQL 中验证 pgvector 排序与过滤。
    MemorySearchService,
)
from services.review_context_repository import (  # 验证复习上下文的所有权与只读约束。
    ReviewContextError,
    ReviewContextRepository,
)
from services.runtime_context_repository import (
    RuntimeContextError,
    RuntimeContextRepository,
)


def _integration_request() -> AgentRuntimeRequest:
    """构造用于验证上下文查询边界的主运行请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "postgres-integration-missing-run",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": "main",
            "user": {
                "id": "22222222-2222-4222-8222-222222222222",
                "role": "student",
            },
            "conversation": {
                "id": "33333333-3333-4333-8333-333333333333",
                "subject": "math",
                "education_stage": "high",
            },
            "message": {
                "id": "44444444-4444-4444-8444-444444444444",
                "sequence_number": 1,
                "content": "集成测试查询。",
            },
            "context_policy": {
                "before_sequence": 1,
                "history_turn_limit": 10,
                "memory_enabled": False,
            },
            "anchor_message_id": None,
            "side_thread_id": None,
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=1)
            ).isoformat(),
        }
    )


@pytest.mark.asyncio
async def test_runtime_context_repository_postgres_read_only():
    """连接真实 PostgreSQL 并执行只读上下文查询；不存在运行时应安全返回。"""
    database_url = os.getenv("AGENT_RUNTIME_DATABASE_URL")
    if not database_url:
        pytest.skip(
            "未设置 AGENT_RUNTIME_DATABASE_URL，跳过真实 PostgreSQL 集成测试"
        )

    settings = AgentRuntimeDatabaseSettings(database_url=database_url)
    pool = await create_runtime_database_pool(settings)
    try:
        assert await pool.fetchval("SELECT 1") == 1
        assert (
            await pool.fetchval(
                "SELECT to_regclass('public.agent_runs')"
            )
            == "agent_runs"
        )
        with pytest.raises(RuntimeContextError):
            await RuntimeContextRepository(pool).load(_integration_request())
    finally:
        await pool.close()


class _FixedMemoryQueryEmbedding:
    """集成测试用确定性向量，避免访问外部 Embedding 服务。"""

    async def embed_query(self, _query: str) -> MemoryEmbeddingResult:
        return MemoryEmbeddingResult(
            vector=(1.0, *([0.0] * 1023)),
            model="text-embedding-v4",
            version="g7-v1",
            dimensions=1024,
        )


def _unit_vector_literal(axis: int, dimensions: int = 1024) -> str:
    """构造指定维数的 pgvector 单位向量文本。"""
    values = ["0"] * dimensions
    values[axis] = "1"
    return "[" + ",".join(values) + "]"


def _review_integration_request(
    *,
    user_id: str,
    conversation_id: str,
    review_session_id: str,
    review_item_id: str,
    mode: str = "review_evaluate",
) -> AgentRuntimeRequest:
    """构造用于验证复习只读上下文边界的运行请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": f"postgres-integration-{mode}",
            "run_id": "11111111-1111-4111-8111-111111111112",
            "mode": mode,
            "user": {"id": user_id, "role": "student"},
            "conversation": {
                "id": conversation_id,
                "subject": "math",
                "education_stage": "high",
            },
            "anchor_message_id": None,
            "review_session_id": review_session_id,
            "review_item_id": review_item_id,
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=2)
            ).isoformat(),
        }
    )


@pytest.mark.asyncio
async def test_runtime_review_context_read_only_isolation():
    """用真实 PostgreSQL 验证复习上下文的所有权、白名单与只读账号。"""
    database_url = os.getenv("AGENT_RUNTIME_MEMORY_INTEGRATION_URL")
    if not database_url:
        pytest.skip(
            "未设置 AGENT_RUNTIME_MEMORY_INTEGRATION_URL，"
            "跳过真实复习上下文集成测试"
        )

    settings = AgentRuntimeDatabaseSettings(
        database_url=database_url,
        min_pool_size=1,
        max_pool_size=1,
        command_timeout_seconds=10.0,
    )
    pool = await create_runtime_database_pool(settings)
    try:
        # 先证明账号只读：业务表可查，任何写语句都必须被拒绝。
        probe_tables = [
            table
            for table in (
                "public.learning_events",
                "public.review_plans",
                "public.review_sessions",
                "public.review_items",
                "public.knowledge_points",
            )
            if await pool.fetchval("SELECT to_regclass($1::text)", table)
            is not None
        ]
        assert "public.learning_events" in probe_tables, (
            "集成数据库缺少 G7 业务表，无法验证只读账号权限"
        )
        for table in probe_tables:
            assert await pool.fetchval(
                "SELECT has_table_privilege("
                "current_user, $1::text, 'SELECT'"
                ")",
                table,
            )
            for privilege in ("INSERT", "UPDATE", "DELETE"):
                assert not await pool.fetchval(
                    "SELECT has_table_privilege("
                    "current_user, $1::text, $2::text"
                    ")",
                    table,
                    privilege,
                )
        # 真正执行一次写语句：即使权限被放开也只写入零行，不留脏数据。
        with pytest.raises(Exception) as write_error:
            await pool.execute(
                """
                INSERT INTO public.learning_events (
                    id, user_id, knowledge_point_key,
                    knowledge_point_label, event_type,
                    evidence_direction, evidence_strength, confidence,
                    summary, source_type, source_id, status, occurred_at
                )
                SELECT
                    $1::uuid, $1::uuid, 'read-only-probe',
                    '只读探针', 'mistake', 'negative', 'weak', 0.1,
                    '只读账号写入探针。', 'main', $1::uuid, 'active',
                    now()
                WHERE false
                """,
                "60000000-0000-4000-8000-0000000000ff",
            )
        assert getattr(write_error.value, "sqlstate", None) in {
            "42501",
            "42P01",
        }
        if getattr(write_error.value, "sqlstate", None) == "42P01":
            pytest.fail(
                "集成数据库缺少 learning_events，无法验证写权限被拒绝"
            )

        await pool.execute(
            """
            CREATE TEMP TABLE users (
                id uuid PRIMARY KEY,
                status text NOT NULL
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE user_learning_profiles (
                user_id uuid,
                version integer,
                personalization_enabled boolean
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE conversations (
                id uuid PRIMARY KEY,
                user_id uuid NOT NULL,
                conversation_type text NOT NULL,
                subject text,
                education_stage text,
                deleted_at timestamptz
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE knowledge_points (
                id uuid PRIMARY KEY,
                canonical_key text NOT NULL,
                display_name text NOT NULL,
                subject text NOT NULL,
                education_stage text NOT NULL,
                origin text NOT NULL,
                status text NOT NULL
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE review_plans (
                id uuid PRIMARY KEY,
                user_id uuid NOT NULL,
                knowledge_point_id uuid NOT NULL,
                stage integer NOT NULL,
                status text NOT NULL,
                next_review_at timestamptz NOT NULL,
                last_reviewed_at timestamptz,
                created_from_learning_event_id uuid,
                latest_trigger_learning_event_id uuid,
                deleted_at timestamptz
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE review_sessions (
                id uuid PRIMARY KEY,
                user_id uuid NOT NULL,
                review_plan_id uuid NOT NULL,
                conversation_id uuid NOT NULL,
                start_stage integer NOT NULL,
                status text NOT NULL,
                item_count integer NOT NULL,
                deleted_at timestamptz
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE review_items (
                id uuid PRIMARY KEY,
                review_session_id uuid NOT NULL,
                ordinal integer NOT NULL,
                difficulty text NOT NULL,
                status text NOT NULL,
                question_message_id uuid,
                answer_message_id uuid,
                feedback_message_id uuid,
                question_snapshot text,
                standard_answer text,
                grading_rules jsonb,
                evaluation_reason text
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE messages (
                id uuid PRIMARY KEY,
                conversation_id uuid NOT NULL,
                sequence_number bigint NOT NULL,
                role text NOT NULL,
                content text NOT NULL,
                status text NOT NULL
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE learning_events (
                id uuid PRIMARY KEY,
                user_id uuid NOT NULL,
                subject text,
                education_stage text,
                knowledge_point_id uuid,
                knowledge_point_key text NOT NULL,
                knowledge_point_label text NOT NULL,
                status text NOT NULL,
                source_type text NOT NULL,
                source_id uuid,
                source_agent_run_id uuid,
                conversation_id uuid,
                summary text NOT NULL,
                occurred_at timestamptz NOT NULL,
                event_type text NOT NULL,
                evidence_direction text NOT NULL,
                evidence_strength text NOT NULL,
                confidence numeric NOT NULL
            )
            """
        )

        user_id = "61000000-0000-4000-8000-000000000001"
        other_user_id = "61000000-0000-4000-8000-000000000002"
        conversation_id = "21000000-0000-4000-8000-000000000001"
        review_session_id = "91000000-0000-4000-8000-000000000001"
        plan_id = "81000000-0000-4000-8000-000000000001"
        knowledge_point_id = "b1000000-0000-4000-8000-000000000001"
        other_knowledge_point_id = "b1000000-0000-4000-8000-000000000002"
        first_item_id = "a1000000-0000-4000-8000-000000000001"
        second_item_id = "a1000000-0000-4000-8000-000000000002"
        question_message_id = "31000000-0000-4000-8000-000000000001"
        answer_message_id = "31000000-0000-4000-8000-000000000002"
        feedback_message_id = "31000000-0000-4000-8000-000000000003"
        last_question_message_id = "31000000-0000-4000-8000-000000000004"
        last_answer_message_id = "31000000-0000-4000-8000-000000000005"
        review_event_id = "11000000-0000-4000-8000-000000000001"
        related_event_id = "11000000-0000-4000-8000-000000000002"
        unrelated_event_id = "11000000-0000-4000-8000-000000000003"
        now = datetime.now(UTC)

        await pool.execute(
            """
            INSERT INTO users (id, status)
            VALUES ($1::uuid, 'active'), ($2::uuid, 'active')
            """,
            user_id,
            other_user_id,
        )
        await pool.execute(
            """
            INSERT INTO conversations (
                id, user_id, conversation_type, subject,
                education_stage, deleted_at
            )
            VALUES ($1::uuid, $2::uuid, 'review', 'math', 'high', NULL)
            """,
            conversation_id,
            user_id,
        )
        await pool.execute(
            """
            INSERT INTO knowledge_points (
                id, canonical_key, display_name, subject,
                education_stage, origin, status
            )
            VALUES
                (
                    $1::uuid, 'math.high.equation.linear_equation_one_variable',
                    '一元一次方程', 'math', 'high', 'catalog', 'canonical'
                ),
                (
                    $2::uuid, 'math.high.function.linear_function',
                    '一次函数', 'math', 'high', 'catalog', 'canonical'
                )
            """,
            knowledge_point_id,
            other_knowledge_point_id,
        )
        await pool.execute(
            """
            INSERT INTO messages (
                id, conversation_id, sequence_number, role, content, status
            )
            VALUES
                ($1::uuid, $5::uuid, 1, 'user',
                 '解方程 2x + 3 = 7，并写出检验步骤。', 'completed'),
                ($2::uuid, $5::uuid, 2, 'user',
                 '移项得 2x = 4，所以 x = 2，检验后成立。', 'completed'),
                ($3::uuid, $5::uuid, 3, 'assistant',
                 '解答正确，检验步骤完整。', 'completed'),
                ($4::uuid, $5::uuid, 4, 'user',
                 '解方程 3x - 4 = 11。', 'completed'),
                ($6::uuid, $5::uuid, 5, 'user',
                 '移项得 3x = 15，所以 x = 5。', 'completed')
            """,
            question_message_id,
            answer_message_id,
            feedback_message_id,
            last_question_message_id,
            conversation_id,
            last_answer_message_id,
        )
        await pool.execute(
            """
            INSERT INTO review_plans (
                id, user_id, knowledge_point_id, stage, status,
                next_review_at, latest_trigger_learning_event_id
            )
            VALUES (
                $1::uuid, $2::uuid, $3::uuid, 2, 'active',
                $4::timestamptz, $5::uuid
            )
            """,
            plan_id,
            user_id,
            knowledge_point_id,
            now,
            related_event_id,
        )
        await pool.execute(
            """
            INSERT INTO review_sessions (
                id, user_id, review_plan_id, conversation_id,
                start_stage, status, item_count
            )
            VALUES (
                $1::uuid, $2::uuid, $3::uuid, $4::uuid,
                2, 'evaluating', 2
            )
            """,
            review_session_id,
            user_id,
            plan_id,
            conversation_id,
        )
        await pool.execute(
            """
            INSERT INTO review_items (
                id, review_session_id, ordinal, difficulty, status,
                question_message_id, answer_message_id, feedback_message_id,
                question_snapshot, standard_answer, grading_rules,
                evaluation_reason
            )
            VALUES
                (
                    $1::uuid, $3::uuid, 1, 'basic', 'completed',
                    $4::uuid, $5::uuid, $6::uuid,
                    '解方程 2x + 3 = 7。', 'x = 2',
                    '{"version": 1, "items": []}'::jsonb,
                    '内部理由不应进入记忆详情。'
                ),
                (
                    $2::uuid, $3::uuid, 2, 'medium', 'pending_evaluation',
                    $7::uuid, $8::uuid, NULL,
                    '解方程 3x - 4 = 11。', '隐藏答案标记 x = 5',
                    '{"version": 1, "items": [{"criterion": "隐藏评分项", "points": 2}]}'::jsonb,
                    NULL
                )
            """,
            first_item_id,
            second_item_id,
            review_session_id,
            question_message_id,
            answer_message_id,
            feedback_message_id,
            last_question_message_id,
            last_answer_message_id,
        )
        await pool.execute(
            """
            INSERT INTO learning_events (
                id, user_id, subject, education_stage, knowledge_point_id,
                knowledge_point_key, knowledge_point_label, status,
                source_type, source_id, conversation_id, summary,
                occurred_at, event_type, evidence_direction,
                evidence_strength, confidence
            )
            VALUES
                (
                    $1::uuid, $4::uuid, 'math', 'high', $5::uuid,
                    'math.high.equation.linear_equation_one_variable',
                    '一元一次方程', 'active', 'review', $6::uuid, $7::uuid,
                    '这场复习通过了一元一次方程。', $8::timestamptz,
                    'review_result', 'positive', 'strong', 0.9
                ),
                (
                    $2::uuid, $4::uuid, 'math', 'high', $5::uuid,
                    'math.high.equation.linear_equation_one_variable',
                    '一元一次方程', 'active', 'main', NULL, NULL,
                    '学生在移项时漏掉符号变化。', $8::timestamptz,
                    'mistake', 'negative', 'medium', 0.7
                ),
                (
                    $3::uuid, $4::uuid, 'math', 'high', $9::uuid,
                    'math.high.function.linear_function',
                    '一次函数', 'active', 'main', NULL, NULL,
                    '另一个知识点的私有事件。', $8::timestamptz,
                    'mistake', 'negative', 'weak', 0.4
                )
            """,
            review_event_id,
            related_event_id,
            unrelated_event_id,
            user_id,
            knowledge_point_id,
            review_session_id,
            conversation_id,
            now,
            other_knowledge_point_id,
        )

        detail_service = MemoryDetailService(pool)
        repository = ReviewContextRepository(
            pool,
            context_repository=RuntimeContextRepository(pool),
            memory_detail_service=detail_service,
        )
        context = await repository.load(
            _review_integration_request(
                user_id=user_id,
                conversation_id=conversation_id,
                review_session_id=review_session_id,
                review_item_id=second_item_id,
            )
        )

        assert context.knowledge_point.id == UUID(knowledge_point_id)
        assert context.knowledge_point.display_name == "一元一次方程"
        assert context.plan.stage == 2
        assert context.session.item_count == 2
        assert context.target_item.difficulty == "medium"
        assert context.target_item.standard_answer == "隐藏答案标记 x = 5"
        assert context.target_item.grading_rules == {
            "version": 1,
            "items": [{"criterion": "隐藏评分项", "points": 2}],
        }
        assert context.profile is None
        assert [item.ordinal for item in context.completed_items] == [1]
        assert (
            context.completed_items[0].public_feedback
            == "解答正确，检验步骤完整。"
        )
        # 向量不可用时按规范知识点精确过滤，另一个知识点的事件不进入上下文。
        assert "vector_search_unavailable" in context.degrade_reasons
        assert {
            event.summary for event in context.learning_events
        } == {
            "这场复习通过了一元一次方程。",
            "学生在移项时漏掉符号变化。",
        }

        review_detail = await detail_service.get_detail(
            MemoryDetailRequest(
                user_id=UUID(user_id),
                memory_id=UUID(review_event_id),
            )
        )
        assert review_detail.source_type == "review"
        assert review_detail.review_excerpts[0].question_content == (
            "解方程 2x + 3 = 7，并写出检验步骤。"
        )
        assert review_detail.review_excerpts[0].student_answer == (
            "移项得 2x = 4，所以 x = 2，检验后成立。"
        )
        dumped = review_detail.model_dump_json()
        for hidden in (
            "隐藏答案标记",
            "隐藏评分项",
            "内部理由不应进入记忆详情。",
            "x = 2\",",
        ):
            assert hidden not in dumped

        # 他人记忆统一视为不存在，避免暴露归属信息。
        with pytest.raises(MemoryDetailNotFound):
            await detail_service.get_detail(
                MemoryDetailRequest(
                    user_id=UUID(other_user_id),
                    memory_id=UUID(review_event_id),
                )
            )

        with pytest.raises(ReviewContextError):
            await repository.load(
                _review_integration_request(
                    user_id=other_user_id,
                    conversation_id=conversation_id,
                    review_session_id=review_session_id,
                    review_item_id=second_item_id,
                )
            )
    finally:
        await pool.close()


@pytest.mark.asyncio
async def test_runtime_memory_search_and_detail_pgvector_isolation():
    """用事务连接和临时表验证 pgvector、租户/状态过滤与主旁路详情。"""
    database_url = os.getenv("AGENT_RUNTIME_MEMORY_INTEGRATION_URL")
    if not database_url:
        pytest.skip(
            "未设置 AGENT_RUNTIME_MEMORY_INTEGRATION_URL，跳过真实 pgvector 记忆集成测试"
        )

    settings = AgentRuntimeDatabaseSettings(
        database_url=database_url,
        min_pool_size=1,
        max_pool_size=1,
        command_timeout_seconds=10.0,
    )
    pool = await create_runtime_database_pool(settings)
    try:
        assert await pool.fetchval("SELECT to_regtype('vector')") == "vector"

        # 所有数据都写入当前池连接的 TEMP 表，连接关闭后自动销毁，不触碰业务表。
        await pool.execute(
            """
            CREATE TEMP TABLE conversations (
                id uuid PRIMARY KEY,
                user_id uuid NOT NULL,
                subject text,
                education_stage text,
                deleted_at timestamptz
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE side_threads (
                id uuid PRIMARY KEY,
                conversation_id uuid NOT NULL,
                deleted_at timestamptz
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE learning_events (
                id uuid PRIMARY KEY,
                user_id uuid NOT NULL,
                subject text,
                education_stage text,
                knowledge_point_id uuid,
                knowledge_point_key text,
                status text NOT NULL,
                source_id uuid,
                source_agent_run_id uuid,
                embedding vector(1024),
                embedding_model text,
                embedding_version text,
                summary text NOT NULL,
                confidence double precision,
                source_type text NOT NULL,
                conversation_id uuid,
                occurred_at timestamptz NOT NULL
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE context_summaries (
                id uuid PRIMARY KEY,
                scope_type text NOT NULL,
                conversation_id uuid,
                side_thread_id uuid,
                summary_type text NOT NULL,
                start_position bigint NOT NULL,
                end_position bigint NOT NULL,
                content text NOT NULL,
                updated_at timestamptz NOT NULL,
                embedding vector(1024),
                embedding_model text,
                embedding_version text
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE messages (
                id uuid PRIMARY KEY,
                conversation_id uuid NOT NULL,
                sequence_number bigint NOT NULL,
                role text NOT NULL,
                content text NOT NULL,
                status text NOT NULL
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE agent_runs (
                id uuid PRIMARY KEY,
                conversation_id uuid NOT NULL,
                user_message_id uuid,
                assistant_message_id uuid,
                mode text NOT NULL,
                status text NOT NULL
            )
            """
        )
        await pool.execute(
            """
            CREATE TEMP TABLE side_interactions (
                id uuid PRIMARY KEY,
                side_thread_id uuid NOT NULL,
                turn_number bigint NOT NULL,
                question_content text NOT NULL,
                answer_content text NOT NULL
            )
            """
        )

        user_id = "60000000-0000-4000-8000-000000000001"
        other_user_id = "60000000-0000-4000-8000-000000000002"
        conversation_id = "20000000-0000-4000-8000-000000000001"
        other_conversation_id = "20000000-0000-4000-8000-000000000002"
        deleted_conversation_id = "20000000-0000-4000-8000-000000000003"
        side_thread_id = "50000000-0000-4000-8000-000000000001"
        user_message_id = "30000000-0000-4000-8000-000000000001"
        assistant_message_id = "30000000-0000-4000-8000-000000000002"
        run_id = "40000000-0000-4000-8000-000000000001"
        excluded_source_id = "30000000-0000-4000-8000-000000000007"
        excluded_run_id = "40000000-0000-4000-8000-000000000008"
        event_ids = {
            "allowed": "10000000-0000-4000-8000-000000000001",
            "other_vector": "10000000-0000-4000-8000-000000000002",
            "other_user": "10000000-0000-4000-8000-000000000003",
            "hidden": "10000000-0000-4000-8000-000000000004",
            "resolved": "10000000-0000-4000-8000-000000000005",
            "wrong_model": "10000000-0000-4000-8000-000000000006",
            "wrong_version": "10000000-0000-4000-8000-000000000007",
            "excluded_source": "10000000-0000-4000-8000-000000000008",
            "excluded_run": "10000000-0000-4000-8000-000000000009",
            "deleted_conversation": "10000000-0000-4000-8000-000000000010",
            "disputed": "10000000-0000-4000-8000-000000000011",
            "superseded": "10000000-0000-4000-8000-000000000012",
        }
        summary_ids = {
            "allowed": "70000000-0000-4000-8000-000000000001",
            "recent_overlap": "70000000-0000-4000-8000-000000000002",
            "overview": "70000000-0000-4000-8000-000000000003",
            "other_user": "70000000-0000-4000-8000-000000000004",
            "wrong_model": "70000000-0000-4000-8000-000000000005",
            "side_detail": "70000000-0000-4000-8000-000000000006",
            "pin_overlap": "70000000-0000-4000-8000-000000000007",
        }
        now = datetime.now(UTC)

        await pool.execute(
            """
            INSERT INTO conversations (
                id, user_id, subject, education_stage, deleted_at
            )
            VALUES
                ($1::uuid, $2::uuid, 'physics', 'high', NULL),
                ($3::uuid, $4::uuid, 'physics', 'high', NULL),
                ($5::uuid, $2::uuid, 'physics', 'high', NOW())
            """,
            conversation_id,
            user_id,
            other_conversation_id,
            other_user_id,
            deleted_conversation_id,
        )
        await pool.execute(
            """
            INSERT INTO side_threads (id, conversation_id, deleted_at)
            VALUES ($1::uuid, $2::uuid, NULL)
            """,
            side_thread_id,
            conversation_id,
        )
        await pool.execute(
            """
            INSERT INTO messages (
                id, conversation_id, sequence_number, role, content, status
            )
            VALUES
                ($1::uuid, $2::uuid, 11, 'user', '法向力方向怎么判断？', 'completed'),
                ($3::uuid, $2::uuid, 12, 'assistant', '法向力垂直于接触面。', 'completed')
            """,
            user_message_id,
            conversation_id,
            assistant_message_id,
        )
        await pool.execute(
            """
            INSERT INTO agent_runs (
                id, conversation_id, user_message_id,
                assistant_message_id, mode, status
            )
            VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'main', 'completed')
            """,
            run_id,
            conversation_id,
            user_message_id,
            assistant_message_id,
        )
        await pool.execute(
            """
            INSERT INTO side_interactions (
                id, side_thread_id, turn_number,
                question_content, answer_content
            )
            VALUES ($1::uuid, $2::uuid, 1, '两个力为什么不平衡？', '它们作用在不同物体上。')
            """,
            "80000000-0000-4000-8000-000000000001",
            side_thread_id,
        )

        matching_vector = _unit_vector_literal(0)
        other_vector = _unit_vector_literal(1)
        learning_fixtures = [
            (
                event_ids["allowed"], user_id, "active", user_message_id,
                run_id, matching_vector, "text-embedding-v4", "g7-v1",
                conversation_id,
            ),
            (
                event_ids["other_vector"], user_id, "active",
                "30000000-0000-4000-8000-000000000010", None, other_vector,
                "text-embedding-v4", "g7-v1", conversation_id,
            ),
            (
                event_ids["other_user"], other_user_id, "active",
                "30000000-0000-4000-8000-000000000011", None,
                matching_vector, "text-embedding-v4", "g7-v1",
                other_conversation_id,
            ),
            (
                event_ids["hidden"], user_id, "hidden",
                "30000000-0000-4000-8000-000000000012", None,
                matching_vector, "text-embedding-v4", "g7-v1",
                conversation_id,
            ),
            (
                event_ids["resolved"], user_id, "resolved_by_user",
                "30000000-0000-4000-8000-000000000013", None,
                matching_vector, "text-embedding-v4", "g7-v1",
                conversation_id,
            ),
            (
                event_ids["wrong_model"], user_id, "active",
                "30000000-0000-4000-8000-000000000014", None,
                matching_vector, "text-embedding-v3", "g7-v1",
                conversation_id,
            ),
            (
                event_ids["wrong_version"], user_id, "active",
                "30000000-0000-4000-8000-000000000015", None,
                matching_vector, "text-embedding-v4", "old-version",
                conversation_id,
            ),
            (
                event_ids["excluded_source"], user_id, "active",
                excluded_source_id, None, matching_vector,
                "text-embedding-v4", "g7-v1", conversation_id,
            ),
            (
                event_ids["excluded_run"], user_id, "active",
                "30000000-0000-4000-8000-000000000016", excluded_run_id,
                matching_vector, "text-embedding-v4", "g7-v1",
                conversation_id,
            ),
            (
                event_ids["deleted_conversation"], user_id, "active",
                "30000000-0000-4000-8000-000000000017", None,
                matching_vector, "text-embedding-v4", "g7-v1",
                deleted_conversation_id,
            ),
            (
                event_ids["disputed"], user_id, "disputed",
                "30000000-0000-4000-8000-000000000018", None,
                matching_vector, "text-embedding-v4", "g7-v1",
                conversation_id,
            ),
            (
                event_ids["superseded"], user_id, "superseded",
                "30000000-0000-4000-8000-000000000019", None,
                matching_vector, "text-embedding-v4", "g7-v1",
                conversation_id,
            ),
        ]
        for fixture in learning_fixtures:
            await pool.execute(
                """
                INSERT INTO learning_events (
                    id, user_id, subject, education_stage, knowledge_point_key,
                    status, source_id, source_agent_run_id, embedding,
                    embedding_model, embedding_version, summary, confidence,
                    source_type, conversation_id, occurred_at
                ) VALUES (
                    $1::uuid, $2::uuid, 'physics', 'high', 'force-direction',
                    $3::text, $4::uuid, $5::uuid, $6::vector,
                    $7::text, $8::text, '学习者在法向力方向判断上需要复习。',
                    0.75, 'main', $9::uuid, $10::timestamptz
                )
                """,
                *fixture,
                now,
            )

        try:
            await pool.execute(
                """
                INSERT INTO learning_events (
                    id, user_id, status, source_id, embedding,
                    summary, source_type, occurred_at
                ) VALUES (
                    $1::uuid, $2::uuid, 'active', $3::uuid, $4::vector,
                    'invalid dimension', 'main', $5::timestamptz
                )
                """,
                "10000000-0000-4000-8000-000000000099",
                user_id,
                "30000000-0000-4000-8000-000000000099",
                _unit_vector_literal(0, dimensions=768),
                now,
            )
        except Exception as exc:
            if getattr(exc, "sqlstate", None) != "22000":
                raise
        else:
            raise AssertionError("pgvector 应拒绝非 1024 维记忆向量")

        summary_fixtures = [
            (
                summary_ids["allowed"], "main", conversation_id, None,
                "segment", 5, 8, "主线讨论了法向力方向判断。",
                matching_vector, "text-embedding-v4", "g7-v1",
            ),
            (
                summary_ids["recent_overlap"], "side", None, side_thread_id,
                "segment", 1, 3, "旁路近期已经讨论过的内容。",
                matching_vector, "text-embedding-v4", "g7-v1",
            ),
            (
                summary_ids["overview"], "main", conversation_id, None,
                "overview", 1, 12, "会话总览摘要不进入向量检索。",
                matching_vector, "text-embedding-v4", "g7-v1",
            ),
            (
                summary_ids["other_user"], "main", other_conversation_id,
                None, "segment", 5, 8, "其他用户的私有记忆。",
                matching_vector, "text-embedding-v4", "g7-v1",
            ),
            (
                summary_ids["wrong_model"], "main", conversation_id, None,
                "segment", 9, 10, "旧模型产生的向量不能混用。",
                matching_vector, "text-embedding-v3", "g7-v1",
            ),
            (
                summary_ids["side_detail"], "side", None, side_thread_id,
                "segment", 1, 1, "旁路讨论了作用力与反作用力。",
                matching_vector, "text-embedding-v4", "g7-v1",
            ),
            (
                summary_ids["pin_overlap"], "main", conversation_id, None,
                "segment", 1, 2, "当前 Pin 已经完整覆盖的主线内容。",
                matching_vector, "text-embedding-v4", "g7-v1",
            ),
        ]
        for fixture in summary_fixtures:
            await pool.execute(
                """
                INSERT INTO context_summaries (
                    id, scope_type, conversation_id, side_thread_id,
                    summary_type, start_position, end_position, content,
                    updated_at, embedding, embedding_model, embedding_version
                ) VALUES (
                    $1::uuid, $2::text, $3::uuid, $4::uuid, $5::text,
                    $6::bigint, $7::bigint, $8::text, $9::timestamptz,
                    $10::vector, $11::text, $12::text
                )
                """,
                *fixture[:8],
                now,
                fixture[8],
                fixture[9],
                fixture[10],
            )

        request = MemorySearchRequest(
            user_id=user_id,
            query="法向力方向",
            subject="physics",
            education_stage="high",
            knowledge_point_key="force-direction",
            excluded_source_ids=(excluded_source_id, excluded_run_id),
            excluded_ranges=(
                MemoryExcludedRange(
                    scope_type="main",
                    scope_id=conversation_id,
                    start_position=1,
                    end_position=2,
                ),
                MemoryExcludedRange(
                    scope_type="side",
                    scope_id=side_thread_id,
                    start_position=1,
                    end_position=3,
                ),
            ),
        )
        response = await MemorySearchService(
            pool,
            _FixedMemoryQueryEmbedding(),
        ).search(request)
        actual_ids = {
            str(candidate.memory_id)
            for candidate in response.candidates
        }
        assert actual_ids == {
            event_ids["allowed"],
            event_ids["other_vector"],
            summary_ids["allowed"],
        }
        assert all(
            "embedding" not in candidate.model_dump()
            for candidate in response.candidates
        )

        main_detail = await MemoryDetailService(pool).get_detail(
            MemoryDetailRequest(user_id=user_id, memory_id=event_ids["allowed"])
        )
        assert len(main_detail.fragments) == 1
        assert main_detail.fragments[0].user_content == "法向力方向怎么判断？"
        side_detail = await MemoryDetailService(pool).get_detail(
            MemoryDetailRequest(user_id=user_id, memory_id=summary_ids["side_detail"])
        )
        assert side_detail.scope_type == "side"
        assert len(side_detail.fragments) == 1
        assert side_detail.fragments[0].assistant_content == "它们作用在不同物体上。"
        with pytest.raises(MemoryDetailNotFound):
            await MemoryDetailService(pool).get_detail(
                MemoryDetailRequest(
                    user_id=other_user_id,
                    memory_id=event_ids["allowed"],
                )
            )

        other_user_response = await MemorySearchService(
            pool,
            _FixedMemoryQueryEmbedding(),
        ).search(
            MemorySearchRequest(
                user_id=other_user_id,
                query="法向力方向",
                subject="physics",
                education_stage="high",
            )
        )
        other_user_memory_ids = {
            str(candidate.memory_id)
            for candidate in other_user_response.candidates
        }
        assert other_user_memory_ids == {
            event_ids["other_user"],
            summary_ids["other_user"],
        }
    finally:
        await pool.close()


# --- 任务 13：真实 PostgreSQL 只读账号与视觉投影连接 -----------------------

IMAGE_TABLES = (  # 图片四表必须存在；原始资产由 Go 授权接口提供，不给 Runtime 全表读权。
    "ai_images",
    "message_images",
    "message_vision_analyses",
    "image_clarifications",
)

RUNTIME_READ_TABLES = (  # Runtime 读取路径依赖的业务表。
    "conversations",
    "messages",
    "agent_runs",
    "side_interactions",
    "side_threads",
    "message_vision_analyses",
)

VISION_PROJECTION_COLUMNS = frozenset(
    {"agent_run_id", "message_id", "status", "compact_projection"}
)

DISCOVER_COMPLETED_MAIN_RUN_SQL = """
SELECT
    run.conversation_id AS conversation_id,
    conversation.user_id AS user_id
FROM agent_runs AS run
INNER JOIN conversations AS conversation
    ON conversation.id = run.conversation_id
INNER JOIN messages AS user_message
    ON user_message.id = run.user_message_id
INNER JOIN messages AS assistant_message
    ON assistant_message.id = run.assistant_message_id
WHERE conversation.deleted_at IS NULL
  AND run.mode = 'main'
  AND run.status = 'completed'
  AND user_message.role = 'user'
  AND user_message.status = 'completed'
  AND assistant_message.role = 'assistant'
  AND assistant_message.status = 'completed'
  AND user_message.conversation_id = run.conversation_id
  AND assistant_message.conversation_id = run.conversation_id
ORDER BY run.id
LIMIT 1
"""

VISION_PROJECTION_ORACLE_SQL = """
SELECT
    vision_analysis.message_id AS message_id,
    vision_analysis.source_fingerprint AS source_fingerprint,
    vision_analysis.status AS vision_status,
    vision_analysis.compact_projection AS vision_compact_projection
FROM message_vision_analyses AS vision_analysis
INNER JOIN agent_runs AS run
    ON run.id = vision_analysis.agent_run_id
INNER JOIN messages AS user_message
    ON user_message.id = vision_analysis.message_id
WHERE run.conversation_id = $1
  AND user_message.conversation_id = $1
  AND run.mode = 'main'
  AND run.status = 'completed'
  AND user_message.role = 'user'
  AND user_message.status = 'completed'
  AND user_message.sequence_number < $2
  -- 冻结关系：分析必须同时绑定产生它的运行与该运行的用户消息。
  -- 只证明运行和消息分别存在，会把错绑的分析误判为有效投影。
  AND run.user_message_id = vision_analysis.message_id
"""


def _vision_history_request(
    conversation_id: UUID,
    user_id: UUID,
) -> AgentRuntimeRequest:
    """用真实库里的会话与用户构造主线历史查询请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "postgres-integration-vision-history",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": "main",
            "user": {"id": str(user_id), "role": "student"},
            "conversation": {
                "id": str(conversation_id),
                "subject": "math",
                "education_stage": "high",
            },
            "message": {
                "id": "44444444-4444-4444-8444-444444444444",
                "sequence_number": 1,
                "content": "只读视觉投影集成测试。",
            },
            "context_policy": {
                "before_sequence": 1,
                "history_turn_limit": 10,
                "memory_enabled": False,
            },
            "anchor_message_id": None,
            "side_thread_id": None,
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=1)
            ).isoformat(),
        }
    )


async def _vision_integration_database_url() -> str:
    """
    只从进程环境读取已授权的只读库 DSN，缺少时跳过且不打印任何凭据。

    这里刻意不复用 AGENT_RUNTIME_DATABASE_URL：默认全量用的 DSN 指向尚未
    迁移图片表的开发库，用它跑图片四表用例只能把“环境没选对”伪装成
    失败或跳过；只要显式提供了本变量，缺表或缺权限都会直接失败。
    """
    database_url = os.getenv("AGENT_RUNTIME_VISION_INTEGRATION_URL")
    if not database_url:
        pytest.skip(
            "未设置 AGENT_RUNTIME_VISION_INTEGRATION_URL，"
            "跳过图片视觉只读库集成测试"
        )
    return database_url


@pytest.mark.asyncio
async def test_runtime_context_repository_postgres_image_tables_readable():
    """图片四表与 Runtime 读取路径的表都必须能被只读账号直接 SELECT。"""
    settings = AgentRuntimeDatabaseSettings(
        database_url=await _vision_integration_database_url()
    )
    pool = await create_runtime_database_pool(settings)
    try:
        for table in IMAGE_TABLES + RUNTIME_READ_TABLES:
            assert (
                await pool.fetchval(f"SELECT to_regclass('public.{table}')")
                == table
            ), f"只读库缺少 Runtime 读取路径需要的表 {table}"
        for table in RUNTIME_READ_TABLES:
            assert await pool.fetchval(
                "SELECT has_table_privilege("
                "current_user, $1::text, 'SELECT'"
                ")",
                table,
            ), f"只读账号缺少 {table} 的 SELECT 权限"
            # 真正查一次，权限或表结构问题不会被表达式求值掩盖。
            assert await pool.fetchval(f"SELECT count(*) FROM {table}") >= 0
        for table in ('ai_images', 'message_images', 'image_clarifications'):
            assert not await pool.fetchval(
                "SELECT has_table_privilege(current_user, $1::text, 'SELECT')", table,
            ), f"Runtime 不应获得原始图片资产表 {table} 的全表读取权限"
            with pytest.raises(Exception) as denied:
                await pool.fetchval(f"SELECT count(*) FROM {table}")
            assert denied.type.__name__ == 'InsufficientPrivilegeError'
        rows = await pool.fetch(
            """
            SELECT column_name
            FROM information_schema.columns
            WHERE table_schema = 'public'
              AND table_name = 'message_vision_analyses'
            """
        )
        assert VISION_PROJECTION_COLUMNS <= {
            row["column_name"] for row in rows
        }, "视觉分析表缺少投影列"
    finally:
        await pool.close()


@pytest.mark.asyncio
async def test_runtime_context_repository_postgres_main_history_joins_vision():
    """
    生产主线历史查询必须带视觉投影连接在只读账号下跑通。

    这里不复制生产 SQL，而是直接调用仓储的 _load_main_history，
    再用一条独立查询做对照：缺表、缺列或缺权限都会直接失败，
    不会被 Skip 掩盖。
    """
    settings = AgentRuntimeDatabaseSettings(
        database_url=await _vision_integration_database_url()
    )
    pool = await create_runtime_database_pool(settings)
    try:
        repository = RuntimeContextRepository(pool)
        discovered = await pool.fetchrow(DISCOVER_COMPLETED_MAIN_RUN_SQL)
        if discovered is None:
            # 空库时退化为“查询可执行”证明：连接本身仍会被执行。
            assert (
                await repository._load_main_history(
                    _integration_request(),
                    data_version=1,
                    boundary=1,
                    limit=10,
                )
                == ()
            )
            return

        request = _vision_history_request(
            discovered["conversation_id"],
            discovered["user_id"],
        )
        turns = await repository._load_main_history(
            request,
            data_version=1,
            boundary=1_000_000,
            limit=10,
        )
        assert turns, "真实只读账号没有读到任何主线轮次"
        assert all(
            turn.user_message.content and turn.assistant_message.content
            for turn in turns
        )
        # 对照口径与冻结关系一致：分析必须同时绑定运行与用户消息。
        oracle_rows = await pool.fetch(
            VISION_PROJECTION_ORACLE_SQL,
            discovered["conversation_id"],
            1_000_000,
        )
        oracle = {row["message_id"]: row for row in oracle_rows}
        # 结构性对照：Oracle 与生产查询同口径，必须同时包含“运行编号”和
        # “用户消息编号”两条关系，缺一都会把错绑分析放进来。
        assert "run.id = vision_analysis.agent_run_id" in VISION_PROJECTION_ORACLE_SQL
        assert (
            "run.user_message_id = vision_analysis.message_id"
            in VISION_PROJECTION_ORACLE_SQL
        )
        # 行为对照：真实库里现存的错绑分析（生产者运行的用户消息 ≠ 分析消息）
        # 一律不得进入 Oracle。按消息与分析指纹的逐行标识核对，避免同消息上
        # 另有正确绑定的分析时把错绑行掩盖掉。
        oracle_identities = {
            (row["message_id"], row["source_fingerprint"])
            for row in oracle_rows
        }
        misbound_rows = await pool.fetch(
            """
            SELECT
                vision_analysis.message_id AS message_id,
                vision_analysis.source_fingerprint AS source_fingerprint
            FROM message_vision_analyses AS vision_analysis
            INNER JOIN agent_runs AS run
                ON run.id = vision_analysis.agent_run_id
            WHERE run.conversation_id = $1
              AND run.user_message_id <> vision_analysis.message_id
            """,
            discovered["conversation_id"],
        )
        for row in misbound_rows:
            assert (
                row["message_id"],
                row["source_fingerprint"],
            ) not in oracle_identities, "错绑分析不得进入 Oracle"
        for turn in turns:
            row = oracle.get(turn.user_message.id)
            if row is None:
                assert turn.vision_context is None
                continue
            assert turn.vision_context is not None
            assert turn.vision_context.status == row["vision_status"]
            assert (
                turn.vision_context.compact_projection
                == row["vision_compact_projection"]
            )
    finally:
        await pool.close()


@pytest.mark.asyncio
async def test_runtime_context_repository_postgres_read_only_account_writes():
    """只读账号必须只读：视觉相关表的写语句仍要被数据库拒绝。"""
    settings = AgentRuntimeDatabaseSettings(
        database_url=await _vision_integration_database_url()
    )
    pool = await create_runtime_database_pool(settings)
    try:
        for table in IMAGE_TABLES:
            for privilege in ("INSERT", "UPDATE", "DELETE", "TRUNCATE"):
                assert not await pool.fetchval(
                    "SELECT has_table_privilege("
                    "current_user, $1::text, $2::text"
                    ")",
                    table,
                    privilege,
                ), f"只读账号意外拥有 {table} 的 {privilege} 权限"
        # 真正执行一次写语句：即使权限被放开也只写入零行，不留脏数据。
        statements = (
            "INSERT INTO public.messages (id)"
            " SELECT gen_random_uuid() WHERE false",
            "UPDATE public.messages SET content = content WHERE false",
            "DELETE FROM public.messages WHERE false",
        )
        for statement in statements:
            with pytest.raises(Exception) as write_error:
                await pool.execute(statement)
            assert write_error.type.__name__ in {
                "InsufficientPrivilegeError",
                "ReadOnlySQLTransactionError",
            }, f"写语句失败原因不是权限拒绝：{write_error.type.__name__}"
    finally:
        await pool.close()
