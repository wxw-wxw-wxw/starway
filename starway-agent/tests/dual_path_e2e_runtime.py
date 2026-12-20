"""Task 17 subprocess runtime: production app/factory with a local model boundary.

The model endpoint is a loopback OpenAI-compatible server owned by this process.
It returns scripted model messages only; RuntimeDependencyFactory, request
sessions, domain workflows, Go HTTP calls, and persistence remain production code.
"""

from __future__ import annotations

import argparse
import asyncio
import base64
import binascii
import hashlib
import json
import re
import socket
import threading
import time
import weakref
from collections import Counter
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
from urllib.error import HTTPError
from urllib.request import Request, urlopen


@dataclass
class ScriptedModelState:
    """Thread-safe facts at the physical SDK HTTP boundary; prompt bodies stay private."""

    lock: threading.Lock = field(default_factory=threading.Lock)
    calls: list[dict[str, Any]] = field(default_factory=list)
    controls: dict[str, dict[str, Any]] = field(default_factory=dict)
    role_attempts: dict[tuple[str, str], int] = field(default_factory=dict)

    def record(
        self,
        case_id: str,
        role: str,
        model: str,
        message_count: int,
        image_parts: int,
        messages: object,
    ) -> tuple[int, bool, bool, str, str | None, bool]:
        with self.lock:
            control = self.controls.get(case_id, {})
            failed_roles = control.get("fail_roles", {})
            fail_count = int(failed_roles.get(role, 0))
            attempt_key = (case_id, role)
            role_attempt = self.role_attempts.get(attempt_key, 0) + 1
            self.role_attempts[attempt_key] = role_attempt
            fail_after = int(control.get("fail_after", 0))
            should_fail = fail_count > 0 and role_attempt > fail_after
            if should_fail:
                failed_roles[role] = fail_count - 1
            observe = role == "solver" and bool(control.get("observe"))
            variant = ""
            if role == "simple_generator" and control.get("simple_direct"):
                variant = "simple_direct"
            if role == "simple_generator" and control.get("simple_mismatch"):
                variant = "simple_mismatch"
            if role == "classifier" and control.get("complexity") == "uncertain":
                variant = "uncertain"
            if role == "vision_initial":
                variant = control.get("vision_status", "sufficient")
            if role == "solver" and control.get("revision_stage") == "first_solver":
                variant = "unverified_candidate"
            elif role == "checker" and control.get("revision_stage") == "revision_checker":
                variant = "require_revision"
            elif role == "solver" and control.get("revision_stage") == "revised_solver":
                variant = "revised_candidate"
            elif role == "checker" and control.get("revision_stage") == "approval_checker":
                variant = "approve_revision"
            clarification = None
            if role == "solver" and control.get("clarify"):
                clarification = str(control["clarify"])
            omit_usage = bool(control.get("omit_usage"))
            call_index = len(self.calls)
            self.calls.append(
                {
                    "case_id": case_id,
                    "role": role,
                    "role_attempt": role_attempt,
                    "model": model,
                    "message_count": message_count,
                    "image_parts": image_parts,
                    "image_sha256s": _sdk_image_sha256s(messages),
                    "request_entered": True,
                    "blocked": False,
                    "response_planned_status": 503 if should_fail else 200,
                    "scripted_variant": variant,
                    "response_status": None,
                    "response_write_completed": False,
                    "disconnect_observed": False,
                    "reported_total_tokens": None if should_fail or omit_usage else control.get("usage_total", 104),
                    "has_task17_original_source": _has_user_text_marker(messages, "TASK17_ORIGINAL_SOURCE="),
                    "has_task17_clarification_answer": _has_user_text_marker(messages, "TASK17_CLARIFICATION_ANSWER="),
                    "has_task17_cancel_a_payload": _has_current_question_marker(messages, "TASK17_CANCEL_A="),
                    "has_task17_cancel_b_payload": _has_current_question_marker(messages, "TASK17_CANCEL_B="),
                    "original_source_marker_occurrences": _count_user_text_marker(
                        messages, "TASK17_ORIGINAL_SOURCE="
                    ),
                    "has_optional_history": _has_user_text_marker(messages, "TASK17_OPTIONAL_HISTORY="),
                    "has_previous_answer": _has_user_text_marker(messages, "TASK17_PREVIOUS_ANSWER="),
                    "has_historical_previous_answer": _historical_assistant_marker(messages, "TASK17_PREVIOUS_ANSWER="),
                    "has_upgrade_mismatch_diagnostics": _has_upgrade_mismatch_diagnostics(messages),
                    "historical_original_source": _historical_marker_count(messages, "TASK17_ORIGINAL_SOURCE="),
                    "historical_optional_turns": _historical_marker_count(messages, "TASK17_OPTIONAL_HISTORY="),
                }
            )
            return call_index, should_fail, observe, variant, clarification, omit_usage

    def finish_response(
        self,
        call_index: int,
        *,
        status: int,
        write_completed: bool,
    ) -> None:
        """Record actual socket-write outcome; consume success scripts only afterward."""
        with self.lock:
            if not 0 <= call_index < len(self.calls):
                return
            call = self.calls[call_index]
            call["response_status"] = status
            call["response_write_completed"] = write_completed
            call["disconnect_observed"] = not write_completed
            if not write_completed or status != 200:
                return
            control = self.controls.get(call["case_id"])
            if control is None:
                return
            role = call["role"]
            if role == "solver" and control.get("observe"):
                control["observe"] = False
            if role == "solver" and control.get("clarify"):
                control["clarify"] = None
            stage = control.get("revision_stage")
            if role == "solver" and stage == "first_solver":
                control["revision_stage"] = "revision_checker"
            elif role == "checker" and stage == "revision_checker":
                remaining = max(0, int(control.get("revision_remaining", 1)) - 1)
                control["revision_remaining"] = remaining
                control["revision_stage"] = "revised_solver" if remaining == 0 else "first_solver"
            elif role == "solver" and stage == "revised_solver":
                control["revision_stage"] = "approval_checker"
            elif role == "checker" and stage == "approval_checker":
                control["revision_stage"] = "idle"

    def configure(self, case_id: str, payload: dict[str, Any]) -> None:
        with self.lock:
            if case_id in self.controls:
                raise ValueError("case_already_configured")
            if len(self.controls) >= 256:
                raise ValueError("too_many_active_cases")
            fail_role = payload.get("fail_role")
            if fail_role is not None and fail_role not in {
                "solver", "checker", "classifier", "simple_generator"
            }:
                raise ValueError("invalid_fail_role")
            fail_count = payload.get("fail_count", 1)
            if type(fail_count) is not int or not 0 <= fail_count <= 8:
                raise ValueError("invalid_fail_count")
            fail_after = payload.get("fail_after", 0)
            if type(fail_after) is not int or not 0 <= fail_after <= 8:
                raise ValueError("invalid_fail_after")
            fail_roles = {fail_role: fail_count} if fail_role else {}
            observe = payload.get("observe") is True
            image_id = payload.get("image_id")
            if image_id is not None and (
                not isinstance(image_id, str) or not _UUID_PATTERN.fullmatch(image_id)
            ):
                raise ValueError("invalid_image_id")
            clarify = payload.get("clarify")
            if clarify is not None and not isinstance(clarify, str):
                raise ValueError("invalid_clarification_marker")
            revision = payload.get("revision") is True
            revision_count = payload.get("revision_count", 1 if revision else 0)
            if type(revision_count) is not int or not 0 <= revision_count <= 4:
                raise ValueError("invalid_revision_count")
            clarification_marker = payload.get("clarification_marker")
            if clarification_marker is not None and not isinstance(clarification_marker, str):
                raise ValueError("invalid_clarification_marker")
            simple_direct = payload.get("simple_direct", False)
            if type(simple_direct) is not bool:
                raise ValueError("invalid_simple_direct")
            usage_total = payload.get("usage_total", 104)
            if type(usage_total) is not int or not 104 <= usage_total <= 240_000:
                raise ValueError("invalid_usage_total")
            answer_marker = payload.get("answer_marker")
            if answer_marker is not None and (
                not isinstance(answer_marker, str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,96}", answer_marker)
            ):
                raise ValueError("invalid_answer_marker")
            complexity = payload.get("complexity", "routine")
            if complexity not in {"routine", "uncertain"}:
                raise ValueError("invalid_complexity")
            vision_status = payload.get("vision_status", "sufficient")
            if vision_status not in {"sufficient", "needs_clarification", "needs_reupload"}:
                raise ValueError("invalid_vision_status")
            block_role = payload.get("block_role")
            if block_role is not None and block_role not in {
                "solver", "checker", "classifier", "simple_generator"
            }:
                raise ValueError("invalid_block_role")
            self.controls[case_id] = {
                "fail_roles": fail_roles,
                "fail_after": fail_after,
                "observe": observe,
                "image_id": image_id,
                "revision_stage": "first_solver" if revision_count else "idle",
                "revision_remaining": revision_count,
                "clarify": clarify or clarification_marker,
                "simple_direct": simple_direct,
                "simple_mismatch": payload.get("simple_mismatch") is True,
                "usage_total": usage_total,
                "answer_marker": answer_marker,
                "complexity": complexity,
                "vision_status": vision_status,
                "omit_usage": payload.get("omit_usage") is True,
                "block_role": block_role,
                "release_event": threading.Event(),
                "blocked_entered": False,
            }

    def wait_if_blocked(self, case_id: str, role: str, call_index: int) -> None:
        with self.lock:
            control = self.controls.get(case_id)
            if control is None or control.get("block_role") != role:
                return
            control["blocked_entered"] = True
            if 0 <= call_index < len(self.calls):
                self.calls[call_index]["blocked"] = True
            release_event = control["release_event"]
        release_event.wait(timeout=60)

    def release_case(self, case_id: str) -> None:
        with self.lock:
            control = self.controls.get(case_id)
            if control is not None:
                control["release_event"].set()

    def release_all(self) -> None:
        with self.lock:
            events = [control["release_event"] for control in self.controls.values()]
        for event in events:
            event.set()

    def observe_image_id(self, case_id: str) -> str | None:
        with self.lock:
            control = self.controls.get(case_id)
            return None if control is None else control.get("image_id")

    def answer_marker(self, case_id: str) -> str | None:
        with self.lock:
            return self.controls.get(case_id, {}).get("answer_marker")

    def snapshot(self) -> dict[str, Any]:
        with self.lock:
            return {
                "calls": [dict(call) for call in self.calls],
                "by_role": dict(Counter(item["role"] for item in self.calls)),
                "configured_cases": len(self.controls),
                "blocked_cases": {
                    case_id: bool(control.get("blocked_entered"))
                    for case_id, control in self.controls.items()
                    if control.get("block_role") is not None
                },
            }


_CASE_ID_PATTERN = re.compile(r"\bTASK17_CASE=([A-Za-z0-9_-]{1,96})\b")


def _case_id_from_messages(messages: object) -> str:
    matches = [
        match.group(1)
        for text in _current_user_texts(messages)
        for match in _CASE_ID_PATTERN.finditer(text)
    ]
    # Clarification's current question intentionally contains both the historical
    # source and the live answer; the latter is the final marker in this explicit
    # current-question boundary. Never inspect earlier turns, Pin, or tool text.
    return matches[-1] if matches else ""


def _current_user_texts(messages: object) -> list[str]:
    if not isinstance(messages, list):
        return []
    # Context builders place the live question last. Historical turns and Pin/tool
    # text may carry old markers; they must never select another request's script.
    current_user = next(
        (
            item
            for item in reversed(messages)
            if isinstance(item, dict) and item.get("role") == "user"
        ),
        None,
    )
    if current_user is None:
        return []
    content = current_user.get("content")
    texts = [content] if isinstance(content, str) else (
        [part.get("text", "") for part in content
         if isinstance(part, dict) and isinstance(part.get("text"), str)]
        if isinstance(content, list) else []
    )
    return texts


def _has_current_question_marker(messages: object, marker: str) -> bool:
    return any(marker in text for text in _current_user_texts(messages))


def _role_from_messages(messages: object) -> str:
    if not isinstance(messages, list):
        return "unknown"
    system = "\n".join(
        item.get("content", "")
        for item in messages
        if isinstance(item, dict)
        and item.get("role") == "system"
        and isinstance(item.get("content"), str)
    )
    if "独立核查者" in system:
        return "checker"
    if "完整智能体循环" in system:
        return "solver"
    if "简单路径生成器" in system:
        return "simple_generator"
    if "数学任务提取器" in system:
        return "legacy_extractor"
    if "问题规划器" in system:
        return "legacy_planner"
    if "结构化解答 Agent" in system:
        return "legacy_solution"
    if "Verification Agent" in system:
        return "legacy_verifier"
    if "图片细节观察助手" in system:
        return "vision_observation"
    if "转写与观察" in system:
        return "vision_initial"
    if "分类" in system:
        return "classifier"
    if "观察" in system or "图片" in system:
        return "vision"
    return "unknown"


_UUID_PATTERN = re.compile(
    r"\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-"
    r"[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b"
)


def _image_ids_from_messages(messages: object) -> list[str]:
    serialized = json.dumps(messages, ensure_ascii=False, separators=(",", ":"))
    return list(dict.fromkeys(match.lower() for match in _UUID_PATTERN.findall(serialized)))


def _image_part_count(messages: object) -> int:
    if not isinstance(messages, list):
        return 0
    count = 0
    for message in messages:
        if not isinstance(message, dict):
            continue
        content = message.get("content")
        if isinstance(content, list):
            count += sum(
                1
                for part in content
                if isinstance(part, dict)
                and (part.get("type") == "image_url" or "image_url" in part)
            )
    return count


def _sdk_image_sha256s(messages: object) -> tuple[str, ...] | None:
    """Hash ordered physical SDK image bytes without retaining URLs or Base64."""
    if not isinstance(messages, list):
        return None
    hashes = []
    for message in messages:
        if not isinstance(message, dict) or not isinstance(message.get("content"), list):
            continue
        for part in message["content"]:
            if not isinstance(part, dict) or part.get("type") != "image_url":
                continue
            image = part.get("image_url")
            value = image.get("url") if isinstance(image, dict) else None
            if not isinstance(value, str) or not value.startswith("data:image/"):
                return None
            header, separator, payload = value.partition(",")
            if not separator or not header.endswith(";base64"):
                return None
            try:
                content = base64.b64decode(payload, validate=True)
            except (ValueError, binascii.Error):
                return None
            hashes.append(hashlib.sha256(content).hexdigest())
    return tuple(hashes)


def _request_image_facts(request: Any) -> dict[str, Any]:
    """Freeze only request identity/image facts; never retain request or text."""
    message = request.message
    continuation = request.continuation_context
    images = tuple(request.images)
    return {
        "run_id": str(request.run_id),
        "message_id": None if message is None else str(message.id),
        "message_sha256": None if message is None else hashlib.sha256(message.content.encode()).hexdigest(),
        "source_run_id": None if continuation is None else str(continuation.source_run_id),
        "source_message_id": None if continuation is None else str(continuation.source_message_id),
        "answer_matches_message": (
            continuation is not None and message is not None
            and continuation.answer_content == message.content
        ),
        "image_ids": tuple(str(image.id) for image in images),
        "image_ordinals": tuple(image.ordinal for image in images),
        "image_sha256s": tuple(image.sha256 for image in images),
    }


def _has_user_text_marker(messages: object, marker: str) -> bool:
    if not isinstance(messages, list):
        return False
    for message in messages:
        if not isinstance(message, dict) or message.get("role") != "user":
            continue
        content = message.get("content")
        parts = [content] if isinstance(content, str) else content if isinstance(content, list) else []
        for part in parts:
            value = part if isinstance(part, str) else part.get("text", "") if isinstance(part, dict) else ""
            if isinstance(value, str) and marker in value:
                return True
    return False


def _count_user_text_marker(messages: object, marker: str) -> int:
    if not isinstance(messages, list):
        return 0
    count = 0
    for message in messages:
        if not isinstance(message, dict) or message.get("role") != "user":
            continue
        content = message.get("content")
        parts = [content] if isinstance(content, str) else content if isinstance(content, list) else []
        for part in parts:
            value = part if isinstance(part, str) else part.get("text", "") if isinstance(part, dict) else ""
            if isinstance(value, str):
                count += value.count(marker)
    return count


def _has_upgrade_mismatch_diagnostics(messages: object) -> bool:
    """Inspect the actual solver material channel, not user text or full JSON.

    Failed calculations are transferred as explicitly non-factual diagnostics.
    Require source, safety label and the scenario's real expression/verdict in
    one material block; an unrelated prompt marker or old candidate is not proof.
    """
    if not isinstance(messages, list):
        return False
    source = "来源：upgrade_calculation_diagnostics（"
    header = "【升级前计算诊断；本次计算未通过，仅供诊断，不是事实证据】"
    verdict = "1. simplify：1+1 → 未通过（声明与实际结果不一致）"
    for message in messages:
        if not isinstance(message, dict) or message.get("role") != "system":
            continue
        content = message.get("content")
        if not isinstance(content, str):
            continue
        start = content.find(source)
        if start < 0:
            continue
        block = content[start:]
        next_material = re.search(r"(?m)^\d+\. 来源：", block)
        if next_material is not None:
            block = block[:next_material.start()]
        if header in block and verdict in block.splitlines():
            return True
    return False


def _session_facts(session: object) -> dict[str, Any]:
    """Public ledger/owner observations only; never serialize a request or result."""
    budget = session.budget.snapshot()
    charges = [
        {"tokens": record.charge.charged_tokens, "source": record.charge.source}
        for record in session.call_records
        if record.charge is not None
    ]
    return {
        "run_id": str(session.run_id),
        "state": session.state.value,
        "model_requests_started": budget.model_requests_started,
        "charged_tokens": budget.charged_tokens,
        "in_flight_tokens": budget.in_flight_tokens,
        "model_requests_reserved": budget.model_requests_reserved,
        "tool_calls_reserved": budget.tool_calls_reserved,
        "closed_reason": budget.closed_reason,
        "active_owned_tasks": session.active_owned_tasks,
        "charges": charges,
    }


def _historical_marker_count(messages: object, marker: str) -> int:
    if not isinstance(messages, list):
        return 0
    last_user = next(
        (index for index in range(len(messages) - 1, -1, -1)
         if isinstance(messages[index], dict) and messages[index].get("role") == "user"),
        0,
    )
    return _count_user_text_marker(messages[:last_user], marker)


def _historical_assistant_marker(messages: object, marker: str) -> bool:
    if not isinstance(messages, list):
        return False
    last_user = max(
        (index for index, message in enumerate(messages)
         if isinstance(message, dict) and message.get("role") == "user"),
        default=0,
    )
    return any(
        isinstance(message, dict) and message.get("role") == "assistant"
        and isinstance(message.get("content"), str) and marker in message["content"]
        for message in messages[:last_user]
    )


def _scripted_content(
    role: str,
    image_ids: list[str],
    observe: bool = False,
    forced_observe_image_id: str | None = None,
    variant: str = "",
    clarification_marker: str | None = None,
    answer_marker: str | None = None,
) -> str:
    if role == "vision_initial":
        if not image_ids:
            return "{}"
        return json.dumps(
            {
                "schema_version": "1",
                "status": variant or "sufficient",
                **({"combined_problem_text": "脚本视觉夹具题面；不代表真实读图质量。"}
                   if variant != "needs_reupload" else {}),
                "images": [
                    {
                        "id": image_id,
                        "ordinal": ordinal,
                        "transcribed_text": "" if variant == "needs_reupload" else "脚本视觉夹具题面。",
                        "observations": [],
                        "quality_issues": [],
                    }
                    for ordinal, image_id in enumerate(image_ids, 1)
                ],
                "cross_image_notes": [],
                "uncertainties": ([] if variant in {"", "sufficient"} else [
                    {"description": "脚本图片信息不足", "image_ids": [image_ids[0]]}
                ]),
                **({"clarification_question": "请补充图中条件。"}
                   if variant == "needs_clarification" else {}),
                **({"reupload_reason": "脚本图像不可读，请重新上传。"}
                   if variant == "needs_reupload" else {}),
            },
            ensure_ascii=False,
            separators=(",", ":"),
        )
    if role == "vision_observation":
        if not image_ids:
            return "{}"
        return json.dumps(
            {
                "images": [
                    {
                        "image_id": image_ids[0],
                        "explicit_marks": ["脚本观察线索"],
                        "inferences": [],
                        "uncertainties": [],
                    }
                ]
            },
            ensure_ascii=False,
            separators=(",", ":"),
        )
    if role == "solver":
        if clarification_marker:
            return json.dumps(
                {
                    "kind": "request_clarification",
                    "clarification": {
                        "question": f"请补充 {clarification_marker} 所需信息。",
                        "missing_information": [f"缺少 {clarification_marker}"],
                    },
                },
                ensure_ascii=False,
                separators=(",", ":"),
            )
        if observe and (image_ids or forced_observe_image_id):
            return json.dumps(
                {
                    "kind": "call_tool",
                    "request": {
                        "tool_name": "observe_image",
                        "arguments": {
                            "image_ids": [forced_observe_image_id or image_ids[0]],
                            "target": "检查图中可见标记",
                        },
                    },
                },
                ensure_ascii=False,
                separators=(",", ":"),
            )
        candidate_text = (
            "task17-unverified-candidate"
            if variant == "unverified_candidate"
            else "2"
        )
        if answer_marker and variant != "unverified_candidate":
            candidate_text = "TASK17_PREVIOUS_ANSWER=" + answer_marker
        return json.dumps(
            {
                "kind": "submit_candidate",
                "candidate": {
                    "content": candidate_text,
                    "calculation_checks": [],
                    "evidence_ids": [],
                },
            },
            ensure_ascii=False,
            separators=(",", ":"),
        )
    if role == "checker":
        if variant == "require_revision":
            return json.dumps(
                {
                    "kind": "submit_verification",
                    "verification": {
                        "decision": "revision_required",
                        "strength": "semantic",
                        "issues": [
                            {
                                "category": "logic",
                                "description": "脚本核查要求重新生成候选。",
                                "evidence_ids": [],
                            }
                        ],
                        "clarification": None,
                    },
                },
                ensure_ascii=False,
                separators=(",", ":"),
            )
        return json.dumps(
            {
                "kind": "submit_verification",
                "verification": {
                    "decision": "approved",
                    "strength": "semantic",
                    "issues": [],
                    "clarification": None,
                },
            },
            separators=(",", ":"),
        )
    if role == "classifier":
        return json.dumps(
            {
                "kind": "route",
                "task_type": "calculation",
                "execution_complexity": "uncertain" if variant == "uncertain" else "routine",
                "needs_exploration": False,
                "risk_flags": [],
                "suggested_path": "simple_workflow",
                "reason_codes": ["routine_calculation"],
            },
            separators=(",", ":"),
        )
    if role == "simple_generator":
        checks = (
            [{"operation": "simplify", "expression": "1+1", "claimed_expression": "2"}]
            if variant in {"simple_direct", "simple_mismatch"}
            else []
        )
        if variant == "simple_mismatch":
            checks[0]["claimed_expression"] = "3"
        return json.dumps(
            {
                "kind": "candidate",
                "candidate": {
                    "content": "2",
                    "calculation_checks": checks,
                    "evidence_ids": [],
                },
                "risk_flags": [],
            },
            separators=(",", ":"),
        )
    if role == "legacy_planner":
        return json.dumps(
            {
                "question_type": "other",
                "knowledge_points": [],
                "needs_retrieval": False,
                "retrieval_target": "none",
                "needs_calculation": False,
                "needs_verification": False,
                "answer_style": "concise",
                "confidence": 0.9,
                "reason": "本地兼容路径验收",
            },
            ensure_ascii=False,
            separators=(",", ":"),
        )
    if role == "legacy_extractor":
        return json.dumps(
            {
                "operation": "simplify",
                "expression": "1+1",
                "variable": None,
                "right_expression": "0",
                "lower_bound": None,
                "upper_bound": None,
                "limit_point": None,
            },
            separators=(",", ":"),
        )
    if role == "legacy_solution":
        return json.dumps(
            {
                "steps": [
                    {
                        "step_id": 1,
                        "description": "给出本地兼容路径验收答案",
                        "expression_before": None,
                        "expression_after": None,
                        "justification": "这是端到端兼容路径测试的固定脚本回答。",
                        "verification_type": "logic",
                    }
                ],
                "final_answer": "兼容路径正常。",
            },
            ensure_ascii=False,
            separators=(",", ":"),
        )
    if role == "legacy_verifier":
        return json.dumps(
            {"decision": "approved", "issues": [], "summary": "本地脚本验证通过。"},
            ensure_ascii=False,
            separators=(",", ":"),
        )
    # Legacy's free-text path is intentionally a separate compatibility control.
    if role == "unknown":
        return "本地脚本模型的 legacy 兼容对照。"
    # Not a quality claim: unused roles receive a controlled invalid shape.
    return "{}"


def build_model_handler(state: ScriptedModelState):
    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, _format: str, *_args: object) -> None:
            return

        def do_POST(self) -> None:  # noqa: N802 - BaseHTTPRequestHandler API
            if self.path != "/v1/chat/completions":
                self.send_error(404)
                return
            try:
                size = int(self.headers.get("Content-Length", "0"))
                if not 0 < size <= 2_000_000:
                    raise ValueError
                request = json.loads(self.rfile.read(size))
                if not isinstance(request, dict):
                    raise ValueError
            except (ValueError, json.JSONDecodeError):
                self.send_error(400)
                return

            role = _role_from_messages(request.get("messages"))
            case_id = _case_id_from_messages(request.get("messages"))
            model = request.get("model")
            if not isinstance(model, str):
                self.send_error(400)
                return
            messages = request.get("messages")
            call_index, failed, observe, variant, clarification_marker, omit_usage = state.record(
                case_id,
                role,
                model,
                len(messages) if isinstance(messages, list) else 0,
                _image_part_count(messages),
                messages,
            )
            state.wait_if_blocked(case_id, role, call_index)
            if failed:
                body = json.dumps({"error": {"message": "scripted failure"}}).encode()
                self.send_response(503)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                try:
                    self.wfile.write(body)
                    self.wfile.flush()
                except (BrokenPipeError, ConnectionResetError, OSError):
                    state.finish_response(call_index, status=503, write_completed=False)
                    return
                state.finish_response(call_index, status=503, write_completed=True)
                return

            response = {
                "id": f"task17-{len(state.snapshot()['calls'])}",
                "object": "chat.completion",
                "created": int(time.time()),
                "model": model,
                "choices": [
                    {
                        "index": 0,
                        "message": {
                            "role": "assistant",
                            "content": _scripted_content(
                                role,
                                _image_ids_from_messages(messages),
                                observe,
                                state.observe_image_id(case_id) if observe else None,
                                variant,
                                clarification_marker,
                                state.answer_marker(case_id),
                            ),
                        },
                        "finish_reason": "stop",
                    }
                ],
            }
            if not omit_usage:
                total = state.snapshot()["calls"][call_index]["reported_total_tokens"]
                response["usage"] = {
                    "prompt_tokens": 80,
                    "completion_tokens": total - 80,
                    "total_tokens": total,
                }
            body = json.dumps(response, separators=(",", ":")).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            try:
                self.wfile.write(body)
                self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError, OSError):
                state.finish_response(call_index, status=200, write_completed=False)
                return
            state.finish_response(call_index, status=200, write_completed=True)

    return Handler


def _load_config(path: str) -> dict[str, Any]:
    value = json.loads(Path(path).read_text(encoding="utf-8"))
    if not isinstance(value, dict):
        raise ValueError("invalid_runtime_config")
    required = {
        "shared_secret",
        "control_token",
        "database_url",
        "schema",
        "redis_url",
        "internal_api_base_url",
        "vision_origins",
        "host",
    }
    if not required.issubset(value):
        raise ValueError("invalid_runtime_config")
    return value


async def _serve(config: dict[str, Any]) -> None:
    import asyncpg
    import uvicorn
    from fastapi import Header, HTTPException

    from core import runtime_database
    from core.runtime_config import AgentRuntimeSettings
    from runtime_app import create_runtime_app
    from services.runtime_dependencies import RuntimeDependencyFactory

    model_state = ScriptedModelState()
    import services.runtime_dependencies as runtime_dependencies_module
    from agent.dual_path.runtime_factory import DualPathRequestFactory, DualPathRequestSession

    # Observe public request ownership without replacing domain execution or
    # retaining budgets/resources after their real owners have closed them.
    live_sessions = weakref.WeakValueDictionary()
    finished_sessions: dict[str, dict[str, Any]] = {}
    request_image_facts: dict[str, dict[str, Any]] = {}
    original_begin = DualPathRequestFactory.begin
    original_close = DualPathRequestSession.aclose
    original_run = DualPathRequestSession.run
    failures: dict[str, str] = {}

    def observe_begin(owner, request):
        session = original_begin(owner, request)
        request_image_facts[str(request.request_id)] = _request_image_facts(session.request)
        live_sessions[str(request.request_id)] = session
        return session

    async def observe_run(session, *, on_step):
        try:
            return await original_run(session, on_step=on_step)
        except BaseException as error:
            code = getattr(error, "code", None)
            failures[str(session.request.request_id)] = (
                code if isinstance(code, str) and re.fullmatch(r"[a-z_]{1,80}", code)
                else "cancelled" if isinstance(error, asyncio.CancelledError) else "runtime_error"
            )
            raise

    async def observe_close(session, reason, timeout_seconds):
        report = None
        try:
            report = await original_close(session, reason, timeout_seconds)
            return report
        finally:
            facts = _session_facts(session)
            if report is not None:
                facts["close_report_complete"] = report.complete
                facts["close_report_timed_out"] = report.timed_out
                facts["request_resources_closed"] = report.request_resources_closed
            finished_sessions[str(session.request.request_id)] = facts

    DualPathRequestFactory.begin = observe_begin
    DualPathRequestSession.run = observe_run
    DualPathRequestSession.aclose = observe_close

    model_server = ThreadingHTTPServer(("127.0.0.1", 0), build_model_handler(model_state))
    model_thread = threading.Thread(target=model_server.serve_forever, daemon=True)
    model_thread.start()
    model_base = f"http://127.0.0.1:{model_server.server_port}/v1"

    environment = {
        "AGENT_RUNTIME_SHARED_SECRET": config["shared_secret"],
        "AGENT_RUNTIME_MODEL_API_KEY": "task17-local-fake-key",
        "AGENT_RUNTIME_MODEL_BASE_URL": model_base,
        "AGENT_RUNTIME_MAIN_MODEL": "deepseek-flash",
        "AGENT_RUNTIME_SIDE_MODEL": "deepseek-flash",
        "AGENT_RUNTIME_RAG_ENABLED": "false",
        "AGENT_RUNTIME_DATABASE_URL": config["database_url"],
        "AGENT_RUNTIME_REDIS_URL": config["redis_url"],
        "AGENT_RUNTIME_INTERNAL_API_BASE_URL": config["internal_api_base_url"],
        "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS": ",".join(config["vision_origins"]),
        "AGENT_DUAL_PATH_ENABLED": "true",
    }
    # Keep the production capability table intact and explicitly choose its known
    # non-thinking mode. These are test-only settings, not shipped capabilities.
    for role in ("CLASSIFIER", "SIMPLE_GENERATOR", "SOLVER", "CHECKER", "VISION"):
        environment[f"AGENT_DUAL_PATH_{role}_MODEL"] = "deepseek-flash"
        environment[f"AGENT_DUAL_PATH_{role}_OUTPUT_LIMIT_TOKENS"] = "512"
        environment[f"AGENT_DUAL_PATH_{role}_OUTPUT_LIMIT_PARAMETER"] = "max_tokens"
        if role != "VISION":
            environment[f"AGENT_DUAL_PATH_{role}_THINKING_ENABLED"] = "false"

    settings = AgentRuntimeSettings.from_environment(environment)

    original_create_pool = runtime_database.create_runtime_database_pool

    async def schema_pinned_pool(database_settings):
        async def connect_pool(**kwargs):
            return await asyncpg.create_pool(
                **kwargs,
                server_settings={"search_path": config["schema"]},
            )

        return await original_create_pool(
            database_settings,
            connect_pool=connect_pool,
        )

    runtime_database.create_runtime_database_pool = schema_pinned_pool
    # runtime_dependencies imports the factory directly at module load time;
    # patch the owning test seam there as well so the formal factory uses the
    # same private schema-pinned pool without replacing the repository itself.
    runtime_dependencies_module.create_runtime_database_pool = schema_pinned_pool
    factory = RuntimeDependencyFactory(settings, environment=environment)
    app = create_runtime_app(settings, runtime_dependency_factory=factory)

    async def test_state(x_e2e_control_token: str | None = Header(default=None)):
        if x_e2e_control_token != config["control_token"]:
            raise HTTPException(status_code=404)
        snapshot = model_state.snapshot()
        snapshot["runs"] = {
            **finished_sessions,
            **{key: _session_facts(session) for key, session in list(live_sessions.items())},
        }
        snapshot["failures"] = dict(failures)
        snapshot["request_image_facts"] = dict(request_image_facts)
        return snapshot

    async def configure_case(payload: dict[str, Any], x_e2e_control_token: str | None = Header(default=None)):
        if x_e2e_control_token != config["control_token"]:
            raise HTTPException(status_code=404)
        case_id = payload.get("case_id")
        if not isinstance(case_id, str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,96}", case_id):
            raise HTTPException(status_code=400)
        try:
            model_state.configure(case_id, payload)
        except ValueError:
            raise HTTPException(status_code=400) from None
        return {"armed": True}

    async def release_case(payload: dict[str, Any], x_e2e_control_token: str | None = Header(default=None)):
        if x_e2e_control_token != config["control_token"]:
            raise HTTPException(status_code=404)
        case_id = payload.get("case_id")
        if not isinstance(case_id, str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,96}", case_id):
            raise HTTPException(status_code=400)
        model_state.release_case(case_id)
        return {"released": True}

    shutdown_requested = asyncio.Event()

    async def test_shutdown(x_e2e_control_token: str | None = Header(default=None)):
        if x_e2e_control_token != config["control_token"]:
            raise HTTPException(status_code=404)
        model_state.release_all()
        shutdown_requested.set()
        return {"accepted": True}

    app.add_api_route("/__task17/state", test_state, methods=["GET"])
    app.add_api_route("/__task17/configure-case", configure_case, methods=["POST"])
    app.add_api_route("/__task17/release-case", release_case, methods=["POST"])
    app.add_api_route("/__task17/shutdown", test_shutdown, methods=["POST"])

    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.bind((config["host"], 0))
    sock.listen(128)
    sock.setblocking(False)
    port = sock.getsockname()[1]
    server = uvicorn.Server(
        uvicorn.Config(app, host=config["host"], port=port, log_level="error", lifespan="on")
    )
    serving = asyncio.create_task(server.serve(sockets=[sock]))
    async def stop_when_requested() -> None:
        await shutdown_requested.wait()
        server.should_exit = True

    stop_task = asyncio.create_task(stop_when_requested())
    deadline = asyncio.get_running_loop().time() + 30
    while not server.started:
        if serving.done():
            await serving
            raise RuntimeError("runtime_server_stopped_before_ready")
        if asyncio.get_running_loop().time() >= deadline:
            server.should_exit = True
            await serving
            raise TimeoutError("runtime_startup_timeout")
        await asyncio.sleep(0.02)

    print(
        "DUAL_PATH_E2E_READY "
        + json.dumps(
            {
                "base_url": f"http://{config['host']}:{port}",
                "control_url": f"http://{config['host']}:{port}/__task17",
                "pid": __import__("os").getpid(),
                "model_url": model_base,
            },
            separators=(",", ":"),
        ),
        flush=True,
    )
    try:
        await serving
    finally:
        model_state.release_all()
        server.should_exit = True
        stop_task.cancel()
        try:
            await stop_task
        except asyncio.CancelledError:
            pass
        model_server.shutdown()
        model_server.server_close()
        model_thread.join(timeout=2)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", required=True)
    args = parser.parse_args()
    asyncio.run(_serve(_load_config(args.config)))


if __name__ == "__main__":
    main()
