"""
数学任务提取器统一协议。

Agent 节点只依赖 MathTaskExtractor 协议，
不会直接依赖具体的大模型 SDK。

生产环境使用真实模型提取器，
自动化测试使用 FakeMathTaskExtractor。
"""

from typing import Protocol

from agent.schemas import AgentState, CalculationTask,SubjectType

class MathTaskExtractionError(RuntimeError):
    """
    数学任务提取失败。

    可能原因包括：
    - 模型调用失败；
    - 模型返回空内容；
    - JSON 格式非法；
    - CalculationTask 校验失败。

    该异常属于可降级异常，不应直接终止整次问答。
    """

class MathTaskExtractor(Protocol):
    """
    自然语言数学任务提取器协议。

    任何实现只要提供异步 extract() 方法，
    就可以被数学任务提取节点使用。
    """

    async def extract(
        self,
        *,
        question: str,
        subject: SubjectType,
        conversation_state: AgentState | None = None,
    ) -> CalculationTask| None:
        """
        从用户问题中提取一个主要数学任务。

        Args:
            question:
                用户提出的原始自然语言问题。
            
            subject:
                用户当前学科 

        Returns:
            CalculationTask | None:
                提取成功时返回经过 Pydantic 校验的数学任务；
                当前不存在可直接执行的数学任务时返回 None。
        """
        ...
