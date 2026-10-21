"""
AI 图片输入端到端验收专用的测试 Runtime 入口。

该模块是**可执行入口**，不是 pytest 用例模块：Go 端到端集成测试会把它
作为子进程拉起，通过 HTTP 调用真实的 Runtime 契约接口，再通过本进程内
第二个仅回环可达的控制面读取计数、注入一次性故障和收敛退出。

装配边界（必须如实披露，不得宣称超出以下范围）：

保留真实实现
-----------
- ``create_runtime_app`` 与 ``RuntimeStreamService``：对外事件流就是生产
  的 NDJSON 契约实现，不返回硬编码 SSE。
- ``RuntimeWorkflowExecutor`` 与 ``run_main_workflow`` 核心图：主线工作流
  本身没有被替换，假依赖是注入进图里的节点。
- ``RuntimeContextRepository``：上下文加载观察器只包裹真实仓储并委托，
  真实 PostgreSQL 读取与 Redis 命中判定全部保留。
- ``VisionAnalysisService`` 与 ``VisionImageLoader``：真实下载器，真实
  httpx 客户端，真实来源白名单、摘要、宽高与解码校验。
- ``RuntimeDatabasePool`` 与只读 Redis 客户端都是生产工厂创建的真实连接。

替换的边界（只有这一处）
----------------------
``MainWorkflowDependencies`` 的七个节点依赖与 ``VisionLLMClient`` 换成显式
假实现。假视觉模型只产出符合冻结形状的确定结果，并记录模型实际看到的
图片顺序与调用次数；它不保存图片原文，只保存内容摘要。

换掉这些节点的原因与代价：本场景验收的是图片输入链路，不是模型的解题
质量。所有判断（状态矩阵、协议校验、落库、缓存、租约）仍由生产代码做。
代价是：**本入口不提供任何关于真实模型读图质量或 RAG 效果的证据**。

安全边界
-------
- 两个监听器都绑定显式传入的回环地址，端口的 0 表示由内核分配。
- Runtime 面沿用生产内部凭据校验（``AGENT_RUNTIME_SHARED_SECRET``）。
- 控制面使用独立随机令牌，只接受显式头部，不回显任何凭据、完整 URL 或
  环境值。
- 不加载真实模型密钥，不访问外部模型／嵌入端点，不修改真实 .env。
"""

from __future__ import annotations

import argparse
import asyncio
import base64
import binascii
import contextlib
import hashlib
import json
import os
import re
import socket
import sys
import threading
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, AsyncIterator, Mapping

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse

# 仓库根目录必须可导入：入口按 ``python -m tests.ai_image_e2e_runtime`` 运行。
REPO_ROOT = Path(__file__).resolve().parent.parent
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))


READY_MARKER = "E2E_RUNTIME_READY"

CONTROL_TOKEN_HEADER = "X-E2E-Control-Token"

# 写入守卫的 Python 侧实连探测：成功时用这个前缀回库名，失败时只回错误类型名。
# 前缀与 Go 侧 aiImageE2EDBProbeOutputPrefix 必须逐字符一致。
DB_PROBE_OUTPUT_PREFIX = "ai_image_e2e_db_probe="

DB_PROBE_TIMEOUT_SECONDS = 15.0


# ---------------------------------------------------------------------------
# 场景模板
# ---------------------------------------------------------------------------

# 每个模板只描述"模型看到了什么"与"模型怎么回答"。图片编号与 ordinal
# 不属于模板：它们由假视觉模型从实际收到的消息里解析出来，与真实模型
# 能获得的输入完全一致。
VISION_TEMPLATES: dict[str, dict[str, Any]] = {
    "sufficient_single": {
        "status": "sufficient",
        "combined_problem_text": (
            "如图，直线 AB 与直线 CD 相交于点 O，已知角 AOD 为 40 度，"
            "求角 AOC 的度数。"
        ),
        "per_image_text": [
            "直线 AB 与直线 CD 相交于点 O，标注角 AOD 为 40 度，"
            "要求角 AOC 的度数。",
            "同一题的第二页，只有续写的辅助线说明。",
            "同一题的第三页，只有作答区域。",
        ],
        "observations": [
            {
                "text": "两条直线在点 O 相交，对顶角标注为 40 度。",
                "evidence_source": "explicit_text",
                "confidence": 0.95,
            },
        ],
        "cross_image_notes": [],
        "uncertainties": [],
        "clarification_question": None,
        "reupload_reason": None,
        "quality_issues": [],
    },
    "sufficient_multi": {
        "status": "sufficient",
        "combined_problem_text": (
            "第一页给出题干与已知条件，第二页给出需要求证的结论，"
            "要求角 AOC 的度数。"
        ),
        "per_image_text": [
            "题干页：直线 AB 与 CD 相交于点 O，角 AOD 为 40 度。",
            "结论页：求角 AOC 的度数并说明依据。",
            "补充页：只有姓名与日期。",
        ],
        "observations": [
            {
                "text": "第一页给出已知条件，第二页给出待求结论。",
                "evidence_source": "explicit_text",
                "confidence": 0.9,
            },
        ],
        "cross_image_notes": [
            {
                "text": "两页属于同一道题的前后两问。",
                "evidence_source": "visual_layout",
                "confidence": 0.8,
            },
        ],
        "uncertainties": [],
        "clarification_question": None,
        "reupload_reason": None,
        "quality_issues": [],
    },
    "needs_clarification": {
        "status": "needs_clarification",
        "combined_problem_text": "图上给出了一个几何图形与部分标注，条件不完整。",
        "per_image_text": [
            "图中有一个三角形，其中一个角标注模糊，无法确认度数。",
            "同一题的第二页，只有边框与页眉。",
            "同一题的第三页，只有边框与页眉。",
        ],
        "observations": [
            {
                "text": "图中三角形的一个角疑似标为 30 度或 50 度。",
                "evidence_source": "visual_layout",
                "confidence": 0.5,
            },
        ],
        "cross_image_notes": [],
        "uncertainties": [
            {
                "description": "标记处的角数值无法确认，可能是 30 度也可能是 50 度。",
                "image_ids": "self",
            },
        ],
        "clarification_question": "请补充图中标注模糊的那个角的具体度数。",
        "reupload_reason": None,
        "quality_issues": ["blur"],
    },
    "needs_reupload": {
        "status": "needs_reupload",
        "combined_problem_text": None,
        "per_image_text": ["", "", ""],
        "observations": [],
        "cross_image_notes": [],
        # needs_reupload 同样要求至少一项不确定说明，并且禁止跨图说明、
        # 题目文本、转写文本与图片观察。
        "uncertainties": [
            {
                "description": "整页文字都处于失焦状态，无法辨认任何题干内容。",
                "image_ids": "self",
            },
        ],
        "clarification_question": None,
        "reupload_reason": "图片整体模糊，题干文字无法辨认，请重新拍摄后上传。",
        "quality_issues": ["blur", "low_contrast"],
    },
    "clarification_continue_sufficient": {
        "status": "sufficient",
        "combined_problem_text": (
            "结合补充说明，直线 AB 与 CD 相交于点 O，角 AOD 为 40 度，"
            "求角 AOC 的度数。"
        ),
        "per_image_text": [
            "图中角 AOD 标注为 40 度，学生补充说明已确认该读数。",
            "同一题的第三页，只有作答区域。",
            "同一题的第三页，只有作答区域。",
        ],
        "observations": [
            {
                "text": "补充说明确认了原先模糊的角读数。",
                "evidence_source": "explicit_text",
                "confidence": 0.93,
            },
        ],
        "cross_image_notes": [],
        "uncertainties": [],
        "clarification_question": None,
        "reupload_reason": None,
        "quality_issues": [],
    },
    # 澄清继续只允许"充分"或"需要重传"两种结论：第二次仍要求澄清属于
    # 协议错误，用于证明不会产生第二轮澄清。
    "clarification_continue_clarification": {
        "status": "needs_clarification",
        "combined_problem_text": "补充说明后条件仍然不完整。",
        "per_image_text": [
            "图中的一个角仍旧无法确认度数。",
            "同一题的第三页，只有作答区域。",
            "同一题的第三页，只有作答区域。",
        ],
        "observations": [
            {
                "text": "关键角度仍然模糊。",
                "evidence_source": "visual_layout",
                "confidence": 0.4,
            },
        ],
        "cross_image_notes": [],
        "uncertainties": [
            {
                "description": "角度值仍然无法确认。",
                "image_ids": "self",
            },
        ],
        "clarification_question": "请再次补充该角的度数。",
        "reupload_reason": None,
        "quality_issues": ["blur"],
    },
}


SUFFICIENT_ANSWER_CHUNKS = ["角 AOC 与角 AOD ", "互为邻补角，", "所以角 AOC = 140 度。"]
SUFFICIENT_FINAL_ANSWER = "角 AOC 的度数为 140 度。"


# ---------------------------------------------------------------------------
# 计数与一次性故障
# ---------------------------------------------------------------------------


class E2ECounters:
    """按场景隔离的调用观察计数器，读写在锁内完成。"""

    NAMES: tuple[str, ...] = (
        "context_load",
        "plan",
        "math_extract",
        "physics_model",
        "solution_draft",
        "step_verify",
        "solution_verify",
        "solution_revise",
        "answer_stream",
        "memory_search",
        "vision_model",
        "vision_download",
        "vision_repair",
    )

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._values: dict[str, int] = {name: 0 for name in self.NAMES}
        self._vision_requests: list[dict[str, Any]] = []

    def increment(self, name: str) -> None:
        with self._lock:
            self._values[name] = self._values.get(name, 0) + 1

    def record_vision_request(self, payload: dict[str, Any]) -> None:
        """只记录顺序与内容摘要，绝不记录图片原文或提示词正文。"""
        with self._lock:
            self._vision_requests.append(payload)
            self._values["vision_model"] = (
                self._values.get("vision_model", 0) + 1
            )

    def snapshot(self) -> dict[str, Any]:
        with self._lock:
            return {
                "counters": dict(self._values),
                "vision_requests": [dict(item) for item in self._vision_requests],
            }

    def reset(self) -> None:
        with self._lock:
            self._values = {name: 0 for name in self.NAMES}
            self._vision_requests = []


class OneShotFaults:
    """在明确边界注入一次故障；触发后自动清除，避免污染后续场景。"""

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._armed: dict[str, int] = {}

    def arm(self, name: str, count: int = 1) -> None:
        with self._lock:
            self._armed[name] = max(1, int(count))

    def consume(self, name: str) -> bool:
        """返回 True 表示本次调用应当按故障处理。"""
        with self._lock:
            remaining = self._armed.get(name, 0)
            if remaining <= 0:
                return False
            self._armed[name] = remaining - 1
            return True

    def snapshot(self) -> dict[str, int]:
        with self._lock:
            return {name: value for name, value in self._armed.items() if value > 0}

    def clear(self) -> None:
        with self._lock:
            self._armed = {}


# ---------------------------------------------------------------------------
# 场景状态
# ---------------------------------------------------------------------------


@dataclass
class ScenarioState:
    """当前生效的视觉脚本与回答脚本。"""

    name: str = "sufficient_single"
    vision_status: str = "sufficient_single"
    script: list[str] = field(default_factory=list)
    answer_chunks: list[str] = field(default_factory=list)
    final_answer: str = SUFFICIENT_FINAL_ANSWER

    def next_vision_template(self) -> str:
        """按顺序取一个视觉模板名；脚本耗尽后沿用最后一个。"""
        if not self.script:
            return self.vision_status
        if len(self.script) == 1:
            return self.script[0]
        return self.script.pop(0)

    def apply(self, name: str) -> None:
        self.name = name
        if name not in VISION_TEMPLATES:
            raise ValueError(f"未知视觉场景：{name}")
        self.vision_status = name
        self.script = [name]
        if name == "needs_clarification":
            self.answer_chunks = []
            self.final_answer = ""
        else:
            self.answer_chunks = list(SUFFICIENT_ANSWER_CHUNKS)
            self.final_answer = SUFFICIENT_FINAL_ANSWER


# ---------------------------------------------------------------------------
# 假视觉模型
# ---------------------------------------------------------------------------

_IMAGE_ID_PATTERN = re.compile(
    r"第\s*(\d+)\s*张[：:]\s*图片编号\s*([0-9a-fA-F-]{36})"
)

_DATA_URL_PATTERN = re.compile(
    r"^data:(?P<mime>[a-zA-Z0-9/+.-]+);base64,(?P<payload>[A-Za-z0-9+/=]+)$"
)


class VisionMessageParseError(RuntimeError):
    """假视觉模型无法从消息里解析出图片清单。"""


@dataclass(frozen=True, slots=True)
class _SeenImage:
    ordinal: int
    image_id: str
    sha256: str


def _parse_seen_images(messages: list[dict[str, Any]]) -> list[_SeenImage]:
    """从真实消息里解析模型实际看到的图片顺序。

    解析口径与真实模型一致：先读用户文本里的编号清单，再按图像部分的
    出现顺序取内容摘要。不保存图片原文，只保存 sha256。
    """
    text_part = ""
    data_urls: list[str] = []

    for message in messages:
        content = message.get("content")
        if isinstance(content, str):
            if not text_part and message.get("role") == "user":
                text_part = content
            continue
        if not isinstance(content, list):
            continue
        for part in content:
            if not isinstance(part, dict):
                continue
            if part.get("type") == "text" and not text_part:
                text_part = str(part.get("text", ""))
            if part.get("type") == "image_url":
                image_url = part.get("image_url")
                if isinstance(image_url, dict):
                    data_urls.append(str(image_url.get("url", "")))

    declared = [
        (int(match.group(1)), match.group(2).lower())
        for match in _IMAGE_ID_PATTERN.finditer(text_part)
    ]

    if not declared:
        raise VisionMessageParseError("消息里没有图片编号清单")

    if len(declared) != len(data_urls):
        raise VisionMessageParseError(
            "图片编号数量与图像部分数量不一致"
        )

    seen: list[_SeenImage] = []
    for (ordinal, image_id), data_url in zip(declared, data_urls):
        match = _DATA_URL_PATTERN.match(data_url.strip())
        if match is None:
            raise VisionMessageParseError("图像部分不是受支持的 data URL")
        try:
            raw = base64.b64decode(match.group("payload"), validate=True)
        except (binascii.Error, ValueError):
            raise VisionMessageParseError("图像部分不是合法 base64") from None
        seen.append(
            _SeenImage(
                ordinal=ordinal,
                image_id=image_id,
                sha256=hashlib.sha256(raw).hexdigest(),
            )
        )

    return seen


def build_vision_payload(
    template_name: str,
    seen: list[_SeenImage],
) -> dict[str, Any]:
    """按冻结形状构造视觉分析，编号与 ordinal 来自实际收到的消息。"""
    template = VISION_TEMPLATES[template_name]
    status = template["status"]

    per_image_text: list[str] = template["per_image_text"]

    images: list[dict[str, Any]] = []
    for position, image in enumerate(seen):
        transcribed = per_image_text[position] if position < len(per_image_text) else ""
        if status == "needs_reupload":
            # needs_reupload 要求转写文本与观察列表都为空。
            images.append(
                {
                    "id": image.image_id,
                    "ordinal": image.ordinal,
                    "transcribed_text": "",
                    "observations": [],
                    "quality_issues": list(template["quality_issues"]),
                }
            )
            continue
        images.append(
            {
                "id": image.image_id,
                "ordinal": image.ordinal,
                "transcribed_text": transcribed,
                "observations": (
                    [dict(item) for item in template["observations"]]
                    if position == 0
                    else []
                ),
                "quality_issues": (
                    list(template["quality_issues"]) if position == 0 else []
                ),
            }
        )

    # 不确定项与区域只能引用本次分析里的编号；"self" 表示第一张。
    uncertainties: list[dict[str, Any]] = []
    for item in template["uncertainties"]:
        image_ids = item["image_ids"]
        if image_ids == "self":
            resolved = [seen[0].image_id]
        else:
            resolved = list(image_ids)
        uncertainties.append(
            {
                "description": item["description"],
                "image_ids": resolved,
            }
        )

    cross_image_notes: list[dict[str, Any]] = []
    for note in template["cross_image_notes"]:
        if len(seen) < 2:
            # 跨图说明至少引用两张图；单图场景不产出该字段。
            continue
        cross_image_notes.append(
            {
                "text": note["text"],
                "image_ids": [image.image_id for image in seen[:2]],
                "evidence_source": note["evidence_source"],
                "confidence": note["confidence"],
            }
        )

    payload: dict[str, Any] = {
        "schema_version": "1",
        "status": status,
        "images": images,
        "cross_image_notes": cross_image_notes,
        "uncertainties": uncertainties,
    }
    if template["combined_problem_text"] is not None:
        payload["combined_problem_text"] = template["combined_problem_text"]
    if template["clarification_question"] is not None:
        payload["clarification_question"] = template["clarification_question"]
    if template["reupload_reason"] is not None:
        payload["reupload_reason"] = template["reupload_reason"]

    return payload


class FakeVisionModelClient:
    """符合 ``VisionLLMClient`` 协议的假模型，只做脚本化产出与观察记录。"""

    def __init__(
        self,
        *,
        scenario: ScenarioState,
        counters: E2ECounters,
        faults: OneShotFaults,
    ) -> None:
        self._scenario = scenario
        self._counters = counters
        self._faults = faults

    async def complete_vision(
        self,
        *,
        messages: list[dict[str, Any]],
        model: str,
        temperature: float,
    ) -> str:
        seen = _parse_seen_images(messages)

        self._counters.record_vision_request(
            {
                "model": model,
                "template": self._scenario.vision_status,
                "images": [
                    {
                        "ordinal": image.ordinal,
                        "id": image.image_id,
                        "sha256": image.sha256,
                    }
                    for image in seen
                ],
            }
        )

        if self._faults.consume("vision_unavailable"):
            from agent.clients.llm_client import VisionModelUnavailableError

            raise VisionModelUnavailableError()

        if self._faults.consume("vision_invalid"):
            # 结构非法：真实服务会走一次修复调用，第二次仍非法即失败关闭。
            return "这不是一个 JSON 对象"

        template_name = self._scenario.next_vision_template()
        return json.dumps(
            build_vision_payload(template_name, seen),
            ensure_ascii=False,
        )


# ---------------------------------------------------------------------------
# 假主线节点依赖
# ---------------------------------------------------------------------------


class _CountingPlanner:
    def __init__(self, counters: E2ECounters, faults: OneShotFaults) -> None:
        self._counters = counters
        self._faults = faults

    async def plan(self, *, subject: str, question: str) -> Any:
        from agent.schemas import QuestionPlan

        self._counters.increment("plan")
        if self._faults.consume("plan"):
            raise RuntimeError("端到端测试注入的规划失败")
        return QuestionPlan(
            question_type="concept",
            knowledge_points=["对顶角"],
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=False,
            needs_verification=True,
            answer_style="step_by_step",
            confidence=0.9,
            reason="端到端测试的固定计划",
        )


class _CountingMathExtractor:
    def __init__(self, counters: E2ECounters) -> None:
        self._counters = counters

    async def extract(self, *, question: str, subject: str) -> None:
        self._counters.increment("math_extract")
        return None


class _CountingPhysicsModeler:
    def __init__(self, counters: E2ECounters) -> None:
        self._counters = counters

    async def model(self, *, question: str, education_stage: str, knowledge_context: str):
        self._counters.increment("physics_model")
        return None


class _CountingDraftGenerator:
    def __init__(self, counters: E2ECounters, faults: OneShotFaults) -> None:
        self._counters = counters
        self._faults = faults

    async def generate(
        self,
        *,
        question: str,
        subject: str,
        education_stage: str,
        memory_context: str,
        knowledge_context: str,
        physics_model_context: str,
        calculation_context: str,
    ) -> Any:
        from agent.schemas import SolutionDraft, SolutionStep

        self._counters.increment("solution_draft")
        if self._faults.consume("generator"):
            from agent.solvers.base import SolutionDraftGenerationError

            raise SolutionDraftGenerationError("端到端测试注入的生成失败")
        return SolutionDraft(
            steps=[
                SolutionStep(
                    step_id=1,
                    description="识别角 AOD 与角 AOC 是邻补角",
                    justification="邻补角的定义：和为 180 度的两个相邻角",
                    verification_type="logic",
                ),
                SolutionStep(
                    step_id=2,
                    description="由邻补角关系求得角 AOC",
                    justification="180 度减去已知的 40 度得到 140 度",
                    verification_type="logic",
                ),
            ],
            final_answer=SUFFICIENT_FINAL_ANSWER,
        )


class _CountingStepVerifier:
    def __init__(self, counters: E2ECounters) -> None:
        self._counters = counters

    async def verify(self, *, task: Any, claimed_expression: str) -> Any:
        from agent.verifiers.base import CalculationVerificationOutcome

        self._counters.increment("step_verify")
        return CalculationVerificationOutcome(
            matched=True,
            computed_expression=claimed_expression,
        )


class _CountingVerificationAgent:
    def __init__(self, counters: E2ECounters, faults: OneShotFaults) -> None:
        self._counters = counters
        self._faults = faults

    async def verify(
        self,
        *,
        question: Any,
        subject: Any,
        education_stage: Any,
        solution_draft: Any,
        deterministic_report: Any,
        knowledge_context: Any,
    ) -> Any:
        from agent.schemas import SolutionVerificationReport

        self._counters.increment("solution_verify")
        if self._faults.consume("verification"):
            raise RuntimeError("端到端测试注入的审查失败")
        return SolutionVerificationReport(
            decision="approved",
            issues=[],
            summary="端到端测试的固定审查结论：通过。",
        )


class _CountingRevisionAgent:
    def __init__(self, counters: E2ECounters) -> None:
        self._counters = counters

    async def revise(
        self,
        *,
        question: Any,
        subject: Any,
        education_stage: Any,
        solution_draft: Any,
        verification_report: Any,
        deterministic_report: Any,
        knowledge_context: Any,
    ) -> Any:
        self._counters.increment("solution_revise")
        # 固定审查结论是 approved，修正路径在正常场景不会被触发；
        # 一旦被触发，原样返回草稿并让计数暴露这段路径。
        return solution_draft


def build_fake_main_dependencies(
    *,
    config: "E2ERuntimeConfig",
    scenario: ScenarioState,
    counters: E2ECounters,
    faults: OneShotFaults,
) -> Any:
    """构造主线依赖：七个节点与流式回答客户端全部是显式假实现。

    返回真实 ``MainWorkflowDependencies``，可以被任何持有真实执行器的
    调用方复用；入口与单元测试走的是同一份装配代码。
    """
    from services.runtime_executor import MainWorkflowDependencies

    return MainWorkflowDependencies(
        model=config.main_model,
        temperature=0.2,
        vector_store=None,
        llm_client=_CountingAnswerStream(
            scenario=scenario,
            counters=counters,
            faults=faults,
        ),  # type: ignore[arg-type]
        question_planner=_CountingPlanner(counters, faults),  # type: ignore[arg-type]
        math_task_extractor=_CountingMathExtractor(counters),  # type: ignore[arg-type]
        physics_modeler=_CountingPhysicsModeler(counters),  # type: ignore[arg-type]
        solution_draft_generator=_CountingDraftGenerator(  # type: ignore[arg-type]
            counters,
            faults,
        ),
        calculation_step_verifier=_CountingStepVerifier(counters),  # type: ignore[arg-type]
        solution_verification_agent=_CountingVerificationAgent(  # type: ignore[arg-type]
            counters,
            faults,
        ),
        solution_revision_agent=_CountingRevisionAgent(counters),  # type: ignore[arg-type]
    )


def build_fake_side_dependencies(
    *,
    config: "E2ERuntimeConfig",
    scenario: ScenarioState,
    counters: E2ECounters,
    faults: OneShotFaults,
) -> Any:
    """构造旁路依赖；旁路不接收图片，本模块只保证它同样没有真实模型。"""
    from services.runtime_executor import SideWorkflowDependencies

    return SideWorkflowDependencies(
        model=config.side_model,
        temperature=0.2,
        llm_client=_CountingAnswerStream(
            scenario=scenario,
            counters=counters,
            faults=faults,
        ),  # type: ignore[arg-type]
    )


class _CountingAnswerStream:
    """自由文本回答的假流式客户端；结构化解答路径不会调用它。"""

    def __init__(
        self,
        *,
        scenario: ScenarioState,
        counters: E2ECounters,
        faults: OneShotFaults,
    ) -> None:
        self._scenario = scenario
        self._counters = counters
        self._faults = faults

    async def stream_chat(
        self,
        *,
        messages: Any,
        model: str,
        temperature: float,
    ) -> AsyncIterator[str]:
        self._counters.increment("answer_stream")
        for chunk in self._scenario.answer_chunks:
            yield chunk
        if self._faults.consume("answer_stream_mid"):
            raise RuntimeError("端到端测试注入的流式回答中断")


# ---------------------------------------------------------------------------
# 观察器：包裹真实依赖，不替换真实读取
# ---------------------------------------------------------------------------


class ObservedContextRequests:
    """记录主线业务路径真实用过的上下文请求，供探针复用同一份历史来源。"""

    def __init__(self) -> None:
        self.last_main: Any = None


class CountingContextRepository:
    """包裹真实 ``RuntimeContextRepository``，只加计数并原样委托。"""

    def __init__(
        self,
        inner: Any,
        counters: E2ECounters,
        observed: ObservedContextRequests | None = None,
    ) -> None:
        self._inner = inner
        self._counters = counters
        self._observed = observed

    async def load(self, request: Any) -> Any:
        self._counters.increment("context_load")

        if self._observed is not None and getattr(request, "mode", "") == "main":
            self._observed.last_main = request

        return await self._inner.load(request)

    async def load_pin(self, request: Any) -> Any:
        return await self._inner.load_pin(request)

    async def load_profile(self, request: Any) -> Any:
        return await self._inner.load_profile(request)

    def __getattr__(self, name: str) -> Any:
        return getattr(self._inner, name)


class CountingMemorySearchService:
    """包裹无网络检索替身，让"零调用"成为可观测事实而不是默认结果。"""

    def __init__(self, inner: Any, counters: E2ECounters) -> None:
        self._inner = inner
        self._counters = counters

    async def search(self, request: Any) -> Any:
        self._counters.increment("memory_search")
        return await self._inner.search(request)


class _EmptyMemorySearch:
    """无网络检索替身：返回空候选，不访问嵌入或向量端点。"""

    async def search(self, request: Any) -> Any:
        from contracts.memory import MemorySearchResponse

        return MemorySearchResponse(candidates=())


class CountingHttpImageClient:
    """包裹真实视觉 httpx 客户端，只统计下载次数并支持一次性故障注入。"""

    def __init__(
        self,
        inner: Any,
        counters: E2ECounters,
        faults: OneShotFaults,
    ) -> None:
        self._inner = inner
        self._counters = counters
        self._faults = faults

    def stream(self, method: str, url: str, **kwargs: Any) -> Any:
        self._counters.increment("vision_download")
        if self._faults.consume("download"):
            import httpx

            raise httpx.ConnectError("端到端测试注入的下载失败")
        return self._inner.stream(method, url, **kwargs)

    def __getattr__(self, name: str) -> Any:
        return getattr(self._inner, name)


# ---------------------------------------------------------------------------
# 配置
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class E2ERuntimeConfig:
    """从显式 JSON 文件读取的入口配置；凭据不经过命令行。"""

    shared_secret: str
    control_token: str
    database_url: str
    redis_url: str | None
    allowed_image_origins: tuple[str, ...]
    host: str = "127.0.0.1"
    port: int = 0
    schema: str = ""
    control_host: str = "127.0.0.1"
    control_port: int = 0
    scenario: str = "sufficient_single"
    vision_model: str = "e2e-vision-model"
    main_model: str = "e2e-main-model"
    side_model: str = "e2e-side-model"
    vision_prompt_version: str = "e2e-prompt-v1"
    vision_schema_version: str = "e2e-schema-v1"
    vision_download_read_timeout_seconds: float = 10.0

    @classmethod
    def from_file(cls, path: Path) -> "E2ERuntimeConfig":
        payload = json.loads(path.read_text(encoding="utf-8"))
        return cls(
            shared_secret=str(payload["shared_secret"]),
            control_token=str(payload["control_token"]),
            database_url=str(payload["database_url"]),
            redis_url=(
                None
                if payload.get("redis_url") in (None, "")
                else str(payload["redis_url"])
            ),
            allowed_image_origins=tuple(
                str(origin) for origin in payload["allowed_image_origins"]
            ),
            host=str(payload.get("host", "127.0.0.1")),
            port=int(payload.get("port", 0)),
            schema=str(payload.get("schema", "")),
            control_host=str(payload.get("control_host", "127.0.0.1")),
            control_port=int(payload.get("control_port", 0)),
            scenario=str(payload.get("scenario", "sufficient_single")),
            vision_model=str(payload.get("vision_model", "e2e-vision-model")),
            main_model=str(payload.get("main_model", "e2e-main-model")),
            side_model=str(payload.get("side_model", "e2e-side-model")),
            vision_prompt_version=str(
                payload.get("vision_prompt_version", "e2e-prompt-v1")
            ),
            vision_schema_version=str(
                payload.get("vision_schema_version", "e2e-schema-v1")
            ),
            vision_download_read_timeout_seconds=float(
                payload.get("vision_download_read_timeout_seconds", 10.0)
            ),
        )


# ---------------------------------------------------------------------------
# 装配
# ---------------------------------------------------------------------------

_SCHEMA_NAME_PATTERN = re.compile(r"[a-z][a-z0-9_]{0,62}")


def _search_path_connect_pool(schema: str):
    """
    构造把只读连接钉在独占 schema 上的连接工厂。

    Go 端为每一轮建立随机独占 schema，写池通过连接级 search_path 落在该
    schema 上；只读池若不钉，查询会落到 public，看到的是一张不存在的表。
    生产工厂把连接创建留了 ``connect_pool`` 注入口，这里只补一个会话参数，
    仍是同一个真实 asyncpg 连接池，没有替换仓储、SQL 或读取语义。

    schema 为空时返回 None，生产默认路径原样生效。
    """
    if not schema:
        return None

    if not _SCHEMA_NAME_PATTERN.fullmatch(schema):
        raise ValueError("e2e schema 名不合法")

    async def connect_pool(**kwargs: Any):
        import asyncpg  # 与生产工厂一致：真正建池时才导入驱动。

        return await asyncpg.create_pool(
            **kwargs,
            server_settings={"search_path": schema},
        )

    return connect_pool


class RuntimeHarness:
    """一次端到端运行持有的全部真实依赖与观察器。"""

    def __init__(
        self,
        *,
        config: E2ERuntimeConfig,
        app: FastAPI,
        scenario: ScenarioState,
        counters: E2ECounters,
        faults: OneShotFaults,
        closeables: tuple[Any, ...],
        context_repository: Any = None,
        uncached_context_repository: Any = None,
        redis_client: Any = None,
        observed_requests: Any = None,
    ) -> None:
        self.config = config
        self.app = app
        self.scenario = scenario
        self.counters = counters
        self.faults = faults
        # 正式上下文仓储（带 Redis 缓存）与其"关掉缓存"的孪生实例。
        # 两者共用同一个数据库连接池与同一份 schema，唯一差别是缓存开关，
        # 因此两者的差异只可能来自缓存读写，不会掺进别的变量。
        self.context_repository = context_repository
        self.uncached_context_repository = uncached_context_repository
        self.redis_client = redis_client
        self.observed_requests = observed_requests
        self._admin_redis_client: Any = None
        self._closeables = closeables
        self._closed = False

    async def _admin_redis(self) -> Any:
        """
        取一条测试私有的 Redis 管理连接。

        正式 Runtime 的 Redis 客户端按设计只有读能力；扰动缓存必须另走一条
        连接，这同时也保证了写只可能发生在本探针里、不会渗进生产路径。这条
        连接只读写本轮枚举出来的那一个精确键，既不扫描也不批量删除。
        """
        if self._admin_redis_client is None:
            import redis.asyncio as redis_asyncio

            self._admin_redis_client = redis_asyncio.from_url(
                self.config.redis_url,
            )

        return self._admin_redis_client

    def _observed_main_request(self) -> Any:
        """
        取业务路径刚刚用过的那一个主线上下文请求。

        不复刻 Go 侧的边界与数量计算：复刻出来的请求即使字段看起来一样，
        也可能拼出另一个缓存键，那样探针验证的就是另一份历史，而不是本轮
        这一份。这里直接用执行器自己交出来的请求。
        """
        request = getattr(self.observed_requests, "last_main", None)

        if request is None:
            raise _ProbeRefused("本轮还没有主线上下文请求可供探针复用")

        return request

    @staticmethod
    def _parse_round_cache_key(
        cache_key: str,
        request: Any,
    ) -> tuple[int, int, int]:
        """
        拆出本轮缓存键声明的边界、数量与数据版本，并核对资源段。

        键是 ``...:main:recent:<用户>:<会话>:before:<边界>:limit:<数量>:v:<版本>``。
        边界与数量不靠猜：它们就写在键里，而仓储读缓存时会自己重算一遍键，
        对不上就按未命中处理——所以探针拿错参数时只会读不到，不会读错。
        """
        parts = cache_key.split(":")

        expected_head = ["starway", "g7", "context", "v2", "main", "recent"]

        if len(parts) != 14 or parts[:6] != expected_head:
            raise _ProbeRefused("缓存键不是主线近期上下文的形状")

        if parts[6] != str(request.user.id) or parts[7] != str(
            request.conversation.id
        ):
            raise _ProbeRefused("缓存键不属于本轮用户与会话")

        if parts[8] != "before" or parts[10] != "limit" or parts[12] != "v":
            raise _ProbeRefused("缓存键的边界／数量／版本段位置不符")

        try:
            boundary = int(parts[9])

            limit = int(parts[11])

            data_version = int(parts[13])
        except (IndexError, ValueError):
            raise _ProbeRefused("缓存键的边界／数量／版本不是整数")

        if boundary < 1 or limit < 1 or data_version < 1:
            raise _ProbeRefused("缓存键的边界／数量／版本超出有效范围")

        return boundary, limit, data_version

    async def _read_main_history(
        self,
        repository: Any,
        request: Any,
        *,
        boundary: int,
        limit: int,
        data_version: int,
    ) -> Any:
        """
        用正式仓储读一次主线历史。

        这里直接调仓储读取历史缓存的内部方法，而不是 ``load()``：``load()``
        会先要求"本轮运行仍处于 running"，而探针跑在运行结束之后，天然过不了
        那道闸。历史缓存的选择（命中还是回退）在两者中是同一个方法，
        所以结论不受影响；这个取舍在验收报告里如实披露。
        """
        return await repository._load_main_history(
            request,
            data_version=data_version,
            boundary=boundary,
            limit=limit,
        )

    async def probe_context(
        self,
        *,
        cache_key: str = "",
        marker: str = "",
    ) -> dict[str, Any]:
        """
        对业务路径刚用过的那份历史来源做一次"缓存读数 vs 数据库读数"的对照。

        两条读数都出自正式 ``RuntimeContextRepository``：一条带 Redis 缓存，
        另一条共用同一个池、同一个 schema，只把缓存关掉。因此两者之间的差异
        只可能来自缓存读写，不会掺进别的变量。
        """
        request = self._observed_main_request()

        if not marker:
            raise _ProbeRefused("未提供合成标记")

        boundary, limit, data_version = self._parse_round_cache_key(
            cache_key,
            request,
        )

        cached_turns = await self._read_main_history(
            self.context_repository,
            request,
            boundary=boundary,
            limit=limit,
            data_version=data_version,
        )
        database_turns = await self._read_main_history(
            self.uncached_context_repository,
            request,
            boundary=boundary,
            limit=limit,
            data_version=data_version,
        )

        cached_dump = _turns_to_canonical(cached_turns)
        database_dump = _turns_to_canonical(database_turns)

        differences = _collect_probe_differences(cached_dump, database_dump)

        return {
            "cached": cached_dump,
            "database": database_dump,
            "agreement": not differences,
            "differences": differences,
            "marker": await self._probe_cache_read(
                request,
                cache_key=cache_key,
                marker=marker,
                boundary=boundary,
                limit=limit,
                data_version=data_version,
                database_dump=database_dump,
            ),
        }

    async def _probe_cache_read(
        self,
        request: Any,
        *,
        cache_key: str,
        marker: str,
        boundary: int,
        limit: int,
        data_version: int,
        database_dump: Any,
    ) -> dict[str, Any]:
        """
        证明"缓存读取"是本轮真实的 Redis 读取，而不是恰好与数据库相同。

        做法：把本轮缓存原文里那条投影字段换成合成标记再读一次。标记只存在于
        Redis 里，数据库不可能含有它——所以只要读数里出现了标记，这次读取就
        必然走了 Redis。读完立刻用原始字节还原，连原 TTL 一起放回去。
        """
        if self.redis_client is None:
            raise _ProbeRefused("本轮没有配置 Redis，无法验证缓存命中")

        admin = await self._admin_redis()

        projections = _collect_projections(database_dump)
        if len(projections) != 1:
            raise _ProbeRefused(
                f"数据库侧可见投影数={len(projections)}，期望恰好 1 条"
            )

        original = await admin.get(cache_key)
        if original is None:
            raise _ProbeRefused("本轮缓存键不存在")

        raw = original if isinstance(original, bytes) else str(original).encode()

        try:
            envelope = json.loads(raw.decode("utf-8"))
        except Exception:
            raise _ProbeRefused("缓存原文不是 JSON，拒绝扰动")

        # 在已解析的结构里替换，而不是在原始字节里做子串替换：投影在 JSON 里
        # 可能被转义，字节级替换会落空或替换到别的地方。
        if _replace_string(envelope, projections[0], marker) != 1:
            raise _ProbeRefused("缓存原文里投影字段出现次数不为 1，拒绝扰动")

        perturbed = json.dumps(envelope, ensure_ascii=False).encode("utf-8")

        async def write(value: bytes) -> None:
            # keepttl 让这次写入不动原键的存活时间：扰动是临时的，
            # 不能顺手把本轮缓存变成永久键。
            await admin.set(cache_key, value, keepttl=True)

        await write(perturbed)

        try:
            reloaded = await self._read_main_history(
                self.context_repository,
                request,
                boundary=boundary,
                limit=limit,
                data_version=data_version,
            )
            surfaced = _collect_projections(
                _turns_to_canonical(reloaded)
            )
        finally:
            await write(raw)

        restored = await admin.get(cache_key)
        restored_bytes = (
            restored if isinstance(restored, bytes) else str(restored).encode()
        )

        return {
            "surfaced": surfaced == [marker],
            "projections_seen": len(surfaced),
            "restored": restored_bytes == raw,
        }

    async def close(self) -> None:
        if self._closed:
            return
        self._closed = True

        if self._admin_redis_client is not None:
            with contextlib.suppress(Exception):
                await self._admin_redis_client.aclose()

            self._admin_redis_client = None

        for resource in reversed(self._closeables):
            with contextlib.suppress(Exception):
                await resource.close()

    async def state(self) -> dict[str, Any]:
        snapshot = self.counters.snapshot()
        return {
            "ready": True,
            "scenario": self.scenario.name,
            "vision_script": list(self.scenario.script),
            "faults": self.faults.snapshot(),
            **snapshot,
        }


async def build_runtime_harness(config: E2ERuntimeConfig) -> RuntimeHarness:
    """按生产接缝装配真实依赖，只替换模型与工具边界。"""
    from core.runtime_config import (
        AGENT_RUNTIME_DATABASE_URL_ENV,
        AGENT_RUNTIME_MODEL_API_KEY_ENV,
        AGENT_RUNTIME_REDIS_URL_ENV,
        AGENT_RUNTIME_SHARED_SECRET_ENV,
        AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV,
        AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV,
        AGENT_RUNTIME_VISION_MODEL_ENV,
        AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV,
        AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV,
        AgentRuntimeDatabaseSettings,
        AgentRuntimeMemorySettings,
        AgentRuntimeSettings,
    )
    from core.runtime_database import create_runtime_database_pool
    from core.runtime_redis import create_runtime_redis_client
    from runtime_app import create_runtime_app
    from services.runtime_context_repository import RuntimeContextRepository
    from services.runtime_dependencies import (
        RuntimeDependencyLifecycle,
        RuntimeHealthSnapshot,
    )
    from services.runtime_executor import (
        RuntimeWorkflowExecutor,
        build_runtime_workflow_dependencies,
    )
    from services.runtime_stream_service import RuntimeStreamService
    from services.vision_analysis_service import VisionAnalysisService
    from services.vision_image_loader import (
        VisionImageLoader,
        create_vision_http_client,
    )

    counters = E2ECounters()
    faults = OneShotFaults()
    scenario = ScenarioState()
    observed_requests = ObservedContextRequests()
    scenario.apply(config.scenario)

    # 视觉能力显式打开来源白名单：只允许本轮注入的精确来源，不放宽成任意主机。
    settings_environment: dict[str, str] = {
        AGENT_RUNTIME_SHARED_SECRET_ENV: config.shared_secret,
        AGENT_RUNTIME_VISION_MODEL_ENV: config.vision_model,
        AGENT_RUNTIME_VISION_PROMPT_VERSION_ENV: config.vision_prompt_version,
        AGENT_RUNTIME_VISION_SCHEMA_VERSION_ENV: config.vision_schema_version,
        AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS_ENV: ",".join(
            config.allowed_image_origins
        ),
        AGENT_RUNTIME_VISION_DOWNLOAD_READ_TIMEOUT_SECONDS_ENV: str(
            config.vision_download_read_timeout_seconds
        ),
    }
    # 显式保证不会读取到真实模型凭据：假模型不需要密钥。
    settings_environment.pop(AGENT_RUNTIME_MODEL_API_KEY_ENV, None)

    settings = AgentRuntimeSettings.from_environment(settings_environment)

    database_settings = AgentRuntimeDatabaseSettings.from_environment(
        {AGENT_RUNTIME_DATABASE_URL_ENV: config.database_url}
    )
    database_pool = await create_runtime_database_pool(
        database_settings,
        connect_pool=_search_path_connect_pool(config.schema),
    )

    redis_client = None
    redis_read_timeout = 0.5
    if config.redis_url:
        memory_settings = AgentRuntimeMemorySettings.from_environment(
            {AGENT_RUNTIME_REDIS_URL_ENV: config.redis_url}
        )
        redis_client = create_runtime_redis_client(memory_settings)
        redis_read_timeout = memory_settings.redis_read_timeout_seconds

    real_context_repository = RuntimeContextRepository(
        database_pool,
        redis_client=redis_client,
        redis_read_timeout_seconds=redis_read_timeout,
    )

    # 同源的无缓存读数：同一个连接池、同一份数据，只把 Redis 客户端摘掉。
    # 禁用缓存走的是仓储自己的"未配置 Redis"分支，既不依赖生产开关，
    # 也不去停用户的 Redis。
    uncached_context_repository = RuntimeContextRepository(
        database_pool,
        redis_client=None,
        redis_read_timeout_seconds=redis_read_timeout,
    )

    real_http_client = create_vision_http_client(settings)
    counted_http_client = CountingHttpImageClient(
        real_http_client,
        counters,
        faults,
    )
    vision_service = VisionAnalysisService(
        settings=settings,
        loader=VisionImageLoader(
            settings=settings,
            client=counted_http_client,  # type: ignore[arg-type]
        ),
        client=FakeVisionModelClient(
            scenario=scenario,
            counters=counters,
            faults=faults,
        ),
    )

    main_dependencies = build_fake_main_dependencies(
        config=config,
        scenario=scenario,
        counters=counters,
        faults=faults,
    )
    side_dependencies = build_fake_side_dependencies(
        config=config,
        scenario=scenario,
        counters=counters,
        faults=faults,
    )

    dependencies = build_runtime_workflow_dependencies(
        context_repository=CountingContextRepository(  # type: ignore[arg-type]
            real_context_repository,
            counters,
            observed_requests,
        ),
        main=main_dependencies,
        side=side_dependencies,
        vision_analysis_service=vision_service,
        memory_search_service=CountingMemorySearchService(  # type: ignore[arg-type]
            _EmptyMemorySearch(),
            counters,
        ),
        closeables=(),
    )

    executor = RuntimeWorkflowExecutor(dependencies)
    stream_service = RuntimeStreamService(executor)

    # 复用生产生命周期类：数据库与 Redis 的可用性由它自己去真实探测，
    # 本入口只如实声明工作流与模型这一层对本进程而言已装配完成——
    # 工作流是生产执行器本身，模型是本轮显式注入的可控假模型，
    # 二者在隔离进程里都是真实可用的，不存在掩盖故障的降级。
    lifecycle = RuntimeDependencyLifecycle(
        dependencies=dependencies,
        health=RuntimeHealthSnapshot(
            database="unavailable",
            model="available",
            workflow="available",
            rag="unavailable",
            redis="disabled" if redis_client is None else "unavailable",
        ),
        stream_service=stream_service,
        database_pool=database_pool,
        redis_client=redis_client,
        memory_search_service=dependencies.memory_search_service,
    )

    app = create_runtime_app(
        settings,
        stream_service,
        runtime_lifecycle=lifecycle,
    )

    async def close_pool() -> None:
        await database_pool.close()

    closeables: list[Any] = [_CloseAdapter(close_pool)]
    if redis_client is not None:
        closeables.append(_CloseAdapter(redis_client.close))

    class _HttpClose:
        async def close(self) -> None:
            await real_http_client.aclose()

    closeables.append(_HttpClose())

    return RuntimeHarness(
        config=config,
        app=app,
        scenario=scenario,
        counters=counters,
        faults=faults,
        closeables=tuple(closeables),
        context_repository=real_context_repository,
        uncached_context_repository=uncached_context_repository,
        redis_client=redis_client,
        observed_requests=observed_requests,
    )


class _CloseAdapter:
    """把任意可等待的关闭函数适配成 ``await resource.close()``。"""

    def __init__(self, closer: Any) -> None:
        self._closer = closer

    async def close(self) -> None:
        result = self._closer()
        if asyncio.iscoroutine(result):
            await result


# ---------------------------------------------------------------------------
# 上下文读数探针：缓存命中 vs 数据库回退
# ---------------------------------------------------------------------------


class _ProbeRefused(RuntimeError):
    """探针给不出可信结论时抛出。

    调用方必须把它当成失败：探针被拒绝和探针说"一致"是两件事，
    不能让"探不了"悄悄变成"通过了"。
    """


def _instant_to_canonical(value: Any) -> str:
    """
    把时间戳归一成 UTC 瞬时文本。

    缓存里的时间由 Go 序列化，数据库里的是 Python 时间对象，两者的文本形状
    本来就不同（带不带 Z、小数位多少）。要比的是同一个瞬时，不是同一段文字。
    解析不动就原样返回：形状怪异的取值照常暴露，不在这里被抹平。
    """
    from datetime import datetime, timezone

    text = value.isoformat() if hasattr(value, "isoformat") else str(value)

    try:
        parsed = datetime.fromisoformat(text.replace("Z", "+00:00"))
    except ValueError:
        return text

    if parsed.tzinfo is None:
        return text

    return parsed.astimezone(timezone.utc).isoformat()


def _message_to_canonical(message: Any) -> dict[str, Any]:
    """把一条历史消息摊平成可逐字段比较的字面量。"""
    return {
        "id": str(message.id),
        "sequence_number": message.sequence_number,
        "role": message.role,
        "content": message.content,
        "status": message.status,
        "created_at": _instant_to_canonical(message.created_at),
    }


def _turns_to_canonical(turns: Any) -> list[dict[str, Any]]:
    """把一次主线历史读取摊平成可逐字段比较的结构。"""
    return [
        {
            "user_message": _message_to_canonical(turn.user_message),
            "assistant_message": _message_to_canonical(
                turn.assistant_message
            ),
            "vision_context": (
                None
                if turn.vision_context is None
                else {
                    "status": turn.vision_context.status,
                    "compact_projection": (
                        turn.vision_context.compact_projection
                    ),
                }
            ),
        }
        for turn in turns
    ]


def _collect_projections(dump: Any) -> list[str]:
    """取出读数里全部非空视觉投影，供标记探针与差异比对使用。"""
    projections: list[str] = []

    for turn in dump:
        vision = turn.get("vision_context")
        if vision and vision.get("compact_projection"):
            projections.append(vision["compact_projection"])

    return projections


def _replace_string(node: Any, old: str, new: str) -> int:
    """
    在已解析的 JSON 里把恰好等于 ``old`` 的字符串换成 ``new``，返回替换次数。

    只在值位置做整串相等匹配：不做子串替换，避免命中"恰好包含这段文字"的
    别的字段，把扰动扩散到意料之外的地方。
    """
    if isinstance(node, dict):
        count = 0

        for key, value in node.items():
            if isinstance(value, str):
                if value == old:
                    node[key] = new
                    count += 1
            else:
                count += _replace_string(value, old, new)

        return count

    if isinstance(node, list):
        count = 0

        for index, item in enumerate(node):
            if isinstance(item, str):
                if item == old:
                    node[index] = new
                    count += 1
            else:
                count += _replace_string(item, old, new)

        return count

    return 0


def _collect_probe_differences(
    cached: Any,
    database: Any,
    *,
    path: str = "history",
) -> list[str]:
    """
    递归列出两条读数的逐字段差异。

    差异描述里只出现字段路径与取值长度，不回显正文：投影字段本身可能
    含有题目内容，把差异打进测试日志等于换了个地方泄露。
    """
    if type(cached) is not type(database):
        return [f"{path}: 类型不同"]

    if isinstance(cached, dict):
        differences: list[str] = []

        for key in sorted(set(cached) | set(database)):
            if key not in cached or key not in database:
                differences.append(f"{path}.{key}: 只在一侧存在")
                continue

            differences.extend(
                _collect_probe_differences(
                    cached[key],
                    database[key],
                    path=f"{path}.{key}",
                )
            )

        return differences

    if isinstance(cached, list):
        if len(cached) != len(database):
            return [f"{path}: 条目数不同"]

        differences = []

        for index, (left, right) in enumerate(zip(cached, database)):
            differences.extend(
                _collect_probe_differences(
                    left,
                    right,
                    path=f"{path}[{index}]",
                )
            )

        return differences

    if cached != database:
        return [
            f"{path}: 取值不同"
            f"（长度 {len(str(cached))} vs {len(str(database))}）"
        ]

    return []


# ---------------------------------------------------------------------------
# 控制面
# ---------------------------------------------------------------------------


def create_control_app(
    *,
    harness: RuntimeHarness,
    shutdown: "ShutdownSignal",
) -> FastAPI:
    """控制面只绑定回环地址，并要求独立随机令牌。"""
    control = FastAPI(title="Starway E2E Control", docs_url=None, redoc_url=None,
                      openapi_url=None)

    @control.middleware("http")
    async def require_token(request: Request, call_next: Any) -> Any:
        provided = request.headers.get(CONTROL_TOKEN_HEADER, "")
        expected = harness.config.control_token
        if len(provided) != len(expected) or not _constant_time_equal(
            provided, expected
        ):
            return JSONResponse(
                status_code=403,
                content={"code": "control_forbidden"},
            )
        return await call_next(request)

    @control.get("/control/health")
    async def control_health() -> JSONResponse:
        return JSONResponse(content={"ready": True})

    @control.get("/control/state")
    async def control_state() -> JSONResponse:
        return JSONResponse(content=await harness.state())

    @control.post("/control/scenario")
    async def control_scenario(request: Request) -> JSONResponse:
        payload = await request.json()
        name = str(payload.get("name", ""))
        try:
            harness.scenario.apply(name)
        except ValueError:
            return JSONResponse(
                status_code=400,
                content={"code": "unknown_scenario"},
            )
        harness.counters.reset()
        harness.faults.clear()
        return JSONResponse(content=await harness.state())

    @control.post("/control/reset")
    async def control_reset() -> JSONResponse:
        harness.counters.reset()
        harness.faults.clear()
        return JSONResponse(content=await harness.state())

    @control.post("/control/fault")
    async def control_fault(request: Request) -> JSONResponse:
        payload = await request.json()
        name = str(payload.get("name", ""))
        if name not in _FAULT_NAMES:
            return JSONResponse(
                status_code=400,
                content={"code": "unknown_fault"},
            )
        harness.faults.arm(name, int(payload.get("count", 1)))
        return JSONResponse(content=await harness.state())

    @control.post("/control/context-probe")
    async def control_context_probe(request: Request) -> JSONResponse:
        """
        对业务路径刚用过的那份历史来源做一次"缓存读数 vs 数据库读数"的对照，
        并做缓存原文扰动，证明这一次读到的确实是本轮写进 Redis 的业务数据。

        拒绝探针时返回 409 而不是 200：调用方必须把这个状态当成失败，
        不能让"探不了"退化成"通过了"。
        """
        payload = await request.json()

        try:
            result = await harness.probe_context(
                cache_key=str(payload.get("cache_key", "")),
                marker=str(payload.get("marker", "")),
            )
        except _ProbeRefused as refusal:
            return JSONResponse(
                status_code=409,
                content={
                    "code": "probe_refused",
                    # 拒绝原因只含结构计数，不含题目或投影正文。
                    "detail": str(refusal),
                },
            )

        return JSONResponse(content=result)

    @control.post("/control/shutdown")
    async def control_shutdown() -> JSONResponse:
        shutdown.request()
        return JSONResponse(content={"stopping": True})

    return control


_FAULT_NAMES = frozenset(
    {
        "download",
        "vision_unavailable",
        "vision_invalid",
        "plan",
        "generator",
        "verification",
        "answer_stream_mid",
    }
)


def _constant_time_equal(left: str, right: str) -> bool:
    import hmac

    return hmac.compare_digest(left.encode("utf-8"), right.encode("utf-8"))


class ShutdownSignal:
    """跨线程的收敛信号：信号处理器与请求处理器都只置位。"""

    def __init__(self) -> None:
        self._event = asyncio.Event()

    def request(self) -> None:
        self._event.set()

    async def wait(self) -> None:
        await self._event.wait()


# ---------------------------------------------------------------------------
# 进程入口
# ---------------------------------------------------------------------------


def _pin_legacy_environment() -> None:
    """把旧 Web 栈的导入期引擎钉在惰性端点上。

    ``services.runtime_executor`` 在导入期经 ``agent.workflow`` 触发旧
    ``core.database`` 与 ``models`` 链，而该模块在导入时就用 ``DATABASE_URL``
    构造 SQLAlchemy 异步引擎、用 ``REDIS_URL`` 构造 Redis 客户端。Runtime
    主线并不使用这两个对象：``run_agent_core_stream`` 用的是注入的
    ``context_loader``，旧 ``load_agent_context`` 只属于另一个公开入口。

    因此这里把它们显式钉在**不可能连到真实库**的惰性端点上，而不是让它们
    指向本轮的隔离 schema。这样做的收益是：一旦"主线不碰旧 DAO"这条不变式
    被破坏，故障会当场炸在本地内存库上，而不是悄悄读写共享实例。
    """
    os.environ["DATABASE_URL"] = "sqlite+aiosqlite:///:memory:"
    os.environ["REDIS_URL"] = "redis://127.0.0.1:1/0"


def _bind_listener(host: str, port: int) -> tuple[socket.socket, int]:
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.bind((host, port))
    sock.listen(128)
    return sock, int(sock.getsockname()[1])


async def run_runtime_entry(config: E2ERuntimeConfig) -> int:
    import uvicorn

    _pin_legacy_environment()

    harness = await build_runtime_harness(config)
    shutdown = ShutdownSignal()

    runtime_socket, runtime_port = _bind_listener(config.host, config.port)
    control_socket, control_port = _bind_listener(
        config.control_host,
        config.control_port,
    )

    control_app = create_control_app(harness=harness, shutdown=shutdown)

    runtime_server = uvicorn.Server(
        uvicorn.Config(
            harness.app,
            log_level="warning",
            access_log=False,
            lifespan="on",
        )
    )
    control_server = uvicorn.Server(
        uvicorn.Config(
            control_app,
            log_level="warning",
            access_log=False,
            lifespan="off",
        )
    )

    loop = asyncio.get_running_loop()
    for signal_name in ("SIGTERM", "SIGINT"):
        signal_number = getattr(signal_module(), signal_name, None)
        if signal_number is None:
            continue
        try:
            loop.add_signal_handler(signal_number, shutdown.request)
        except (NotImplementedError, ValueError):
            # 部分平台（例如 Windows）没有 add_signal_handler：
            # 退回到标准信号处理器，只把置位动作投递回事件循环。
            signal_module().signal(
                signal_number,
                lambda *_: loop.call_soon_threadsafe(shutdown.request),
            )

    runtime_task = asyncio.create_task(
        runtime_server.serve(sockets=[runtime_socket])
    )
    control_task = asyncio.create_task(
        control_server.serve(sockets=[control_socket])
    )

    # 就绪握手：只有两个监听器都开始接受连接才算就绪，不用固定 sleep。
    await _await_started(runtime_server, control_server)

    handshake = {
        "base_url": f"http://{config.host}:{runtime_port}",
        "control_url": f"http://{config.control_host}:{control_port}",
        "pid": _current_pid(),
    }
    sys.stdout.write(f"{READY_MARKER} {json.dumps(handshake)}\n")
    sys.stdout.flush()

    try:
        await shutdown.wait()
    finally:
        for server in (runtime_server, control_server):
            server.should_exit = True
        with contextlib.suppress(Exception):
            await asyncio.wait_for(
                asyncio.gather(runtime_task, control_task),
                timeout=15,
            )
        with contextlib.suppress(Exception):
            runtime_socket.close()
        with contextlib.suppress(Exception):
            control_socket.close()
        await harness.close()

    return 0


async def _await_started(
    *servers: Any,
    timeout_seconds: float = 15.0,
) -> None:
    """有界等待 uvicorn 真正开始服务，不用固定睡眠。"""

    async def wait_one(server: Any) -> None:
        while not server.started:
            if server.should_exit:
                raise RuntimeError("Runtime 监听器在就绪前退出")
            await asyncio.sleep(0.01)

    await asyncio.wait_for(
        asyncio.gather(*(wait_one(server) for server in servers)),
        timeout=timeout_seconds,
    )


def signal_module() -> Any:
    import signal

    return signal


def _current_pid() -> int:
    import os

    return os.getpid()


async def probe_current_database(env_name: str) -> int:
    """
    实连一次，把服务端认定的当前库名打到标准输出。

    只做这一件事：不建 schema、不写任何数据、不读取任何业务行。

    为什么必须实连：连接串路径上的库名与驱动真正连上的库可以不是同一个
    （例如 query 参数覆盖库名）。``SELECT current_database()`` 问的是服务端，
    驱动对连接串做过任何改写都躲不过这一问。

    连接串只从环境变量读，绝不进命令行参数（命令行会出现在进程列表里）；
    失败时只回错误类型名，不回异常原文——原文可能复述连接串。
    """
    dsn = os.environ.get(env_name, "")
    if not dsn:
        print("db_probe_failed=unset_env", file=sys.stderr)
        return 2

    try:
        import asyncpg  # 与生产工厂一致：真正要连时才导入驱动。
    except ModuleNotFoundError:
        print("db_probe_failed=missing_driver", file=sys.stderr)
        return 2

    connection: Any = None

    try:
        connection = await asyncio.wait_for(
            asyncpg.connect(dsn=dsn),
            timeout=DB_PROBE_TIMEOUT_SECONDS,
        )
        database_name = await asyncio.wait_for(
            connection.fetchval("SELECT current_database()"),
            timeout=DB_PROBE_TIMEOUT_SECONDS,
        )
    except Exception as exc:  # noqa: BLE001 - 只回类型名，不回原文
        print(
            f"db_probe_failed={type(exc).__name__}",
            file=sys.stderr,
        )
        return 2
    finally:
        if connection is not None:
            with contextlib.suppress(Exception):
                await connection.close()

    print(f"{DB_PROBE_OUTPUT_PREFIX}{database_name}")
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="AI 图片输入端到端验收的测试 Runtime 入口",
    )
    parser.add_argument(
        "--config",
        help="显式 JSON 配置文件的绝对路径；凭据只从这里读取",
    )
    parser.add_argument(
        "--db-probe",
        metavar="ENV_VAR_NAME",
        help=(
            "只做一次实连探测：从该环境变量读连接串，"
            "连上后打印服务端 current_database()"
        ),
    )
    arguments = parser.parse_args(argv)

    if arguments.db_probe is not None:
        return asyncio.run(probe_current_database(arguments.db_probe))

    if arguments.config is None:
        parser.error("必须提供 --config 或 --db-probe")

    config = E2ERuntimeConfig.from_file(Path(arguments.config))
    try:
        return asyncio.run(run_runtime_entry(config))
    except KeyboardInterrupt:  # pragma: no cover - 交互式中断
        return 130


if __name__ == "__main__":
    raise SystemExit(main())
