"""Run paired context and memory cases on the production dual-path Runtime."""

import argparse
import asyncio
import hashlib
import json
import logging
import math
import re
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch
from uuid import uuid4

import asyncpg
from loguru import logger
from openai import AsyncOpenAI

from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
from contracts.agent_runtime import AgentRuntimeRequest
from contracts.memory import (
    MEMORY_EMBEDDING_DIMENSIONS, MEMORY_EMBEDDING_MODEL, MEMORY_EMBEDDING_VERSION, MemorySearchRequest,
)
from evals.run_text_qa import CappedSdk, NoDatabase, configuration, public_result, request_for
from services.memory_embedding_service import MemoryEmbeddingResult
from services.memory_search_service import MemorySearchService
from services.runtime_context_repository import (
    MainRuntimeContext, RuntimeContext, RuntimeMessage, RuntimeOverviewSummary, RuntimePinnedMemory, RuntimeTurn,
)

CASE_FILE = Path(__file__).parent / "cases" / "context_memory_v1.json"
OVERVIEW_MARKER = "评测总览青桥"
BLOCKED_MARKERS = ("他人事件琥鲸", "他人摘要鸦桥", "另科学习旧楠", "超额档案覆舟")

FIXTURE_SCHEMA = """
CREATE EXTENSION IF NOT EXISTS vector;
CREATE TEMP TABLE conversations (
    id uuid PRIMARY KEY, user_id uuid, subject text, education_stage text, deleted_at timestamptz
);
CREATE TEMP TABLE side_threads (id uuid PRIMARY KEY, conversation_id uuid, deleted_at timestamptz);
CREATE TEMP TABLE learning_events (
    id uuid PRIMARY KEY, user_id uuid, subject text, education_stage text, status text,
    summary text, confidence float, source_type text, source_id uuid, conversation_id uuid,
    source_agent_run_id uuid, occurred_at timestamptz, knowledge_point_key text, knowledge_point_id uuid,
    embedding_model text, embedding_version text, embedding vector(1024)
);
CREATE TEMP TABLE context_summaries (
    id uuid PRIMARY KEY, scope_type text, conversation_id uuid, side_thread_id uuid, start_position bigint,
    end_position bigint, content text, updated_at timestamptz, summary_type text,
    embedding_model text, embedding_version text, embedding vector(1024)
);
"""


def vector(score):
    return (score, math.sqrt(1 - score**2), *((0.0,) * (MEMORY_EMBEDDING_DIMENSIONS - 2)))


class FixedQueryEmbedding:
    async def embed_query(self, _query):
        return MemoryEmbeddingResult(
            vector=vector(1.0), model=MEMORY_EMBEDDING_MODEL, version=MEMORY_EMBEDDING_VERSION,
            dimensions=MEMORY_EMBEDDING_DIMENSIONS,
        )


def build_items(cases):
    items, contexts = [], {}
    now = datetime.now(UTC)
    for case in cases:
        owner = uuid4()
        for condition in ("provided", "withheld"):
            provided = condition == "provided"
            raw = request_for(case, None).model_dump(mode="json")
            raw["user"]["id"] = str(owner)
            raw["message"]["sequence_number"] = raw["context_policy"]["before_sequence"] = 23
            if case["group"] == "retrieval" and provided:
                raw["memory_search_mode"] = "force"
            request = AgentRuntimeRequest.model_validate(raw)
            history, pin = (), None
            if provided and case["group"] == "history":
                history = (RuntimeTurn(
                    user_message=RuntimeMessage(uuid4(), 21, "user", case["history_question"], "completed", now),
                    assistant_message=RuntimeMessage(uuid4(), 22, "assistant", case["context_text"], "completed", now),
                ),)
            if provided and case["group"] == "pin":
                pin = RuntimePinnedMemory(
                    id=uuid4(), conversation_id=request.conversation.id, message_id=uuid4(),
                    message_version=1, message_content=case["context_text"], version=1, message_sequence_number=2,
                )
            contexts[request.run_id] = RuntimeContext(main=MainRuntimeContext(
                history=history, pin=pin, overview=RuntimeOverviewSummary("overview", 1, 10, OVERVIEW_MARKER, 1, 1),
            ))
            items.append((case, condition, request))
    return items, contexts


class FixtureContexts:
    def __init__(self, contexts):
        self.contexts = contexts

    async def load(self, request):
        return self.contexts[request.run_id]


def vector_text(score):
    return json.dumps(vector(score), separators=(",", ":"))


async def seed_search_rows(database, items):
    await database.execute(FIXTURE_SCHEMA)
    for case, condition, request in items:
        if case["group"] != "retrieval" or condition != "provided":
            continue
        owner, stranger = request.user.id, uuid4()
        subject, stage = case["subject"], case["stage"]
        other_subject = "physics" if subject == "math" else "math"
        old, foreign, wrong_subject = uuid4(), uuid4(), uuid4()
        await database.executemany("INSERT INTO conversations VALUES ($1,$2,$3,$4,NULL)", (
            (old, owner, subject, stage), (foreign, stranger, subject, stage),
            (wrong_subject, owner, other_subject, stage),
        ))
        event_rows = [
            (old, owner, subject, case["context_text"], 0.95),
            (old, owner, subject, "同科档案乙：学生此前曾检查量纲。", 0.84),
            (old, owner, subject, "同科档案丁：学生每次读题会先写已知条件。", 0.66),
            (old, owner, subject, "同科档案戊：这位学生有时用草稿画辅助图。", 0.55),
            (old, owner, subject, BLOCKED_MARKERS[3], 0.44),
            (foreign, stranger, subject, BLOCKED_MARKERS[0], 0.99),
            (wrong_subject, owner, other_subject, BLOCKED_MARKERS[2], 0.98),
        ]
        await database.executemany("""INSERT INTO learning_events (
            id, user_id, subject, education_stage, status, summary, confidence, source_type,
            source_id, conversation_id, occurred_at, embedding_model, embedding_version, embedding
        ) VALUES ($1,$2,$3,$4,'active',$5,0.8,'main',$6,$7,now(),$8,$9,$10::text::vector)""", [
            (uuid4(), user, row_subject, stage, content, uuid4(), conversation,
             MEMORY_EMBEDDING_MODEL, MEMORY_EMBEDDING_VERSION, vector_text(score))
            for conversation, user, row_subject, content, score in event_rows
        ])
        await database.executemany("""INSERT INTO context_summaries (
            id, scope_type, conversation_id, start_position, end_position, content,
            updated_at, summary_type, embedding_model, embedding_version, embedding
        ) VALUES ($1,'main',$2,1,3,$3,now(),'segment',$4,$5,$6::text::vector)""", [
            (uuid4(), conversation, content, MEMORY_EMBEDDING_MODEL, MEMORY_EMBEDDING_VERSION, vector_text(score))
            for conversation, content, score in (
                (old, "同科档案丙：上次学习使用了符号编号。", 0.76), (foreign, BLOCKED_MARKERS[1], 0.995),
            )
        ])


class MarkerSdk(CappedSdk):
    def with_options(self, **options):
        return MarkerSdk(self.client.with_options(**options), self.counter, self.limit)

    async def create(self, **kwargs):
        messages = kwargs["messages"]
        text = "\n".join(item["content"] for item in messages if isinstance(item["content"], str))
        systems = "\n".join(item["content"] for item in messages if item["role"] == "system")
        roles = (("任务分类器", "classifier"), ("简单路径生成器", "simple_generator"),
                 ("受控运行中的解题助手", "solver"), ("受控运行中的独立核查者", "checker"))
        role = next((role for token, role in roles if token in systems), "other")
        seen = [marker for marker in self.counter.markers if marker in text]
        source_roles = [item["role"] for item in messages if item["content"] in self.counter.history_text]
        self.counter.trace.append({"role": role, "markers": seen, "history_source_roles": source_roles,
                                   "sent": self.counter.calls < self.limit})
        return await super().create(**kwargs)


async def evaluate_case(factory, case, condition, request, counter, append):
    counter.trace = []
    counter.markers = (case["marker"], OVERVIEW_MARKER, *BLOCKED_MARKERS, "同科档案乙", "同科档案丙", "同科档案丁", "同科档案戊")
    counter.history_text = (case["history_question"], case["context_text"]) if case["group"] == "history" else ()
    row = {"case_id": case["id"], "group": case["group"], "condition": condition,
           "run_id": str(request.run_id), "answer_mode": request.answer_mode, "memory_search_mode": request.memory_search_mode}
    append({**row, "state": "started"})
    searches = []
    real_search = MemorySearchService.search

    async def record_search(service, search_request):
        response = await real_search(service, search_request)
        searches.append({
            "limit": search_request.limit, "request_owner_matches": search_request.user_id == request.user.id,
            "candidates": [candidate.model_dump(mode="json") for candidate in response.candidates],
        })
        return response

    before, start = counter.calls, time.monotonic()
    session = factory.begin(request)
    try:
        prepared = await session.prepare_context()
        session.bind_authorized_context(prepared)
        with patch.object(MemorySearchService, "search", record_search):
            result = await session.run(on_step=lambda _step: None)
        row.update(public_result(result))
        if hasattr(result, "source_role"):
            row["source_role"] = result.source_role
    except Exception as error:
        row.update(kind="error", error_type=type(error).__name__)
        if isinstance(code := getattr(error, "code", None), str) and re.fullmatch(r"[a-z0-9_]+", code):
            row["error_code"] = code
    finally:
        close = await session.aclose("runtime_error" if row.get("kind") == "error" else "completed", 5.0)
        row.update(state="finished", close_complete=close.complete, trace=counter.trace, searches=searches,
                   sdk_sends=counter.calls-before, elapsed_seconds=round(time.monotonic()-start, 2))
        append(row)
    print(case["id"], condition, row["kind"], row["sdk_sends"], flush=True)
    return row


async def run(settings, snapshot, items, contexts, args, append):
    database = None
    try:
        embedding = None
        if args.pg_port is not None:
            database = await asyncpg.connect(host="127.0.0.1", port=args.pg_port, user="polaris_eval", database="postgres")
            await seed_search_rows(database, items)
            embedding = FixedQueryEmbedding()
        if not args.live:
            for case, _, request in items:
                if request.memory_search_mode != "force":
                    continue
                service = MemorySearchService(database, embedding)
                response = await service.search(MemorySearchRequest(
                    user_id=request.user.id, query=case["question"], limit=5, subject=case["subject"], education_stage=case["stage"],
                ))
                summaries = [c.summary for c in response.candidates]
                assert len(summaries) == 5 and summaries[0] == case["context_text"]
                assert all(not any(marker in text for marker in BLOCKED_MARKERS) for text in summaries)
            scope = " and real pgvector scope" if database is not None else ""
            print(f"READY: {len(items)} requests{scope} verified")
            return
        counter = SimpleNamespace(calls=0, trace=[], markers=())
        async with AsyncOpenAI(api_key=settings.model_api_key.get_secret_value(),
                               base_url=str(settings.model_base_url), max_retries=0) as client:
            factory = RuntimeDualPathAssembly(
                enabled=True, snapshot=snapshot, sdk_client=MarkerSdk(client, counter, args.max_calls),
                context_repository=FixtureContexts(contexts), database_pool=database if database is not None else NoDatabase(),
                embedding_service=embedding,
                memory_embedding_timeout_seconds=2.0, vision_service=None, runtime_settings=settings,
            ).build_factory()
            try:
                for case, condition, request in items:
                    if counter.calls >= args.max_calls:
                        break
                    row = await evaluate_case(factory, case, condition, request, counter, append)
                    if not row["close_complete"] or row.get("error_code") in {
                        "model_transport_authentication", "model_transport_permission", "model_transport_connection",
                    }:
                        break
            finally:
                await factory.close(timeout_seconds=5.0)
        print(f"BATCH_SDK_SENDS={counter.calls}")
    finally:
        if database is not None:
            await database.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--pg-port", type=int, help="Dedicated localhost eval PostgreSQL cluster for retrieval cases.")
    parser.add_argument("--case", action="append")
    parser.add_argument("--report", type=Path)
    parser.add_argument("--max-calls", type=int, default=54)
    parser.add_argument("--live", action="store_true")
    args = parser.parse_args()
    if args.max_calls < 1 or (args.live and args.report is None):
        parser.error("positive cap and fresh report path are required")
    logger.remove()
    logging.disable(logging.CRITICAL)
    try:
        raw = CASE_FILE.read_bytes()
        data = json.loads(raw)
        cases = [case for case in data["cases"] if not args.case or case["id"] in args.case]
        if args.case and {case["id"] for case in cases} != set(args.case):
            parser.error("unknown context case ID")
        if any(case["group"] == "retrieval" for case in cases) and args.pg_port is None:
            parser.error("retrieval cases require a dedicated fixture PostgreSQL port")
        items, contexts = build_items(cases)
        settings, snapshot = configuration(args.env_file)
        if not args.live:
            asyncio.run(run(settings, snapshot, items, contexts, args, lambda _: None))
            return 0
        with args.report.open("x", encoding="utf-8") as report:
            def append(row):
                report.write(json.dumps(row, ensure_ascii=False) + "\n")
                report.flush()

            append({"version": data["version"], "fixture_sha256": hashlib.sha256(raw).hexdigest(), "max_calls": args.max_calls})
            asyncio.run(run(settings, snapshot, items, contexts, args, append))
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
