"""将工具层无领域依赖的结算事实转换为运行记录。"""

from __future__ import annotations

import asyncio
import time
from collections.abc import Mapping
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from types import MappingProxyType
from uuid import UUID

from agent.dual_path.model_client import ModelCallRecord, RunRoleModelClient
from agent.dual_path.budget import RunBudget, RunBudgetError
from agent.dual_path.model_config import (
    CallVersionMetadata,
    RoleModelSettings,
    RunModelConfigSnapshot,
    TEXT_ROLES,
)
from agent.dual_path.model_transport import (
    ModelTransportError,
    SingleShotModelTransport,
)
from agent.dual_path.tool_adapters import ModelAttemptSettlement
from agent.dual_path.usage import ModelTokenEstimate
from contracts.memory import MEMORY_EMBEDDING_MODEL, MEMORY_EMBEDDING_VERSION
from services.token_budget import estimate_text_tokens
from agent.clients.llm_client import (
    VisionModelOutputError,
    VisionModelTimeoutError,
    VisionModelUnavailableError,
)


@dataclass(frozen=True, slots=True)
class RunRoleClients:
    """同一运行的四个角色门面；共享底层资源，仅调用版本按角色区分。"""

    clients: Mapping[str, object]
    transports: Mapping[str, SingleShotModelTransport]


class RuntimeMemoryEmbeddingDependency:
    """把共享 Runtime 嵌入服务适配为计量门面所需的单次向量依赖。"""

    def __init__(self, service: object, *, timeout_seconds: float) -> None:
        if not callable(getattr(service, "embed_query", None)):
            raise ValueError("记忆嵌入服务不可用")
        if (
            type(timeout_seconds) not in (int, float)
            or timeout_seconds <= 0
        ):
            raise ValueError("记忆嵌入超时配置无效")
        self._service = service
        self.timeout_seconds = float(timeout_seconds)

    @property
    def max_input_tokens(self) -> int | None:
        """Required by the embedding dependency contract; never perform IO."""
        return getattr(self._service, "max_input_tokens", None)

    async def embed_query(self, text: str) -> tuple[float, ...]:
        """返回真实服务校验后的向量；开始/结算由外层单次计量门面负责。"""
        result = await self._service.embed_query(text)
        vector = getattr(result, "vector", None)
        if type(vector) is not tuple:
            raise ValueError("记忆嵌入结果形状无效")
        return vector


def build_run_role_clients(
    *,
    sdk_client: object,
    run_id: UUID,
    budget: RunBudget,
    executor: object,
    base_snapshot: RunModelConfigSnapshot,
) -> RunRoleClients:
    """从同一冻结角色设置构建四个版本正确、资源共享的调用门面。

    RunRoleModelClient 要求 transports 覆盖全部文字角色，且每个 transport
    必须绑定对应 snapshot 中的同一个 RoleModelSettings 对象。solver/checker
    的版本守卫不同，因此这里只复制轻量快照，不复制 SDK、transport、policy、
    budget 或 executor。
    """
    from agent.dual_path.agent_loop_prompt import (
        AGENT_LOOP_PROMPT_VERSION,
        AGENT_LOOP_SCHEMA_VERSION,
    )
    from agent.dual_path.checker_prompt import (
        CHECKER_PROMPT_VERSION,
        CHECKER_SCHEMA_VERSION,
    )
    from agent.dual_path.classifier_prompt import (
        CLASSIFIER_PROMPT_VERSION,
        CLASSIFIER_SCHEMA_VERSION,
    )
    from agent.dual_path.simple_workflow_prompt import (
        SIMPLE_WORKFLOW_PROMPT_VERSION,
        SIMPLE_WORKFLOW_SCHEMA_VERSION,
    )

    if type(base_snapshot) is not RunModelConfigSnapshot or not base_snapshot.enabled:
        raise ValueError("双路径配置快照不可用")
    if base_snapshot.versions is None:
        raise ValueError("双路径配置版本不可用")
    config_version = base_snapshot.versions.config_version
    transports = {
        role: SingleShotModelTransport(
            client=sdk_client,
            role=role,
            settings=base_snapshot.settings_for(role),
        )
        for role in TEXT_ROLES
    }
    role_versions = {
        "classifier": CallVersionMetadata(
            config_version, CLASSIFIER_PROMPT_VERSION, CLASSIFIER_SCHEMA_VERSION
        ),
        "simple_generator": CallVersionMetadata(
            config_version,
            SIMPLE_WORKFLOW_PROMPT_VERSION,
            SIMPLE_WORKFLOW_SCHEMA_VERSION,
        ),
        "solver": CallVersionMetadata(
            config_version, AGENT_LOOP_PROMPT_VERSION, AGENT_LOOP_SCHEMA_VERSION
        ),
        "checker": CallVersionMetadata(
            config_version, CHECKER_PROMPT_VERSION, CHECKER_SCHEMA_VERSION
        ),
    }
    clients: dict[str, object] = {}
    for role, versions in role_versions.items():
        snapshot = RunModelConfigSnapshot(
            enabled=True,
            _roles=base_snapshot.roles,
            _policies={role: base_snapshot.policy_for(role) for role in TEXT_ROLES},
            _versions=versions,
        )
        clients[role] = RunRoleModelClient(
            executor=executor,
            run_id=run_id,
            budget=budget,
            snapshot=snapshot,
            transports=transports,
        )
    return RunRoleClients(
        clients=MappingProxyType(dict(clients)),
        transports=MappingProxyType(dict(transports)),
    )


class MeasuredInitialVisionClient:
    """一次 VisionAnalysisService 调用内逐物理尝试计量并观察初读/修复记录。"""

    def __init__(
        self,
        *,
        transport: SingleShotModelTransport,
        settings: RoleModelSettings,
        versions: CallVersionMetadata,
        budget: RunBudget,
        image_dimensions: tuple[tuple[int, int], ...],
        prompt_version: str,
        on_settled: Callable[[ModelAttemptSettlement], None],
        on_observation_failure: Callable[[], None],
        image_estimator: object | None = None,
    ) -> None:
        if transport.role_binding() is not settings or settings.role != "vision":
            raise ValueError("图片计量传输与角色设置不同源")
        if type(budget) is not RunBudget:
            raise ValueError("图片计量必须使用请求预算")
        self._transport = transport
        self._settings = settings
        self._versions = versions
        self._budget = budget
        self._image_dimensions = image_dimensions
        self._prompt_version = prompt_version
        self._on_settled = on_settled
        self._on_observation_failure = on_observation_failure
        self._image_estimator = image_estimator or _InitialImageEstimator()
        self._attempt_number = 0

    async def complete_vision(self, *, messages, model: str, temperature: float) -> str:
        """单物理请求边界；format repair 是第二次独立预留与结算。"""
        if model != self._settings.model or temperature != 0:
            raise VisionModelUnavailableError()
        input_tokens = self._estimate_input(messages)
        remaining = self._budget.snapshot().seconds_remaining
        if remaining <= 0:
            raise RunBudgetError("已到达运行截止时间", code="deadline_reached")
        output_reserve = self._settings.output_reserve_tokens
        if input_tokens + output_reserve > self._settings.context_window_tokens:
            raise RunBudgetError("模型请求超过物理上下文窗口", code="context_window_exceeded")
        reservation = self._budget.reserve_model_request(
            purpose="work",
            estimate=ModelTokenEstimate(
                input_tokens=input_tokens,
                output_reserve_tokens=output_reserve,
            ),
        )
        # 无 await 的相邻边界：确认成功后立即进入唯一单次 transport。
        self._budget.confirm(reservation)
        self._attempt_number += 1
        started = time.monotonic()
        outcome = "failed"
        failure_code: str | None = None
        finish_label: str | None = None
        usage_diagnostics: tuple[str, ...] = ()
        started_at = started
        settled = False
        try:
            try:
                result = await self._transport.complete_once(
                    messages=self._transport_compatible_messages(messages),
                    deadline=min(self._settings.timeout_seconds, remaining),
                )
                outcome = result.outcome
                finish_label = result.finish_label
                usage_diagnostics = result.usage_diagnostics
                if result.outcome != "completed" or result.content is None:
                    failure_code = result.finish_label
            except asyncio.CancelledError:
                outcome = "cancelled"
                raise
            except ModelTransportError as exc:
                outcome = "timeout" if exc.code == "model_transport_timeout" else "failed"
                failure_code = exc.code
                # 先结算并观察，再转成 Vision 服务既有固定错误类别。
                charge = self._budget.settle_model_request(reservation, None)
                settled = True
                self._notify(
                    outcome=outcome, charge=charge, started_at=started_at,
                    failure_code=failure_code, finish_label=None,
                    usage_diagnostics=(exc.code,),
                )
                if exc.code == "model_transport_timeout":
                    raise VisionModelTimeoutError() from None
                raise VisionModelUnavailableError() from None
            charge = self._budget.settle_model_request(reservation, result.usage)
            settled = True
            self._notify(
                outcome=outcome,
                charge=charge,
                started_at=started_at,
                failure_code=failure_code,
                finish_label=finish_label,
                usage_diagnostics=usage_diagnostics,
            )
            if result.outcome != "completed" or result.content is None:
                raise VisionModelOutputError()
            return result.content
        except asyncio.CancelledError:
            # 已确认的发送不可退回；取消也按真实一次尝试结算，外部取消保持原样。
            if not settled:
                try:
                    charge = self._budget.settle_model_request(reservation, None)
                except Exception:
                    self._notify_failure()
                else:
                    settled = True
                    try:
                        self._notify(
                            outcome="cancelled", charge=charge, started_at=started_at,
                            failure_code=None, finish_label=None,
                            usage_diagnostics=("usage_missing",),
                        )
                    except BaseException:
                        # The source cancellation remains authoritative. The
                        # observer has already recorded its fixed incomplete
                        # diagnostic; it must not replace CancelledError.
                        self._notify_failure()
            raise

    @staticmethod
    def _transport_compatible_messages(messages: object) -> object:
        """Drop VisionAnalysisService's optional detail hint at the strict transport seam.

        The task-7 transport intentionally accepts image_url.url only. The legacy
        initial-vision prompt adds detail="high"; preserve every text/data URI byte
        while adapting that one advisory field to the transport's frozen contract.
        All other shapes remain untouched so the transport rejects them normally.
        """
        if not isinstance(messages, Sequence) or isinstance(messages, (str, bytes)):
            return messages
        adapted: list[object] = []
        for message in messages:
            if not isinstance(message, Mapping):
                adapted.append(message)
                continue
            content = message.get("content")
            if not isinstance(content, Sequence) or isinstance(content, (str, bytes)):
                adapted.append(dict(message))
                continue
            parts: list[object] = []
            for part in content:
                if not isinstance(part, Mapping):
                    parts.append(part)
                    continue
                image = part.get("image_url")
                if (
                    part.get("type") == "image_url"
                    and isinstance(image, Mapping)
                    and set(image) == {"url", "detail"}
                    and image.get("detail") == "high"
                ):
                    parts.append(
                        {"type": "image_url", "image_url": {"url": image["url"]}}
                    )
                else:
                    parts.append(dict(part))
            adapted.append({**message, "content": parts})
        return adapted

    def _estimate_input(self, messages: object) -> int:
        if not isinstance(messages, Sequence) or not messages:
            raise VisionModelUnavailableError()
        text_parts: list[str] = []
        image_count = 0
        try:
            for message in messages:
                content = message["content"]
                if type(content) is str:
                    text_parts.append(content)
                    continue
                for part in content:
                    if part.get("type") == "text":
                        text_parts.append(part["text"])
                    elif part.get("type") == "image_url":
                        image_count += 1
            if image_count != len(self._image_dimensions):
                raise ValueError
            text_tokens = estimate_text_tokens("\n".join(text_parts))
            total = text_tokens
            for width, height in self._image_dimensions:
                total += self._image_estimator.estimate_image_tokens(
                    width=width, height=height
                )
            return total
        except Exception:
            raise VisionModelUnavailableError() from None

    def _notify(
        self,
        *,
        outcome: str,
        charge,
        started_at: float,
        failure_code: str | None,
        finish_label: str | None,
        usage_diagnostics: tuple[str, ...],
    ) -> None:
        attempt_kind = "original" if self._attempt_number == 1 else "format_repair"
        fact = ModelAttemptSettlement(
            operation="vision_initial",
            outcome=outcome,
            charge=charge,
            attempt_number=self._attempt_number,
            duration_seconds=max(0.0, time.monotonic() - started_at),
            attempt_kind=attempt_kind,
            finish_label=finish_label,
            failure_code=failure_code,
            usage_diagnostics=usage_diagnostics,
        )
        try:
            self._on_settled(fact)
        except BaseException:
            self._notify_failure()
            # An observer fault must stop the vision workflow; the already-settled
            # budget remains settled and no successful analysis can be published.
            raise VisionModelUnavailableError() from None

    def _notify_failure(self) -> None:
        try:
            self._on_observation_failure()
        except BaseException:
            pass


class _InitialImageEstimator:
    """与任务 4 图片观察相同的受控 512px 分块估算口径。"""

    def estimate_image_tokens(self, *, width: int, height: int) -> int:
        if type(width) is not int or type(height) is not int or min(width, height) <= 0:
            raise ValueError("图片尺寸无效")
        return ((width + 511) // 512) * ((height + 511) // 512) * 1024 + 64


def model_record_from_tool_settlement(
    fact: ModelAttemptSettlement,
    *,
    vision_settings: RoleModelSettings | None = None,
    vision_versions: CallVersionMetadata | None = None,
    vision_prompt_version: str | None = None,
    image_observation_prompt_version: str | None = None,
) -> ModelCallRecord:
    """用已知配置事实构造记录；不可推知的型号/版本保持 None 或拒绝。"""
    if type(fact) is not ModelAttemptSettlement:
        raise ValueError("工具结算事实类型无效")

    if fact.operation in {"memory_embedding", "course_embedding"}:
        role = "memory_embedding"
        model = MEMORY_EMBEDDING_MODEL
        mode = "embedding"
        config_version = None
        prompt_version = None
        schema_version = MEMORY_EMBEDDING_VERSION
    elif fact.operation in {"image_observation", "vision_initial"}:
        if type(vision_settings) is not RoleModelSettings or vision_settings.role != "vision":
            raise ValueError("图片观察型号配置不可用")
        role = "vision_observation"
        model = vision_settings.model
        mode = vision_settings.mode
        config_version = (
            None if vision_versions is None else vision_versions.config_version
        )
        if fact.operation == "image_observation":
            # Detail observation has its own prompt contract and no independently
            # versioned output schema. Never inherit either from initial reading.
            prompt_version = image_observation_prompt_version
            schema_version = None
        else:
            prompt_version = vision_prompt_version
            schema_version = (
                None if vision_versions is None else vision_versions.schema_version
            )
    else:
        raise ValueError("工具结算操作未获支持")

    return ModelCallRecord(
        role=role,
        model=model,
        mode=mode,
        attempt_kind=fact.attempt_kind,
        outcome=fact.outcome,
        finish_label=fact.finish_label,
        charge=fact.charge,
        usage_diagnostics=(
            tuple(fact.charge.anomalies)
            if not fact.usage_diagnostics
            else fact.usage_diagnostics
        ),
        duration_seconds=fact.duration_seconds,
        failure_code=fact.failure_code,
        config_version=config_version,
        prompt_version=prompt_version,
        schema_version=schema_version,
    )
