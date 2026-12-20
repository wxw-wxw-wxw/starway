"""Evaluate the production learning-event extractor on fixed synthetic turns."""

import argparse
import asyncio
import hashlib
import json
import logging
import os
from collections import Counter
from pathlib import Path
from time import monotonic
from types import SimpleNamespace
from uuid import NAMESPACE_URL, uuid5

from openai import AsyncOpenAI
from pydantic import ValidationError

from contracts.learning_event import LearningEventExtractionRequest
from core.runtime_config import AgentRuntimeSettings
from services.learning_event_extractor import (
    LearningEventExtractionError,
    LearningEventExtractor,
    OpenAILearningEventModel,
)


FIXTURE = Path(__file__).parent / "cases" / "learning_event_v1.json"


class RecordingSdk:
    """Persist synthetic eval traffic before the extractor validates the response."""

    def __init__(self, client, case_id, append):
        self._client = client
        self._case_id = case_id
        self._append = append
        self.chat = SimpleNamespace(completions=self)

    async def create(self, **kwargs):
        request = {
            key: kwargs[key]
            for key in ("model", "temperature", "max_tokens", "response_format", "messages", "extra_body")
            if key in kwargs
        }
        self._record("sdk_request", **request)
        started = monotonic()
        try:
            response = await self._client.chat.completions.create(**kwargs)
        except Exception as error:
            self._record(
                "sdk_error", error_type=type(error).__name__,
                http_status=getattr(error, "status_code", None),
                provider_request_id=getattr(error, "request_id", None),
                elapsed_ms=round((monotonic() - started) * 1000),
            )
            raise
        self._record(
            "sdk_response", provider_request_id=response._request_id,
            completion_id=response.id, model=response.model,
            choices=[
                {"index": choice.index, "finish_reason": choice.finish_reason,
                 "content": choice.message.content}
                for choice in response.choices
            ],
            usage=response.usage.model_dump(mode="json", exclude_none=True) if response.usage else None,
            elapsed_ms=round((monotonic() - started) * 1000),
        )
        return response

    def _record(self, state, **fields):
        self._append({"case_id": self._case_id, "state": state, **fields})


def make_request(case):
    data = {key: value for key, value in case.items()
            if key in {"subject", "question", "answer", "anchor_question", "anchor_answer"}}
    data["source"] = {
        key: uuid5(NAMESPACE_URL, f"starway/evals/learning-event/v1/{case['id']}/{key}")
        for key in ("user_id", "conversation_id", "agent_run_id", "source_id")
    }
    data["source"]["source_type"] = case["source_type"]
    return LearningEventExtractionRequest(education_stage="high", **data)


async def run(settings, cases, append):
    async with AsyncOpenAI(
        api_key=settings.model_api_key.get_secret_value(),
        base_url=str(settings.model_base_url),
        max_retries=0,
        timeout=75.0,
    ) as client:
        for case, request in cases:
            sdk = RecordingSdk(client, case["id"], append)
            extractor = LearningEventExtractor(
                model=OpenAILearningEventModel(sdk), model_name=settings.main_model,
            )
            row = {"case_id": case["id"], "group": case["group"],
                   "expected": case["expected"], "request": request.model_dump(mode="json")}
            append({"case_id": case["id"], "state": "started"})
            try:
                response = await extractor.extract(request)
            except LearningEventExtractionError as error:
                cause = error.__cause__
                if isinstance(cause, ValidationError):
                    row["validation_errors"] = [
                        {"field": item["loc"], "type": item["type"]}
                        for item in cause.errors(
                            include_input=False, include_context=False, include_url=False,
                        )
                    ]
                elif isinstance(cause, json.JSONDecodeError):
                    row["json_error"] = {"message": cause.msg, "line": cause.lineno, "column": cause.colno}
                elif isinstance(cause, ValueError):
                    row["contract_error"] = str(cause)
                append({**row, "state": "failed", "error_kind": str(error),
                        "cause_type": type(cause).__name__,
                        "http_status": getattr(cause, "status_code", None)})
                print(case["id"], "failed", flush=True)
                continue
            append({**row, "state": "finished", "response": response.model_dump(mode="json"),
                    "source_matches": response.source == request.source})
            print(case["id"], "finished", len(response.candidates), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path)
    parser.add_argument("--report", type=Path)
    parser.add_argument("--case", metavar="ID", help="Run only the selected case.")
    parser.add_argument("--live", action="store_true")
    args = parser.parse_args()
    if args.live and (args.env_file is None or args.report is None):
        parser.error("live runs require a model environment and a fresh report path")

    raw = FIXTURE.read_bytes()
    fixture = json.loads(raw)
    cases = [(case, make_request(case)) for case in fixture["cases"]]
    by_id = {case["id"]: request for case, request in cases}
    groups = Counter(case["group"] for case, _ in cases)
    if (groups != {"difficulty": 4, "understanding": 3, "ordinary": 3, "no_signal": 2}
            or len(by_id) != 12 or by_id["D01"].answer != by_id["N01"].answer):
        raise ValueError("unexpected fixture composition")
    if args.case is not None:
        if args.case not in by_id:
            parser.error(f"unknown case: {args.case}")
        cases = [(case, request) for case, request in cases if case["id"] == args.case]
    if not args.live:
        print(f"READY: {len(cases)} extraction requests validated")
        return 0

    logging.disable(logging.CRITICAL)
    try:
        values = dict(os.environ)
        for line in args.env_file.read_text(encoding="utf-8-sig").splitlines():
            if line.strip() and not line.lstrip().startswith("#"):
                key, value = line.split("=", 1)
                values[key.strip()] = value
        settings = AgentRuntimeSettings.from_environment(values)
        if settings.model_api_key is None or not settings.main_model:
            raise ValueError("eval_model_configuration_missing")
        with args.report.open("x", encoding="utf-8") as report:
            def append(row):
                report.write(json.dumps(row, ensure_ascii=False) + "\n")
                report.flush()

            append({"version": fixture["version"], "trace_schema_version": 2,
                    "fixture_sha256": hashlib.sha256(raw).hexdigest(),
                    "case_ids": [case["id"] for case, _ in cases],
                    "max_calls": len(cases), "model": settings.main_model})
            asyncio.run(run(settings, cases, append))
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
