"""
OpenAI-compatible Solution Revision Agent。

该模块负责：

1. 接收当前 SolutionDraft；
2. 接收 Verification Agent 给出的明确问题；
3. 结合确定性数学验证报告和知识上下文；
4. 请求模型生成修正后的完整 SolutionDraft；
5. 提取 JSON；
6. 使用 Pydantic 校验结果；
7. 将调用、解析和 Schema 错误统一转换为 SolutionRevisionError。

Revision Agent 只负责定向修改当前草稿，
不能自行决定是否通过验证。
"""

import json
import re
from typing import Any

from pydantic import ValidationError

from agent.revisers.base import (
    SolutionRevisionError,
)
from agent.schemas import (
    AgentState,
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionVerificationReport,
    EducationStage,
    SubjectType,
)
from agent.prompts.revision import build_revision_system_prompt
from agent.conversation_context import build_stage_messages
from services.token_budget import ContextBudgetExceeded



class OpenAISolutionRevisionAgent:
    """
    使用 OpenAI-compatible Chat Completions API
    实现结构化解答 Revision。
    """

    def __init__(
        self,
        *,
        client: Any,
        model: str,
        temperature: float = 0.1,
    ) -> None:
        """
        初始化 Revision Agent。

        Args:
            client:
                OpenAI-compatible 异步客户端。

            model:
                Revision 使用的模型。

            temperature:
                Revision 温度。
                默认保持较低随机性。
        """
        self._client = client
        self._model = model
        self._temperature = temperature

    async def revise(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage | None, 
        solution_draft: SolutionDraft,
        verification_report: SolutionVerificationReport,
        deterministic_report: (
            DeterministicVerificationReport | None
        ),
        knowledge_context: str,
        conversation_state: AgentState | None = None,
    ) -> SolutionDraft:
        """
        根据 Verification Report 修正 SolutionDraft。

        Raises:
            SolutionRevisionError:
                输入状态不合法、模型调用失败、
                JSON 解析失败或结果不符合 SolutionDraft Schema。
        """
        if not question.strip():
            raise SolutionRevisionError(
                "用户问题不能为空"
            )

        if verification_report.decision != "revision_required":
            raise SolutionRevisionError(
                "只有 revision_required 报告可以执行 Revision"
            )

        user_prompt = self._build_user_prompt(
            question=question,
            subject=subject,
            education_stage=education_stage,
            solution_draft=solution_draft,
            verification_report=verification_report,
            deterministic_report=deterministic_report,
            knowledge_context=knowledge_context,
        )

        system_prompt = build_revision_system_prompt(
            subject=subject,
            education_stage=education_stage,
        )

        try:
            response = (
                await self._client.chat.completions.create(
                    model=self._model,
                    temperature=self._temperature,
                    stream=False,
                    reasoning_effort="high",
                    extra_body={
                        "thinking": {
                            "type": "enabled",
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
            raise SolutionRevisionError(
                "Revision Agent 模型调用失败"
            ) from exc

        content = self._extract_response_content(
            response
        )

        json_payload = self._extract_json_payload(
            content
        )

        try:
            return SolutionDraft.model_validate_json(
                json_payload
            )
        except ValidationError as exc:
            raise SolutionRevisionError(
                "Revision Agent 返回内容"
                "不符合 SolutionDraft Schema"
            ) from exc

    @staticmethod
    def _build_user_prompt(
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage | None,
        solution_draft: SolutionDraft,
        verification_report: SolutionVerificationReport,
        deterministic_report: (
            DeterministicVerificationReport | None
        ),
        knowledge_context: str,
    ) -> str:
        """
        构造 Revision Agent 用户消息。
        """
        draft_json = solution_draft.model_dump_json(
            indent=2
        )

        verification_json = (
            verification_report.model_dump_json(
                indent=2
            )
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

        stage_text = (
            education_stage
            if education_stage is not None
            else "unspecified"
        )

        return (
            "请严格根据验证报告修正当前结构化解答。\n\n"
            f"【当前学科】{subject}\n"
            f"【当前教育学段】{stage_text}\n\n"
            f"【用户原始问题】\n{question.strip()}\n\n"
            f"【当前 SolutionDraft】\n{draft_json}\n\n"
            "【SolutionVerificationReport】\n"
            f"{verification_json}\n\n"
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
        从 OpenAI-compatible response 中提取文本。
        """
        try:
            content = response.choices[0].message.content
        except (
            AttributeError,
            IndexError,
            TypeError,
        ) as exc:
            raise SolutionRevisionError(
                "Revision Agent 返回结果为空"
            ) from exc

        if not isinstance(content, str):
            raise SolutionRevisionError(
                "Revision Agent 返回结果为空"
            )

        normalized = content.strip()

        if not normalized:
            raise SolutionRevisionError(
                "Revision Agent 返回结果为空"
            )

        return normalized

    @staticmethod
    def _extract_json_payload(
        content: str,
    ) -> str:
        """
        提取模型响应中的 JSON 对象。

        正常情况下模型必须只输出 JSON。
        这里有限兼容 Markdown JSON 代码块
        和 JSON 前后的少量附加文本。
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
            raise SolutionRevisionError(
                "Revision Agent 返回内容"
                "不包含合法 JSON 对象"
            )

        payload = normalized[start:end + 1]

        try:
            parsed = json.loads(payload)
        except json.JSONDecodeError as exc:
            raise SolutionRevisionError(
                "Revision Agent 返回 JSON 无法解析"
            ) from exc

        if not isinstance(parsed, dict):
            raise SolutionRevisionError(
                "Revision Agent 返回结果"
                "必须是 JSON 对象"
            )

        return payload
