"""
Physics Modeling Tool 的抽象协议。

Workflow 只依赖 PhysicsModeler 协议，
不会直接依赖具体的大模型 SDK。
"""

from typing import Protocol

from agent.schemas import (
    AgentState,
    EducationStage,
    PhysicsModel,
)


class PhysicsModelingError(RuntimeError):
    """
    Physics Modeling Tool 执行失败。

    可能原因包括：
    - 模型调用失败；
    - 模型返回空内容；
    - JSON 格式非法；
    - PhysicsModel Schema 校验失败。

    这是可降级错误，不应直接导致整个请求崩溃。

    注意：
    PhysicsModeler 返回 None 不属于错误。
    None 表示当前问题没有形成适合 v1 的
    结构化物理模型。
    """


class PhysicsModeler(Protocol):
    """
    物理问题结构化建模器协议。

    负责把自然语言物理问题转换为 PhysicsModel，
    但不负责执行最终数学计算。
    """

    async def model(
        self,
        *,
        question: str,
        education_stage: EducationStage | None,
        knowledge_context: str,
        conversation_state: AgentState | None = None,
    ) -> PhysicsModel | None:
        """
        为当前物理问题建立结构化物理模型。

        Args:
            question:
                用户原始物理问题。

            education_stage:
                当前教学阶段，可用于控制物理模型
                和公式选择的复杂度。

            knowledge_context:
                当前 RAG 节点已经检索出的可信
                物理知识上下文。

        Returns:
            PhysicsModel:
                成功建立的结构化物理模型。

            None:
                当前问题不需要物理建模，
                或尚不能形成适合 v1 的单模型计算。

        Raises:
            PhysicsModelingError:
                模型调用、JSON 解析或 Schema
                校验真正失败。
        """
        ...
