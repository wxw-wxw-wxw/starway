"""请求级双路径运行会话与生产运行时工厂。

该模块只负责请求范围对象的生命周期与两阶段绑定；共享客户端、连接池由调用方
借用。同步 begin 不访问外部资源，所有依赖异步准备完成后才建立可信工具执行器。
"""

from __future__ import annotations

import asyncio
import threading
import time
import uuid
from dataclasses import dataclass, field, replace
from datetime import UTC, datetime
from enum import Enum
from typing import Any, Awaitable, Callable

from agent.dual_path.budget import RunBudget, RunBudgetLimits, VerificationReserve
from agent.dual_path.budget_profile import DEFAULT_MAIN_RUNTIME_SECONDS
from contracts.agent_runtime import AgentRuntimeRequest
from services.runtime_context_repository import MainRuntimeContext, RuntimeContext
from services.runtime_stream_service import (
    FactoryCloseReport,
    RequestCloseReport,
    RuntimeRunTerminalSettler,
    TerminalReason,
)


class RequestSessionState(str, Enum):
    REGISTERED = "registered"
    INITIAL_READING = "initial_reading"
    PREPARING = "preparing"
    PREPARED = "prepared"
    RUNNING = "running"
    RELEASED = "released"
    PUBLISHING = "publishing"
    TERMINATING = "terminating"
    CLOSED = "closed"


@dataclass(frozen=True, slots=True)
class PreparedDualPathContext:
    """异步读取后冻结的请求资料；对象身份与 nonce 共同证明 session 归属。"""

    run_id: Any
    request_fingerprint: tuple[Any, ...] = field(repr=False)
    main_context: MainRuntimeContext = field(repr=False)
    personalization_enabled: bool
    _owner_nonce: object

    def __repr__(self) -> str:
        # A compact safe display; request_fingerprint contains the original prompt.
        return (
            "PreparedDualPathContext(run_id=..., personalization_enabled="
            f"{self.personalization_enabled!r})"
        )


class DualPathRequestSession:
    """单请求所有者：预算在同步登记创建，授权资料到齐后一次性绑定执行器。"""

    def __init__(
        self,
        *,
        factory: "DualPathRequestFactory",
        request: AgentRuntimeRequest,
        budget: RunBudget,
    ) -> None:
        self._factory = factory
        self.request = request
        self.budget = budget
        self.state = RequestSessionState.REGISTERED
        self._nonce = object()
        self._prepared: PreparedDualPathContext | None = None
        self._bound: PreparedDualPathContext | None = None
        self._initial_vision: Any = None
        self._domain_result: object | None = None
        self._release_revoke: Callable[[], None] | None = None
        self._binding: object | None = None
        self._runtime_objects: object | None = None
        self._call_records: list[object] = []
        self._owned_tasks: set[asyncio.Task[Any]] = set()
        # Control tasks close this session but are not business work. Keeping a
        # separate registry prevents close from cancelling its own coordinator.
        self._close_control_tasks: set[asyncio.Task[Any]] = set()
        self._close_task: asyncio.Task[Any] | None = None
        self._close_deadline: float | None = None
        self._owned_resources: list[tuple[str, Any]] = []
        self._closed_resources: set[int] = set()
        self._close_in_progress = False
        self._close_reason: TerminalReason | None = None
        self._request_resources_closed = False
        self._run_started = False
        self._on_step_callback: Callable[[Any], None] | None = None

    @property
    def run_id(self):
        return self.request.run_id

    @property
    def binding(self) -> object | None:
        return self._binding

    @property
    def runtime_objects(self) -> object | None:
        """Request-owned objects created after authorization; never shared across runs."""
        return self._runtime_objects

    @property
    def call_records(self) -> tuple[object, ...]:
        return tuple(self._call_records)

    @property
    def initial_vision(self) -> Any:
        return self._initial_vision

    @property
    def active_owned_tasks(self) -> int:
        """只读活动请求阶段数；用于关闭报告和生命周期断言。"""
        current = asyncio.current_task()
        owned = sum(
            not task.done() and task is not current
            for task in (*self._owned_tasks, *self._close_control_tasks)
        )
        resources = {name: resource for name, resource in self._owned_resources}
        # A controller's public count already includes its loop and checkers;
        # do not count the same loop task twice. Other request-owned resources
        # contribute independently.
        nested = 0
        if "revision_controller" in resources:
            nested += max(
                0, int(getattr(resources["revision_controller"], "active_owned_tasks", 0))
            )
        elif "agent_loop" in resources:
            nested += max(0, int(getattr(resources["agent_loop"], "active_owned_tasks", 0)))
        for name, resource in resources.items():
            if name in {"revision_controller", "agent_loop"}:
                continue
            nested += max(0, int(getattr(resource, "active_owned_tasks", 0)))
        return owned + nested

    @property
    def current_task_is_owned(self) -> bool:
        """Whether the caller's current async phase is still registered."""
        task = asyncio.current_task()
        return task is not None and task in self._owned_tasks and not task.done()

    def record_call(self, record: object) -> None:
        # Lazy import keeps the shared stream/factory protocol free of a model-client
        # dependency at import time while still requiring the actual record class.
        from agent.dual_path.model_client import ModelCallRecord

        if type(record) is not ModelCallRecord:
            self._factory._diagnose("model_call_observation_invalid")
            raise RuntimeError("dual_path_observation_incomplete")
        if not any(existing is record for existing in self._call_records):
            self._call_records.append(record)

    def record_settled_tool_attempt(
        self,
        fact: object,
        *,
        vision_settings: object | None = None,
        vision_versions: object | None = None,
        vision_prompt_version: str | None = None,
        image_observation_prompt_version: str | None = None,
    ) -> None:
        """Convert an already-settled neutral fact and retain its exact charge.

        This is intended to be passed directly as ReadOnlyToolExecutor's synchronous
        settlement observer. It performs no budget operation; conversion/observation
        failure propagates so the executor's existing incomplete-observation guard
        prevents a false successful publication.
        """
        from agent.dual_path.runtime_adapters import model_record_from_tool_settlement

        record = model_record_from_tool_settlement(
            fact,
            vision_settings=vision_settings,
            vision_versions=vision_versions,
            vision_prompt_version=vision_prompt_version,
            image_observation_prompt_version=image_observation_prompt_version,
        )
        self.record_call(record)

    def observe_tool_action(self, fact: object) -> None:
        """Forward a genuine tool action to this run's stream recorder."""
        callback = self._on_step_callback
        if callback is not None:
            callback(fact)

    def _record_release_records(self, result: object) -> None:
        candidates: list[object] = []
        for name in ("call_records",):
            value = getattr(result, name, ())
            if isinstance(value, tuple):
                candidates.extend(value)
        binding = getattr(result, "binding", None)
        value = getattr(binding, "frozen_call_records", ())
        if isinstance(value, tuple):
            candidates.extend(value)
        for record in candidates:
            self.record_call(record)

    def bind_run_objects(
        self,
        *,
        binding: object,
        release_revoker: Callable[[], None],
        runtime_objects: object | None = None,
    ) -> None:
        if self.state is not RequestSessionState.PREPARING or self._binding is not None:
            raise RuntimeError("dual_path_binding_mismatch")
        self._binding = binding
        self._runtime_objects = runtime_objects
        if runtime_objects is not None:
            self.register_owned_resource("runtime_objects", runtime_objects)
            for name in ("executor", "clients"):
                value = getattr(runtime_objects, name, None)
                if value is not None:
                    self.register_owned_resource(name, value)
            client_map = getattr(getattr(runtime_objects, "clients", None), "clients", {})
            if isinstance(client_map, dict) or hasattr(client_map, "values"):
                for role, client in client_map.items():
                    self.register_owned_resource(f"client_{role}", client)
        self.register_release_revoker(release_revoker)

    def register_owned_resource(self, name: str, resource: Any) -> None:
        """Register request-created resources; borrowed SDK/network pools are excluded."""
        if self.state in {RequestSessionState.TERMINATING, RequestSessionState.CLOSED}:
            raise RuntimeError("request_session_state_invalid")
        if type(name) is not str or not name or resource is None:
            raise RuntimeError("request_resource_invalid")
        if not any(existing is resource for _, existing in self._owned_resources):
            self._owned_resources.append((name, resource))

    @property
    def request_fingerprint(self) -> tuple[Any, ...]:
        return self._factory.request_fingerprint(self.request)

    def terminal_settler(self) -> RuntimeRunTerminalSettler:
        return RuntimeRunTerminalSettler(
            run_id=self.request.run_id,
            close_budget=self.close_budget,
            revoke_release=self.revoke_release,
            has_release=lambda: self._domain_result is not None,
            close_request=self.aclose,
        )

    def close_budget(self) -> None:
        """锁存终止预算；RunBudget 的内部 deadline 错误不由这里重映射。"""
        try:
            self.budget.close()
        except Exception:
            self._factory._diagnose("request_budget_close_failed")

    def revoke_release(self) -> None:
        callback = self._release_revoke
        if callback is None:
            return
        try:
            callback()
        except Exception:
            self._factory._diagnose("request_release_revoke_failed")

    def _track_current_task(self) -> asyncio.Task[Any] | None:
        """Keep every async request phase owned until its task truly exits."""
        task = asyncio.current_task()
        if task is None:
            return None
        if task not in self._owned_tasks:
            self._owned_tasks.add(task)
            task.add_done_callback(self._owned_tasks.discard)
        return task

    def _untrack_current_task(self) -> None:
        task = asyncio.current_task()
        if task is not None:
            self._owned_tasks.discard(task)

    async def analyze_initial_images(self) -> Any:
        if self.state is not RequestSessionState.REGISTERED:
            raise RuntimeError("request_session_state_invalid")
        if not self.request.images:
            return None
        self._track_current_task()
        self.state = RequestSessionState.INITIAL_READING
        try:
            if self._factory._initial_vision is None:
                raise RuntimeError("vision_dependency_unavailable")
            result = await self._factory._initial_vision(self, self.request)
            self._initial_vision = result
            return result
        finally:
            self._untrack_current_task()

    async def prepare_context(self, *, vision: Any = None) -> PreparedDualPathContext:
        if self.state not in {
            RequestSessionState.REGISTERED,
            RequestSessionState.INITIAL_READING,
        } or self._prepared is not None:
            raise RuntimeError("request_session_state_invalid")
        if self.request.images and vision is not self._initial_vision:
            raise RuntimeError("dual_path_binding_mismatch")
        self._track_current_task()
        self.state = RequestSessionState.PREPARING
        try:
            context_result = await self._factory._context_loader(self.request)
            if type(context_result) is not RuntimeContext or context_result.main is None:
                raise RuntimeError("runtime_context_invalid")
            main_context = context_result.main
            prepared = PreparedDualPathContext(
                run_id=self.request.run_id,
                request_fingerprint=self.request_fingerprint,
                main_context=main_context,
                personalization_enabled=main_context.personalization_enabled,
                _owner_nonce=self._nonce,
            )
            self._prepared = prepared
            return prepared
        finally:
            self._untrack_current_task()

    def bind_authorized_context(self, prepared: PreparedDualPathContext) -> None:
        if (
            self.state is not RequestSessionState.PREPARING
            or self._prepared is None
            or prepared is not self._prepared
            or prepared._owner_nonce is not self._nonce
            or prepared.run_id != self.request.run_id
            or prepared.request_fingerprint != self.request_fingerprint
            or prepared.main_context.personalization_enabled
            is not prepared.personalization_enabled
            or self._bound is not None
        ):
            raise RuntimeError("dual_path_binding_mismatch")
        # The builder is called only after async authorization facts are final; it must
        # retain this exact budget and return one runner binding for this request.
        self._factory._bind_authorized(self, prepared)
        self._bound = prepared
        self.state = RequestSessionState.PREPARED

    def register_release_revoker(self, callback: Callable[[], None]) -> None:
        if not callable(callback) or self._release_revoke is not None:
            raise RuntimeError("dual_path_binding_mismatch")
        self._release_revoke = callback

    async def run(self, *, on_step: Callable[[Any], None]) -> object:
        if self.state is not RequestSessionState.PREPARED or self._bound is None:
            raise RuntimeError("dual_path_binding_mismatch")
        if self._run_started:
            raise RuntimeError("dual_path_settler_already_handed_off")
        self._run_started = True
        self.state = RequestSessionState.RUNNING
        self._track_current_task()
        self._on_step_callback = on_step
        try:
            result = await self._factory._runner(self, self._bound, on_step)
            self._record_release_records(result)
            self._domain_result = result
            self.state = RequestSessionState.RELEASED
            return result
        except asyncio.CancelledError:
            self.close_budget()
            raise
        finally:
            self._on_step_callback = None
            self._untrack_current_task()

    async def aclose(
        self,
        reason: TerminalReason,
        timeout_seconds: float,
    ) -> RequestCloseReport:
        if reason not in {
            "completed", "internal_deadline", "external_cancel", "runtime_error",
            "publish_failed", "application_shutdown",
        }:
            raise ValueError("terminal_reason_invalid")
        if self._close_in_progress:
            return RequestCloseReport(
                complete=False,
                reason=self._close_reason or reason,
                active_owned_tasks=self.active_owned_tasks,
                request_resources_closed=self._request_resources_closed,
                timed_out=True,
            )
        self._close_in_progress = True
        try:
            return await self._aclose_impl(reason, timeout_seconds)
        finally:
            self._close_in_progress = False

    async def _aclose_impl(
        self,
        reason: TerminalReason,
        timeout_seconds: float,
    ) -> RequestCloseReport:
        timeout = max(0.0, float(timeout_seconds))
        if self.state is RequestSessionState.CLOSED:
            return RequestCloseReport(True, self._close_reason or reason, 0, True, False)
        self._close_reason = self._close_reason or reason
        self.state = RequestSessionState.TERMINATING
        self.close_budget()
        if self._close_reason != "completed":
            self.revoke_release()
        timed_out = False
        deadline = time.monotonic() + timeout
        current = asyncio.current_task()
        pending = [task for task in self._owned_tasks if task is not current and not task.done()]
        for task in pending:
            task.cancel()
        if pending:
            _, still_pending = await asyncio.wait(
                pending, timeout=max(0.0, deadline - time.monotonic())
            )
            timed_out = bool(still_pending)
        if not timed_out and not self._request_resources_closed:
            if self._close_task is None or (
                self._close_task.done()
                and (self._close_task.cancelled() or self._close_task.exception() is not None)
            ):
                self._close_task = asyncio.create_task(
                    self._close_request_resources(deadline=deadline),
                    name=f"dual-path-request-close-{self.request.request_id}",
                )
                self._close_control_tasks.add(self._close_task)
                self._close_task.add_done_callback(self._reap_owned_task)
            remaining = max(0.0, deadline - time.monotonic())
            done, _ = await asyncio.wait({self._close_task}, timeout=remaining)
            if done:
                if not self._close_task.cancelled() and self._close_task.exception() is None:
                    self._request_resources_closed = True
                else:
                    self._factory._diagnose("request_resource_close_failed")
            else:
                # Resource close is control work, not the caller's work. Let it
                # finish late under its existing ownership instead of cancelling
                # the close coordinator (which can cancel its waiter).
                timed_out = True
        active = self.active_owned_tasks
        complete = active == 0 and self._request_resources_closed
        if complete:
            self.state = RequestSessionState.CLOSED
            self._factory._unregister(self)
        return RequestCloseReport(
            complete=complete,
            reason=self._close_reason,
            active_owned_tasks=active,
            request_resources_closed=self._request_resources_closed,
            timed_out=timed_out,
        )

    async def _close_request_resources(self, *, deadline: float) -> None:
        """Close each request-owned object once, continuing after individual faults."""
        failed = False
        blocked_dependents = False
        for name, resource in reversed(self._owned_resources):
            identity = id(resource)
            if identity in self._closed_resources:
                continue
            # The loop is itself responsible for cancelling/waiting its children.
            # Even when controller close observed a pending borrowed loop task, we
            # must still call loop.aclose before deciding whether to close clients.
            if blocked_dependents and name != "agent_loop":
                failed = True
                continue
            close = getattr(resource, "aclose", None)
            if not callable(close):
                close = getattr(resource, "close", None)
            if not callable(close):
                active = getattr(resource, "active_owned_tasks", 0)
                if type(active) is int and active > 0:
                    failed = True
                    blocked_dependents = True
                    self._factory._diagnose("request_resource_tasks_incomplete")
                else:
                    self._closed_resources.add(identity)
                continue
            try:
                if name in {"agent_loop", "revision_controller"}:
                    remaining = max(0.0, deadline - time.monotonic())
                    result = close(timeout_seconds=remaining)
                else:
                    result = close()
                if asyncio.iscoroutine(result):
                    await result
                active = getattr(resource, "active_owned_tasks", 0)
                if type(active) is int and active > 0:
                    failed = True
                    blocked_dependents = True
                    self._factory._diagnose("request_resource_tasks_incomplete")
                else:
                    self._closed_resources.add(identity)
            except asyncio.CancelledError:
                raise
            except Exception:
                failed = True
                self._factory._diagnose("request_resource_close_failed")
        active_owner_count = 0
        for name, resource in self._owned_resources:
            if name in {"revision_controller", "agent_loop"}:
                active_owner_count = max(
                    active_owner_count,
                    max(0, int(getattr(resource, "active_owned_tasks", 0))),
                )
        if active_owner_count > 0:
            blocked_dependents = True
        if not blocked_dependents:
            try:
                await self._factory._close_request_resources(self)
            except asyncio.CancelledError:
                raise
            except Exception:
                failed = True
                self._factory._diagnose("request_resource_close_failed")
        if failed:
            raise RuntimeError("request_resource_close_failed")

    def _reap_owned_task(self, task: asyncio.Task[Any]) -> None:
        self._close_control_tasks.discard(task)
        if task is not asyncio.current_task():
            self._owned_tasks.discard(task)
        if task.cancelled():
            return
        try:
            failure = task.exception()
        except Exception:
            failure = RuntimeError("request_task_result_unavailable")
        if task is self._close_task and failure is None:
            self._request_resources_closed = True
        if self._request_resources_closed and self.active_owned_tasks == 0:
            self.state = RequestSessionState.CLOSED
            self._factory._unregister(self)


class DualPathRequestFactory:
    """Lifespan 级工厂；活动会话登记唯一归工厂，所有依赖由闭包借用。"""

    def __init__(
        self,
        *,
        context_loader: Callable[[AgentRuntimeRequest], Awaitable[RuntimeContext]],
        runner: Callable[[DualPathRequestSession, PreparedDualPathContext, Callable[[Any], None]], Awaitable[object]],
        enabled: bool,
        initial_vision: Callable[[DualPathRequestSession, AgentRuntimeRequest], Awaitable[Any]] | None = None,
        bind_authorized: Callable[[DualPathRequestSession, PreparedDualPathContext], None] | None = None,
        close_request_resources: Callable[[DualPathRequestSession], Awaitable[None]] | None = None,
        max_runtime_seconds: float = DEFAULT_MAIN_RUNTIME_SECONDS,
        limits: RunBudgetLimits | None = None,
        verification_reserve: VerificationReserve | None = None,
        monotonic_clock: Callable[[], float] = time.monotonic,
        utc_now: Callable[[], datetime] = lambda: datetime.now(UTC),
    ) -> None:
        if not callable(context_loader) or not callable(runner):
            raise ValueError("dual_path_factory_dependencies_invalid")
        if enabled is not True:
            raise ValueError("dual_path_disabled")
        if type(max_runtime_seconds) not in (int, float) or max_runtime_seconds <= 0:
            raise ValueError("dual_path_factory_deadline_invalid")
        self._context_loader = context_loader
        self._runner = runner
        self._enabled = enabled
        self._initial_vision = initial_vision
        self._bind_authorized = bind_authorized or (lambda _session, _prepared: None)
        self._close_request_resources = close_request_resources or self._noop_close
        self._max_runtime_seconds = float(max_runtime_seconds)
        self._limits = limits or RunBudgetLimits()
        self._verification_reserve = verification_reserve or VerificationReserve()
        self._monotonic_clock = monotonic_clock
        self._utc_now = utc_now
        self._lock = threading.RLock()
        self._active: dict[Any, DualPathRequestSession] = {}
        self._accepting = True
        self._diagnostics: list[str] = []

    @staticmethod
    def request_fingerprint(request: AgentRuntimeRequest) -> tuple[Any, ...]:
        message = request.message
        continuation = request.continuation_context
        clarification = request.clarification_context
        return (
            request.run_id, request.request_id, request.answer_mode,
            None if message is None else (message.id, message.content),
            tuple((image.id, image.ordinal, image.sha256) for image in request.images),
            None if continuation is None else (
                continuation.source_run_id, continuation.source_message_id,
                continuation.answer_content, tuple(continuation.required_message_ids),
            ),
            None if clarification is None else (
                clarification.id, clarification.source_message_id,
                clarification.answer_content,
            ),
        )

    def begin(self, request: AgentRuntimeRequest) -> DualPathRequestSession:
        """同步登记唯一预算与收口归属；不执行任何外部 I/O。"""
        if type(request) is not AgentRuntimeRequest or not self._enabled:
            raise RuntimeError("dual_path_unavailable")
        now = self._utc_now()
        if now.tzinfo is None or now.utcoffset() is None:
            raise RuntimeError("deadline_reached")
        remaining = min(
            self._max_runtime_seconds,
            (request.deadline_at.astimezone(UTC) - now.astimezone(UTC)).total_seconds(),
        )
        if remaining <= 0:
            raise RuntimeError("deadline_reached")
        with self._lock:
            if not self._accepting:
                raise RuntimeError("dual_path_unavailable")
            if request.run_id in self._active:
                raise RuntimeError("dual_path_settler_already_handed_off")
            budget = RunBudget(
                deadline=self._monotonic_clock() + remaining,
                limits=self._limits,
                verification_reserve=self._verification_reserve,
                monotonic_clock=self._monotonic_clock,
            )
            session = DualPathRequestSession(factory=self, request=request, budget=budget)
            # 登记是最后一个不可失败步骤；之前对象均为本地构造且预算无需关闭。
            self._active[request.run_id] = session
            return session

    def session_for(
        self, run_id: Any, request: AgentRuntimeRequest | None = None
    ) -> DualPathRequestSession:
        with self._lock:
            session = self._active.get(run_id)
        if session is None or (
            request is not None
            and (
                type(request) is not AgentRuntimeRequest
                or self.request_fingerprint(request)
                != self.request_fingerprint(session.request)
            )
        ):
            raise RuntimeError("dual_path_binding_mismatch")
        return session

    def _unregister(self, session: DualPathRequestSession) -> None:
        with self._lock:
            if self._active.get(session.run_id) is session:
                del self._active[session.run_id]

    def _diagnose(self, code: str) -> None:
        with self._lock:
            self._diagnostics.append(code)
            del self._diagnostics[:-32]

    def diagnostics(self) -> tuple[str, ...]:
        with self._lock:
            return tuple(self._diagnostics)

    async def close(self, *, timeout_seconds: float) -> FactoryCloseReport:
        with self._lock:
            # Closing admission and snapshotting active owners are one atomic
            # transition with begin(); no session can slip in after the snapshot.
            self._accepting = False
            sessions = tuple(self._active.values())
        deadline = time.monotonic() + max(0.0, timeout_seconds)
        for session in sessions:
            remaining = max(0.0, deadline - time.monotonic())
            close_task = asyncio.create_task(
                session.aclose("application_shutdown", remaining)
            )
            session._close_control_tasks.add(close_task)
            close_task.add_done_callback(session._reap_owned_task)
            done, _ = await asyncio.wait({close_task}, timeout=remaining)
            if not done:
                self._diagnose("factory_close_timeout")
                # The coordinator remains separately registered until it exits;
                # never cancel the caller or conflate this task with business work.
            elif not close_task.cancelled():
                try:
                    close_task.result()
                except Exception:
                    self._diagnose("factory_close_failed")
        with self._lock:
            active = tuple(self._active.values())
        owned = sum(
            session.active_owned_tasks
            for session in active
        )
        return FactoryCloseReport(
            complete=not active and owned == 0,
            active_sessions=len(active),
            active_owned_tasks=owned,
            timed_out=bool(active),
        )

    @staticmethod
    async def _noop_close(_session: DualPathRequestSession) -> None:
        return None


@dataclass(slots=True)
class _BoundRun:
    """请求授权后一次性构造的真实运行对象。"""

    executor: Any = field(repr=False)
    clients: Any = field(repr=False)
    base_context: MainRuntimeContext = field(repr=False)
    loop: Any = field(default=None, repr=False)
    controller: Any = field(default=None, repr=False)


class RuntimeDualPathAssembly:
    """生产运行装配器；共享服务由 Runtime 借用，请求资源逐会话创建。"""

    def __init__(
        self,
        *,
        enabled: bool,
        snapshot: Any,
        sdk_client: Any,
        context_repository: Any,
        database_pool: Any,
        embedding_service: Any,
        memory_embedding_timeout_seconds: float,
        vision_service: Any | None,
        vision_loader: Any | None = None,
        image_access_http_client: Any | None = None,
        runtime_settings: Any,
    ) -> None:
        if enabled is not True:
            raise ValueError("dual_path_disabled")
        self._snapshot = snapshot
        self._sdk_client = sdk_client
        self._context_repository = context_repository
        self._database_pool = database_pool
        self._embedding_service = embedding_service
        self._embedding_timeout = memory_embedding_timeout_seconds
        self._vision_service = vision_service
        self._vision_loader = vision_loader
        self._image_access_http_client = image_access_http_client
        self._runtime_settings = runtime_settings

    def build_factory(self) -> DualPathRequestFactory:
        async def load_context(request: AgentRuntimeRequest) -> RuntimeContext:
            return await self._context_repository.load(request)

        async def initial_vision(session, request):
            if self._vision_service is None:
                raise RuntimeError("vision_dependency_unavailable")
            from agent.dual_path.model_config import CallVersionMetadata
            from agent.dual_path.model_transport import SingleShotModelTransport
            from agent.dual_path.runtime_adapters import MeasuredInitialVisionClient

            settings = self._snapshot.settings_for("vision")
            transport = SingleShotModelTransport(
                client=self._sdk_client, role="vision", settings=settings
            )
            versions = CallVersionMetadata(
                self._snapshot.versions.config_version,
                self._runtime_settings.vision_prompt_version,
                self._runtime_settings.vision_schema_version,
            )
            measured = MeasuredInitialVisionClient(
                transport=transport,
                settings=settings,
                versions=versions,
                budget=session.budget,
                image_dimensions=tuple((image.width, image.height) for image in request.images),
                prompt_version=self._runtime_settings.vision_prompt_version,
                on_settled=lambda fact: session.record_settled_tool_attempt(
                    fact,
                    vision_settings=settings,
                    vision_versions=versions,
                    vision_prompt_version=self._runtime_settings.vision_prompt_version,
                ),
                on_observation_failure=lambda: session._factory._diagnose(
                    "model_call_observation_incomplete"
                ),
            )
            return await self._vision_service.analyze(
                request, client_override=measured
            )

        def bind_authorized(session, prepared):
            from agent.dual_path.skills import RunSkillState
            from agent.dual_path.tool_executor import ReadOnlyToolExecutor, ToolDependencies
            from agent.dual_path.tool_types import (
                TrustedImageDirectory,
                TrustedImageReference,
                TrustedToolContext,
            )
            from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier
            from services.dual_path_runtime_bridge import (
                DualPathRunBinding,
                revoke_run_issued_bindings,
            )
            from agent.dual_path.runtime_adapters import (
                RuntimeMemoryEmbeddingDependency,
                build_run_role_clients,
            )

            request = session.request
            image_directory = None
            if request.images:
                if request.message is None:
                    # Main-mode contract should already require a message; keep
                    # the trusted tool boundary independently fail-closed.
                    raise RuntimeError("dual_path_binding_mismatch")
                image_directory = TrustedImageDirectory(
                    user_id=request.user.id,
                    conversation_id=request.conversation.id,
                    run_id=request.run_id,
                    request_id=request.request_id,
                    # Access grants are scoped to the current run's user message.
                    # Historical clarification identity remains in the request
                    # context for source reconstruction, never as access identity.
                    source_message=request.message.id,
                    images=tuple(
                        TrustedImageReference(
                            image_id=uuid.UUID(image.id),
                            ordinal=image.ordinal,
                            mime_type=image.mime_type,
                            size_bytes=image.size_bytes,
                            width=image.width,
                            height=image.height,
                            sha256=image.sha256,
                        )
                        for image in request.images
                    ),
                )
            tool_context = TrustedToolContext(
                user_id=request.user.id,
                conversation_id=request.conversation.id,
                run_id=request.run_id,
                request_id=request.request_id,
                personalization_enabled=prepared.personalization_enabled,
                memory_search_mode=request.memory_search_mode,
                subject=request.conversation.subject,
                education_stage=request.conversation.education_stage,
                authorized_course_ids=frozenset(),
                images=image_directory,
            )
            skill_state = RunSkillState(
                run_id=request.run_id,
                path="agent" if request.answer_mode == "deep" else "simple_workflow",
            )
            session.register_owned_resource("run_skill_state", skill_state)
            embedding = (
                None
                if self._embedding_service is None
                else RuntimeMemoryEmbeddingDependency(
                    self._embedding_service,
                    timeout_seconds=self._embedding_timeout,
                )
            )
            image_access_provider = None
            image_downloader = None
            image_vision_dependency = None
            image_token_estimator = None
            settlement_observer = session.record_settled_tool_attempt
            if (
                getattr(self._runtime_settings, "internal_api_base_url", None) is not None
                and self._image_access_http_client is not None
                and self._vision_loader is not None
            ):
                from agent.dual_path.image_observation import (
                    ConservativeImageTokenEstimator,
                    HttpImageAccessProvider,
                    OBSERVATION_PROMPT_VERSION,
                    VisionLoaderDownloader,
                )
                from agent.dual_path.model_config import CallVersionMetadata
                from agent.dual_path.model_transport import (
                    SingleShotModelTransport,
                    VisionModelBridge,
                )

                vision_settings = self._snapshot.settings_for("vision")
                vision_versions = CallVersionMetadata(
                    self._snapshot.versions.config_version,
                    self._runtime_settings.vision_prompt_version,
                    self._runtime_settings.vision_schema_version,
                )
                image_access_provider = HttpImageAccessProvider(
                    client=self._image_access_http_client,
                    base_url=self._runtime_settings.internal_api_base_url,
                    shared_secret=self._runtime_settings.shared_secret.get_secret_value(),
                )
                image_downloader = VisionLoaderDownloader(loader=self._vision_loader)
                image_vision_dependency = VisionModelBridge(
                    transport=SingleShotModelTransport(
                        client=self._sdk_client,
                        role="vision",
                        settings=vision_settings,
                    ),
                    settings=vision_settings,
                )
                image_token_estimator = ConservativeImageTokenEstimator()

                def settlement_observer(fact):
                    session.record_settled_tool_attempt(
                        fact,
                        vision_settings=vision_settings,
                        vision_versions=vision_versions,
                        vision_prompt_version=self._runtime_settings.vision_prompt_version,
                        image_observation_prompt_version=OBSERVATION_PROMPT_VERSION,
                    )

            executor = ReadOnlyToolExecutor(
                context=tool_context,
                budget=session.budget,
                dependencies=ToolDependencies(
                    memory_pool=self._database_pool,
                    embedding_dependency=embedding,
                    course_search_dependency=None,
                    calculation_verifier=SympyCalculationStepVerifier(),
                    skill_state=skill_state,
                    image_access_provider=image_access_provider,
                    image_downloader=image_downloader,
                    image_vision_dependency=image_vision_dependency,
                    image_token_estimator=image_token_estimator,
                ),
                on_action=session.observe_tool_action,
                settlement_observer=settlement_observer,
            )
            session.register_owned_resource("tool_executor", executor)
            clients = build_run_role_clients(
                sdk_client=self._sdk_client,
                run_id=request.run_id,
                budget=session.budget,
                executor=executor,
                base_snapshot=self._snapshot,
            )
            for role, client in clients.clients.items():
                session.register_owned_resource(f"role_client_{role}", client)
            runtime_objects = _BoundRun(
                executor=executor,
                clients=clients,
                base_context=prepared.main_context,
            )
            binding = DualPathRunBinding(
                run_id=request.run_id,
                answer_mode=request.answer_mode,
                budget=session.budget,
                executor=executor,
            )
            session.bind_run_objects(
                binding=binding,
                release_revoker=lambda: revoke_run_issued_bindings(
                    run_id=request.run_id,
                    budget=session.budget,
                    executor=executor,
                ),
                runtime_objects=runtime_objects,
            )

        async def run_domain(session, prepared, on_step):
            return await self._run_domain(session, prepared, on_step)

        async def close_request(session):
            # Explicit callback remains for compatibility; resource ownership is
            # performed by the session and _BoundRun.close_request.
            return None

        return DualPathRequestFactory(
            context_loader=load_context,
            runner=run_domain,
            enabled=True,
            initial_vision=initial_vision if self._vision_service is not None else None,
            bind_authorized=bind_authorized,
            close_request_resources=close_request,
        )

    async def _run_domain(self, session, prepared, on_step):
        from agent.dual_path.agent_loop import AgentLoop
        from agent.dual_path.agent_loop_prompt import AGENT_LOOP_SYSTEM_PROMPT
        from agent.dual_path.checker_prompt import CHECKER_SYSTEM_PROMPT
        from agent.dual_path.classifier import ClarificationSelection, RouteSelection, select_execution_path
        from agent.dual_path.classifier_prompt import CLASSIFIER_SYSTEM_PROMPT
        from agent.dual_path.context_builder import (
            RoleContextRequest, build_role_context, previous_turn_reference,
        )
        from agent.dual_path.revision_controller import RevisionController
        from agent.dual_path.runtime_adapters import RunRoleClients
        from agent.dual_path.simple_workflow import (
            SIMPLE_WORKFLOW_SYSTEM_PROMPT,
            SimpleWorkflow,
            UpgradeResult,
        )

        objects = session.runtime_objects
        if not isinstance(objects, _BoundRun):
            raise RuntimeError("dual_path_binding_mismatch")
        request = session.request
        vision_result = session.initial_vision
        vision_analysis = None if vision_result is None else vision_result.analysis
        if vision_analysis is None and request.clarification_context is not None:
            vision_analysis = request.clarification_context.source_vision_analysis.analysis
        vision_state = None if vision_analysis is None else vision_analysis.status
        effective_question, required_ids = _effective_question(request, vision_analysis)
        main_context = prepared.main_context
        if not required_ids and request.message is not None and request.context_policy is not None:
            previous_id = previous_turn_reference(
                request.message.content,
                main_context.history,
                before_sequence=min(request.message.sequence_number, request.context_policy.before_sequence),
            )
            if previous_id is not None:
                required_ids = ((previous_id, None),)
        clients: RunRoleClients = objects.clients
        policy = self._snapshot.policy_for("solver")

        forced_evidence_ids: tuple[str, ...] = ()
        if request.memory_search_mode == "force":
            from agent.dual_path.types import ToolCallIntent
            from services.runtime_context_repository import (
                RuntimeRetrievalCandidate, RuntimeRetrievalCandidates,
            )
            from services.runtime_stream_service import RuntimeWorkflowExecutionError
            import json

            # Same executor: ownership/subject/stage/personalization gates and
            # embedding settlement remain authoritative. Never search outside
            # the budget or treat an unavailable forced search as an empty hit.
            observation = await objects.executor.execute(ToolCallIntent(
                tool_name="memory_search", arguments={"query": effective_question, "limit": 5},
            ), purpose="work")
            if observation.status != "ok" or observation.evidence_id is None:
                raise RuntimeWorkflowExecutionError(
                    code="memory_search_unavailable", safe_message="学习记忆检索暂时不可用，请重试", retryable=True,
                )
            evidence = await objects.executor.read_evidence(observation.evidence_id)
            payload = json.loads(evidence.payload_json)
            candidates = tuple(RuntimeRetrievalCandidate(
                kind=item["memory_type"], id=uuid.UUID(item["memory_id"]),
                content=item["summary"], score=item["relevance"],
                source_id=None if item["source_id"] is None else uuid.UUID(item["source_id"]),
            ) for item in payload["candidates"])
            main_context = replace(main_context, retrieval_candidates=RuntimeRetrievalCandidates(items=candidates))
            forced_evidence_ids = (observation.evidence_id,)

        def role_request(role, prompt, *, required=(), include_overview=False):
            return RoleContextRequest(
                role=role,
                policy=self._snapshot.policy_for(role),
                system_prompt=prompt,
                effective_question=effective_question,
                context=main_context,
                vision_state=vision_state,
                required_conditions=tuple(required),
                required_message_ids=required_ids,
                pin_required=role == "solver",
                include_overview=include_overview,
                selected_evidence_ids=forced_evidence_ids if role in {"simple_generator", "solver"} else (),
                include_forced_memory=role == "classifier" and request.memory_search_mode == "force",
            )

        mode = request.answer_mode
        if mode in {"auto", "concise"}:
            classifier_request = role_request("classifier", CLASSIFIER_SYSTEM_PROMPT)
            classifier_context = await build_role_context(
                request=classifier_request, executor=objects.executor
            )
            on_step(_DomainStageFact("classifier", "classifying", "started"))
            try:
                selection = await select_execution_path(
                    mode=mode,
                    has_images=bool(request.images or request.clarification_context),
                    vision_state=vision_state,
                    context=classifier_context,
                    client=clients.clients["classifier"],
                    source_request=classifier_request,
                )
            except asyncio.CancelledError:
                raise
            except Exception:
                on_step(_DomainStageFact("classifier", "classifying", "failed"))
                raise
            on_step(_DomainStageFact("classifier", "classifying", "succeeded"))
            if isinstance(selection, ClarificationSelection):
                return SimpleWorkflow.release_classifier_clarification(
                    selection=selection,
                    context=classifier_context,
                    source_request=classifier_request,
                    mode=mode,
                    run_id=request.run_id,
                    budget=session.budget,
                    executor=objects.executor,
                    model_client=clients.clients["classifier"],
                )
        else:
            selection = await select_execution_path(
                mode=mode,
                has_images=bool(request.images or request.clarification_context),
                vision_state=vision_state,
            )

        if not isinstance(selection, RouteSelection):
            raise RuntimeError("dual_path_route_invalid")
        # Classification is a real call in this same run. The domain release may
        # freeze only the later simple/solver/checker segment, so retain the exact
        # classifier record here for the bridge's complete mixed-version summary.
        for record in selection.records:
            session.record_call(record)
        if selection.path == "simple_workflow":
            workflow = SimpleWorkflow(
                mode=mode,
                selection=selection,
                has_image=bool(request.images or request.clarification_context),
                vision_state=vision_state,
                context_request=role_request("simple_generator", SIMPLE_WORKFLOW_SYSTEM_PROMPT),
                run_id=request.run_id,
                budget=session.budget,
                executor=objects.executor,
                model_client=clients.clients["simple_generator"],
                on_stage_fact=lambda role, stage, status: on_step(
                    _DomainStageFact(role, stage, status)
                ),
            )
            on_step(_DomainStageFact("simple_generator", "generating_candidate", "started"))
            try:
                result = await workflow.run()
            except asyncio.CancelledError:
                raise
            except Exception:
                on_step(_DomainStageFact("simple_generator", "generating_candidate", "failed"))
                raise
            on_step(_DomainStageFact("simple_generator", "generating_candidate", "succeeded"))
            if not isinstance(result, UpgradeResult):
                return result
            loop = AgentLoop.from_upgrade(
                handoff=result.handoff,
                model_client=clients.clients["solver"],
                solver_policy=policy,
            )
            session.register_owned_resource("agent_loop", loop)
            controller = RevisionController(
                loop=loop,
                checker_client=clients.clients["checker"],
                mode=mode,
                policy=policy,
                checker_policy=self._snapshot.policy_for("checker"),
                upgraded_from_simple=True,
                on_stage_fact=lambda role, stage, status: on_step(
                    _DomainStageFact(role, stage, status)
                ),
            )
            session.register_owned_resource("revision_controller", controller)
            objects.loop = loop
            objects.controller = controller
            result = await controller.run()
            return result

        solver_request = role_request("solver", AGENT_LOOP_SYSTEM_PROMPT)
        loop = AgentLoop.for_route(
            mode=mode,
            selection=selection,
            has_image=bool(request.images or request.clarification_context),
            vision_state=vision_state,
            context_request=solver_request,
            run_id=request.run_id,
            budget=session.budget,
            executor=objects.executor,
            model_client=clients.clients["solver"],
        )
        session.register_owned_resource("agent_loop", loop)
        controller = RevisionController(
            loop=loop,
            checker_client=clients.clients["checker"],
            mode=mode,
            policy=policy,
            checker_policy=self._snapshot.policy_for("checker"),
            on_stage_fact=lambda role, stage, status: on_step(
                _DomainStageFact(role, stage, status)
            ),
        )
        session.register_owned_resource("revision_controller", controller)
        objects.loop = loop
        objects.controller = controller
        result = await controller.run()
        return result


@dataclass(frozen=True, slots=True)
class _DomainStageFact:
    is_domain_stage_fact: bool
    stage: str
    role: str
    status: str

    def __init__(self, role: str, stage: str, status: str) -> None:
        object.__setattr__(self, "is_domain_stage_fact", True)
        object.__setattr__(self, "role", role)
        object.__setattr__(self, "stage", stage)
        object.__setattr__(self, "status", status)


def _effective_question(request: AgentRuntimeRequest, vision_analysis: Any) -> tuple[str, tuple[tuple[uuid.UUID, int | None], ...]]:
    """保留原题、继续来源与初读结构化结果，不传递签名图片地址。"""
    parts: list[str] = []
    required_ids: list[tuple[uuid.UUID, int | None]] = []
    continuation = request.continuation_context
    clarification = request.clarification_context
    if continuation is not None:
        parts.extend((continuation.source_question_content, continuation.clarification_question, continuation.answer_content))
        required_ids.append((uuid.UUID(str(continuation.source_message_id)), None))
        required_ids.extend((uuid.UUID(str(item)), None) for item in continuation.required_message_ids)
    elif clarification is not None:
        parts.extend((clarification.source_question_content, clarification.clarification_question, clarification.answer_content))
        required_ids.append((uuid.UUID(str(clarification.source_message_id)), None))
        if vision_analysis is not None:
            parts.append(vision_analysis.model_dump_json(exclude_none=True))
    elif request.message is not None:
        parts.append(request.message.content)
    if vision_analysis is not None and clarification is None:
        parts.append(vision_analysis.model_dump_json(exclude_none=True))
    return "\n\n".join(part for part in parts if part), tuple(dict.fromkeys(required_ids))
