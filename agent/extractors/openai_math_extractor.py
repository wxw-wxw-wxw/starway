"""
基于 OpenAI-compatible 接口的数学任务提取器。

该提取器只负责：
1. 理解用户的自然语言数学问题；
2. 提取一个主要的 CalculationTask；
3. 返回严格合法的 JSON；
4. 使用 Pydantic 校验结果。

该模块不执行 SymPy，也不生成最终回答。
"""

from typing import Any

from pydantic import ValidationError

from agent.extractors.base import MathTaskExtractionError
from agent.schemas import AgentState, CalculationTask,SubjectType
from agent.prompts.calculation_extractor import build_calculation_extraction_system_prompt

from core.logger import logger
from agent.conversation_context import build_stage_messages
from services.token_budget import ContextBudgetExceeded





class OpenAIMathTaskExtractor:
    """
    使用 OpenAI-compatible 接口提取 CalculationTask。

    Args:
        client:
            已完成 API Key 和 Base URL 配置的异步客户端。

        model:
            用于任务提取的模型名称。

        temperature:
            提取任务建议使用较低温度，减少输出波动。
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

    async def extract(
        self,
        *,
        question: str,
        subject: SubjectType,
        conversation_state: AgentState | None = None,
    ) -> CalculationTask | None:
        """
        从用户问题中提取一个结构化数学任务。

        Args:
            question:
                用户提出的原始自然语言问题。

        Returns:
            CalculationTask:
                经过 Pydantic 校验的数学任务。

        Raises:
            MathTaskExtractionError:
                模型调用失败、响应为空、JSON 非法
                或任务字段校验失败。
        """
        logger.info(
            f"开始调用数学任务提取模型：{self._model}"
        )

        system_prompt = (
            build_calculation_extraction_system_prompt(
                subject=subject,
            )
        )

        try:
            response = await self._client.chat.completions.create(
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
                        current_payload=question,
                        include_personalization=False,
                        include_retrieval_candidates=False,
                    )
                    if conversation_state is not None
                    else [
                        {"role": "system", "content": system_prompt},
                        {"role": "user", "content": question},
                    ]
                ),
            )
        except ContextBudgetExceeded:
            raise
        except Exception as exc:
            raise MathTaskExtractionError(
                "数学任务提取模型调用失败"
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
                "Calculation Task JSON 提取失败："
                "error={}, content={!r}",
                str(exc),
                content[:2000],
            )

            raise MathTaskExtractionError(
                "数学任务提取结果中没有可解析的 JSON"
            ) from exc
        
        if json_payload is None:
            logger.info(
                "数学任务提取完成："
                "当前没有可直接执行的 CalculationTask"
            )

            return None

        try:
            task = CalculationTask.model_validate_json(
                json_payload
            )
        except ValidationError as exc:
            logger.warning(
                "Calculation Task 校验失败："
                "errors={}, json_payload={!r}",
                exc.errors(),
                json_payload[:2000],
            )

            raise MathTaskExtractionError(
                "数学任务提取结果不是合法的 CalculationTask"
            ) from exc

        logger.info(
            "数学任务提取成功："
            f"operation={task.operation}, "
            f"variable={task.variable}"
        )

        return task

    @staticmethod
    def _extract_response_content(
        response: Any,
    ) -> str:
        """
        从模型响应中读取第一条非空消息内容。
        """
        choices = getattr(response, "choices", None)

        if not choices:
            raise MathTaskExtractionError(
                "数学任务提取模型没有返回 choices"
            )

        message = getattr(
            choices[0],
            "message",
            None,
        )

        if message is None:
            raise MathTaskExtractionError(
                "数学任务提取模型没有返回 message"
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
            raise MathTaskExtractionError(
                "数学任务提取模型返回了空内容"
            )

        return content.strip()

    @staticmethod
    def _extract_json_payload(
        content: str | None
    ) -> str:
        """
        从纯 JSON 或 Markdown JSON 代码块中提取对象。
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
