"""
Runtime 真实依赖的显式装配和生命周期管理。

模块导入阶段不建立网络连接；数据库、模型客户端和可选 RAG
只在 Runtime 应用 lifespan（生命周期）启动时按需创建。
"""

import asyncio
import os
import httpx
from collections.abc import Mapping
from dataclasses import dataclass, replace
from datetime import UTC, datetime
from typing import Any

from core.runtime_config import (
    AGENT_RUNTIME_DATABASE_URL_ENV,
    AGENT_RUNTIME_REDIS_URL_ENV,
    AgentRuntimeDatabaseSettings,
    AgentRuntimeMemorySettings,
    AgentRuntimeSettings,
)
from core.runtime_database import (
    RuntimeDatabasePool,
    create_runtime_database_pool,
)
from core.logger import logger  # 记录可选记忆依赖不可用的安全诊断。
from core.runtime_redis import (  # 提供只读 Redis 连接和可用状态。
    RuntimeRedisClient,
    create_runtime_redis_client,
)
from services.runtime_context_repository import RuntimeContextRepository
from services.review_context_repository import (  # 复用只读池装配复习上下文仓储。
    ReviewContextRepository,
)
from services.memory_detail_service import MemoryDetailService  # 提供按用户隔离的只读来源详情。
from services.memory_embedding_service import MemoryEmbeddingService  # 校验记忆向量的模型、维数和预算。
from services.memory_search_service import MemorySearchService  # 组合向量与业务过滤进行记忆检索。
from services.pin_drift_detector import PinDriftDetector  # 对 Pin 偏离做并行、失败关闭的检测。
from services.learning_event_extractor import (  # 使用 Runtime 模型客户端异步提取学习事件候选。
    LearningEventExtractor,
    OpenAILearningEventModel,
)
from agent.review.clients import (  # 复用复习专用结构化模型客户端与超时装配。
    OpenAIReviewModelClient,
    build_review_model_client,
)
from services.runtime_executor import (
    MainWorkflowDependencies,
    ReviewWorkflowDependencies,
    RuntimeWorkflowDependencies,
    SharedResourceCloseReport,
    SideWorkflowDependencies,
    build_runtime_workflow_dependencies,
)
from services.vision_image_loader import (  # 复用任务 9 的下载客户端工厂与加载器。
    VisionImageLoader,
    create_vision_http_client,
)
from services.vision_analysis_service import (  # 组合下载、模型调用与严格校验。
    VisionAnalysisService,
)
from services.runtime_stream_service import (
    FactoryCloseReport,
    RuntimeLifecycleCloseReport,
    RuntimeStreamService,
    RuntimeWorkflowExecutionError,
)


RUNTIME_DATABASE_HEALTH_QUERY = "SELECT 1"
RUNTIME_DATABASE_HEALTH_TIMEOUT_SECONDS = 2.0
RUNTIME_FACTORY_SHUTDOWN_GRACE_SECONDS = 2.0
DUAL_PATH_ASSEMBLY_VERSION = "dual-path-main-assembly-v1"


@dataclass(frozen=True)
class RuntimeHealthSnapshot:
    """Runtime 核心依赖与可选 Redis 缓存的可公开健康状态。"""

    database: str
    model: str
    workflow: str
    rag: str
    redis: str = "disabled"

    # 复习只复用已探测的只读数据库和模型配置，
    # 不为了健康检查额外调用收费模型。
    review: str = "disabled"

    # 新主线能力独立于 legacy 核心健康。checked_at 与状态、版本一起由同一
    # immutable snapshot 发布；模型或配置错误不得降级仍可用的 legacy。
    dual_path: str = "disabled"
    dual_path_assembly_version: str | None = DUAL_PATH_ASSEMBLY_VERSION
    dual_path_checked_at: datetime | None = None

    @property
    def status(self) -> str:
        """核心依赖不可用时整体降级，RAG 不影响核心可用性。"""
        if (
            self.database == "available"
            and self.model == "available"
            and self.workflow == "available"
            and self.redis in {"available", "disabled"}
            and self.review in {"available", "disabled"}
        ):
            return "ok"
        return "degraded"

    def as_dict(self) -> dict[str, Any]:
        """转换为健康接口使用的安全字典。"""
        dependencies = {
            "database": self.database,
            "model": self.model,
            "workflow": self.workflow,
            "rag": self.rag,
        }
        if self.redis != "disabled":
            dependencies["redis"] = self.redis
        if self.review != "disabled":
            dependencies["review"] = self.review
        result: dict[str, Any] = {
            "status": self.status,
            "dependencies": dependencies,
        }
        result["dual_path"] = {
            "status": self.dual_path,
            "assembly_version": self.dual_path_assembly_version,
            "checked_at": (
                None
                if self.dual_path_checked_at is None
                else self.dual_path_checked_at.astimezone(UTC).isoformat()
            ),
        }
        return result


class _UnavailableContextRepository:
    """核心依赖不可用时阻止执行并返回安全错误。"""

    def __init__(self, message: str):
        self._message = message

    async def load(self, request):
        raise RuntimeWorkflowExecutionError(
            code="runtime_dependency_unavailable",
            safe_message=self._message,
            retryable=True,
        )


class _AsyncCloseAdapter:
    """把异步 close 方法统一成生命周期资源。"""

    def __init__(self, resource: Any):
        self._resource = resource

    async def close(self) -> None:
        await self._resource.close()


class _AsyncACloseAdapter:
    """
    把只有 aclose() 的资源适配成生命周期资源。

    httpx.AsyncClient 没有同步 close()，只能异步 aclose()；
    它的 aclose() 自身带状态判断，重复调用是幂等的。
    """

    def __init__(self, resource: Any):
        self._resource = resource

    async def close(self) -> None:
        await self._resource.aclose()


class RuntimeDependencyLifecycle:
    """保存依赖、流服务和健康状态，并负责幂等关闭。"""

    def __init__(
        self,
        *,
        dependencies: RuntimeWorkflowDependencies,
        health: RuntimeHealthSnapshot,
        stream_service: RuntimeStreamService,
        database_pool: RuntimeDatabasePool | None = None,
        redis_client: RuntimeRedisClient | None = None,
        memory_embedding_service: MemoryEmbeddingService | None = None,
        memory_search_service: MemorySearchService | None = None,
        memory_detail_service: MemoryDetailService | None = None,
        review_context_repository: ReviewContextRepository | None = None,
        learning_event_extractor: LearningEventExtractor | None = None,
        database_health_timeout_seconds: float = (
            RUNTIME_DATABASE_HEALTH_TIMEOUT_SECONDS
        ),
        redis_health_timeout_seconds: float = 1.0,
    ) -> None:
        self.dependencies = dependencies
        self.health = health
        self.stream_service = stream_service
        self._database_pool = database_pool
        self._redis_client = redis_client
        self.memory_embedding_service = memory_embedding_service
        self.memory_search_service = memory_search_service
        self.memory_detail_service = memory_detail_service
        self.review_context_repository = review_context_repository
        self.learning_event_extractor = learning_event_extractor
        self._database_health_timeout_seconds = (
            database_health_timeout_seconds
        )
        self._redis_health_timeout_seconds = max(
            0.01,
            redis_health_timeout_seconds,
        )
        self._snapshot_lock = asyncio.Lock()

    async def close(self) -> RuntimeLifecycleCloseReport:
        """先收活动请求，再关闭共享资源；不在借用者仍活动时强关连接池。"""
        deadline = asyncio.get_running_loop().time() + RUNTIME_FACTORY_SHUTDOWN_GRACE_SECONDS
        factory = (
            None
            if getattr(self.dependencies, "dual_path", None) is None
            else self.dependencies.dual_path.request_factory
        )
        if factory is None:
            factory_report = FactoryCloseReport(
                complete=True,
                active_sessions=0,
                active_owned_tasks=0,
                timed_out=False,
            )
        else:
            factory_report = await factory.close(
                timeout_seconds=max(0.0, deadline - asyncio.get_running_loop().time()),
            )
        if not factory_report.complete:
            return RuntimeLifecycleCloseReport(
                complete=False,
                factory=factory_report,
                shared_resources_closed=False,
            )
        shared_report = await self.dependencies.close(
            timeout_seconds=max(0.0, deadline - asyncio.get_running_loop().time())
        )
        return RuntimeLifecycleCloseReport(
            complete=shared_report.complete,
            factory=factory_report,
            shared_resources_closed=shared_report.complete,
        )

    async def snapshot(self) -> RuntimeHealthSnapshot:
        """探测数据库和 Redis，并返回当前 Runtime 健康快照。"""
        async with self._snapshot_lock:
            database_status = self.health.database
            if self._database_pool is not None:
                try:
                    result = await asyncio.wait_for(
                        self._database_pool.fetchrow(
                            RUNTIME_DATABASE_HEALTH_QUERY
                        ),
                        timeout=self._database_health_timeout_seconds,
                    )
                    if result is None:
                        raise RuntimeError(
                            "database health query returned no row"
                        )
                except Exception:
                    database_status = "unavailable"
                else:
                    database_status = "available"

            redis_status = self.health.redis
            if self._redis_client is not None:
                try:
                    await asyncio.wait_for(
                        self._redis_client.ping(),
                        timeout=self._redis_health_timeout_seconds,
                    )
                except Exception:
                    redis_status = "unavailable"
                else:
                    redis_status = "available"
            checked_at = (
                datetime.now(UTC)
                if self.health.dual_path in {"disabled", "unavailable", "available"}
                else None
            )
            # Publish all probe outcomes and the dual-path version timestamp in
            # one immutable object. Readers can never observe a mixed generation.
            self.health = replace(
                self.health,
                database=database_status,
                redis=redis_status,
                dual_path_checked_at=checked_at,
            )
            return self.health


class RuntimeDependencyFactory:
    """在应用启动时显式构建 Runtime 真实依赖。"""

    def __init__(
        self,
        settings: AgentRuntimeSettings,
        *,
        environment: Mapping[str, str] | None = None,
        redis_client_factory: Any | None = None,
    ) -> None:
        self._settings = settings
        self._environment = environment
        self._redis_client_factory = (
            create_runtime_redis_client
            if redis_client_factory is None
            else redis_client_factory
        )

    async def __call__(self) -> RuntimeDependencyLifecycle:
        """创建连接池、模型客户端和工作流；失败依赖进入降级状态。"""
        environment = (
            os.environ if self._environment is None else self._environment
        )
        dual_path_snapshot = self._build_dual_path_snapshot(environment)
        dual_path_status = (
            "unavailable"
            if self._dual_path_configuration_status(environment) == "unavailable"
            else "disabled"
        )
        database_pool, database_status = await self._build_database(environment)
        redis_client, redis_status, redis_read_timeout, redis_health_timeout = (
            await self._build_redis(environment)
        )
        model_client, model_status = self._build_model_client()
        review_model_client = self._build_review_model_client()
        learning_event_extractor = None
        if model_client is not None:
            learning_event_extractor = LearningEventExtractor(
                model=OpenAILearningEventModel(model_client),
                model_name=self._settings.main_model,
            )
        vector_store, rag_status = self._build_rag(environment)
        (
            memory_embedding_service,
            memory_search_service,
            memory_detail_service,
        ) = self._build_memory_services(database_pool, environment)
        review = self._build_review_dependencies(review_model_client)

        # 图片能力是可选能力：视觉专用依赖构造失败只回滚视觉 HTTP
        # 客户端，共享模型客户端与纯文字 Runtime 完全不受影响。
        (
            vision_analysis_service,
            vision_http_client,
            vision_loader,
        ) = await self._build_vision_analysis_service(model_client)

        closeables: list[Any] = []
        if database_pool is not None:
            closeables.append(_AsyncCloseAdapter(database_pool))
        if redis_client is not None:
            closeables.append(_AsyncCloseAdapter(redis_client))
        if model_client is not None:
            closeables.append(_AsyncCloseAdapter(model_client))
        if review_model_client is not None:
            closeables.append(_AsyncCloseAdapter(review_model_client))
        if vision_http_client is not None:
            # 视觉专用 HTTP 客户端只登记一次：正常关闭与启动失败
            # 回滚共用同一条逆序释放路径，不会重复关闭。
            closeables.append(_AsyncACloseAdapter(vision_http_client))

        image_access_http_client = None
        if (
            dual_path_snapshot is not None
            and self._settings.internal_api_base_url is not None
            and vision_loader is not None
        ):
            try:
                # This client carries no default auth, cookies, hooks, proxy env, or
                # model URL. The request adapter adds only the internal token header.
                image_access_http_client = httpx.AsyncClient(
                    trust_env=False,
                    follow_redirects=False,
                    timeout=None,
                )
                closeables.append(_AsyncACloseAdapter(image_access_http_client))
            except Exception:
                logger.warning("图片内部访问客户端初始化失败，observe_image 暂不可用")

        try:
            if database_pool is not None and model_client is not None:
                context_repository = RuntimeContextRepository(
                    database_pool,
                    redis_client=redis_client,
                    redis_read_timeout_seconds=redis_read_timeout,
                )
                # 复习上下文复用同一只读池、画像实现和记忆服务，
                # 只额外装配一层按复习会话定位的仓储。
                review_context_repository = ReviewContextRepository(
                    database_pool,
                    context_repository=context_repository,
                    memory_search_service=memory_search_service,
                    memory_detail_service=memory_detail_service,
                )
                dependencies = self._build_workflow_dependencies(
                    database_pool=database_pool,
                    model_client=model_client,
                    vector_store=vector_store,
                    redis_client=redis_client,
                    redis_read_timeout_seconds=redis_read_timeout,
                    memory_search_service=memory_search_service,
                    context_repository=context_repository,
                    review=review,
                    review_context_repository=(
                        review_context_repository
                    ),
                    vision_analysis_service=(
                        vision_analysis_service
                    ),
                    closeables=tuple(closeables),
                )
                if dual_path_snapshot is not None:
                    try:
                        from agent.dual_path.runtime_factory import (
                            RuntimeDualPathAssembly,
                        )
                        from services.runtime_executor import (
                            DualPathWorkflowDependencies,
                        )

                        assembly = RuntimeDualPathAssembly(
                            enabled=True,
                            snapshot=dual_path_snapshot,
                            sdk_client=model_client,
                            context_repository=context_repository,
                            database_pool=database_pool,
                            embedding_service=memory_embedding_service,
                            memory_embedding_timeout_seconds=(
                                AgentRuntimeMemorySettings.from_environment(
                                    environment
                                ).embedding_timeout_seconds
                            ),
                            vision_service=vision_analysis_service,
                            vision_loader=vision_loader,
                            image_access_http_client=image_access_http_client,
                            runtime_settings=self._settings,
                        )
                        request_factory = assembly.build_factory()
                        dependencies.dual_path = DualPathWorkflowDependencies(
                            request_factory=request_factory
                        )
                        dual_path_status = "available"
                    except Exception:
                        # 新能力的装配失败仅关闭新路径；legacy 核心与启动不受影响。
                        logger.warning("双路径运行装配失败，新能力暂不可用")
                        dual_path_status = "unavailable"
                elif self._dual_path_configuration_status(environment) == "unavailable":
                    dual_path_status = "unavailable"
                unavailable_message = ""
                workflow_status = "available"
                review_status = (
                    "available"
                    if review is not None
                    else "unavailable"
                )
                pin_drift_detector = (
                    PinDriftDetector(
                        context_repository,
                        memory_embedding_service,
                    )
                    if memory_embedding_service is not None
                    else None
                )
            else:
                unavailable_message = (
                    "Runtime 核心依赖不可用，请稍后重试"
                )
                dependencies = self._build_unavailable_dependencies(
                    message=unavailable_message,
                    closeables=tuple(closeables),
                )
                workflow_status = "unavailable"
                review_status = "unavailable"
                pin_drift_detector = None
                review_context_repository = None

            return RuntimeDependencyLifecycle(
                dependencies=dependencies,
                health=RuntimeHealthSnapshot(
                    database=database_status,
                    model=model_status,
                    workflow=workflow_status,
                    rag=rag_status,
                    redis=redis_status,
                    review=review_status,
                    dual_path=dual_path_status,
                    dual_path_assembly_version=DUAL_PATH_ASSEMBLY_VERSION,
                    dual_path_checked_at=datetime.now(UTC),
                ),
                stream_service=RuntimeStreamService(
                    dependencies_to_executor(dependencies),
                    pin_drift_detector=pin_drift_detector,
                ),
                database_pool=database_pool,
                redis_client=redis_client,
                memory_embedding_service=memory_embedding_service,
                memory_search_service=memory_search_service,
                memory_detail_service=memory_detail_service,
                review_context_repository=review_context_repository,
                learning_event_extractor=learning_event_extractor,
                redis_health_timeout_seconds=redis_health_timeout,
            )
        except Exception:
            # 视觉依赖已经构造成功而后续装配失败时，按逆序释放所有
            # 已经登记的资源后重新抛出，防止启动失败泄漏连接。
            await self._close_closeables(closeables)
            raise

    @staticmethod
    def _dual_path_configuration_status(
        environment: Mapping[str, str],
    ) -> str:
        """只区分明确关闭与启用/配置异常；未完成正式装配绝不报 available。"""
        raw = environment.get("AGENT_DUAL_PATH_ENABLED")
        if raw is None:
            return "disabled"
        if type(raw) is str and raw.strip() == "false":
            return "disabled"
        if type(raw) is str and raw.strip() == "true":
            # Task 16's request factory and real domain runner are the readiness
            # boundary. Until both are installed, an enabled flag is not health.
            return "unavailable"
        logger.warning("双路径配置无效，新能力暂不可用")
        return "unavailable"

    def _build_dual_path_snapshot(self, environment: Mapping[str, str]):
        """只在显式 true 时解析冻结配置；错误关闭新路径，不影响 legacy。"""
        if self._dual_path_configuration_status(environment) != "unavailable":
            return None
        raw = environment.get("AGENT_DUAL_PATH_ENABLED")
        if type(raw) is not str or raw.strip() != "true":
            return None
        if self._settings.internal_api_base_url_invalid:
            logger.warning("双路径可选内部 API 配置无效，新能力暂不可用")
            return None
        try:
            from agent.dual_path.model_config import (
                CallVersionMetadata,
                DualPathModelSettings,
            )

            memory_settings = AgentRuntimeMemorySettings.from_environment(
                environment
            )
            versions = CallVersionMetadata(
                config_version=DUAL_PATH_ASSEMBLY_VERSION,
                prompt_version="role-prompts-v1",
                schema_version="role-schemas-v1",
            )
            return DualPathModelSettings.from_environment(
                environment=environment,
                runtime_settings=self._settings,
                runtime_memory_settings=memory_settings,
                versions=versions,
            ).freeze()
        except Exception:
            logger.warning("双路径模型配置无效，新能力暂不可用")
            return None

    async def _build_vision_analysis_service(
        self,
        model_client: Any | None,
    ) -> tuple[VisionAnalysisService | None, Any | None, VisionImageLoader | None]:
        """
        装配可选视觉能力，失败时只回滚视觉专用 HTTP 客户端。

        图片能力是可选能力：视觉 HTTP 客户端、Loader、视觉模型适配器
        或 VisionAnalysisService 构造失败时，只关闭本轮创建的视觉专用
        HTTP 客户端，返回 None 让纯文字 main、side 和 review 继续可用；
        带图片请求会得到固定的 vision_dependency_unavailable 错误。

        这里绝不关闭仍由核心 Runtime 使用的共享模型客户端，
        日志也只写固定安全信息，不输出 URL、配置值或原始异常内容。
        """
        if model_client is None:
            return None, None, None

        from agent.clients.llm_client import (  # 视觉适配器与流式客户端分开装配。
            OpenAICompatibleVisionLLMClient,
        )

        vision_http_client: Any | None = None

        try:
            vision_http_client = create_vision_http_client(
                self._settings
            )
            loader = VisionImageLoader(
                settings=self._settings,
                client=vision_http_client,
            )
            service = VisionAnalysisService(
                settings=self._settings,
                loader=loader,
                client=OpenAICompatibleVisionLLMClient(
                    model_client
                ),
            )
        except Exception:
            if vision_http_client is not None:
                await self._close_vision_http_client(
                    vision_http_client
                )
            logger.warning(
                "图片能力初始化失败，纯文字问答继续可用"
            )
            return None, None, None

        return service, vision_http_client, loader

    @staticmethod
    async def _close_vision_http_client(
        vision_http_client: Any,
    ) -> None:
        """只关闭视觉专用 HTTP 客户端，失败时不向上抛出。"""
        try:
            await vision_http_client.aclose()
        except Exception:
            logger.warning("图片能力回滚时释放专用客户端失败")

    @staticmethod
    async def _close_closeables(
        closeables: list[Any],
    ) -> None:
        """按逆序释放已登记资源，单个失败不影响其余资源。"""
        for closeable in reversed(closeables):
            try:
                await closeable.close()
            except Exception:
                logger.warning(
                    "Runtime 启动失败时释放依赖资源失败"
                )

    def _build_memory_services(
        self,
        database_pool: RuntimeDatabasePool | None,
        environment: Mapping[str, str],
    ) -> tuple[
        MemoryEmbeddingService | None,
        MemorySearchService | None,
        MemoryDetailService | None,
    ]:
        """独立装配只读记忆能力；向量服务失败不影响 Runtime 启动。"""
        if database_pool is None:
            return None, None, None
        detail_service = MemoryDetailService(database_pool)
        api_key = environment.get("DASHSCOPE_API_KEY")
        if not api_key:
            return None, None, detail_service
        try:
            embedding_environment = {
                key: value
                for key, value in environment.items()
                if key.startswith("MEMORY_EMBEDDING_")
            }
            memory_settings = AgentRuntimeMemorySettings.from_environment(
                embedding_environment
            )
            from langchain_community.embeddings import (  # DashScope 文本向量模型适配器。
                DashScopeEmbeddings,
            )

            embedding_client = DashScopeEmbeddings(
                model=memory_settings.embedding_model,
                dashscope_api_key=api_key,
                max_retries=0,
            )
            embedding_service = MemoryEmbeddingService(
                embedding_client,
                memory_settings,
            )
            return (
                embedding_service,
                MemorySearchService(database_pool, embedding_service),
                detail_service,
            )
        except Exception:
            logger.warning("记忆向量依赖初始化失败，搜索暂不可用")
            return None, None, detail_service

    async def _build_database(
        self,
        environment: Mapping[str, str],
    ) -> tuple[RuntimeDatabasePool | None, str]:
        """连接只读 PostgreSQL；配置缺失或连接失败只标记不可用。"""
        if not environment.get(AGENT_RUNTIME_DATABASE_URL_ENV):
            return None, "unavailable"
        try:
            database_settings = AgentRuntimeDatabaseSettings.from_environment(
                environment
            )
            return await create_runtime_database_pool(database_settings), "available"
        except Exception:
            return None, "unavailable"

    async def _build_redis(
        self,
        environment: Mapping[str, str],
    ) -> tuple[RuntimeRedisClient | None, str, float, float]:
        """创建可选只读 Redis；配置或连接失败均保留 PostgreSQL 回退。"""
        if not environment.get(AGENT_RUNTIME_REDIS_URL_ENV):
            return None, "disabled", 0.5, 1.0
        try:
            memory_settings = AgentRuntimeMemorySettings.from_environment(
                environment
            )
            if memory_settings.redis_url is None:
                return None, "disabled", 0.5, 1.0
            redis_client = self._redis_client_factory(memory_settings)
        except Exception:
            return None, "unavailable", 0.5, 1.0

        health_timeout = (
            memory_settings.redis_connect_timeout_seconds
            + memory_settings.redis_read_timeout_seconds
        )
        try:
            await asyncio.wait_for(
                redis_client.ping(),
                timeout=health_timeout,
            )
        except Exception:
            return (
                redis_client,
                "unavailable",
                memory_settings.redis_read_timeout_seconds,
                health_timeout,
            )
        return (
            redis_client,
            "available",
            memory_settings.redis_read_timeout_seconds,
            health_timeout,
        )

    def _build_review_model_client(self) -> Any | None:
        """
        创建复习专用结构化模型客户端。

        出题和评价都是非流式请求：连接和首字节超时来自复习配置，
        首字节必须覆盖整个 120 秒生成预算，否则会误杀合法慢响应。
        只有配置缺失或 SDK 初始化失败才降级为不可用，不主动调用模型。
        """
        if self._settings.model_api_key is None:
            return None
        try:
            return build_review_model_client(
                api_key=(
                    self._settings.model_api_key
                    .get_secret_value()
                ),
                base_url=self._settings.model_base_url,
                connect_timeout_seconds=(
                    self._settings
                    .review_connect_timeout_seconds
                ),
                first_byte_timeout_seconds=(
                    self._settings
                    .review_first_byte_timeout_seconds
                ),
            )
        except Exception:
            logger.warning(
                "复习模型客户端初始化失败，复习暂不可用"
            )
            return None

    def _build_review_dependencies(
        self,
        review_model_client: Any | None,
    ) -> ReviewWorkflowDependencies | None:
        """装配复习工作流依赖；缺少模型客户端时保持不可用。"""
        if review_model_client is None:
            return None

        return ReviewWorkflowDependencies(
            model_client=OpenAIReviewModelClient(
                review_model_client
            ),
            generation_model=(
                self._settings.review_generation_model
            ),
            evaluation_model=(
                self._settings.review_evaluation_model
            ),
            generation_timeout_seconds=(
                self._settings
                .review_generation_timeout_seconds
            ),
            evaluation_timeout_seconds=(
                self._settings
                .review_evaluation_timeout_seconds
            ),
        )

    def _build_model_client(self) -> tuple[Any | None, str]:
        """按需创建显式 OpenAI-compatible 客户端，不复用旧全局客户端。"""
        if self._settings.model_api_key is None:
            return None, "unavailable"
        try:
            from openai import AsyncOpenAI  # 异步模型 SDK，延迟加载避免导入联网。

            return (
                AsyncOpenAI(
                    api_key=(
                        self._settings.model_api_key
                        .get_secret_value()
                    ),
                    base_url=self._settings.model_base_url,
                    timeout=(
                        self._settings
                        .model_timeout_seconds
                    ),
                    max_retries=0,
                ),
                "available",
            )
        except Exception:
            return None, "unavailable"

    def _build_rag(
        self,
        environment: Mapping[str, str],
    ) -> tuple[Any | None, str]:
        """RAG（检索增强生成）独立装配，失败不影响主/旁路模型。"""
        if not self._settings.rag_enabled:
            return None, "disabled"
        if not environment.get("DASHSCOPE_API_KEY"):
            return None, "unavailable"
        try:
            from langchain_chroma import Chroma  # Chroma 向量库适配器，按需加载。
            from langchain_community.embeddings import (  # DashScope 向量模型适配器。
                DashScopeEmbeddings,
            )

            embeddings = DashScopeEmbeddings(model="text-embedding-v4")
            return (
                Chroma(
                    persist_directory="db/chroma_math_db",
                    embedding_function=embeddings,
                ),
                "available",
            )
        except Exception:
            return None, "unavailable"

    def _build_workflow_dependencies(
        self,
        *,
        database_pool: RuntimeDatabasePool,
        model_client: Any,
        vector_store: Any,
        closeables: tuple[Any, ...],
        redis_client: RuntimeRedisClient | None = None,
        redis_read_timeout_seconds: float = 0.5,
        memory_search_service: MemorySearchService | None = None,
        context_repository: RuntimeContextRepository | None = None,
        review: ReviewWorkflowDependencies | None = None,
        review_context_repository: (
            ReviewContextRepository | None
        ) = None,
        vision_analysis_service: (
            VisionAnalysisService | None
        ) = None,
    ) -> RuntimeWorkflowDependencies:
        """复用底层模型客户端，为主图和旁路图装配不同流式策略。"""
        from agent.clients.llm_client import OpenAICompatibleLLMClient
        from agent.extractors.openai_math_extractor import OpenAIMathTaskExtractor
        from agent.modelers.openai_physics_modeler import OpenAIPhysicsModeler
        from agent.planners.openai_planner import OpenAIQuestionPlanner
        from agent.revisers.openai_solution_reviser import OpenAISolutionRevisionAgent
        from agent.solvers.openai_solution_generator import OpenAISolutionDraftGenerator
        from agent.verifiers.openai_solution_verifier import OpenAISolutionVerificationAgent
        from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier

        main_llm_client = OpenAICompatibleLLMClient(
            model_client,
            thinking_enabled=True,
            reasoning_effort="high",
        )
        side_llm_client = OpenAICompatibleLLMClient(
            model_client,
            thinking_enabled=False,
        )

        main_model = self._settings.main_model
        side_model = self._settings.side_model
        if context_repository is None:
            context_repository = RuntimeContextRepository(
                database_pool,
                redis_client=redis_client,
                redis_read_timeout_seconds=redis_read_timeout_seconds,
            )
        return build_runtime_workflow_dependencies(
            context_repository=context_repository,
            main=MainWorkflowDependencies(
                model=main_model,
                temperature=0.2,
                vector_store=vector_store,
                llm_client=main_llm_client,
                question_planner=OpenAIQuestionPlanner(
                    client=model_client,
                    model=main_model,
                    temperature=0.0,
                ),
                math_task_extractor=OpenAIMathTaskExtractor(
                    client=model_client,
                    model=main_model,
                    temperature=0.0,
                ),
                physics_modeler=OpenAIPhysicsModeler(
                    client=model_client,
                    model=main_model,
                    temperature=0.0,
                ),
                solution_draft_generator=OpenAISolutionDraftGenerator(
                    client=model_client,
                    model=main_model,
                    temperature=0.2,
                ),
                calculation_step_verifier=SympyCalculationStepVerifier(),
                solution_verification_agent=OpenAISolutionVerificationAgent(
                    client=model_client,
                    model=main_model,
                    temperature=0.1,
                ),
                solution_revision_agent=OpenAISolutionRevisionAgent(
                    client=model_client,
                    model=main_model,
                    temperature=0.1,
                ),
            ),
            side=SideWorkflowDependencies(
                model=side_model,
                temperature=0.2,
                llm_client=side_llm_client,
            ),
            memory_search_service=memory_search_service,
            review=review,
            review_context_repository=(
                review_context_repository
            ),
            vision_analysis_service=vision_analysis_service,
            closeables=closeables,
        )

    @staticmethod
    def _build_unavailable_dependencies(
        *,
        message: str,
        closeables: tuple[Any, ...],
    ) -> RuntimeWorkflowDependencies:
        """构造只会返回安全错误的降级执行器，保证服务仍可启动。"""
        sentinel = object()
        return build_runtime_workflow_dependencies(
            context_repository=_UnavailableContextRepository(message),  # type: ignore[arg-type]
            main=MainWorkflowDependencies(
                model="unavailable",
                temperature=0.0,
                vector_store=None,
                llm_client=sentinel,  # type: ignore[arg-type]
                question_planner=sentinel,
                math_task_extractor=sentinel,
                physics_modeler=sentinel,
                solution_draft_generator=sentinel,
                calculation_step_verifier=sentinel,
                solution_verification_agent=sentinel,
                solution_revision_agent=sentinel,
            ),
            side=SideWorkflowDependencies(
                model="unavailable",
                temperature=0.0,
                llm_client=sentinel,  # type: ignore[arg-type]
            ),
            closeables=closeables,
        )


def dependencies_to_executor(
    dependencies: RuntimeWorkflowDependencies,
):
    """延迟导入执行器，避免依赖工厂和传输层形成循环导入。"""
    from services.runtime_executor import build_runtime_executor

    return build_runtime_executor(dependencies)
