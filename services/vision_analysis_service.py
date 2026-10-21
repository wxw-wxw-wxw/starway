"""视觉分析服务：安全下载 + 结构化初次读图。

调用顺序（任务 9 §13.3）固定：

1. 拒绝非 main、没有图片或超过本部署配置数量/单图大小的请求，不访问网络。
2. 按 ordinal 调用安全下载器；一张失败则整体失败。
3. 全部校验通过后，在内存里生成 Base64 data URL 并构造有序消息。
4. 用配置模型、temperature=0、JSON object 输出发起首次调用。
5. "首次 + 可选修复"共享一个 vision_model_timeout_seconds 硬总超时。
6. 首次输出不合法时记录一个安全原因代码。
7. 用原图片和安全原因代码发起唯一一次修复调用，不携带首次原始输出。
8. 修复响应按同一套严格规则校验。
9. 修复成功返回 repaired=True，首次成功为 False。
10. 修复仍失败返回 VisionOutputInvalidError，总调用次数恰好 2。
11. SDK 网络失败或总超时是技术失败，不启动格式修复调用。

严格校验只走任务 8 的公开入口，服务不手写第二套三状态判定。
"""

from __future__ import annotations

import asyncio
import base64
import json
from dataclasses import dataclass
from typing import Any

from pydantic import ValidationError

from agent.clients.llm_client import (
    VisionAnalysisError,
    VisionChatMessage,
    VisionLLMClient,
    VisionModelOutputError,
    VisionModelTimeoutError,
    VisionModelUnavailableError,
)
from agent.prompts.vision import (
    CLARIFICATION_REUPLOAD_REASON,
    CLARIFICATION_REUPLOAD_UNCERTAINTY,
    build_clarification_vision_system_prompt,
    build_clarification_vision_user_text,
    build_initial_vision_system_prompt,
    build_initial_vision_user_text,
    build_vision_repair_instruction,
)
from contracts.agent_runtime import (
    AgentRuntimeImage,
    AgentRuntimeRequest,
    AgentRuntimeVisionAnalysis,
    AgentRuntimeVisionAnalysisEvent,
    validate_agent_runtime_event_for_request,
)
from core.runtime_config import AgentRuntimeSettings
from services.vision_diagnostics import VisionDiagnostic, validation_details
from services.vision_image_loader import (
    LoadedVisionImage,
    VisionImageDownloadTimeoutError,
    VisionImageDownloadUnavailableError,
    VisionImageIntegrityError,
    VisionImageLoader,
    VisionImageSourceNotAllowedError,
)

MAX_VISION_MODEL_CALLS = 2

# 错误类只在 agent.clients.llm_client 与本源里各定义一次；这里显式重新导出，
# 让调用方只依赖服务模块就能统一捕获四类视觉错误。
__all__ = [
    "MAX_VISION_MODEL_CALLS",
    "VisionAnalysisError",
    "VisionAnalysisResult",
    "VisionAnalysisService",
    "VisionModelOutputError",
    "VisionModelTimeoutError",
    "VisionModelUnavailableError",
    "VisionOutputInvalidError",
    "VisionRequestNotEligibleError",
]


class VisionRequestNotEligibleError(VisionAnalysisError):
    """请求本身不适合读图：非主线、没有图片或超出本部署上限。"""

    message = "该请求不需要进行图片视觉分析"


class VisionOutputInvalidError(VisionAnalysisError):
    """首次与修复输出都不合法：模型调用次数恰好为两次。"""

    message = "视觉模型输出未通过协议校验"


@dataclass(frozen=True, slots=True)
class VisionAnalysisResult:
    """一次成功的初次读图结果及其来源。

    persistence_schema_version 来自配置 vision_schema_version，用于未来的
    数据库兼容性判断；analysis.schema_version 是协议内部的字符串 "1"。
    两者语义不同，不得混用。
    """

    analysis: AgentRuntimeVisionAnalysis
    model_name: str
    prompt_version: str
    persistence_schema_version: str
    repaired: bool


def _image_part(image: LoadedVisionImage) -> dict[str, Any]:
    """把校验过的图片字节拼成 data URL。

    Base64 只出现在实际模型请求里：不存入服务结果，不进入系统消息、
    助手消息、日志、错误或测试失败快照。
    """
    encoded = base64.b64encode(image.content).decode("ascii")

    return {
        "type": "image_url",
        "image_url": {
            "url": f"data:{image.mime_type};base64,{encoded}",
            "detail": "high",
        },
    }


class VisionAnalysisService:
    """初次读图服务：下载、构造消息、调用模型、严格校验。"""

    def __init__(
        self,
        *,
        settings: AgentRuntimeSettings,
        loader: VisionImageLoader,
        client: VisionLLMClient,
    ) -> None:
        self._settings = settings
        self._loader = loader
        self._client = client

    async def analyze(
        self,
        request: AgentRuntimeRequest,
        *,
        client_override: VisionLLMClient | None = None,
    ) -> VisionAnalysisResult:
        diagnostic = VisionDiagnostic(request.request_id, request.run_id)
        diagnostic.emit("started", image_count=len(request.images))
        try:
            result = await self._analyze(
                request, client_override=client_override, diagnostic=diagnostic
            )
        except asyncio.CancelledError:
            diagnostic.emit("cancelled", warning=True, reason="request_cancelled")
            raise
        except Exception as error:
            reason = "unexpected_error"
            for kind, code in (
                (VisionRequestNotEligibleError, "request_not_eligible"),
                (VisionImageSourceNotAllowedError, "image_source_not_allowed"),
                (VisionImageDownloadTimeoutError, "image_download_timeout"),
                (VisionImageDownloadUnavailableError, "image_download_unavailable"),
                (VisionImageIntegrityError, "image_integrity_invalid"),
                (VisionModelTimeoutError, "vision_model_timeout"),
                (VisionModelUnavailableError, "vision_model_unavailable"),
                (VisionOutputInvalidError, "vision_output_invalid"),
            ):
                if isinstance(error, kind):
                    reason = code
                    break
            diagnostic.emit("failed", warning=True, reason=reason)
            raise
        diagnostic.emit(
            "completed", status=result.analysis.status, repaired=result.repaired
        )
        return result

    async def _analyze(
        self,
        request: AgentRuntimeRequest,
        *,
        client_override: VisionLLMClient | None,
        diagnostic: VisionDiagnostic,
    ) -> VisionAnalysisResult:
        client = self._client if client_override is None else client_override
        if not callable(getattr(client, "complete_vision", None)):
            raise VisionModelUnavailableError
        images = self._eligible_images(request)

        # 兼容候选在下载之前生效：命中时安全下载器与视觉模型都不调用。
        # 不兼容只是返回 None，继续走正常下载、读图，不是用户错误。
        #
        # 复用结果也要过收口：澄清继续的候选来自上一次同请求的运行，
        # 状态只可能是充分或重传，但这条不变式不靠上游保证。
        reused = self.reuse_compatible_candidate(request)

        if reused is not None:
            diagnostic.stage = "reuse"
            diagnostic.emit("candidate_reused")
            return self._close_clarification_result(request, reused)

        # 澄清继续走专用路径：专用提示词、恰好一次模型调用、只允许两种
        # 结论。判断放在这里而不是调用方，保证任何入口都不会误用初次
        # 读图的"追问"分支。
        if request.clarification_context is not None:
            return await self._analyze_clarification(
                request, images, client=client, diagnostic=diagnostic
            )

        diagnostic.stage = "download"
        diagnostic.emit("download_started", image_count=len(images))
        loaded = await self._loader.load(images)
        diagnostic.emit("download_completed", image_count=len(loaded))
        messages = self._build_initial_messages(request, loaded)

        try:
            async with asyncio.timeout(
                self._settings.vision_model_timeout_seconds
            ):
                reason, analysis = await self._attempt(
                    messages, request, client=client, repaired=False,
                    stage="initial", diagnostic=diagnostic,
                )

                if reason is None:
                    return self._result(analysis, repaired=False)

                repair_messages = self._build_repair_messages(
                    request, loaded, reason
                )
                reason, analysis = await self._attempt(
                    repair_messages, request, client=client, repaired=True,
                    stage="repair", diagnostic=diagnostic,
                )

                if reason is not None:
                    raise VisionOutputInvalidError

                return self._result(analysis, repaired=True)
        except VisionAnalysisError:
            raise
        except TimeoutError:
            # 总超时是技术失败：不得再启动格式修复调用。
            raise VisionModelTimeoutError from None

    async def _analyze_clarification(
        self,
        request: AgentRuntimeRequest,
        images: tuple[AgentRuntimeImage, ...],
        *,
        client: VisionLLMClient,
        diagnostic: VisionDiagnostic,
    ) -> VisionAnalysisResult:
        """澄清继续的读图：一次下载、一次模型调用、两种结论。

        与初次读图共用同一个安全下载器和同一个模型客户端，不新建
        第二套 HTTP 客户端。这里不发起修复调用：模型输出不合法时按
        技术失败处理，而不是再问一次同一个模型——同一个提示词再问
        一遍既不会改变结论，也会让学生多等一轮超时预算。
        """
        diagnostic.stage = "download"
        diagnostic.emit("download_started", image_count=len(images))
        loaded = await self._loader.load(images)
        diagnostic.emit("download_completed", image_count=len(loaded))
        messages = self._build_clarification_messages(request, loaded)

        try:
            async with asyncio.timeout(
                self._settings.vision_model_timeout_seconds
            ):
                reason, analysis = await self._attempt(
                    messages, request, client=client, repaired=False,
                    stage="clarification", diagnostic=diagnostic,
                )

                if reason is not None:
                    raise VisionOutputInvalidError

                return self._close_clarification_result(
                    request,
                    self._result(analysis, repaired=False),
                )
        except VisionAnalysisError:
            raise
        except TimeoutError:
            raise VisionModelTimeoutError from None

    def _close_clarification_result(
        self,
        request: AgentRuntimeRequest,
        result: VisionAnalysisResult,
    ) -> VisionAnalysisResult:
        """把澄清继续里出现的"再次追问"收口成重传。

        只在澄清继续上生效：普通带图任务的候选仍可以原样返回
        needs_clarification，那是它继续走澄清流程的入口。

        收口分析是全新构造的：结论、重传原因与疑点全部来自本模块的
        固定文案，每张图的转写与观察、跨图说明、完整题目文本和澄清
        问题一律丢弃。保留模型那份"再问一次"会让同一个问题被问第二
        遍，而系统此时已经没有任何新信息可以补充。
        """
        if (
            request.clarification_context is None
            or result.analysis.status != "needs_clarification"
        ):
            return result

        return VisionAnalysisResult(
            analysis=self._clarification_reupload_analysis(
                request.images
            ),
            model_name=self._settings.vision_model,
            prompt_version=self._settings.vision_prompt_version,
            persistence_schema_version=(
                self._settings.vision_schema_version
            ),
            repaired=False,
        )

    @staticmethod
    def _clarification_reupload_analysis(
        images: tuple[AgentRuntimeImage, ...],
    ) -> AgentRuntimeVisionAnalysis:
        """按当前有序图片全新构造一份重传分析。

        图片编号与 ordinal 来自当前请求，其余内容为空或固定文案：
        这样"原转录、原观察、原跨图笔记不残留"由构造方式保证，
        而不是靠逐字段清理。
        """
        payload = {
            "schema_version": "1",
            "status": "needs_reupload",
            "images": [
                {
                    "id": image.id,
                    "ordinal": image.ordinal,
                    "transcribed_text": "",
                    "observations": [],
                    "quality_issues": [],
                }
                for image in images
            ],
            "cross_image_notes": [],
            "uncertainties": [
                {
                    "description": CLARIFICATION_REUPLOAD_UNCERTAINTY,
                    "image_ids": [image.id for image in images],
                }
            ],
            "reupload_reason": CLARIFICATION_REUPLOAD_REASON,
        }

        try:
            return AgentRuntimeVisionAnalysis.model_validate(payload)
        except ValidationError as exc:
            # 固定文案越限或图片集合非法属于部署错误：公开文本固定，
            # 原始异常只留在服务端异常链里。
            raise VisionOutputInvalidError from exc

    def reuse_compatible_candidate(
        self,
        request: AgentRuntimeRequest,
    ) -> VisionAnalysisResult | None:
        """无网络的兼容复用判断，返回可直接使用的视觉结果。

        只有三个版本字段与当前配置逐字一致时才复用：任一不同都
        返回 None，由调用方正常下载、读图。不兼容不是用户错误，
        这里既不抛异常也不记录原因代码。

        `repaired` 是来源事实：不参与兼容判定，但必须原样保留，
        否则复用会把"这份分析修复过一次"抹成"一次成功"。
        """
        candidate = request.reusable_vision_analysis

        if candidate is None:
            return None

        if (
            candidate.model_name != self._settings.vision_model
            or candidate.prompt_version
            != self._settings.vision_prompt_version
            or candidate.persistence_schema_version
            != self._settings.vision_schema_version
        ):
            return None

        return VisionAnalysisResult(
            analysis=candidate.analysis,
            model_name=self._settings.vision_model,
            prompt_version=self._settings.vision_prompt_version,
            persistence_schema_version=(
                self._settings.vision_schema_version
            ),
            repaired=candidate.repaired,
        )

    # -- 请求门槛 -----------------------------------------------------------

    def _eligible_images(
        self,
        request: AgentRuntimeRequest,
    ) -> tuple[AgentRuntimeImage, ...]:
        """不访问网络就拒绝不适合读图的请求。"""
        if request.mode != "main":
            raise VisionRequestNotEligibleError

        images = request.images

        if not images:
            raise VisionRequestNotEligibleError

        if len(images) > self._settings.vision_max_images:
            raise VisionRequestNotEligibleError

        for image in images:
            if image.size_bytes > self._settings.vision_max_image_bytes:
                raise VisionRequestNotEligibleError

        # 协议要求 ordinal 等于数组位置，因此按请求顺序下载即为 ordinal 顺序。
        return images

    # -- 消息 ---------------------------------------------------------------

    def _build_initial_messages(
        self,
        request: AgentRuntimeRequest,
        loaded: tuple[LoadedVisionImage, ...],
    ) -> list[VisionChatMessage]:
        system_prompt = build_initial_vision_system_prompt(
            subject=request.conversation.subject,
            education_stage=request.conversation.education_stage,
            prompt_version=self._settings.vision_prompt_version,
        )
        user_text = build_initial_vision_user_text(
            question=self._question(request),
            images=loaded,
        )

        return [
            {"role": "system", "content": system_prompt},
            {
                "role": "user",
                "content": [
                    {"type": "text", "text": user_text},
                    *[_image_part(image) for image in loaded],
                ],
            },
        ]

    def _build_clarification_messages(
        self,
        request: AgentRuntimeRequest,
        loaded: tuple[LoadedVisionImage, ...],
    ) -> list[VisionChatMessage]:
        """构造澄清继续的消息：五段上下文 + 本次图片。

        上次分析以紧凑 JSON 原样嵌入（与视觉上下文同一序列化口径），
        来源字段不进入提示词：模型只需要读内容，不需要知道这份结果由
        哪个模型、哪版提示词产生。
        """
        context = request.clarification_context

        if context is None:
            # 只有确认为澄清继续才会走到这里；防御性兜底。
            raise VisionRequestNotEligibleError

        source = context.source_vision_analysis.analysis

        system_prompt = build_clarification_vision_system_prompt(
            subject=request.conversation.subject,
            education_stage=request.conversation.education_stage,
            prompt_version=self._settings.vision_prompt_version,
        )
        user_text = build_clarification_vision_user_text(
            source_question=context.source_question_content,
            compact_analysis=source.model_dump_json(
                exclude_none=True
            ),
            uncertainties=tuple(
                item.description
                for item in source.uncertainties
            ),
            clarification_question=(
                context.clarification_question
            ),
            answer=context.answer_content,
            images=loaded,
        )

        return [
            {"role": "system", "content": system_prompt},
            {
                "role": "user",
                "content": [
                    {"type": "text", "text": user_text},
                    *[_image_part(image) for image in loaded],
                ],
            },
        ]

    def _build_repair_messages(
        self,
        request: AgentRuntimeRequest,
        loaded: tuple[LoadedVisionImage, ...],
        reason: str,
    ) -> list[VisionChatMessage]:
        """修复请求只带原图片、原问题和安全原因代码。"""
        messages = self._build_initial_messages(request, loaded)
        messages.append(
            {
                "role": "user",
                "content": build_vision_repair_instruction(reason),
            }
        )

        return messages

    @staticmethod
    def _question(request: AgentRuntimeRequest) -> str:
        message = request.message

        if message is None:
            # 主线请求必须携带 message，协议层已经保证；这里只做防御。
            raise VisionRequestNotEligibleError

        return message.content

    # -- 模型调用 -----------------------------------------------------------

    async def _attempt(
        self,
        messages: list[VisionChatMessage],
        request: AgentRuntimeRequest,
        *,
        client: VisionLLMClient,
        repaired: bool,
        stage: str,
        diagnostic: VisionDiagnostic,
    ) -> tuple[str | None, AgentRuntimeVisionAnalysis | None]:
        diagnostic.stage = stage
        diagnostic.attempt += 1
        diagnostic.emit("model_call_started")
        content, reason = await self._call(messages, client=client)
        if reason is not None:
            # SDK 未给出可用文本；不知道真实 token 数，不编造计量。
            diagnostic.emit(
                "validation_failed", warning=True, reason=reason, output_bytes=0
            )
            return reason, None
        diagnostic.emit("model_response", output_bytes=len(content.encode("utf-8")))
        return self._validate(
            content, request, repaired=repaired, diagnostic=diagnostic
        )

    async def _call(
        self,
        messages: list[VisionChatMessage],
        *,
        client: VisionLLMClient | None = None,
    ) -> tuple[str, str | None]:
        """调用一次模型，把形状错误转成 empty_output 原因代码。"""
        try:
            chosen = self._client if client is None else client
            content = await chosen.complete_vision(
                messages=messages,
                model=self._settings.vision_model,
                temperature=0.0,
            )
        except VisionModelOutputError:
            return "", "empty_output"

        return content, None

    # -- 严格校验 -----------------------------------------------------------

    def _validate(
        self,
        content: str,
        request: AgentRuntimeRequest,
        *,
        repaired: bool,
        diagnostic: VisionDiagnostic,
    ) -> tuple[str | None, AgentRuntimeVisionAnalysis | None]:
        """返回 (原因代码, 分析结果)，成功时原因为 None。

        不解析 Pydantic 错误文本：先用 AgentRuntimeVisionAnalysis 区分
        "模型结构本身非法"，再用请求级入口区分"与请求图片不一致"。

        来源字段在这里一并交给同一个公开入口校验：模型名、提示词版本、
        持久化结构版本来自本部署配置，repaired 由调用方给出（首次为
        False，修复后为 True）。事件形状要求四个字段显式在场，缺省值
        兜底就等于把未知来源伪装成已知来源。

        边界说明：重复编号与 ordinal 不等于数组位置由分析模型自身的结构校验
        判定，因此归入 invalid_schema。请求侧同样要求 ordinal 等于位置，
        所以"结构合法却与请求 ordinal 不符"的输入不存在：image_mismatch 只
        覆盖数量、编号集合与顺序与请求不一致的情况。
        """
        output_bytes = len(content.encode("utf-8"))

        def reject(reason: str, **details: object) -> tuple[str, None]:
            diagnostic.emit(
                "validation_failed", warning=True, reason=reason,
                output_bytes=output_bytes, **details,
            )
            return reason, None

        if output_bytes > self._settings.vision_max_structured_output_bytes:
            return reject("output_too_large")

        try:
            decoded = json.loads(content)
        except json.JSONDecodeError as error:
            return reject(
                "invalid_json", json_line=error.lineno,
                json_column=error.colno, json_offset=error.pos,
            )
        except ValueError:
            return reject("invalid_json")

        if not isinstance(decoded, dict):
            # 只接受顶层 JSON 对象；不剥离 Markdown 代码块，不容忍尾随文本。
            return reject("invalid_json", json_shape="not_object")

        try:
            AgentRuntimeVisionAnalysis.model_validate(decoded)
        except ValidationError as error:
            return reject("invalid_schema", **validation_details(error))

        payload = {
            "type": "vision_analysis",
            "request_id": request.request_id,
            "analysis": decoded,
            "model_name": self._settings.vision_model,
            "prompt_version": self._settings.vision_prompt_version,
            "persistence_schema_version": (
                self._settings.vision_schema_version
            ),
            "repaired": repaired,
        }

        try:
            event = validate_agent_runtime_event_for_request(
                payload,
                request,
            )
        except ValidationError as error:
            return reject("image_mismatch", **validation_details(error))
        except ValueError:
            return reject("image_mismatch", mismatch="request_image_identity_or_order")

        if not isinstance(event, AgentRuntimeVisionAnalysisEvent):
            return reject("image_mismatch", mismatch="unexpected_event_type")

        diagnostic.emit("validation_passed")
        return None, event.analysis

    # -- 结果 ---------------------------------------------------------------

    def _result(
        self,
        analysis: AgentRuntimeVisionAnalysis | None,
        *,
        repaired: bool,
    ) -> VisionAnalysisResult:
        if analysis is None:
            # 只有校验成功才会走到这里；防御性兜底，绝不返回空结果。
            raise VisionOutputInvalidError

        return VisionAnalysisResult(
            analysis=analysis,
            model_name=self._settings.vision_model,
            prompt_version=self._settings.vision_prompt_version,
            persistence_schema_version=self._settings.vision_schema_version,
            repaired=repaired,
        )
