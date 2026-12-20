"""Evaluate review generation and grading with fixed synthetic contexts."""

import argparse
import asyncio
import hashlib
import json
import logging
import os
from collections import Counter
from datetime import UTC, datetime, timedelta
from pathlib import Path
from uuid import NAMESPACE_URL, uuid5

from agent.review.clients import (
    OpenAIReviewModelClient,
    ReviewModelError,
    build_review_model_client,
    parse_review_model_json,
)
from agent.review.evaluate_workflow import ensure_review_evaluation_ready, run_review_evaluation_workflow
from agent.review.generate_workflow import run_review_generation_workflow, select_review_question_requirement
from agent.review.schemas import ReviewGenerationOutput
from contracts.agent_runtime import AgentRuntimeRequest
from core.runtime_config import AgentRuntimeSettings
from evals.run_learning_event import RecordingSdk
from services.review_context_repository import (
    ReviewCompletedItem,
    ReviewContext,
    ReviewEventSummary,
    ReviewKnowledgePoint,
    ReviewPlanContext,
    ReviewSessionContext,
    ReviewTargetItem,
)


FIXTURE = Path(__file__).parent / "cases" / "review_v1.json"
FIXTURE_TIME = datetime(2026, 12, 6, tzinfo=UTC)


class ReplayFirstCandidate:
    """Use the baseline candidate once so the Checker sees the original defect."""

    def __init__(self, model_client, candidate, case_id, append):
        self._model_client = model_client
        self._candidate = candidate
        self._case_id = case_id
        self._append = append

    async def complete_structured(self, *, schema, **kwargs):
        if schema is ReviewGenerationOutput and self._candidate is not None:
            candidate, self._candidate = self._candidate, None
            self._append({"case_id": self._case_id, "state": "replayed_candidate",
                          "output": candidate.model_dump(mode="json")})
            return candidate
        return await self._model_client.complete_structured(schema=schema, **kwargs)


def make_case(case, fixture, mode):
    def fixture_id(name):
        return uuid5(NAMESPACE_URL, f"starway/evals/review/v1/{case['id']}/{name}")

    generation = mode == "review_generate"
    task = case if generation else fixture["grading_tasks"][case["task"]]
    point = fixture["knowledge_points"][task["point"]]
    stage = task.get("stage", 1)
    previous = task.get("previous")
    history = (ReviewCompletedItem(**previous),) if previous else ()
    ordinal = len(history) + 1
    grading_fields = {} if generation else {
        "question_content": task["question"],
        "standard_answer": task["standard_answer"],
        "grading_rules": {"version": 1, "items": [
            {"criterion": description, "points": points} for description, points in task["criteria"]
        ]},
        "student_answer": case["answer"],
    }
    request = AgentRuntimeRequest.model_validate({
        "contract_version": "1.5", "request_id": f"review-v1-{case['id']}", "run_id": fixture_id("run"),
        "mode": mode, "user": {"id": fixture_id("student"), "role": "student"},
        "conversation": {"id": fixture_id("conversation"), "subject": point["subject"],
                         "education_stage": point["education_stage"]},
        "anchor_message_id": None, "review_session_id": fixture_id("session"), "review_item_id": fixture_id("item"),
        "locale": "zh-CN", "deadline_at": datetime.now(UTC) + timedelta(minutes=5),
    })
    context = ReviewContext(
        system_rules=(),
        knowledge_point=ReviewKnowledgePoint(
            fixture_id("knowledge-point"), point["key"], point["name"],
            point["subject"], point["education_stage"], "catalog", "canonical",
        ),
        plan=ReviewPlanContext(fixture_id("plan"), stage, "active", FIXTURE_TIME, None),
        session=ReviewSessionContext(
            request.review_session_id, "generating" if generation else "evaluating",
            stage, ordinal - 1 if generation else ordinal, request.conversation.id, fixture_id("plan"),
        ),
        target_item=ReviewTargetItem(
            id=request.review_item_id, ordinal=ordinal, difficulty=task["difficulty"],
            status="pending_generation" if generation else "pending_evaluation", **grading_fields,
        ),
        profile=None,
        learning_events=(ReviewEventSummary(
            fixture_id("learning-event"), point["evidence"], "mistake", "negative", "medium",
            "main", None, FIXTURE_TIME,
        ),) if generation else (),
        source_excerpts=(), completed_items=history,
    )
    if generation:
        select_review_question_requirement(context)
    else:
        ensure_review_evaluation_ready(context)
    return case, request, context


async def run(settings, cases, append, replay_candidates=None):
    client = build_review_model_client(
        api_key=settings.model_api_key.get_secret_value(), base_url=settings.model_base_url,
        connect_timeout_seconds=settings.review_connect_timeout_seconds,
        first_byte_timeout_seconds=settings.review_first_byte_timeout_seconds,
    )
    async with client:
        for case, request, context in cases:
            row = {"case_id": case["id"], "mode": request.mode, "fixture": case,
                   "runtime_request": request.model_dump(mode="json")}
            append({**row, "state": "started"})
            sdk = RecordingSdk(client, case["id"], append)
            model_client = OpenAIReviewModelClient(sdk)
            if replay_candidates is not None:
                model_client = ReplayFirstCandidate(model_client, replay_candidates[case["id"]], case["id"], append)
            generation = request.mode == "review_generate"
            workflow = run_review_generation_workflow if generation else run_review_evaluation_workflow
            try:
                result = await workflow(
                    request=request, context=context, model_client=model_client,
                    model=settings.review_generation_model if generation else settings.review_evaluation_model,
                    timeout_seconds=(settings.review_generation_timeout_seconds if generation
                                     else settings.review_evaluation_timeout_seconds),
                )
            except ReviewModelError as error:
                failure = {"code": error.code, "cause_type": type(error.__cause__).__name__,
                           "safe_message": error.safe_message}
                cause = error.__cause__
                if isinstance(cause, json.JSONDecodeError):
                    failure["json_error"] = {"message": cause.msg, "line": cause.lineno, "column": cause.colno}
                elif type(cause) is ValueError and str(cause).startswith("复习输出结构不匹配："):
                    failure["validation_errors"] = str(cause)
                append({**row, "state": "failed", **failure})
                print(case["id"], error.code, flush=True)
                continue
            output = result.output.model_dump(mode="json")
            append({**row, "state": "finished", "output": output})
            print(case["id"], output["difficulty"] if generation else output["result"], flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--live", action="store_true")
    parser.add_argument("--env-file", type=Path)
    parser.add_argument("--report", type=Path)
    parser.add_argument("--case", action="append", metavar="ID", help="Select one or more case IDs.")
    parser.add_argument("--replay-generation", type=Path, metavar="BASELINE_JSONL",
                        help="Run the Checker against the six original generation candidates.")
    args = parser.parse_args()
    if args.live and (args.env_file is None or args.report is None):
        parser.error("live runs require an environment and a fresh report path")

    raw = FIXTURE.read_bytes()
    fixture = json.loads(raw)
    cases = [make_case(case, fixture, "review_generate") for case in fixture["generation"]]
    cases.extend(make_case(case, fixture, "review_evaluate") for case in fixture["evaluation"])
    generation = Counter((case["point"], case["difficulty"]) for case in fixture["generation"])
    evaluation = Counter(case["expected"] for case in fixture["evaluation"])
    if len(generation) != 6 or set(generation.values()) != {1} or evaluation != {
        "passed": 3, "partial": 3, "failed": 2,
    } or len({case["id"] for case, _, _ in cases}) != 14:
        raise ValueError("unexpected review fixture composition")

    fixture_hash = hashlib.sha256(raw).hexdigest()
    replay_candidates = None
    if args.replay_generation is not None:
        cases = [entry for entry in cases if entry[1].mode == "review_generate"]
    if args.case:
        unknown = set(args.case) - {case["id"] for case, _, _ in cases}
        if unknown:
            parser.error(f"unknown or ineligible cases: {', '.join(sorted(unknown))}")
        cases = [entry for entry in cases if entry[0]["id"] in args.case]
    if args.replay_generation is not None:
        rows = [json.loads(line) for line in args.replay_generation.read_text(encoding="utf-8").splitlines()]
        if rows[0]["fixture_sha256"] != fixture_hash:
            raise ValueError("baseline fixture hash mismatch")
        raw_outputs = {row["case_id"]: row["choices"][0]["content"]
                       for row in rows if row.get("state") == "sdk_response"}
        replay_candidates = {
            case["id"]: parse_review_model_json(raw_outputs[case["id"]], ReviewGenerationOutput)
            for case, _, _ in cases
        }
    if not args.live:
        print(f"READY: {len(cases)} review cases validated")
        return 0

    logging.disable(logging.CRITICAL)
    try:
        values = dict(os.environ)
        for line in args.env_file.read_text(encoding="utf-8-sig").splitlines():
            if line.strip() and not line.lstrip().startswith("#"):
                key, value = line.split("=", 1)
                values[key.strip()] = value
        settings = AgentRuntimeSettings.from_environment(values)
        if settings.model_api_key is None:
            raise ValueError("eval_model_configuration_missing")
        with args.report.open("x", encoding="utf-8") as report:
            def append(row):
                report.write(json.dumps(row, ensure_ascii=False) + "\n")
                report.flush()

            generation_calls = 3 if replay_candidates is not None else 4
            max_calls = sum(generation_calls if request.mode == "review_generate" else 1
                            for _, request, _ in cases)
            append({"version": fixture["version"], "trace_schema_version": 2,
                    "fixture_sha256": fixture_hash, "max_calls": max_calls,
                    "replayed_generation": replay_candidates is not None,
                    "generation_model": settings.review_generation_model,
                    "evaluation_model": settings.review_evaluation_model})
            asyncio.run(run(settings, cases, append, replay_candidates))
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
