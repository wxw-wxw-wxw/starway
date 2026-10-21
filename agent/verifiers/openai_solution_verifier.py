"""
OpenAI-compatible Solution Verification Agent。

该模块负责：

1. 将 SolutionDraft、确定性验证报告和知识上下文发送给模型；
2. 要求模型只返回结构化 JSON；
3. 提取 JSON；
4. 使用 Pydantic 校验为 SolutionVerificationReport；
5. 将模型调用、JSON 解析和 Schema 校验错误统一转换为
   SolutionVerificationError。

该模块只负责“审查”，不会直接修改 SolutionDraft。
"""

import json
import re
from typing import Any
from core.logger import logger

from pydantic import ValidationError

from agent.schemas import (
    AgentState,
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionVerificationReport,
    EducationStage,
    SubjectType,
)
from agent.verifiers.solution_agent_base import (
    SolutionVerificationError,
)
from agent.prompts.verification import build_verification_system_prompt
from agent.conversation_context import build_stage_messages
from services.token_budget import ContextBudgetExceeded

class OpenAISolutionVerificationAgent:
    """
    使用 OpenAI-compatible Chat Completions API
    实现结构化解答审查。
    """

    def __init__(
        self,
        *,
        client: Any,
        model: str,
        temperature: float = 0.1,
    ) -> None:
        """
        初始化 Verification Agent。

        Args:
            client:
                OpenAI-compatible 异步客户端。

            model:
                用于审查结构化解答的模型名称。

            temperature:
                审查任务温度。
                默认使用较低温度以降低结果随机性。
        """
        self._client = client
        self._model = model
        self._temperature = temperature

    async def verify(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage | None,        
        solution_draft: SolutionDraft,
        deterministic_report: (
            DeterministicVerificationReport | None
        ),
        knowledge_context: str,
        conversation_state: AgentState | None = None,
    ) -> SolutionVerificationReport:
        """
        调用模型并返回经过 Pydantic 校验的审查报告。

        Raises:
            SolutionVerificationError:
                模型调用失败、返回内容为空、
                JSON 无法解析或 Schema 校验失败。
        """
        if not question.strip():
            raise SolutionVerificationError(
                "用户问题不能为空"
            )

        user_prompt = self._build_user_prompt(
            question=question,
            education_stage=education_stage,
            subject=subject,
            solution_draft=solution_draft,
            deterministic_report=deterministic_report,
            knowledge_context=knowledge_context,
        )
        system_prompt = (
            build_verification_system_prompt(
                subject=subject,
                education_stage=education_stage,
            )
        )
        try:
            response = (
                await self._client.chat.completions.create(
                    model=self._model,
                    temperature=self._temperature,
                    stream=False,
                    extra_body={
                        "thinking": {
                            "type": "disabled",
                        }
                    },
                    messages=(
                        build_stage_messages(
                            state=conversation_state,
                            system_prompt=system_prompt,
                            current_payload=user_prompt,
                            include_personalization=False,
                            include_retrieval_candidates=False,
                        )
                        if conversation_state is not None
                        else [
                            {"role": "system", "content": system_prompt},
                            {"role": "user", "content": user_prompt},
                        ]
                    ),
                )
            )
        except ContextBudgetExceeded:
            raise
        except Exception as exc:
            raise SolutionVerificationError(
                "Verification Agent 模型调用失败"
            ) from exc

        content = self._extract_response_content(
            response
        )

        json_payload = self._extract_json_payload(
            content
        )

        try:
            return (
                SolutionVerificationReport
                .model_validate_json(json_payload)
            )
        except ValidationError as exc:
            raise SolutionVerificationError(
                "Verification Agent 返回内容"
                "不符合验证报告 Schema"
            ) from exc

    @staticmethod
    def _build_user_prompt(
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage | None,
        solution_draft: SolutionDraft,
        deterministic_report: (
            DeterministicVerificationReport | None
        ),
        knowledge_context: str,
    ) -> str:
        """
        构造 Verification Agent 用户消息。

        使用 JSON 序列化结构化对象，
        避免手工拼接字段造成遗漏。
        """
        stage_text = (
            education_stage
            if education_stage is not None
            else "unspecified"
        )

        draft_json = solution_draft.model_dump_json(
            indent=2
        )

        if deterministic_report is None:
            deterministic_json = "null"
        else:
            deterministic_json = (
                deterministic_report.model_dump_json(
                    indent=2
                )
            )

        normalized_knowledge = (
            knowledge_context.strip()
            or "未提供教材或知识库资料。"
        )

        return (
            "请审查以下结构化解答。\n\n"
            f"【当前学科】\n{subject}\n"
            f"【当前教育学段】\n{stage_text}\n\n"
            f"【用户原始问题】\n{question.strip()}\n\n"
            f"【SolutionDraft】\n{draft_json}\n\n"
            "【DeterministicVerificationReport】\n"
            f"{deterministic_json}\n\n"
            "【教材或知识库资料】\n"
            f"{normalized_knowledge}"
        )

    @staticmethod
    def _extract_response_content(
        response: Any,
    ) -> str:
        """
        从 OpenAI-compatible response 中提取文本内容。

        当响应内容为空时记录 choices、finish_reason
        和 message，便于排查真实模型的响应结构。
        """
        choices = getattr(
            response,
            "choices",
            None,
        )

        if not choices:
            logger.warning(
                "Verification Agent 响应中 choices 为空："
                "response={!r}",
                response,
            )

            raise SolutionVerificationError(
                "Verification Agent 返回结果为空"
            )

        choice = choices[0]

        finish_reason = getattr(
            choice,
            "finish_reason",
            None,
        )

        message = getattr(
            choice,
            "message",
            None,
        )

        if message is None:
            logger.warning(
                "Verification Agent 响应中 message 为空："
                "finish_reason={}, choice={!r}",
                finish_reason,
                choice,
            )

            raise SolutionVerificationError(
                "Verification Agent 返回结果为空"
            )

        content = getattr(
            message,
            "content",
            None,
        )

        if isinstance(content, str):
            normalized_content = content.strip()

            if normalized_content:
                return normalized_content

        reasoning_content = getattr(
            message,
            "reasoning_content",
            None,
        )

        if isinstance(reasoning_content, str):
            normalized_reasoning = (
                reasoning_content.strip()
            )

            if normalized_reasoning:
                logger.debug(
                    "Verification Agent message.content 为空，"
                    "使用 reasoning_content："
                    "finish_reason={}",
                    finish_reason,
                )

                return normalized_reasoning

        logger.warning(
            "Verification Agent 未返回可用文本："
            "finish_reason={}, "
            "content={!r}, "
            "reasoning_content={!r}, "
            "message={!r}",
            finish_reason,
            content,
            reasoning_content,
            message,
        )

        raise SolutionVerificationError(
            "Verification Agent 返回结果为空"
        )



    @staticmethod
    def _extract_json_payload(
        content: str,
    ) -> str:
        """
        从模型文本中提取 JSON 对象。

        正常情况下模型应只返回 JSON。
        为兼容部分 OpenAI-compatible 模型，
        这里也接受 JSON Markdown 代码块，
        或 JSON 前后存在少量额外文本的情况。

        解析出的内容仍会交给 Pydantic 严格校验。
        """
        normalized = content.strip()

        code_block_match = re.fullmatch(
            r"```(?:json)?\s*(.*?)\s*```",
            normalized,
            flags=re.DOTALL | re.IGNORECASE,
        )

        if code_block_match is not None:
            normalized = (
                code_block_match.group(1).strip()
            )

        start = normalized.find("{")
        end = normalized.rfind("}")

        if start == -1 or end == -1 or start > end:
            raise SolutionVerificationError(
                "Verification Agent 返回内容"
                "不包含合法 JSON 对象"
            )

        payload = normalized[start:end + 1]

        try:
            parsed = json.loads(payload)
        except json.JSONDecodeError as exc:
            raise SolutionVerificationError(
                "Verification Agent 返回 JSON 无法解析"
            ) from exc

        if not isinstance(parsed, dict):
            raise SolutionVerificationError(
                "Verification Agent 返回结果"
                "必须是 JSON 对象"
            )

        return payload
