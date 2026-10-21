"""任务 2：单次运行共享预算与调用计量台账。

范围与承诺：
- 台账方法全部同步且无 await 点：先完成全部条件检查再一次性修改登记记录，
  只承诺同一事件循环内的一致性，不承诺线程安全；锁与跨线程调度不在本卡范围。
- 凭据操作一律以内部登记记录为准：调用方凭据的 kind / reserved_tokens 只用于
  与记录核对，不一致即拒绝且台账不变。
- 不读取环境与配置，不接触正文、模型输出或真实模型；上限与截止点均由调用方显式传入。
- 组合预留（模型型工具）一次原子预留模型、工具与 token，但工具与模型分别确认
  真实开始边界；内部模型复用该次预留下的模型凭据，不得另行申请与重复计数。
- 实际结算使“已计入 token + 其余在途预留”超过总上限时，锁定后续准入并释放未开始
  预留；已开始请求仍可结算一次，永不重新开放（后续低用量结算也不复位）。
"""
from __future__ import annotations

import math
import time
from dataclasses import dataclass, field
from typing import Callable, Literal

from agent.dual_path.usage import (
    ModelTokenEstimate,
    ReportedModelUsage,
    TokenCharge,
    settle_model_tokens,
)

DEFAULT_SOLVER_TURN_LIMIT = 12
DEFAULT_MODEL_REQUEST_LIMIT = 18
DEFAULT_TOOL_CALL_LIMIT = 20
DEFAULT_VERIFICATION_TURN_LIMIT = 3
DEFAULT_TOTAL_TOKEN_LIMIT = 200_000

BudgetPurpose = Literal["work", "verification"]
BudgetCloseReason = Literal["closed", "token_overdrawn"]
_CredentialBoundary = Literal["model", "tool"]

BUDGET_ERROR_CODES: tuple[str, ...] = (
    "budget_closed",
    "token_overdrawn",
    "deadline_reached",
    "solver_turn_limit_reached",
    "model_request_limit_reached",
    "tool_call_limit_reached",
    "verification_limit_reached",
    "token_limit_reached",
    "verification_reserve_protected",
    "verification_reserve_decrease_rejected",
    "verification_reserve_unavailable",
    "credential_budget_mismatch",
    "unknown_credential",
    "credential_kind_mismatch",
    "credential_record_mismatch",
    "credential_state_conflict",
    "contradictory_settlement",
)


class RunBudgetError(RuntimeError):
    """台账固定错误：只携带错误码与安全中文消息，不含正文或凭据细节。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


def _require_non_negative_int(value: object, message: str) -> int:
    if type(value) is not int or value < 0:
        raise ValueError(message)
    return value


@dataclass(frozen=True)
class VerificationReserve:
    """下一次核查的最低模型、工具与 token 保护量（总上限内的保留部分）。"""

    model_requests: int = 1
    tool_calls: int = 1
    tokens: int = 40_000

    def __post_init__(self) -> None:
        _require_non_negative_int(self.model_requests, "核查保护模型请求数必须是非负整数")
        _require_non_negative_int(self.tool_calls, "核查保护工具调用数必须是非负整数")
        _require_non_negative_int(self.tokens, "核查保护 token 数必须是非负整数")


@dataclass(frozen=True)
class RunBudgetLimits:
    """单次运行的冻结上限；不读取环境。"""

    max_solver_turns: int = DEFAULT_SOLVER_TURN_LIMIT
    max_model_requests: int = DEFAULT_MODEL_REQUEST_LIMIT
    max_tool_calls: int = DEFAULT_TOOL_CALL_LIMIT
    max_verification_turns: int = DEFAULT_VERIFICATION_TURN_LIMIT
    max_total_tokens: int = DEFAULT_TOTAL_TOKEN_LIMIT

    def __post_init__(self) -> None:
        _require_non_negative_int(self.max_solver_turns, "解题轮次上限必须是非负整数")
        _require_non_negative_int(self.max_model_requests, "模型请求上限必须是非负整数")
        _require_non_negative_int(self.max_tool_calls, "工具调用上限必须是非负整数")
        _require_non_negative_int(self.max_verification_turns, "核查轮次上限必须是非负整数")
        _require_non_negative_int(self.max_total_tokens, "累计 token 上限必须是非负整数")


@dataclass(frozen=True)
class ModelRequestReservation:
    """模型请求凭据：绑定预算实例与一次物理尝试。"""

    reservation_id: int
    kind: Literal["model_request"]
    reserved_tokens: int
    _owner_token: object = field(repr=False, compare=False)


@dataclass(frozen=True)
class ToolCallReservation:
    """工具调用凭据：绑定预算实例与一次工具执行。"""

    reservation_id: int
    kind: Literal["tool_call"]
    reserved_tokens: int
    _owner_token: object = field(repr=False, compare=False)


@dataclass(frozen=True)
class ModelToolReservation:
    """组合预留：模型型工具一次原子预留，两个组件凭据分别确认开始边界。"""

    reservation_id: int
    tool: ToolCallReservation
    model: ModelRequestReservation


@dataclass(frozen=True)
class RunBudgetSnapshot:
    """台账快照：只有数字与受控标签；冻结且不暴露可变内部集合。"""

    solver_turns_started: int
    model_requests_started: int
    tool_calls_started: int
    verification_turns_started: int
    model_requests_reserved: int
    tool_calls_reserved: int
    charged_tokens: int
    in_flight_tokens: int
    verification_reserve: VerificationReserve
    seconds_remaining: float
    closed_reason: BudgetCloseReason | None

    @property
    def is_closed(self) -> bool:
        return self.closed_reason is not None


_UNSET = object()


@dataclass
class _AttemptRecord:
    """内部登记记录：由预算实例独占，任何凭据操作都以本记录为准。"""

    reservation_id: int
    attempt_kind: Literal["model_request", "tool_call", "model_tool"]
    model_boundary: Literal["reserved", "started", "settled", "released"] | None
    tool_boundary: Literal["reserved", "started", "released"] | None
    model_reserved_tokens: int
    settle_usage: object = _UNSET
    settle_charge: TokenCharge | None = None


class RunBudget:
    """单次运行的共享预算台账；由解题、核查、工具与上下文层共同使用一个实例。"""

    def __init__(
        self,
        *,
        deadline: float,
        limits: RunBudgetLimits | None = None,
        verification_reserve: VerificationReserve | None = None,
        monotonic_clock: Callable[[], float] = time.monotonic,
    ) -> None:
        if (
            isinstance(deadline, bool)
            or not isinstance(deadline, (int, float))
            or not math.isfinite(float(deadline))
        ):
            raise ValueError("运行截止时间必须是有限数值")
        if not callable(monotonic_clock):
            raise ValueError("单调时钟必须可调用")
        if limits is not None and not isinstance(limits, RunBudgetLimits):
            raise ValueError("预算上限类型无效")
        if verification_reserve is not None and not isinstance(
            verification_reserve, VerificationReserve
        ):
            raise ValueError("核查保护量类型无效")
        chosen_limits = RunBudgetLimits() if limits is None else limits
        chosen_reserve = VerificationReserve() if verification_reserve is None else verification_reserve
        if (
            chosen_reserve.model_requests > chosen_limits.max_model_requests
            or chosen_reserve.tool_calls > chosen_limits.max_tool_calls
            or chosen_reserve.tokens > chosen_limits.max_total_tokens
        ):
            raise ValueError("核查保护量不得超过预算总上限")
        self._limits = chosen_limits
        self._reserve = chosen_reserve
        self._deadline = float(deadline)
        self._clock = monotonic_clock
        self._solver_turns_started = 0
        self._model_requests_started = 0
        self._tool_calls_started = 0
        self._verification_turns_started = 0
        self._charged_tokens = 0
        self._attempts: dict[int, _AttemptRecord] = {}
        self._next_reservation_id = 1
        self._owner_token = object()
        self._closed_reason: BudgetCloseReason | None = None

    # ------------------------------------------------------------------
    # 预留
    # ------------------------------------------------------------------

    def reserve_model_request(
        self, *, purpose: BudgetPurpose, estimate: ModelTokenEstimate
    ) -> ModelRequestReservation:
        self._require_open()
        self._require_time()
        chosen_purpose = self._require_purpose(purpose)
        estimate = self._require_estimate(estimate)
        self._check_capacity(
            tokens=estimate.total_reserved_tokens,
            model_units=1,
            tool_units=0,
            purpose=chosen_purpose,
        )
        record = self._register_attempt(
            "model_request", model_tokens=estimate.total_reserved_tokens, with_tool=False
        )
        return ModelRequestReservation(
            reservation_id=record.reservation_id,
            kind="model_request",
            reserved_tokens=record.model_reserved_tokens,
            _owner_token=self._owner_token,
        )

    def reserve_tool_call(self, *, purpose: BudgetPurpose) -> ToolCallReservation:
        self._require_open()
        self._require_time()
        chosen_purpose = self._require_purpose(purpose)
        self._check_capacity(tokens=0, model_units=0, tool_units=1, purpose=chosen_purpose)
        record = self._register_attempt("tool_call", model_tokens=0, with_tool=True)
        return ToolCallReservation(
            reservation_id=record.reservation_id,
            kind="tool_call",
            reserved_tokens=0,
            _owner_token=self._owner_token,
        )

    def reserve_model_tool_call(
        self, *, purpose: BudgetPurpose, estimate: ModelTokenEstimate
    ) -> ModelToolReservation:
        """模型型工具：模型、工具与 token 一次原子预留，任一条件不满足则整体不落地。"""
        self._require_open()
        self._require_time()
        chosen_purpose = self._require_purpose(purpose)
        estimate = self._require_estimate(estimate)
        self._check_capacity(
            tokens=estimate.total_reserved_tokens,
            model_units=1,
            tool_units=1,
            purpose=chosen_purpose,
        )
        record = self._register_attempt(
            "model_tool", model_tokens=estimate.total_reserved_tokens, with_tool=True
        )
        return ModelToolReservation(
            reservation_id=record.reservation_id,
            tool=ToolCallReservation(
                reservation_id=record.reservation_id,
                kind="tool_call",
                reserved_tokens=0,
                _owner_token=self._owner_token,
            ),
            model=ModelRequestReservation(
                reservation_id=record.reservation_id,
                kind="model_request",
                reserved_tokens=record.model_reserved_tokens,
                _owner_token=self._owner_token,
            ),
        )

    # ------------------------------------------------------------------
    # 确认（可信调用边界）、释放与结算
    # ------------------------------------------------------------------

    def confirm(self, reservation: object) -> None:
        """可信边界确认：重复确认幂等；过期/关闭时退还未发送预留并以固定码拒绝。"""
        record, boundary = self._resolve(reservation)
        state = record.model_boundary if boundary == "model" else record.tool_boundary
        if state == "started":
            return
        if self._closed_reason == "token_overdrawn":
            raise RunBudgetError("运行预算已因 token 超限锁定，禁止未发送确认", code="token_overdrawn")
        if self._closed_reason == "closed":
            raise RunBudgetError("运行预算已关闭，禁止未发送确认", code="budget_closed")
        if state != "reserved":
            raise RunBudgetError("凭据当前状态不允许确认", code="credential_state_conflict")
        if self._now() >= self._deadline:
            self._set_boundary_state(record, boundary, "released")
            raise RunBudgetError("已到达运行截止时间", code="deadline_reached")
        self._set_boundary_state(record, boundary, "started")
        if boundary == "model":
            self._model_requests_started += 1
        else:
            self._tool_calls_started += 1

    def release(self, reservation: object) -> None:
        """退还尚未发出的预留；重复释放幂等，已开始的凭据不允许释放。"""
        record, boundary = self._resolve(reservation)
        state = record.model_boundary if boundary == "model" else record.tool_boundary
        if state == "released":
            return
        if state != "reserved":
            raise RunBudgetError("凭据当前状态不允许释放", code="credential_state_conflict")
        self._set_boundary_state(record, boundary, "released")

    def settle_model_request(
        self, reservation: object, usage: ReportedModelUsage | None
    ) -> TokenCharge:
        """结算已开始的模型边界；同参结算幂等，矛盾结算与未开始结算固定码拒绝。"""
        record, boundary = self._resolve(reservation)
        if boundary != "model":
            raise RunBudgetError("结算只接受模型预留凭据", code="credential_kind_mismatch")
        if usage is not None and not isinstance(usage, ReportedModelUsage):
            raise ValueError("用量报告类型无效")
        state = record.model_boundary
        if state == "settled":
            if record.settle_usage is not _UNSET and record.settle_usage == usage:
                assert record.settle_charge is not None
                return record.settle_charge
            raise RunBudgetError("同一凭据的结算内容前后矛盾", code="contradictory_settlement")
        if state != "started":
            raise RunBudgetError("凭据当前状态不允许结算", code="credential_state_conflict")
        charge = settle_model_tokens(reserved_tokens=record.model_reserved_tokens, usage=usage)
        record.model_boundary = "settled"
        record.settle_usage = usage
        record.settle_charge = charge
        self._charged_tokens += charge.charged_tokens
        if self._charged_tokens + self._in_flight_tokens() > self._limits.max_total_tokens:
            self._enter_token_overdrawn()
        return charge

    # ------------------------------------------------------------------
    # 逻辑轮次
    # ------------------------------------------------------------------

    def begin_solver_turn(self) -> None:
        self._require_open()
        self._require_time()
        if self._solver_turns_started + 1 > self._limits.max_solver_turns:
            raise RunBudgetError("解题轮次已达上限", code="solver_turn_limit_reached")
        self._solver_turns_started += 1

    def begin_verification_turn(self) -> None:
        self._require_open()
        self._require_time()
        if self._verification_turns_started + 1 > self._limits.max_verification_turns:
            raise RunBudgetError("核查轮次已达上限", code="verification_limit_reached")
        self._verification_turns_started += 1

    # ------------------------------------------------------------------
    # 核查保护上调、快照与关闭
    # ------------------------------------------------------------------

    def raise_verification_reserve(self, *, reserve: VerificationReserve) -> VerificationReserve:
        """在同一预算对象内上调查核保护量；只允许提高或保持，失败时状态不变。

        与当前完全相同的保护值是幂等空操作：直接返回且不检查剩余额度。
        """
        self._require_open()
        if not isinstance(reserve, VerificationReserve):
            raise ValueError("核查保护量类型无效")
        current = self._reserve
        if (
            reserve.model_requests == current.model_requests
            and reserve.tool_calls == current.tool_calls
            and reserve.tokens == current.tokens
        ):
            return current
        if (
            reserve.model_requests < current.model_requests
            or reserve.tool_calls < current.tool_calls
            or reserve.tokens < current.tokens
        ):
            raise RunBudgetError(
                "核查保护量只允许提高或保持", code="verification_reserve_decrease_rejected"
            )
        if (
            self._limits.max_model_requests
            - self._model_requests_started
            - self._inflight_model_reserved()
            < reserve.model_requests
            or self._limits.max_tool_calls
            - self._tool_calls_started
            - self._inflight_tool_reserved()
            < reserve.tool_calls
            or self._limits.max_total_tokens
            - self._charged_tokens
            - self._in_flight_tokens()
            < reserve.tokens
        ):
            raise RunBudgetError(
                "剩余额度不足以支持该核查保护量", code="verification_reserve_unavailable"
            )
        self._reserve = reserve
        return reserve

    @property
    def remaining_tokens(self) -> int:
        """Uncommitted capacity; reading does not reserve or settle anything."""
        return max(0, self._limits.max_total_tokens - self._charged_tokens - self._in_flight_tokens())

    def snapshot(self) -> RunBudgetSnapshot:
        return RunBudgetSnapshot(
            solver_turns_started=self._solver_turns_started,
            model_requests_started=self._model_requests_started,
            tool_calls_started=self._tool_calls_started,
            verification_turns_started=self._verification_turns_started,
            model_requests_reserved=self._inflight_model_reserved(),
            tool_calls_reserved=self._inflight_tool_reserved(),
            charged_tokens=self._charged_tokens,
            in_flight_tokens=self._in_flight_tokens(),
            verification_reserve=self._reserve,
            seconds_remaining=max(0.0, self._deadline - self._now()),
            closed_reason=self._closed_reason,
        )

    def close(self) -> None:
        """关闭预算：退还未开始预留、禁止新操作；保留首因，幂等。"""
        if self._closed_reason is None:
            self._closed_reason = "closed"
        self._release_unstarted()

    # ------------------------------------------------------------------
    # 内部：准入检查
    # ------------------------------------------------------------------

    def _check_capacity(
        self, *, tokens: int, model_units: int, tool_units: int, purpose: BudgetPurpose
    ) -> None:
        """准入统一检查：先硬上限，再按用途核对；普通工作统一核对三项核查保护。"""
        if model_units and (
            self._model_requests_started + self._inflight_model_reserved() + model_units
            > self._limits.max_model_requests
        ):
            raise RunBudgetError("模型请求已达上限", code="model_request_limit_reached")
        if tool_units and (
            self._tool_calls_started + self._inflight_tool_reserved() + tool_units
            > self._limits.max_tool_calls
        ):
            raise RunBudgetError("工具调用已达上限", code="tool_call_limit_reached")
        if tokens and (
            self._charged_tokens + self._in_flight_tokens() + tokens
            > self._limits.max_total_tokens
        ):
            raise RunBudgetError("累计 token 已达上限", code="token_limit_reached")
        if purpose == "work":
            self._check_work_protection(
                tokens=tokens, model_units=model_units, tool_units=tool_units
            )

    def _check_work_protection(
        self, *, tokens: int, model_units: int, tool_units: int
    ) -> None:
        """普通工作准入：按本次实际申请量核对三项剩余额度，任一低于对应保护量即整体拒绝。

        剩余量 = 上限 − 已消耗 − 在途预留 − 本次申请量；不消耗某资源的申请在该维度
        只扣除 0，因此只剩保护量的维度不会误伤其他资源的工作申请。核查用途不在此列：
        按真实剩余额度准入，既不赠送额度，也不重复扣减保护量。
        """
        if (
            self._limits.max_model_requests
            - self._model_requests_started
            - self._inflight_model_reserved()
            - model_units
            < self._reserve.model_requests
        ):
            raise RunBudgetError(
                "普通工作不得占用核查保护的模型请求额度", code="verification_reserve_protected"
            )
        if (
            self._limits.max_tool_calls
            - self._tool_calls_started
            - self._inflight_tool_reserved()
            - tool_units
            < self._reserve.tool_calls
        ):
            raise RunBudgetError(
                "普通工作不得占用核查保护的工具调用额度", code="verification_reserve_protected"
            )
        if (
            self._limits.max_total_tokens
            - self._charged_tokens
            - self._in_flight_tokens()
            - tokens
            < self._reserve.tokens
        ):
            raise RunBudgetError(
                "普通工作不得占用核查保护的 token 额度", code="verification_reserve_protected"
            )

    def _require_open(self) -> None:
        if self._closed_reason == "token_overdrawn":
            raise RunBudgetError("运行预算已因 token 超限锁定，禁止新的准入", code="token_overdrawn")
        if self._closed_reason == "closed":
            raise RunBudgetError("运行预算已关闭，禁止新的准入", code="budget_closed")

    def _require_time(self) -> None:
        if self._now() >= self._deadline:
            raise RunBudgetError("已到达运行截止时间", code="deadline_reached")

    @staticmethod
    def _require_purpose(purpose: object) -> BudgetPurpose:
        if purpose not in ("work", "verification"):
            raise ValueError("预算用途必须是 work 或 verification")
        return purpose  # type: ignore[return-value]

    @staticmethod
    def _require_estimate(estimate: object) -> ModelTokenEstimate:
        if not isinstance(estimate, ModelTokenEstimate):
            raise ValueError("模型预留估算类型无效")
        return estimate

    # ------------------------------------------------------------------
    # 内部：登记记录与凭据核对（记录为准，凭据字段仅用于核对）
    # ------------------------------------------------------------------

    def _register_attempt(
        self, attempt_kind: Literal["model_request", "tool_call", "model_tool"], *, model_tokens: int, with_tool: bool
    ) -> _AttemptRecord:
        reservation_id = self._next_reservation_id
        self._next_reservation_id += 1
        record = _AttemptRecord(
            reservation_id=reservation_id,
            attempt_kind=attempt_kind,
            model_boundary="reserved" if attempt_kind in ("model_request", "model_tool") else None,
            tool_boundary="reserved" if with_tool else None,
            model_reserved_tokens=model_tokens,
        )
        self._attempts[reservation_id] = record
        return record

    def _resolve(self, reservation: object) -> tuple[_AttemptRecord, _CredentialBoundary]:
        if isinstance(reservation, ModelRequestReservation):
            boundary: _CredentialBoundary = "model"
            expected_kind = "model_request"
        elif isinstance(reservation, ToolCallReservation):
            boundary = "tool"
            expected_kind = "tool_call"
        else:
            raise RunBudgetError("凭据类型无效", code="credential_kind_mismatch")
        if reservation._owner_token is not self._owner_token:
            raise RunBudgetError("凭据不属于本预算实例", code="credential_budget_mismatch")
        reservation_id = reservation.reservation_id
        if type(reservation_id) is not int or reservation_id < 1:
            raise RunBudgetError("凭据编号未知", code="unknown_credential")
        record = self._attempts.get(reservation_id)
        if record is None:
            raise RunBudgetError("凭据编号未知", code="unknown_credential")
        if reservation.kind != expected_kind:
            raise RunBudgetError("凭据类型与登记记录不符", code="credential_kind_mismatch")
        claimed_tokens = reservation.reserved_tokens
        if boundary == "model":
            if record.model_boundary is None:
                raise RunBudgetError("该尝试不包含模型边界", code="credential_kind_mismatch")
            if type(claimed_tokens) is not int or claimed_tokens != record.model_reserved_tokens:
                raise RunBudgetError("凭据字段与登记记录不符", code="credential_record_mismatch")
        else:
            if record.tool_boundary is None:
                raise RunBudgetError("该尝试不包含工具边界", code="credential_kind_mismatch")
            if type(claimed_tokens) is not int or claimed_tokens != 0:
                raise RunBudgetError("凭据字段与登记记录不符", code="credential_record_mismatch")
        return record, boundary

    def _set_boundary_state(
        self,
        record: _AttemptRecord,
        boundary: _CredentialBoundary,
        state: str,
    ) -> None:
        if boundary == "model":
            record.model_boundary = state  # type: ignore[assignment]
        else:
            record.tool_boundary = state  # type: ignore[assignment]

    # ------------------------------------------------------------------
    # 内部：派生计数与关闭/锁定
    # ------------------------------------------------------------------

    def _inflight_model_reserved(self) -> int:
        return sum(1 for record in self._attempts.values() if record.model_boundary == "reserved")

    def _inflight_tool_reserved(self) -> int:
        return sum(1 for record in self._attempts.values() if record.tool_boundary == "reserved")

    def _in_flight_tokens(self) -> int:
        return sum(
            record.model_reserved_tokens
            for record in self._attempts.values()
            if record.model_boundary in ("reserved", "started")
        )

    def _enter_token_overdrawn(self) -> None:
        if self._closed_reason is None:
            self._closed_reason = "token_overdrawn"
        self._release_unstarted()

    def _release_unstarted(self) -> None:
        for record in self._attempts.values():
            if record.model_boundary == "reserved":
                record.model_boundary = "released"
            if record.tool_boundary == "reserved":
                record.tool_boundary = "released"

    def _now(self) -> float:
        return float(self._clock())
