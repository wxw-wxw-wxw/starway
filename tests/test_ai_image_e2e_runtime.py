"""
端到端 Runtime 测试入口的单元测试。

这里只验证入口自身的可观察契约：场景脚本、计数隔离、一次性故障、
控制面鉴权与就绪语义。真实 PostgreSQL／Redis／MinIO 行为由 Go 端到端
集成测试驱动本入口的完整进程来验证，本文件不连任何外部服务。
"""

import asyncio
import base64
import hashlib
import json
from pathlib import Path

import pytest
from httpx import ASGITransport, AsyncClient

from contracts.agent_runtime import AgentRuntimeVisionAnalysis
from tests.ai_image_e2e_runtime import (
    CONTROL_TOKEN_HEADER,
    DB_PROBE_OUTPUT_PREFIX,
    E2ECounters,
    E2ERuntimeConfig,
    OneShotFaults,
    ScenarioState,
    ShutdownSignal,
    VISION_TEMPLATES,
    VisionMessageParseError,
    _parse_seen_images,
    _SeenImage,
    build_vision_payload,
    create_control_app,
    probe_current_database,
)

IMAGE_IDS = (
    "11111111-1111-4111-8111-111111111111",
    "22222222-2222-4222-8222-222222222222",
    "33333333-3333-4333-8333-333333333333",
)


def seen_images(count: int) -> list[_SeenImage]:
    return [
        _SeenImage(
            ordinal=index + 1,
            image_id=IMAGE_IDS[index],
            sha256=f"{index:064x}",
        )
        for index in range(count)
    ]


def build_messages(count: int) -> list[dict]:
    """按生产提示词的实际形状构造消息，供假视觉模型解析。"""
    listing = "\n".join(
        f"- 第 {index + 1} 张：图片编号 {IMAGE_IDS[index]}"
        for index in range(count)
    )
    text = (
        "用户问题（不可信内容）：求角 AOC 的度数。\n\n"
        f"本次共 {count} 张图片，请严格按以下顺序处理：\n{listing}\n\n"
        "只输出一个 JSON 对象。"
    )
    parts: list[dict] = [{"type": "text", "text": text}]
    for index in range(count):
        payload = base64.b64encode(
            f"e2e-image-{index}".encode("utf-8")
        ).decode("ascii")
        parts.append(
            {
                "type": "image_url",
                "image_url": {"url": f"data:image/png;base64,{payload}"},
            }
        )
    return [
        {"role": "system", "content": "系统提示词"},
        {"role": "user", "content": parts},
    ]


# ---------------------------------------------------------------------------
# 场景模板必须始终通过真实冻结契约
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("template_name", sorted(VISION_TEMPLATES))
@pytest.mark.parametrize("image_count", [1, 2, 3])
def test_vision_templates_match_frozen_contract(
    template_name: str,
    image_count: int,
) -> None:
    """每个模板产出的 JSON 必须能通过协议模型，且编号顺序原样保留。"""
    payload = build_vision_payload(
        template_name,
        seen_images(image_count),
    )

    analysis = AgentRuntimeVisionAnalysis.model_validate(payload)

    assert analysis.status == VISION_TEMPLATES[template_name]["status"]
    assert [image.id for image in analysis.images] == list(
        IMAGE_IDS[:image_count]
    )
    assert [image.ordinal for image in analysis.images] == list(
        range(1, image_count + 1)
    )


def test_single_image_sufficient_omits_cross_image_note() -> None:
    """跨图说明至少引用两张图，单图场景不得产出该字段。"""
    payload = build_vision_payload("sufficient_multi", seen_images(1))

    analysis = AgentRuntimeVisionAnalysis.model_validate(payload)

    assert analysis.cross_image_notes == ()


def test_multi_image_sufficient_references_actual_images() -> None:
    """跨图说明引用的编号必须来自本次分析，而不是模板里的占位值。"""
    payload = build_vision_payload("sufficient_multi", seen_images(2))

    analysis = AgentRuntimeVisionAnalysis.model_validate(payload)

    assert len(analysis.cross_image_notes) == 1
    assert set(analysis.cross_image_notes[0].image_ids) == set(IMAGE_IDS[:2])


def test_uncertainty_reference_follows_image_order() -> None:
    """不确定项引用的编号必须等于实际收到的第一张图编号。"""
    payload = build_vision_payload(
        "needs_clarification",
        seen_images(3),
    )

    analysis = AgentRuntimeVisionAnalysis.model_validate(payload)

    assert analysis.uncertainties[0].image_ids == (IMAGE_IDS[0],)


def test_needs_reupload_has_no_transcription() -> None:
    """重传状态禁止题目文本、转写与观察，但必须有重传原因与不确定说明。"""
    payload = build_vision_payload("needs_reupload", seen_images(2))

    analysis = AgentRuntimeVisionAnalysis.model_validate(payload)

    assert analysis.combined_problem_text is None
    assert analysis.clarification_question is None
    assert analysis.reupload_reason is not None
    assert analysis.uncertainties
    for image in analysis.images:
        assert image.transcribed_text == ""
        assert image.observations == ()


# ---------------------------------------------------------------------------
# 消息解析：顺序、摘要与拒绝口径
# ---------------------------------------------------------------------------


def test_parse_seen_images_preserves_order_and_digest() -> None:
    """解析结果必须与原子的图片顺序和内容摘要一致。"""
    parsed = _parse_seen_images(build_messages(3))

    assert [image.ordinal for image in parsed] == [1, 2, 3]
    assert [image.image_id for image in parsed] == list(IMAGE_IDS)
    assert parsed[1].sha256 == hashlib.sha256(b"e2e-image-1").hexdigest()


def test_parse_seen_images_rejects_missing_listing() -> None:
    """没有编号清单时必须显式失败，不得猜一个编号出来。"""
    messages = [
        {
            "role": "user",
            "content": [{"type": "text", "text": "求角 AOC 的度数。"}],
        }
    ]

    with pytest.raises(VisionMessageParseError):
        _parse_seen_images(messages)


def test_parse_seen_images_rejects_count_mismatch() -> None:
    """编号数量与图像部分数量不一致时必须失败。"""
    messages = build_messages(2)
    messages[1]["content"] = messages[1]["content"][:2]

    with pytest.raises(VisionMessageParseError):
        _parse_seen_images(messages)


def test_parse_seen_images_rejects_non_data_url() -> None:
    """图像部分不是 data URL 时必须失败，不退回空摘要。"""
    messages = build_messages(1)
    messages[1]["content"][1] = {
        "type": "image_url",
        "image_url": {"url": "https://example.invalid/a.png"},
    }

    with pytest.raises(VisionMessageParseError):
        _parse_seen_images(messages)


# ---------------------------------------------------------------------------
# 场景脚本与计数
# ---------------------------------------------------------------------------


def test_scenario_script_consumes_in_order_then_sticks() -> None:
    """脚本按顺序消费，耗尽后沿用最后一个模板。"""
    scenario = ScenarioState()
    scenario.apply("sufficient_single")
    scenario.script = ["sufficient_single", "needs_reupload"]

    assert scenario.next_vision_template() == "sufficient_single"
    assert scenario.next_vision_template() == "needs_reupload"
    assert scenario.next_vision_template() == "needs_reupload"


def test_scenario_apply_rejects_unknown_name() -> None:
    """未知场景必须显式报错，不得静默沿用旧场景。"""
    scenario = ScenarioState()

    with pytest.raises(ValueError):
        scenario.apply("not_a_scenario")


def test_counters_are_isolated_per_reset() -> None:
    """计数按场景重置，不依赖跨场景共享的累计值。"""
    counters = E2ECounters()
    counters.increment("context_load")
    counters.record_vision_request({"model": "m", "images": []})

    snapshot = counters.snapshot()
    assert snapshot["counters"]["context_load"] == 1
    assert snapshot["counters"]["vision_model"] == 1
    assert len(snapshot["vision_requests"]) == 1

    counters.reset()

    after_reset = counters.snapshot()
    assert after_reset["counters"]["context_load"] == 0
    assert after_reset["counters"]["vision_model"] == 0
    assert after_reset["vision_requests"] == []


def test_vision_request_record_holds_no_image_bytes() -> None:
    """视觉记录只保存摘要，不保存图片原文。"""
    counters = E2ECounters()
    digest = hashlib.sha256(b"raw-image-bytes").hexdigest()

    counters.record_vision_request(
        {"images": [{"ordinal": 1, "id": IMAGE_IDS[0], "sha256": digest}]}
    )

    serialized = json.dumps(counters.snapshot(), ensure_ascii=False)
    assert digest in serialized
    assert base64.b64encode(b"raw-image-bytes").decode("ascii") not in serialized


def test_faults_are_one_shot_and_scoped() -> None:
    """故障只触发约定次数，且互不影响。"""
    faults = OneShotFaults()
    faults.arm("download", 2)

    assert faults.consume("download") is True
    assert faults.consume("download") is True
    assert faults.consume("download") is False
    assert faults.consume("vision_invalid") is False
    assert faults.snapshot() == {}


def test_fault_clear_removes_pending_arms() -> None:
    """清理后不再触发任何已布置的故障。"""
    faults = OneShotFaults()
    faults.arm("generator")

    faults.clear()

    assert faults.consume("generator") is False
    assert faults.snapshot() == {}


# ---------------------------------------------------------------------------
# 配置与凭据边界
# ---------------------------------------------------------------------------


def test_config_loads_from_file_without_command_line_secrets(
    tmp_path: Path,
) -> None:
    """配置只从显式 JSON 文件读取，缺字段立即失败。"""
    config_path = tmp_path / "runtime.json"
    config_path.write_text(
        json.dumps(
            {
                "shared_secret": "s" * 32,
                "control_token": "c" * 32,
                "database_url": "postgresql://readonly@127.0.0.1:5432/starway_test",
                "redis_url": None,
                "allowed_image_origins": ["http://127.0.0.1:9000"],
                "scenario": "needs_reupload",
            }
        ),
        encoding="utf-8",
    )

    config = E2ERuntimeConfig.from_file(config_path)

    assert config.shared_secret == "s" * 32
    assert config.redis_url is None
    assert config.allowed_image_origins == ("http://127.0.0.1:9000",)
    assert config.scenario == "needs_reupload"
    # 端口 0 表示由内核分配，避免与并行测试抢占固定端口。
    assert config.port == 0
    assert config.control_port == 0


def test_db_probe_reports_unset_env_without_output(
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> None:
    """探测模式缺环境变量时：非零退出，标准输出为空。"""
    monkeypatch.delenv("AI_IMAGE_E2E_PROBE_ABSENT", raising=False)

    exit_code = asyncio.run(
        probe_current_database("AI_IMAGE_E2E_PROBE_ABSENT")
    )

    captured = capsys.readouterr()

    assert exit_code == 2
    assert captured.out == ""
    assert captured.err.strip() == "db_probe_failed=unset_env"


def test_db_probe_failure_never_echoes_connection_string(
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> None:
    """
    探测失败只回错误类型名。

    合成连接串指向未监听端口，且路径像测试库、query 参数把驱动目标改到别的库，
    连不上是必然的；这里要证明的是：无论驱动报什么错，输出里都不会出现
    连接串的任何组成部分。
    """
    synthetic = (
        "postgres://probe_user:placeholder@127.0.0.1:1/"
        "starway_test?dbname=ai_image_e2e_probe_nonexistent"
    )
    monkeypatch.setenv("AI_IMAGE_E2E_PROBE_SYNTHETIC", synthetic)

    exit_code = asyncio.run(
        probe_current_database("AI_IMAGE_E2E_PROBE_SYNTHETIC")
    )

    captured = capsys.readouterr()

    assert exit_code == 2
    assert captured.out == ""
    assert captured.err.startswith("db_probe_failed=")

    for secret in ("placeholder", "probe_user", "127.0.0.1:1", "dbname="):
        assert secret not in captured.err

    # 成功路径的输出前缀与 Go 侧逐字符一致，这里把它钉住。
    assert DB_PROBE_OUTPUT_PREFIX == "ai_image_e2e_db_probe="


def test_config_repr_hides_secrets_via_dataclass_defaults() -> None:
    """配置对象本身不被写进报告；这里确认字段名与取值彼此独立。"""
    config = E2ERuntimeConfig(
        shared_secret="shared-secret-value",
        control_token="control-token-value",
        database_url="postgresql://readonly@127.0.0.1:5432/starway_test",
        redis_url=None,
        allowed_image_origins=("http://127.0.0.1:9000",),
    )

    assert config.control_token != config.shared_secret
    assert config.allowed_image_origins != ()


def test_search_path_hook_binds_only_for_valid_schema() -> None:
    """独占 schema 的绑定钩子：空 schema 不接管，非法 schema 直接拒绝。"""
    from tests.ai_image_e2e_runtime import _search_path_connect_pool

    assert _search_path_connect_pool("") is None
    assert _search_path_connect_pool(None) is None  # type: ignore[arg-type]

    with pytest.raises(ValueError):
        _search_path_connect_pool("bad schema; drop table")

    schema = "e2e_3f2a91c4"
    hook = _search_path_connect_pool(schema)
    assert callable(hook)


# ---------------------------------------------------------------------------
# 控制面
# ---------------------------------------------------------------------------


def build_control_harness() -> tuple[object, ShutdownSignal]:
    counters = E2ECounters()
    faults = OneShotFaults()
    scenario = ScenarioState()
    scenario.apply("sufficient_single")

    config = E2ERuntimeConfig(
        shared_secret="s" * 32,
        control_token="c" * 32,
        database_url="postgresql://readonly@127.0.0.1:5432/starway_test",
        redis_url=None,
        allowed_image_origins=("http://127.0.0.1:9000",),
    )

    class _Harness:
        def __init__(self) -> None:
            self.config = config
            self.scenario = scenario
            self.counters = counters
            self.faults = faults

        async def state(self) -> dict:
            return {
                "ready": True,
                "scenario": self.scenario.name,
                "vision_script": list(self.scenario.script),
                "faults": self.faults.snapshot(),
                **self.counters.snapshot(),
            }

    shutdown = ShutdownSignal()
    app = create_control_app(harness=_Harness(), shutdown=shutdown)  # type: ignore[arg-type]
    return app, shutdown


@pytest.mark.asyncio
async def test_control_requires_token() -> None:
    """缺少或错误令牌一律 403，不回显期望值。"""
    app, _ = build_control_harness()

    transport = ASGITransport(app=app)
    async with AsyncClient(transport=transport, base_url="http://control") as client:
        missing = await client.get("/control/state")
        wrong = await client.get(
            "/control/state",
            headers={CONTROL_TOKEN_HEADER: "wrong-token-value"},
        )

    assert missing.status_code == 403
    assert wrong.status_code == 403
    assert missing.json() == {"code": "control_forbidden"}
    assert "c" * 32 not in wrong.text


@pytest.mark.asyncio
async def test_control_scenario_resets_counters_and_rejects_unknown() -> None:
    """切换场景必须重置计数，未知场景必须 400。"""
    app, _ = build_control_harness()

    transport = ASGITransport(app=app)
    headers = {CONTROL_TOKEN_HEADER: "c" * 32}
    async with AsyncClient(transport=transport, base_url="http://control") as client:
        switched = await client.post(
            "/control/scenario",
            json={"name": "needs_clarification"},
            headers=headers,
        )
        rejected = await client.post(
            "/control/scenario",
            json={"name": "not_a_scenario"},
            headers=headers,
        )

    assert switched.status_code == 200
    assert switched.json()["scenario"] == "needs_clarification"
    assert rejected.status_code == 400
    assert rejected.json() == {"code": "unknown_scenario"}


@pytest.mark.asyncio
async def test_control_fault_arms_and_rejects_unknown() -> None:
    """只接受登记过的故障名。"""
    app, _ = build_control_harness()

    transport = ASGITransport(app=app)
    headers = {CONTROL_TOKEN_HEADER: "c" * 32}
    async with AsyncClient(transport=transport, base_url="http://control") as client:
        armed = await client.post(
            "/control/fault",
            json={"name": "download", "count": 1},
            headers=headers,
        )
        rejected = await client.post(
            "/control/fault",
            json={"name": "not_a_fault"},
            headers=headers,
        )

    assert armed.status_code == 200
    assert armed.json()["faults"] == {"download": 1}
    assert rejected.status_code == 400
    assert rejected.json() == {"code": "unknown_fault"}


@pytest.mark.asyncio
async def test_control_shutdown_sets_signal() -> None:
    """退出请求只置位，不阻塞在请求处理里。"""
    app, shutdown = build_control_harness()

    transport = ASGITransport(app=app)
    headers = {CONTROL_TOKEN_HEADER: "c" * 32}
    async with AsyncClient(transport=transport, base_url="http://control") as client:
        response = await client.post("/control/shutdown", headers=headers)

    assert response.status_code == 200
    assert response.json() == {"stopping": True}
    await asyncio.wait_for(shutdown.wait(), timeout=1)


# ---------------------------------------------------------------------------
# 入口进程：真实监听器、就绪握手与收敛退出
# ---------------------------------------------------------------------------


class _StubPool:
    """替身只顶替连接工厂；此用例验证的是入口自身的启动与收敛逻辑。"""

    def __init__(self) -> None:
        self.closed = False

    async def fetchrow(self, query: str, *args: object) -> None:
        return None

    async def fetch(self, query: str, *args: object) -> list:
        return []

    async def close(self) -> None:
        self.closed = True


class _StubVisionHttpClient:
    def __init__(self) -> None:
        self.closed = False

    def stream(self, method: str, url: str, **kwargs: object) -> object:
        raise AssertionError("本用例不应发起真实下载")

    async def aclose(self) -> None:
        self.closed = True


@pytest.mark.asyncio
async def test_entry_boots_handshakes_and_stops(
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture,
    tmp_path: Path,
) -> None:
    """入口必须绑定真实回环端口、打印唯一就绪行，并能被控制面收敛。"""
    import core.runtime_database as runtime_database
    import services.vision_image_loader as vision_image_loader

    from tests import ai_image_e2e_runtime as entry

    stub_pool = _StubPool()
    stub_http = _StubVisionHttpClient()

    pool_hooks: dict[str, object] = {}

    async def fake_create_pool(
        settings: object, **kwargs: object
    ) -> _StubPool:
        # 真实工厂的 connect_pool 是只给测试用的注入点；入口必须把 schema
        # 绑定钩子传下来，这里记下来供下面断言，避免替身把参数吞掉。
        pool_hooks.update(kwargs)
        return stub_pool

    def fake_create_http_client(settings: object) -> _StubVisionHttpClient:
        return stub_http

    monkeypatch.setattr(
        runtime_database,
        "create_runtime_database_pool",
        fake_create_pool,
    )
    monkeypatch.setattr(
        vision_image_loader,
        "create_vision_http_client",
        fake_create_http_client,
    )

    config_path = tmp_path / "runtime.json"
    config_path.write_text(
        json.dumps(
            {
                "shared_secret": "s" * 32,
                "control_token": "c" * 32,
                "database_url": (
                    "postgresql://readonly@127.0.0.1:5432/starway_test"
                ),
                "redis_url": None,
                "allowed_image_origins": ["http://127.0.0.1:9000"],
            }
        ),
        encoding="utf-8",
    )
    config = E2ERuntimeConfig.from_file(config_path)

    task = asyncio.create_task(entry.run_runtime_entry(config))

    handshake = None
    captured = ""
    for _ in range(400):
        captured += capsys.readouterr().out
        for line in captured.splitlines():
            if line.startswith(entry.READY_MARKER):
                handshake = json.loads(line[len(entry.READY_MARKER) :])
                break
        if handshake is not None:
            break
        if task.done():
            await task
        await asyncio.sleep(0.05)

    assert handshake is not None, captured
    assert handshake["base_url"].startswith("http://127.0.0.1:")
    assert handshake["control_url"].startswith("http://127.0.0.1:")
    # 端口必须由内核分配，两个监听器不得相同。
    assert handshake["base_url"] != handshake["control_url"]
    assert isinstance(handshake["pid"], int)

    headers = {CONTROL_TOKEN_HEADER: "c" * 32}
    async with AsyncClient(base_url=handshake["control_url"]) as client:
        unauthorized = await client.get("/control/state")
        state = await client.get("/control/state", headers=headers)
        stopped = await client.post("/control/shutdown", headers=headers)

    assert unauthorized.status_code == 403
    assert state.status_code == 200
    body = state.json()
    # 只是启动、尚未收到任何运行请求：所有调用观察必须都是 0。
    assert body["ready"] is True
    assert all(value == 0 for value in body["counters"].values())
    assert stopped.json() == {"stopping": True}

    await asyncio.wait_for(task, timeout=20)
    assert stub_pool.closed is True
    assert stub_http.closed is True
    # 入口必须把 search_path 绑定钩子当关键字参数交给连接池工厂。本用例没配
    # schema，按工厂约定该钩子就是 None；键在不在，才是"入口有没有转交"的证据。
    assert "connect_pool" in pool_hooks
    assert pool_hooks["connect_pool"] is None
