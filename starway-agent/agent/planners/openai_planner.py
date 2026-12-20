"""
基于 OpenAI-compatible 接口的问题规划器。

该规划器负责：
1. 调用非流式聊天模型；
2. 要求模型返回一个 JSON 对象；
3. 去除可能存在的 Markdown 代码块；
4. 使用 Pydantic 将 JSON 校验为 QuestionPlan。

该模块只生成计划，不执行检索、计算或答案生成。
"""

from typing import Any

from pydantic import ValidationError

from agent.planners.normalizer import normalize_question_plan
from agent.schemas import AgentState, QuestionPlan,SubjectType
from core.logger import logger
from agent.prompts.planner import build_planner_system_prompt
from agent.conversation_context import build_stage_messages
from services.token_budget import ContextBudgetExceeded



class QuestionPlanningError(RuntimeError):
    """
    问题规划模型调用或结果解析失败。

    上层工作流捕获该异常后，应使用保守兜底计划，
    而不是直接中断整个 Agent 问答。
    """


class OpenAIQuestionPlanner:
    """
    使用 OpenAI-compatible Chat Completions 接口的问题规划器。

    Args:
        client:
            已完成 api_key 和 base_url 配置的异步 SDK 客户端。

        model:
            用于问题规划的模型名称。

        temperature:
            规划模型温度。结构化分类任务建议使用较低温度。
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

    async def plan(
        self,
        *,
        question: str,
        subject: SubjectType,
        conversation_state: AgentState | None = None,
    ) -> QuestionPlan:
        """
        调用模型并返回经过 Pydantic 校验的问题计划。

        Args:
            question:
                用户本次提出的原始问题。

        Returns:
            QuestionPlan:
                经过字段类型、枚举和数值范围校验的计划。

        Raises:
            QuestionPlanningError:
                模型调用失败、响应为空、JSON 无法提取
                或 Pydantic 校验失败。
        """
        logger.info(
            f"开始调用问题规划模型：{self._model}"
        )


        system_prompt = build_planner_system_prompt(
            subject=subject,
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
            raise QuestionPlanningError(
                "问题规划模型调用失败"
            ) from exc

        content = self._extract_response_content(response)

        try:
            json_payload = self._extract_json_payload(content)
            raw_plan = QuestionPlan.model_validate_json(json_payload)

            # 大模型负责语义判断，本地规则负责应用系统级验证策略。
            plan = normalize_question_plan(raw_plan)
        except (ValueError, ValidationError) as exc:
            raise QuestionPlanningError(
                "问题规划结果不是合法的 QuestionPlan"
            ) from exc

        logger.info(
            "问题规划模型返回有效计划："
            f"type={plan.question_type}, "
            f"retrieval={plan.needs_retrieval}, "
            f"calculation={plan.needs_calculation}"
        )

        return plan

    @staticmethod
    def _extract_response_content(
        response: Any,
    ) -> str:
        """
        从 OpenAI-compatible 响应中提取第一条消息文本。

        Args:
            response:
                模型 SDK 返回的聊天补全响应对象。

        Returns:
            str:
                非空模型文本。

        Raises:
            QuestionPlanningError:
                响应没有 choices、message 或文本内容。
        """
        choices = getattr(
            response,
            "choices",
            None,
        )
        
        if not choices:
            logger.warning(
                "问题规划模型没有返回 choices："
                "response={!r}",
                response,
            )
        
            raise QuestionPlanningError(
                "问题规划模型没有返回 choices"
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
                "问题规划模型没有返回 message："
                "finish_reason={}, choice={!r}",
                finish_reason,
                choice,
            )
        
            raise QuestionPlanningError(
                "问题规划模型没有返回 message"
            )
        
        content = getattr(
            message,
            "content",
            None,
        )
        
        if not isinstance(content, str) or not content.strip():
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
                "问题规划模型返回空内容："
                "finish_reason={}, "
                "content={!r}, "
                "reasoning_content={!r}, "
                "message={!r}",
                finish_reason,
                content,
                reasoning_preview,
                message,
            )
        
            raise QuestionPlanningError(
                "问题规划模型返回了空内容"
            )
        
        return content.strip()

    @staticmethod
    def _extract_json_payload(content: str) -> str:
        """
        从模型文本中提取 JSON 对象。

        支持以下两种返回：

        1. 纯 JSON；
        2. 被 ```json 和 ``` 包裹的 JSON。

        Args:
            content:
                模型返回的原始文本。

        Returns:
            str:
                从第一个左花括号到最后一个右花括号之间的内容。

        Raises:
            ValueError:
                文本中找不到完整 JSON 对象。
        """
        normalized = content.strip()

        # 某些模型即使被要求返回纯 JSON，
        # 仍可能使用 Markdown 代码块包装结果。
        if normalized.startswith("```"):
            lines = normalized.splitlines()

            if lines and lines[0].strip().startswith("```"):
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

        return normalized[start_index:end_index + 1]
