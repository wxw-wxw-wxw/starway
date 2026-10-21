"""安全图片下载器：受限来源、受限长度、二次校验。

本模块是任务 9 的 SSRF 边界。它只做一件事：把任务 8 协议里已经授权过的
图片描述符，在**不信任上游校验**的前提下重新验证并取回字节。

安全不变量（全部由测试固定）：

1. 只允许命中配置里的精确来源 ``scheme://host[:port]``，空白名单失败关闭。
2. 不跟随任何重定向，不读取 3xx 的 ``Location``，不读取 3xx 的正文。
3. 不接受压缩内容编码，``Accept-Encoding: identity`` 显式发送。
4. 逐块读取，累计字节一旦超过上限立即中止，不用一次性无界加载。
5. 读完后核对 SHA-256、真实格式、宽高、像素总数与动画标志。
6. 任何失败都转成固定安全消息，不保留原始异常文本、URL、摘要或图片字节。
"""

from __future__ import annotations

import asyncio
import hashlib
import hmac
import io
import logging
from dataclasses import dataclass
from urllib.parse import urlsplit

import httpx
from PIL import Image

from contracts.agent_runtime import (
    MAX_RUNTIME_IMAGE_DIMENSION,
    MAX_RUNTIME_IMAGE_PIXELS,
    AgentRuntimeImage,
)
from core.runtime_config import AgentRuntimeSettings

_ALLOWED_SCHEMES = frozenset({"http", "https"})
_ALLOWED_MIME_TYPES = frozenset({"image/jpeg", "image/png", "image/webp"})
# Pillow 报告的真实格式 → 允许的 MIME。真实格式必须同时等于 HTTP 头与描述符。
_FORMAT_MIME_TYPES = {"JPEG": "image/jpeg", "PNG": "image/png", "WEBP": "image/webp"}


class VisionImageLoadError(Exception):
    """安全下载失败的基类，只携带固定安全消息。"""

    message = "图片下载失败"

    def __init__(self) -> None:
        super().__init__(self.message)


class VisionImageSourceNotAllowedError(VisionImageLoadError):
    """来源不在白名单内，或 URL 形状本身不可接受。"""

    message = "图片下载来源不在允许的范围内"


class VisionImageDownloadTimeoutError(VisionImageLoadError):
    """连接、响应头、响应块或整体总超时。"""

    message = "图片下载超时"


class VisionImageDownloadUnavailableError(VisionImageLoadError):
    """状态码非 200、传输失败、连接中断或声明长度与实际不符。"""

    message = "图片下载不可用"


class VisionImageIntegrityError(VisionImageLoadError):
    """响应或内容不满足协议约束（长度、编码、类型、摘要、尺寸、动画）。"""

    message = "图片内容未通过安全校验"


@dataclass(frozen=True, slots=True, repr=False)
class LoadedVisionImage:
    """校验通过的图片字节。

    ``repr=False`` 是安全约束：调试或异常时不得自动打印图片字节。
    """

    id: str
    ordinal: int
    mime_type: str
    width: int
    height: int
    content: bytes


_TRANSPORT_LOG_LOGGERS = ("httpx", "httpcore")


def _silence_transport_url_logging() -> None:
    """把传输层的标准日志级别提高到 WARNING。

    这是**有意的进程级安全策略**，不是这个客户端的私有配置：httpx 会在
    INFO 级别写出完整的请求 URL，而本任务的下载地址是带签名的预签名
    URL，查询参数进日志等同于泄露凭据。标准 logging 的级别挂在进程内的
    logger 对象上，客户端工厂没有办法把它限制成"只对这一个客户端生效"，
    所以这里明确按进程级策略执行，并接受它对同进程内其他 httpx/httpcore
    使用者的影响。调用方不需要、也不应该再单独配置。
    """
    for name in _TRANSPORT_LOG_LOGGERS:
        logging.getLogger(name).setLevel(logging.WARNING)


def create_vision_http_client(settings: AgentRuntimeSettings) -> httpx.AsyncClient:
    """创建专用下载客户端。

    固定关闭重定向与环境凭据，不配置任何默认 Authorization/Cookie 或对象
    存储凭据，并关闭传输层的 URL 日志。生产客户端的创建与关闭属于任务 10
    的依赖生命周期，任务 10 必须复用本工厂，不得另建一套客户端。
    """
    _silence_transport_url_logging()

    connect = settings.vision_download_connect_timeout_seconds
    read = settings.vision_download_read_timeout_seconds
    return httpx.AsyncClient(
        follow_redirects=False,
        trust_env=False,
        timeout=httpx.Timeout(connect=connect, read=read, write=connect, pool=connect),
        headers={"Accept-Encoding": "identity"},
    )


class VisionImageLoader:
    """按 ordinal 顺序串行下载并校验一批图片，任意一张失败即整批失败。"""

    def __init__(self, *, settings: AgentRuntimeSettings, client: httpx.AsyncClient) -> None:
        self._settings = settings
        self._client = client

    async def load(
        self,
        images: tuple[AgentRuntimeImage, ...],
    ) -> tuple[LoadedVisionImage, ...]:
        loaded: list[LoadedVisionImage] = []
        for image in images:
            loaded.append(await self._load_one(image))
        return tuple(loaded)

    # -- 单张 ---------------------------------------------------------------

    async def _load_one(self, image: AgentRuntimeImage) -> LoadedVisionImage:
        self._require_allowed_origin(image.fetch_url)
        limit = min(self._settings.vision_max_image_bytes, image.size_bytes)
        total_timeout = (
            self._settings.vision_download_connect_timeout_seconds
            + self._settings.vision_download_read_timeout_seconds
        )
        try:
            async with asyncio.timeout(total_timeout):
                content = await self._download(image, limit)
        except VisionImageLoadError:
            raise
        except (TimeoutError, httpx.TimeoutException):
            raise VisionImageDownloadTimeoutError from None
        except (httpx.HTTPError, OSError):
            raise VisionImageDownloadUnavailableError from None

        self._verify_content(image, content)
        return LoadedVisionImage(
            id=image.id,
            ordinal=image.ordinal,
            mime_type=image.mime_type,
            width=image.width,
            height=image.height,
            content=content,
        )

    # -- 来源白名单 ---------------------------------------------------------

    def _require_allowed_origin(self, fetch_url: str) -> None:
        """请求前重新解析，只按 ``scheme://lowercase-host[:port]`` 精确比较。"""
        try:
            parts = urlsplit(fetch_url)
            scheme = parts.scheme.lower()
            host = parts.hostname
            port = parts.port
        except ValueError:
            raise VisionImageSourceNotAllowedError from None

        if scheme not in _ALLOWED_SCHEMES:
            raise VisionImageSourceNotAllowedError
        if not host:
            raise VisionImageSourceNotAllowedError
        if parts.username is not None or parts.password is not None:
            raise VisionImageSourceNotAllowedError
        if parts.fragment:
            raise VisionImageSourceNotAllowedError
        if port is not None and not 1 <= port <= 65535:
            raise VisionImageSourceNotAllowedError

        origin = f"{scheme}://{host.lower()}" if port is None else f"{scheme}://{host.lower()}:{port}"
        # 显式端口与省略端口是两个来源，不做 80/443 的隐式合并。
        if origin not in self._settings.vision_allowed_image_origins:
            raise VisionImageSourceNotAllowedError

    # -- 下载 ---------------------------------------------------------------

    async def _download(self, image: AgentRuntimeImage, limit: int) -> bytes:
        async with self._client.stream(
            "GET",
            image.fetch_url,
            headers={"Accept-Encoding": "identity"},
        ) as response:
            declared = self._inspect_headers(response, image, limit)

            chunks: list[bytes] = []
            received = 0
            # aiter_raw：拿原始字节，不做隐式解码，块边界与网络读取一致。
            async for chunk in response.aiter_raw():
                if not chunk:
                    continue
                received += len(chunk)
                if received > limit:
                    raise VisionImageIntegrityError
                chunks.append(chunk)

        body = b"".join(chunks)
        if declared is not None and len(body) != declared:
            raise VisionImageDownloadUnavailableError
        if not body:
            raise VisionImageIntegrityError
        if len(body) != image.size_bytes:
            raise VisionImageIntegrityError
        return body

    def _inspect_headers(
        self,
        response: httpx.Response,
        image: AgentRuntimeImage,
        limit: int,
    ) -> int | None:
        """在读取正文之前完成状态码、编码、类型与长度的判定。

        3xx 也在这里以固定安全错误结束：不读取 ``Location``，不发起第二次
        请求，也不读取响应正文。
        """
        if response.status_code != 200:
            raise VisionImageDownloadUnavailableError

        encoding = response.headers.get("Content-Encoding", "").strip().lower()
        if encoding and encoding != "identity":
            raise VisionImageDownloadUnavailableError

        content_type = response.headers.get("Content-Type")
        if content_type is None:
            raise VisionImageIntegrityError
        mime_type = content_type.split(";", 1)[0].strip().lower()
        if mime_type not in _ALLOWED_MIME_TYPES:
            raise VisionImageIntegrityError
        if mime_type != image.mime_type:
            raise VisionImageIntegrityError

        raw_length = response.headers.get("Content-Length")
        if raw_length is None:
            transfer_encoding = response.headers.get("Transfer-Encoding", "").lower()
            if "chunked" not in transfer_encoding:
                raise VisionImageIntegrityError
            return None

        text = raw_length.strip()
        if not text.isascii() or not text.isdigit():
            raise VisionImageIntegrityError
        declared = int(text)
        if declared > limit:
            raise VisionImageIntegrityError
        return declared

    # -- 内容二次校验 -------------------------------------------------------

    def _verify_content(self, image: AgentRuntimeImage, content: bytes) -> None:
        """摘要 → 真实格式 → 宽高 → 协议上限 → 动画 → 完整解码，顺序固定。"""
        actual_digest = hashlib.sha256(content).hexdigest()
        if not hmac.compare_digest(actual_digest, image.sha256):
            raise VisionImageIntegrityError

        try:
            with Image.open(io.BytesIO(content)) as probe:
                image_format = probe.format or ""
                width, height = probe.size
                animated = bool(getattr(probe, "is_animated", False))
                frames = int(getattr(probe, "n_frames", 1))
        except Exception:
            raise VisionImageIntegrityError from None

        if _FORMAT_MIME_TYPES.get(image_format) != image.mime_type:
            raise VisionImageIntegrityError
        if (width, height) != (image.width, image.height):
            raise VisionImageIntegrityError
        if width > MAX_RUNTIME_IMAGE_DIMENSION or height > MAX_RUNTIME_IMAGE_DIMENSION:
            raise VisionImageIntegrityError
        if width * height > MAX_RUNTIME_IMAGE_PIXELS:
            raise VisionImageIntegrityError
        if animated or frames != 1:
            raise VisionImageIntegrityError

        # 先 verify() 再重新打开 load()：确认不是截断、伪造或局部可解析文件。
        # 不改写 Pillow 进程级容错开关，也不允许截断图片。
        try:
            with Image.open(io.BytesIO(content)) as probe:
                probe.verify()
            with Image.open(io.BytesIO(content)) as reopened:
                reopened.load()
        except Exception:
            raise VisionImageIntegrityError from None
