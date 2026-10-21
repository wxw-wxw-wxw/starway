"""双路径任务 4：图片细节观察的受控访问、安全加载、字节缓存与结果整形。

只使用 HTTP 替身（MockTransport／绑定 127.0.0.1 的回环服务器）、假视觉依赖
与合成图片字节；不连接付费供应商、不上传或删除对象存储、不读取进程环境。

关键安全性质用真实回环 HTTP 服务器验证（请求构造隔离、协议头有效、Set-Cookie
后的下一轮仍无 Cookie）。MockTransport 只用于补充构造分支（有界读取、伪造
Content-Length、内容编码、取消）。
"""

from __future__ import annotations

import ast
import asyncio
import base64
import hashlib
import http.server
import io
import json
import pathlib
import threading
import time
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from typing import Any, Callable
from uuid import UUID, uuid4

import httpx
import pytest
from PIL import Image

from agent.dual_path.image_observation import (
    INTERNAL_IMAGE_ACCESS_PATH,
    LOCAL_ACCESS_TIMEOUT_SECONDS,
    MAX_ACCESS_RESPONSE_BYTES,
    MAX_CACHED_IMAGE_BYTES,
    MAX_CACHED_IMAGES,
    MAX_OBSERVATION_ITEM_CHARACTERS,
    MAX_OBSERVATION_ITEMS_PER_GROUP,
    MAX_OBSERVATION_OUTPUT_CHARACTERS,
    OBSERVATION_PROMPT_VERSION,
    CachedImageBytes,
    ConservativeImageTokenEstimator,
    HttpImageAccessProvider,
    ImageAccessBatch,
    ImageAccessGrant,
    ImageAccessRequest,
    ImageObservationAccessDenied,
    ImageObservationAccessTimeout,
    ImageObservationDownloadFailed,
    ImageObservationDownloadTimeout,
    ImageObservationItem,
    ImageObservationOriginNotAllowed,
    ImageObservationResult,
    ImageObservationResultInvalid,
    ImageObservationUnavailable,
    MeasuredVisionObservation,
    RunImageByteCache,
    VisionLoaderDownloader,
    VisionObservationAttemptTimeout,
    VisionObservationAttemptTransient,
    VisionObservationCapability,
    VisionObservationContractViolation,
    build_observation_messages,
    build_observation_system_prompt,
    build_observation_user_text,
    estimate_observation_tokens,
    parse_image_observation_output,
    prepare_image_observation,
    vision_dependency_precheck,
)
from agent.dual_path.tool_adapters import ModelAttemptMeter, build_tool_excerpt
from agent.dual_path.tool_types import (
    MAX_OBSERVE_IMAGE_IDS,
    MAX_OBSERVE_IMAGE_TARGET_CHARACTERS,
    ObserveImageArguments,
    TrustedImageDirectory,
    TrustedImageReference,
)
from agent.dual_path.usage import ModelTokenEstimate
from core.runtime_config import AgentRuntimeSettings
from services.token_budget import estimate_text_tokens
from services.vision_image_loader import LoadedVisionImage, VisionImageLoader

SHARED_SECRET = "image-observation-test-placeholder-secret-01"

PNG_MIME = "image/png"

# 泄露断言用的合成标记：绝不能出现在错误文本、repr、证据或摘录里。
SIGNED_URL_MARKER = "SENSITIVE-SIGNED-URL-MARKER"
SECRET_MARKER = "SENSITIVE-SHARED-SECRET-MARKER"
CONTENT_MARKER = b"SENSITIVE-IMAGE-BYTES-MARKER"


# ---------------------------------------------------------------------------
# 合成数据工厂
# ---------------------------------------------------------------------------


def png_bytes(
    *,
    size: tuple[int, int] = (8, 6),
    color: tuple[int, int, int] = (10, 120, 200),
    marker: bytes | None = None,
) -> bytes:
    """生成真实可解码的 PNG；marker 追加为 tEXt 块外的原始注释不影响解码。"""
    buffer = io.BytesIO()
    Image.new("RGB", size, color).save(buffer, format="PNG")
    return buffer.getvalue()


def digest_of(content: bytes) -> str:
    return hashlib.sha256(content).hexdigest()


def _reference(
    *,
    image_id: UUID | None = None,
    ordinal: int = 1,
    content: bytes | None = None,
    mime_type: str = PNG_MIME,
    width: int = 8,
    height: int = 6,
    sha256: str | None = None,
    size_bytes: int | None = None,
) -> TrustedImageReference:
    payload = png_bytes(size=(width, height)) if content is None else content
    return TrustedImageReference(
        image_id=image_id or uuid4(),
        ordinal=ordinal,
        mime_type=mime_type,
        size_bytes=len(payload) if size_bytes is None else size_bytes,
        width=width,
        height=height,
        sha256=digest_of(payload) if sha256 is None else sha256,
    )


def _directory(
    *,
    references: tuple[TrustedImageReference, ...] | None = None,
    user_id: UUID | None = None,
    **overrides: object,
) -> TrustedImageDirectory:
    values: dict[str, object] = {
        "user_id": user_id or uuid4(),
        "conversation_id": uuid4(),
        "run_id": uuid4(),
        "request_id": "req-img-0001",
        "source_message": uuid4(),
        "images": references
        if references is not None
        else (_reference(ordinal=1),),
    }
    values.update(overrides)
    return TrustedImageDirectory(**values)  # type: ignore[arg-type]


def _request(
    *,
    directory: TrustedImageDirectory,
    renew: bool = True,
    image_ids: tuple[str, ...] | None = None,
) -> ImageAccessRequest:
    chosen = image_ids or tuple(str(item.image_id) for item in directory.images)
    return ImageAccessRequest(
        user_id=directory.user_id,
        conversation_id=directory.conversation_id,
        run_id=directory.run_id,
        request_id=directory.request_id,
        message_id=directory.source_message,
        image_ids=chosen,
        renew=renew,
    )


def _grant(
    *,
    reference: TrustedImageReference,
    state: str = "accessible",
    fetch_url: str | None = "http://127.0.0.1:1/signed/secret",
    url_expires_at: datetime | None = None,
) -> ImageAccessGrant:
    if url_expires_at is None and fetch_url is not None:
        url_expires_at = datetime.now(timezone.utc) + timedelta(minutes=1)
    return ImageAccessGrant(
        image_id=reference.image_id,
        ordinal=reference.ordinal,
        state=state,  # type: ignore[arg-type]
        sha256=reference.sha256,
        mime_type=reference.mime_type,
        size_bytes=reference.size_bytes,
        width=reference.width,
        height=reference.height,
        fetch_url=fetch_url,
        url_expires_at=url_expires_at,
    )


def _batch(
    *,
    grants: tuple[ImageAccessGrant, ...],
    observed_at: datetime | None = None,
) -> ImageAccessBatch:
    return ImageAccessBatch(
        observed_at=observed_at or datetime.now(timezone.utc),
        images=grants,
    )


def _loaded_from_reference(
    reference: TrustedImageReference, content: bytes
) -> LoadedVisionImage:
    return LoadedVisionImage(
        id=str(reference.image_id),
        ordinal=reference.ordinal,
        mime_type=reference.mime_type,
        width=reference.width,
        height=reference.height,
        content=content,
    )


def _grant_payload(
    *,
    image_id: str,
    ordinal: int,
    state: str = "accessible",
    sha256: str = "a" * 64,
    mime_type: str = PNG_MIME,
    size_bytes: int = 8,
    width: int = 8,
    height: int = 6,
    fetch_url: str | None = None,
    url_expires_at: str | None = None,
) -> dict[str, object]:
    return {
        "image_id": image_id,
        "ordinal": ordinal,
        "state": state,
        "sha256": sha256,
        "mime_type": mime_type,
        "size_bytes": size_bytes,
        "width": width,
        "height": height,
        "fetch_url": fetch_url,
        "url_expires_at": url_expires_at,
    }


def _access_payload(
    *,
    image_ids: tuple[str, ...],
    renew: bool,
    observed_at: str | None = None,
    fetch_origin: str = "http://127.0.0.1:1",
) -> dict[str, object]:
    now = datetime.now(timezone.utc)
    grants = []
    for position, image_id in enumerate(image_ids, start=1):
        fetch_url = None
        expires = None
        if renew:
            fetch_url = f"{fetch_origin}/signed/{position}/{SIGNED_URL_MARKER}"
            expires = (now + timedelta(minutes=1)).isoformat()
        grants.append(
            _grant_payload(
                image_id=image_id, ordinal=position, fetch_url=fetch_url, url_expires_at=expires
            )
        )
    return {
        "observed_at": observed_at or now.isoformat(),
        "images": grants,
    }


# ---------------------------------------------------------------------------
# 回环 HTTP 服务器（真实 socket，只绑定 127.0.0.1）
# ---------------------------------------------------------------------------


class _LoopbackExchange:
    """一次请求的服务端视图；只暴露测试需要的写入原语。"""

    def __init__(self, handler: "_LoopbackHandler") -> None:
        self._handler = handler

    @property
    def request_headers(self):  # noqa: ANN201 - 标准库消息对象
        return self._handler.headers

    def write_json(self, status: int, payload: object, *, extra_headers: dict[str, str] | None = None) -> None:
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self._handler.send_response(status)
        for name, value in (extra_headers or {}).items():
            self._handler.send_header(name, value)
        self._handler.send_header("Content-Type", "application/json")
        self._handler.send_header("Content-Length", str(len(body)))
        self._handler.end_headers()
        self._handler.wfile.write(body)

    def write_json_in_chunks(
        self,
        status: int,
        payload: object,
        *,
        chunk_size: int,
        gap_seconds: float,
    ) -> None:
        """分块慢速写出正文：块间隔都小于读取级超时，整次读取可超过总期限。"""
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self._handler.send_response(status)
        self._handler.send_header("Content-Type", "application/json")
        self._handler.send_header("Content-Length", str(len(body)))
        self._handler.end_headers()
        for start in range(0, len(body), chunk_size):
            self._handler.wfile.write(body[start : start + chunk_size])
            self._handler.wfile.flush()
            if start + chunk_size < len(body):
                self.sleep(gap_seconds)

    def sleep(self, seconds: float) -> None:
        threading.Event().wait(seconds)


class _LoopbackHandler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "LoopbackAccessServer"
    sys_version = ""

    def log_message(self, format: str, *args: object) -> None:  # noqa: A002 - 标准库签名
        """不回显访问日志：路径与查询参数可能含签名地址。"""

    def do_POST(self) -> None:  # noqa: N802 - 标准库要求
        server: "_LoopbackServer" = self.server  # type: ignore[assignment]
        length = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(length)
        server.requests.append((dict(self.headers.items()), body))
        server.responder(_LoopbackExchange(self))


class _LoopbackServer(http.server.ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, responder: Callable[[_LoopbackExchange], None]) -> None:
        super().__init__(("127.0.0.1", 0), _LoopbackHandler)
        self.responder = responder
        self.requests: list[tuple[dict[str, str], bytes]] = []

    @property
    def origin(self) -> str:
        host, port = self.server_address[:2]
        return f"http://{host}:{port}"

    def handle_error(self, request: object, client_address: object) -> None:
        """客户端按设计中途断开或超时是预期行为，不打印堆栈。"""


class _ServerHarness:
    def __init__(self, responder: Callable[[_LoopbackExchange], None]) -> None:
        self.server = _LoopbackServer(responder)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    def __enter__(self) -> _LoopbackServer:
        self.thread.start()
        return self.server

    def __exit__(self, *exc_info: object) -> None:
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=2.0)


def _clean_client(**kwargs: Any) -> httpx.AsyncClient:
    """生产口径的受控客户端：无认证、无钩子、不跟随重定向、不读环境。"""
    values: dict[str, Any] = {
        "trust_env": False,
        "follow_redirects": False,
        "timeout": httpx.Timeout(5.0),
    }
    values.update(kwargs)
    return httpx.AsyncClient(**values)


def _json_response(
    status: int,
    payload: object | bytes,
    *,
    headers: dict[str, str] | None = None,
) -> httpx.Response:
    """真实异步字节流的响应替身。

    生产读取路径要求响应尚未被消费：``content=``/``json=`` 构造的已物化响应
    会被失败关闭，替身因此必须提供 ``ByteStream``，不为测试放宽生产边界。
    """
    body = (
        payload
        if isinstance(payload, bytes)
        else json.dumps(payload, ensure_ascii=False).encode("utf-8")
    )
    merged: dict[str, str] = {"Content-Type": "application/json"}
    merged.update(headers or {})
    return httpx.Response(status, stream=httpx.ByteStream(body), headers=merged)


# ---------------------------------------------------------------------------
# 受控访问：HttpImageAccessProvider 的构造断言与请求隔离
# ---------------------------------------------------------------------------


def _provider(client: httpx.AsyncClient, base_url: str = "http://127.0.0.1:1") -> HttpImageAccessProvider:
    return HttpImageAccessProvider(
        client=client, base_url=base_url, shared_secret=SHARED_SECRET
    )


@pytest.mark.asyncio
async def test_provider_rejects_unsafe_client_configuration() -> None:
    dirty_header = await _clean_client(headers={"Authorization": "Bearer injected"}).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(dirty_header)
    finally:
        await dirty_header.aclose()

    cookie_client = await _clean_client(cookies={"sid": "injected-cookie"}).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(cookie_client)
    finally:
        await cookie_client.aclose()

    auth_client = await _clean_client(auth=("user", "secret")).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(auth_client)
    finally:
        await auth_client.aclose()

    hook_calls: list[str] = []
    hooked = await _clean_client(
        event_hooks={"request": [lambda request: hook_calls.append("hit")]}
    ).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(hooked)
    finally:
        await hooked.aclose()

    # 响应钩子会在本层读取之前消费正文、绕过字节上限：同样构造拒绝。
    response_hook_calls: list[str] = []
    response_hooked = await _clean_client(
        event_hooks={"response": [lambda response: response_hook_calls.append("hit")]}
    ).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(response_hooked)
    finally:
        await response_hooked.aclose()

    redirect_client = await _clean_client(follow_redirects=True).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(redirect_client)
    finally:
        await redirect_client.aclose()

    env_client = await _clean_client(trust_env=True).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(env_client)
    finally:
        await env_client.aclose()


@pytest.mark.asyncio
async def test_provider_rejects_invalid_base_url_and_secret() -> None:
    client = _clean_client()
    try:
        for bad_base in (
            "http://127.0.0.1:1/extra",
            "http://127.0.0.1:1?query=1",
            "http://127.0.0.1:1#fragment",
            "http://user:pass@127.0.0.1:1",
            "ftp://127.0.0.1:1",
            # 明文 http 只允许明确的回环地址；其余主机名/地址一律拒绝。
            "http://example.invalid:8080",
            "http://localhost:8080",
            "http://169.254.169.254",
            "http://10.0.0.8:8080",
            # 无主机、非法端口与空值。
            "https://",
            "http://127.0.0.1:99999",
            "",
        ):
            with pytest.raises(ValueError):
                _provider(client, bad_base)
        with pytest.raises(ValueError):
            HttpImageAccessProvider(client=client, base_url="http://127.0.0.1:1", shared_secret=" ")
    finally:
        await client.aclose()


@pytest.mark.asyncio
async def test_provider_accepts_https_hosts_and_loopback_http() -> None:
    """https 任意主机（TLS 保障对端身份）；http 仅 127.0.0.1 与 ::1。"""
    client = _clean_client()
    try:
        for good_base in (
            "https://example.invalid:8443",
            "https://access.internal",
            "http://127.0.0.1:1",
            "http://127.0.0.1:1/",
            "http://[::1]:1",
        ):
            provider = _provider(client, good_base)
            assert provider.base_url == good_base
    finally:
        await client.aclose()


@pytest.mark.asyncio
async def test_provider_request_is_isolated_from_client_defaults() -> None:
    """直接构造 Request：客户端默认头、Cookie 与自定义头都不进入请求。"""
    directory = _directory()
    observed: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        observed.append(request)
        return _json_response(
            200, _access_payload(image_ids=(str(directory.images[0].image_id),), renew=True)
        )

    # 脏客户端会被构造断言拒绝，先在构造前验证：断言失败关闭本身就是隔离的一部分。
    dirty = await _clean_client(
        headers={"Authorization": "Bearer injected", "X-Custom": "injected"},
        cookies={"sid": "injected-cookie"},
        transport=httpx.MockTransport(handler),
    ).__aenter__()
    try:
        with pytest.raises(ValueError):
            _provider(dirty)
        assert observed == []  # 构造失败关闭：任何请求都未发出
    finally:
        await dirty.aclose()

    clean = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
    try:
        provider = _provider(clean)
        batch = await provider.check_access(_request(directory=directory))
        assert len(batch.images) == 1
    finally:
        await clean.aclose()
    assert len(observed) == 1
    headers = {name.lower(): value for name, value in observed[0].headers.items()}
    assert "authorization" not in headers
    assert "cookie" not in headers
    assert "x-custom" not in headers
    assert headers["x-starway-internal-token"] == SHARED_SECRET
    assert headers["accept-encoding"] == "identity"
    assert headers["content-type"] == "application/json"
    assert observed[0].url.path == INTERNAL_IMAGE_ACCESS_PATH


@pytest.mark.asyncio
async def test_provider_revalidates_client_before_every_forward() -> None:
    """构造断言之外的第二道复核：转发前配置被改动即拒绝，零转发。"""
    directory = _directory()
    observed: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        observed.append(request)
        return _json_response(
            200, _access_payload(image_ids=(str(directory.images[0].image_id),), renew=True)
        )

    client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
    try:
        provider = _provider(client)
        # 构造时合法；之后被装上响应钩子（会在读取前消费正文）。
        client.event_hooks["response"].append(lambda response: None)
        with pytest.raises(ValueError):
            await provider.check_access(_request(directory=directory))
        assert observed == []  # 拒绝发生在转发之前
    finally:
        await client.aclose()


@pytest.mark.asyncio
async def test_provider_request_carries_controlled_local_timeout() -> None:
    """请求级受控局部超时：extensions.timeout 是 2 秒，而非继承客户端默认值。"""
    directory = _directory()
    observed: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        observed.append(request)
        return _json_response(
            200, _access_payload(image_ids=(str(directory.images[0].image_id),), renew=True)
        )

    # 客户端默认 timeout 更长：请求仍必须带自己的局部上限。
    client = await _clean_client(
        timeout=httpx.Timeout(30.0), transport=httpx.MockTransport(handler)
    ).__aenter__()
    try:
        await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    assert len(observed) == 1
    timeout = observed[0].extensions["timeout"]
    assert timeout == {
        "connect": LOCAL_ACCESS_TIMEOUT_SECONDS,
        "read": LOCAL_ACCESS_TIMEOUT_SECONDS,
        "write": LOCAL_ACCESS_TIMEOUT_SECONDS,
        "pool": LOCAL_ACCESS_TIMEOUT_SECONDS,
    }


@pytest.mark.asyncio
async def test_provider_loopback_round_trip_has_protocol_headers_and_no_credentials() -> None:
    """真实回环 HTTP：两轮都无 Authorization/Cookie，协议头（Host/长度）有效。"""
    image_id = str(uuid4())
    received: list[dict[str, str]] = []

    def responder(exchange: _LoopbackExchange) -> None:
        received.append({k.lower(): v for k, v in exchange.request_headers.items()})
        extra = {"Set-Cookie": "sid=loopback-injected; Path=/"} if len(received) == 1 else None
        exchange.write_json(
            200,
            _access_payload(image_ids=(image_id,), renew=True),
            extra_headers=extra,
        )

    with _ServerHarness(responder) as server:
        client = _clean_client()
        try:
            provider = _provider(client, server.origin)
            directory = _directory(
                references=(
                    _reference(image_id=UUID(image_id), ordinal=1),
                )
            )
            first = await provider.check_access(_request(directory=directory))
            # 第二轮仍是 renew=true：端点只在 renew=true 时签名，renew=false 的
            # 响应携带地址属于契约不一致（见 invalid-payloads 用例），因此这里
            # 用同一请求口径验证“收到 Set-Cookie 之后的下一次请求仍无凭据”。
            second = await provider.check_access(_request(directory=directory, renew=True))
        finally:
            await client.aclose()

    assert len(first.images) == 1
    assert len(second.images) == 1
    assert len(received) == 2
    for headers in received:
        assert "authorization" not in headers
        assert "cookie" not in headers
        assert headers["x-starway-internal-token"] == SHARED_SECRET
        assert headers["accept-encoding"] == "identity"
        # 直接构造的请求由 httpx 补齐协议头：Host 与正文长度必须真实存在。
        assert headers["host"] == server.origin.removeprefix("http://")
        assert headers["content-length"].isdigit()
        assert int(headers["content-length"]) > 0


@pytest.mark.asyncio
async def test_provider_request_body_carries_trusted_scope() -> None:
    directory = _directory()
    request = _request(directory=directory)
    bodies: list[dict[str, object]] = []

    def handler(request_obj: httpx.Request) -> httpx.Response:
        bodies.append(json.loads(request_obj.content.decode("utf-8")))
        return _json_response(
            200, _access_payload(image_ids=(str(directory.images[0].image_id),), renew=True)
        )

    client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
    try:
        await _provider(client).check_access(request)
    finally:
        await client.aclose()
    assert bodies == [
        {
            "user_id": str(directory.user_id),
            "conversation_id": str(directory.conversation_id),
            "run_id": str(directory.run_id),
            "request_id": directory.request_id,
            "message_id": str(directory.source_message),
            "image_ids": [str(directory.images[0].image_id)],
            "renew": True,
        }
    ]


@pytest.mark.asyncio
async def test_provider_maps_status_codes_to_fixed_errors() -> None:
    directory = _directory()

    def respond_with(status: int):
        def handler(request: httpx.Request) -> httpx.Response:
            return _json_response(status, {"code": "irrelevant"})

        return handler

    for status, expected in (
        (401, ImageObservationAccessDenied),
        (404, ImageObservationAccessDenied),
        (400, ImageObservationUnavailable),
        (413, ImageObservationUnavailable),
        (500, ImageObservationUnavailable),
        (302, ImageObservationUnavailable),
    ):
        client = await _clean_client(
            transport=httpx.MockTransport(respond_with(status))
        ).__aenter__()
        try:
            with pytest.raises(expected):
                await _provider(client).check_access(_request(directory=directory))
        finally:
            await client.aclose()

    # 404 不区分绑定失败原因：错误文本不泄露存在性。
    client = await _clean_client(transport=httpx.MockTransport(respond_with(404))).__aenter__()
    try:
        with pytest.raises(ImageObservationAccessDenied) as error:
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    assert str(directory.user_id) not in str(error.value)
    assert str(directory.images[0].image_id) not in str(error.value)


@pytest.mark.asyncio
async def test_provider_parses_rfc3339_timestamps_with_z_suffix() -> None:
    directory = _directory()
    payload = _access_payload(
        image_ids=(str(directory.images[0].image_id),),
        renew=True,
        observed_at="2026-10-07T12:00:00Z",
    )
    payload["images"][0]["url_expires_at"] = "2026-10-07T12:01:00Z"  # type: ignore[index]

    client = await _clean_client(
        transport=httpx.MockTransport(lambda request: _json_response(200, payload))
    ).__aenter__()
    try:
        batch = await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    assert batch.observed_at.tzinfo is not None
    assert batch.images[0].url_expires_at is not None
    assert batch.images[0].url_expires_at.tzinfo is not None


@pytest.mark.asyncio
async def test_provider_rejects_invalid_payloads() -> None:
    directory = _directory()
    image_id = str(directory.images[0].image_id)
    secret_url = f"http://127.0.0.1:1/signed/{SIGNED_URL_MARKER}"

    def payload_with(fetch_url: str | None, expires: str | None) -> dict[str, object]:
        return {
            "observed_at": datetime.now(timezone.utc).isoformat(),
            "images": [
                _grant_payload(
                    image_id=image_id,
                    ordinal=1,
                    fetch_url=fetch_url,
                    url_expires_at=expires,
                )
            ],
        }

    now = datetime.now(timezone.utc)
    future = (now + timedelta(minutes=1)).isoformat()
    cases: list[tuple[str, object, bool]] = [
        ("non-json", b"not-json", True),
        ("json-list", b"[]", True),
        ("missing-observed-at", {"images": []}, True),
        ("bad-observed-at", {"observed_at": "not-a-time", "images": []}, True),
        # renew=true 但缺少签名地址：整批签名失败即整批无地址，不得当成功。
        ("renew-true-without-signature", payload_with(None, None), True),
        # renew=false 却返回了签名地址与到期时间：契约不一致。
        ("renew-false-with-signature", payload_with(secret_url, future), False),
        # 地址已过期。
        ("expired-url", payload_with(secret_url, (now - timedelta(seconds=5)).isoformat()), True),
        # 非法 state。
        (
            "bad-state",
            {
                "observed_at": now.isoformat(),
                "images": [_grant_payload(image_id=image_id, ordinal=1, state="unknown-state")],
            },
            True,
        ),
        # 非法摘要。
        (
            "bad-sha",
            {
                "observed_at": now.isoformat(),
                "images": [_grant_payload(image_id=image_id, ordinal=1, sha256="NOT-HEX")],
            },
            True,
        ),
        # 请求编号与响应编号不一致。
        (
            "wrong-id",
            {
                "observed_at": now.isoformat(),
                "images": [_grant_payload(image_id=str(uuid4()), ordinal=1)],
            },
            True,
        ),
    ]

    for label, case, renew in cases:
        body = case if isinstance(case, bytes) else json.dumps(case).encode("utf-8")

        def handler(request: httpx.Request, *, _body: bytes = body) -> httpx.Response:
            return _json_response(200, _body)

        client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
        try:
            with pytest.raises(ImageObservationUnavailable):
                await _provider(client).check_access(
                    _request(directory=directory, renew=renew)
                )
        finally:
            await client.aclose()


def _access_payload_but_renew_missing_signature(image_id: str) -> dict[str, object]:
    """renew=true 且图片可访问，但没有任何签名地址。"""
    return {
        "observed_at": datetime.now(timezone.utc).isoformat(),
        "images": [_grant_payload(image_id=image_id, ordinal=1)],
    }


@pytest.mark.asyncio
async def test_provider_rejects_partial_signature_batch() -> None:
    """整批全有或全无：一张有地址、一张没有 → 整批拒绝，不交付任何地址。"""
    first = _reference(image_id=uuid4(), ordinal=1)
    second = _reference(image_id=uuid4(), ordinal=2)
    directory = _directory(references=(first, second))
    now = datetime.now(timezone.utc)
    payload = {
        "observed_at": now.isoformat(),
        "images": [
            _grant_payload(
                image_id=str(first.image_id),
                ordinal=1,
                fetch_url=f"http://127.0.0.1:1/signed/{SIGNED_URL_MARKER}",
                url_expires_at=(now + timedelta(minutes=1)).isoformat(),
            ),
            _grant_payload(image_id=str(second.image_id), ordinal=2),
        ],
    }

    def handler(request: httpx.Request) -> httpx.Response:
        return _json_response(200, payload)

    client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
    try:
        with pytest.raises(ImageObservationUnavailable):
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()


@pytest.mark.asyncio
async def test_provider_payload_errors_do_not_leak_signed_markers() -> None:
    directory = _directory()
    image_id = str(directory.images[0].image_id)
    secret_url = f"http://127.0.0.1:1/signed/{SIGNED_URL_MARKER}"
    payload = _access_payload_but_renew_missing_signature(image_id)
    payload["images"][0]["state"] = "not-valid"  # type: ignore[index]

    def handler(request: httpx.Request) -> httpx.Response:
        return _json_response(200, payload)

    client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
    try:
        with pytest.raises(ImageObservationUnavailable) as error:
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    assert SIGNED_URL_MARKER not in str(error.value)
    assert secret_url not in str(error.value)


# ---------------------------------------------------------------------------
# 受控访问：有界读取、内容编码、取消（MockTransport 补充分支）
# ---------------------------------------------------------------------------


class _RecordingAsyncStream(httpx.AsyncByteStream):
    def __init__(self, chunks: list[bytes], *, block_at: int | None = None) -> None:
        self._chunks = chunks
        self._block_at = block_at
        self.consumed = 0
        self.closed = False
        self.release = asyncio.Event()

    async def __aiter__(self):  # noqa: ANN204 - httpx 协议
        for index, chunk in enumerate(self._chunks):
            if self._block_at is not None and index == self._block_at:
                await self.release.wait()
            self.consumed += 1
            yield chunk

    async def aclose(self) -> None:
        self.closed = True


def _streaming_client(stream: httpx.AsyncByteStream, *, headers: dict[str, str] | None = None) -> httpx.AsyncClient:
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, stream=stream, headers=headers or {})

    return httpx.AsyncClient(
        transport=httpx.MockTransport(handler),
        trust_env=False,
        follow_redirects=False,
        timeout=httpx.Timeout(5.0),
    )


@pytest.mark.asyncio
async def test_provider_reads_response_stream_bounded_and_closes_early() -> None:
    """累计超过 32 KiB 立即停止并关闭响应；不依赖 Content-Length。"""
    directory = _directory()
    chunk = b"x" * 4096
    stream = _RecordingAsyncStream([chunk] * 40)  # 160 KiB，远超过读出上限

    client = _streaming_client(stream)
    try:
        with pytest.raises(ImageObservationUnavailable):
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    assert stream.closed is True
    # 读取必须在上限处停止：40 个分块不可能被全部消费。
    assert stream.consumed * 4096 <= MAX_ACCESS_RESPONSE_BYTES + 4096


@pytest.mark.asyncio
async def test_provider_bounds_are_applied_to_non_success_statuses() -> None:
    """非 200 状态码的响应体同样受限、同样被关闭。"""
    directory = _directory()
    chunk = b"y" * 4096
    stream = _RecordingAsyncStream([chunk] * 40)

    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(500, stream=stream)

    client = httpx.AsyncClient(
        transport=httpx.MockTransport(handler),
        trust_env=False,
        follow_redirects=False,
        timeout=httpx.Timeout(5.0),
    )
    try:
        with pytest.raises(ImageObservationUnavailable):
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    assert stream.closed is True
    assert stream.consumed * 4096 <= MAX_ACCESS_RESPONSE_BYTES + 4096


@pytest.mark.asyncio
async def test_provider_rejects_non_identity_content_encoding() -> None:
    directory = _directory()

    def handler(request: httpx.Request) -> httpx.Response:
        return _json_response(
            200, b"compressed", headers={"Content-Encoding": "gzip"}
        )

    client = httpx.AsyncClient(
        transport=httpx.MockTransport(handler),
        trust_env=False,
        follow_redirects=False,
    )
    try:
        with pytest.raises(ImageObservationUnavailable):
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()


@pytest.mark.asyncio
async def test_provider_forged_content_length_cannot_bypass_or_block() -> None:
    directory = _directory()

    # 伪造偏小的长度：实际正文仍按累计字节受限，超限必拒。
    oversized = _RecordingAsyncStream([b"z" * 8192] * 8)  # 64 KiB

    def small_length_handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200, stream=oversized, headers={"Content-Length": "4"}
        )

    client = httpx.AsyncClient(
        transport=httpx.MockTransport(small_length_handler),
        trust_env=False,
        follow_redirects=False,
    )
    try:
        with pytest.raises(ImageObservationUnavailable):
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    assert oversized.closed is True

    # 伪造偏大的长度：不会因为没有真实读满声明长度而在读取前被拒绝。
    payload = json.dumps(
        _access_payload(image_ids=(str(directory.images[0].image_id),), renew=False)
    ).encode("utf-8")

    def large_length_handler(request: httpx.Request) -> httpx.Response:
        return _json_response(
            200, payload, headers={"Content-Length": str(len(payload) + 4096)}
        )

    client = httpx.AsyncClient(
        transport=httpx.MockTransport(large_length_handler),
        trust_env=False,
        follow_redirects=False,
    )
    try:
        batch = await _provider(client).check_access(
            _request(directory=directory, renew=False)
        )
    finally:
        await client.aclose()
    assert batch.images[0].fetch_url is None


@pytest.mark.asyncio
async def test_provider_slow_response_is_bounded_by_controlled_local_timeout() -> None:
    """慢响应用真实回环 socket：先到期的是请求级 2 秒受控局部超时。

    客户端默认 timeout 故意设为更长：证明局部上限来自受控请求构造，而不是
    继承客户端配置。局部超时是受控局部故障（可重试），不是依赖不可用。
    """
    directory = _directory()

    def responder(exchange: _LoopbackExchange) -> None:
        exchange.sleep(LOCAL_ACCESS_TIMEOUT_SECONDS + 0.6)
        exchange.write_json(200, _access_payload(image_ids=(), renew=False))

    with _ServerHarness(responder) as server:
        client = _clean_client(timeout=httpx.Timeout(30.0))
        try:
            started = time.monotonic()
            with pytest.raises(ImageObservationAccessTimeout):
                await _provider(client, server.origin).check_access(
                    _request(directory=directory)
                )
            elapsed = time.monotonic() - started
        finally:
            await client.aclose()
    assert elapsed >= LOCAL_ACCESS_TIMEOUT_SECONDS - 0.3
    assert elapsed < LOCAL_ACCESS_TIMEOUT_SECONDS + 1.5


_SLOW_STREAM_IMAGE_COUNT = 3  # 运行上限内的最大目录；正文足以切出多块
_SLOW_STREAM_GAP_SECONDS = 0.35  # 每块间隔都远小于两秒的读取级超时


def _slow_stream_plan(
    *, references: tuple[TrustedImageReference, ...], chunks: int
) -> tuple[dict[str, object], int, int]:
    """慢速分块用例的正文、块大小与块数：保证总时长明显超过总期限。"""
    payload = _access_payload(
        image_ids=tuple(str(reference.image_id) for reference in references),
        renew=True,
    )
    body_size = len(json.dumps(payload, ensure_ascii=False).encode("utf-8"))
    chunk_size = max(1, (body_size + chunks - 1) // chunks)
    chunk_count = (body_size + chunk_size - 1) // chunk_size
    return payload, chunk_size, chunk_count


@pytest.mark.asyncio
async def test_provider_slow_chunked_response_is_bounded_by_total_local_deadline() -> None:
    """慢速持续返回用真实回环 socket：单块间隔小于两秒，整次读取远超两秒。

    读取级 httpx 超时只看单次等待：每块都在限内到达时不会触发；只有独立的
    两秒总局部期限（覆盖发送、等待响应与完整有界读取）才能把整次读取框住。
    旧实现会一直读到正文结束并成功返回——本用例必须先转红。
    """
    references = tuple(
        _reference(ordinal=position)
        for position in range(1, _SLOW_STREAM_IMAGE_COUNT + 1)
    )
    directory = _directory(references=references)
    payload, chunk_size, chunk_count = _slow_stream_plan(references=references, chunks=12)
    # 用例前提自检：块间隔小于两秒，且总时长明显超过两秒总期限。
    assert _SLOW_STREAM_GAP_SECONDS < LOCAL_ACCESS_TIMEOUT_SECONDS
    assert (chunk_count - 1) * _SLOW_STREAM_GAP_SECONDS > LOCAL_ACCESS_TIMEOUT_SECONDS + 1.0

    def responder(exchange: _LoopbackExchange) -> None:
        exchange.write_json_in_chunks(
            200,
            payload,
            chunk_size=chunk_size,
            gap_seconds=_SLOW_STREAM_GAP_SECONDS,
        )

    with _ServerHarness(responder) as server:
        client = _clean_client(timeout=httpx.Timeout(30.0))
        try:
            started = time.monotonic()
            with pytest.raises(ImageObservationAccessTimeout):
                await _provider(client, server.origin).check_access(
                    _request(directory=directory)
                )
            elapsed = time.monotonic() - started
        finally:
            await client.aclose()
    assert elapsed >= LOCAL_ACCESS_TIMEOUT_SECONDS - 0.3
    assert elapsed < LOCAL_ACCESS_TIMEOUT_SECONDS + 1.2


@pytest.mark.asyncio
async def test_provider_chunked_response_within_total_deadline_still_succeeds() -> None:
    """正向对照：同样分块返回但在两秒总期限内完成时，读取照常成功。"""
    references = tuple(
        _reference(ordinal=position)
        for position in range(1, _SLOW_STREAM_IMAGE_COUNT + 1)
    )
    directory = _directory(references=references)
    payload, chunk_size, _ = _slow_stream_plan(references=references, chunks=12)

    def responder(exchange: _LoopbackExchange) -> None:
        exchange.write_json_in_chunks(200, payload, chunk_size=chunk_size, gap_seconds=0.01)

    with _ServerHarness(responder) as server:
        client = _clean_client(timeout=httpx.Timeout(30.0))
        try:
            started = time.monotonic()
            batch = await _provider(client, server.origin).check_access(
                _request(directory=directory)
            )
            elapsed = time.monotonic() - started
        finally:
            await client.aclose()
    assert len(batch.images) == _SLOW_STREAM_IMAGE_COUNT
    assert elapsed < LOCAL_ACCESS_TIMEOUT_SECONDS


@pytest.mark.asyncio
async def test_provider_outer_deadline_is_not_mistaken_for_local_timeout() -> None:
    """外层运行截止时间先到：取消原样传出去，由外层按 deadline 归类。

    对照：若本层吞掉外部取消并转成受控局部超时，外层计时器收到的将是
    ImageObservationAccessTimeout 而不是取消本身，外层现有的 deadline 归类
    随之失效——本用例通过"外层到期仍得到外层 TimeoutError"钉住这条边界。
    """
    references = tuple(
        _reference(ordinal=position)
        for position in range(1, _SLOW_STREAM_IMAGE_COUNT + 1)
    )
    directory = _directory(references=references)
    payload, chunk_size, _ = _slow_stream_plan(references=references, chunks=12)
    outer_budget_seconds = 0.4  # 外层剩余总时间不足两秒：必须由外层先结束

    def responder(exchange: _LoopbackExchange) -> None:
        exchange.write_json_in_chunks(
            200,
            payload,
            chunk_size=chunk_size,
            gap_seconds=_SLOW_STREAM_GAP_SECONDS,
        )

    with _ServerHarness(responder) as server:
        client = _clean_client(timeout=httpx.Timeout(30.0))
        try:
            started = time.monotonic()
            with pytest.raises(TimeoutError):
                async with asyncio.timeout(outer_budget_seconds):
                    await _provider(client, server.origin).check_access(
                        _request(directory=directory)
                    )
            elapsed = time.monotonic() - started
        finally:
            await client.aclose()
    assert elapsed < LOCAL_ACCESS_TIMEOUT_SECONDS - 0.5  # 由外层结束，而不是读完两秒


@pytest.mark.asyncio
async def test_provider_early_dependency_timeout_error_is_conservative_not_local_timeout() -> None:
    """依赖提前抛出的裸 TimeoutError：不推定可重试，保守归为依赖不可用。

    与本地总期限到期（受控局部超时）区分：裸 TimeoutError 出现在期限之前时，
    只按失败关闭处理，不进入受控局部故障的重试路径。
    """
    directory = _directory()

    def read_handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200, stream=_RaisingAsyncStream(TimeoutError("raw read timeout"))
        )

    def send_handler(request: httpx.Request) -> httpx.Response:
        raise TimeoutError("raw send timeout")

    for handler in (read_handler, send_handler):
        client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
        try:
            started = time.monotonic()
            with pytest.raises(ImageObservationUnavailable):
                await _provider(client).check_access(_request(directory=directory))
            elapsed = time.monotonic() - started
        finally:
            await client.aclose()
        assert elapsed < LOCAL_ACCESS_TIMEOUT_SECONDS - 0.3  # 提前失败，不等到期限


class _RaisingAsyncStream(httpx.AsyncByteStream):
    """迭代即抛出指定异常的响应流：模拟读取阶段的传输层故障。"""

    def __init__(self, error: Exception) -> None:
        self._error = error
        self.closed = False

    async def __aiter__(self):  # noqa: ANN204 - httpx 协议
        raise self._error
        yield b""  # pragma: no cover - 仅为形成异步生成器

    async def aclose(self) -> None:
        self.closed = True


@pytest.mark.asyncio
async def test_provider_read_timeouts_are_controlled_local_failures() -> None:
    """读取阶段的受控读超时 → 受控局部超时；其余读取异常 → 依赖不可用。"""
    directory = _directory()

    for error, expected in (
        (httpx.ReadTimeout("timed out"), ImageObservationAccessTimeout),
        (httpx.ReadError("boom"), ImageObservationUnavailable),
    ):
        stream = _RaisingAsyncStream(error)

        def handler(request: httpx.Request, *, _stream: Any = stream) -> httpx.Response:
            return httpx.Response(200, stream=_stream)

        client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
        try:
            with pytest.raises(expected):
                await _provider(client).check_access(_request(directory=directory))
        finally:
            await client.aclose()
        assert stream.closed is True  # 任何退出路径都关闭响应


@pytest.mark.asyncio
async def test_provider_fails_closed_on_already_consumed_response() -> None:
    """正文已被他人读取（已物化响应）时失败关闭，不再兼容读取 response.content。"""
    directory = _directory()

    def handler(request: httpx.Request) -> httpx.Response:
        # 有意构造已消费响应：模拟响应钩子或中间层先读完了正文。
        return httpx.Response(
            200,
            content=json.dumps(
                _access_payload(image_ids=(str(directory.images[0].image_id),), renew=True)
            ).encode("utf-8"),
            headers={"Content-Type": "application/json"},
        )

    client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
    try:
        with pytest.raises(ImageObservationUnavailable):
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()


@pytest.mark.asyncio
async def test_provider_cancellation_propagates_and_closes_stream() -> None:
    directory = _directory()
    stream = _RecordingAsyncStream([b"{}"], block_at=0)
    client = _streaming_client(stream)
    try:
        task = asyncio.create_task(
            _provider(client).check_access(_request(directory=directory))
        )
        await asyncio.sleep(0.05)
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await task
    finally:
        await client.aclose()
    assert stream.closed is True


@pytest.mark.asyncio
async def test_provider_rejects_transport_errors_as_unavailable() -> None:
    directory = _directory()

    def handler(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("boom", request=request)

    client = httpx.AsyncClient(
        transport=httpx.MockTransport(handler),
        trust_env=False,
        follow_redirects=False,
    )
    try:
        with pytest.raises(ImageObservationUnavailable):
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()


# ---------------------------------------------------------------------------
# 安全加载薄适配：正式 VisionImageLoader + HTTP 替身
# ---------------------------------------------------------------------------


def _loader_settings(origin: str, **overrides: object) -> AgentRuntimeSettings:
    values: dict[str, object] = {
        "shared_secret": SHARED_SECRET,
        "vision_allowed_image_origins": (origin,),
    }
    values.update(overrides)
    return AgentRuntimeSettings(**values)


def _loader_for(settings: AgentRuntimeSettings, transport: httpx.BaseTransport | httpx.AsyncBaseTransport) -> tuple[VisionImageLoader, httpx.AsyncClient]:
    client = httpx.AsyncClient(
        transport=transport, trust_env=False, follow_redirects=False, timeout=httpx.Timeout(5.0)
    )
    return VisionImageLoader(settings=settings, client=client), client


@pytest.mark.asyncio
async def test_downloader_uses_real_loader_and_returns_verified_bytes() -> None:
    content = png_bytes(size=(12, 9))
    reference = _reference(content=content, width=12, height=9)
    origin = "http://127.0.0.1:8123"
    settings = _loader_settings(origin)

    seen: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request)
        # 必须用 stream= 构造：content= 会让 httpx 在构造时就把响应读完
        # （is_stream_consumed=True），正式加载器的 aiter_raw 会抛
        # httpx.StreamConsumed，那是替身与真实 HTTP 的差异，不是加载器行为。
        return httpx.Response(
            200,
            stream=httpx.ByteStream(content),
            headers={"Content-Type": PNG_MIME, "Content-Length": str(len(content))},
        )

    loader, client = _loader_for(settings, httpx.MockTransport(handler))
    try:
        downloader = VisionLoaderDownloader(loader=loader)
        loaded = await downloader.fetch(
            reference=reference,
            grant=_grant(
                reference=reference,
                fetch_url=f"{origin}/vision-assets/a.png?X-Amz-Signature=abc",
            ),
        )
    finally:
        await client.aclose()
    assert loaded.content == content
    assert loaded.id == str(reference.image_id)
    assert loaded.ordinal == reference.ordinal
    assert len(seen) == 1
    # 正式加载器必须真正生效：拒绝来源白名单外的地址。
    loader2, client2 = _loader_for(settings, httpx.MockTransport(handler))
    try:
        with pytest.raises(ImageObservationOriginNotAllowed):
            await VisionLoaderDownloader(loader=loader2).fetch(
                reference=reference,
                grant=_grant(reference=reference, fetch_url="http://127.0.0.1:9999/elsewhere"),
            )
    finally:
        await client2.aclose()


@pytest.mark.asyncio
async def test_downloader_verification_failures_are_fixed_and_safe() -> None:
    content = png_bytes(size=(12, 9))
    reference = _reference(content=content, width=12, height=9)
    origin = "http://127.0.0.1:8123"
    settings = _loader_settings(origin)

    other_content = png_bytes(size=(12, 9), color=(1, 2, 3))
    padded_content = content + b"extra"
    cases: list[tuple[str, Callable[[httpx.Request], httpx.Response]]] = [
        (
            "digest",
            # stream= 构造：让正文真正走到摘要校验，而不是在建流阶段就失败。
            lambda request: httpx.Response(
                200,
                stream=httpx.ByteStream(other_content),
                headers={
                    "Content-Type": PNG_MIME,
                    "Content-Length": str(len(other_content)),
                },
            ),
        ),
        (
            "length",
            lambda request: httpx.Response(
                200,
                stream=httpx.ByteStream(padded_content),
                headers={
                    "Content-Type": PNG_MIME,
                    "Content-Length": str(len(padded_content)),
                },
            ),
        ),
        (
            "redirect",
            lambda request: httpx.Response(
                302, headers={"Location": f"{origin}/vision-assets/b.png"}
            ),
        ),
        (
            "format",
            lambda request: httpx.Response(
                200, content=content, headers={"Content-Type": "image/jpeg"}
            ),
        ),
    ]
    for label, handler in cases:
        loader, client = _loader_for(settings, httpx.MockTransport(handler))
        try:
            with pytest.raises(ImageObservationDownloadFailed) as error:
                await VisionLoaderDownloader(loader=loader).fetch(
                    reference=reference,
                    grant=_grant(reference=reference, fetch_url=f"{origin}/vision-assets/t.png"),
                )
        finally:
            await client.aclose()
        assert label not in str(error.value)  # 固定安全消息，不区分内部原因
        assert SIGNED_URL_MARKER not in str(error.value)


@pytest.mark.asyncio
async def test_downloader_timeout_maps_to_temporary_class() -> None:
    content = png_bytes(size=(12, 9))
    reference = _reference(content=content, width=12, height=9)
    origin = "http://127.0.0.1:8123"

    def handler(request: httpx.Request) -> httpx.Response:
        raise httpx.ReadTimeout("slow", request=request)

    settings = _loader_settings(
        origin,
        vision_download_connect_timeout_seconds=0.1,
        vision_download_read_timeout_seconds=1.0,
    )
    loader, client = _loader_for(settings, httpx.MockTransport(handler))
    try:
        with pytest.raises(ImageObservationDownloadTimeout):
            await VisionLoaderDownloader(loader=loader).fetch(
                reference=reference,
                grant=_grant(reference=reference, fetch_url=f"{origin}/vision-assets/t.png"),
            )
    finally:
        await client.aclose()


# ---------------------------------------------------------------------------
# 运行内字节缓存
# ---------------------------------------------------------------------------


def _cache_entry(reference: TrustedImageReference, content: bytes) -> tuple[TrustedImageReference, LoadedVisionImage]:
    return reference, _loaded_from_reference(reference, content)


def test_cache_key_binds_identity_and_metadata() -> None:
    content = png_bytes(size=(12, 9))
    reference = _reference(content=content, width=12, height=9)
    other_id = _reference(
        image_id=uuid4(), ordinal=1, content=content, width=12, height=9
    )
    other_ordinal = _reference(ordinal=2, content=content, width=12, height=9)
    other_digest = _reference(content=content, width=12, height=9, sha256="b" * 64)
    cache = RunImageByteCache()

    _, loaded = _cache_entry(reference, content)
    assert cache.put(reference, loaded) is True
    assert cache.get(reference) is not None
    # 不同目标（编号/ordinal/摘要/元数据任一不同）不得命中既有字节。
    assert cache.get(other_id) is None
    assert cache.get(other_ordinal) is None
    assert cache.get(other_digest) is None
    # 相同内容、不同目标经各自键登记后可分别命中。
    assert cache.put(other_id, _loaded_from_reference(other_id, content)) is True
    assert cache.get(other_id) is not None


def test_cache_enforces_three_images_and_thirty_mib() -> None:
    cache = RunImageByteCache()
    references = []
    for ordinal in (1, 2, 3):
        reference = _reference(
            ordinal=ordinal,
            content=png_bytes(size=(8, 6)),
        )
        references.append(reference)
        assert cache.put(reference, _loaded_from_reference(reference, png_bytes(size=(8, 6)))) is True
    extra = _reference(ordinal=1, image_id=uuid4())
    assert cache.put(extra, _loaded_from_reference(extra, png_bytes(size=(8, 6)))) is False

    # 超过 30 MiB 的条目不允许登记（放入不改变已有缓存）。
    big_content = png_bytes(size=(64, 64))
    big_reference = _reference(
        image_id=uuid4(),
        ordinal=1,
        content=big_content,
        width=64,
        height=64,
        size_bytes=MAX_CACHED_IMAGE_BYTES + 1,
    )
    assert (
        cache.put(
            big_reference,
            LoadedVisionImage(
                id=str(big_reference.image_id),
                ordinal=1,
                mime_type=PNG_MIME,
                width=64,
                height=64,
                content=b"x" * (MAX_CACHED_IMAGE_BYTES + 1),
            ),
        )
        is False
    )


def test_cache_discard_close_and_late_puts() -> None:
    content = png_bytes(size=(12, 9))
    first = _reference(image_id=uuid4(), ordinal=1, content=content, width=12, height=9)
    second = _reference(image_id=uuid4(), ordinal=2, content=content, width=12, height=9)
    cache = RunImageByteCache()
    assert cache.put(first, _loaded_from_reference(first, content)) is True
    assert cache.put(second, _loaded_from_reference(second, content)) is True

    cache.discard((first.image_id,))
    assert cache.get(first) is None
    assert cache.get(second) is not None

    cache.close()
    assert cache.is_closed is True
    assert cache.get(second) is None
    # 关闭后迟到的字节不得重新填充缓存。
    assert cache.put(first, _loaded_from_reference(first, content)) is False
    cache.close()  # 幂等


def test_cache_repr_hides_content_but_key_fields_are_comparable() -> None:
    content = png_bytes(size=(12, 9))
    reference = _reference(image_id=uuid4(), ordinal=1, content=content, width=12, height=9)
    entry = CachedImageBytes(
        image_id=reference.image_id,
        ordinal=reference.ordinal,
        sha256=reference.sha256,
        mime_type=reference.mime_type,
        size_bytes=reference.size_bytes,
        width=reference.width,
        height=reference.height,
        content=content,
    )
    assert content not in repr(entry).encode("utf-8")
    assert base64.b64encode(content).decode("ascii") not in repr(entry)


# ---------------------------------------------------------------------------
# 估算器与依赖能力预检
# ---------------------------------------------------------------------------


def test_conservative_token_estimator_uses_documented_upper_bound_strategy() -> None:
    estimator = ConservativeImageTokenEstimator()
    # 512 像素分块、每块 1024、每图固定 64：粗估策略，不是供应商通用上界。
    assert estimator.estimate_image_tokens(width=512, height=512) == 1024 + 64
    assert estimator.estimate_image_tokens(width=1, height=1) == 1024 + 64
    assert estimator.estimate_image_tokens(width=513, height=512) == 2 * 1024 + 64
    # 4000x4000 = 16,000,000 像素是协议允许的最大示例。
    assert estimator.estimate_image_tokens(width=4000, height=4000) == 64 * 1024 + 64
    for bad in ((0, 10), (10, 0), (-1, 10)):
        with pytest.raises(ValueError):
            estimator.estimate_image_tokens(width=bad[0], height=bad[1])


def test_estimate_observation_tokens_counts_prompt_and_images() -> None:
    estimator = ConservativeImageTokenEstimator()
    reference = _reference(ordinal=1)
    prompt = "观察目标：确认平行标记"
    total = estimate_observation_tokens(
        prompt_text=prompt, references=(reference,), estimator=estimator
    )
    assert total == estimate_text_tokens(prompt) + estimator.estimate_image_tokens(
        width=reference.width, height=reference.height
    )

    class _BadEstimator:
        def estimate_image_tokens(self, *, width: int, height: int) -> int:
            return 0

    assert (
        estimate_observation_tokens(
            prompt_text=prompt, references=(reference,), estimator=_BadEstimator()
        )
        is None
    )
    assert (
        estimate_observation_tokens(
            prompt_text=prompt, references=(reference,), estimator=object()
        )
        is None
    )


def test_vision_dependency_precheck_requires_declared_capability() -> None:
    class _Good:
        capability = VisionObservationCapability(
            max_output_tokens=4096,
            single_request_guaranteed=True,
            output_limit_enforced=True,
        )

        async def complete_observation(self, *, messages: list[dict[str, Any]]) -> str:
            return "{}"

    assert vision_dependency_precheck(_Good()) is None
    assert vision_dependency_precheck(None) == "tool_dependency_unavailable"
    assert vision_dependency_precheck(object()) == "tool_dependency_unavailable"

    class _NotSingleShot(_Good):
        capability = VisionObservationCapability(
            max_output_tokens=4096,
            single_request_guaranteed=False,
            output_limit_enforced=True,
        )

    assert vision_dependency_precheck(_NotSingleShot()) == "tool_dependency_unavailable"

    class _NoOutputLimit(_Good):
        capability = VisionObservationCapability(
            max_output_tokens=4096,
            single_request_guaranteed=True,
            output_limit_enforced=False,
        )

    assert vision_dependency_precheck(_NoOutputLimit()) == "tool_dependency_unavailable"

    class _FakeCapability(_Good):
        capability = {
            "max_output_tokens": 4096,
            "single_request_guaranteed": True,
            "output_limit_enforced": True,
        }

    assert vision_dependency_precheck(_FakeCapability()) == "tool_dependency_unavailable"

    class _ZeroTokens(_Good):
        capability = VisionObservationCapability(
            max_output_tokens=0,
            single_request_guaranteed=True,
            output_limit_enforced=True,
        )

    assert vision_dependency_precheck(_ZeroTokens()) == "tool_dependency_unavailable"


# ---------------------------------------------------------------------------
# 专用观察提示词与单次视觉门面
# ---------------------------------------------------------------------------


def test_observation_prompt_mentions_groups_version_and_order() -> None:
    reference = _reference(ordinal=1)
    system = build_observation_system_prompt()
    assert OBSERVATION_PROMPT_VERSION in system
    for group in ("explicit_marks", "inferences", "uncertainties"):
        assert group in system
    user = build_observation_user_text(target="确认 AB 与 CD 是否平行", labels=((str(reference.image_id), 1),))
    assert "确认 AB 与 CD 是否平行" in user
    assert str(reference.image_id) in user
    # 提示词不包含任何地址或字节。
    assert "http" not in user
    assert SIGNED_URL_MARKER not in system + user


def test_observation_messages_shape_uses_data_urls_in_selection_order() -> None:
    content = png_bytes(size=(10, 7))
    first = _reference(image_id=uuid4(), ordinal=1, content=content, width=10, height=7)
    second = _reference(image_id=uuid4(), ordinal=3, content=content, width=10, height=7)
    messages = build_observation_messages(
        target="数一数标记",
        images=(
            _loaded_from_reference(first, content),
            _loaded_from_reference(second, content),
        ),
    )
    assert [item["role"] for item in messages] == ["system", "user"]
    user_content = messages[1]["content"]
    assert user_content[0]["type"] == "text"
    assert str(first.image_id) in user_content[0]["text"]
    assert str(second.image_id) in user_content[0]["text"]
    image_parts = [part for part in user_content if part["type"] == "image_url"]
    assert len(image_parts) == 2
    expected = "data:image/png;base64," + base64.b64encode(content).decode("ascii")
    assert image_parts[0]["image_url"]["url"] == expected
    # 完整原图只出现在实际模型消息里，且仅以 data URL 形式。
    assert image_parts[1]["image_url"]["url"] == expected
    assert "http" not in json.dumps(messages, ensure_ascii=False)


class _StubVisionDependency:
    def __init__(self, *, content: str = "{}", delay: float = 0.0) -> None:
        self.capability = VisionObservationCapability(
            max_output_tokens=4096,
            single_request_guaranteed=True,
            output_limit_enforced=True,
        )
        self.calls = 0
        self._content = content
        self._delay = delay
        self.release = asyncio.Event()
        self.block = False

    async def complete_observation(self, *, messages: list[dict[str, Any]]) -> str:
        self.calls += 1
        if self.block:
            await self.release.wait()
        if self._delay:
            await asyncio.sleep(self._delay)
        return self._content


def _meter(*, budget: Any = None) -> ModelAttemptMeter:
    from agent.dual_path.budget import RunBudget, RunBudgetLimits

    chosen = budget or RunBudget(
        deadline=1000.0,
        limits=RunBudgetLimits(),
        monotonic_clock=lambda: 0.0,
    )
    reservation = chosen.reserve_model_tool_call(
        purpose="work",
        estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=5),
    )
    return ModelAttemptMeter(
        budget=chosen, reservation=reservation.model, bound_text="fp-1"
    )


@pytest.mark.asyncio
async def test_facade_confirms_settles_once_and_rejects_second_call() -> None:
    dependency = _StubVisionDependency(content='{"images": []}')
    meter = _meter()
    facade = MeasuredVisionObservation(
        dependency=dependency,
        meter=meter,
        check_run_state=lambda: None,
        seconds_remaining=lambda: 100.0,
        bound_fingerprint="fp-1",
    )
    assert facade.used is False
    result = await facade.complete_observation(messages=[], request_fingerprint="fp-1")
    assert result == '{"images": []}'
    assert facade.used is True
    assert meter.model_started is True
    assert meter.settled is True
    assert dependency.calls == 1

    with pytest.raises(VisionObservationContractViolation):
        await facade.complete_observation(messages=[], request_fingerprint="fp-1")
    assert meter.contract_violation is True
    assert dependency.calls == 1  # 第二次调用在任何转发前被拒绝

    swapped = MeasuredVisionObservation(
        dependency=dependency,
        meter=_meter(),
        check_run_state=lambda: None,
        seconds_remaining=lambda: 100.0,
        bound_fingerprint="fp-1",
    )
    with pytest.raises(VisionObservationContractViolation):
        await swapped.complete_observation(messages=[], request_fingerprint="fp-2")
    assert dependency.calls == 1  # 换目标/换图同样零转发


@pytest.mark.asyncio
async def test_facade_maps_layer_expiry_to_deadline_and_settles_started_once() -> None:
    dependency = _StubVisionDependency(delay=0.3)
    from agent.dual_path.budget import RunBudget, RunBudgetError, RunBudgetLimits

    # deadline 是单调时钟上的绝对时刻（与 budget 模块自身口径一致）。
    budget = RunBudget(deadline=time.monotonic() + 0.05, limits=RunBudgetLimits())  # 真实时钟
    reservation = budget.reserve_model_tool_call(
        purpose="work",
        estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=5),
    )
    meter = ModelAttemptMeter(budget=budget, reservation=reservation.model, bound_text="fp-1")
    facade = MeasuredVisionObservation(
        dependency=dependency,
        meter=meter,
        check_run_state=lambda: budget.snapshot(),  # 不抛出：由门面超时分支证明到期
        seconds_remaining=lambda: budget.snapshot().seconds_remaining,
        bound_fingerprint="fp-1",
    )
    with pytest.raises(RunBudgetError) as error:
        await facade.complete_observation(
            messages=[], request_fingerprint="fp-1"
        )
    assert error.value.code == "deadline_reached"
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == 15  # 已开始恰结算一次（保守按预留）
    assert snapshot.in_flight_tokens == 0


@pytest.mark.asyncio
async def test_facade_propagates_controlled_dependency_failures() -> None:
    class _Transient(_StubVisionDependency):
        async def complete_observation(self, *, messages: list[dict[str, Any]]) -> str:
            self.calls += 1
            raise VisionObservationAttemptTransient("限流")

    class _Timeout(_StubVisionDependency):
        async def complete_observation(self, *, messages: list[dict[str, Any]]) -> str:
            self.calls += 1
            raise VisionObservationAttemptTimeout("局部超时")

    class _RawTimeout(_StubVisionDependency):
        async def complete_observation(self, *, messages: list[dict[str, Any]]) -> str:
            self.calls += 1
            raise TimeoutError("裸超时")

    for dependency, expected in (
        (_Transient(), VisionObservationAttemptTransient),
        (_Timeout(), VisionObservationAttemptTimeout),
        (_RawTimeout(), TimeoutError),
    ):
        meter = _meter()
        facade = MeasuredVisionObservation(
            dependency=dependency,
            meter=meter,
            check_run_state=lambda: None,
            seconds_remaining=lambda: 100.0,
            bound_fingerprint="fp-1",
        )
        with pytest.raises(expected):
            await facade.complete_observation(messages=[], request_fingerprint="fp-1")
        assert meter.settled is True  # 已开始请求恰结算一次
        assert dependency.calls == 1


# ---------------------------------------------------------------------------
# 观察输出解析与证据整形
# ---------------------------------------------------------------------------


def _output_for(*references: TrustedImageReference) -> str:
    images = []
    for reference in references:
        images.append(
            {
                "image_id": str(reference.image_id),
                "explicit_marks": ["AB 旁有平行记号（双短斜线）"],
                "inferences": ["两线可能平行，依据是等距刻度"],
                "uncertainties": ["右侧标记被遮挡，无法确认长度 ≥ 3.5 cm"],
            }
        )
    return json.dumps({"images": images}, ensure_ascii=False)


def test_parse_observation_output_preserves_text_values_units_and_negations() -> None:
    reference = _reference(ordinal=2)
    text = json.dumps(
        {
            "images": [
                {
                    "image_id": str(reference.image_id),
                    "explicit_marks": ["∠ABC = 45°，不是 90°"],
                    "inferences": ["若 AB∥CD，则高度为 3.5 cm"],
                    "uncertainties": ["刻度 12 不是 13 时结论不成立"],
                }
            ]
        },
        ensure_ascii=False,
    )
    result = parse_image_observation_output(text, selected=(reference,))
    item = result.items[0]
    assert item.ordinal == 2
    assert item.explicit_marks == ("∠ABC = 45°，不是 90°",)
    assert item.inferences == ("若 AB∥CD，则高度为 3.5 cm",)
    assert item.uncertainties == ("刻度 12 不是 13 时结论不成立",)


def test_parse_observation_output_rejects_wrong_shapes() -> None:
    first = _reference(image_id=uuid4(), ordinal=1)
    second = _reference(image_id=uuid4(), ordinal=3)

    def one(image_id: str, **overrides: object) -> dict[str, object]:
        item: dict[str, object] = {
            "image_id": image_id,
            "explicit_marks": ["标记"],
            "inferences": [],
            "uncertainties": [],
        }
        item.update(overrides)
        return item

    cases: list[str] = [
        "not-json",
        "[]",
        json.dumps({"images": []}),
        # 缺图。
        json.dumps({"images": [one(str(first.image_id))]}),
        # 错图。
        json.dumps({"images": [one(str(uuid4())), one(str(second.image_id))]}),
        # 乱序（与所选顺序不一致）。
        json.dumps({"images": [one(str(second.image_id)), one(str(first.image_id))]}),
        # 重复同一张图。
        json.dumps({"images": [one(str(first.image_id)), one(str(first.image_id))]}),
        # 未知字段。
        json.dumps({"images": [one(str(first.image_id), extra="x"), one(str(second.image_id))]}),
        # 未知顶层字段。
        json.dumps({"images": [one(str(first.image_id)), one(str(second.image_id))], "note": "x"}),
        # 单组超过 8 条。
        json.dumps(
            {
                "images": [
                    one(str(first.image_id), explicit_marks=["x"] * (MAX_OBSERVATION_ITEMS_PER_GROUP + 1)),
                    one(str(second.image_id)),
                ]
            }
        ),
        # 单条超过 1000 字符。
        json.dumps(
            {
                "images": [
                    one(str(first.image_id), explicit_marks=["y" * (MAX_OBSERVATION_ITEM_CHARACTERS + 1)]),
                    one(str(second.image_id)),
                ]
            }
        ),
        # 全空白条目。
        json.dumps(
            {
                "images": [
                    one(str(first.image_id), explicit_marks=["   "]),
                    one(str(second.image_id)),
                ]
            }
        ),
        # 三组全空。
        json.dumps(
            {
                "images": [
                    one(str(first.image_id), explicit_marks=[], inferences=[], uncertainties=[]),
                    one(str(second.image_id)),
                ]
            }
        ),
        # 组不是字符串数组。
        json.dumps(
            {
                "images": [
                    one(str(first.image_id), explicit_marks=[1]),
                    one(str(second.image_id)),
                ]
            }
        ),
    ]
    for text in cases:
        with pytest.raises(ImageObservationResultInvalid):
            parse_image_observation_output(text, selected=(first, second))

    oversized = "x" * (MAX_OBSERVATION_OUTPUT_CHARACTERS + 1)
    with pytest.raises(ImageObservationResultInvalid):
        parse_image_observation_output(oversized, selected=(first, second))


def test_prepare_observation_payload_and_sources_are_bounded_and_safe() -> None:
    content = png_bytes(size=(10, 7))
    reference = _reference(
        image_id=uuid4(), ordinal=2, content=content, width=10, height=7
    )
    text = _output_for(reference)
    result = parse_image_observation_output(text, selected=(reference,))
    prepared = prepare_image_observation(
        result, target="确认平行标记", selected=(reference,), evidence_id="ev-test-000001"
    )
    assert prepared.status == "ok"
    assert prepared.code is None
    payload_json = json.dumps(prepared.payload, ensure_ascii=False)
    payload = json.loads(payload_json)
    assert payload["target"] == "确认平行标记"
    assert payload["images"][0]["ordinal"] == 2
    assert payload["images"][0]["explicit_marks"] == ["AB 旁有平行记号（双短斜线）"]
    assert payload["images"][0]["mime_type"] == PNG_MIME
    # 证据里不得出现签名地址、共享密钥、Base64 或原始图片字节。
    assert SIGNED_URL_MARKER not in payload_json
    assert SECRET_MARKER not in payload_json
    assert base64.b64encode(content).decode("ascii") not in payload_json
    assert CONTENT_MARKER.decode() not in payload_json
    assert "data:image" not in payload_json
    assert [source.kind for source in prepared.sources] == ["image"]
    assert prepared.sources[0].identifier == str(reference.image_id)
    assert prepared.sources[0].version is None  # 本版未定义内容版本
    assert prepared.evidence_id == "ev-test-000001"


def test_prepare_observation_excerpt_keeps_items_or_marks_omitted() -> None:
    reference = _reference(image_id=uuid4(), ordinal=1)
    long_line = "长" * 900
    text = json.dumps(
        {
            "images": [
                {
                    "image_id": str(reference.image_id),
                    "explicit_marks": [long_line, long_line, long_line, long_line, long_line],
                    "inferences": [long_line],
                    "uncertainties": [long_line],
                }
            ]
        },
        ensure_ascii=False,
    )
    result = parse_image_observation_output(text, selected=(reference,))
    prepared = prepare_image_observation(
        result, target="目标", selected=(reference,), evidence_id="ev-test-000002"
    )
    assert len(prepared.excerpt) <= 4000
    if prepared.excerpt_complete:
        assert prepared.omitted_items == 0
    else:
        assert prepared.omitted_items > 0
        assert "ev-test-000002" in prepared.excerpt
        # 绝不截断语义项：未完整的条目要么完整出现，要么不出现。
        assert prepared.excerpt.count(long_line) < 5


def test_build_tool_excerpt_alias_behaves_like_frozen_memory_semantics() -> None:
    plan = build_tool_excerpt(header="标题", items=["一", "二"], evidence_id="ev-x-1")
    assert plan.excerpt == "标题\n一\n二"
    assert plan.excerpt_complete is True


def test_observation_result_types_are_frozen_and_strict() -> None:
    reference = _reference()
    item = ImageObservationItem(
        image_id=reference.image_id,
        ordinal=reference.ordinal,
        explicit_marks=("a",),
        inferences=(),
        uncertainties=(),
    )
    result = ImageObservationResult(items=(item,))
    assert result.items[0].image_id == reference.image_id
    with pytest.raises(Exception):
        item.ordinal = 9  # type: ignore[misc]
    with pytest.raises(ValueError):
        ImageObservationItem(
            image_id=reference.image_id,
            ordinal=reference.ordinal,
            explicit_marks=(),
            inferences=(),
            uncertainties=(),
        )
    with pytest.raises(ValueError):
        ImageObservationResult(items=())
    duplicate = ImageObservationItem(
        image_id=reference.image_id,
        ordinal=reference.ordinal,
        explicit_marks=("b",),
        inferences=(),
        uncertainties=(),
    )
    with pytest.raises(ValueError):
        ImageObservationResult(items=(item, duplicate))


# ---------------------------------------------------------------------------
# 敏感 repr 与泄露边界
# ---------------------------------------------------------------------------


def test_sensitive_fields_do_not_appear_in_automatic_repr() -> None:
    content = png_bytes(size=(12, 9))
    reference = _reference(
        image_id=uuid4(), ordinal=1, content=content, width=12, height=9, sha256="c" * 64
    )
    assert "c" * 64 not in repr(reference)

    grant = _grant(
        reference=reference,
        fetch_url=f"http://127.0.0.1:1/signed/{SIGNED_URL_MARKER}",
    )
    grant_repr = repr(grant)
    assert SIGNED_URL_MARKER not in grant_repr
    assert reference.sha256 not in grant_repr

    cache = RunImageByteCache()
    loaded = _loaded_from_reference(reference, content)
    assert cache.put(reference, loaded) is True
    entry = cache.get(reference)
    assert entry is not None
    assert base64.b64encode(content).decode("ascii") not in repr(entry)

    directory = _directory(references=(reference,))
    assert reference.sha256 not in repr(directory)


@pytest.mark.asyncio
async def test_provider_repr_hides_client_origin_and_secret() -> None:
    client = _clean_client()
    try:
        provider = HttpImageAccessProvider(
            client=client,
            base_url="http://127.0.0.1:1",
            shared_secret=SECRET_MARKER,
        )
        text = repr(provider)
    finally:
        await client.aclose()
    assert SECRET_MARKER not in text
    assert "127.0.0.1" not in text


# ---------------------------------------------------------------------------
# 模块纪律：导入面冻结、无环境读取与日志
# ---------------------------------------------------------------------------


def test_image_observation_module_import_surface_is_frozen() -> None:
    root = pathlib.Path(__file__).resolve().parents[1]
    allowed = {
        "__future__",
        "asyncio",
        "base64",
        "json",
        "dataclasses",
        "datetime",
        "typing",
        # 正式 URL 解析：受控来源地址的协议、主机、端口与回环判定。
        "urllib.parse",
        "uuid",
        "httpx",
        # 单次视觉门面的运行期限到期需要 RunBudgetError；显式加入而不是从
        # tool_adapters 再导出，导入面保持逐条可审。
        "agent.dual_path.budget",
        "agent.dual_path.tool_adapters",
        "agent.dual_path.tool_types",
        "contracts.agent_runtime",
        "services.token_budget",
        "services.vision_image_loader",
    }
    banned_top = {
        "os",
        "sys",
        "subprocess",
        "logging",
        "shutil",
        "socket",
        "requests",
        "pathlib",
        "tempfile",
        "core",
    }
    tree = ast.parse(
        (root / "agent" / "dual_path" / "image_observation.py").read_text(encoding="utf-8")
    )
    modules: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                modules.add(alias.name)
        elif isinstance(node, ast.ImportFrom):
            if node.level == 0 and node.module:
                modules.add(node.module)
    assert modules == allowed, f"导入面变化：{modules ^ allowed}"
    assert not ({name.split('.')[0] for name in modules} & banned_top)


# ---------------------------------------------------------------------------
# 异常链隔离：合成标记不得经 __cause__／__context__ 链泄露
# ---------------------------------------------------------------------------


def _chain_texts(error: BaseException) -> list[str]:
    """递归收集异常链（__cause__/__context__）上每个异常的文本与属性 repr。

    只检查 str(error) 不足以发现 raise ... from None 仍保留的 __context__；
    这里沿链遍历并展开 args 与实例属性（如 JSONDecodeError.doc、httpx 的
    request），任何一段链上出现合成标记都算泄露。
    """
    seen: set[int] = set()
    pending = [error]
    texts: list[str] = []
    while pending:
        item = pending.pop()
        if id(item) in seen:
            continue
        seen.add(id(item))
        texts.append(str(item))
        texts.append(repr(item))
        texts.append(repr(getattr(item, "args", ())))
        for value in vars(item).values():
            texts.append(repr(value))
        for attribute in ("__cause__", "__context__"):
            linked = getattr(item, attribute, None)
            if isinstance(linked, BaseException):
                pending.append(linked)
    return texts


def _assert_chain_is_clean(error: BaseException) -> None:
    for text in _chain_texts(error):
        assert SIGNED_URL_MARKER not in text
        assert SECRET_MARKER not in text


@pytest.mark.asyncio
async def test_provider_transport_error_chains_are_isolated_from_markers() -> None:
    """HTTP 边界：传输层异常携带合成标记时，固定安全错误的链上不得残留。"""
    directory = _directory()
    marker_text = f"{SIGNED_URL_MARKER} {SECRET_MARKER}"
    cases: list[tuple[BaseException, type[BaseException]]] = [
        (
            httpx.ReadTimeout(marker_text),
            ImageObservationAccessTimeout,
        ),
        (
            httpx.ConnectError(
                marker_text,
                request=httpx.Request("POST", "http://127.0.0.1:1/"),
            ),
            ImageObservationUnavailable,
        ),
        (RuntimeError(marker_text), ImageObservationUnavailable),
    ]

    for error, expected in cases:
        def handler(
            request: httpx.Request, *, _error: BaseException = error
        ) -> httpx.Response:
            raise _error

        client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
        try:
            with pytest.raises(expected) as caught:
                await _provider(client).check_access(_request(directory=directory))
        finally:
            await client.aclose()
        _assert_chain_is_clean(caught.value)


@pytest.mark.asyncio
async def test_provider_parse_failure_chain_does_not_carry_response_body() -> None:
    """HTTP 边界：非法 JSON 正文（含合成标记）不得经 JSONDecodeError 进链。"""
    directory = _directory()
    body = f'{{"{SIGNED_URL_MARKER}": {SECRET_MARKER}'.encode("utf-8")

    def handler(request: httpx.Request) -> httpx.Response:
        return _json_response(200, body)

    client = await _clean_client(transport=httpx.MockTransport(handler)).__aenter__()
    try:
        with pytest.raises(ImageObservationUnavailable) as caught:
            await _provider(client).check_access(_request(directory=directory))
    finally:
        await client.aclose()
    _assert_chain_is_clean(caught.value)


@pytest.mark.asyncio
async def test_downloader_error_chains_are_isolated_from_markers() -> None:
    """下载边界：加载器异常（含来源地址里的合成标记）不得进固定错误的链。"""
    content = png_bytes(size=(12, 9))
    reference = _reference(content=content, width=12, height=9)
    origin = "http://127.0.0.1:8123"
    settings = _loader_settings(origin)

    # 情形一：正式加载器 + 白名单外地址（地址内嵌合成标记）。
    loader, client = _loader_for(settings, httpx.MockTransport(lambda request: None))
    try:
        with pytest.raises(ImageObservationOriginNotAllowed) as caught:
            await VisionLoaderDownloader(loader=loader).fetch(
                reference=reference,
                grant=_grant(
                    reference=reference,
                    fetch_url=f"http://127.0.0.1:9999/{SIGNED_URL_MARKER}",
                ),
            )
    finally:
        await client.aclose()
    _assert_chain_is_clean(caught.value)

    # 情形二：加载器抛出的未知异常携带标记文本（覆盖未知异常分支）。
    class _ExplodingLoader:
        async def load(self, descriptors: object) -> object:
            raise RuntimeError(f"{SIGNED_URL_MARKER} {SECRET_MARKER}")

    with pytest.raises(ImageObservationDownloadFailed) as caught2:
        await VisionLoaderDownloader(
            loader=_ExplodingLoader()  # type: ignore[arg-type]
        ).fetch(
            reference=reference,
            grant=_grant(reference=reference, fetch_url=f"{origin}/a.png"),
        )
    _assert_chain_is_clean(caught2.value)
