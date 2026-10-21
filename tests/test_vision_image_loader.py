"""安全图片下载器测试。

对应任务 9 测试矩阵 15.1。关键安全性质（来源白名单、不跟随重定向、
流式字节上限、超时映射、3xx 正文不得被读取）用绑定 ``127.0.0.1`` 的真实
socket 假 HTTP 服务验证；``httpx.MockTransport`` 只用于补充真实连接难以
稳定构造的分支（连接期异常、``Transfer-Encoding: chunked`` 的逐块计数）。

所有失败断言都检查异常文本、``repr`` 与未被抑制的异常链不含 URL、主机、
端口、SHA-256、图片标记字节或 Base64。
"""

from __future__ import annotations

import base64
import hashlib
import http.server
import io
import logging
import threading
from datetime import datetime, timedelta, timezone
from typing import Callable, Iterator
from urllib.parse import urlsplit
from uuid import uuid4

import httpx
import pytest
from PIL import Image

from contracts.agent_runtime import (
    MAX_RUNTIME_IMAGE_DIMENSION,
    AgentRuntimeImage,
)
from core.runtime_config import AgentRuntimeSettings
from services.vision_image_loader import (
    VisionImageDownloadTimeoutError,
    VisionImageDownloadUnavailableError,
    VisionImageIntegrityError,
    VisionImageLoadError,
    VisionImageLoader,
    VisionImageSourceNotAllowedError,
    create_vision_http_client,
)

SHARED_SECRET = "vision-loader-test-placeholder-secret-0001"

IMAGE_ID_ONE = "11111111-1111-4111-8111-111111111111"
IMAGE_ID_TWO = "22222222-2222-4222-8222-222222222222"
IMAGE_ID_THREE = "33333333-3333-4333-8333-333333333333"

PNG_MIME = "image/png"
JPEG_MIME = "image/jpeg"
WEBP_MIME = "image/webp"

PATH_ONE = "/vision-assets/a.png"

# 失败文本里不得出现的字面量：图片标记字节属于内容。
FORBIDDEN_MARKERS = (
    "\x89PNG\r\n\x1a\n",
    "\xff\xd8\xff",
)


# --------------------------------------------------------------------------
# 图片夹具
# --------------------------------------------------------------------------


def encode_image(
    image_format: str,
    *,
    size: tuple[int, int] = (8, 6),
    color: tuple[int, int, int] = (200, 30, 30),
) -> bytes:
    buffer = io.BytesIO()
    Image.new("RGB", size, color).save(buffer, format=image_format)
    return buffer.getvalue()


def png_bytes(size: tuple[int, int] = (8, 6)) -> bytes:
    return encode_image("PNG", size=size)


def jpeg_bytes(size: tuple[int, int] = (8, 6)) -> bytes:
    return encode_image("JPEG", size=size)


def webp_bytes(size: tuple[int, int] = (8, 6)) -> bytes:
    return encode_image("WEBP", size=size)


def animated_webp_bytes() -> bytes:
    frames = [Image.new("RGB", (8, 6), color) for color in ((10, 20, 30), (200, 100, 50))]
    buffer = io.BytesIO()
    frames[0].save(
        buffer, format="WEBP", save_all=True, append_images=frames[1:], duration=100, loop=0
    )
    return buffer.getvalue()


def animated_png_bytes() -> bytes:
    frames = [Image.new("RGB", (8, 6), color) for color in ((10, 20, 30), (200, 100, 50))]
    buffer = io.BytesIO()
    frames[0].save(
        buffer, format="PNG", save_all=True, append_images=frames[1:], duration=100, loop=0
    )
    return buffer.getvalue()


def truncated_png_bytes() -> bytes:
    """头部可解析、IDAT 不完整，完整解码必然失败。"""
    data = png_bytes((64, 48))
    return data[: len(data) // 2]


def digest_of(content: bytes) -> str:
    return hashlib.sha256(content).hexdigest()


def b64_of(content: bytes) -> str:
    return base64.b64encode(content).decode("ascii")


def descriptor(
    *,
    url: str,
    content: bytes,
    mime_type: str = PNG_MIME,
    width: int = 8,
    height: int = 6,
    ordinal: int = 1,
    image_id: str = IMAGE_ID_ONE,
) -> AgentRuntimeImage:
    return AgentRuntimeImage(
        id=image_id,
        ordinal=ordinal,
        mime_type=mime_type,
        size_bytes=len(content),
        width=width,
        height=height,
        sha256=digest_of(content),
        fetch_url=url,
        expires_at=datetime.now(timezone.utc) + timedelta(hours=1),
    )


def unvalidated_descriptor(**overrides: object) -> AgentRuntimeImage:
    """绕过任务 8 校验构造描述符，用于验证下载器的独立防御。

    这些形状（URL 带用户信息、fragment、非法端口、超协议上限的宽高）
    在任务 8 已经被拒绝，但下载器不得依赖上游校验。
    """
    base: dict[str, object] = {
        "id": IMAGE_ID_ONE,
        "ordinal": 1,
        "mime_type": PNG_MIME,
        "size_bytes": 128,
        "width": 8,
        "height": 6,
        "sha256": "0" * 64,
        "fetch_url": "http://127.0.0.1:1/placeholder",
        "expires_at": datetime.now(timezone.utc) + timedelta(hours=1),
    }
    base.update(overrides)
    return AgentRuntimeImage.model_construct(**base)


def build_settings(**overrides: object) -> AgentRuntimeSettings:
    # 读超时下限是 1 秒（协议 1～120），连接超时下限 0.1 秒。
    # 于是硬总超时 = 0.4 + 1.0 = 1.4 秒，正好用来区分"读超时"与"总超时"。
    values: dict[str, object] = {
        "shared_secret": SHARED_SECRET,
        "vision_download_connect_timeout_seconds": 0.4,
        "vision_download_read_timeout_seconds": 1.0,
    }
    values.update(overrides)
    return AgentRuntimeSettings(**values)


def settings_for(server: "FakeVisionServer", **overrides: object) -> AgentRuntimeSettings:
    values: dict[str, object] = {"vision_allowed_image_origins": (server.origin,)}
    values.update(overrides)
    return build_settings(**values)


class LoaderHarness:
    """按被测代码自身的工厂创建客户端，保证测的就是生产构造路径。"""

    def __init__(
        self, settings: AgentRuntimeSettings, client: httpx.AsyncClient | None = None
    ) -> None:
        self._client = client if client is not None else create_vision_http_client(settings)
        self.loader = VisionImageLoader(settings=settings, client=self._client)

    async def __aenter__(self) -> VisionImageLoader:
        return self.loader

    async def __aexit__(self, *exc_info: object) -> None:
        await self._client.aclose()


# --------------------------------------------------------------------------
# 真实 socket 假 HTTP 服务
# --------------------------------------------------------------------------


class Exchange:
    """一次请求的服务端视图，只暴露测试需要的写入原语。"""

    def __init__(self, handler: "FakeRequestHandler") -> None:
        self._handler = handler
        self.completed = False

    @property
    def path(self) -> str:
        return urlsplit(self._handler.path).path

    @property
    def request_headers(self):  # noqa: ANN201 - 直接复用标准库的消息对象
        return self._handler.headers

    def start(self, status: int, headers: dict[str, str]) -> None:
        self._handler.send_response(status)
        for name, value in headers.items():
            self._handler.send_header(name, value)
        self._handler.end_headers()

    def write(self, data: bytes) -> None:
        self._handler.wfile.write(data)
        self._handler.wfile.flush()

    def write_chunk(self, data: bytes) -> None:
        self._handler.wfile.write(f"{len(data):X}\r\n".encode("ascii") + data + b"\r\n")
        self._handler.wfile.flush()

    def end_chunks(self) -> None:
        self._handler.wfile.write(b"0\r\n\r\n")
        self._handler.wfile.flush()

    def sleep(self, seconds: float) -> None:
        threading.Event().wait(seconds)


# 路由处理函数：接收 Exchange，可以任意方式写响应。
RouteHandler = Callable[[Exchange], None]


class _FakeVisionServer(http.server.ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def handle_error(self, request: object, client_address: object) -> None:
        """客户端按设计中途断开连接是预期行为，不打印堆栈污染测试输出。"""


class _FakeRequestHandler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "FakeVisionServer"
    sys_version = ""

    def log_message(self, format: str, *args: object) -> None:  # noqa: A002 - 标准库签名
        """不输出访问日志：日志会把请求路径写进测试输出。"""

    def do_GET(self) -> None:  # noqa: N802 - 标准库要求的命名
        server = self.server
        server.record(self.path)
        route = server.route_for(urlsplit(self.path).path)
        if route is None:
            self.send_response(404)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        route(Exchange(self))


class FakeVisionServer:
    """把 ThreadingHTTPServer 包成测试友好的对象。"""

    def __init__(self) -> None:
        self.requests: list[str] = []
        self._routes: dict[str, RouteHandler] = {}
        self._server = _FakeVisionServer(("127.0.0.1", 0), _FakeRequestHandler)
        self._server.record = self.requests.append
        self._server.route_for = self._routes.get
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()

    @property
    def port(self) -> int:
        return int(self._server.server_address[1])

    @property
    def origin(self) -> str:
        return f"http://127.0.0.1:{self.port}"

    def url(self, path: str) -> str:
        return f"{self.origin}{path}"

    def route(self, path: str, handler: RouteHandler) -> "FakeVisionServer":
        self._routes[path] = handler
        return self

    def serve_bytes(
        self,
        path: str,
        body: bytes,
        *,
        mime_type: str = PNG_MIME,
        status: int = 200,
        extra_headers: dict[str, str] | None = None,
        declare_length: int | None = None,
        send_length: bool = True,
    ) -> "FakeVisionServer":
        def handler(exchange: Exchange) -> None:
            headers: dict[str, str] = {"Content-Type": mime_type}
            if send_length:
                declared = len(body) if declare_length is None else declare_length
                headers["Content-Length"] = str(declared)
            else:
                headers["Connection"] = "close"
                exchange._handler.close_connection = True
            if extra_headers:
                headers.update(extra_headers)
            exchange.start(status, headers)
            try:
                exchange.write(body)
                exchange.completed = True
            except OSError:
                exchange.completed = False

        return self.route(path, handler)

    def hits(self, path: str) -> int:
        return self.requests.count(path)

    def stop(self) -> None:
        self._server.shutdown()
        self._server.server_close()


@pytest.fixture()
def vision_server() -> Iterator[FakeVisionServer]:
    server = FakeVisionServer()
    try:
        yield server
    finally:
        server.stop()


# --------------------------------------------------------------------------
# 断言辅助
# --------------------------------------------------------------------------


def _unsuppressed_chain(error: BaseException) -> list[BaseException]:
    """按异常打印顺序收集链：显式 cause 优先，被抑制的上下文不算。"""
    chain: list[BaseException] = []
    current = error
    while len(chain) < 8:
        nxt = current.__cause__
        if nxt is None and not current.__suppress_context__:
            nxt = current.__context__
        if nxt is None or any(nxt is item for item in chain):
            break
        chain.append(nxt)
        current = nxt
    return chain


def assert_safe_error(error: BaseException, *expected: type[BaseException]) -> None:
    """错误类型正确，且文本、repr 与未被抑制的异常链都不携带敏感值。"""
    assert expected, "必须给出预期类型"
    assert isinstance(error, expected), f"错误类型不符：{type(error).__name__}"
    assert error.__cause__ is None, "不得用 raise ... from exc 保留底层异常链"
    if error.__context__ is not None:
        assert error.__suppress_context__ is True, "底层异常上下文未被抑制"

    texts = [str(error), repr(error)]
    for item in _unsuppressed_chain(error):
        texts.append(f"{type(item).__name__}: {item}")
    for text in texts:
        lowered = text.lower()
        assert "127.0.0.1" not in text, "错误文本泄露了主机地址"
        assert "http://" not in lowered and "https://" not in lowered, "错误文本泄露了 URL"
        assert "/vision-assets/" not in text, "错误文本泄露了请求路径"
        assert "sig=" not in lowered, "错误文本泄露了签名参数"
        assert "sha256" not in lowered and "sha-256" not in lowered, "错误文本泄露了摘要口径"
        assert "base64" not in lowered, "错误文本泄露了编码标记"
        for marker in FORBIDDEN_MARKERS:
            assert marker not in text, "错误文本泄露了图片标记字节"


def assert_no_secret_in_failure(error: BaseException, *secrets: str) -> None:
    for text in (str(error), repr(error)):
        for secret in secrets:
            if secret:
                assert secret not in text, "错误文本泄露了描述符或响应中的敏感值"


# --------------------------------------------------------------------------
# 15.1.1～15.1.5 来源白名单
# --------------------------------------------------------------------------


async def test_allowed_origin_is_downloaded(vision_server: FakeVisionServer) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert len(loaded) == 1
    assert loaded[0].id == IMAGE_ID_ONE
    assert loaded[0].ordinal == 1
    assert loaded[0].mime_type == PNG_MIME
    assert (loaded[0].width, loaded[0].height) == (8, 6)
    assert loaded[0].content == content
    assert vision_server.hits(PATH_ONE) == 1


async def test_origin_outside_allowlist_is_rejected_without_network(
    vision_server: FakeVisionServer,
) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)
    settings = build_settings(vision_allowed_image_origins=("http://127.0.0.1:9",))

    async with LoaderHarness(settings) as loader:
        with pytest.raises(VisionImageSourceNotAllowedError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageSourceNotAllowedError)
    assert vision_server.requests == [], "来源不在白名单时不得发起任何网络请求"


async def test_empty_allowlist_fails_closed(vision_server: FakeVisionServer) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)
    settings = build_settings()

    assert settings.vision_allowed_image_origins == ()

    async with LoaderHarness(settings) as loader:
        with pytest.raises(VisionImageSourceNotAllowedError):
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert vision_server.requests == []


async def test_scheme_mismatch_is_rejected(vision_server: FakeVisionServer) -> None:
    """白名单是 https，描述符是 http：同一主机同一端口也不得放行。"""
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)
    settings = build_settings(
        vision_allowed_image_origins=(f"https://127.0.0.1:{vision_server.port}",)
    )

    async with LoaderHarness(settings) as loader:
        with pytest.raises(VisionImageSourceNotAllowedError):
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert vision_server.requests == []


async def test_explicit_port_difference_is_rejected(vision_server: FakeVisionServer) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)
    settings = build_settings(
        vision_allowed_image_origins=(f"http://127.0.0.1:{vision_server.port + 1}",)
    )

    async with LoaderHarness(settings) as loader:
        with pytest.raises(VisionImageSourceNotAllowedError):
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert vision_server.requests == []


async def test_default_port_is_not_implicitly_merged(vision_server: FakeVisionServer) -> None:
    """显式端口与省略端口是两个来源，不隐式合并成 80/443。"""
    content = png_bytes()

    without_port = build_settings(vision_allowed_image_origins=("http://127.0.0.1",))
    async with LoaderHarness(without_port) as loader:
        with pytest.raises(VisionImageSourceNotAllowedError):
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    with_explicit_port = build_settings(
        vision_allowed_image_origins=(f"http://127.0.0.1:{vision_server.port}",)
    )
    async with LoaderHarness(with_explicit_port) as loader:
        with pytest.raises(VisionImageSourceNotAllowedError):
            await loader.load((descriptor(url="http://127.0.0.1/vision-assets/a.png", content=content),))

    assert vision_server.requests == []


@pytest.mark.parametrize(
    "fetch_url",
    [
        "http://user:pass@127.0.0.1:8080/vision-assets/a.png",
        "http://127.0.0.1:8080/vision-assets/a.png#fragment",
        "http://127.0.0.1:99999/vision-assets/a.png",
        "http://127.0.0.1:0/vision-assets/a.png",
        "ftp://127.0.0.1:8080/vision-assets/a.png",
        "http:///vision-assets/a.png",
    ],
)
async def test_malformed_url_forms_are_rejected_without_network(
    vision_server: FakeVisionServer,
    fetch_url: str,
) -> None:
    """描述符即使绕过任务 8 校验，下载器仍必须独立拒绝这些形状。"""
    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageSourceNotAllowedError) as excinfo:
            await loader.load((unvalidated_descriptor(fetch_url=fetch_url),))

    assert_safe_error(excinfo.value, VisionImageSourceNotAllowedError)
    assert vision_server.requests == []


# --------------------------------------------------------------------------
# 15.1.6 / 15.1.7 重定向
# --------------------------------------------------------------------------


@pytest.mark.parametrize("status", [301, 302, 303, 307, 308])
async def test_redirects_are_never_followed(
    vision_server: FakeVisionServer,
    status: int,
) -> None:
    target = png_bytes()

    def redirect(exchange: Exchange) -> None:
        body = b"x" * 64
        exchange.start(
            status,
            {
                "Location": vision_server.url("/target.png"),
                "Content-Type": "text/plain",
                "Content-Length": str(len(body)),
            },
        )
        exchange.write(body)

    vision_server.route("/vision-assets/redirect.png", redirect)
    vision_server.serve_bytes("/target.png", target)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageDownloadUnavailableError) as excinfo:
            await loader.load(
                (descriptor(url=vision_server.url("/vision-assets/redirect.png"), content=target),)
            )

    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)
    assert vision_server.hits("/target.png") == 0, "重定向目标端点调用次数必须为零"
    assert vision_server.hits("/vision-assets/redirect.png") == 1


async def test_redirect_body_is_not_read_on_real_socket(vision_server: FakeVisionServer) -> None:
    """真实 socket：3xx 之后服务端一个正文字节都不发。

    响应头本身是"可接受"的（类型合法、声明的长度正好等于描述符长度），
    因此在读正文之前唯一能结束下载的就是"非 200 提前返回"。服务端声明了
    长度却始终不发正文：下载器若去读，只能阻塞到读超时（错误会变成
    VisionImageDownloadTimeoutError）；实际必须是"下载不可用"。这样就
    **不可能**因为操作系统缓冲而误判。
    """

    body = png_bytes()

    def redirect(exchange: Exchange) -> None:
        exchange.start(
            302,
            {
                "Location": vision_server.url("/target.png"),
                "Content-Type": "image/png",
                "Content-Length": str(len(body)),
            },
        )
        # 故意不发正文，也不主动关闭连接。

    vision_server.route("/vision-assets/big-redirect.png", redirect)
    vision_server.serve_bytes("/target.png", body)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageDownloadUnavailableError) as excinfo:
            await loader.load(
                (
                    descriptor(
                        url=vision_server.url("/vision-assets/big-redirect.png"), content=body
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)
    assert vision_server.hits("/target.png") == 0, "重定向目标端点调用次数必须为零"


async def test_redirect_body_is_never_iterated() -> None:
    """结构化证明：即使正文是一迭代就抛错的流，也必须以固定安全错误返回。

    头部同样构造成"可接受"：类型合法、长度在限内。若实现不在这里提前结束，
    它就会走到 aiter_raw 并触发下面这个断言，测试随即失败。
    """
    iterated: list[bool] = []

    class ForbiddenBodyStream(httpx.AsyncByteStream):
        async def __aiter__(self):  # type: ignore[override]
            iterated.append(True)
            raise AssertionError("3xx 响应正文被读取了")
            yield b""  # pragma: no cover - 仅为构成异步生成器

    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            302,
            headers={
                "Location": "http://127.0.0.1:1/target.png",
                "Content-Type": PNG_MIME,
                # unvalidated_descriptor 的 size_bytes 是 128。
                "Content-Length": "128",
            },
            stream=ForbiddenBodyStream(),
        )

    settings = build_settings(vision_allowed_image_origins=("http://127.0.0.1:1",))
    client = httpx.AsyncClient(transport=httpx.MockTransport(handler), follow_redirects=False)
    try:
        async with LoaderHarness(settings, client) as loader:
            with pytest.raises(VisionImageDownloadUnavailableError) as excinfo:
                await loader.load(
                    (unvalidated_descriptor(fetch_url="http://127.0.0.1:1/vision-assets/a.png"),)
                )
    finally:
        await client.aclose()

    assert iterated == [], "3xx 响应正文被迭代了"
    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)


async def test_non_200_status_is_rejected_without_leaking_url(
    vision_server: FakeVisionServer,
) -> None:
    vision_server.serve_bytes("/vision-assets/missing.png", b"", status=404, mime_type="text/plain")

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageDownloadUnavailableError) as excinfo:
            await loader.load(
                (unvalidated_descriptor(fetch_url=vision_server.url("/vision-assets/missing.png")),)
            )

    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)
    assert vision_server.hits("/vision-assets/missing.png") == 1


# --------------------------------------------------------------------------
# 15.1.8 / 15.1.9 响应头
# --------------------------------------------------------------------------


@pytest.mark.parametrize("encoding", ["gzip", "br", "deflate"])
async def test_content_encoding_is_rejected(
    vision_server: FakeVisionServer,
    encoding: str,
) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content, extra_headers={"Content-Encoding": encoding})

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageLoadError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)


async def test_identity_content_encoding_is_accepted(vision_server: FakeVisionServer) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content, extra_headers={"Content-Encoding": "identity"})

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert loaded[0].content == content


async def test_missing_content_type_is_rejected(vision_server: FakeVisionServer) -> None:
    content = png_bytes()

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Length": str(len(content))})
        exchange.write(content)

    vision_server.route(PATH_ONE, handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageLoadError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


@pytest.mark.parametrize("content_type", ["text/plain", "application/octet-stream", "image/gif"])
async def test_non_allowlisted_content_type_is_rejected(
    vision_server: FakeVisionServer,
    content_type: str,
) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content, mime_type=content_type)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_content_type_mismatch_with_descriptor_is_rejected(
    vision_server: FakeVisionServer,
) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content, mime_type=JPEG_MIME)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError):
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))


async def test_content_type_parameters_are_tolerated(vision_server: FakeVisionServer) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content, mime_type="image/png; charset=binary")

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert loaded[0].mime_type == PNG_MIME


# --------------------------------------------------------------------------
# 15.1.10～15.1.13 长度与流式读取
# --------------------------------------------------------------------------


@pytest.mark.parametrize("declared", ["abc", "-5", "1.5", ""])
async def test_non_numeric_content_length_is_rejected(
    vision_server: FakeVisionServer,
    declared: str,
) -> None:
    """非法声明长度必须被拒绝（真实 socket）。

    真实连接上 httpcore 的头解析会先抛 RemoteProtocolError（"bad Content-Length"），
    因此这一条落到"下载不可用"。下载器自己的严格解析由下面 MockTransport 的
    用例固定——测试替身的传输层会把不合法的头原样透传。两条都必须是固定安全错误。
    """
    content = png_bytes()

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Type": PNG_MIME, "Content-Length": declared})
        exchange.write(content)

    vision_server.route(PATH_ONE, handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageLoadError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)


@pytest.mark.parametrize("declared", ["abc", "-5", "1.5", ""])
async def test_our_parser_rejects_non_numeric_content_length(declared: str) -> None:
    """传输层不做头校验时，只可能由下载器自己拒绝。"""

    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200,
            headers={"Content-Type": PNG_MIME, "Content-Length": declared},
            content=png_bytes(),
        )

    settings = build_settings(vision_allowed_image_origins=("http://127.0.0.1:1",))
    client = httpx.AsyncClient(transport=httpx.MockTransport(handler), follow_redirects=False)
    try:
        async with LoaderHarness(settings, client) as loader:
            with pytest.raises(VisionImageIntegrityError) as excinfo:
                await loader.load(
                    (unvalidated_descriptor(fetch_url="http://127.0.0.1:1/vision-assets/a.png"),)
                )
    finally:
        await client.aclose()

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_content_length_above_config_limit_is_rejected_before_body(
    vision_server: FakeVisionServer,
) -> None:
    """声明长度超配置上限时必须在读正文之前拒绝。

    响应头之后一个正文字节都不发：真去读正文只能等到读超时，错误类型会变成
    VisionImageDownloadTimeoutError；实际必须是内容校验失败。
    """

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Type": PNG_MIME, "Content-Length": str(1024 * 1024)})
        # 故意不发正文，也不主动关闭连接。

    vision_server.route(PATH_ONE, handler)
    settings = settings_for(vision_server, vision_max_image_bytes=1024)

    async with LoaderHarness(settings) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url(PATH_ONE), size_bytes=1024 * 1024
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_content_length_above_descriptor_size_is_rejected(
    vision_server: FakeVisionServer,
) -> None:
    """声明的长度大于描述符已声明的 size_bytes 时，在流式读取前就拒绝。"""
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content, declare_length=len(content) + 100)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_length_shorter_than_descriptor_is_rejected(
    vision_server: FakeVisionServer,
) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content, declare_length=len(content) - 1)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_declared_length_mismatch_is_unavailable() -> None:
    """声明长度与实际正文不符 → 下载不可用，且这一判定不可被后续校验顶替。

    真实 socket 上 h11 会按 Content-Length 截断正文，这个分支只能由
    MockTransport 构造。描述符与正文完全自洽（长度、摘要、宽高都对），
    只有 Content-Length 声明成 N-1：因此后续所有校验都会通过，唯一能报错
    的就是这一条；判定被取消时下载会成功，测试才会明确失败。
    """

    content = png_bytes()
    delivered: list[int] = []

    class BodyStream(httpx.AsyncByteStream):
        async def __aiter__(self):  # type: ignore[override]
            delivered.append(len(content))
            yield content

    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200,
            headers={"Content-Type": PNG_MIME, "Content-Length": str(len(content) - 1)},
            stream=BodyStream(),
        )

    settings = build_settings(vision_allowed_image_origins=("http://127.0.0.1:1",))
    client = httpx.AsyncClient(transport=httpx.MockTransport(handler), follow_redirects=False)
    try:
        async with LoaderHarness(settings, client) as loader:
            with pytest.raises(VisionImageDownloadUnavailableError) as excinfo:
                await loader.load(
                    (
                        descriptor(
                            url="http://127.0.0.1:1/vision-assets/a.png",
                            content=content,
                        ),
                    )
                )
    finally:
        await client.aclose()

    assert delivered == [len(content)], "正文必须被完整读到，失败发生在读取之后"
    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)


async def test_chunked_response_without_content_length_succeeds(
    vision_server: FakeVisionServer,
) -> None:
    content = png_bytes()
    first, second = content[: len(content) // 2], content[len(content) // 2 :]

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Type": PNG_MIME, "Transfer-Encoding": "chunked"})
        exchange.write_chunk(first)
        exchange.write_chunk(second)
        exchange.end_chunks()

    vision_server.route(PATH_ONE, handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert loaded[0].content == content


async def test_chunked_response_exceeding_limit_is_rejected(
    vision_server: FakeVisionServer,
) -> None:
    oversized = b"x" * 4096

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Type": PNG_MIME, "Transfer-Encoding": "chunked"})
        try:
            for _ in range(3):
                exchange.write_chunk(oversized)
            exchange.end_chunks()
        except OSError:
            pass

    vision_server.route(PATH_ONE, handler)
    settings = settings_for(vision_server, vision_max_image_bytes=8192)

    async with LoaderHarness(settings) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url(PATH_ONE), size_bytes=8192
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_streaming_aborts_at_the_exceeding_chunk() -> None:
    """超过上限时必须停在超出的那一个块，不得先把剩余块读完。"""
    limit = 4096
    chunks = [b"a" * 2048, b"b" * 2048, b"c" * 2048, b"d" * 1024]
    delivered: list[int] = []

    class CountingStream(httpx.AsyncByteStream):
        async def __aiter__(self):  # type: ignore[override]
            for chunk in chunks:
                delivered.append(len(chunk))
                yield chunk

    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200,
            headers={"Content-Type": PNG_MIME, "Transfer-Encoding": "chunked"},
            stream=CountingStream(),
        )

    settings = build_settings(
        vision_allowed_image_origins=("http://127.0.0.1:1",),
        vision_max_image_bytes=limit,
    )
    client = httpx.AsyncClient(transport=httpx.MockTransport(handler), follow_redirects=False)
    try:
        async with LoaderHarness(settings, client) as loader:
            with pytest.raises(VisionImageIntegrityError):
                await loader.load(
                    (
                        unvalidated_descriptor(
                            fetch_url="http://127.0.0.1:1/vision-assets/a.png", size_bytes=limit
                        ),
                    )
                )
    finally:
        await client.aclose()

    assert delivered == [2048, 2048, 2048], f"读取块数不符，实际读了 {len(delivered)} 块"


async def test_empty_body_is_rejected(vision_server: FakeVisionServer) -> None:
    vision_server.serve_bytes("/vision-assets/empty.png", b"")

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageLoadError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url("/vision-assets/empty.png"), size_bytes=0
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_truncated_connection_is_rejected(vision_server: FakeVisionServer) -> None:
    """声明了完整长度却提前断开连接，必须映射为固定安全错误。"""
    content = png_bytes()

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Type": PNG_MIME, "Content-Length": str(len(content))})
        exchange.write(content[: len(content) // 2])
        exchange._handler.close_connection = True

    vision_server.route(PATH_ONE, handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageDownloadUnavailableError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert_safe_error(excinfo.value, VisionImageDownloadUnavailableError)


# --------------------------------------------------------------------------
# 15.1.14 超时
# --------------------------------------------------------------------------


async def test_response_header_timeout_is_mapped(vision_server: FakeVisionServer) -> None:
    content = png_bytes()

    def handler(exchange: Exchange) -> None:
        exchange.sleep(3.0)
        try:
            exchange.start(200, {"Content-Type": PNG_MIME, "Content-Length": str(len(content))})
            exchange.write(content)
        except OSError:
            pass

    vision_server.route("/vision-assets/slow-headers.png", handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageDownloadTimeoutError) as excinfo:
            await loader.load(
                (descriptor(url=vision_server.url("/vision-assets/slow-headers.png"), content=content),)
            )

    assert_safe_error(excinfo.value, VisionImageDownloadTimeoutError)


async def test_response_chunk_timeout_is_mapped(vision_server: FakeVisionServer) -> None:
    content = png_bytes()

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Type": PNG_MIME, "Content-Length": str(len(content))})
        exchange.write(content[:2])
        exchange.sleep(3.0)
        try:
            exchange.write(content[2:])
        except OSError:
            pass

    vision_server.route("/vision-assets/stall.png", handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageDownloadTimeoutError) as excinfo:
            await loader.load(
                (descriptor(url=vision_server.url("/vision-assets/stall.png"), content=content),)
            )

    assert_safe_error(excinfo.value, VisionImageDownloadTimeoutError)


async def test_total_download_timeout_is_mapped(vision_server: FakeVisionServer) -> None:
    """每块间隔都在读超时内，但整体超过 connect+read 的硬总超时。

    块间隔 0.5 秒 < 读超时 1.0 秒，所以不是读超时；总预算 1.4 秒才是触发点。
    """

    def handler(exchange: Exchange) -> None:
        exchange.start(200, {"Content-Type": PNG_MIME, "Transfer-Encoding": "chunked"})
        try:
            for _ in range(20):
                exchange.write_chunk(b"z" * 8)
                exchange.sleep(0.5)
            exchange.end_chunks()
        except OSError:
            pass

    vision_server.route("/vision-assets/drip.png", handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageDownloadTimeoutError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url("/vision-assets/drip.png"), size_bytes=8192
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageDownloadTimeoutError)


@pytest.mark.parametrize(
    "exception_type",
    [httpx.ConnectTimeout, httpx.ConnectError, httpx.ReadError, httpx.RemoteProtocolError],
)
async def test_transport_failures_are_mapped(exception_type: type[Exception]) -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        raise exception_type("底层传输失败，不得外泄")

    settings = build_settings(vision_allowed_image_origins=("http://127.0.0.1:1",))
    client = httpx.AsyncClient(transport=httpx.MockTransport(handler), follow_redirects=False)
    expected = (
        VisionImageDownloadTimeoutError
        if exception_type is httpx.ConnectTimeout
        else VisionImageDownloadUnavailableError
    )
    try:
        async with LoaderHarness(settings, client) as loader:
            with pytest.raises(expected) as excinfo:
                await loader.load(
                    (unvalidated_descriptor(fetch_url="http://127.0.0.1:1/vision-assets/a.png"),)
                )
    finally:
        await client.aclose()

    assert "底层传输失败" not in str(excinfo.value)
    assert_safe_error(excinfo.value, expected)


# --------------------------------------------------------------------------
# 15.1.15 摘要
# --------------------------------------------------------------------------


async def test_sha256_mismatch_is_rejected(vision_server: FakeVisionServer) -> None:
    """内容与描述符摘要不一致：即使长度和格式都合法也必须拒绝。"""
    served = png_bytes((8, 6))
    tampered = bytearray(served)
    tampered[-1] ^= 0xFF
    tampered = bytes(tampered)
    assert len(tampered) == len(served)

    vision_server.serve_bytes(PATH_ONE, tampered)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=served),))

    assert_safe_error(excinfo.value, VisionImageIntegrityError)
    assert_no_secret_in_failure(
        excinfo.value, digest_of(served), digest_of(tampered), b64_of(served)
    )


# --------------------------------------------------------------------------
# 15.1.16 合法格式
# --------------------------------------------------------------------------


@pytest.mark.parametrize(
    ("image_format", "mime_type", "size"),
    [
        ("PNG", PNG_MIME, (8, 6)),
        ("JPEG", JPEG_MIME, (8, 6)),
        ("WEBP", WEBP_MIME, (8, 6)),
        ("PNG", PNG_MIME, (1, 1)),
        ("PNG", PNG_MIME, (200, 150)),
    ],
)
async def test_supported_formats_succeed(
    vision_server: FakeVisionServer,
    image_format: str,
    mime_type: str,
    size: tuple[int, int],
) -> None:
    content = encode_image(image_format, size=size)
    vision_server.serve_bytes("/vision-assets/ok", content, mime_type=mime_type)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load(
            (
                descriptor(
                    url=vision_server.url("/vision-assets/ok"),
                    content=content,
                    mime_type=mime_type,
                    width=size[0],
                    height=size[1],
                ),
            )
        )

    assert loaded[0].mime_type == mime_type
    assert (loaded[0].width, loaded[0].height) == size
    assert loaded[0].content == content


# --------------------------------------------------------------------------
# 15.1.17 内容二次校验
# --------------------------------------------------------------------------


async def test_text_masquerading_as_image_is_rejected(vision_server: FakeVisionServer) -> None:
    payload = b"this is definitely not an image, just plain text"
    vision_server.serve_bytes("/vision-assets/fake.png", payload)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url("/vision-assets/fake.png"),
                        size_bytes=len(payload),
                        sha256=digest_of(payload),
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_real_format_mismatching_descriptor_mime_is_rejected(
    vision_server: FakeVisionServer,
) -> None:
    """HTTP 头与描述符都声称 PNG，真实字节是 JPEG。"""
    content = jpeg_bytes()
    vision_server.serve_bytes(PATH_ONE, content, mime_type=PNG_MIME)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError):
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url(PATH_ONE),
                        size_bytes=len(content),
                        sha256=digest_of(content),
                    ),
                )
            )


async def test_dimension_mismatch_is_rejected(vision_server: FakeVisionServer) -> None:
    content = png_bytes((8, 6))
    vision_server.serve_bytes(PATH_ONE, content)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url(PATH_ONE),
                        size_bytes=len(content),
                        sha256=digest_of(content),
                        width=16,
                        height=12,
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_oversized_dimension_is_rejected(vision_server: FakeVisionServer) -> None:
    width = MAX_RUNTIME_IMAGE_DIMENSION + 1
    content = png_bytes((width, 1))
    vision_server.serve_bytes("/vision-assets/wide.png", content)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url("/vision-assets/wide.png"),
                        size_bytes=len(content),
                        sha256=digest_of(content),
                        width=width,
                        height=1,
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


async def test_excessive_pixel_count_is_rejected(vision_server: FakeVisionServer) -> None:
    """边长都在上限内，像素总数超过协议上限时同样拒绝。"""
    side = MAX_RUNTIME_IMAGE_DIMENSION
    assert side * side > 16_000_000
    content = png_bytes((side, side))
    vision_server.serve_bytes("/vision-assets/square.png", content)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url("/vision-assets/square.png"),
                        size_bytes=len(content),
                        sha256=digest_of(content),
                        width=side,
                        height=side,
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


# --------------------------------------------------------------------------
# 15.1.18 动画
# --------------------------------------------------------------------------


@pytest.mark.parametrize(
    ("name", "builder", "mime_type"),
    [
        ("animated.webp", animated_webp_bytes, WEBP_MIME),
        ("animated.png", animated_png_bytes, PNG_MIME),
    ],
)
async def test_animated_images_are_rejected(
    vision_server: FakeVisionServer,
    name: str,
    builder: Callable[[], bytes],
    mime_type: str,
) -> None:
    content = builder()
    with Image.open(io.BytesIO(content)) as probe:
        assert getattr(probe, "is_animated", False) is True, "夹具必须是真正的动画图"

    vision_server.serve_bytes(f"/vision-assets/{name}", content, mime_type=mime_type)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url(f"/vision-assets/{name}"),
                        size_bytes=len(content),
                        sha256=digest_of(content),
                        mime_type=mime_type,
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


# --------------------------------------------------------------------------
# 15.1.19 截断图片
# --------------------------------------------------------------------------


async def test_truncated_image_is_rejected(vision_server: FakeVisionServer) -> None:
    content = truncated_png_bytes()
    vision_server.serve_bytes("/vision-assets/truncated.png", content)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError) as excinfo:
            await loader.load(
                (
                    unvalidated_descriptor(
                        fetch_url=vision_server.url("/vision-assets/truncated.png"),
                        size_bytes=len(content),
                        sha256=digest_of(content),
                    ),
                )
            )

    assert_safe_error(excinfo.value, VisionImageIntegrityError)


# --------------------------------------------------------------------------
# 15.1.20 多图顺序与整批失败
# --------------------------------------------------------------------------


async def test_multiple_images_are_returned_in_ordinal_order(
    vision_server: FakeVisionServer,
) -> None:
    first, second, third = png_bytes((8, 6)), jpeg_bytes((10, 4)), webp_bytes((6, 9))
    vision_server.serve_bytes("/vision-assets/1.png", first)
    vision_server.serve_bytes("/vision-assets/2.jpg", second, mime_type=JPEG_MIME)
    vision_server.serve_bytes("/vision-assets/3.webp", third, mime_type=WEBP_MIME)

    images = (
        descriptor(url=vision_server.url("/vision-assets/1.png"), content=first, ordinal=1),
        descriptor(
            url=vision_server.url("/vision-assets/2.jpg"),
            content=second,
            mime_type=JPEG_MIME,
            width=10,
            height=4,
            ordinal=2,
            image_id=IMAGE_ID_TWO,
        ),
        descriptor(
            url=vision_server.url("/vision-assets/3.webp"),
            content=third,
            mime_type=WEBP_MIME,
            width=6,
            height=9,
            ordinal=3,
            image_id=IMAGE_ID_THREE,
        ),
    )

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load(images)

    assert [item.ordinal for item in loaded] == [1, 2, 3]
    assert [item.id for item in loaded] == [IMAGE_ID_ONE, IMAGE_ID_TWO, IMAGE_ID_THREE]
    assert [item.content for item in loaded] == [first, second, third]


async def test_one_failing_image_fails_the_whole_batch(
    vision_server: FakeVisionServer,
) -> None:
    first, third = png_bytes((8, 6)), png_bytes((8, 6))
    vision_server.serve_bytes("/vision-assets/1.png", first)
    vision_server.serve_bytes("/vision-assets/2.png", png_bytes((8, 6)))
    vision_server.serve_bytes("/vision-assets/3.png", third)

    images = (
        descriptor(url=vision_server.url("/vision-assets/1.png"), content=first, ordinal=1),
        descriptor(
            url=vision_server.url("/vision-assets/2.png"),
            content=b"corrupted-not-an-image",
            ordinal=2,
            image_id=IMAGE_ID_TWO,
        ),
        descriptor(
            url=vision_server.url("/vision-assets/3.png"),
            content=third,
            ordinal=3,
            image_id=IMAGE_ID_THREE,
        ),
    )

    async with LoaderHarness(settings_for(vision_server)) as loader:
        with pytest.raises(VisionImageIntegrityError):
            await loader.load(images)

    assert vision_server.hits("/vision-assets/3.png") == 0, "前面失败后不得继续下载后续图片"


# --------------------------------------------------------------------------
# 15.1.21 专用客户端
# --------------------------------------------------------------------------

TRANSPORT_LOGGERS = ("httpx", "httpcore")


@pytest.fixture()
def restored_transport_log_levels() -> Iterator[None]:
    """记录并在测试结束后恢复传输层日志级别，避免污染其他测试。

    恢复的是本测试开始前的级别；生产工厂设置的 WARNING 策略本身不会因此
    失效——它会在每次创建客户端时重新施加。
    """
    original = {name: logging.getLogger(name).level for name in TRANSPORT_LOGGERS}
    yield
    for name, level in original.items():
        logging.getLogger(name).setLevel(level)


@pytest.fixture()
def permissive_transport_logging() -> Iterator[None]:
    """把传输层级别临时放宽到 DEBUG，让"如果记了就能捞到"成立。

    工厂随后会把 httpx/httpcore 压回 WARNING，所以本夹具只影响断言是否
    有判别力：若策略失效，捕获里必然出现完整 URL。测试结束后恢复原级别。
    """
    original = {name: logging.getLogger(name).level for name in TRANSPORT_LOGGERS}
    for name in TRANSPORT_LOGGERS:
        logging.getLogger(name).setLevel(logging.DEBUG)
    yield
    for name, level in original.items():
        logging.getLogger(name).setLevel(level)


async def test_client_factory_disables_redirects_and_environment() -> None:
    settings = build_settings()
    client = create_vision_http_client(settings)
    try:
        assert client.follow_redirects is False, "必须显式关闭重定向跟随"
        assert client.trust_env is False, "必须忽略系统代理与 .netrc 等环境凭据"
        assert client.timeout.connect == pytest.approx(
            settings.vision_download_connect_timeout_seconds
        )
        assert client.timeout.read == pytest.approx(settings.vision_download_read_timeout_seconds)
    finally:
        await client.aclose()


async def test_client_factory_configures_no_implicit_credentials() -> None:
    settings = build_settings()
    client = create_vision_http_client(settings)
    try:
        header_names = {name.lower() for name in client.headers}
        assert "authorization" not in header_names
        assert "cookie" not in header_names
        assert "proxy-authorization" not in header_names
        assert client.headers.get("Accept-Encoding") == "identity"
    finally:
        await client.aclose()


async def test_client_factory_ignores_environment_proxy(
    vision_server: FakeVisionServer,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """即使环境里存在代理配置，请求仍必须直达白名单来源。"""
    monkeypatch.setenv("HTTP_PROXY", "http://127.0.0.1:9")
    monkeypatch.setenv("HTTPS_PROXY", "http://127.0.0.1:9")
    monkeypatch.setenv("ALL_PROXY", "http://127.0.0.1:9")
    monkeypatch.setenv("NO_PROXY", "")

    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert loaded[0].content == content
    assert vision_server.hits(PATH_ONE) == 1


async def test_client_factory_sends_no_credentials_on_the_wire(
    vision_server: FakeVisionServer,
) -> None:
    content = png_bytes()
    seen: dict[str, str] = {}

    def handler(exchange: Exchange) -> None:
        seen["accept-encoding"] = exchange.request_headers.get("Accept-Encoding", "")
        seen["authorization"] = exchange.request_headers.get("Authorization", "")
        seen["cookie"] = exchange.request_headers.get("Cookie", "")
        exchange.start(200, {"Content-Type": PNG_MIME, "Content-Length": str(len(content))})
        exchange.write(content)

    vision_server.route(PATH_ONE, handler)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    assert seen["accept-encoding"] == "identity", "必须显式发送 Accept-Encoding: identity"
    assert seen["authorization"] == "", "下载请求不得携带 Authorization"
    assert seen["cookie"] == "", "下载请求不得携带 Cookie"


async def test_client_factory_raises_transport_log_levels(
    restored_transport_log_levels: None,
) -> None:
    """httpx/httpcore 的日志级别必须被工厂压到 WARNING，且持续生效。

    这是有意的进程级安全策略：httpx 在 INFO 级别会写出完整请求 URL，
    下载地址是带签名的预签名 URL，查询参数进日志等同于泄露凭据。
    """
    client = create_vision_http_client(build_settings())
    try:
        levels = {name: logging.getLogger(name).level for name in TRANSPORT_LOGGERS}
    finally:
        await client.aclose()

    assert levels == {"httpx": logging.WARNING, "httpcore": logging.WARNING}

    # 客户端关闭后策略不得回退：工厂设置的是进程级日志级别，不是客户端私有配置。
    assert logging.getLogger("httpx").isEnabledFor(logging.INFO) is False
    assert logging.getLogger("httpcore").isEnabledFor(logging.INFO) is False


# --------------------------------------------------------------------------
# 15.1.22 不泄露
# --------------------------------------------------------------------------


async def test_loaded_image_repr_does_not_contain_bytes(vision_server: FakeVisionServer) -> None:
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)

    async with LoaderHarness(settings_for(vision_server)) as loader:
        loaded = await loader.load((descriptor(url=vision_server.url(PATH_ONE), content=content),))

    rendered = repr(loaded[0])
    assert b64_of(content) not in rendered
    assert content.decode("latin-1") not in rendered
    assert digest_of(content) not in rendered
    assert vision_server.origin not in rendered


async def test_loader_does_not_log_sensitive_values(
    vision_server: FakeVisionServer,
    caplog: pytest.LogCaptureFixture,
    permissive_transport_logging: None,
) -> None:
    """不限来源地断言：任何一条日志都不得夹带 URL、摘要、Base64 或图片字节。

    这里刻意**不再**按 logger 名过滤：签名 URL 的查询参数一旦进日志就是
    凭据泄露，既不接受"那不是本模块写的"，也不接受"那在第三方库的级别里"。
    夹具把传输层级别放到 DEBUG，使"如果记了就一定捞得到"成立。
    """
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)
    sentinel = uuid4().hex
    url = f"{vision_server.url(PATH_ONE)}?sig={sentinel}"

    with caplog.at_level(logging.DEBUG):
        async with LoaderHarness(settings_for(vision_server)) as loader:
            with pytest.raises(VisionImageIntegrityError):
                await loader.load(
                    (descriptor(url=url, content=content, width=16, height=12),)
                )

    joined = "\n".join(record.getMessage() for record in caplog.records)
    assert digest_of(content) not in joined
    assert b64_of(content) not in joined
    for marker in FORBIDDEN_MARKERS:
        assert marker not in joined
    assert vision_server.origin not in joined, "日志不得出现下载来源"
    assert sentinel not in joined, "日志不得出现签名查询参数"
    assert "sig=" not in joined


async def test_successful_download_logs_no_signed_url(
    vision_server: FakeVisionServer,
    caplog: pytest.LogCaptureFixture,
    permissive_transport_logging: None,
) -> None:
    """真实 socket：带签名参数的下载成功，捕获到的日志不得含 URL 或哨兵。

    httpx 会在 INFO 级别记录完整请求行，所以"成功路径"同样必须被压住。
    """
    content = png_bytes()
    vision_server.serve_bytes(PATH_ONE, content)
    sentinel = uuid4().hex
    url = f"{vision_server.url(PATH_ONE)}?sig={sentinel}"

    with caplog.at_level(logging.DEBUG):
        # 自证判别力：捕获打开时 INFO 本来是放行的，只有工厂把它压下去了，
        # 断言才不是空证明。
        assert logging.getLogger("httpx").isEnabledFor(logging.INFO) is True

        async with LoaderHarness(settings_for(vision_server)) as loader:
            loaded = await loader.load((descriptor(url=url, content=content),))

        assert logging.getLogger("httpx").isEnabledFor(logging.INFO) is False

    assert loaded[0].content == content
    assert vision_server.hits(f"{PATH_ONE}?sig={sentinel}") == 1, "确实发生了一次真实请求"

    joined = "\n".join(record.getMessage() for record in caplog.records)
    assert vision_server.origin not in joined, "日志不得出现下载来源"
    assert PATH_ONE not in joined, "日志不得出现请求路径"
    assert sentinel not in joined, "日志不得出现签名查询参数"
    assert "sig=" not in joined
    assert digest_of(content) not in joined


async def test_failed_download_logs_no_signed_url(
    vision_server: FakeVisionServer,
    caplog: pytest.LogCaptureFixture,
    permissive_transport_logging: None,
) -> None:
    """真实 socket：请求失败时，异常与日志都不得泄漏签名 URL。"""
    content = png_bytes()
    # 状态码 200 但类型不合法：请求已真实发生，失败发生在响应之后。
    vision_server.serve_bytes(PATH_ONE, content, mime_type="application/octet-stream")
    sentinel = uuid4().hex
    url = f"{vision_server.url(PATH_ONE)}?sig={sentinel}"

    with caplog.at_level(logging.DEBUG):
        assert logging.getLogger("httpx").isEnabledFor(logging.INFO) is True

        async with LoaderHarness(settings_for(vision_server)) as loader:
            with pytest.raises(VisionImageIntegrityError) as excinfo:
                await loader.load((descriptor(url=url, content=content),))

    assert vision_server.hits(f"{PATH_ONE}?sig={sentinel}") == 1, "确实发生了一次真实请求"

    raised = excinfo.value
    rendered = f"{raised!s} {raised!r}"
    assert sentinel not in rendered
    assert vision_server.origin not in rendered

    joined = "\n".join(record.getMessage() for record in caplog.records)
    assert vision_server.origin not in joined, "失败路径日志不得出现下载来源"
    assert PATH_ONE not in joined
    assert sentinel not in joined, "失败路径日志不得出现签名查询参数"
    assert "sig=" not in joined
