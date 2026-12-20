"""Replay fixed first drafts through the production Checker and revision loop."""

import argparse
import asyncio
import hashlib
import json
import logging
import re
import time
from dataclasses import asdict
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from loguru import logger
from openai import AsyncOpenAI

from agent.dual_path.agent_loop_prompt import AGENT_LOOP_PROMPT_VERSION
from agent.dual_path.checker_prompt import CHECKER_PROMPT_VERSION
from agent.dual_path.revision_controller import (
    ControllerClarification, ControllerRelease, RevisionController, is_issued_release,
)
from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
from agent.dual_path.types import SubmitCandidateAction
from evals.run_text_qa import CappedSdk, IsolatedContextRepository, NoDatabase, configuration, request_for

CASE_FILE = Path(__file__).parent / "cases" / "checker_v1.json"


def seed_action(case):
    return SubmitCandidateAction.model_validate({
        "kind": "submit_candidate",
        "candidate": {"content": case["draft"], "calculation_checks": case.get("calculation_checks", [])},
    }).model_dump(mode="json")


class DraftSdk(CappedSdk):
    """Substitute the initial Solver response only, then send actual model requests."""

    def with_options(self, **options):
        return DraftSdk(self.client.with_options(**options), self.counter, self.limit)

    async def create(self, **kwargs):
        systems = "\n".join(
            message["content"] for message in kwargs["messages"]
            if message["role"] == "system" and isinstance(message["content"], str)
        )
        if "你是受控运行中的解题助手" in systems:
            role = "solver"
        elif "你是受控运行中的独立核查者" in systems:
            role = "checker"
        else:
            raise RuntimeError("unexpected_checker_eval_role")
        call = {"role": role, "seed": False}
        self.counter.trace.append(call)
        if self.counter.seed is not None:
            if role != "solver":
                raise RuntimeError("checker_eval_seed_out_of_order")
            action, self.counter.seed = self.counter.seed, None
            call.update(seed=True, output=action)
            return SimpleNamespace(
                choices=[SimpleNamespace(finish_reason="stop", message=SimpleNamespace(
                    content=json.dumps(action, ensure_ascii=False), tool_calls=None, refusal=None,
                ))],
                usage=SimpleNamespace(prompt_tokens=1, completion_tokens=1, total_tokens=2),
            )
        if self.counter.calls >= self.limit:
            call["blocked_by_eval_cap"] = True
        response = await super().create(**kwargs)
        if response.choices:
            choice = response.choices[0]
            call["finish_reason"] = choice.finish_reason
            try:
                call["output"] = json.loads(choice.message.content)
            except (TypeError, ValueError):
                call["unparsed_output"] = True
        return response


async def evaluate_case(factory, case, counter, append):
    request = request_for({**case, "answer_mode": "deep"}, None)
    initial = seed_action(case)
    counter.seed, counter.trace = initial, []
    row = {"case_id": case["id"], "group": case["group"], "run_id": str(request.run_id)}
    append({**row, "state": "started"})
    checks = []
    real_check = RevisionController._check_once

    async def record_check(controller, pending):
        entry = {
            "generation": pending.candidate_generation, "candidate_id": str(pending.candidate_id),
            "candidate": pending.candidate.model_dump(mode="json"),
        }
        checks.append(entry)
        sends = counter.calls
        try:
            outcome = await real_check(controller, pending)
        finally:
            entry["sdk_sends"] = counter.calls - sends
        entry.update(decision=outcome.kind, strength=outcome.strength, deterministic=asdict(outcome.deterministic))
        if outcome.kind == "revision_required":
            entry["verification"] = outcome.verification.model_dump(mode="json")
        elif outcome.kind == "clarification_required":
            entry["clarification"] = outcome.clarification.model_dump(mode="json")
        return outcome

    before, started = counter.calls, time.monotonic()
    session = factory.begin(request)
    try:
        prepared = await session.prepare_context()
        session.bind_authorized_context(prepared)
        with patch.object(RevisionController, "_check_once", record_check):
            result = await session.run(on_step=lambda _step: None)
        if isinstance(result, ControllerRelease):
            answer = result.answer
            last = checks[-1]
            row.update(
                kind="answer", body=answer.candidate.content, generation=answer.candidate_generation,
                candidate_id=str(answer.candidate_id), check_count=result.check_count,
                revision_count=result.revision_count, release_matches_checked=(
                    is_issued_release(result.binding) and last.get("decision") == "approved"
                    and str(answer.candidate_id) == last["candidate_id"]
                    and answer.candidate_generation == last["generation"]
                    and result.binding.frozen_content == last["candidate"]["content"] == answer.candidate.content
                ),
            )
        elif isinstance(result, ControllerClarification):
            row.update(
                kind="clarification", source_role=result.source_role,
                clarification=result.clarification.model_dump(mode="json"), check_count=result.check_count,
                revision_count=result.revision_count,
            )
        else:
            raise RuntimeError("unexpected_checker_eval_result")
    except Exception as error:
        row.update(kind="error", error_type=type(error).__name__)
        if isinstance(code := getattr(error, "code", None), str) and re.fullmatch(r"[a-z0-9_]+", code):
            row["error_code"] = code
    finally:
        close = await session.aclose("runtime_error" if row.get("kind") == "error" else "completed", 5.0)
        row.update(
            state="finished", checks=checks, trace=counter.trace,
            seed_matches_first_candidate=bool(checks and checks[0]["candidate"] == initial["candidate"]),
            close_complete=close.complete, sdk_sends=counter.calls - before,
            elapsed_seconds=round(time.monotonic() - started, 2),
        )
        append(row)
    first = checks[0].get("decision") if checks else None
    print(case["id"], first or "no_decision", row["kind"], row["sdk_sends"], flush=True)
    return row


async def run(settings, snapshot, cases, cap, append):
    counter = SimpleNamespace(calls=0, seed=None, trace=[])
    async with AsyncOpenAI(api_key=settings.model_api_key.get_secret_value(),
                           base_url=str(settings.model_base_url), max_retries=0) as client:
        factory = RuntimeDualPathAssembly(
            enabled=True, snapshot=snapshot, sdk_client=DraftSdk(client, counter, cap),
            context_repository=IsolatedContextRepository(), database_pool=NoDatabase(),
            embedding_service=None, memory_embedding_timeout_seconds=2.0, vision_service=None,
            runtime_settings=settings,
        ).build_factory()
        try:
            for case in cases:
                if counter.calls >= cap:
                    break
                row = await evaluate_case(factory, case, counter, append)
                if not row["close_complete"] or row.get("error_code") in {
                    "model_transport_authentication", "model_transport_permission", "model_transport_connection",
                }:
                    break
        finally:
            await factory.close(timeout_seconds=5.0)
    print(f"BATCH_SDK_SENDS={counter.calls}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--report", type=Path)
    parser.add_argument("--case", action="append")
    parser.add_argument("--max-calls", type=int, default=60)
    parser.add_argument("--live", action="store_true")
    args = parser.parse_args()
    if args.max_calls < 1 or (args.live and args.report is None):
        parser.error("positive cap and fresh report path are required for live runs")
    logger.remove()
    logging.disable(logging.CRITICAL)
    try:
        fixture_bytes = CASE_FILE.read_bytes()
        data = json.loads(fixture_bytes)
        cases = [case for case in data["cases"] if not args.case or case["id"] in args.case]
        if args.case and set(args.case) != {case["id"] for case in cases}:
            parser.error("unknown case ID")
        for case in cases:
            seed_action(case)
            request_for({**case, "answer_mode": "deep"}, None)
        settings, snapshot = configuration(args.env_file)
        if not args.live:
            print(f"READY: {len(cases)} fixed drafts validated")
            return 0
        with args.report.open("x", encoding="utf-8") as report:
            def append(row):
                report.write(json.dumps(row, ensure_ascii=False) + "\n")
                report.flush()

            append({"version": data["version"], "fixture_sha256": hashlib.sha256(fixture_bytes).hexdigest(),
                    "max_calls": args.max_calls, "solver_prompt_version": AGENT_LOOP_PROMPT_VERSION,
                    "checker_prompt_version": CHECKER_PROMPT_VERSION})
            asyncio.run(run(settings, snapshot, cases, args.max_calls, append))
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
