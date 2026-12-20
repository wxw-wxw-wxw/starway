"""Run deep-mode Solver tool cases and record actions and next-round feedback."""

import argparse
import asyncio
import json
import logging
import re
import secrets
import time
from dataclasses import asdict
from datetime import UTC, datetime
from pathlib import Path
from types import SimpleNamespace

import httpx
from loguru import logger
from openai import AsyncOpenAI
from PIL import Image, ImageDraw, ImageFont
from pydantic import SecretStr

from agent.dual_path.agent_loop_prompt import AGENT_LOOP_PROMPT_VERSION
from agent.dual_path.image_observation import (
    INTERNAL_IMAGE_ACCESS_PATH, HttpImageAccessProvider, ImageAccessRequest,
)
from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
from agent.dual_path.tool_executor import ToolActionFact
from contracts.agent_runtime import AgentRuntimeVisionAnalysis
from evals.run_image_qa import ORIGIN, make_request
from evals.run_text_qa import (
    CappedSdk, IsolatedContextRepository, NoDatabase, configuration, public_result, request_for,
)
from services.vision_analysis_service import VisionAnalysisResult
from services.vision_image_loader import VisionImageLoader

CASE_FILE = Path(__file__).parent / "cases" / "solver_tools_v1.json"
ACCESS_ORIGIN = "http://127.0.0.1:18080"
ACCESS_SECRET = secrets.token_urlsafe(32)
PROGRAM_BLOCK = re.compile(r"【程序整理的(?:工具|拒绝)反馈[^】]*】\n.*?(?=\n【|\Z)", re.DOTALL)


def pictures(font_path):
    font = ImageFont.truetype(str(font_path), 34)
    chart = Image.new("RGB", (760, 460), "white")
    draw = ImageDraw.Draw(chart)
    draw.line((135, 55, 135, 365, 691, 365), fill="black", width=4)
    draw.line((135, 365, 495, 140), fill="#123cad", width=5)
    for x in range(135, 495, 20):
        draw.line((x, 140, x+11, 140), fill="#333333", width=3)
    for y in range(145, 365, 20):
        draw.line((495, y, 495, y+11), fill="#333333", width=3)
    draw.ellipse((487, 132, 503, 148), fill="#123cad")
    for position, label in (((47, 16), "v (m/s)"), ((88, 117), "7"), ((96, 371), "0"),
                            ((480, 373), "4"), ((512, 92), "B"), ((640, 376), "t (s)")):
        draw.text(position, label, font=font, fill="black")

    force = Image.new("RGB", (760, 460), "white")
    draw = ImageDraw.Draw(force)
    draw.rectangle((436, 164, 655, 304), outline="black", width=4)
    draw.line((74, 306, 689, 306), fill="black", width=4)
    draw.line((435, 231, 173, 231), fill="#123cad", width=6)
    draw.polygon(((145, 231), (182, 209), (182, 253)), fill="#123cad")
    draw.text((238, 171), "12 N", font=font, fill="black")
    return {"I01": (chart,), "I02": (force,)}


class CoarseInitialVision:
    """Fix initial reading at the case's coarse summary to isolate re-observation."""

    def __init__(self, items, settings):
        self.cases = {request.run_id: case for case, request in items}
        self.settings = settings

    async def analyze(self, request, *, client_override):
        summary = self.cases[request.run_id]["initial_text"]
        return VisionAnalysisResult(
            analysis=AgentRuntimeVisionAnalysis.model_validate({
                "schema_version": "1", "status": "sufficient", "combined_problem_text": summary,
                "images": [
                    {"id": image.id, "ordinal": image.ordinal, "transcribed_text": ""}
                    for image in request.images
                ],
            }),
            model_name="eval-coarse-summary", prompt_version="eval-coarse-summary.1",
            persistence_schema_version=self.settings.vision_schema_version, repaired=False,
        )


def fixture_transport(items, contents, access_events):
    requests = {str(request.run_id): request for _, request in items}

    def respond(http_request):
        if http_request.method == "GET" and str(http_request.url).startswith(ORIGIN + "/"):
            data = contents[http_request.url.path]
            return httpx.Response(
                200, headers={"Content-Type": "image/png", "Content-Length": str(len(data))},
                stream=httpx.ByteStream(data),
            )
        if (http_request.method != "POST"
            or str(http_request.url) != ACCESS_ORIGIN + INTERNAL_IMAGE_ACCESS_PATH
            or http_request.headers.get("X-Starway-Internal-Token") != ACCESS_SECRET):
            return httpx.Response(401, stream=httpx.ByteStream(b"{}"))

        payload = json.loads(http_request.content)
        request = requests[payload["run_id"]]
        assert payload["user_id"] == str(request.user.id)
        assert payload["conversation_id"] == str(request.conversation.id)
        assert payload["request_id"] == request.request_id
        assert payload["message_id"] == str(request.message.id)
        by_id = {image.id: image for image in request.images}
        grants = []
        for image_id in payload["image_ids"]:
            image = by_id[image_id]
            grants.append({
                "image_id": image.id, "ordinal": image.ordinal, "state": "accessible",
                "sha256": image.sha256, "mime_type": image.mime_type, "size_bytes": image.size_bytes,
                "width": image.width, "height": image.height,
                "fetch_url": str(image.fetch_url) if payload["renew"] else None,
                "url_expires_at": image.expires_at.isoformat() if payload["renew"] else None,
            })
        access_events.append({"image_ids": payload["image_ids"], "renew": payload["renew"]})
        body = json.dumps({"observed_at": datetime.now(UTC).isoformat(), "images": grants})
        return httpx.Response(
            200, headers={"Content-Type": "application/json"}, stream=httpx.ByteStream(body.encode())
        )

    return httpx.MockTransport(respond)


class RecordedSdk(CappedSdk):
    """Capture only synthetic eval actions and text feedback. Never record image data URLs."""

    def with_options(self, **options):
        return RecordedSdk(self.client.with_options(**options), self.counter, self.limit)

    async def create(self, **kwargs):
        texts = [part["content"] for part in kwargs["messages"] if isinstance(part["content"], str)]
        if any("【行动说明】" in text and "完整智能体循环" in text for text in texts):
            kind = "solver"
        elif any("图片细节观察助手" in text for text in texts):
            kind = "image_observation"
        else:
            kind = "other"
        event = {"role": kind, "feedback_seen": list(dict.fromkeys(
            block.group() for text in texts for block in PROGRAM_BLOCK.finditer(text)
        ))}
        if self.counter.calls >= self.limit:
            event["blocked_by_eval_cap"] = True
        self.counter.trace.append(event)
        response = await super().create(**kwargs)
        if kind in {"solver", "image_observation"} and response.choices:
            choice = response.choices[0]
            event["finish_reason"] = choice.finish_reason
            try:
                event["output"] = json.loads(choice.message.content)
            except (TypeError, ValueError):
                event["unparsed_output"] = True
        return response


async def evaluate(settings, snapshot, items, contents, args):
    access_events = []
    transport = fixture_transport(items, contents, access_events)
    async with httpx.AsyncClient(transport=transport, trust_env=False, follow_redirects=False) as files:
        loader = VisionImageLoader(settings=settings, client=files)
        initial_vision = CoarseInitialVision(items, settings)
        if not args.live:
            provider = HttpImageAccessProvider(files, ACCESS_ORIGIN, ACCESS_SECRET)
            for case, request in items:
                if request.images:
                    await initial_vision.analyze(request, client_override=None)
                    await provider.check_access(ImageAccessRequest(
                        user_id=request.user.id, conversation_id=request.conversation.id,
                        run_id=request.run_id, request_id=request.request_id, message_id=request.message.id,
                        image_ids=tuple(image.id for image in request.images), renew=True,
                    ))
                    await loader.load(request.images)
            print(f"READY: {len(items)} deep cases and {len(contents)} images validated")
            return

        counter = SimpleNamespace(calls=0, trace=[])
        async with AsyncOpenAI(api_key=settings.model_api_key.get_secret_value(),
                               base_url=str(settings.model_base_url), max_retries=0) as client:
            factory = RuntimeDualPathAssembly(
                enabled=True, snapshot=snapshot, sdk_client=RecordedSdk(client, counter, args.max_calls),
                context_repository=IsolatedContextRepository(), database_pool=NoDatabase(),
                embedding_service=None, memory_embedding_timeout_seconds=2.0, vision_service=initial_vision,
                vision_loader=loader, image_access_http_client=files, runtime_settings=settings,
            ).build_factory()
            try:
                with (args.output_dir / "results.jsonl").open("x", encoding="utf-8") as report:
                    def append(row):
                        report.write(json.dumps(row, ensure_ascii=False) + "\n")
                        report.flush()

                    append({"version": "solver-tools-v1", "max_calls": args.max_calls,
                            "solver_prompt_version": AGENT_LOOP_PROMPT_VERSION})
                    for case, request in items:
                        if counter.calls >= args.max_calls:
                            break
                        row = await evaluate_case(factory, case, request, counter, access_events, append)
                        if not row["close_complete"] or row.get("error_code") in {
                            "model_transport_authentication", "model_transport_permission",
                            "model_transport_connection", "model_transport_unavailable",
                        }:
                            break
            finally:
                await factory.close(timeout_seconds=5.0)
        print(f"BATCH_SDK_SENDS={counter.calls}")


async def evaluate_case(factory, case, request, counter, access_events, append):
    row = {"case_id": case["id"], "group": case["group"], "answer_mode": request.answer_mode,
           "run_id": str(request.run_id)}
    append({**row, "state": "started"})
    start, first_call = time.monotonic(), counter.calls
    counter.trace.clear()
    access_events.clear()
    actions = []

    def observe(step):
        if isinstance(step, ToolActionFact):
            actions.append(asdict(step))

    session = factory.begin(request)
    try:
        vision = await session.analyze_initial_images() if request.images else None
        if vision is not None:
            row["initial_vision"] = vision.analysis.model_dump(mode="json")
        prepared = await session.prepare_context(vision=vision)
        session.bind_authorized_context(prepared)
        result = await session.run(on_step=observe)
        row.update(public_result(result))
    except Exception as error:
        row.update(kind="error", error_type=type(error).__name__)
        code = getattr(error, "code", None)
        if isinstance(code, str) and re.fullmatch(r"[a-z0-9_]+", code):
            row["error_code"] = code
    finally:
        budget = session.budget.snapshot()
        close = await session.aclose("runtime_error" if row.get("kind") == "error" else "completed", 5.0)
        row.update(state="finished", sdk_sends=counter.calls-first_call, close_complete=close.complete,
                   charged_tokens=budget.charged_tokens, elapsed_seconds=round(time.monotonic()-start, 2),
                   trace=counter.trace, tool_executions=actions, image_access=access_events)
        append(row)
        print(case["id"], row["kind"], row["sdk_sends"], flush=True)
    return row


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--font", type=Path, required=True)
    parser.add_argument("--output-dir", type=Path, required=True)
    parser.add_argument("--case", action="append")
    parser.add_argument("--max-calls", type=int, default=48)
    parser.add_argument("--live", action="store_true")
    args = parser.parse_args()
    logger.remove()
    logging.disable(logging.CRITICAL)
    try:
        data = json.loads(CASE_FILE.read_text(encoding="utf-8"))
        cases = [case for case in data["cases"] if not args.case or case["id"] in args.case]
        if args.max_calls < 1 or (args.case and set(args.case) != {case["id"] for case in cases}):
            parser.error("positive cap and known case IDs are required")
        args.output_dir.mkdir(parents=True, exist_ok=True)
        if (args.output_dir / "results.jsonl").exists():
            raise FileExistsError("use a fresh output directory")
        settings, snapshot = configuration(args.env_file)
        settings = settings.model_copy(update={
            "vision_allowed_image_origins": (ORIGIN,), "internal_api_base_url": ACCESS_ORIGIN,
            "shared_secret": SecretStr(ACCESS_SECRET),
        })
        items, contents = [], {}
        images = pictures(args.font)
        for case in cases:
            if case["id"] in images:
                request, files = make_request(case, images[case["id"]], args.output_dir)
                contents.update(files)
            else:
                request = request_for(case, None)
            items.append((case, request))
        asyncio.run(evaluate(settings, snapshot, items, contents, args))
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
