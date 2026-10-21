"""
基于 OpenAI-compatible 接口的结构化解答 Agent。

该 Agent 负责：
1. 阅读用户问题；
2. 使用教材、记忆、前置物理建模结果和数学工具结果；
3. 输出用户可见的显式解答步骤；
4. 返回经过 Pydantic 校验的 SolutionDraft。

该 Agent 不负责：
- 验证自己的答案；
- 执行 SymPy；
- 保存隐藏思维链；
- 直接向用户流式输出。
"""

from typing import Any

from pydantic import ValidationError

from agent.schemas import AgentState, SolutionDraft,SubjectType,EducationStage
from agent.solvers.base import (
    SolutionDraftGenerationError,
) 
from agent.prompts.solution import build_solution_system_prompt

from core.logger import logger
from agent.conversation_context import build_stage_messages
from services.token_budget import ContextBudgetExceeded




class OpenAISolutionDraftGenerator:
    """
    使用 OpenAI-compatible 接口生成 SolutionDraft。

    Args:
        client:
            已配置 API Key 和 Base URL 的异步客户端。

        model:
            用于生成解答草稿的模型名称。

        temperature:
            建议使用较低温度，提高结构和数学输出稳定性。
    """

    def __init__(
        self,
        *,
        client: Any,
        model: str,
        temperature: float = 0.2,
    ):
        self._client = client
        self._model = model
        self._temperature = temperature

    async def generate(
        self,
        *,
        question: str,
        subject:SubjectType,
        education_stage: EducationStage | None,
        memory_context: str,
        knowledge_context: str,
        physics_model_context: str,
        calculation_context: str,
        conversation_state: AgentState | None = None,
    ) -> SolutionDraft:
        """
        调用模型并返回经过 Pydantic 校验的解答草稿。

        Args:
            question:
                用户当前问题。

            subject:
                用户当前学科

            education_stage:
                用户当前学段

            memory_context:
                已整理的学生记忆和历史上下文。

            knowledge_context:
                已整理的教材或知识库检索资料。

            physics_model_context:
                前置 Physics Modeling 已建立的
                物理建模结果。                

            calculation_context:
                已整理的确定性数学工具结果。

        Returns:
            SolutionDraft:
                经过 Schema 校验的结构化解答草稿。

        Raises:
            SolutionDraftGenerationError:
                模型调用、响应提取、JSON 解析或
                Schema 校验失败。
        """
        stage_material = f"""
【学生长期记忆】
{memory_context or "无特殊背景"}

【教材与知识库资料】
{knowledge_context or "本轮未提供教材资料"}

【前置物理建模结果】
{physics_model_context or "本轮没有可用的前置物理建模结果"}

【确定性数学工具结果】
{calculation_context or "本轮没有可用的确定性数学工具结果"}
""".strip()
        if conversation_state is None:
            stage_material = "\n\n" + stage_material
        else:
            # The unified builder adds these as real message sections and
            # budgets the exact final request; metrics-only prebuilt values
            # would not be sent to the model.
            stage_material = ""

        user_payload = f"""
【用户问题】
{question}

【当前学科】
{subject}

【当前学段】
{education_stage}
{stage_material}
""".strip()

        system_prompt = build_solution_system_prompt(
            subject=subject,
            education_stage=education_stage,
        )

        try:
            response = await self._client.chat.completions.create(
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
                        current_payload=user_payload,
                        additional_contexts={
                            "教材与知识库资料": knowledge_context,
                            "前置物理建模与确定性数学结果": "\n\n".join(
                                item for item in (
                                    physics_model_context,
                                    calculation_context,
                                ) if item
                            ),
                        },
                    )
                    if conversation_state is not None
                    else [
                        {"role": "system", "content": system_prompt},
                        {"role": "user", "content": user_payload},
                    ]
                ),
            )
        except ContextBudgetExceeded:
            raise
        except Exception as exc:
            raise SolutionDraftGenerationError(
                "解答草稿模型调用失败"
            ) from exc

        content = self._extract_response_content(
            response
        )

        try:
            json_payload = self._extract_json_payload(
                content
            )
        except ValueError as exc:
            logger.warning(
                "Solution Agent JSON 提取失败："
                "error={}, content={!r}",
                str(exc),
                content[:2000],
            )
        
            raise SolutionDraftGenerationError(
                "解答模型输出中没有可解析的 JSON"
            ) from exc
        
        try:
            draft = SolutionDraft.model_validate_json(
                json_payload
            )
        except ValidationError as exc:
            logger.warning(
                "Solution Agent SolutionDraft 校验失败："
                "errors={}, json_payload={!r}",
                exc.errors(),
                json_payload[:2000],
            )
        
            raise SolutionDraftGenerationError(
                "模型输出不是合法的 SolutionDraft"
            ) from exc
        
        return draft
    
    @staticmethod
    def _extract_response_content(
        response: Any,
    ) -> str:
        """
        从 OpenAI-compatible 响应中读取最终文本内容。

        当 content 为空时记录 finish_reason、
        reasoning_content 和原始 message 等诊断信息，
        但不会把 reasoning_content 当作最终答案。
        """
        choices = getattr(
            response,
            "choices",
            None,
        )

        if not choices:
            logger.warning(
                "Solution Agent 没有返回 choices："
                "response={!r}",
                response,
            )

            raise SolutionDraftGenerationError(
                "解答模型没有返回 choices"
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
                "Solution Agent 没有返回 message："
                "finish_reason={}, choice={!r}",
                finish_reason,
                choice,
            )

            raise SolutionDraftGenerationError(
                "解答模型没有返回 message"
            )

        content = getattr(
            message,
            "content",
            None,
        )

        if (
            not isinstance(content, str)
            or not content.strip()
        ):
            reasoning_content = getattr(
                message,
                "reasoning_content",
                None,
            )

            if isinstance(
                reasoning_content,
                str,
            ):
                reasoning_preview = (
                    reasoning_content[:2000]
                )
            else:
                reasoning_preview = (
                    reasoning_content
                )

            logger.warning(
                "Solution Agent 返回空内容："
                "finish_reason={}, "
                "content={!r}, "
                "reasoning_content={!r}, "
                "message={!r}",
                finish_reason,
                content,
                reasoning_preview,
                message,
            )

            raise SolutionDraftGenerationError(
                "解答模型返回了空内容"
            )

        return content.strip()

    @staticmethod
    def _extract_json_payload(
        content: str,
    ) -> str:
        """
        从纯 JSON 或 Markdown 代码块中提取 JSON 对象。
        """
        normalized = content.strip()

        if normalized.startswith("```"):
            lines = normalized.splitlines()

            if lines and lines[0].strip().startswith(
                "```"
            ):
                lines = lines[1:]

            if lines and lines[-1].strip() == "```":
                lines = lines[:-1]

            normalized = "\n".join(lines).strip()

        start_index = normalized.find("{")
        end_index = normalized.rfind("}")

        if (
            start_index == -1
            or end_index == -1
            or end_index < start_index
        ):
            raise ValueError(
                "模型文本中没有完整 JSON 对象"
            )

        return normalized[
            start_index:end_index + 1
        ]
