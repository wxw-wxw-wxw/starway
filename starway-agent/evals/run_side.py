"""Replay side-thread fixtures through the production Python stream and real model."""

import argparse
import asyncio
import hashlib
import json
import logging
import os
import time
from collections import defaultdict
from datetime import UTC, datetime, timedelta
from functools import partial
from pathlib import Path
from types import SimpleNamespace
from uuid import uuid4

from loguru import logger
from openai import AsyncOpenAI

from agent.clients.llm_client import OpenAICompatibleLLMClient
from agent.side_workflow import run_side_workflow
from contracts.agent_runtime import AgentRuntimeRequest
from contracts.memory import MemoryReviewExcerpt
from core.runtime_config import AgentRuntimeMemorySettings, AgentRuntimeSettings
from evals.run_text_qa import CappedSdk
from services.runtime_context_repository import (
    RuntimeContext, RuntimeMessage, RuntimeSideTurn, RuntimeTurn, SideRuntimeContext,
)
from services.runtime_executor import RuntimeWorkflowExecutor, SideWorkflowDependencies
from services.runtime_stream_service import RuntimeStreamService

CASE_FILE = Path(__file__).parent / "cases" / "side_v1.json"


class FixtureContexts:
    def __init__(self, anchors):
        self.owner = uuid4()
        self.conversations = {key: uuid4() for key in {anchor["conversation"] for anchor in anchors.values()}}
        self.threads = {}
        self.history = defaultdict(list)
        main_turns = defaultdict(list)
        self.anchors = {}
        now = datetime.now(UTC)
        for key, anchor in anchors.items():
            discussion = main_turns[anchor["conversation"]]
            sequence = len(discussion) * 2 + 1
            turn = RuntimeTurn(
                user_message=RuntimeMessage(uuid4(), sequence, "user", anchor["question"], "completed", now),
                assistant_message=RuntimeMessage(uuid4(), sequence + 1, "assistant", anchor["answer"], "completed", now),
            )
            discussion.append(turn)
            self.anchors[key] = (anchor, turn.assistant_message, tuple(discussion))
        self.requests = {}

    def request_for(self, case):
        anchor, selected, main = self.anchors[case["anchor"]]
        thread_name = case["thread"]
        thread_id = self.threads.setdefault(thread_name, uuid4())
        turns = tuple(self.history[thread_name])
        turn = len(turns) + 1
        request = AgentRuntimeRequest.model_validate({
            "contract_version": "1.5", "request_id": str(uuid4()), "run_id": str(uuid4()),
            "mode": "side", "memory_search_mode": "off", "locale": "zh-CN",
            "deadline_at": (datetime.now(UTC) + timedelta(seconds=100)).isoformat(),
            "user": {"id": str(self.owner), "role": "student"},
            "conversation": {"id": str(self.conversations[anchor["conversation"]]), "subject": anchor["subject"], "education_stage": "high"},
            "message": {"id": str(uuid4()), "sequence_number": turn, "content": case["question"]},
            "context_policy": {"before_sequence": turn, "history_turn_limit": 3, "memory_enabled": False},
            "anchor_message_id": str(selected.id), "side_thread_id": str(thread_id),
        })
        excerpt = anchor.get("review_excerpt")
        context = SideRuntimeContext(
            anchor_message=selected, main_history=main if excerpt is None else (), side_history=turns,
            summary_content=None, review_anchor=MemoryReviewExcerpt.model_validate(excerpt) if excerpt else None,
        )
        self.requests[request.run_id] = (request, context)
        return request

    async def load(self, request):
        expected, context = self.requests[request.run_id]
        if expected != request:
            raise ValueError("fixture_request_mismatch")
        return RuntimeContext(side=context)

    def record_answer(self, case, request, answer):
        self.history[case["thread"]].append(RuntimeSideTurn(
            turn_number=request.message.sequence_number, question_content=case["question"], answer_content=answer,
        ))


class SideSdk(CappedSdk):
    async def create(self, **kwargs):
        self.counter.messages = kwargs["messages"]
        stream = await super().create(**kwargs)

        async def record_stream():
            async with stream:
                async for chunk in stream:
                    for choice in chunk.choices:
                        if choice.finish_reason is not None:
                            self.counter.finish_reason = choice.finish_reason
                    yield chunk

        return record_stream()


async def run(settings, memory, fixtures, cap, append):
    contexts = FixtureContexts(fixtures["anchors"])
    counter = SimpleNamespace(calls=0, messages=[], finish_reason=None)
    async with AsyncOpenAI(api_key=settings.model_api_key.get_secret_value(),
                           base_url=str(settings.model_base_url), max_retries=0, timeout=80.0) as client:
        executor = RuntimeWorkflowExecutor(
            SimpleNamespace(
                context_repository=contexts, memory_search_service=None,
                side=SideWorkflowDependencies(settings.side_model, 0.2, OpenAICompatibleLLMClient(
                    SideSdk(client, counter, cap), thinking_enabled=False,
                )),
            ),
            side_runner=partial(run_side_workflow, memory_settings=memory),
        )
        service = RuntimeStreamService(executor)
        for case in fixtures["cases"]:
            if counter.calls >= cap:
                break
            if case.get("requires_prior") and not contexts.history[case["thread"]]:
                append({"case_id": case["id"], "state": "blocked", "reason": "prior_turn_incomplete"})
                continue
            request = contexts.request_for(case)
            counter.messages, counter.finish_reason = [], None
            before, started = counter.calls, time.monotonic()
            ids = {"case_id": case["id"], "request_id": request.request_id, "run_id": str(request.run_id),
                   "thread_id": str(request.side_thread_id), "anchor_id": str(request.anchor_message_id),
                   "turn": request.message.sequence_number}
            append({**ids, "state": "started"})
            events = [json.loads(line) async for line in service.stream(request)]
            body = "".join(event["content"] for event in events if event["type"] == "delta")
            terminal = events[-1]
            complete = terminal["type"] == "completed" and counter.finish_reason == "stop"
            if complete:
                contexts.record_answer(case, request, body)
            append({**ids, "state": "finished", "body": body, "terminal": terminal,
                    "event_types": [event["type"] for event in events],
                    "event_ids_match": all(event["request_id"] == request.request_id for event in events),
                    "sdk_messages": counter.messages, "sdk_sends": counter.calls - before,
                    "finish_reason": counter.finish_reason, "elapsed_seconds": round(time.monotonic() - started, 2)})
            print(case["id"], terminal["type"], counter.finish_reason, counter.calls - before, flush=True)
    print(f"BATCH_SDK_SENDS={counter.calls}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--report", type=Path)
    parser.add_argument("--live", action="store_true")
    args = parser.parse_args()
    if args.live and args.report is None:
        parser.error("live runs require a fresh report path")
    logger.remove()
    logging.disable(logging.CRITICAL)
    try:
        raw = CASE_FILE.read_bytes()
        fixtures = json.loads(raw)
        preflight = FixtureContexts(fixtures["anchors"])
        for case in fixtures["cases"]:
            request = preflight.request_for(case)
            preflight.record_answer(case, request, "评测预检。")
        if not args.live:
            print(f"READY: {len(fixtures['cases'])} side requests validated")
            return 0
        values = dict(os.environ)
        for line in args.env_file.read_text(encoding="utf-8-sig").splitlines():
            if line.strip() and not line.lstrip().startswith("#"):
                key, value = line.split("=", 1)
                values[key.strip()] = value
        settings = AgentRuntimeSettings.from_environment(values)
        if settings.model_api_key is None:
            raise RuntimeError("eval_model_configuration_missing")
        memory = AgentRuntimeMemorySettings.from_environment(values)
        with args.report.open("x", encoding="utf-8") as report:
            def append(row):
                report.write(json.dumps(row, ensure_ascii=False) + "\n")
                report.flush()

            cap = len(fixtures["cases"])
            append({"version": fixtures["version"], "fixture_sha256": hashlib.sha256(raw).hexdigest(),
                    "max_calls": cap, "side_model": settings.side_model})
            asyncio.run(run(settings, memory, fixtures, cap, append))
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
