"""
确定性计算步骤验证器的公共协议。

节点只依赖该协议，不直接依赖 SymPy 的具体实现。
测试可以注入 Fake，生产环境则使用安全 SymPy 适配器。
"""

from dataclasses import dataclass
from typing import Protocol

from agent.schemas import CalculationTask


@dataclass(frozen=True)
class CalculationVerificationOutcome:
    """
    确定性数学验证器返回的内部结果。

    Attributes:
        matched:
            重新计算结果是否与草稿声称结果数学等价。

        computed_expression:
            验证器重新计算得到的规范化表达式。
    """

    matched: bool | None
    computed_expression: str | None
    succeeded: bool = True
    applicability_domain: str | None = None
    verified_domain: str | None = None
    # Internal classification only; adapters revalidate the closed vocabulary.
    failure_code: str | None = None


class CalculationStepVerifier(Protocol):
    """
    calculation 类型解答步骤的确定性验证器协议。
    """

    async def verify(
        self,
        *,
        task: CalculationTask,
        claimed_expression: str,
    ) -> CalculationVerificationOutcome:
        """
        重新执行数学任务并检查声称结果是否等价。
    
        Args:
            task:
                根据 SolutionStep 构造的完整数学任务。
    
            claimed_expression:
                解答草稿声称得到的结果表达式。
    
        Returns:
            CalculationVerificationOutcome:
                是否匹配，以及工具重新计算的规范化结果。
    
        Raises:
            Exception:
                数学任务执行或等价性判断失败。
                调用节点会将异常转换为安全的 error 状态。
        """
        ...
