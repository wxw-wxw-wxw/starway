"""双路径任务 4：图片细节观察的受控访问、安全加载、字节复用与结果整形。

本模块是图片观察的受控边界，只做四件事：

1. 经内部 HTTP 端点核对当前运行对所选图片的访问状态，必要时取得新的短期
   签名地址；请求独立构造，不继承客户端默认头、Cookie 或环境凭据。
2. 用正式 ``VisionImageLoader`` 校验来源白名单并二次校验字节，随后按运行
   内缓存复用；缓存键绑定编号、ordinal、摘要与元数据，不以签名地址为键。
3. 用单次视觉门面（``MeasuredVisionObservation``）绑定一次尝试的模型计量：
   重复调用、换目标、未开始/已结算的处理与任务 3 的嵌入计量同口径。
4. 把模型输出解析成有界的观察结果并整形为证据载荷与摘录。

不读取环境、不写数据库、不构造真实客户端、不写日志；错误只携带固定安全
消息，不回显签名地址、共享密钥、摘要或图片字节。
"""

from __future__ import annotations

import asyncio
import base64
import json
from dataclasses import dataclass, field
from datetime import datetime, timezone
from typing import Any, Literal, TypeAlias
from urllib.parse import urlsplit
from uuid import UUID

import httpx

from agent.dual_path.budget import RunBudgetError
from agent.dual_path.tool_adapters import (
    ModelAttemptMeter,
    PreparedToolResult,
    build_tool_excerpt,
)
from agent.dual_path.tool_types import ToolSource, TrustedImageReference
from contracts.agent_runtime import (
    MAX_RUNTIME_IMAGES,
    MAX_RUNTIME_IMAGE_DIMENSION,
    MAX_RUNTIME_IMAGE_SIZE_BYTES,
    AgentRuntimeImage,
)
from services.token_budget import estimate_text_tokens
from services.vision_image_loader import (
    LoadedVisionImage,
    VisionImageDownloadTimeoutError,
    VisionImageDownloadUnavailableError,
    VisionImageIntegrityError,
    VisionImageLoadError,
    VisionImageLoader,
    VisionImageSourceNotAllowedError,
)

# ---------------------------------------------------------------------------
# 容量与协议常量
# ---------------------------------------------------------------------------

# 内部访问端点的固定路径；主机与端口由受控装配提供，模型不能影响其中任何一项。
INTERNAL_IMAGE_ACCESS_PATH = "/internal/v1/agent-run-image-access"

# 访问响应正文的累计读取上限：超过立即停止读取并关闭响应，不依赖 Content-Length。
MAX_ACCESS_RESPONSE_BYTES = 32 * 1024

# 受控访问的单次请求局部超时（连接、写入与读取合计最多等待 2 秒）：作为每
# 请求 extensions 显式传入，优先于客户端默认 timeout；调用方仍用剩余总时限
# 包裹整次核对，二者取先到者（局部超时只可能在总时间仍有余量时发生）。
LOCAL_ACCESS_TIMEOUT_SECONDS = 2.0

# 运行内字节缓存：最多三张，合计不超过 30 MiB（与部署单图上限相乘一致）。
MAX_CACHED_IMAGES = MAX_RUNTIME_IMAGES
MAX_CACHED_IMAGE_BYTES = 30 * 1024 * 1024

# 观察结果的容量：每组 8 条、每条 1000 字符；整份输出另有字符上限。
MAX_OBSERVATION_ITEMS_PER_GROUP = 8
MAX_OBSERVATION_ITEM_CHARACTERS = 1_000
MAX_OBSERVATION_OUTPUT_CHARACTERS = 80_000

OBSERVATION_PROMPT_VERSION = "observe-image.prompt.v1"

# 观察提示词的三个固定分组：可见标记、推断与依据、不确定之处。
OBSERVATION_GROUP_FIELDS: tuple[str, ...] = (
    "explicit_marks",
    "inferences",
    "uncertainties",
)

ImageAccessState: TypeAlias = Literal["accessible", "deleted", "delete_pending"]
IMAGE_ACCESS_STATES: tuple[str, ...] = ("accessible", "deleted", "delete_pending")


# ---------------------------------------------------------------------------
# 固定安全错误
# ---------------------------------------------------------------------------


class ImageObservationError(Exception):
    """图片观察层错误基类：只携带固定安全消息。

    构造参数里即使带着更细的原因也会被丢弃：错误链、日志与 repr 中不得出现
    签名地址、共享密钥、摘要或图片字节，因此这里不保留任何调用方文本。
    """

    message = "图片观察依赖不可用"

    def __init__(self, detail: str | None = None) -> None:
        super().__init__(self.message)


class ImageObservationAccessDenied(ImageObservationError):
    """端点明确拒绝当前运行访问所选图片；不区分绑定失败的具体原因。"""

    message = "当前运行未获准访问所选图片"


class ImageObservationUnavailable(ImageObservationError):
    """访问依赖不可用、响应非法或超出读取上限。"""

    message = "图片访问依赖当前不可用"


class ImageObservationAccessTimeout(ImageObservationError):
    """受控访问的局部超时：单次请求超过局部上限且总时间仍有余量，允许重试。"""

    message = "图片访问请求局部超时"


class ImageObservationOriginNotAllowed(ImageObservationError):
    """签名地址不在受控来源白名单内：装配或端点契约问题，不是可重试故障。"""

    message = "签名地址不在允许的来源范围内"


class ImageObservationDownloadFailed(ImageObservationError):
    """下载不可用或内容未通过二次校验；确定性失败，不重试。"""

    message = "图片下载或内容校验失败"


class ImageObservationDownloadTimeout(ImageObservationError):
    """受控的下载超时：物理请求可能已经发出，允许按上限重试。"""

    message = "图片下载超时"


class ImageObservationResultInvalid(ImageObservationError):
    """模型输出不符合观察结果契约。"""

    message = "观察结果不符合契约"


class VisionObservationError(RuntimeError):
    """单次视觉依赖受控错误基类：同样只保留固定安全消息。"""

    message = "视觉观察失败"

    def __init__(self, detail: str | None = None) -> None:
        super().__init__(self.message)


class VisionObservationAttemptTransient(VisionObservationError):
    """依赖明确声明的瞬时失败（如限流）：允许按尝试上限重试。"""

    message = "视觉观察瞬时失败"


class VisionObservationAttemptTimeout(VisionObservationError):
    """单次视觉请求局部超时且总时间仍有余量。"""

    message = "视觉观察局部超时"


class VisionObservationContractViolation(VisionObservationError):
    """视觉依赖违反单次调用/目标绑定/返回文本契约；确定性问题。"""

    message = "视觉依赖违反单次观察契约"


# ---------------------------------------------------------------------------
# 受控访问的请求与事实
# ---------------------------------------------------------------------------


def _require_aware_datetime(value: object, message: str) -> datetime:
    if type(value) is not datetime or value.tzinfo is None:
        raise ValueError(message)
    return value


def _require_canonical_uuid_text(value: object, message: str) -> str:
    """只接受规范小写连字符 UUID 文本；与工具参数的编号口径一致。"""
    if type(value) is not str or len(value) != 36 or value != value.lower():
        raise ValueError(message)
    try:
        parsed = UUID(value)
    except (ValueError, TypeError, AttributeError):
        raise ValueError(message) from None
    if str(parsed) != value:
        raise ValueError(message)
    return value


def _require_bytes_bounded(value: object, *, limit: int, message: str) -> bytes:
    if type(value) is not bytes or not (1 <= len(value) <= limit):
        raise ValueError(message)
    return value


@dataclass(frozen=True)
class ImageAccessRequest:
    """一次受控访问的请求事实：身份与范围全部来自可信上下文与目录。"""

    user_id: UUID
    conversation_id: UUID
    run_id: UUID
    request_id: str
    message_id: UUID
    image_ids: tuple[str, ...]
    renew: bool

    def __post_init__(self) -> None:
        for name in ("user_id", "conversation_id", "run_id", "message_id"):
            value = getattr(self, name)
            if type(value) is not UUID:
                raise ValueError(f"{name} 必须是 UUID")
        if type(self.request_id) is not str or not self.request_id.strip():
            raise ValueError("request_id 必须是非空字符串")
        if type(self.image_ids) is not tuple or not (
            1 <= len(self.image_ids) <= MAX_RUNTIME_IMAGES
        ):
            raise ValueError(f"image_ids 必须是 1..{MAX_RUNTIME_IMAGES} 项的元组")
        for item in self.image_ids:
            _require_canonical_uuid_text(item, "image_ids 只能包含规范 UUID 文本")
        if len(set(self.image_ids)) != len(self.image_ids):
            raise ValueError("image_ids 不能重复")
        if type(self.renew) is not bool:
            raise ValueError("renew 必须是布尔值")


@dataclass(frozen=True)
class ImageAccessGrant:
    """端点返回的一张图片的访问事实。

    ``sha256`` 与 ``fetch_url`` 关闭自动 repr：摘要与签名地址都只允许停留在
    受控访问层内部，不进入模型可操纵的参数、日志或错误链。
    """

    image_id: UUID
    ordinal: int
    state: ImageAccessState
    sha256: str = field(repr=False)
    mime_type: str = ""
    size_bytes: int = 0
    width: int = 0
    height: int = 0
    fetch_url: str | None = field(default=None, repr=False)
    url_expires_at: datetime | None = None

    def __post_init__(self) -> None:
        if type(self.image_id) is not UUID:
            raise ValueError("image_id 必须是 UUID")
        if type(self.ordinal) is not int or not (
            1 <= self.ordinal <= MAX_RUNTIME_IMAGES
        ):
            raise ValueError(f"ordinal 必须是 1..{MAX_RUNTIME_IMAGES} 的整数")
        if type(self.state) is not str or self.state not in IMAGE_ACCESS_STATES:
            raise ValueError("state 取值无效")
        if (
            type(self.sha256) is not str
            or len(self.sha256) != 64
            or any(character not in "0123456789abcdef" for character in self.sha256)
        ):
            raise ValueError("sha256 必须是 64 位小写十六进制")
        if type(self.mime_type) is not str or not self.mime_type.strip():
            raise ValueError("mime_type 必须是非空字符串")
        if type(self.size_bytes) is not int or not (
            1 <= self.size_bytes <= MAX_RUNTIME_IMAGE_SIZE_BYTES
        ):
            raise ValueError("size_bytes 超出允许范围")
        for name in ("width", "height"):
            value = getattr(self, name)
            if type(value) is not int or not (
                1 <= value <= MAX_RUNTIME_IMAGE_DIMENSION
            ):
                raise ValueError(f"{name} 超出允许范围")
        if self.fetch_url is not None:
            if type(self.fetch_url) is not str or not self.fetch_url.strip():
                raise ValueError("fetch_url 必须是非空字符串或 None")
            _require_aware_datetime(
                self.url_expires_at, "带签名地址时 url_expires_at 必须带时区"
            )
        elif self.url_expires_at is not None:
            raise ValueError("没有签名地址时不得携带到期时间")


@dataclass(frozen=True)
class ImageAccessBatch:
    """一次访问核对返回的整批事实；观察时间来自端点（数据库时间）。"""

    observed_at: datetime
    images: tuple[ImageAccessGrant, ...]

    def __post_init__(self) -> None:
        _require_aware_datetime(self.observed_at, "observed_at 必须带时区")
        if type(self.images) is not tuple:
            raise ValueError("images 必须是元组")
        if len(self.images) > MAX_RUNTIME_IMAGES:
            raise ValueError("访问事实超过图片数量上限")
        for item in self.images:
            if type(item) is not ImageAccessGrant:
                raise ValueError("访问事实只能包含 ImageAccessGrant")


# ---------------------------------------------------------------------------
# 受控访问提供者：独立请求构造、有界读取、固定错误
# ---------------------------------------------------------------------------

_UNSAFE_CLIENT_MESSAGE = "访问客户端必须是不带认证与请求修改钩子的受控客户端"
_INVALID_BASE_URL_MESSAGE = "访问端点地址必须是受控的 http/https 来源"
_INVALID_SECRET_MESSAGE = "内部凭据必须是非空字符串"


def _validate_controlled_client(client: object) -> httpx.AsyncClient:
    """构造断言失败关闭：任何默认凭据、钩子或环境凭据都拒绝使用。

    响应钩子同样拒绝：它会在本层读取之前消费正文，绕过字节上限与
    “先读后关闭”的顺序。转发前会再次调用本函数复核客户端的当前配置。
    """
    if not isinstance(client, httpx.AsyncClient):
        raise ValueError(_UNSAFE_CLIENT_MESSAGE)
    if client.auth is not None:
        raise ValueError(_UNSAFE_CLIENT_MESSAGE)
    if client.event_hooks.get("request") or client.event_hooks.get("response"):
        raise ValueError(_UNSAFE_CLIENT_MESSAGE)
    if client.follow_redirects is not False or client.trust_env is not False:
        raise ValueError(_UNSAFE_CLIENT_MESSAGE)
    for name in ("authorization", "cookie", "proxy-authorization"):
        if name in client.headers:
            raise ValueError(_UNSAFE_CLIENT_MESSAGE)
    if len(client.cookies) != 0:
        raise ValueError(_UNSAFE_CLIENT_MESSAGE)
    return client


def _assert_no_event_hooks(client: httpx.AsyncClient) -> None:
    """转发前复核：请求／响应钩子都会干扰本层独立构造的请求，必须为空。

    请求钩子可向请求注入头与正文；响应钩子会在本层读取之前消费正文，绕过
    字节上限与“读取后立即关闭”的顺序。两者只能由显式配置改动，因此每次
    转发前再复核一次；cookie jar 不在此列——独立构造的请求不经过它，服务端
    Set-Cookie 只是正常协议行为，且随请求显式传入 auth=None 与
    follow_redirects=False，客户端默认认证与重定向配置影响不到本请求。
    """
    if client.event_hooks.get("request") or client.event_hooks.get("response"):
        raise ValueError(_UNSAFE_CLIENT_MESSAGE)


# http 明文只允许明确的回环地址：签名地址与共享密钥不经明文跨主机传输。
_LOOPBACK_HOSTS = frozenset({"127.0.0.1", "::1"})


def _validate_base_url(value: object) -> str:
    """只接受带主机、无路径/查询/片段/用户信息且无空白的受控来源地址。

    https 允许任意主机名（对端身份由 TLS 保障）；http 只允许 127.0.0.1 与
    ::1 两个明确回环地址。解析用正式 URL 解析器完成，不做手工切分。
    """
    if type(value) is not str or not value:
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    if any(character.isspace() for character in value):
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    try:
        split = urlsplit(value)
        port = split.port  # 非法端口（非数字或超范围）在此抛 ValueError。
    except ValueError:
        raise ValueError(_INVALID_BASE_URL_MESSAGE) from None
    if port is not None and not 1 <= port <= 65535:
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    if split.scheme not in ("http", "https"):
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    if not split.hostname or not split.netloc:
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    if split.username is not None or split.password is not None:
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    if split.query or split.fragment or split.path not in ("", "/"):
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    if split.scheme == "http" and split.hostname not in _LOOPBACK_HOSTS:
        raise ValueError(_INVALID_BASE_URL_MESSAGE)
    return value


@dataclass(frozen=True)
class HttpImageAccessProvider:
    """内部访问端点的受控客户端：只发送独立构造的请求，不继承任何默认凭据。"""

    client: httpx.AsyncClient = field(repr=False)
    base_url: str = field(repr=False)
    shared_secret: str = field(repr=False)

    def __post_init__(self) -> None:
        _validate_controlled_client(self.client)
        _validate_base_url(self.base_url)
        if type(self.shared_secret) is not str or not self.shared_secret.strip():
            raise ValueError(_INVALID_SECRET_MESSAGE)

    async def check_access(self, request: ImageAccessRequest) -> ImageAccessBatch:
        """核对当前运行对所选图片的访问状态，必要时整批取得新的签名地址。"""
        if type(request) is not ImageAccessRequest:
            raise ValueError("访问请求必须是 ImageAccessRequest")
        # 转发前复核：客户端可变，钩子可能在构造断言之后被装上。
        _assert_no_event_hooks(self.client)
        http_request = httpx.Request(
            "POST",
            self.base_url.rstrip("/") + INTERNAL_IMAGE_ACCESS_PATH,
            headers={
                # 独立构造的请求只带显式协议头；Host/Content-Length 由 httpx 补齐。
                "X-Starway-Internal-Token": self.shared_secret,
                "Content-Type": "application/json",
                "Accept-Encoding": "identity",
            },
            content=json.dumps(
                {
                    "user_id": str(request.user_id),
                    "conversation_id": str(request.conversation_id),
                    "run_id": str(request.run_id),
                    "request_id": request.request_id,
                    "message_id": str(request.message_id),
                    "image_ids": list(request.image_ids),
                    "renew": request.renew,
                },
                ensure_ascii=False,
            ).encode("utf-8"),
            # 请求级受控超时（连接/写入/读取单次操作各受 2 秒上限）优先于客户端
            # 默认 timeout；它不能代替总局部期限，两秒总期限在 check_access 里
            # 用独立计时器包裹整次请求，调用方的剩余总时限再作为外层包裹生效。
            extensions={
                "timeout": httpx.Timeout(LOCAL_ACCESS_TIMEOUT_SECONDS).as_dict()
            },
        )
        failure: ImageObservationError | None = None
        response: httpx.Response | None = None
        payload_bytes: bytes | None = None
        # 独立的两秒总局部期限：覆盖发起请求、等待响应与完整有界读取（含关闭）。
        # 请求级 timeout 只约束单次操作，慢速持续返回仍可能把整次读取拖出上限。
        local_limit = asyncio.timeout(LOCAL_ACCESS_TIMEOUT_SECONDS)
        try:
            async with local_limit:
                response = await self.client.send(
                    http_request, auth=None, follow_redirects=False, stream=True
                )
                try:
                    payload_bytes = await self._read_payload(response)
                finally:
                    await self._close_quietly(response)
        except asyncio.CancelledError:
            # 外部取消（含外层运行截止时间发出的取消）原样传播：由外层归类为
            # deadline 等既有终态，不在本层误判成可重试的局部故障。
            raise
        except ImageObservationError:
            # 读取助手已完成的确定性分类（访问拒绝／不可用／受控局部超时）
            # 原样传出：不在这里二次归类。
            raise
        except httpx.TimeoutException:
            # 单次操作超时（请求级 timeout）：仍属受控局部超时，可按上限重试。
            failure = ImageObservationAccessTimeout()
        except TimeoutError:
            if local_limit.expired():
                # 本地两秒总期限确实到期：受控局部超时。
                failure = ImageObservationAccessTimeout()
            else:
                # 依赖提前抛出的裸 TimeoutError：不推定可重试，保守归为不可用。
                failure = ImageObservationUnavailable()
        except Exception:
            failure = ImageObservationUnavailable()
        if failure is not None:
            # 在 except 块之外抛出：不把不可信的传输层异常挂进 __context__ 链。
            raise failure from None
        assert payload_bytes is not None
        return self._parse_payload(payload_bytes, request)

    # -- 响应读取（有界、无隐式解压、任何退出路径都关闭） ------------------

    async def _read_payload(self, response: httpx.Response) -> bytes:
        encoding = response.headers.get("Content-Encoding", "").strip().lower()
        if encoding not in ("", "identity"):
            # 禁止隐式解压：压缩正文会在计数之前被展开，绕过字节上限。
            raise ImageObservationUnavailable()
        body = await self._read_bounded(response)
        if response.status_code in (401, 404):
            raise ImageObservationAccessDenied()
        if response.status_code != 200:
            raise ImageObservationUnavailable()
        return body

    async def _read_bounded(self, response: httpx.Response) -> bytes:
        if response.is_stream_consumed:
            # 正文已被他人读取（响应钩子、中间层或已物化替身）：本层无法再按
            # 上限有界读取，失败关闭；不为测试或兼容性放宽生产边界。
            raise ImageObservationUnavailable()
        chunks: list[bytes] = []
        received = 0
        failure: ImageObservationError | None = None
        try:
            async for chunk in response.aiter_raw():
                if not chunk:
                    continue
                received += len(chunk)
                if received > MAX_ACCESS_RESPONSE_BYTES:
                    # 立即停止读取；关闭由调用方的 finally 统一完成。
                    failure = ImageObservationUnavailable()
                    break
                chunks.append(chunk)
        except asyncio.CancelledError:
            raise
        except httpx.TimeoutException:
            # 流式读取期间的局部超时：受控局部故障，允许按尝试上限重试。
            failure = ImageObservationAccessTimeout()
        except Exception:
            failure = ImageObservationUnavailable()
        if failure is not None:
            # 在 except 块之外抛出：错误链不携带原始正文或传输层异常。
            raise failure from None
        return b"".join(chunks)

    async def _close_quietly(self, response: httpx.Response) -> None:
        try:
            await response.aclose()
        except Exception:
            pass

    # -- 事实解析（严格、逐项、不回显） ------------------------------------

    def _parse_payload(
        self, payload_bytes: bytes, request: ImageAccessRequest
    ) -> ImageAccessBatch:
        payload: Any = None
        decode_failed = False
        try:
            payload = json.loads(payload_bytes.decode("utf-8"))
        except Exception:
            decode_failed = True
        if decode_failed:
            # 在 except 块之外抛出：JSONDecodeError 的 .doc 属性携带原始正文，
            # 不能通过 __context__ 链把它带出去。
            raise ImageObservationUnavailable() from None
        if type(payload) is not dict or set(payload) != {"observed_at", "images"}:
            raise ImageObservationUnavailable()
        observed_at = _parse_rfc3339(payload["observed_at"])
        if observed_at is None:
            raise ImageObservationUnavailable()
        raw_images = payload["images"]
        if type(raw_images) is not list or len(raw_images) > MAX_RUNTIME_IMAGES:
            raise ImageObservationUnavailable()
        grants: list[ImageAccessGrant] = []
        for item in raw_images:
            grant = _parse_grant(item)
            if grant is None:
                raise ImageObservationUnavailable()
            grants.append(grant)
        if tuple(str(grant.image_id) for grant in grants) != request.image_ids:
            # 编号、数量或顺序与请求不一致：整批拒绝，不做部分交付。
            raise ImageObservationUnavailable()
        for grant in grants:
            if request.renew and grant.fetch_url is None:
                # 整批全有或全无：需要签名时任何一张没有地址都视为签名失败。
                raise ImageObservationUnavailable()
            if not request.renew and grant.fetch_url is not None:
                raise ImageObservationUnavailable()
            if grant.fetch_url is not None and grant.url_expires_at <= observed_at:
                # 以端点给出的观察时间为准（数据库时间），不使用本机时钟放宽。
                raise ImageObservationUnavailable()
        return ImageAccessBatch(observed_at=observed_at, images=tuple(grants))


_GRANT_FIELDS = (
    "image_id",
    "ordinal",
    "state",
    "sha256",
    "mime_type",
    "size_bytes",
    "width",
    "height",
    "fetch_url",
    "url_expires_at",
)


def _parse_rfc3339(value: object) -> datetime | None:
    if type(value) is not str or not value:
        return None
    text = value[:-1] + "+00:00" if value[-1] in ("Z", "z") else value
    try:
        parsed = datetime.fromisoformat(text)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        return None
    return parsed


def _parse_grant(value: object) -> ImageAccessGrant | None:
    """严格解析一条访问事实；任何形状问题都拒绝，不修正、不回显输入。"""
    if type(value) is not dict or set(value) != set(_GRANT_FIELDS):
        return None
    image_id = _try(_require_canonical_uuid_text, value["image_id"], "image_id 非法")
    if image_id is None:
        return None
    fetch_url = value["fetch_url"]
    if fetch_url is not None:
        if type(fetch_url) is not str or not fetch_url:
            return None
        if any(character.isspace() for character in fetch_url):
            return None
        if fetch_url.startswith("http://") or fetch_url.startswith("https://"):
            pass
        else:
            return None
    url_expires_at: datetime | None = None
    if value["url_expires_at"] is not None:
        url_expires_at = _parse_rfc3339(value["url_expires_at"])
        if url_expires_at is None:
            return None
    try:
        return ImageAccessGrant(
            image_id=UUID(image_id),
            ordinal=value["ordinal"],  # type: ignore[arg-type]
            state=value["state"],  # type: ignore[arg-type]
            sha256=value["sha256"],  # type: ignore[arg-type]
            mime_type=value["mime_type"],  # type: ignore[arg-type]
            size_bytes=value["size_bytes"],  # type: ignore[arg-type]
            width=value["width"],  # type: ignore[arg-type]
            height=value["height"],  # type: ignore[arg-type]
            fetch_url=fetch_url,
            url_expires_at=url_expires_at,
        )
    except (ValueError, TypeError):
        return None


def _try(function: Any, *arguments: Any) -> Any:
    """把“取第一个参数并校验”的形态收敛成一处，失败一律返回 None。"""
    try:
        return function(*arguments)
    except (ValueError, TypeError):
        return None


# ---------------------------------------------------------------------------
# 安全加载薄适配：正式 VisionImageLoader + 固定安全分类
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class VisionLoaderDownloader:
    """把受控访问事实还原为正式加载器要求的描述符并取回已校验字节。"""

    loader: VisionImageLoader = field(repr=False)

    async def fetch(
        self, *, reference: TrustedImageReference, grant: ImageAccessGrant
    ) -> LoadedVisionImage:
        if type(reference) is not TrustedImageReference:
            raise ValueError("reference 必须是 TrustedImageReference")
        if type(grant) is not ImageAccessGrant or grant.fetch_url is None:
            raise ImageObservationDownloadFailed()
        descriptor: AgentRuntimeImage | None = None
        try:
            descriptor = AgentRuntimeImage(
                id=str(reference.image_id),
                ordinal=reference.ordinal,
                mime_type=reference.mime_type,
                size_bytes=reference.size_bytes,
                width=reference.width,
                height=reference.height,
                sha256=reference.sha256,
                fetch_url=grant.fetch_url,
                expires_at=grant.url_expires_at,
            )
        except asyncio.CancelledError:
            raise
        except Exception:
            descriptor = None
        if descriptor is None:
            # 描述符不合法（含地址形状、到期时间与元数据）不进入下载；在 except
            # 块之外抛出：构造异常的上下文可能携带签名地址与元数据。
            raise ImageObservationDownloadFailed() from None
        loaded: tuple[LoadedVisionImage, ...] = ()
        failure: ImageObservationError | None = None
        try:
            loaded = await self.loader.load((descriptor,))
        except asyncio.CancelledError:
            raise
        except VisionImageSourceNotAllowedError:
            failure = ImageObservationOriginNotAllowed()
        except VisionImageDownloadTimeoutError:
            failure = ImageObservationDownloadTimeout()
        except (
            VisionImageDownloadUnavailableError,
            VisionImageIntegrityError,
            VisionImageLoadError,
        ):
            failure = ImageObservationDownloadFailed()
        except Exception:
            # 未知异常同样保守为确定性失败；不推定可重试。
            failure = ImageObservationDownloadFailed()
        if failure is not None:
            # 在 except 块之外抛出：加载器异常可能携带签名地址、摘要与字节。
            raise failure from None
        if len(loaded) != 1:
            raise ImageObservationDownloadFailed()
        return loaded[0]


# ---------------------------------------------------------------------------
# 运行内字节缓存
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class CachedImageBytes:
    """一张已校验图片的运行内字节；内容与摘要都不进入自动 repr。"""

    image_id: UUID
    ordinal: int
    sha256: str = field(repr=False)
    mime_type: str = ""
    size_bytes: int = 0
    width: int = 0
    height: int = 0
    content: bytes = field(default=b"", repr=False)

    def __post_init__(self) -> None:
        if type(self.image_id) is not UUID:
            raise ValueError("image_id 必须是 UUID")
        if type(self.ordinal) is not int or self.ordinal < 1:
            raise ValueError("ordinal 必须是正整数")
        _require_canonical_uuid_text(str(self.image_id), "image_id 非法")
        _require_bytes_bounded(self.content, limit=MAX_CACHED_IMAGE_BYTES, message="缓存字节超出上限")

    def as_loaded_image(self) -> LoadedVisionImage:
        """还原为加载器产物形态，供消息构造复用；只重排字段，不复制内容。"""
        return LoadedVisionImage(
            id=str(self.image_id),
            ordinal=self.ordinal,
            mime_type=self.mime_type,
            width=self.width,
            height=self.height,
            content=self.content,
        )


class RunImageByteCache:
    """单个执行器（单个运行）内的图片字节缓存，最多三张、合计不超过 30 MiB。

    缓存键绑定编号、ordinal、摘要与元数据，不以签名地址为键：地址更新不影响
    命中，内容身份变化（不同摘要/尺寸）不会误命中既有字节。关闭后不再接受新
    字节（迟到结果不得重新填充），也不返回既有字节。
    """

    def __init__(self) -> None:
        self._entries: dict[tuple[Any, ...], CachedImageBytes] = {}
        self._total_bytes = 0
        self._closed = False

    @property
    def is_closed(self) -> bool:
        return self._closed

    @staticmethod
    def _key(reference: TrustedImageReference) -> tuple[Any, ...]:
        return (
            str(reference.image_id),
            reference.ordinal,
            reference.sha256,
            reference.mime_type,
            reference.size_bytes,
            reference.width,
            reference.height,
        )

    def get(self, reference: TrustedImageReference) -> CachedImageBytes | None:
        if self._closed:
            return None
        return self._entries.get(self._key(reference))

    def has_all(self, references: tuple[TrustedImageReference, ...]) -> bool:
        """全部所选图片都已缓存才为真；决定本次尝试是否还需要新签名。"""
        if self._closed:
            return False
        return all(self._key(reference) in self._entries for reference in references)

    def put(
        self, reference: TrustedImageReference, loaded: LoadedVisionImage
    ) -> bool:
        """登记一张已校验字节；任何不满足键或容量条件的情况都返回 False。"""
        if self._closed:
            return False
        key = self._key(reference)
        if key in self._entries:
            return True
        if len(self._entries) >= MAX_CACHED_IMAGES:
            return False
        content = loaded.content
        if (
            type(content) is not bytes
            or not content
            or len(content) > MAX_CACHED_IMAGE_BYTES
            or self._total_bytes + len(content) > MAX_CACHED_IMAGE_BYTES
        ):
            return False
        if (
            loaded.id != str(reference.image_id)
            or loaded.ordinal != reference.ordinal
            or loaded.mime_type != reference.mime_type
            or loaded.width != reference.width
            or loaded.height != reference.height
        ):
            # 只登记与目录事实逐项一致的已校验内容；不一致不得进入缓存。
            # 字节长度不在此复核：正式加载器已按目录摘要与元数据完整校验内容，
            # 缓存键本身也绑定摘要与全部元数据；这里重复按长度把关只会把加载器
            # 的验证责任复制成两处，并让薄适配层被迫重放同一口径。
            return False
        self._entries[key] = CachedImageBytes(
            image_id=reference.image_id,
            ordinal=reference.ordinal,
            sha256=reference.sha256,
            mime_type=reference.mime_type,
            size_bytes=len(content),
            width=reference.width,
            height=reference.height,
            content=content,
        )
        self._total_bytes += len(content)
        return True

    def discard(self, image_ids: tuple[UUID, ...]) -> None:
        """丢弃指定编号的字节引用：状态拒绝后不得再复用相关字节。"""
        if type(image_ids) is not tuple:
            raise ValueError("image_ids 必须是元组")
        wanted = {str(item) for item in image_ids}
        for key in [key for key in self._entries if key[0] in wanted]:
            entry = self._entries.pop(key)
            self._total_bytes -= len(entry.content)

    def close(self) -> None:
        """幂等清空本运行的全部字节引用；不触碰任何外部共享资源。"""
        self._closed = True
        self._entries.clear()
        self._total_bytes = 0


# ---------------------------------------------------------------------------
# 图像 token 估算与视觉依赖预检
# ---------------------------------------------------------------------------


class ConservativeImageTokenEstimator:
    """图像输入的保守粗估：512×512 分块、每块 1024、每图固定 64。

    这是本层声明的**粗估策略**，不是任何供应商的通用上界：它按可读的分块
    数量给出保守值，并同样适用于不声明图像输入策略的模型（此时按分块上限
    估算）。像素总量上限由协议保证（4000×4000 = 16,000,000 像素即最大值）。
    """

    _TILE_PIXELS = 512
    _TOKENS_PER_TILE = 1024
    _FIXED_OVERHEAD = 64

    def estimate_image_tokens(self, *, width: int, height: int) -> int:
        for name, value in (("width", width), ("height", height)):
            if type(value) is not int or not (
                1 <= value <= MAX_RUNTIME_IMAGE_DIMENSION
            ):
                raise ValueError(f"{name} 超出可估算范围")
        columns = -(-width // self._TILE_PIXELS)
        rows = -(-height // self._TILE_PIXELS)
        return columns * rows * self._TOKENS_PER_TILE + self._FIXED_OVERHEAD


def estimate_observation_tokens(
    *,
    prompt_text: str,
    references: tuple[TrustedImageReference, ...],
    estimator: object,
) -> int | None:
    """估算一次观察请求的输入 token；任何不合理返回值都返回 None（不准入）。"""
    if type(prompt_text) is not str or type(references) is not tuple:
        return None
    text_tokens = estimate_text_tokens(prompt_text)
    if type(text_tokens) is not int or text_tokens <= 0:
        return None
    total = text_tokens
    for reference in references:
        if type(reference) is not TrustedImageReference:
            return None
        method = getattr(estimator, "estimate_image_tokens", None)
        if not callable(method):
            return None
        try:
            value = method(width=reference.width, height=reference.height)
        except Exception:
            return None
        if type(value) is not int or value <= 0:
            return None
        total += value
    return total


@dataclass(frozen=True)
class VisionObservationCapability:
    """视觉依赖声明的单次调用能力；不满足即不准入。"""

    max_output_tokens: int
    single_request_guaranteed: bool
    output_limit_enforced: bool


def vision_dependency_precheck(dependency: object) -> str | None:
    """纯预检：依赖必须声明“单次请求、有输出上限、上限非零”的能力。"""
    if dependency is None:
        return "tool_dependency_unavailable"
    capability = getattr(dependency, "capability", None)
    if type(capability) is not VisionObservationCapability:
        return "tool_dependency_unavailable"
    if not callable(getattr(dependency, "complete_observation", None)):
        return "tool_dependency_unavailable"
    if type(capability.max_output_tokens) is not int or capability.max_output_tokens <= 0:
        return "tool_dependency_unavailable"
    if capability.single_request_guaranteed is not True:
        return "tool_dependency_unavailable"
    if capability.output_limit_enforced is not True:
        return "tool_dependency_unavailable"
    return None


# ---------------------------------------------------------------------------
# 单次视觉门面：绑定目标、模型开始边界与恰一次结算
# ---------------------------------------------------------------------------


class MeasuredVisionObservation:
    """绑定一次尝试的目标与计量上下文的单次视觉门面。

    公开方法只应被受控依赖调用一次；重复调用或换目标会在任何转发发生之前
    拒绝，并标记契约违约。该标记由执行器在登记前核对，即使依赖吞掉异常也
    不登记成功。模型分量在**紧邻真实请求之前**确认，此后无论成功、失败、
    超时还是取消都恰一次结算。
    """

    def __init__(
        self,
        *,
        dependency: Any,
        meter: ModelAttemptMeter,
        check_run_state: Any,
        seconds_remaining: Any,
        bound_fingerprint: str,
    ) -> None:
        self._dependency = dependency
        self._meter = meter
        self._check_run_state = check_run_state
        self._seconds_remaining = seconds_remaining
        self._bound_fingerprint = bound_fingerprint
        self._used = False

    @property
    def used(self) -> bool:
        """是否已经发生过一次（可能被拒绝的）调用尝试。"""
        return self._used

    async def complete_observation(
        self, *, messages: list[dict[str, Any]], request_fingerprint: str
    ) -> str:
        if (
            self._used
            or type(request_fingerprint) is not str
            or request_fingerprint != self._bound_fingerprint
        ):
            self._meter.contract_violation = True
            raise VisionObservationContractViolation()
        self._used = True
        self._check_run_state()  # 纯预检：关闭/截止
        timeout = self._seconds_remaining()  # 纯预检：合法剩余时间
        self._meter.begin_model_boundary()  # 模型开始边界（失败则未开始）
        raw: Any = None
        deadline_failure: RunBudgetError | None = None
        attempt_outcome = "failed"
        try:
            async with asyncio.timeout(timeout) as limit:
                raw = await self._dependency.complete_observation(messages=messages)
                attempt_outcome = "completed"
        except asyncio.CancelledError:
            attempt_outcome = "cancelled"
            raise
        except asyncio.TimeoutError:
            attempt_outcome = "timeout"
            if not limit.expired():
                # 依赖自身提前抛出的超时：原样上抛，由执行器保守分类。
                raise
            # 本层等待计时器到期：按运行期限结束，不作为临时故障重试。
            deadline_failure = RunBudgetError(
                "已到达运行截止时间", code="deadline_reached"
            )
        finally:
            # 已开始请求恰结算一次；未开始（确认失败）时本调用为空操作。
            self._meter.settle_once(outcome=attempt_outcome)
        if deadline_failure is not None:
            # 在 except 块之外抛出：截止错误不把依赖侧异常挂进 __context__ 链。
            raise deadline_failure from None
        self._check_run_state()
        if type(raw) is not str:
            self._meter.contract_violation = True
            raise VisionObservationContractViolation()
        return raw


# ---------------------------------------------------------------------------
# 专用观察提示词与模型消息
# ---------------------------------------------------------------------------

_SYSTEM_PROMPT_LINES = (
    "你是图片细节观察助手，只回答与观察目标直接相关的可见细节。",
    f"提示词版本：{OBSERVATION_PROMPT_VERSION}。",
    "不要重新完整读题，不要给出完整题解，不要做标记、裁切或图片编辑。",
    "严格输出一个 JSON 对象："
    '{"images":[{"image_id":"观察请求给出的编号",'
    '"explicit_marks":[],"inferences":[],"uncertainties":[]}]}。',
    "images 必须按给出的顺序包含全部所选图片，每张恰好一次，不增不减、不重排。",
    "explicit_marks：图中直接可见的标记（点名、数值、单位、位置）。",
    "inferences：你的推断以及依据（例如“依据等距刻度”）。",
    "uncertainties：看不清、被遮挡或无法确认之处；可以只给不确定观察。",
    "看起来垂直、等长或平行不等于图上确有对应标记，不要用外观替代题设。",
    f"每组最多 {MAX_OBSERVATION_ITEMS_PER_GROUP} 条，"
    f"每条最多 {MAX_OBSERVATION_ITEM_CHARACTERS} 字符；不确定就写进 uncertainties。",
)


def build_observation_system_prompt() -> str:
    """专用观察提示词：只做定向细节观察，沿用初读的三态与澄清边界不动。"""
    return "\n".join(_SYSTEM_PROMPT_LINES)


def build_observation_user_text(
    *, target: str, labels: tuple[tuple[str, int], ...]
) -> str:
    """用户文本：观察目标 + 所选图片的编号与原序号（顺序即选择顺序）。"""
    lines = ["观察目标：", target, "", "所选图片（按此顺序逐张回答）："]
    for image_id, ordinal in labels:
        lines.append(f"- 编号 {image_id}（原序号 {ordinal}）")
    return "\n".join(lines)


def build_observation_prompt_text(
    *, target: str, labels: tuple[tuple[str, int], ...]
) -> str:
    """估算与消息构造共用的提示词文本口径：系统提示 + 用户文本。"""
    return (
        build_observation_system_prompt()
        + "\n"
        + build_observation_user_text(target=target, labels=labels)
    )


def build_observation_messages(
    *, target: str, images: tuple[LoadedVisionImage, ...]
) -> list[dict[str, Any]]:
    """构造一次真实视觉请求的消息；原图只以 data URL 出现在这里。"""
    labels = tuple((image.id, image.ordinal) for image in images)
    content: list[dict[str, Any]] = [
        {"type": "text", "text": build_observation_user_text(target=target, labels=labels)}
    ]
    for image in images:
        encoded = base64.b64encode(image.content).decode("ascii")
        content.append(
            {
                "type": "image_url",
                "image_url": {"url": f"data:{image.mime_type};base64,{encoded}"},
            }
        )
    return [
        {"role": "system", "content": build_observation_system_prompt()},
        {"role": "user", "content": content},
    ]


# ---------------------------------------------------------------------------
# 观察结果解析与证据整形
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ImageObservationItem:
    """一张图片的观察结果：三组文本，至少一组非空。"""

    image_id: UUID
    ordinal: int
    explicit_marks: tuple[str, ...]
    inferences: tuple[str, ...]
    uncertainties: tuple[str, ...]

    def __post_init__(self) -> None:
        if type(self.image_id) is not UUID:
            raise ValueError("image_id 必须是 UUID")
        if type(self.ordinal) is not int or self.ordinal < 1:
            raise ValueError("ordinal 必须是正整数")
        groups = (self.explicit_marks, self.inferences, self.uncertainties)
        for group in groups:
            if type(group) is not tuple:
                raise ValueError("观察分组必须是元组")
            for item in group:
                if type(item) is not str or not item.strip():
                    raise ValueError("观察条目必须是非空字符串")
        if not any(groups):
            raise ValueError("三组观察不能同时为空")


@dataclass(frozen=True)
class ImageObservationResult:
    """一次观察的全部结果；每张所选图片恰好一条、编号唯一。"""

    items: tuple[ImageObservationItem, ...]

    def __post_init__(self) -> None:
        if type(self.items) is not tuple or not self.items:
            raise ValueError("观察结果不能为空")
        if len(self.items) > MAX_RUNTIME_IMAGES:
            raise ValueError("观察结果超过图片数量上限")
        seen: set[UUID] = set()
        for item in self.items:
            if type(item) is not ImageObservationItem:
                raise ValueError("观察结果只能包含 ImageObservationItem")
            if item.image_id in seen:
                raise ValueError("观察结果不能包含重复图片")
            seen.add(item.image_id)


def parse_image_observation_output(
    text: str, *, selected: tuple[TrustedImageReference, ...]
) -> ImageObservationResult:
    """严格解析模型输出：缺图、重复、错图、乱序、未知字段与超限一律拒绝。"""
    if type(text) is not str or len(text) > MAX_OBSERVATION_OUTPUT_CHARACTERS:
        raise ImageObservationResultInvalid()
    payload: Any = None
    decode_failed = False
    try:
        payload = json.loads(text)
    except Exception:
        decode_failed = True
    if decode_failed:
        # 在 except 块之外抛出：JSONDecodeError 携带模型原始输出，不进错误链。
        raise ImageObservationResultInvalid() from None
    if type(payload) is not dict or set(payload) != {"images"}:
        raise ImageObservationResultInvalid()
    raw_items = payload["images"]
    if type(raw_items) is not list or len(raw_items) != len(selected):
        raise ImageObservationResultInvalid()
    items: list[ImageObservationItem] = []
    for raw_item, reference in zip(raw_items, selected):
        item = _parse_observation_item(raw_item, reference)
        if item is None:
            raise ImageObservationResultInvalid()
        items.append(item)
    return ImageObservationResult(items=tuple(items))


def _parse_observation_item(
    value: object, reference: TrustedImageReference
) -> ImageObservationItem | None:
    if type(value) is not dict:
        return None
    if set(value) != {"image_id", *_OBSERVATION_ITEM_FIELDS}:
        return None
    if value["image_id"] != str(reference.image_id):
        # 编号、顺序与所选不一致：整份输出按不合法处理，不悄悄丢弃失败图。
        return None
    groups: list[tuple[str, ...]] = []
    for name in _OBSERVATION_ITEM_FIELDS:
        raw_group = value[name]
        if type(raw_group) is not list or len(raw_group) > MAX_OBSERVATION_ITEMS_PER_GROUP:
            return None
        cleaned: list[str] = []
        for entry in raw_group:
            if type(entry) is not str or not entry.strip():
                return None
            if len(entry) > MAX_OBSERVATION_ITEM_CHARACTERS:
                return None
            cleaned.append(entry)
        groups.append(tuple(cleaned))
    if not any(groups):
        return None
    return ImageObservationItem(
        image_id=reference.image_id,
        ordinal=reference.ordinal,
        explicit_marks=groups[0],
        inferences=groups[1],
        uncertainties=groups[2],
    )


_OBSERVATION_ITEM_FIELDS = OBSERVATION_GROUP_FIELDS


def prepare_image_observation(
    result: ImageObservationResult,
    *,
    target: str,
    selected: tuple[TrustedImageReference, ...],
    evidence_id: str,
) -> PreparedToolResult:
    """整形为追加证据：载荷只含文本与编号，摘录按完整语义项装入 4000 字符。"""
    by_id = {reference.image_id: reference for reference in selected}
    header = f"图片细节观察：{len(result.items)} 张（目标：{target}）。"
    lines: list[str] = []
    for item in result.items:
        for name, group in zip(_OBSERVATION_ITEM_FIELDS, (
            item.explicit_marks,
            item.inferences,
            item.uncertainties,
        )):
            for entry in group:
                lines.append(f"图{item.ordinal} {name}：{entry}")
    plan = build_tool_excerpt(header=header, items=lines, evidence_id=evidence_id)
    payload = {
        "tool": "observe_image",
        "target": target,
        "images": [
            {
                "image_id": str(item.image_id),
                "ordinal": item.ordinal,
                "mime_type": by_id[item.image_id].mime_type,
                "explicit_marks": list(item.explicit_marks),
                "inferences": list(item.inferences),
                "uncertainties": list(item.uncertainties),
            }
            for item in result.items
        ],
    }
    sources = tuple(
        ToolSource(
            kind="image",
            identifier=str(item.image_id),
            source_type="runtime_image",
            version=None,  # 本版未定义内容版本；Version 主要服务生命周期与乐观锁。
        )
        for item in result.items
    )
    return PreparedToolResult(
        tool_name="observe_image",
        evidence_id=evidence_id,
        status="ok",
        code=None,
        payload=payload,
        sources=sources,
        excerpt=plan.excerpt,
        excerpt_complete=plan.excerpt_complete,
        omitted_items=plan.omitted_items,
    )
