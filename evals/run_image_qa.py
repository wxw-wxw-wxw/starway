"""Exercise production initial vision on synthetic, locally rendered question images."""

import argparse
import asyncio
import hashlib
import json
import logging
import time
from datetime import UTC, datetime, timedelta
from io import BytesIO
from pathlib import Path
from types import SimpleNamespace
from uuid import uuid4

import httpx
from loguru import logger
from openai import AsyncOpenAI
from PIL import Image, ImageDraw, ImageFilter, ImageFont

from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
from contracts.agent_runtime import AgentRuntimeRequest
from evals.run_text_qa import CappedSdk, IsolatedContextRepository, NoDatabase, configuration
from services.vision_analysis_service import VisionAnalysisService
from services.vision_image_loader import VisionImageLoader

CASE_FILE = Path(__file__).parent / "cases" / "image_qa_v1.json"
ORIGIN = "https://polaris-eval.invalid"


def page(title, lines, font, draw_diagram=None):
    image = Image.new("RGB", (1060, 580), "white")
    draw = ImageDraw.Draw(image)
    draw.text((54, 45), title, font=font, fill="#142943")
    for index, line in enumerate(lines):
        draw.text((54, 145 + index * 60), line, font=font, fill="black")
    if draw_diagram:
        draw_diagram(draw)
    return image


def fixtures(font_path):
    font = ImageFont.truetype(str(font_path), 37)
    small = ImageFont.truetype(str(font_path), 29)

    def triangle(draw):
        draw.polygon([(180, 466), (658, 466), (640, 311)], outline="black", width=4)
        for xy, label in (((145, 465), "A"), ((665, 462), "B"), ((645, 276), "C")):
            draw.text(xy, label, font=small, fill="black")

    def coordinate_plot(draw):
        origin = (220, 480)
        draw.line((220, 480, 610, 480), fill="black", width=4)
        draw.line((220, 480, 220, 251), fill="black", width=4)
        for start, end in (((396, 310), (396, 480)), ((220, 310), (396, 310))):
            draw.line((start, end), fill="#756565", width=2)
        draw.ellipse((389, 303, 403, 317), fill="black")
        for xy, label in ((origin, "0"), ((383, 490), "2"), ((178, 292), "4"),
                          ((617, 464), "x"), ((209, 220), "y"), ((411, 280), "P")):
            draw.text(xy, label, font=small, fill="black")

    def force_arrow(draw):
        draw.rectangle((485, 321, 646, 435), outline="black", width=4)
        draw.line((480, 378, 235, 378), fill="black", width=6)
        draw.polygon([(223, 378), (250, 364), (250, 392)], fill="black")
        draw.text((282, 320), "F = 8 N", font=font, fill="black")

    cubic = page("数学题", ["已知 f(x) = x³ − 3x。", "求 f 的单调区间和极值。"], font)
    root = page("数学题", ["在实数范围内解 √(x + 2) = x。", "请检查是否有增根。"], font)
    geometry = page("三角形", ["已知 ∠A = 35°，∠C = 65°。", "求 ∠B 的大小。"], font, triangle)
    cart = page("物理题", ["小车质量为 2 kg。", "小车受到水平向右的 10 N 合力。", "求小车加速度的大小和方向。"], font)
    plot = page("坐标图", ["根据图中标注，写出点 P 的坐标。"], font, coordinate_plot)
    force_text = page("图一 · 题干", ["光滑水平桌面上有一个质量为 2 kg 的滑块。", "滑块所受水平力见图二。", "求滑块加速度的大小和方向。"], font)
    force_image = page("图二 · 受力图", [], font, force_arrow)
    mass_masked = page("物理题", ["小车质量为 ███ kg。", "小车受到水平向右的 10 N 合力。", "求小车加速度的大小和方向。"], font)
    sign_masked = page("数学题", ["解方程 x █ 3 = 7。"], font)
    angle_masked = page("三角形", ["已知 ∠A = ██°，∠C = 65°。", "求 ∠B 的大小。"], font, triangle)
    glare = Image.blend(cart, Image.new("RGB", cart.size, "white"), 0.97)
    # Saturation destroys the key strokes instead of only reducing text contrast.
    ImageDraw.Draw(glare).rectangle((81, 129, 875, 328), fill="white")
    ImageDraw.Draw(glare).text((54, 45), "物理题", font=font, fill="#596677")
    blurred = root.resize((65, 35)).filter(ImageFilter.GaussianBlur(2)).resize(root.size)
    cropped = cart.crop((0, 0, 575, 119))

    return {
        "V01": (cubic,), "V02": (root,), "V03": (geometry,), "V04": (cart,),
        "V05": (plot,), "V06": (force_text, force_image), "V07": (mass_masked,),
        "V08": (sign_masked,), "V09": (angle_masked,), "V10": (glare,),
        "V11": (blurred,), "V12": (cropped,),
    }


def make_request(case, images, output_dir):
    metadata = []
    contents = {}
    expiry = (datetime.now(UTC) + timedelta(minutes=15)).isoformat()
    for ordinal, image in enumerate(images, 1):
        raw = BytesIO()
        image.save(raw, format="PNG")
        content = raw.getvalue()
        filename = f"{case['id']}-{ordinal}.png"
        (output_dir / filename).write_bytes(content)
        contents[f"/{filename}"] = content
        metadata.append({
            "id": str(uuid4()), "ordinal": ordinal, "mime_type": "image/png",
            "size_bytes": len(content), "width": image.width, "height": image.height,
            "sha256": hashlib.sha256(content).hexdigest(), "fetch_url": f"{ORIGIN}/{filename}",
            "expires_at": expiry,
        })
    request = AgentRuntimeRequest.model_validate({
        "contract_version": "1.5", "request_id": str(uuid4()), "run_id": str(uuid4()),
        "mode": "main", "execution_selection": "dual_path",
        "answer_mode": case.get("answer_mode", "auto"),
        "memory_search_mode": "off", "user": {"id": str(uuid4()), "role": "student"},
        "conversation": {"id": str(uuid4()), "subject": case["subject"], "education_stage": case["stage"]},
        "message": {
            "id": str(uuid4()), "sequence_number": 1,
            "content": case.get("question", "请根据图片题目作答。"),
        },
        "context_policy": {"before_sequence": 1, "history_turn_limit": 5, "memory_enabled": False},
        "anchor_message_id": None, "images": metadata, "locale": "zh-CN",
        "deadline_at": expiry,
    })
    return request, contents


async def run(settings, snapshot, items, live, output_dir):
    contents = {path: data for _, _, files in items for path, data in files.items()}

    def read_fixture(request):
        data = contents[request.url.path]
        return httpx.Response(
            200, headers={"Content-Type": "image/png", "Content-Length": str(len(data))},
            stream=httpx.ByteStream(data)
        )

    async with httpx.AsyncClient(transport=httpx.MockTransport(read_fixture)) as file_client:
        loader = VisionImageLoader(settings=settings, client=file_client)
        if not live:
            for _, request, _ in items:
                await loader.load(request.images)
            print(f"READY: {len(items)} cases and {len(contents)} images validated")
            return
        async with AsyncOpenAI(api_key=settings.model_api_key.get_secret_value(),
                               base_url=str(settings.model_base_url), max_retries=0) as model_client:
            counter = SimpleNamespace(calls=0)
            service = VisionAnalysisService(settings=settings, loader=loader, client=None)
            factory = RuntimeDualPathAssembly(
                enabled=True, snapshot=snapshot, sdk_client=CappedSdk(model_client, counter, 24),
                context_repository=IsolatedContextRepository(), database_pool=NoDatabase(),
                embedding_service=None, memory_embedding_timeout_seconds=2.0, vision_service=service,
                runtime_settings=settings,
            ).build_factory()
            try:
                with (output_dir / "results.jsonl").open("x", encoding="utf-8") as report:
                    for case, request, _ in items:
                        if counter.calls >= 24:
                            break
                        diagnostic = []
                        def capture(message):
                            prefix = "vision_diagnostic "
                            content = message.record["message"]
                            if content.startswith(prefix):
                                event = json.loads(content[len(prefix):])
                                if event["event"] in {"validation_failed", "failed"}:
                                    diagnostic.append(event)

                        sink = logger.add(capture, level="INFO", format="{message}")
                        row = {"case_id": case["id"], "expected": case["status"], "run_id": str(request.run_id)}
                        report.write(json.dumps({**row, "state": "started"}) + "\n")
                        report.flush()
                        start = time.monotonic()
                        first_call = counter.calls
                        session = factory.begin(request)
                        try:
                            result = await session.analyze_initial_images()
                            row.update(
                                status=result.analysis.status, repaired=result.repaired,
                                analysis=result.analysis.model_dump(mode="json", exclude_none=True),
                                prompt_version=result.prompt_version,
                            )
                        except Exception as error:
                            row.update(status="technical_error", error_type=type(error).__name__)
                        finally:
                            logger.remove(sink)
                            budget = session.budget.snapshot()
                            close = await session.aclose(
                                "runtime_error" if row["status"] == "technical_error" else "completed", 5.0
                            )
                            row.update(
                                state="finished", sdk_sends=counter.calls-first_call,
                                elapsed_seconds=round(time.monotonic()-start, 2),
                                charged_tokens=budget.charged_tokens, close_complete=close.complete,
                                diagnostic=diagnostic,
                            )
                            report.write(json.dumps(row, ensure_ascii=False) + "\n")
                            report.flush()
                            print(case["id"], row["status"], row["sdk_sends"], flush=True)
                        if not close.complete or row.get("error_type") == "VisionModelUnavailableError":
                            break
            finally:
                await factory.close(timeout_seconds=5.0)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--font", type=Path, required=True)
    parser.add_argument("--output-dir", type=Path, required=True)
    parser.add_argument("--case", action="append", help="Run only the specified case ID.")
    parser.add_argument("--live", action="store_true")
    args = parser.parse_args()
    logger.remove()
    logging.disable(logging.CRITICAL)
    try:
        settings, snapshot = configuration(args.env_file)
        settings = settings.model_copy(update={"vision_allowed_image_origins": (ORIGIN,)})
        data = json.loads(CASE_FILE.read_text(encoding="utf-8"))
        cases = data["cases"]
        if args.case:
            requested = set(args.case)
            cases = [case for case in cases if case["id"] in requested]
            if {case["id"] for case in cases} != requested:
                parser.error("unknown image QA case ID")
        pictures = fixtures(args.font)
        args.output_dir.mkdir(parents=True, exist_ok=True)
        if (args.output_dir / "results.jsonl").exists():
            raise FileExistsError("choose a new output directory to preserve prior eval evidence")
        items = [
            (case, *make_request(case, pictures[case["id"]], args.output_dir)) for case in cases
        ]
        asyncio.run(run(settings, snapshot, items, args.live, args.output_dir))
    except Exception as error:
        print(f"EVAL_STOPPED={type(error).__name__}", flush=True)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
