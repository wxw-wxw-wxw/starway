"""
教学 Agent 内部数据模型。

这些模型用于约束 Agent 各处理步骤之间传递的数据，
避免使用大量无结构的字典和临时变量。

后续迁移到 LangGraph 时，AgentState 也可以继续复用。
"""

import re
from dataclasses import dataclass
from typing import Any, Literal
from uuid import uuid4

from pydantic import BaseModel,Field,model_validator,field_validator
from services.memory_context_builder import ContextTurn
from services.runtime_context_repository import (
    RuntimeLearningProfile,
    RuntimeOverviewSummary,
    RuntimePinnedMemory,
    RuntimeRetrievalCandidate,
)

SubjectType = Literal[
    "math",
    "physics",
]

EducationStage = Literal[
    "primary",
    "middle",
    "high",
]

MathOperation = Literal[
    "simplify",
    "differentiate",
    "integrate",
    "definite_integral",
    "limit",
    "solve",
]

CalculationDomain = Literal[
    "real",
    "positive",
    "negative",
    "nonzero",
]

CalculationScope = Literal[
    "real",
    "positive",
    "negative",
    "nonzero",
    "nonnegative",
    "nonpositive",
]

StepVerificationType = Literal[
    "calculation",
    "formula",
    "logic",
    "citation",
    "none",
]

VerificationStatus = Literal[
    "passed",
    "failed",
    "skipped",
    "error",
]

VerificationDecision = Literal[
    "approved",
    "revision_required",
]

VerificationIssueType = Literal[
    "calculation",
    "formula",
    "logic",
    "citation",
    "final_answer",
]

class QuestionPlan(BaseModel):
    """
    教学问题的结构化执行计划。

    该模型只描述本轮 Agent 需要哪些能力，
    不负责真正执行知识库检索、数学计算或答案生成。

    注意：
    question_type 与工具需求是不同维度。
    例如计算题可以同时需要 RAG 和数学计算工具。
    """
    # 用户本轮主要想完成的学习任务。
    question_type:Literal[
        "concept",
        "calculation",
        "proof",
        "practice",
        "error_analysis",
        "other",        
    ]

    # 从问题中识别出的知识点。
    # 后续可以用于知识库 metadata 过滤。
    knowledge_points: list[str] = Field(
        default_factory=list,
    )

    # 是否需要查询教材、教辅、课件或其他知识库资料。
    needs_retrieval: bool = False

    # 本轮希望从知识库中检索哪一类内容。
    retrieval_target: Literal[
        "general",
        "concept",
        "formula",
        "theorem",
        "worked_example",
        "exercise",
        "solution_method",
        "none",
    ] = "none"

    # 是否需要调用确定性的数学计算工具。
    needs_calculation: bool = False

    # 是否需要对最终答案、引用或计算结果进行验证。
    needs_verification: bool = False

    # 希望最终回答采用的教学方式。
    answer_style: Literal[
        "concise",
        "step_by_step",
        "socratic",
        "detailed",
    ] = "step_by_step"

    # 规划器对本次判断的置信度，范围为 0～1。
    confidence: float = Field(
        default=1.0,
        ge=0.0,
        le=1.0,
    )

    # 规划理由，用于日志、测试和问题排查。
    # 不建议直接原样展示给最终用户。
    reason: str = ""    

class PhysicsQuantity(BaseModel):
    """
    Physics Modeling Tool 使用的结构化物理量。

    value 为 None 表示该物理量是待求目标，
    非 None 表示题目已经给出了该物理量的值。

    v1 中 symbol 使用 ASCII 变量名，
    便于后续与确定性数学工具衔接。
    """

    # 物理量名称，例如 distance、time、average_speed。
    name: str = Field(min_length=1)

    # 数学符号，例如 s、t、v、F_net。
    symbol: str = Field(min_length=1)

    # 已知值对应的数学表达式。
    # 目标物理量应保持为 None。
    value: str | None = None

    # 单位，例如 km、h、km/h。
    unit: str | None = None

    @field_validator(
        "value",
        mode="before",
    )
    @classmethod
    def normalize_numeric_value(
        cls,
        value: Any,
    ) -> Any:
        """
        将 Provider JSON 中的数值标量统一转换为字符串。

        PhysicsQuantity 内部继续只使用：
        str | None

        这样既兼容真实 LLM 常见的 JSON number，
        又不会让 Runtime 长期处理 str / int / float
        多种 value 类型。
        """
        if (
            isinstance(value, (int, float))
            and not isinstance(value, bool)
        ):
            return str(value)

        return value

    @model_validator(mode="after")
    def normalize_quantity(
        self,
    ) -> "PhysicsQuantity":
        """
        清理物理量字段并校验符号格式。
        """
        self.name = self.name.strip()
        self.symbol = self.symbol.strip()

        if self.value is not None:
            self.value = self.value.strip()

            if not self.value:
                self.value = None

        if self.unit is not None:
            self.unit = self.unit.strip()

            if not self.unit:
                self.unit = None

        if not self.name:
            raise ValueError(
                "物理量 name 不能为空"
            )

        if not self.symbol:
            raise ValueError(
                "物理量 symbol 不能为空"
            )

        if not re.fullmatch(
            r"[A-Za-z][A-Za-z0-9_]*",
            self.symbol,
        ):
            raise ValueError(
                "物理量 symbol 必须是合法 ASCII 变量名"
            )

        return self


class PhysicsModel(BaseModel):
    """
    Physics Modeling Tool 输出的结构化物理模型。

    该模型负责描述：
    - 已知物理量；
    - 待求物理量；
    - 使用的物理规律；
    - 规律适用条件；
    - 代入后的目标方程；
    - 可以直接交给确定性数学工具的表达式。

    PhysicsModel 不保存最终数值答案。
    """

    # 题目明确给出的物理量。
    known_quantities: list[
        PhysicsQuantity
    ] = Field(
        min_length=1,
    )

    # 当前要求解的物理量。
    target_quantity: PhysicsQuantity

    # 使用的物理规律名称。
    law_name: str = Field(
        min_length=1,
    )

    # 目标量已经被隔离在等号左侧的符号公式。
    # 例如：v = s / t。
    law_expression: str = Field(
        min_length=1,
    )

    # 当前公式为什么适用于本题。
    applicability_reason: str = Field(
        min_length=1,
    )

    # 将已知量代入后的目标方程。
    # 例如：v = 120 / 2。
    substitution_expression: str = Field(
        min_length=1,
    )

    # 如果已经形成可以直接交给确定性数学工具
    # 执行的纯数学表达式，则保存于此。
    #
    # 例如：120 / 2。
    #
    # 如果还需要单位换算或其他工具，
    # 则保持为 None。
    calculation_expression: str | None = None

    @model_validator(mode="after")
    def validate_physics_model(
        self,
    ) -> "PhysicsModel":
        """
        校验 PhysicsModel 的领域 Contract。

        主要保证：
        1. known_quantities 确实都是已知量；
        2. target_quantity 不提前包含答案；
        3. 公式左侧始终是目标物理量；
        4. calculation_expression 是纯数学表达式；
        5. 可执行表达式与代入方程保持一致。
        """
        self.law_name = self.law_name.strip()
        self.law_expression = (
            self.law_expression.strip()
        )
        self.applicability_reason = (
            self.applicability_reason.strip()
        )
        self.substitution_expression = (
            self.substitution_expression.strip()
        )

        if self.calculation_expression is not None:
            self.calculation_expression = (
                self.calculation_expression.strip()
            )

            if not self.calculation_expression:
                self.calculation_expression = None

        if not self.law_name:
            raise ValueError(
                "物理规律名称不能为空"
            )

        if not self.law_expression:
            raise ValueError(
                "物理规律表达式不能为空"
            )

        if not self.applicability_reason:
            raise ValueError(
                "公式适用理由不能为空"
            )

        if not self.substitution_expression:
            raise ValueError(
                "代入表达式不能为空"
            )

        for quantity in self.known_quantities:
            if quantity.value is None:
                raise ValueError(
                    "known_quantities 中的已知物理量"
                    "必须提供 value"
                )

        if self.target_quantity.value is not None:
            raise ValueError(
                "目标物理量不得提前提供 value"
            )

        known_symbols = [
            quantity.symbol
            for quantity in self.known_quantities
        ]

        if len(known_symbols) != len(
            set(known_symbols)
        ):
            raise ValueError(
                "known_quantities 中的 symbol 不得重复"
            )

        if (
            self.target_quantity.symbol
            in known_symbols
        ):
            raise ValueError(
                "目标物理量不能同时出现在 "
                "known_quantities 中"
            )

        def get_target_equation_rhs(
            *,
            field_name: str,
            expression: str,
        ) -> str:
            """
            校验目标方程并返回等号右侧。
            """
            parts = expression.split("=")

            if len(parts) != 2:
                raise ValueError(
                    f"{field_name} 必须包含且只包含一个等号"
                )

            left = parts[0].strip()
            right = parts[1].strip()

            if left != self.target_quantity.symbol:
                raise ValueError(
                    f"{field_name} 左侧必须是目标物理量 "
                    f"{self.target_quantity.symbol}"
                )

            if not right:
                raise ValueError(
                    f"{field_name} 等号右侧不能为空"
                )

            return right

        get_target_equation_rhs(
            field_name="law_expression",
            expression=self.law_expression,
        )

        substitution_rhs = (
            get_target_equation_rhs(
                field_name=(
                    "substitution_expression"
                ),
                expression=(
                    self.substitution_expression
                ),
            )
        )

        if self.calculation_expression is not None:
            if "=" in self.calculation_expression:
                raise ValueError(
                    "calculation_expression "
                    "必须是纯数学表达式，不能包含等号"
                )

            normalized_calculation = (
                "".join(
                    self.calculation_expression.split()
                )
            )

            normalized_substitution_rhs = (
                "".join(
                    substitution_rhs.split()
                )
            )

            if (
                normalized_calculation
                != normalized_substitution_rhs
            ):
                raise ValueError(
                    "calculation_expression 必须与"
                    " substitution_expression 的右侧一致"
                )

        return self


class CalculationTask(BaseModel):
    """
    交给确定性数学工具执行的结构化任务。

    该模型不保存自然语言问题，而是保存已经提取完成的：
    - 运算类型；
    - 数学表达式；
    - 自变量；
    - 方程右侧；
    - 积分上下限；
    - 极限趋近点。

    表达式必须使用明确乘号，例如：
    - 正确：2*x
    - 不支持：2x
    """

    # 要执行的数学运算类型。
    operation: MathOperation

    # 主要数学表达式，例如 x**2 + 2*x + 1。
    expression: str

    # 默认以 x 作为求导、积分、极限或求解变量。
    variable: str | None = None

    # solve 操作使用的方程右侧。
    # 例如 expression="x**2-1"，right_expression="0"。
    right_expression: str = "0"

    # definite_integral 操作使用的积分下限。
    lower_bound: str | None = None

    # definite_integral 操作使用的积分上限。
    upper_bound: str | None = None

    # limit 操作使用的趋近点，例如 0、oo 或 -oo。
    limit_point: str | None = None

    # 声明本次数学核对要求覆盖的实数范围；它不是可信题设。
    requested_domain: CalculationDomain | None = None

    @model_validator(mode="after")
    def validate_task_fields(self) -> "CalculationTask":
        """
        校验不同数学操作需要的必填字段。

        Returns:
            CalculationTask:
                已完成基本格式校验的当前任务。

        Raises:
            ValueError:
                表达式为空、变量名非法或操作缺少必要参数。
        """
        self.expression = self.expression.strip()
        
        if self.variable is not None:
            self.variable = self.variable.strip()
        
            if not self.variable:
                self.variable = None
        
        self.right_expression = (
            self.right_expression.strip()
        )
        
        if not self.expression:
            raise ValueError(
                "数学表达式不能为空"
            )
        
        variable_required_operations = {
            "differentiate",
            "integrate",
            "definite_integral",
            "limit",
            "solve",
        }
        
        if (
            self.operation
            in variable_required_operations
            and not self.variable
        ):
            raise ValueError(
                f"{self.operation} 任务必须提供 variable"
            )
        
        if (
            self.variable is not None
            and not re.fullmatch(
                r"[A-Za-z][A-Za-z0-9_]*",
                self.variable,
            )
        ):
            raise ValueError(
                "数学变量只能使用字母、数字和下划线，"
                "并且必须以字母开头"
            )

        if self.operation == "definite_integral":
            if (
                self.lower_bound is None
                or self.upper_bound is None
            ):
                raise ValueError(
                    "定积分任务必须提供 lower_bound 和 upper_bound"
                )

        if self.operation == "limit":
            if self.limit_point is None:
                raise ValueError(
                    "极限任务必须提供 limit_point"
                )

        return self

class CalculationResult(BaseModel):
    """
    确定性数学工具的执行结果。

    exact_result 保存适合程序和日志读取的精确结果，
    latex_result 保存适合后续模型讲解或前端展示的 LaTeX。
    """

    operation: MathOperation

    # 本次计算是否成功。
    success: bool

    # 原始结构化输入的可读描述。
    input_text: str

    # SymPy 返回的精确结果字符串。
    exact_result: str | None = None

    # 结果对应的 LaTeX 表示。
    latex_result: str | None = None

    # 可安全归类的实数适用范围；None 表示本工具没有证明有限范围契约。
    applicability_domain: CalculationScope | None = None

    # 失败原因，仅用于内部流程和调试。
    error: str | None = None

class SolutionStep(BaseModel):
    """
    解答 Agent 输出的一个显式解题步骤。

    该模型只保存用户可见、可以检查的推导内容，
    不保存模型内部的隐藏思维过程。

    calculation 类型的步骤必须提供：
    - operation；
    - expression_before；
    - expression_after。

    后续确定性验证节点会根据这些字段调用 SymPy。
    """

    # 从 1 开始的步骤编号。
    step_id: int = Field(ge=1)

    # 该步骤在做什么，例如“分别对两项求导”。
    description: str = Field(min_length=1)

    # 执行该步骤之前的数学表达式。
    expression_before: str | None = None

    # 执行该步骤之后得到的数学表达式。
    expression_after: str | None = None

    # 使用的公式、定理或逻辑理由。
    justification: str = Field(min_length=1)

    # 后续应该使用哪类方式验证当前步骤。
    verification_type: StepVerificationType = "logic"

    # calculation 类型步骤对应的确定性数学操作。
    operation: MathOperation | None = None

    # 求导、积分、极限或方程求解使用的变量。
    variable: str | None = None

    # solve 操作使用的方程右侧。
    right_expression: str | None = None

    # definite_integral 操作使用的积分下限。
    lower_bound: str | None = None

    # definite_integral 操作使用的积分上限。
    upper_bound: str | None = None

    # limit 操作使用的趋近点。
    limit_point: str | None = None

    @model_validator(mode="after")
    def validate_step_fields(self) -> "SolutionStep":
        """
        清理文本字段，并校验计算步骤所需参数。
    
        Returns:
            SolutionStep:
                通过校验的结构化解答步骤。
    
        Raises:
            ValueError:
                文本为空、变量非法，或者计算操作缺少必要参数。
        """
        self.description = self.description.strip()
        self.justification = self.justification.strip()



        if self.variable is not None:
            self.variable = self.variable.strip()

            if not self.variable:
                self.variable = None

        if self.right_expression is not None:
            self.right_expression = (
                self.right_expression.strip()
            )
    
        if self.expression_before is not None:
            self.expression_before = (
                self.expression_before.strip()
            )
    
        if self.expression_after is not None:
            self.expression_after = (
                self.expression_after.strip()
            )
    
        if self.lower_bound is not None:
            self.lower_bound = self.lower_bound.strip()
    
        if self.upper_bound is not None:
            self.upper_bound = self.upper_bound.strip()
    
        if self.limit_point is not None:
            self.limit_point = self.limit_point.strip()
    
        if not self.description:
            raise ValueError("步骤 description 不能为空")
    
        if not self.justification:
            raise ValueError("步骤 justification 不能为空")

        if self.verification_type != "calculation":
            return self

        if self.operation is None:
            raise ValueError(
                "计算步骤必须提供 operation"
            )

        if not self.expression_before:
            raise ValueError(
                "计算步骤必须提供 expression_before"
            )

        if not self.expression_after:
            raise ValueError(
                "计算步骤必须提供 expression_after"
            )

        variable_required_operations = {
            "differentiate",
            "integrate",
            "definite_integral",
            "limit",
            "solve",
        }

        if (
            self.operation
            in variable_required_operations
            and not self.variable
        ):
            raise ValueError(
                f"{self.operation} 计算步骤必须提供 variable"
            )

        if (
            self.variable is not None
            and not re.fullmatch(
                r"[A-Za-z][A-Za-z0-9_]*",
                self.variable,
            )
        ):
            raise ValueError(
                "数学变量只能使用字母、数字和下划线，"
                "并且必须以字母开头"
            )

    
        if self.operation == "definite_integral":
            if not self.lower_bound or not self.upper_bound:
                raise ValueError(
                    "定积分步骤必须提供 "
                    "lower_bound 和 upper_bound"
                )
    
        if self.operation == "limit":
            if not self.limit_point:
                raise ValueError(
                    "极限步骤必须提供 limit_point"
                )
    
        if self.operation == "solve":
            if not self.right_expression:
                raise ValueError(
                    "方程求解步骤必须提供 right_expression"
                )
        else:
            if not self.right_expression:
                self.right_expression = "0"

        return self

class SolutionDraft(BaseModel):
    """
    解答 Agent 生成的结构化解答草稿。

    steps 保存用户可见的显式步骤，
    final_answer 保存最终结论。

    该草稿后续会依次经过：
    - 确定性步骤检查；
    - Verification Agent 审查；
    - 必要时修正一次；
    - 渲染为最终用户回答。
    """

    steps: list[SolutionStep] = Field(
        min_length=1,
    )

    final_answer: str = Field(min_length=1)

    @model_validator(mode="after")
    def validate_step_order(self) -> "SolutionDraft":
        """
        确保步骤编号从 1 开始并且连续。

        Returns:
            SolutionDraft:
                步骤顺序合法的解答草稿。

        Raises:
            ValueError:
                步骤编号重复、不连续或没有从 1 开始。
        """
        self.final_answer = self.final_answer.strip()

        actual_step_ids = [
            step.step_id
            for step in self.steps
        ]

        expected_step_ids = list(
            range(1, len(self.steps) + 1)
        )

        if actual_step_ids != expected_step_ids:
            raise ValueError(
                "解答步骤编号必须从 1 开始并保持连续"
            )

        return self

class StepVerificationResult(BaseModel):
    """
    单个结构化解答步骤的确定性验证结果。

    calculation 步骤会交给数学验证器执行；
    其他步骤暂时记录为 skipped，后续由 Verification Agent
    继续检查公式、逻辑和引用。
    """

    # 对应 SolutionStep.step_id。
    step_id: int = Field(ge=1)

    # 当前步骤声明的验证类型。
    verification_type: StepVerificationType

    # 当前确定性验证状态。
    status: VerificationStatus

    # 准备展示给内部验证流程的安全结果说明。
    message: str = Field(min_length=1)

    # 解答草稿声称得到的表达式。
    claimed_expression: str | None = None

    # 确定性数学工具重新计算得到的表达式。
    computed_expression: str | None = None

class DeterministicVerificationReport(BaseModel):
    """
    SolutionDraft 的确定性步骤验证报告。

    该报告只描述能够由程序确定性检查的步骤，
    不能替代后续 Verification Agent 对逻辑完整性、
    公式适用条件和教材引用的审查。
    """

    results: list[StepVerificationResult] = Field(
        default_factory=list
    )

    @property
    def calculation_results(
        self,
    ) -> list[StepVerificationResult]:
        """
        返回报告中的全部 calculation 验证结果。
        """
        return [
            result
            for result in self.results
            if result.verification_type == "calculation"
        ]

    @property
    def has_calculation_steps(self) -> bool:
        """
        判断草稿中是否存在可确定性验证的计算步骤。
        """
        return bool(self.calculation_results)

    @property
    def all_calculation_steps_passed(self) -> bool:
        """
        判断所有 calculation 步骤是否全部验证通过。

        没有 calculation 步骤时返回 False，
        避免把“没有验证”错误表达为“全部通过”。
        """
        calculation_results = self.calculation_results

        return bool(calculation_results) and all(
            result.status == "passed"
            for result in calculation_results
        )
    
    @property
    def has_blocking_calculation_issue(self) -> bool:
        """
        判断是否存在会阻止当前结构化答案直接展示的计算问题。

        failed:
            确定性工具成功执行，但草稿结果与工具结果不一致。

        error:
            当前计算步骤无法完成确定性验证。

        skipped 不属于阻塞状态，因为非 calculation 步骤
        本来就不会由确定性数学工具处理。
        """
        return any(
            result.status in {"failed", "error"}
            for result in self.calculation_results
        )

class VerificationIssue(BaseModel):
    """
    Verification Agent 发现的一个可修正问题。

    这里只保存面向程序修正流程的结构化结论，
    不保存模型内部隐藏的思维过程。
    """

    # 问题对应的 SolutionStep。
    # final_answer 层面的问题可以为 None。
    step_id: int | None = Field(
        default=None,
        ge=1,
    )

    # 当前问题所属类型。
    issue_type: VerificationIssueType

    # 简洁说明发现的问题。
    message: str = Field(min_length=1)

    # 给 Revision Agent 的明确修正建议。
    suggestion: str = Field(min_length=1)

    @model_validator(mode="after")
    def normalize_issue(self) -> "VerificationIssue":
        """
        清理 Verification Issue 中的文本字段。
        """
        self.message = self.message.strip()
        self.suggestion = self.suggestion.strip()

        if not self.message:
            raise ValueError(
                "Verification Issue message 不能为空"
            )

        if not self.suggestion:
            raise ValueError(
                "Verification Issue suggestion 不能为空"
            )

        return self

class SolutionVerificationReport(BaseModel):
    """
    Verification Agent 对 SolutionDraft 的结构化审查结果。

    该报告综合检查：
    - 确定性数学验证结果；
    - 公式使用；
    - 用户可见逻辑；
    - 教材或知识库引用；
    - final_answer 与步骤的一致性。
    """

    decision: VerificationDecision

    issues: list[VerificationIssue] = Field(
        default_factory=list
    )

    summary: str = Field(min_length=1)

    @model_validator(mode="after")
    def validate_report(
        self,
    ) -> "SolutionVerificationReport":
        """
        校验审查决定与问题列表之间的一致性。
        """
        self.summary = self.summary.strip()

        if not self.summary:
            raise ValueError(
                "Verification summary 不能为空"
            )

        if (
            self.decision == "approved"
            and self.issues
        ):
            raise ValueError(
                "approved 状态不能包含 unresolved issues"
            )

        if (
            self.decision == "revision_required"
            and not self.issues
        ):
            raise ValueError(
                "revision_required 必须至少包含一个 issue"
            )

        return self

class RetrievedDocument(BaseModel):
    """
    Agent 从向量数据库中检索到的单个文档片段。

    content:
        实际传给大模型的教材文本。

    score:
        向量数据库返回的相关性或距离分数。
        不同向量数据库对分数的定义可能不同，因此允许为空。

    metadata:
        保存文档 ID、章节、页码、课程 ID 等附加信息。
        后续生成教材引用时会使用这些字段。
    """
    content: str
    score: float | None = None
    metadata: dict[str, Any] = Field(default_factory=dict)    

@dataclass(frozen=True)
class ConversationContextSnapshot:
    """One request's immutable, provenance-aware authorized context."""

    history: tuple[ContextTurn, ...]
    pin: RuntimePinnedMemory | None
    profile: RuntimeLearningProfile | None
    overview: RuntimeOverviewSummary | None
    retrieval_candidates: tuple[RuntimeRetrievalCandidate, ...]
    memories: tuple[str, ...]
    personalization_enabled: bool


class AgentState(BaseModel):
    """
    一次教学 Agent 运行过程中的共享状态。

    Agent 的各个处理步骤不再通过大量零散变量传递数据，
    而是读取和更新同一个 AgentState。

    第一阶段只保存现有聊天流程已经使用的数据。
    后续加入问题分类、工具调用和答案验证时，
    再逐步扩展字段。
    """
      # 每次 Agent 请求的唯一标识，用于日志和问题排查。
    request_id: str = Field(
        default_factory=lambda: uuid4().hex,
    )

    # 旧 FastAPI 应用使用的登录用户名。
    #
    # 新 Go Runtime 不再依赖 Python 的旧用户表，
    # 因此通过新链路执行时该字段可以为 None。
    username: str | None = None

    # Go 后端提供的 Starway 用户 UUID。
    #
    # 旧 /ai/ask 兼容路径暂时没有该字段，
    # 因此旧链路执行时可以为 None。
    user_id: str | None = None

    # 用户本次输入的问题。
    question: str

    # 当前教学学科。
    # 第一版由上游显式指定，不由 Agent 自动推断。
    subject: SubjectType = "math"

    education_stage: EducationStage | None = None

    # Redis 中读取的历史对话。
    history: list[dict[str, Any]] = Field(
        default_factory=list,
    )

    # Frozen, provenance-bearing history captured immediately after the
    # request's authorized context loader completes.
    conversation_context_snapshot: ConversationContextSnapshot | None = None

    # 数据库中读取的用户长期记忆文本。
    memories: list[str] = Field(
        default_factory=list,
    )

    # G7 Runtime 提供的 Pin、画像、摘要和检索候选。
    # 旧 /ai/ask 链路不设置该字段。
    runtime_context: Any | None = None

    runtime_retrieval_candidates: list[Any] = Field(
        default_factory=list,
    )

    # 本轮 Runtime 图片请求的紧凑视觉分析 JSON。
    #
    # 只在主线图片请求且分析状态为 sufficient 时设置；旧 /ai/ask、
    # 纯文字 Runtime、side 和 review 都保持 None，默认行为不变。
    # 它只作为"是否需要附加视觉证据规则"的判断依据：
    # 完整分析与原始问题在 question 里，视觉分析正文不会重复存放。
    runtime_vision_context: str | None = None

    # 本轮问题的结构化执行计划。
    # 在问题规划节点执行前，该字段为 None。
    plan: QuestionPlan | None = None

    # Physics Modeling Tool 建立的结构化物理模型。
    #
    # 当前不是物理建模题、没有适用模型，
    # 或建模节点尚未执行时为 None。
    physics_model: PhysicsModel | None = None

    # Physics Modeling Tool 调用、解析或 Schema
    # 校验失败时保存的非致命错误。
    #
    # physics_model=None 且该字段也为 None
    # 表示“当前没有可用模型”，不是执行错误。
    physics_modeling_error: str | None = None

    # 提供给 Solution Agent 的物理建模上下文。
    #
    # 后续由 build_prompt_context 统一根据
    # physics_model 构建。
    physics_model_context: str = ""

    # 从用户问题或 PhysicsModel 中形成的
    # 结构化数学任务。
    calculation_task: CalculationTask | None = None

    # SymPy 或其他确定性数学工具的执行结果。
    # 计算节点执行前为 None。
    calculation_result: CalculationResult | None = None

    # 数学任务提取或执行过程中的非致命错误。
    #
    # 该字段只用于日志、降级处理和后续验证，
    # 不应直接原样显示给用户。
    calculation_error: str | None = None
    
    # 提供给解答模型的确定性数学工具上下文。
    #
    # 该字段由 build_prompt_context 节点统一生成，
    # 不直接保存 SymPy 对象，只保存适合进入 Prompt 的文本。
    calculation_context: str = ""

    # 解答 Agent 生成的结构化解答草稿。
    # 验证 Agent 执行前可能为 None。
    solution_draft: SolutionDraft | None = None
    
    # 解答草稿生成过程中的非致命错误。
    # 只用于日志和降级处理，不直接显示给用户。
    solution_generation_error: str | None = None

    # 结构化草稿的确定性步骤验证报告。
    deterministic_verification_report: (
        DeterministicVerificationReport | None
    ) = None

    # Verification Agent 对当前 SolutionDraft 的结构化审查结果。
    solution_verification_report: (
        SolutionVerificationReport | None
    ) = None
    
    # Verification Agent 调用或解析失败时保存的安全错误。
    solution_verification_error: str | None = None

    # 当前结构化解答已经执行的 Revision 次数。
    #
    # 当前工作流设计最多允许一次自动 Revision。
    revision_count: int = Field(
        default=0,
        ge=0,
    )
    
    # Revision Agent 执行失败时保存的安全错误。
    solution_revision_error: str | None = None

    # 结构化解答草稿经过确定性 Renderer 生成的 Markdown。
    # 为空时，回答节点应回退到原有自由文本生成路径。
    structured_answer_markdown: str | None = None

    # 结构化解答渲染失败时记录的安全错误信息。
    solution_render_error: str | None = None

    # 向量数据库检索到的教材片段。
    retrieved_documents: list[RetrievedDocument] = Field(
        default_factory=list,
    )

    # 由长期记忆列表格式化得到的 Prompt 文本。
    # 这是派生数据，原始记忆仍保存在 memories 中。
    memory_context: str = ""

    # 由向量检索结果格式化得到的教材上下文文本。
    # 后续课程引用仍使用 retrieved_documents 中的 metadata。
    knowledge_context: str = ""

    # 模型已经生成但尚未完成验证和格式化的回答。
    draft_answer: str | None = None

    # 最终准备返回给用户的回答。
    final_answer: str | None = None

    # 标记本轮用户问题和模型回答是否已经成功写入 Redis。
    # 默认为 False，只有两条消息都保存成功后才改为 True。
    conversation_persisted: bool = False
    
    # Agent 执行失败时记录的内部错误信息。
    # 该字段只用于服务端日志和调试，不应原样返回给前端。
    error: str | None = None

    @model_validator(mode="after")
    def validate_user_identity(
        self,
    ) -> "AgentState":
        """
        保证 AgentState 至少拥有一种用户身份。

        旧接口使用 username，
        新 Runtime 使用 Go 提供的 user_id。
        """
        if self.username is not None:
            normalized_username = (
                self.username.strip()
            )

            self.username = (
                normalized_username or None
            )

        if self.user_id is not None:
            normalized_user_id = (
                self.user_id.strip()
            )

            self.user_id = (
                normalized_user_id or None
            )

        if (
            self.username is None
            and self.user_id is None
        ):
            raise ValueError(
                "AgentState 必须提供 "
                "username 或 user_id"
            )

        return self

class AgentExecutionTrace(BaseModel):
    """
    一次 Agent 请求的轻量执行轨迹。

    该对象只记录外部观察者需要知道的
    关键运行事实，不保存完整 AgentState。

    当前主要服务于 Eval 和 Debug，
    后续也可以被更完整的 Observability
    （可观测性）机制复用。
    """

    physics_model_created: bool = False

    calculation_task_created: bool = False

    calculation_extractor_used: bool = False
