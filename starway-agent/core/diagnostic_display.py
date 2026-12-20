"""Bounded, stdlib-only human views; structured diagnostic facts stay intact."""
from __future__ import annotations

from datetime import datetime, timedelta, timezone
import json
from uuid import UUID

DISPLAY_TIMEZONE = timezone(timedelta(hours=8))
MAX_DISPLAY_INPUT_BYTES = 8192
_VALIDATION_ERRORS = {
    "invalid_json": "JSON语法不合法", "missing_field": "缺少必填字段", "unexpected_field": "包含额外字段",
    "invalid_enum": "枚举或行动名称不合法", "invalid_type": "字段类型不符", "invalid_length": "长度或项数不符",
    "schema_mismatch": "其他结构约束不符", "validator_error": "校验器未接纳输出",
    "checker_approved_has_issues": "批准却携带具体问题", "checker_approved_has_clarification": "批准却携带补问",
    "checker_not_checked": "未核查却批准或退回", "checker_revision_missing_issues": "退回却没有具体问题",
    "checker_revision_has_clarification": "退回同时携带补问", "checker_clarification_missing": "缺少补问内容",
    "checker_clarification_has_issues": "补问同时携带具体问题",
}
_ROLES = {"classifier": "分类器", "simple_generator": "简化生成器", "solver": "求解器", "checker": "核查器", "system": "系统"}
_STAGES = {
    "classifying": "分类", "generating_candidate": "候选生成", "checking": "核查",
    "revising": "修正", "calculating": "计算工具", "retrieving": "检索工具",
    "observing_image": "读图工具", "draft_generation": "草稿生成",
    "deterministic_verification": "确定性核查", "semantic_verification": "语义核查",
    "revision": "修正", "rendering": "答案编排",
}
_STATUSES = {"started": "开始", "succeeded": "阶段结束", "failed": "失败", "skipped": "跳过", "not_run": "未执行"}
_FAILURES = {
    "unclassified": "尚未分类的错误", "model_output_truncated": "模型输出被截断",
    "evidence_reference_invalid": "候选引用了本次未授权的证据编号",
    "upgrade_path_unavailable": "简化路径升级入口不可用",
    "calculation_tool_failed": "数学核查未取得可用证据",
    "model_output_invalid": "模型输出未通过结构校验", "model_output_refused": "模型拒绝回答",
    "model_output_empty": "模型未返回正文", "model_output_shape_invalid": "模型响应形状异常",
    "model_output_finish_unknown": "模型结束原因未知", "model_attempt_timeout": "单次模型调用超时",
    "model_dependency_timeout": "模型依赖超时", "context_window_exceeded": "上下文超过限制",
    "model_transport_timeout": "模型传输超时", "model_transport_connection": "模型连接失败",
    "model_transport_rate_limited": "模型服务限流", "model_transport_server_error": "模型服务错误",
    "model_transport_authentication": "模型凭据未通过认证", "model_transport_permission": "模型权限不足",
    "model_transport_bad_request": "模型请求参数被拒绝", "model_transport_status": "模型响应状态异常",
    "model_transport_unavailable": "模型传输不可用", "model_message_unsupported": "模型消息结构不受支持",
    "dual_path_disabled": "双路径未启用", "version_metadata_missing": "缺少版本信息",
    "role_not_supported": "角色不受支持", "role_context_mismatch": "角色上下文不匹配",
    "role_purpose_mismatch": "角色用途不匹配", "validator_required": "缺少校验器",
    "client_binding_mismatch": "客户端绑定不匹配", "transport_settings_mismatch": "传输配置不匹配",
    "run_binding_closed": "运行绑定已关闭", "client_closed": "客户端已关闭",
    "json_requirement_invalid": "结构化输出要求无效", "message_shape_invalid": "消息形状无效",
}
_FINISH = {
    "stop": "正常结束", "length": "达到输出长度限制", "content_filter": "内容过滤",
    "refusal": "拒绝", "empty_content": "空正文", "shape_invalid": "响应形状异常",
    "tool_calls_unsupported": "不支持的工具调用", "unknown_finish_reason": "未知结束原因",
    "content_too_large": "正文超过接收上限", "content_encoding_invalid": "正文编码异常",
}
_ATTEMPTS = {"original": "原始调用", "technical_retry": "技术重试", "format_repair": "格式修复"}


def _label(labels: dict[str, str], value: object) -> str:
    return labels.get(value, "未知") if type(value) is str else "未知"


def _count(value: object) -> str:
    return f"{value:,}" if type(value) is int and 0 <= value <= 10**15 else "未知"


def _seconds(value: object) -> str:
    return f"{value / 1000:.2f}秒" if type(value) is int and 0 <= value <= 10**12 else "未知"


def _id(value: object) -> str:
    if type(value) is str and len(value) <= 36:
        try:
            return str(UUID(value))
        except ValueError:
            pass
    return "未知"


def _clock(value: object) -> str:
    if type(value) is str and len(value) <= 40:
        try:
            parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
            if parsed.tzinfo is not None:
                return parsed.astimezone(DISPLAY_TIMEZONE).strftime("%m-%d %H:%M:%S+08:00")
        except ValueError:
            pass
    return "时间未知"


def _header(payload: dict, category: str, timestamp: object) -> str:
    identity = _id(payload.get("run_id"))
    if identity == "未知":
        identity = _id(payload.get("request_id"))
    return f"{_clock(timestamp)} | {category} | 运行 {identity[:8]}"


def _stage(payload: dict, prefix: str = "") -> str:
    return (f"{_label(_ROLES, payload.get(prefix + 'role'))}/"
            f"{_label(_STAGES, payload.get(prefix + 'stage'))} · "
            f"{_label(_STATUSES, payload.get(prefix + 'status'))}")


def _render_answer(payload: dict) -> str:
    header = _header(payload, "AI", payload.get("timestamp"))
    elapsed = "累计 " + _seconds(payload.get("elapsed_ms"))
    event = payload.get("event")
    if event == "calculation_failure":
        reasons = {"input_rejected": "输入不符合受限契约", "execution_failed": "安全计算未完成",
                   "scope_unproven": "请求范围未能完整证明", "variable_ambiguous": "核查变量不唯一",
                   "verification_incomplete": "声明核查未完成"}
        operations = {"simplify": "化简", "differentiate": "求导", "integrate": "积分",
                      "definite_integral": "定积分", "limit": "极限", "solve": "解方程"}
        lines = [f"{header} | 计算核查未完成（不等于已证明答案错误） | {elapsed}"]
        items = payload.get("items")
        if type(items) is list:
            for item in items[:16]:
                if type(item) is not dict:
                    continue
                operation, reason = item.get("operation"), item.get("reason")
                if type(operation) is str and operation in operations and type(reason) is str and reason in reasons:
                    lines.append(f"  第 {_count(item.get('index'))} 项：{operations[operation]} · {reasons[reason]} ({reason})")
        if payload.get("replayed") is True:
            lines.append("  本次为既有结果复用，不是再次计算")
        return "\n".join(lines)
    if event == "dual_path_stage":
        suffix = "（不代表核查通过）" if payload.get("stage") == "checking" and payload.get("status") == "succeeded" else ""
        return f"{header} | #{_count(payload.get('seq'))} {_stage(payload)}{suffix} | {elapsed}"
    if event == "dual_path_failure":
        code = payload.get("failure_code")
        fixed_code = code if type(code) is str and code in _FAILURES else "unclassified"
        lines = [f"{header} | 运行失败：{_FAILURES[fixed_code]} ({fixed_code}) | {elapsed}"]
        lines.append("  最后模型观察：" + _stage(payload, "last_model_") + "；不是对根因的推断")
        lines.append("  最后通用步骤：" + _stage(payload, "last_observed_"))
        available = payload.get("attempt_records_available") is True
        lines.append("  仅本次失败操作：" + (_count(payload.get("attempt_records_count")) + " 条尝试记录" if available else "尝试记录未知（不是零调用）"))
        attempts = payload.get("attempts")
        if type(attempts) is list:
            for index, attempt in enumerate(attempts[:3], start=1):
                if type(attempt) is not dict:
                    continue
                amount = _count(attempt.get("charged_tokens"))
                source = _label({"provider_total": "供应商总量", "provider_components": "供应商分项", "conservative": "保守估算"}, attempt.get("charge_source"))
                lines.append(f"  尝试 {index}：{_label(_ROLES, attempt.get('role'))}/{_label(_ATTEMPTS, attempt.get('attempt_kind'))}"
                             f" · {_label(_FINISH, attempt.get('finish_label'))} · {_seconds(attempt.get('duration_ms'))}"
                             f" · 结算 {amount} token（{source}，非整轮总量/账单）")
                validation = attempt.get("validation_errors")
                if type(validation) is list:
                    labels = [_VALIDATION_ERRORS[code] for code in validation[:8]
                              if type(code) is str and code in _VALIDATION_ERRORS]
                    if labels:
                        lines.append("    结构校验：" + "；".join(labels))
        if payload.get("attempts_truncated") is True or payload.get("truncated") is True:
            lines.append("  注意：诊断记录有截断，以上并非完整记录")
        lines.append(f"  定位：run_id={_id(payload.get('run_id'))} request_id={_id(payload.get('request_id'))}")
        return "\n".join(lines)
    if event == "dual_path_result_prepared":
        route = _label({"agent": "Agent", "simple_workflow": "简化工作流"}, payload.get("execution_path"))
        return f"{header} | 主结果已准备 · 路径={route}（不代表 Go 已提交或终帧已送达） | {elapsed}"
    if event == "outlet_selected":
        outlet = _label({"legacy_structured": "legacy 结构化出口", "legacy_free_text": "legacy 自由生成出口"}, payload.get("outlet"))
        return f"{header} | 选择 {outlet} | {elapsed}"
    if event == "generation_end":
        state = _label({"finished": "生成结束（非事务完成证明）", "failed": "生成失败", "cancelled": "生成取消", "closed": "接收提前关闭"}, payload.get("status"))
        return f"{header} | {state} | {elapsed}" + (" | 诊断有截断" if payload.get("truncated") is True else "")
    if event == "stage_result":
        decision = _label({"approved": "认可", "revision_required": "要求修正", "rejected": "拒绝", "unavailable": "不可用", "not_applicable": "不适用"}, payload.get("decision"))
        return f"{header} | {_label(_STAGES, payload.get('stage'))} · {_label(_STATUSES, payload.get('outcome'))} · 判定={decision} | {elapsed}"
    return f"{header} | 诊断字段不完整或事件不受支持，请查结构化记录"


def _render_vision(payload: dict, timestamp: object) -> str:
    header = _header(payload, "读图", timestamp)
    events = {"started": "开始检查", "candidate_reused": "复用已验证的读图结果（本步未重新调用读图模型）",
              "download_started": "开始下载图片", "download_completed": "图片下载完成",
              "model_call_started": "开始读图模型调用", "model_response": "读图模型已返回",
              "validation_failed": "读图结果校验失败", "validation_passed": "读图结果校验通过",
              "completed": "读图阶段结束", "failed": "读图失败", "cancelled": "读图取消"}
    status = ""
    if payload.get("event") == "completed":
        status = " · " + _label({"sufficient": "信息充分", "needs_clarification": "需要澄清", "needs_reupload": "需要重新上传"}, payload.get("status"))
    reasons = {
        "invalid_json": "JSON 无法解析", "invalid_schema": "字段结构不符合约定",
        "image_mismatch": "图片身份或顺序不匹配", "output_too_large": "输出超过接收上限",
        "empty_output": "未返回正文", "invalid_output_type": "正文类型错误",
        "request_not_eligible": "请求不符合读图条件", "image_source_not_allowed": "图片来源不允许",
        "image_download_timeout": "图片下载超时", "image_download_unavailable": "图片下载失败",
        "image_integrity_invalid": "图片完整性校验失败", "vision_model_timeout": "读图模型超时",
        "vision_model_unavailable": "读图模型不可用", "vision_output_invalid": "读图结果无效",
        "request_cancelled": "请求取消", "unexpected_error": "未分类读图错误",
    }
    reason = payload.get("reason")
    if type(reason) is str and reason in reasons:
        status += f" · {reasons[reason]} ({reason})"
    if type(payload.get("issue_count")) is int:
        status += " · 结构问题 " + _count(payload["issue_count"]) + " 项"
    if type(payload.get("attempt")) is int and payload["attempt"] > 0:
        status += " · 尝试 " + _count(payload["attempt"])
    if type(payload.get("image_count")) is int:
        status += " · 图片 " + _count(payload["image_count"]) + " 张"
    return f"{header} | {_label(events, payload.get('event'))}{status} | 累计 {_seconds(payload.get('elapsed_ms'))}"


def render_event(payload: object, *, kind: str = "answer", timestamp: object = None) -> str:
    """Project closed scalars only; unknown keys/values never enter human logs."""
    try:
        if type(payload) is not dict:
            return "诊断记录无法展示，请查结构化日志"
        return _render_vision(payload, timestamp) if kind == "vision" else _render_answer(payload)
    except Exception:
        return "诊断记录无法展示，请查结构化日志"


def render_json(message: object, *, kind: str = "answer", timestamp: object = None) -> str:
    try:
        if type(message) is not str or len(message) > MAX_DISPLAY_INPUT_BYTES or len(message.encode("utf-8")) > MAX_DISPLAY_INPUT_BYTES:
            return "诊断记录超出展示限制，请查结构化日志"
        return render_event(json.loads(message), kind=kind, timestamp=timestamp)
    except (ValueError, UnicodeError, RecursionError):
        return "诊断记录无法展示，请查结构化日志"
