"""
Python Agent Runtime 独立 FastAPI 应用工厂。

该应用不挂载旧用户、记忆、任务和 AI 路由，
也不初始化旧 MySQL、Redis 或 JWT 模块。
"""

import asyncio
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from typing import Any

from fastapi import (
    Depends,
    FastAPI,
    HTTPException,
    status,
)
from fastapi.responses import JSONResponse, StreamingResponse

from contracts.agent_runtime import (
    AGENT_RUNTIME_CONTRACT_VERSION,
    AgentRuntimeRequest,
)
from contracts.context_summary import (
    ContextSummaryCandidate,
    ContextSummaryCandidateRequest,
)  # 定义 Go 提交的固定来源范围与 Python 返回的摘要候选。
from contracts.memory import (
    MemoryDetailRequest,
    MemoryDetailResponse,
    MemoryEmbeddingRequest,
    MemoryEmbeddingResponse,
    MemorySearchRequest,
    MemorySearchResponse,
)  # 定义 Go 与 Python Runtime 间的只读记忆契约。
from contracts.learning_event import (  # 校验 Go 提供的来源并返回受限候选字段。
    LearningEventExtractionRequest,
    LearningEventExtractionResponse,
)
from core.logger import logger
from core.runtime_config import (
    AgentRuntimeSettings,
)
from core.runtime_security import (
    InternalCredentialVerifier,
)
from services.runtime_stream_service import (
    RuntimeStreamService,
)
from services.runtime_dependencies import RuntimeHealthSnapshot
from services.runtime_executor import RuntimeWorkflowExecutor
from services.context_summary_service import (
    ContextSummaryGenerationError,
    ContextSummaryService,
)  # 生成并验证摘要候选，不直接写入业务数据。
from services.memory_detail_service import (
    MemoryDetailError,
    MemoryDetailNotFound,
    MemoryDetailService,
)  # 根据认证用户和记忆 ID 读取原始来源片段。
from services.memory_embedding_service import (
    MemoryEmbeddingError,
    MemoryEmbeddingService,
)  # 返回内部 Go 持久化使用的有限维向量。
from services.memory_search_service import (
    MemorySearchError,
    MemorySearchService,
)  # 只读检索学习事件及历史分段摘要。
from services.learning_event_extractor import (  # 生成可恢复持久化的学习事件候选。
    LearningEventExtractionError,
    LearningEventExtractor,
)


def _encode_runtime_health_payload(snapshot: RuntimeHealthSnapshot) -> JSONResponse:
    """Encode the exact public health envelope consumed by the Go runtime client."""
    payload = {
        **snapshot.as_dict(),
        "service": "starway-agent-runtime",
        "contract_version": AGENT_RUNTIME_CONTRACT_VERSION,
    }
    core_dependencies_available = (
        snapshot.database == "available"
        and snapshot.model == "available"
        and snapshot.workflow == "available"
    )
    return JSONResponse(
        status_code=(
            status.HTTP_200_OK
            if core_dependencies_available
            else status.HTTP_503_SERVICE_UNAVAILABLE
        ),
        content=payload,
    )


def create_runtime_app(
    settings: AgentRuntimeSettings,
    stream_service: (
        RuntimeStreamService | None
    ) = None,
    *,
    runtime_executor: RuntimeWorkflowExecutor | None = None,
    runtime_lifecycle: Any | None = None,
    runtime_dependency_factory: Any | None = None,
    context_summary_service: ContextSummaryService | None = None,
    memory_embedding_service: MemoryEmbeddingService | None = None,
    memory_search_service: MemorySearchService | None = None,
    memory_detail_service: MemoryDetailService | None = None,
    learning_event_extractor: LearningEventExtractor | None = None,
) -> FastAPI:
    """
    根据显式配置创建独立 Runtime 应用。
    """
    if stream_service is None and runtime_executor is not None:
        stream_service = RuntimeStreamService(runtime_executor)

    default_health = RuntimeHealthSnapshot(
        database="unavailable",
        model="unavailable",
        workflow="unavailable",
        rag="unavailable",
    )

    @asynccontextmanager
    async def lifespan(_: FastAPI) -> AsyncIterator[None]:
        """按需创建摘要能力，并释放 Runtime 拥有的外部资源。"""
        lifecycle = runtime_lifecycle
        summary_service = context_summary_service
        owns_summary_service = False
        try:
            if summary_service is None and settings.model_api_key is not None:
                try:
                    summary_service = (
                        ContextSummaryService.from_runtime_settings(settings)
                    )
                    owns_summary_service = True
                except Exception as exc:
                    # 只记类型名：异常原文可能夹带模型配置或内部地址。
                    logger.error(
                        "摘要模型初始化失败，摘要任务暂不可用"
                        f"（错误类型={type(exc).__name__}）"
                    )
            app.state.context_summary_service = summary_service
            app.state.memory_embedding_service = memory_embedding_service
            app.state.memory_search_service = memory_search_service
            app.state.memory_detail_service = memory_detail_service
            app.state.learning_event_extractor = learning_event_extractor
            if lifecycle is not None:
                app.state.memory_embedding_service = getattr(
                    lifecycle,
                    "memory_embedding_service",
                    None,
                ) or memory_embedding_service
                app.state.memory_search_service = getattr(
                    lifecycle,
                    "memory_search_service",
                    None,
                ) or memory_search_service
                app.state.memory_detail_service = getattr(
                    lifecycle,
                    "memory_detail_service",
                    None,
                ) or memory_detail_service
                app.state.learning_event_extractor = getattr(
                    lifecycle,
                    "learning_event_extractor",
                    None,
                ) or learning_event_extractor
            if runtime_dependency_factory is not None:
                try:
                    lifecycle = await runtime_dependency_factory()
                    app.state.runtime_stream_service = (
                        lifecycle.stream_service
                    )
                    app.state.runtime_health_provider = lifecycle
                    app.state.memory_embedding_service = getattr(
                        lifecycle,
                        "memory_embedding_service",
                        None,
                    ) or memory_embedding_service
                    app.state.memory_search_service = getattr(
                        lifecycle,
                        "memory_search_service",
                        None,
                    ) or memory_search_service
                    app.state.memory_detail_service = getattr(
                        lifecycle,
                        "memory_detail_service",
                        None,
                    ) or memory_detail_service
                    app.state.learning_event_extractor = getattr(
                        lifecycle,
                        "learning_event_extractor",
                        None,
                    ) or learning_event_extractor
                except Exception as exc:
                    # 只记类型名：异常原文可能夹带内部地址或配置值。
                    logger.error(
                        "Runtime 依赖初始化失败，进入降级状态"
                        f"（错误类型={type(exc).__name__}）"
                    )
                    app.state.runtime_stream_service = None
                    app.state.runtime_health_provider = None
                    app.state.learning_event_extractor = None
            yield
        finally:
            summary_close_failed = False
            try:
                if owns_summary_service and summary_service is not None:
                    try:
                        await summary_service.close()
                    except asyncio.CancelledError:
                        raise
                    except Exception as exc:
                        summary_close_failed = True
                        logger.error(
                            "Runtime shutdown incomplete: shared resource close failed"
                            f" (resource=summary, error_type={type(exc).__name__})"
                        )
            finally:
                if lifecycle is not None:
                    try:
                        report = await lifecycle.close()
                    except asyncio.CancelledError:
                        raise
                    except Exception as exc:
                        logger.error(
                            "Runtime shutdown incomplete: lifecycle close failed"
                            f" (error_type={type(exc).__name__})"
                        )
                    else:
                        if getattr(report, "complete", True) is not True:
                            logger.error(
                                "Runtime shutdown incomplete: shared resources remain open"
                            )
                elif summary_close_failed:
                    logger.error(
                        "Runtime shutdown incomplete: owned summary resource remains open"
                    )

    app = FastAPI(
        title="Starway Agent Runtime",
        description=(
            "供 Starway Go 后端调用的内部 "
            "Agent Runtime"
        ),
        version=AGENT_RUNTIME_CONTRACT_VERSION,
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
        lifespan=lifespan,
    )

    verify_internal_credential = (
        InternalCredentialVerifier(settings)
    )

    app.state.runtime_stream_service = stream_service
    app.state.runtime_health_provider = runtime_lifecycle
    app.state.runtime_default_health = default_health
    app.state.context_summary_service = context_summary_service
    app.state.memory_embedding_service = memory_embedding_service
    app.state.memory_search_service = memory_search_service
    app.state.memory_detail_service = memory_detail_service
    app.state.learning_event_extractor = learning_event_extractor

    @app.get(
        "/internal/v1/health",
        dependencies=[Depends(verify_internal_credential)],
    )
    async def runtime_health() -> JSONResponse:
        """
        返回进程、数据库、模型和可选 RAG 的健康状态。
        """
        provider = app.state.runtime_health_provider
        snapshot = app.state.runtime_default_health
        if provider is not None and hasattr(provider, "snapshot"):
            snapshot = await provider.snapshot()
        return _encode_runtime_health_payload(snapshot)

    @app.post(
        "/internal/v1/agent-runs/stream",
        dependencies=[
            Depends(
                verify_internal_credential
            ),
        ],
    )
    async def stream_agent_run(
        runtime_request: AgentRuntimeRequest,
    ):
        """
        执行一次受内部鉴权保护的 Agent 流式运行。

        尚未注入正式流式服务时继续返回 501，
        防止 Runtime 在真实工作流未接入时伪装成可用。
        """
        active_stream_service = app.state.runtime_stream_service
        if active_stream_service is None:
            raise HTTPException(
                status_code=(
                    status.HTTP_501_NOT_IMPLEMENTED
                ),
                detail={
                    "code": (
                        "agent_runtime_not_ready"
                    ),
                    "message": (
                        "Agent 工作流尚未接入"
                    ),
                },
            )

        return StreamingResponse(
            active_stream_service.stream(
                runtime_request
            ),
            media_type=(
                "application/x-ndjson"
            ),
            headers={
                "Cache-Control": "no-cache",
                "X-Accel-Buffering": "no",
            },
        )

    @app.post(
        "/internal/v1/context-summaries/candidate",
        response_model=ContextSummaryCandidate,
        dependencies=[Depends(verify_internal_credential)],
    )
    async def generate_context_summary_candidate(
        request: ContextSummaryCandidateRequest,
    ) -> ContextSummaryCandidate:
        """根据 Go 提供的固定边界生成摘要候选，不写业务数据库。"""
        active_summary_service = app.state.context_summary_service
        if active_summary_service is None:
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "context_summary_unavailable",
                    "message": "摘要服务暂不可用",
                },
            )
        try:
            return await active_summary_service.generate(request)
        except ContextSummaryGenerationError:
            logger.warning("摘要候选生成失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "context_summary_generation_failed",
                    "message": "摘要暂时无法生成",
                },
            ) from None
        except Exception:
            logger.error("摘要候选请求处理失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "context_summary_generation_failed",
                    "message": "摘要暂时无法生成",
                },
            ) from None

    @app.post(
        "/internal/v1/learning-events/extract",
        response_model=LearningEventExtractionResponse,
        dependencies=[Depends(verify_internal_credential)],
    )
    async def extract_learning_event_candidates(
        request: LearningEventExtractionRequest,
    ) -> LearningEventExtractionResponse:
        """为 Go 返回候选和原样来源边界，不写业务数据库。"""
        extractor = app.state.learning_event_extractor
        if extractor is None:
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "learning_event_extraction_unavailable",
                    "message": "学习事件提取暂不可用",
                },
            )
        try:
            return await extractor.extract(request)
        except LearningEventExtractionError:
            logger.warning("学习事件候选提取失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "learning_event_extraction_failed",
                    "message": "学习事件候选暂时无法生成",
                },
            ) from None
        except Exception:
            logger.error("学习事件候选请求处理失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "learning_event_extraction_failed",
                    "message": "学习事件候选暂时无法生成",
                },
            ) from None

    @app.post(
        "/internal/v1/memory/embeddings",
        response_model=MemoryEmbeddingResponse,
        dependencies=[Depends(verify_internal_credential)],
    )
    async def generate_memory_document_embeddings(
        request: MemoryEmbeddingRequest,
    ) -> MemoryEmbeddingResponse:
        """为 Go 提供文档向量候选，不写入数据库或返回模型上下文。"""
        embedding_service = app.state.memory_embedding_service
        if embedding_service is None:
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_embedding_unavailable",
                    "message": "记忆向量服务暂不可用",
                },
            )
        try:
            results = await embedding_service.embed_documents(request.texts)
            return MemoryEmbeddingResponse(
                model=results[0].model,
                version=results[0].version,
                dimensions=results[0].dimensions,
                vectors=tuple(result.vector for result in results),
            )
        except MemoryEmbeddingError:
            logger.warning("记忆文档向量生成失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_embedding_unavailable",
                    "message": "记忆向量暂时无法生成",
                },
            ) from None
        except Exception:
            logger.error("记忆文档向量请求处理失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_embedding_unavailable",
                    "message": "记忆向量暂时无法生成",
                },
            ) from None

    @app.post(
        "/internal/v1/memory/search",
        response_model=MemorySearchResponse,
        dependencies=[Depends(verify_internal_credential)],
    )
    async def search_memory(
        request: MemorySearchRequest,
    ) -> MemorySearchResponse:
        """按 Go 提供的用户与来源边界检索精简记忆候选。"""
        search_service = app.state.memory_search_service
        if search_service is None:
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_search_unavailable",
                    "message": "记忆搜索暂不可用",
                },
            )
        try:
            return await search_service.search(request)
        except MemorySearchError:
            logger.warning("记忆搜索失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_search_unavailable",
                    "message": "记忆搜索暂不可用",
                },
            ) from None
        except Exception:
            logger.error("记忆搜索请求处理失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_search_unavailable",
                    "message": "记忆搜索暂不可用",
                },
            ) from None

    @app.post(
        "/internal/v1/memory/detail",
        response_model=MemoryDetailResponse,
        dependencies=[Depends(verify_internal_credential)],
    )
    async def get_memory_detail(
        request: MemoryDetailRequest,
    ) -> MemoryDetailResponse:
        """只根据当前用户拥有的记忆 ID 读取有限来源详情。"""
        detail_service = app.state.memory_detail_service
        if detail_service is None:
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_detail_unavailable",
                    "message": "记忆详情暂不可用",
                },
            )
        try:
            return await detail_service.get_detail(request)
        except MemoryDetailNotFound:
            raise HTTPException(
                status_code=status.HTTP_404_NOT_FOUND,
                detail={
                    "code": "memory_not_found",
                    "message": "记忆不存在",
                },
            ) from None
        except MemoryDetailError:
            logger.warning("记忆详情读取失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_detail_unavailable",
                    "message": "记忆详情暂不可用",
                },
            ) from None
        except Exception:
            logger.error("记忆详情请求处理失败")
            raise HTTPException(
                status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
                detail={
                    "code": "memory_detail_unavailable",
                    "message": "记忆详情暂不可用",
                },
            ) from None

    return app
