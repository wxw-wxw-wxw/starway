"""Evaluate the production dual-path classifier and record its actual route."""

import argparse
import asyncio
import json
import logging
from pathlib import Path
from unittest.mock import patch

from loguru import logger

from agent.dual_path import classifier
from evals.run_text_qa import configuration, request_for, run_batch

CASE_FILE = Path(__file__).parent / "cases" / "routing_v1.json"


def requested_cases(cases):
    return [(case, None) for case in cases] + [
        ({**case, "answer_mode": "concise"}, None)
        for case in cases if case.get("concise")
    ]


async def run_routing(runtime, snapshot, cases, path, *, max_calls=64):
    select = classifier.select_execution_path
    routing_fact = None

    async def observe_selection(**kwargs):
        nonlocal routing_fact
        selection = await select(**kwargs)
        routing_fact = {
            "classifier_sends": len(selection.records),
            "reason_codes": selection.reason_codes,
        }
        if selection.records:
            routing_fact["classifier_prompt_version"] = selection.records[-1].prompt_version
        if isinstance(selection, classifier.RouteSelection):
            decision = selection.classification
            routing_fact.update(
                initial_path=selection.path,
                model_suggested_path=selection.suggested_path,
                overrode_suggestion=selection.overrode_suggestion,
                task_type=None if decision is None else decision.task_type,
                complexity=None if decision is None else decision.execution_complexity,
                risk_flags=[] if decision is None else decision.risk_flags,
            )
        else:
            routing_fact.update(initial_path="clarification", model_suggested_path="clarification")
        return selection

    with path.open("x", encoding="utf-8") as report:
        def append(row):
            nonlocal routing_fact
            if row.get("state") == "started":
                routing_fact = None
            if row.get("state") == "finished":
                row = {**row, "route": routing_fact}
            report.write(json.dumps(row, ensure_ascii=False) + "\n")
            report.flush()

        append({"version": "routing-v1", "count": len(cases), "max_calls": max_calls})
        with patch.object(classifier, "select_execution_path", observe_selection):
            return await run_batch(runtime, snapshot, cases, max_calls, append)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--report", type=Path)
    parser.add_argument("--live", action="store_true")
    args = parser.parse_args()
    if args.live and args.report is None:
        parser.error("--live requires a fresh --report path")
    logger.remove()
    logging.disable(logging.CRITICAL)
    try:
        data = json.loads(CASE_FILE.read_text(encoding="utf-8"))
        cases = requested_cases(data["cases"])
        for case, guidance in cases:
            request_for(case, guidance)
        runtime, snapshot = configuration(args.env_file)
        if args.live:
            calls = asyncio.run(run_routing(runtime, snapshot, cases, args.report))
            print(f"BATCH_SDK_SENDS={calls}", flush=True)
        else:
            print(f"READY: {len(cases)} routing runs validated")
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
