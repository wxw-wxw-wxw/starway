"""Run text QA cases through the dual-path Runtime with isolated student contexts."""

import argparse
import asyncio
import json
import logging
import os
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace
from uuid import uuid4

from loguru import logger
from openai import AsyncOpenAI

from agent.dual_path.model_config import CallVersionMetadata, DualPathModelSettings
from agent.dual_path.revision_controller import ControllerClarification, ControllerRelease
from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
from agent.dual_path.simple_workflow import CheckedCandidateResult, ClarificationResult
from contracts.agent_runtime import AgentRuntimeRequest
from core.runtime_config import AgentRuntimeMemorySettings, AgentRuntimeSettings
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeContext,
    RuntimeLearningProfile,
)

CASE_FILE = Path(__file__).parent / "cases" / "text_qa_v1.json"


class CappedSdk:
    """Count actual SDK sends across all roles and retries in a batch."""

    def __init__(self, client, counter, limit):
        self.client = client
        self.counter = counter
        self.limit = limit
        self.chat = SimpleNamespace(completions=self)

    def with_options(self, **options):
        return CappedSdk(self.client.with_options(**options), self.counter, self.limit)

    async def create(self, **kwargs):
        if self.counter.calls >= self.limit:
            raise RuntimeError("eval_sdk_send_limit")
        self.counter.calls += 1
        return await self.client.chat.completions.create(**kwargs)


class IsolatedContextRepository:
    def __init__(self):
        self.guidance = None

    async def load(self, request):
        profile = None
        if self.guidance is not None:
            profile = RuntimeLearningProfile(
                user_id=request.user.id,
                education_stage=request.conversation.education_stage,
                grade_level=None,
                primary_subject=request.conversation.subject,
                learning_goal=None,
                detail_level="standard",
                guidance_mode=self.guidance,
                prefer_examples=False,
                prefer_formulas=False,
                prefer_visuals=False,
                proactive_correction=False,
                review_reminders=False,
                personalization_enabled=True,
                version=1,
            )
        return RuntimeContext(main=MainRuntimeContext(history=(), profile=profile))


class NoDatabase:
    def __getattr__(self, name):
        raise RuntimeError("eval_database_access_disabled")


def batch_cases(batch, cases):
    if batch == "style":
        return [
            (case, guidance)
            for case in cases if case.get("style_pair")
            for guidance in ("hint_first", "direct")
        ]
    return [
        (case, None) for case in cases
        if bool(case.get("calibration")) == (batch == "calibration")
    ]


def request_for(case, guidance):
    return AgentRuntimeRequest.model_validate({
        "contract_version": "1.5",
        "request_id": str(uuid4()),
        "run_id": str(uuid4()),
        "mode": "main",
        "execution_selection": "dual_path",
        "answer_mode": (
            case.get("style_answer_mode", "auto")
            if guidance is not None else case.get("answer_mode", "auto")
        ),
        "memory_search_mode": "off",
        "user": {"id": str(uuid4()), "role": "student"},
        "conversation": {
            "id": str(uuid4()), "subject": case["subject"], "education_stage": case["stage"],
        },
        "message": {"id": str(uuid4()), "sequence_number": 1, "content": case["question"]},
        "context_policy": {"before_sequence": 1, "history_turn_limit": 5, "memory_enabled": False},
        "anchor_message_id": None,
        "locale": "zh-CN",
        "deadline_at": (datetime.now(UTC) + timedelta(seconds=540)).isoformat(),
    })


def public_result(result):
    if isinstance(result, CheckedCandidateResult):
        return {"kind": "answer", "path": "simple_workflow", "body": result.candidate.content}
    if isinstance(result, ControllerRelease):
        return {
            "kind": "answer", "path": "agent", "body": result.answer.candidate.content,
            "upgraded": result.answer.upgraded_from_simple,
            "revisions": result.revision_count,
        }
    if isinstance(result, (ClarificationResult, ControllerClarification)):
        return {"kind": "clarification", "body": result.clarification.question}
    raise RuntimeError("unexpected_eval_result")


def configuration(env_file):
    # Docker uses a raw env_file. Read values literally and keep them in memory.
    values = dict(os.environ)
    for line in env_file.read_text(encoding="utf-8-sig").splitlines():
        if line.strip() and not line.lstrip().startswith("#"):
            key, value = line.split("=", 1)
            values[key.strip()] = value
    runtime = AgentRuntimeSettings.from_environment(values)
    if runtime.model_api_key is None or runtime.model_base_url is None:
        raise RuntimeError("eval_model_configuration_missing")
    memory = AgentRuntimeMemorySettings.from_environment(values)
    snapshot = DualPathModelSettings.from_environment(
        environment=values, runtime_settings=runtime, runtime_memory_settings=memory,
        versions=CallVersionMetadata("text-qa-v1", "assembly-prompts", "assembly-schemas"),
    ).freeze()
    if not snapshot.enabled:
        raise RuntimeError("eval_dual_path_disabled")
    return runtime, snapshot


async def run_batch(runtime, snapshot, cases, max_calls, append):
    counter = SimpleNamespace(calls=0)
    contexts = IsolatedContextRepository()
    async with AsyncOpenAI(
        api_key=runtime.model_api_key.get_secret_value(),
        base_url=str(runtime.model_base_url), max_retries=0,
    ) as client:
        factory = RuntimeDualPathAssembly(
            enabled=True, snapshot=snapshot, sdk_client=CappedSdk(client, counter, max_calls),
            context_repository=contexts, database_pool=NoDatabase(), embedding_service=None,
            memory_embedding_timeout_seconds=2.0, vision_service=None, runtime_settings=runtime,
        ).build_factory()
        try:
            for case, guidance in cases:
                if counter.calls >= max_calls:
                    break
                contexts.guidance = guidance
                request = request_for(case, guidance)
                row = {
                    "case_id": case["id"], "guidance": guidance,
                    "answer_mode": request.answer_mode, "run_id": str(request.run_id),
                }
                append({**row, "state": "started"})
                start = time.monotonic()
                first_call = counter.calls
                session = factory.begin(request)
                close_reason = "runtime_error"
                result = None
                try:
                    prepared = await session.prepare_context()
                    session.bind_authorized_context(prepared)
                    result = await session.run(on_step=lambda _step: None)
                    row.update(public_result(result))
                    close_reason = "completed"
                except Exception as error:
                    row.update(kind="error", error_type=type(error).__name__)
                    code = getattr(error, "code", None)
                    if isinstance(code, str) and code.isascii() and code.replace("_", "").isalnum():
                        row["error_code"] = code
                finally:
                    budget = session.budget.snapshot()
                    call_records = (*session.call_records, *getattr(result, "call_records", ()))
                    close = await session.aclose(close_reason, 5.0)
                    row.update(
                        state="finished", sdk_sends=counter.calls - first_call,
                        charged_tokens=budget.charged_tokens,
                        usage_estimated=(
                            any(record.charge is not None and record.charge.is_estimated for record in call_records)
                            if close_reason == "completed" else None
                        ),
                        elapsed_seconds=round(time.monotonic() - start, 2),
                        close_complete=close.complete,
                    )
                    append(row)
                    print(case["id"], guidance or "baseline", row["kind"], row["sdk_sends"], flush=True)
                if not close.complete or row.get("error_code") in {
                    "model_transport_authentication", "model_transport_permission",
                    "model_transport_connection", "model_transport_unavailable",
                }:
                    break
        finally:
            await factory.close(timeout_seconds=5.0)
    return counter.calls


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--batch", choices=("calibration", "remaining", "style"), default="calibration")
    parser.add_argument("--max-calls", type=int, default=24)
    parser.add_argument("--report", type=Path)
    parser.add_argument("--live", action="store_true", help="Send requests to the configured model.")
    args = parser.parse_args()
    if args.max_calls < 1 or (args.live and args.report is None):
        parser.error("a positive cap and a fresh report path are required for a live batch")
    logger.remove()
    logging.disable(logging.CRITICAL)
    try:
        data = json.loads(CASE_FILE.read_text(encoding="utf-8"))
        cases = batch_cases(args.batch, data["cases"])
        for case, guidance in cases:
            request_for(case, guidance)
        runtime, snapshot = configuration(args.env_file)
        if not args.live:
            print(f"READY: {len(cases)} runs selected (configuration and requests validated)")
            return 0
        with args.report.open("x", encoding="utf-8") as report:
            def append(record):
                report.write(json.dumps(record, ensure_ascii=False) + "\n")
                report.flush()

            append({"version": data["version"], "batch": args.batch, "max_calls": args.max_calls})
            calls = asyncio.run(run_batch(runtime, snapshot, cases, args.max_calls, append))
            print(f"BATCH_SDK_SENDS={calls}")
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
