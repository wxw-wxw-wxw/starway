"""读图诊断白名单：仅阶段、编号、计数与结构错误，不接收原始正文。"""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from time import monotonic
from uuid import UUID

from pydantic import ValidationError

from core.logger import logger

MAX_DIAGNOSTIC_ISSUES = 8
MAX_DIAGNOSTIC_PATH = 8
_FIELDS = frozenset({
    "analysis", "schema_version", "status", "images", "id", "ordinal",
    "transcribed_text", "observations", "text", "evidence_source", "confidence",
    "region", "image_id", "x", "y", "width", "height", "quality_issues",
    "combined_problem_text", "cross_image_notes", "image_ids", "uncertainties",
    "description", "clarification_question", "reupload_reason", "request_id",
    "type", "model_name", "prompt_version", "persistence_schema_version", "repaired",
})
_ERROR_TYPES = frozenset({
    "missing", "extra_forbidden", "literal_error", "enum", "value_error",
    "string_type", "string_too_short", "string_too_long", "string_pattern_mismatch",
    "int_type", "int_parsing", "int_from_float", "float_type", "float_parsing",
    "finite_number", "greater_than", "greater_than_equal", "less_than",
    "less_than_equal", "tuple_type", "list_type", "dict_type", "model_type",
    "too_short", "too_long", "bool_type", "bool_parsing", "uuid_parsing",
})


def _safe_id(value: object) -> str:
    # 正式 Go 请求使用 UUID。非 UUID 不直接回显，防日志注入/伪装成编号的凭据。
    try:
        return str(UUID(str(value)))
    except (ValueError, TypeError, AttributeError):
        return "[non-uuid]"


def validation_details(error: ValidationError) -> dict[str, object]:
    errors = error.errors(include_input=False, include_context=False, include_url=False)
    issues: list[dict[str, object]] = []
    for item in errors[:MAX_DIAGNOSTIC_ISSUES]:
        location = item["loc"]
        # extra_forbidden 的最后一段是模型生成的任意键，即使恰好与已知字段
        # 重名也不回显。其余未知路径/自定义类型同样只给固定占位符。
        path = [
            part if type(part) is int and 0 <= part < 10000
            else part if isinstance(part, str) and part in _FIELDS
            else "[unknown]"
            for part in location[:MAX_DIAGNOSTIC_PATH]
        ]
        if (
            item["type"] == "extra_forbidden" and location
            and len(location) <= MAX_DIAGNOSTIC_PATH
        ):
            path[-1] = "[extra]"
        issues.append({
            "path": path,
            "type": item["type"] if item["type"] in _ERROR_TYPES else "validation_error",
            "path_truncated": len(location) > MAX_DIAGNOSTIC_PATH,
        })
    return {
        "issues": issues,
        "issue_count": len(errors),
        "issues_truncated": len(errors) > MAX_DIAGNOSTIC_ISSUES,
    }


@dataclass(slots=True)
class VisionDiagnostic:
    """每次 analyze 独立持有，绝不挂在共享 service 上。attempt 非计费次数。"""

    request_id: object
    run_id: object
    stage: str = "eligibility"
    attempt: int = 0
    started_at: float = field(default_factory=monotonic)

    def emit(self, event: str, *, warning: bool = False, **facts: object) -> None:
        payload = {
            "event": event,
            "request_id": _safe_id(self.request_id),
            "run_id": _safe_id(self.run_id),
            "stage": self.stage,
            "attempt": self.attempt,
            "elapsed_ms": max(0, int((monotonic() - self.started_at) * 1000)),
            **facts,
        }
        try:
            # 当前 sink 只输出 message；不能仅 bind(extra) 后丢失诊断字段。
            # 不使用 exception/opt(exception=...)，也不改全局日志格式。
            logger.log(
                "WARNING" if warning else "INFO", "vision_diagnostic {}",
                json.dumps(payload, ensure_ascii=True, separators=(",", ":")),
            )
        except Exception:
            # 观察失败不改变发布校验、重试次数、原始取消或业务异常。
            # stdout/stderr 都不可用时也不尝试输出可能含凭据的异常详情。
            pass
