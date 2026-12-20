"""Check textbook data and the bound Runtime retrieval tool without network calls."""

import argparse
import asyncio
import hashlib
import json
import sqlite3
from collections import Counter
from contextlib import closing
from pathlib import Path
from types import SimpleNamespace

from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
from agent.dual_path.types import ToolCallIntent
from evals.run_text_qa import CappedSdk, IsolatedContextRepository, NoDatabase, configuration, request_for
from scripts.text_chunker import chunk_markdown_file
from services.runtime_dependencies import RuntimeDependencyFactory


AGENT_ROOT = Path(__file__).resolve().parents[1]
PROBES = (
    ("R01", "概念与方法讲解", "请解释二元一次方程组的消元法。", ("二元一次方程组", "消元")),
    ("R02", "结合教材出题", "结合教材出一道三角形全等的判定练习。", ("三角形", "全等", "判定")),
    ("R03", "明确要求查教材", "请查教材，告诉我三角形的内角和。", ("三角形", "内角和")),
)


def source_index_facts(source: Path, index: Path):
    chunks = chunk_markdown_file(str(source))
    # The legacy local index is evidence. Open its checkpointed SQLite copy read-only.
    if index.with_name(index.name + "-wal").exists():
        raise ValueError("index_has_active_wal")
    with closing(sqlite3.connect(index.as_uri() + "?mode=ro&immutable=1", uri=True)) as db:
        documents = db.execute(
            "SELECT string_value FROM embedding_metadata WHERE key = 'chroma:document'"
        ).fetchall()
        dimension_counts = db.execute(
            "SELECT dimension, COUNT(*) FROM collections GROUP BY dimension ORDER BY dimension"
        ).fetchall()
    source_texts = [chunk.page_content for chunk in chunks]
    stored_texts = [text for (text,) in documents]
    return {
        "source_chunks": len(source_texts),
        "indexed_documents": len(stored_texts),
        "document_multiset_matches": Counter(source_texts) == Counter(stored_texts),
        "source_sha256": hashlib.sha256(source.read_bytes()).hexdigest(),
        "collection_dimensions": [{"dimension": dimension, "collections": count}
                                  for dimension, count in dimension_counts],
        "literal_term_checks": [
            {"case_id": case_id, "chunks_with_all_terms": sum(all(term in text for term in terms)
                                                              for text in stored_texts)}
            for case_id, _, _, terms in PROBES
        ],
    }


async def probe_tool(runtime, snapshot):
    counter = SimpleNamespace(calls=0)
    factory = RuntimeDualPathAssembly(
        enabled=True, snapshot=snapshot,
        sdk_client=CappedSdk(SimpleNamespace(with_options=lambda **_: None), counter, 0),
        context_repository=IsolatedContextRepository(), database_pool=NoDatabase(),
        embedding_service=None, memory_embedding_timeout_seconds=2.0,
        vision_service=None, runtime_settings=runtime,
    ).build_factory()
    results = []
    try:
        for case_id, intent, query, _ in PROBES:
            request = request_for({
                "subject": "math", "stage": "middle", "answer_mode": "deep", "question": query,
            }, guidance=None)
            session = factory.begin(request)
            try:
                session.bind_authorized_context(await session.prepare_context())
                executor = session.runtime_objects.executor
                # Force the retrieval action to isolate admission from the model's intent choice.
                observation = await executor.execute(
                    ToolCallIntent(tool_name="course_search", arguments={"query": query}), purpose="work",
                )
                results.append({
                    "case_id": case_id, "intent": intent, "query": query, "forced_tool_call": True,
                    "authorized_courses": len(executor._context.authorized_course_ids),
                    "retriever_wired": executor._dependencies.course_search_dependency is not None,
                    "status": observation.status, "code": observation.code,
                    "tool_calls_started": session.budget.snapshot().tool_calls_started,
                })
            finally:
                await session.aclose("completed", 5.0)
    finally:
        await factory.close(timeout_seconds=5.0)
    return {"model_requests": counter.calls, "probes": results}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", required=True, type=Path)
    parser.add_argument("--report", required=True, type=Path)
    args = parser.parse_args()

    runtime, snapshot = configuration(args.env_file)
    # A live embedding credential is unnecessary for this readiness check.
    _, rag_status = RuntimeDependencyFactory(runtime)._build_rag({})
    report = {
        "configured_rag_enabled": runtime.rag_enabled,
        "legacy_rag_probe_status_without_credentials": rag_status,
        "dual_path_enabled": snapshot.enabled,
        "data": source_index_facts(AGENT_ROOT / "data/七下/full_math_book.md",
                                   AGENT_ROOT / "db/chroma_math_db/chroma.sqlite3"),
        **asyncio.run(probe_tool(runtime, snapshot)),
    }
    with args.report.open("x", encoding="utf-8") as stream:
        json.dump(report, stream, ensure_ascii=False, indent=2)
        stream.write("\n")
    print(json.dumps(report, ensure_ascii=False))


if __name__ == "__main__":
    main()
