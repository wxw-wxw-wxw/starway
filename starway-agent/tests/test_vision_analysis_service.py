"""视觉分析服务测试（任务 9 测试矩阵 15.3）。

测试不连接真实模型、数据库、Redis 或对象存储：下载器与视觉客户端都是
可控的测试替身。真实 socket 的下载行为由 tests/test_vision_image_loader.py
单独覆盖。
"""

from __future__ import annotations

import asyncio
import base64
import hashlib
import json
from datetime import UTC, datetime, timedelta
from typing import Any

import pytest
from loguru import logger

from agent.clients.llm_client import (
    VisionAnalysisError,
    VisionModelOutputError,
    VisionModelTimeoutError,
    VisionModelUnavailableError,
)
from agent.prompts.vision import (
    CLARIFICATION_REUPLOAD_REASON,
    CLARIFICATION_REUPLOAD_UNCERTAINTY,
    build_vision_repair_instruction,
)
from contracts.agent_runtime import AgentRuntimeRequest
from core.runtime_config import AgentRuntimeSettings
from services.vision_analysis_service import (
    VisionAnalysisResult,
    VisionAnalysisService,
    VisionOutputInvalidError,
    VisionRequestNotEligibleError,
)
from services.vision_image_loader import (
    LoadedVisionImage,
    VisionImageIntegrityError,
)
from services.vision_diagnostics import MAX_DIAGNOSTIC_ISSUES

SHARED_SECRET = "vision-service-test-placeholder-secret-001"

IMAGE_ID_ONE = "99999999-9999-4999-8999-999999999999"
IMAGE_ID_TWO = "88888888-8888-4888-8888-888888888888"
IMAGE_ID_THREE = "77777777-7777-4777-8777-777777777777"

IMAGE_IDS = (IMAGE_ID_ONE, IMAGE_ID_TWO, IMAGE_ID_THREE)

CONTENT_ONE = b"\x89PNG\r\n\x1a\n" + b"vision-one-payload"
CONTENT_TWO = b"\x89PNG\r\n\x1a\n" + b"vision-two-payload"
CONTENT_THREE = b"\x89PNG\r\n\x1a\n" + b"vision-three-payload"

CONTENTS = (CONTENT_ONE, CONTENT_TWO, CONTENT_THREE)

QUESTION = "请解释这张图片里的题目。"

# 配置上限：显式写死，避免默认值变化让越界用例失去意义。
MAX_OUTPUT_BYTES = 65536


def sha256_of(content: bytes) -> str:
    return hashlib.sha256(content).hexdigest()


def b64_of(content: bytes) -> str:
    return base64.b64encode(content).decode("ascii")


def settings(**overrides: object) -> AgentRuntimeSettings:
    values: dict[str, object] = {
        "shared_secret": SHARED_SECRET,
        "vision_model": "test-vision-model",
        "vision_prompt_version": "vision-initial-v1",
        "vision_schema_version": "vision-analysis-v1",
        "vision_max_structured_output_bytes": MAX_OUTPUT_BYTES,
    }
    values.update(overrides)
    return AgentRuntimeSettings(**values)


def image_payload(
    ordinal: int,
    image_id: str,
    content: bytes,
    *,
    mime_type: str = "image/png",
    width: int = 8,
    height: int = 6,
    size_bytes: int | None = None,
) -> dict[str, Any]:
    return {
        "id": image_id,
        "ordinal": ordinal,
        "mime_type": mime_type,
        "size_bytes": len(content) if size_bytes is None else size_bytes,
        "width": width,
        "height": height,
        "sha256": sha256_of(content),
        "fetch_url": f"https://objects.test/vision/{image_id}.png?sig=fixed",
        "expires_at": "2099-01-01T00:00:00+08:00",
    }


def request_payload(
    *,
    mode: str = "main",
    images: list[dict[str, Any]] | None = None,
    question: str = QUESTION,
    candidate: dict[str, Any] | None = None,
    clarification: dict[str, Any] | None = None,
) -> dict[str, Any]:
    payload: dict[str, Any] = {
        "contract_version": "1.5",
        "request_id": "vision-service-request",
        "run_id": "11111111-1111-4111-8111-111111111111",
        "mode": mode,
        "memory_search_mode": "off",
        "user": {"id": "22222222-2222-4222-8222-222222222222", "role": "student"},
        "conversation": {
            "id": "33333333-3333-4333-8333-333333333333",
            "subject": "physics",
            "education_stage": "high",
        },
        "anchor_message_id": None,
        "side_thread_id": None,
        "locale": "zh-CN",
        "deadline_at": (datetime.now(UTC) + timedelta(minutes=5)).isoformat(),
    }

    if images is not None:
        payload["images"] = images

    if candidate is not None:
        payload["reusable_vision_analysis"] = candidate

    if clarification is not None:
        payload["clarification_context"] = clarification

    if mode == "main":
        payload["message"] = {
            "id": "44444444-4444-4444-8444-444444444444",
            "sequence_number": 7,
            "content": question,
        }
        payload["context_policy"] = {
            "before_sequence": 7,
            "history_turn_limit": 10,
            "memory_enabled": False,
        }
    elif mode == "side":
        payload["message"] = {
            "id": "44444444-4444-4444-8444-444444444444",
            "sequence_number": 7,
            "content": question,
        }
        payload["context_policy"] = {
            "before_sequence": 7,
            "history_turn_limit": 3,
            "memory_enabled": False,
        }
        payload["anchor_message_id"] = "55555555-5555-4555-8555-555555555555"
        payload["side_thread_id"] = "66666666-6666-4666-8666-666666666666"
    else:
        # 复习模式既不带 message/context_policy，也不接受任何图片。
        payload.pop("images", None)
        payload["review_session_id"] = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        payload["review_item_id"] = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

    return payload


def build_request(
    *,
    mode: str = "main",
    images: list[dict[str, Any]] | None = None,
    question: str = QUESTION,
    candidate: dict[str, Any] | None = None,
    clarification: dict[str, Any] | None = None,
) -> AgentRuntimeRequest:
    if images is None and mode == "main":
        images = [image_payload(1, IMAGE_ID_ONE, CONTENT_ONE)]

    return AgentRuntimeRequest.model_validate(
        request_payload(
            mode=mode,
            images=images,
            question=question,
            candidate=candidate,
            clarification=clarification,
        )
    )


def analysis_json(
    image_ids: tuple[str, ...] = (IMAGE_ID_ONE,),
    *,
    status: str = "sufficient",
    **overrides: Any,
) -> str:
    payload: dict[str, Any] = {
        "schema_version": "1",
        "status": status,
    }

    if status == "needs_reupload":
        # 重传状态要求每张图不带转写与观察。
        payload["images"] = [
            {"id": image_id, "ordinal": position}
            for position, image_id in enumerate(image_ids, start=1)
        ]
        payload["uncertainties"] = [
            {"description": "图片过于模糊", "image_ids": [image_ids[0]]}
        ]
        payload["reupload_reason"] = "图片模糊，无法辨认题干"
    else:
        payload["images"] = [
            {"id": image_id, "ordinal": position, "transcribed_text": "题干转写"}
            for position, image_id in enumerate(image_ids, start=1)
        ]

    if status == "sufficient":
        payload["combined_problem_text"] = "如图，求 x 的度数。"
    elif status == "needs_clarification":
        payload["combined_problem_text"] = "如图，求 x 的度数。"
        payload["uncertainties"] = [
            {"description": "题干末尾看不清", "image_ids": [image_ids[0]]}
        ]
        payload["clarification_question"] = "请问题干最后一行写的是什么？"

    payload.update(overrides)
    return json.dumps(payload, ensure_ascii=False)


class FakeLoader:
    """记录下载请求并返回脚本化的图片或错误。"""

    def __init__(
        self,
        loaded: tuple[LoadedVisionImage, ...] | None = None,
        *,
        error: BaseException | None = None,
    ) -> None:
        self.received: tuple[Any, ...] | None = None
        self.call_count = 0
        self._loaded = loaded
        self._error = error

    async def load(self, images: tuple[Any, ...]) -> tuple[LoadedVisionImage, ...]:
        self.call_count += 1
        self.received = tuple(images)

        if self._error is not None:
            raise self._error

        assert self._loaded is not None, "测试必须提供下载结果"
        return self._loaded


class FakeVisionClient:
    """按脚本依次返回文本或抛错，并记录每次调用。"""

    def __init__(self, *script: Any) -> None:
        self.calls: list[dict[str, Any]] = []
        self._script = list(script)

    @property
    def call_count(self) -> int:
        return len(self.calls)

    async def complete_vision(
        self,
        *,
        messages: list[dict[str, Any]],
        model: str,
        temperature: float,
    ) -> str:
        self.calls.append(
            {"messages": messages, "model": model, "temperature": temperature}
        )

        assert self._script, "模型调用次数超出测试脚本"
        item = self._script.pop(0)

        if isinstance(item, BaseException):
            raise item

        if callable(item):
            return await item()

        return item


def loaded_images(count: int = 1) -> tuple[LoadedVisionImage, ...]:
    return tuple(
        LoadedVisionImage(
            id=IMAGE_IDS[index - 1],
            ordinal=index,
            mime_type="image/png",
            width=8,
            height=6,
            content=CONTENTS[index - 1],
        )
        for index in range(1, count + 1)
    )


def build_service(
    *,
    loader: FakeLoader,
    client: FakeVisionClient,
    runtime_settings: AgentRuntimeSettings | None = None,
) -> VisionAnalysisService:
    return VisionAnalysisService(
        settings=runtime_settings or settings(),
        loader=loader,  # type: ignore[arg-type]
        client=client,  # type: ignore[arg-type]
    )


def content_parts(client: FakeVisionClient, call_index: int = 0) -> list[dict[str, Any]]:
    messages = client.calls[call_index]["messages"]
    assert messages[0]["role"] == "system"
    assert isinstance(messages[0]["content"], str)
    parts = messages[1]["content"]
    assert isinstance(parts, list)
    return parts


@pytest.fixture
def vision_logs():
    """捕获实际 message（不只 extra），对应现有控制台/文件 sink 的输出。"""
    messages: list[str] = []
    records: list[dict[str, Any]] = []

    def capture(message):
        text = message.record["message"]
        if text.startswith("vision_diagnostic "):
            messages.append(text)
            records.append(json.loads(text.removeprefix("vision_diagnostic ")))

    sink = logger.add(capture, level="INFO", format="{message}")
    try:
        yield records, messages
    finally:
        logger.remove(sink)


# --------------------------------------------------------------------------
# 15.3.1 请求门槛：零下载、零模型调用
# --------------------------------------------------------------------------


@pytest.mark.parametrize("mode", ["side", "review_generate", "review_evaluate"])
async def test_non_main_mode_is_rejected_without_network(mode: str) -> None:
    """非主线一律拒绝；协议层本就禁止它们携带图片，这里是纵深防御。"""
    request = build_request(mode=mode)
    assert request.images == ()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json())
    service = build_service(loader=loader, client=client)

    with pytest.raises(VisionRequestNotEligibleError) as excinfo:
        await service.analyze(request)

    assert isinstance(excinfo.value, VisionAnalysisError)
    assert loader.call_count == 0
    assert client.call_count == 0


async def test_main_request_without_images_is_rejected_without_network() -> None:
    request = build_request(images=[])
    assert request.images == ()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json())
    service = build_service(loader=loader, client=client)

    with pytest.raises(VisionRequestNotEligibleError):
        await service.analyze(request)

    assert loader.call_count == 0
    assert client.call_count == 0


async def test_image_count_above_local_limit_is_rejected_without_network() -> None:
    request = build_request(
        images=[
            image_payload(1, IMAGE_ID_ONE, CONTENT_ONE),
            image_payload(2, IMAGE_ID_TWO, CONTENT_TWO),
        ]
    )
    loader = FakeLoader(loaded_images(2))
    client = FakeVisionClient(analysis_json())

    service = build_service(
        loader=loader,
        client=client,
        runtime_settings=settings(vision_max_images=1),
    )

    with pytest.raises(VisionRequestNotEligibleError):
        await service.analyze(request)

    assert loader.call_count == 0
    assert client.call_count == 0


async def test_image_size_above_local_limit_is_rejected_without_network() -> None:
    request = build_request(
        images=[image_payload(1, IMAGE_ID_ONE, CONTENT_ONE, size_bytes=4096)]
    )
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json())

    service = build_service(
        loader=loader,
        client=client,
        runtime_settings=settings(vision_max_image_bytes=1024),
    )

    with pytest.raises(VisionRequestNotEligibleError):
        await service.analyze(request)

    assert loader.call_count == 0
    assert client.call_count == 0


# --------------------------------------------------------------------------
# 15.3.2 下载失败
# --------------------------------------------------------------------------


async def test_download_failure_stops_before_model_call() -> None:
    loader = FakeLoader(error=VisionImageIntegrityError())
    client = FakeVisionClient(analysis_json())
    service = build_service(loader=loader, client=client)

    with pytest.raises(VisionImageIntegrityError):
        await service.analyze(build_request())

    assert loader.call_count == 1
    assert client.call_count == 0
    assert loader.received is not None


# --------------------------------------------------------------------------
# 15.3.3 图片顺序
# --------------------------------------------------------------------------


@pytest.mark.parametrize("count", [1, 2, 3])
async def test_images_are_sent_in_order(count: int) -> None:
    ids = IMAGE_IDS[:count]
    request = build_request(
        images=[
            image_payload(index, ids[index - 1], CONTENTS[index - 1])
            for index in range(1, count + 1)
        ]
    )

    loader = FakeLoader(loaded_images(count))
    client = FakeVisionClient(analysis_json(ids))
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert isinstance(result, VisionAnalysisResult)
    assert result.repaired is False
    assert client.call_count == 1

    parts = content_parts(client)
    assert parts[0]["type"] == "text"
    image_parts = parts[1:]
    assert len(image_parts) == count

    text = parts[0]["text"]
    positions = [text.index(image_id) for image_id in ids]
    assert positions == sorted(positions), "提示词里的图片编号必须按 ordinal 递增"

    for index, part in enumerate(image_parts, start=1):
        assert part["type"] == "image_url"
        url = part["image_url"]["url"]
        prefix = "data:image/png;base64,"
        assert url.startswith(prefix)
        assert base64.b64decode(url[len(prefix) :]) == CONTENTS[index - 1]
        assert part["image_url"]["detail"] == "high"

    assert "objects.test" not in text
    assert "sha" not in text.lower()


async def test_loader_receives_request_images_in_ordinal_order() -> None:
    """下载顺序取自协议已保证的 ordinal 顺序，服务不重排。"""
    request = build_request(
        images=[
            image_payload(1, IMAGE_ID_ONE, CONTENT_ONE),
            image_payload(2, IMAGE_ID_TWO, CONTENT_TWO),
        ]
    )

    loader = FakeLoader(loaded_images(2))
    client = FakeVisionClient(analysis_json((IMAGE_ID_ONE, IMAGE_ID_TWO)))
    service = build_service(loader=loader, client=client)

    await service.analyze(request)

    assert loader.received == request.images
    assert [image.ordinal for image in loader.received or ()] == [1, 2]


# --------------------------------------------------------------------------
# 15.3.4 三种合法状态都不触发修复
# --------------------------------------------------------------------------


@pytest.mark.parametrize(
    "status",
    ["sufficient", "needs_clarification", "needs_reupload"],
)
async def test_all_valid_statuses_succeed_without_repair(status: str) -> None:
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json(status=status))
    service = build_service(loader=loader, client=client)

    result = await service.analyze(build_request())

    assert result.analysis.status == status
    assert result.repaired is False
    assert client.call_count == 1
    assert client.calls[0]["temperature"] == 0.0
    assert client.calls[0]["model"] == "test-vision-model"


# --------------------------------------------------------------------------
# 15.3.5 图片不一致只修复一次
# --------------------------------------------------------------------------


def two_image_request() -> AgentRuntimeRequest:
    return build_request(
        images=[
            image_payload(1, IMAGE_ID_ONE, CONTENT_ONE),
            image_payload(2, IMAGE_ID_TWO, CONTENT_TWO),
        ]
    )


@pytest.mark.parametrize(
    ("name", "first_output"),
    [
        ("数量少一张", analysis_json((IMAGE_ID_ONE,))),
        ("数量多一张", analysis_json((IMAGE_ID_ONE, IMAGE_ID_TWO, IMAGE_ID_THREE))),
        ("编号换了", analysis_json((IMAGE_ID_TWO, IMAGE_ID_ONE))),
    ],
)
async def test_image_mismatch_triggers_exactly_one_repair(name: str, first_output: str) -> None:
    request = two_image_request()
    loader = FakeLoader(loaded_images(2))
    client = FakeVisionClient(
        first_output,
        analysis_json((IMAGE_ID_ONE, IMAGE_ID_TWO)),
    )
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert result.repaired is True, name
    assert client.call_count == 2, name
    assert client.calls[1]["messages"][2]["content"] == build_vision_repair_instruction(
        "image_mismatch"
    ), name


# --------------------------------------------------------------------------
# 15.3.6 各类非法输出只修复一次
# --------------------------------------------------------------------------


@pytest.mark.parametrize(
    ("name", "first_output", "reason"),
    [
        ("空输出", "", "invalid_json"),
        ("空白输出", "   \n  ", "invalid_json"),
        ("非 JSON", "这不是 JSON", "invalid_json"),
        ("Markdown 代码块", "```json\n" + analysis_json() + "\n```", "invalid_json"),
        ("尾随文本", analysis_json() + " 以上。", "invalid_json"),
        ("顶层是数组", "[1, 2, 3]", "invalid_json"),
        ("顶层是字符串", json.dumps("sufficient"), "invalid_json"),
        ("未知字段", analysis_json(unexpected_field="x"), "invalid_schema"),
        ("未知状态取值", analysis_json(status="maybe"), "invalid_schema"),
        # ordinal 与重复编号由分析模型自身的结构校验判定：请求侧同样要求
        # ordinal 等于数组位置，因此"结构合法却与请求不符"的 ordinal 不可能
        # 存在——它们属于结构非法，不是 image_mismatch。
        ("重复编号", analysis_json((IMAGE_ID_ONE, IMAGE_ID_ONE)), "invalid_schema"),
        (
            "ordinal 漂移",
            json.dumps(
                {
                    "schema_version": "1",
                    "status": "sufficient",
                    "combined_problem_text": "如图，求 x。",
                    "images": [
                        {"id": IMAGE_ID_ONE, "ordinal": 2},
                        {"id": IMAGE_ID_TWO, "ordinal": 1},
                    ],
                },
                ensure_ascii=False,
            ),
            "invalid_schema",
        ),
        (
            "ordinal 不从 1 开始",
            json.dumps(
                {
                    "schema_version": "1",
                    "status": "sufficient",
                    "combined_problem_text": "如图，求 x。",
                    "images": [
                        {"id": IMAGE_ID_ONE, "ordinal": 2},
                        {"id": IMAGE_ID_TWO, "ordinal": 3},
                    ],
                },
                ensure_ascii=False,
            ),
            "invalid_schema",
        ),
        (
            "质量项非法",
            analysis_json(
                images=[
                    {
                        "id": IMAGE_ID_ONE,
                        "ordinal": 1,
                        "quality_issues": ["not_an_issue"],
                    }
                ]
            ),
            "invalid_schema",
        ),
        (
            "证据来源非法",
            analysis_json(
                images=[
                    {
                        "id": IMAGE_ID_ONE,
                        "ordinal": 1,
                        "observations": [
                            {
                                "text": "一条观察",
                                "evidence_source": "guess",
                                "confidence": 0.5,
                            }
                        ],
                    }
                ]
            ),
            "invalid_schema",
        ),
        (
            "置信度越界",
            analysis_json(
                images=[
                    {
                        "id": IMAGE_ID_ONE,
                        "ordinal": 1,
                        "observations": [
                            {
                                "text": "一条观察",
                                "evidence_source": "explicit_text",
                                "confidence": 1.5,
                            }
                        ],
                    }
                ]
            ),
            "invalid_schema",
        ),
        (
            "状态矩阵冲突",
            analysis_json(status="sufficient", reupload_reason="不需要重传"),
            "invalid_schema",
        ),
    ],
)
async def test_invalid_output_triggers_exactly_one_repair(
    name: str,
    first_output: str,
    reason: str,
) -> None:
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(first_output, analysis_json())
    service = build_service(loader=loader, client=client)

    result = await service.analyze(build_request())

    assert result.repaired is True, name
    assert client.call_count == 2, name
    assert client.calls[1]["messages"][2]["content"] == build_vision_repair_instruction(
        reason
    ), name


async def test_output_too_large_triggers_exactly_one_repair() -> None:
    oversized = analysis_json(combined_problem_text="填充" * 40000)
    assert len(oversized.encode("utf-8")) > MAX_OUTPUT_BYTES

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(oversized, analysis_json())
    service = build_service(loader=loader, client=client)

    result = await service.analyze(build_request())

    assert result.repaired is True
    assert client.call_count == 2
    assert client.calls[1]["messages"][2]["content"] == build_vision_repair_instruction(
        "output_too_large"
    )


async def test_first_invalid_then_valid_reports_repaired() -> None:
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient("not json", analysis_json())
    service = build_service(loader=loader, client=client)

    result = await service.analyze(build_request())

    assert result.repaired is True
    assert client.call_count == 2
    assert result.analysis.status == "sufficient"
    assert result.analysis.images[0].id == IMAGE_ID_ONE


# --------------------------------------------------------------------------
# 15.3.8 两次都非法
# --------------------------------------------------------------------------


@pytest.mark.parametrize(
    ("name", "output"),
    [
        ("空输出", ""),
        ("非 JSON", "nope"),
        ("未知字段", analysis_json(unexpected="x")),
        ("图片不一致", analysis_json((IMAGE_ID_TWO,))),
    ],
)
async def test_repeated_invalid_output_returns_output_invalid(name: str, output: str) -> None:
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(output, output)
    service = build_service(loader=loader, client=client)

    with pytest.raises(VisionOutputInvalidError) as excinfo:
        await service.analyze(build_request())

    assert client.call_count == 2, name
    assert isinstance(excinfo.value, VisionAnalysisError)
    assert excinfo.value.__cause__ is None

    if output:
        assert output not in str(excinfo.value)
        assert output not in repr(excinfo.value)


async def test_shape_error_twice_returns_output_invalid() -> None:
    """首次形状错误走 empty_output 修复，修复再次形状错误则最终失败。"""
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(VisionModelOutputError(), VisionModelOutputError())
    service = build_service(loader=loader, client=client)

    with pytest.raises(VisionOutputInvalidError):
        await service.analyze(build_request())

    assert client.call_count == 2
    assert client.calls[1]["messages"][2]["content"] == build_vision_repair_instruction(
        "empty_output"
    )


async def test_empty_output_triggers_exactly_one_repair_then_succeeds() -> None:
    """VisionModelOutputError 首次触发唯一一次修复，修复成功即返回。"""
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(VisionModelOutputError(), analysis_json())
    service = build_service(loader=loader, client=client)

    result = await service.analyze(build_request())

    assert result.repaired is True
    assert client.call_count == 2
    assert client.calls[1]["messages"][2]["content"] == build_vision_repair_instruction(
        "empty_output"
    )


# --------------------------------------------------------------------------
# 15.3.9 / 15.3.10 技术失败不修复、修复共享预算
# --------------------------------------------------------------------------


@pytest.mark.parametrize(
    ("name", "error"),
    [
        ("unavailable", VisionModelUnavailableError()),
        ("timeout", VisionModelTimeoutError()),
    ],
)
async def test_technical_failure_does_not_trigger_repair(
    name: str,
    error: VisionAnalysisError,
) -> None:
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(error)
    service = build_service(loader=loader, client=client)

    with pytest.raises(type(error)) as excinfo:
        await service.analyze(build_request())

    assert isinstance(excinfo.value, VisionAnalysisError), name
    assert client.call_count == 1, "技术失败不得启动格式修复调用"


async def test_total_timeout_on_first_call_does_not_trigger_repair() -> None:
    async def slow() -> str:
        await asyncio.sleep(3.0)
        return analysis_json()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(slow)
    service = build_service(
        loader=loader,
        client=client,
        runtime_settings=settings(vision_model_timeout_seconds=1.0),
    )

    with pytest.raises(VisionModelTimeoutError):
        await service.analyze(build_request())

    assert client.call_count == 1


async def test_repair_shares_the_remaining_total_budget() -> None:
    """首次占用大半预算后，修复不得重新获得完整超时。

    首次 0.65 秒返回非法输出。若修复能重置超时预算，它那 0.65 秒会跑完并
    返回合法 JSON，测试就会看到 repaired=True；只有共享预算才会超时。
    """

    async def slow_invalid() -> str:
        await asyncio.sleep(0.65)
        return "not json"

    async def slow_valid() -> str:
        await asyncio.sleep(0.65)
        return analysis_json()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(slow_invalid, slow_valid)
    service = build_service(
        loader=loader,
        client=client,
        runtime_settings=settings(vision_model_timeout_seconds=1.0),
    )

    with pytest.raises(VisionModelTimeoutError):
        await service.analyze(build_request())

    assert client.call_count == 2


# --------------------------------------------------------------------------
# 15.3.11 版本来源
# --------------------------------------------------------------------------


async def test_result_reports_configured_versions() -> None:
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json())

    runtime_settings = settings(
        vision_model="vision-model-x",
        vision_prompt_version="vision-prompt-v9",
        vision_schema_version="vision-schema-v4",
    )
    service = build_service(loader=loader, client=client, runtime_settings=runtime_settings)

    result = await service.analyze(build_request())

    assert result.model_name == "vision-model-x"
    assert result.prompt_version == "vision-prompt-v9"
    assert result.persistence_schema_version == "vision-schema-v4"
    assert result.analysis.schema_version == "1"
    assert client.calls[0]["model"] == "vision-model-x"
    assert "vision-prompt-v9" in client.calls[0]["messages"][0]["content"]


# --------------------------------------------------------------------------
# 15.3.12 修复请求的内容
# --------------------------------------------------------------------------


async def test_repair_request_carries_only_images_question_and_reason() -> None:
    original = "这不是 JSON，而且里面写着 https://objects.test/x?sig=fixed"
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(original, analysis_json())
    service = build_service(loader=loader, client=client)

    result = await service.analyze(build_request())

    assert result.repaired is True

    repair_messages = client.calls[1]["messages"]
    assert len(repair_messages) == 3
    assert repair_messages[2]["role"] == "user"
    assert repair_messages[2]["content"] == build_vision_repair_instruction("invalid_json")

    rendered = json.dumps(repair_messages, ensure_ascii=False)
    assert original not in rendered
    assert "objects.test" not in rendered
    assert "pydantic" not in rendered.lower()
    assert "validationerror" not in rendered.lower()
    assert "sig=" not in rendered


async def test_repair_request_keeps_the_original_images() -> None:
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient("bad", analysis_json())
    service = build_service(loader=loader, client=client)

    await service.analyze(build_request())

    assert content_parts(client, 1) == content_parts(client, 0)


async def test_repair_request_does_not_leak_pydantic_details() -> None:
    """结构非法时只用安全原因代码，不带字段路径或错误文本。"""
    raw = analysis_json(status="maybe")
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(raw, analysis_json())
    service = build_service(loader=loader, client=client)

    await service.analyze(build_request())

    instruction = client.calls[1]["messages"][2]["content"]
    assert instruction == build_vision_repair_instruction("invalid_schema")
    assert "status" not in instruction
    assert "maybe" not in instruction
    assert "input" not in instruction.lower()


# --------------------------------------------------------------------------
# 15.3.13 不泄露
# --------------------------------------------------------------------------


async def test_failures_do_not_leak_sensitive_values() -> None:
    digest = "a" * 64
    raw_output = f'{{"secret":"https://objects.test/a.png?sig=fixed","sha256":"{digest}"}}'
    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(raw_output, raw_output)
    service = build_service(loader=loader, client=client)

    with pytest.raises(VisionOutputInvalidError) as excinfo:
        await service.analyze(build_request())

    error = excinfo.value
    texts = [str(error), repr(error)]

    for item in (error.__cause__, error.__context__):
        if item is not None and not error.__suppress_context__:
            texts.append(f"{type(item).__name__}: {item}")

    for text in texts:
        assert "objects.test" not in text
        assert "sig=" not in text
        assert digest not in text
        assert b64_of(CONTENT_ONE) not in text
        assert raw_output not in text
        assert "sha256" not in text.lower()


# --------------------------------------------------------------------------
# 错误继承树（任务补充要求 3）
# --------------------------------------------------------------------------


def test_all_vision_errors_share_one_base() -> None:
    """四个视觉错误（外加请求门槛错误）都必须能被统一捕获。"""
    for error_type in (
        VisionModelUnavailableError,
        VisionModelTimeoutError,
        VisionModelOutputError,
        VisionOutputInvalidError,
        VisionRequestNotEligibleError,
    ):
        assert issubclass(error_type, VisionAnalysisError), error_type.__name__
        assert error_type is not VisionAnalysisError

    assert VisionOutputInvalidError.__module__ == "services.vision_analysis_service"
    assert VisionRequestNotEligibleError.__module__ == "services.vision_analysis_service"

    for error_type in (
        VisionModelUnavailableError,
        VisionModelTimeoutError,
        VisionModelOutputError,
    ):
        assert error_type.__module__ == "agent.clients.llm_client"

    # 四类错误彼此独立，不得互为子类。
    leaves = [
        VisionModelUnavailableError,
        VisionModelTimeoutError,
        VisionModelOutputError,
        VisionOutputInvalidError,
    ]
    for left in leaves:
        for right in leaves:
            if left is not right:
                assert not issubclass(left, right)


def test_service_reexports_model_errors_from_one_definition() -> None:
    """服务模块重新导出的模型错误必须与 llm_client 是同一个对象。"""
    import services.vision_analysis_service as service_module

    assert service_module.VisionAnalysisError is VisionAnalysisError
    assert service_module.VisionModelOutputError is VisionModelOutputError
    assert service_module.VisionModelTimeoutError is VisionModelTimeoutError
    assert service_module.VisionModelUnavailableError is VisionModelUnavailableError


# --------------------------------------------------------------------------
# 14.3 兼容复用：三个版本字段逐字一致才复用，且零下载、零模型调用
# --------------------------------------------------------------------------


def candidate_payload(
    analysis: dict[str, Any] | None = None,
    **overrides: Any,
) -> dict[str, Any]:
    """
    构造与 settings() 三个版本字段逐字一致的复用候选。

    默认值与服务配置相同：需要单独测试某个字段时用 overrides 覆盖。
    """
    payload: dict[str, Any] = {
        "analysis": (
            analysis
            if analysis is not None
            else json.loads(analysis_json())
        ),
        "model_name": "test-vision-model",
        "prompt_version": "vision-initial-v1",
        "persistence_schema_version": "vision-analysis-v1",
        "repaired": False,
    }
    payload.update(overrides)

    return payload


def build_request_with_candidate(
    **candidate_overrides: Any,
) -> AgentRuntimeRequest:
    return build_request(
        candidate=candidate_payload(**candidate_overrides)
    )


@pytest.mark.parametrize("repaired", [True, False])
async def test_compatible_candidate_reuses_without_network(
    repaired: bool,
) -> None:
    """
    三版本全相同：下载器与视觉模型调用次数都是零，来源事实原样保留。

    两个替身都刻意留空：下载器没有可返回的图片，模型脚本是空的，
    只要真的发生一次调用，本用例就会以断言失败而不是静默通过。
    """
    request = build_request_with_candidate(repaired=repaired)

    loader = FakeLoader()
    client = FakeVisionClient()
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert loader.call_count == 0
    assert client.call_count == 0

    assert result.model_name == "test-vision-model"
    assert result.prompt_version == "vision-initial-v1"
    assert result.persistence_schema_version == "vision-analysis-v1"
    assert result.repaired is repaired

    assert (
        result.analysis
        == request.reusable_vision_analysis.analysis
    )


@pytest.mark.parametrize(
    "field",
    [
        "model_name",
        "prompt_version",
        "persistence_schema_version",
    ],
)
async def test_incompatible_candidate_is_ignored_not_rejected(
    field: str,
) -> None:
    """
    任一版本字段不同都重新下载、读图，且不把不兼容当成用户错误。
    """
    request = build_request_with_candidate(
        **{field: "other-version"}
    )

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json())
    service = build_service(loader=loader, client=client)

    assert service.reuse_compatible_candidate(request) is None

    result = await service.analyze(request)

    assert loader.call_count == 1
    assert client.call_count == 1
    assert result.repaired is False


async def test_candidate_reuse_ignores_repaired() -> None:
    """repaired 只影响来源事实，不参与兼容判定。"""
    loader = FakeLoader()
    client = FakeVisionClient()
    service = build_service(loader=loader, client=client)

    reused = [
        service.reuse_compatible_candidate(
            build_request_with_candidate(repaired=value)
        )
        for value in (True, False)
    ]

    assert [
        result.repaired
        for result in reused
        if result is not None
    ] == [True, False]

    assert loader.call_count == 0
    assert client.call_count == 0


async def test_request_without_candidate_never_reuses() -> None:
    """没有候选时兼容判断返回 None，纯文字请求同样如此。"""
    loader = FakeLoader()
    client = FakeVisionClient()
    service = build_service(loader=loader, client=client)

    assert (
        service.reuse_compatible_candidate(build_request())
        is None
    )

    text_request = build_request(images=[])

    assert text_request.reusable_vision_analysis is None
    assert (
        service.reuse_compatible_candidate(text_request)
        is None
    )

    assert loader.call_count == 0
    assert client.call_count == 0


@pytest.mark.parametrize(
    "status",
    ["needs_clarification", "needs_reupload"],
)
async def test_non_sufficient_candidate_reuses_without_network(
    status: str,
) -> None:
    """非充分候选兼容时同样零调用，状态原样交给上层短路。"""
    request = build_request_with_candidate(
        analysis=json.loads(analysis_json(status=status))
    )

    loader = FakeLoader()
    client = FakeVisionClient()
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert loader.call_count == 0
    assert client.call_count == 0
    assert result.analysis.status == status


# --------------------------------------------------------------------------
# 任务 12：澄清继续的读图路径
# --------------------------------------------------------------------------

CLARIFICATION_ID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

CLARIFICATION_SOURCE_MESSAGE_ID = (
    "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

CLARIFICATION_SOURCE_RUN_ID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"

CLARIFICATION_SOURCE_QUESTION = "如图，AB 垂直于 CD，求角 x 的度数。"

# 必须与 analysis_json(status="needs_clarification") 里的问题逐字一致：
# 协议要求上下文的澄清问题与来源分析逐字相同。
CLARIFICATION_QUESTION = "请问题干最后一行写的是什么？"

CLARIFICATION_ANSWER = "题干最后一行写的是求角 ABC 的度数。"

# 模型在澄清路径上再次追问时必须被丢掉的标记：任何一处残留都会
# 让收口分析带着上一轮内容进入新运行。
LEAK_TRANSCRIPT = "LEAK-TRANSCRIPT"

LEAK_OBSERVATION = "LEAK-OBSERVATION"

LEAK_NOTE = "LEAK-NOTE"

LEAK_UNCERTAINTY = "LEAK-UNCERTAINTY"

LEAK_PROBLEM = "LEAK-PROBLEM"

LEAK_QUESTION = "LEAK-QUESTION"

LEAK_MARKERS = (
    LEAK_TRANSCRIPT,
    LEAK_OBSERVATION,
    LEAK_NOTE,
    LEAK_UNCERTAINTY,
    LEAK_PROBLEM,
    LEAK_QUESTION,
)


def clarification_context(
    image_ids: tuple[str, ...] = (IMAGE_ID_ONE,),
) -> dict[str, Any]:
    """构造与当前图片逐项一致的澄清上下文。"""
    return {
        "id": CLARIFICATION_ID,
        "source_message_id": CLARIFICATION_SOURCE_MESSAGE_ID,
        "source_run_id": CLARIFICATION_SOURCE_RUN_ID,
        "source_question_content": CLARIFICATION_SOURCE_QUESTION,
        "clarification_question": CLARIFICATION_QUESTION,
        "answer_content": CLARIFICATION_ANSWER,
        "source_vision_analysis": candidate_payload(
            analysis=json.loads(
                analysis_json(
                    image_ids,
                    status="needs_clarification",
                )
            )
        ),
    }


def build_clarification_request(
    *,
    images: list[dict[str, Any]] | None = None,
    candidate: dict[str, Any] | None = None,
) -> AgentRuntimeRequest:
    if images is None:
        images = [image_payload(1, IMAGE_ID_ONE, CONTENT_ONE)]

    identifiers = tuple(image["id"] for image in images)

    return build_request(
        images=images,
        question=CLARIFICATION_ANSWER,
        candidate=candidate,
        clarification=clarification_context(identifiers),
    )


# 诊断日志不依赖真实模型/存储；原有协议、调用次数与超时用例仍完整保留。
@pytest.mark.parametrize(("output", "reason", "path", "error_type"), [
    ('{"schema_version":', "invalid_json", None, None),
    ("[]", "invalid_json", None, None),
    (analysis_json(schema_version="secret-enum-value"), "invalid_schema", ["schema_version"], "literal_error"),
    (analysis_json(images=[{"id": IMAGE_ID_ONE, "ordinal": 1, "observations": [
        {"text": "private-observation", "evidence_source": "explicit_text", "confidence": 9}
    ]}]), "invalid_schema", ["images", 0, "observations", 0, "confidence"], "less_than_equal"),
    (analysis_json((IMAGE_ID_TWO,)), "image_mismatch", None, None),
    (analysis_json(combined_problem_text="x" * MAX_OUTPUT_BYTES), "output_too_large", None, None),
], ids=["json_syntax", "json_shape", "schema_literal", "nested_range", "image_identity", "output_size"])
async def test_diagnostics_record_both_attempts_without_weakening_validation(
    output, reason, path, error_type, vision_logs,
):
    client = FakeVisionClient(output, output)
    service = build_service(loader=FakeLoader(loaded_images()), client=client)
    request = build_request().model_copy(update={
        "request_id": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
    })
    with pytest.raises(VisionOutputInvalidError):
        await service.analyze(request)
    records, messages = vision_logs
    failures = [row for row in records if row["event"] == "validation_failed"]
    assert [(row["stage"], row["attempt"], row["reason"]) for row in failures] == [
        ("initial", 1, reason), ("repair", 2, reason),
    ]
    assert client.call_count == 2
    assert all(row["output_bytes"] == len(output.encode("utf-8")) for row in failures)
    assert all(row["request_id"] == request.request_id and row["run_id"] == str(request.run_id) for row in records)
    assert records[-1]["event"] == "failed"
    assert records[-1]["reason"] == "vision_output_invalid"
    assert not any(row["event"] == "completed" for row in records)
    assert all(row["elapsed_ms"] >= 0 for row in records)
    if path is not None:
        assert any(issue["path"] == path and issue["type"] == error_type for issue in failures[0]["issues"])
    if reason == "invalid_json" and output != "[]":
        assert failures[0]["json_line"] == 1
        assert failures[0]["json_column"] > 1
    assert output not in "\n".join(messages)


@pytest.mark.parametrize("clarification", [False, True])
async def test_diagnostics_shape_failure_keeps_initial_and_clarification_call_limits(clarification, vision_logs):
    client = FakeVisionClient(VisionModelOutputError(), VisionModelOutputError())
    service = build_service(loader=FakeLoader(loaded_images()), client=client)
    request = build_clarification_request() if clarification else build_request()
    with pytest.raises(VisionOutputInvalidError):
        await service.analyze(request)
    failures = [row for row in vision_logs[0] if row["event"] == "validation_failed"]
    assert len(failures) == client.call_count == (1 if clarification else 2)
    assert failures[0]["stage"] == ("clarification" if clarification else "initial")
    assert all(row["reason"] == "empty_output" and row["output_bytes"] == 0 for row in failures)


async def test_diagnostics_redact_untrusted_keys_values_context_and_bound_issues(vision_logs):
    canary = "PRIVATE-CANARY-NEVER-LOG"
    malicious_key = f"https://private.invalid/image?sig={canary}"
    output = analysis_json(**{
        malicious_key + str(index): {"token": canary}
        for index in range(24)
    })
    request = build_request(question=canary).model_copy(update={"request_id": malicious_key})
    client = FakeVisionClient(output, output)
    service = build_service(loader=FakeLoader(loaded_images()), client=client)
    with pytest.raises(VisionOutputInvalidError):
        await service.analyze(request)
    records, messages = vision_logs
    failures = [row for row in records if row["event"] == "validation_failed"]
    assert failures[0]["issue_count"] == 24
    assert len(failures[0]["issues"]) == MAX_DIAGNOSTIC_ISSUES
    assert failures[0]["issues_truncated"] is True
    assert all(issue["path"] == ["[extra]"] for issue in failures[0]["issues"])
    assert all(row["request_id"] == "[non-uuid]" for row in records)
    rendered = "\n".join(messages)
    for secret in (canary, malicious_key, "objects.test", "sig=", "data:image", b64_of(CONTENT_ONE), "token", "input", "ctx"):
        assert secret not in rendered


@pytest.mark.parametrize("error", [
    VisionModelUnavailableError(), VisionModelTimeoutError(), VisionImageIntegrityError(),
    asyncio.CancelledError(), RuntimeError("PRIVATE-ERROR-TEXT"),
])
async def test_diagnostics_technical_errors_and_cancellation_keep_original_exception(error, vision_logs):
    is_download = isinstance(error, VisionImageIntegrityError)
    loader = FakeLoader(loaded_images(), error=error if is_download else None)
    client = FakeVisionClient(error)
    service = build_service(loader=loader, client=client)
    with pytest.raises(type(error)) as raised:
        await service.analyze(build_request())
    assert raised.value is error
    assert client.call_count == (0 if is_download else 1)
    last = vision_logs[0][-1]
    assert last["stage"] == ("download" if is_download else "initial")
    assert last["event"] == ("cancelled" if isinstance(error, asyncio.CancelledError) else "failed")
    assert "PRIVATE-ERROR-TEXT" not in "\n".join(vision_logs[1])


async def test_diagnostics_log_sink_failure_cannot_bypass_output_guard(monkeypatch):
    import services.vision_diagnostics as diagnostics

    def broken_log(*args, **kwargs):
        raise OSError("PRIVATE-LOG-SINK-ERROR")

    monkeypatch.setattr(diagnostics.logger, "log", broken_log)
    client = FakeVisionClient("not-json", "not-json")
    service = build_service(loader=FakeLoader(loaded_images()), client=client)
    with pytest.raises(VisionOutputInvalidError):
        await service.analyze(build_request())
    assert client.call_count == 2


async def test_diagnostics_concurrent_requests_never_share_attempt_or_stage(vision_logs):
    entered = 0
    both_entered = asyncio.Event()

    async def first():
        nonlocal entered
        entered += 1
        if entered == 2:
            both_entered.set()
        await asyncio.wait_for(both_entered.wait(), timeout=1)
        return "not-json"

    client_a = FakeVisionClient(first, analysis_json())
    client_b = FakeVisionClient(first, analysis_json(status="impossible-private-status"))
    service = build_service(loader=FakeLoader(loaded_images()), client=client_a)
    ids = ("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
    requests = [build_request().model_copy(update={"request_id": identifier}) for identifier in ids]
    results = await asyncio.gather(
        service.analyze(requests[0]),
        service.analyze(requests[1], client_override=client_b),
        return_exceptions=True,
    )
    assert isinstance(results[0], VisionAnalysisResult) and results[0].repaired
    assert isinstance(results[1], VisionOutputInvalidError)
    for identifier, last_event in zip(ids, ("completed", "failed")):
        rows = [row for row in vision_logs[0] if row["request_id"] == identifier]
        assert [(row["stage"], row["attempt"]) for row in rows if row["event"] == "model_call_started"] == [
            ("initial", 1), ("repair", 2),
        ]
        assert rows[-1]["event"] == last_event


async def test_diagnostics_repair_success_and_reuse_report_actual_work(vision_logs):
    client = FakeVisionClient("not-json", analysis_json())
    loader = FakeLoader(loaded_images())
    service = build_service(loader=loader, client=client)
    await service.analyze(build_request())
    assert vision_logs[0][-1]["event"] == "completed"
    assert vision_logs[0][-1]["repaired"] is True
    vision_logs[0].clear()
    await service.analyze(build_request(candidate=candidate_payload()))
    assert client.call_count == 2 and loader.call_count == 1
    assert [row["event"] for row in vision_logs[0]] == ["started", "candidate_reused", "completed"]
    assert vision_logs[0][-1]["stage"] == "reuse" and vision_logs[0][-1]["attempt"] == 0


async def test_quality_enum_failure_matches_reported_paths_and_is_not_silently_normalized(vision_logs):
    """复现日志里的两个非法枚举及 images 派生错误，不假装知道真实原值。"""
    raw = analysis_json(images=[{
        "id": IMAGE_ID_ONE, "ordinal": 1, "transcribed_text": "synthetic-text",
        "quality_issues": ["invented_quality_a", "invented_quality_b"],
    }])
    client = FakeVisionClient(raw, raw)
    service = build_service(loader=FakeLoader(loaded_images()), client=client)
    with pytest.raises(VisionOutputInvalidError):
        await service.analyze(build_request())
    failures = [row for row in vision_logs[0] if row["event"] == "validation_failed"]
    assert len(failures) == client.call_count == 2
    for failure in failures:
        assert failure["reason"] == "invalid_schema"
        assert [(issue["path"], issue["type"]) for issue in failure["issues"]] == [
            (["images", 0, "quality_issues", 0], "literal_error"),
            (["images", 0, "quality_issues", 1], "literal_error"),
            (["images"], "too_short"),
        ]
    assert "invented_quality" not in "\n".join(vision_logs[1])


@pytest.mark.parametrize("quality", [[], ["blur"], ["other"], ["cropped", "low_contrast"]])
async def test_quality_enum_valid_controls_remain_publishable(quality):
    raw = analysis_json(images=[{
        "id": IMAGE_ID_ONE, "ordinal": 1, "transcribed_text": "synthetic-text",
        "quality_issues": quality,
    }])
    client = FakeVisionClient(raw)
    service = build_service(loader=FakeLoader(loaded_images()), client=client)
    result = await service.analyze(build_request())
    assert list(result.analysis.images[0].quality_issues) == quality
    assert client.call_count == 1


def leaky_needs_clarification(
    image_ids: tuple[str, ...] = (IMAGE_ID_ONE,),
) -> str:
    """模型在澄清路径上再次追问，并顺带带上各种可识别内容。

    跨图说明只在确实有两张图时才能构造：协议要求它至少引用两张图。
    """
    payload: dict[str, Any] = {
        "images": [
            {
                "id": image_id,
                "ordinal": position,
                "transcribed_text": LEAK_TRANSCRIPT,
                "observations": [
                    {
                        "text": LEAK_OBSERVATION,
                        "evidence_source": "explicit_text",
                        "confidence": 0.5,
                    }
                ],
            }
            for position, image_id in enumerate(image_ids, start=1)
        ],
        "uncertainties": [{"description": LEAK_UNCERTAINTY, "image_ids": [image_ids[0]]}],
        "combined_problem_text": LEAK_PROBLEM,
        "clarification_question": LEAK_QUESTION,
    }

    if len(image_ids) > 1:
        payload["cross_image_notes"] = [
            {
                "text": LEAK_NOTE,
                "image_ids": list(image_ids[:2]),
                "evidence_source": "visual_layout",
                "confidence": 0.5,
            }
        ]

    return analysis_json(
        image_ids,
        status="needs_clarification",
        **payload,
    )


def messages_text(client: FakeVisionClient, call_index: int = 0) -> str:
    """把一次模型调用里的全部文本拼起来，用于提示词断言。"""
    messages = client.calls[call_index]["messages"]
    chunks: list[str] = []

    for message in messages:
        content = message["content"]

        if isinstance(content, str):
            chunks.append(content)

            continue

        for part in content:
            chunks.append(part.get("text", ""))

    return "\n".join(chunks)


async def test_clarification_path_reads_images_once_without_repair() -> None:
    """
    澄清路径只读一次图：没有修复调用，也没有第二次模型调用。

    模型脚本只放一份输出：只要真的发生第二次调用，替身会直接
    断言失败，而不是静默复用同一份文本。
    """
    request = build_clarification_request()

    assert request.clarification_context is not None

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json(status="sufficient"))
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert result.analysis.status == "sufficient"
    assert loader.call_count == 1
    assert client.call_count == 1
    assert result.repaired is False


async def test_clarification_prompt_carries_every_context_part() -> None:
    """
    澄清提示必须同时带上原问题、上次分析、疑点、澄清问题和回答。

    少任何一段，模型都只能看到一段脱离上下文的短句。
    """
    request = build_clarification_request()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json(status="sufficient"))
    service = build_service(loader=loader, client=client)

    await service.analyze(request)

    text = messages_text(client)

    assert CLARIFICATION_SOURCE_QUESTION in text
    assert CLARIFICATION_QUESTION in text
    assert CLARIFICATION_ANSWER in text
    # 疑点来自来源分析本身，不在操作符里重复一遍。
    assert "题干末尾看不清" in text
    assert "不可信" in text


async def test_clarification_prompt_uses_clarification_system_rules() -> None:
    """系统提示词是澄清专用的：只允许两种结论。"""
    request = build_clarification_request()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json(status="sufficient"))
    service = build_service(loader=loader, client=client)

    await service.analyze(request)

    system_prompt = client.calls[0]["messages"][0]["content"]

    assert isinstance(system_prompt, str)
    assert "只允许" in system_prompt
    assert "不得输出 needs_clarification" in system_prompt


async def test_clarification_needs_reupload_is_returned_as_is() -> None:
    """模型自己给出重传结论时原样返回，不再改写。"""
    request = build_clarification_request()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(analysis_json(status="needs_reupload"))
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert result.analysis.status == "needs_reupload"
    assert result.analysis.reupload_reason == "图片模糊，无法辨认题干"
    assert client.call_count == 1


async def test_clarification_closes_repeated_question_to_reupload() -> None:
    """
    再次追问必须收口成重传：固定安全原因，且不残留任何上一轮内容。

    收口分析是全新构造的：状态、原因和疑点都来自本服务的常量，
    每张图的转写与观察、跨图说明、完整题目文本和澄清问题全部丢弃。
    """
    request = build_clarification_request()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient(leaky_needs_clarification())
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)
    analysis = result.analysis

    assert analysis.status == "needs_reupload"
    assert analysis.reupload_reason == CLARIFICATION_REUPLOAD_REASON
    assert analysis.combined_problem_text is None
    assert analysis.clarification_question is None
    assert analysis.cross_image_notes == ()
    assert analysis.uncertainties
    assert analysis.uncertainties[0].description == (
        CLARIFICATION_REUPLOAD_UNCERTAINTY
    )

    assert len(analysis.images) == 1
    image = analysis.images[0]

    assert image.id == IMAGE_ID_ONE
    assert image.ordinal == 1
    assert image.transcribed_text == ""
    assert image.observations == ()
    assert image.quality_issues == ()

    assert result.repaired is False
    assert client.call_count == 1

    serialized = analysis.model_dump_json()

    for marker in LEAK_MARKERS:
        assert marker not in serialized
        assert marker not in str(analysis)


async def test_clarification_closing_reason_is_stable_across_images() -> None:
    """
    收口分析的图片集合来自当前请求：多图时逐张按序重建。

    每张图都必须带上空转写与空观察，不能只处理第一张；跨图说明
    也必须全部丢弃。
    """
    images = [
        image_payload(1, IMAGE_ID_ONE, CONTENT_ONE),
        image_payload(2, IMAGE_ID_TWO, CONTENT_TWO),
    ]
    request = build_clarification_request(images=images)

    loader = FakeLoader(loaded_images(2))
    client = FakeVisionClient(
        leaky_needs_clarification((IMAGE_ID_ONE, IMAGE_ID_TWO))
    )
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)
    analysis = result.analysis

    assert analysis.status == "needs_reupload"
    assert [image.id for image in analysis.images] == [
        IMAGE_ID_ONE,
        IMAGE_ID_TWO,
    ]
    assert [image.ordinal for image in analysis.images] == [1, 2]

    for image in analysis.images:
        assert image.transcribed_text == ""
        assert image.observations == ()

    assert analysis.cross_image_notes == ()
    assert analysis.uncertainties[0].image_ids == (
        IMAGE_ID_ONE,
        IMAGE_ID_TWO,
    )

    serialized = analysis.model_dump_json()

    for marker in (LEAK_NOTE, LEAK_TRANSCRIPT, LEAK_OBSERVATION):
        assert marker not in serialized


async def test_clarification_invalid_output_fails_without_repair() -> None:
    """结构非法是技术失败：不启动修复调用，调用次数仍然只有一次。"""
    request = build_clarification_request()

    loader = FakeLoader(loaded_images())
    client = FakeVisionClient("不是 JSON 对象")
    service = build_service(loader=loader, client=client)

    with pytest.raises(VisionOutputInvalidError):
        await service.analyze(request)

    assert client.call_count == 1


async def test_clarification_candidate_reuse_skips_every_call() -> None:
    """
    直接重试已持久化的澄清继续分析：候选兼容时零下载、零模型调用，
    澄清上下文仍留在请求上交给上层。
    """
    request = build_clarification_request(
        candidate=candidate_payload(
            analysis=json.loads(analysis_json(status="sufficient"))
        )
    )

    assert request.clarification_context is not None

    loader = FakeLoader()
    client = FakeVisionClient()
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert result.analysis.status == "sufficient"
    assert loader.call_count == 0
    assert client.call_count == 0


async def test_clarification_candidate_question_is_closed_to_reupload() -> None:
    """
    候选里带的是再次追问时同样收口：澄清继续永远不产生第三条澄清。
    """
    request = build_clarification_request(
        candidate=candidate_payload(
            analysis=json.loads(
                analysis_json(status="needs_clarification")
            )
        )
    )

    loader = FakeLoader()
    client = FakeVisionClient()
    service = build_service(loader=loader, client=client)

    result = await service.analyze(request)

    assert result.analysis.status == "needs_reupload"
    assert result.analysis.reupload_reason == CLARIFICATION_REUPLOAD_REASON
    assert loader.call_count == 0
    assert client.call_count == 0
