"""
基于 OpenAI-compatible 接口的 Physics Modeling Tool。

该 Modeler 负责：
1. 阅读自然语言物理问题；
2. 使用当前学段和可信知识上下文；
3. 建立结构化 PhysicsModel；
4. 返回经过 Pydantic 校验的结果。

该模块不负责：
- 最终数值计算；
- 生成完整教学回答；
- 执行 Safe SymPy；
- 修改 Agent Workflow。
"""

from typing import Any

from pydantic import ValidationError

from agent.modelers.base import (
    PhysicsModelingError,
)
from agent.prompts.physics_modeling import (
    build_physics_modeling_system_prompt,
)
from agent.schemas import (
    AgentState,
    EducationStage,
    PhysicsModel,
)

from core.logger import logger
from agent.conversation_context import build_stage_messages
from services.token_budget import ContextBudgetExceeded


class OpenAIPhysicsModeler:
    """
    使用 OpenAI-compatible 接口建立 PhysicsModel。

    Args:
        client:
            已配置 API Key 和 Base URL 的异步客户端。

        model:
            用于物理建模的模型名称。

        temperature:
            建模属于结构化任务，默认使用较低温度，
            降低公式选择和 JSON 输出波动。
    """

    def __init__(
        self,
        *,
        client: Any,
        model: str,
        temperature: float = 0.0,
    ):
        self._client = client
        self._model = model
        self._temperature = temperature

    async def model(
        self,
        *,
        question: str,
        education_stage: EducationStage | None,
        knowledge_context: str,
        conversation_state: AgentState | None = None,
    ) -> PhysicsModel | None:
        """
        为自然语言物理问题建立结构化 PhysicsModel。

        Returns:
            PhysicsModel:
                成功建立的物理模型。

            None:
                当前没有适合 v1 的物理模型。
                这是合法状态，不属于错误。

        Raises:
            PhysicsModelingError:
                API 调用、响应读取、JSON 提取
                或 PhysicsModel Schema 校验失败。
        """
        logger.info(
            f"开始调用物理建模模型：{self._model}"
        )

        system_prompt = (
            build_physics_modeling_system_prompt()
        )

        user_payload = f"""
【用户问题】
{question}

【当前学段】
{education_stage or "未指定"}

【教材与知识库资料】
{knowledge_context or "本轮未提供教材资料"}
""".strip()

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
                            current_payload=user_payload,
                            include_personalization=False,
                            include_retrieval_candidates=False,
                        )
                        if conversation_state is not None
                        else [
                            {"role": "system", "content": system_prompt},
                            {"role": "user", "content": user_payload},
                        ]
                    ),
                )
            )
        except ContextBudgetExceeded:
            raise
        except Exception as exc:
            raise PhysicsModelingError(
                "物理建模模型调用失败"
            ) from exc

        content = self._extract_response_content(
            response
        )

        try:
            json_payload = (
                self._extract_json_payload(
                    content
                )
            )
        except ValueError as exc:
            logger.warning(
                "PhysicsModel JSON 提取失败："
                "error={}, content={!r}",
                str(exc),
                content[:2000],
            )

            raise PhysicsModelingError(
                "物理建模结果中没有可解析的 JSON"
            ) from exc

        if json_payload is None:
            logger.info(
                "物理建模完成："
                "当前没有适合 v1 的 PhysicsModel"
            )

            return None

        try:
            physics_model = (
                PhysicsModel.model_validate_json(
                    json_payload
                )
            )
        except ValidationError as exc:
            logger.warning(
                "PhysicsModel Schema 校验失败："
                "errors={}, json_payload={!r}",
                exc.errors(),
                json_payload[:2000],
            )

            raise PhysicsModelingError(
                "物理建模结果不是合法的 PhysicsModel"
            ) from exc

        logger.info(
            "物理建模成功："
            f"law={physics_model.law_name}, "
            f"target={physics_model.target_quantity.symbol}, "
            "has_calculation_expression="
            f"{physics_model.calculation_expression is not None}"
        )

        return physics_model

    @staticmethod
    def _extract_response_content(
        response: Any,
    ) -> str:
        """
        从 OpenAI-compatible 响应中读取最终文本内容。

        当 content 为空时记录 finish_reason、
        reasoning_content 等诊断信息，
        但不会把 reasoning_content 当作最终结果。
        """
        choices = getattr(
            response,
            "choices",
            None,
        )

        if not choices:
            logger.warning(
                "物理建模模型没有返回 choices："
                "response={!r}",
                response,
            )

            raise PhysicsModelingError(
                "物理建模模型没有返回 choices"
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
                "物理建模模型没有返回 message："
                "finish_reason={}, choice={!r}",
                finish_reason,
                choice,
            )

            raise PhysicsModelingError(
                "物理建模模型没有返回 message"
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
                "物理建模模型返回空内容："
                "finish_reason={}, "
                "content={!r}, "
                "reasoning_content={!r}, "
                "message={!r}",
                finish_reason,
                content,
                reasoning_preview,
                message,
            )

            raise PhysicsModelingError(
                "物理建模模型返回了空内容"
            )

        return content.strip()

    @staticmethod
    def _extract_json_payload(
        content: str,
    ) -> str | None:
        """
        从纯 JSON 或 Markdown JSON 代码块中
        提取 PhysicsModel 对象。

        JSON null 表示当前没有适合 v1 的
        PhysicsModel。
        """
        normalized = content.strip()

        if normalized.startswith("```"):
            lines = normalized.splitlines()

            if (
                lines
                and lines[0].strip().startswith(
                    "```"
                )
            ):
                lines = lines[1:]

            if (
                lines
                and lines[-1].strip() == "```"
            ):
                lines = lines[:-1]

            normalized = "\n".join(
                lines
            ).strip()

        if normalized == "null":
            return None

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
