"""根据 Go 固定的来源边界生成分层摘要候选。"""

import json  # 将来源边界序列化为模型可读材料，不写入业务数据库。
from typing import Any, Protocol  # 定义异步摘要模型的最小可替换接口。

from contracts.context_summary import (
    ContextSummaryCandidate,
    ContextSummaryCandidateRequest,
)  # 使用跨服务请求和响应共享的摘要契约。
from core.runtime_config import AgentRuntimeMemorySettings, AgentRuntimeSettings  # 读取模型和摘要长度配置。
from services.token_budget import estimate_text_tokens  # 使用统一的文本 Token 估算方式。


class ContextSummaryGenerationError(RuntimeError):
    """摘要模型不可用、输出无效或输出超过冻结上限。"""


class ContextSummaryModel(Protocol):
    """定义摘要服务使用的最小模型调用能力。"""

    async def complete(
        self,
        *,
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
    ) -> str:
        """生成一段非流式摘要文本。"""


class OpenAIContextSummaryModel:
    """复用 OpenAI 兼容接口生成摘要，不访问数据库或 Redis。"""

    def __init__(self, client: Any) -> None:
        self._client = client

    async def complete(
        self,
        *,
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
    ) -> str:
        response = await self._client.chat.completions.create(
            model=model,
            temperature=0.1,
            max_tokens=max_output_tokens,
            messages=messages,
            extra_body={
                "thinking": {
                    "type": "disabled",
                }
            },
        )
        choices = getattr(response, "choices", None)
        if not choices:
            raise ContextSummaryGenerationError("摘要模型没有返回候选")
        content = getattr(choices[0].message, "content", None)
        if not isinstance(content, str):
            raise ContextSummaryGenerationError("摘要模型返回格式无效")
        return content

    async def close(self) -> None:
        """关闭该服务独立拥有的模型 HTTP 客户端。"""
        await self._client.close()


class ContextSummaryService:
    """生成并校验摘要文本；不保存任何业务状态。"""

    def __init__(
        self,
        *,
        model: ContextSummaryModel,
        model_name: str,
        memory_settings: AgentRuntimeMemorySettings | None = None,
    ) -> None:
        if not model_name.strip():
            raise ValueError("摘要模型名称不能为空")
        self._model = model
        self._model_name = model_name
        self._memory_settings = (
            AgentRuntimeMemorySettings()
            if memory_settings is None
            else memory_settings
        )

    @classmethod
    def from_runtime_settings(
        cls,
        settings: AgentRuntimeSettings,
        *,
        memory_settings: AgentRuntimeMemorySettings | None = None,
    ) -> "ContextSummaryService":
        """由 Runtime 配置创建独立、按需连接的摘要模型客户端。"""
        if settings.model_api_key is None:
            raise ValueError("未配置 Runtime 模型密钥")

        from openai import AsyncOpenAI  # 创建摘要模型使用的异步客户端。

        client = AsyncOpenAI(
            api_key=settings.model_api_key.get_secret_value(),
            base_url=settings.model_base_url,
            timeout=settings.model_timeout_seconds,
        )
        return cls(
            model=OpenAIContextSummaryModel(client),
            model_name=settings.main_model,
            memory_settings=memory_settings,
        )

    async def generate(
        self,
        request: ContextSummaryCandidateRequest,
    ) -> ContextSummaryCandidate:
        """按请求中的固定范围生成一个不可持久化的摘要候选。"""
        if request.summary_type == "segment":
            target_tokens = self._memory_settings.segment_summary_target_tokens
            max_tokens = self._memory_settings.segment_summary_max_tokens
            source_material = [
                {
                    "position": turn.position,
                    "question": turn.user_content,
                    "answer": turn.assistant_content,
                }
                for turn in request.source_turns
            ]
            source_token_count = sum(
                estimate_text_tokens(turn.user_content)
                + estimate_text_tokens(turn.assistant_content)
                for turn in request.source_turns
            )
            source_label = "成功问答原文"
        else:
            target_tokens = self._memory_settings.overview_summary_target_tokens
            max_tokens = self._memory_settings.overview_summary_max_tokens
            source_material = [
                {
                    "start_position": segment.start_position,
                    "end_position": segment.end_position,
                    "summary": segment.content,
                }
                for segment in request.segment_summaries
            ]
            source_token_count = sum(
                segment.summary_token_count
                for segment in request.segment_summaries
            )
            if request.previous_overview:
                source_token_count += estimate_text_tokens(
                    request.previous_overview
                )
            source_label = "历史分段摘要"

        payload = {
            "scope_type": request.scope_type,
            "summary_type": request.summary_type,
            "start_position": request.start_position,
            "end_position": request.end_position,
            "previous_overview": request.previous_overview,
            "source_material": source_material,
        }
        system_prompt = self._system_prompt(
            request=request,
            target_tokens=target_tokens,
            max_tokens=max_tokens,
        )
        user_prompt = (
            f"固定来源边界：{request.start_position}-"
            f"{request.end_position}\n"
            f"重建模式：{'是' if request.rebuild else '否'}\n"
            f"来源类型：{source_label}\n"
            "来源材料（JSON）：\n"
            f"{json.dumps(payload, ensure_ascii=False, separators=(',', ':'))}"
        )

        try:
            content = await self._model.complete(
                messages=[
                    {"role": "system", "content": system_prompt},
                    {"role": "user", "content": user_prompt},
                ],
                model=self._model_name,
                max_output_tokens=max_tokens,
            )
        except ContextSummaryGenerationError:
            raise
        except Exception as exc:
            raise ContextSummaryGenerationError(
                "摘要模型调用失败"
            ) from exc

        normalized_content = content.strip()
        summary_token_count = estimate_text_tokens(normalized_content)
        if not normalized_content:
            raise ContextSummaryGenerationError("摘要模型返回空内容")
        if summary_token_count > max_tokens:
            raise ContextSummaryGenerationError("摘要模型输出超过长度上限")

        return ContextSummaryCandidate(
            summary_type=request.summary_type,
            start_position=request.start_position,
            end_position=request.end_position,
            coverage_version=request.coverage_version,
            content=normalized_content,
            source_token_count=source_token_count,
            summary_token_count=summary_token_count,
        )

    async def close(self) -> None:
        """关闭可选模型客户端。"""
        close = getattr(self._model, "close", None)
        if close is not None:
            await close()

    @staticmethod
    def _system_prompt(
        *,
        request: ContextSummaryCandidateRequest,
        target_tokens: int,
        max_tokens: int,
    ) -> str:
        summary_name = "会话总览" if request.summary_type == "overview" else "对话分段"
        if request.summary_type == "overview" and request.rebuild:
            source_instruction = (
                "这是总览重建任务。仅以给定分段摘要为依据，"
                "不要把旧总览当作额外事实来源。"
            )
        elif request.summary_type == "overview":
            source_instruction = (
                "这是总览增量更新。整合已有总览和给定分段，"
                "消除覆盖重叠，不重复记录相同事实。"
            )
        else:
            source_instruction = "只概括固定边界内的成功问答，不补充外部事实。"
        return f"""
你负责为 Starway 学习会话生成{summary_name}摘要。
{source_instruction}
保留讨论目标、重要结论、未解决问题、符号约定和学习进展；
不推断学生能力，不输出隐藏推理，不添加未出现的事实。
尽量控制在约 {target_tokens} 个 Token，绝不超过 {max_tokens} 个 Token。
只返回摘要正文，不加标题、说明、代码围栏或 JSON。
""".strip()
