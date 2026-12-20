"""
基于现有安全 SymPy 执行器的计算步骤验证器。

该适配器负责：

1. 复用 execute_calculation_task 重新执行数学任务；
2. 使用 SafeSympyExpressionParser 解析声称结果；
3. 根据不同 operation 使用对应的数学等价规则；
4. 返回 CalculationVerificationOutcome。

该模块不会使用 sympify、eval 或 exec 解析外部输入。
"""

import ast
import asyncio

from sympy import Q, diff, refine, simplify
from sympy.core.expr import Expr

from agent.schemas import CalculationTask
from agent.calculation_contract import calculation_failure_code
from agent.tools.safe_sympy import (
    SafeSympyExpressionParser,
    UnsafeMathExpressionError,
    execute_calculation_task_internal,
)
from agent.tools.calculation_domain import (
    domain_covers,
    intersect_domains,
    infer_expression_domain,
)
from agent.verifiers.base import (
    CalculationVerificationOutcome,
)


class CalculationStepVerificationError(RuntimeError):
    """
    确定性计算步骤验证无法完成。
    """

    def __init__(self, message: str, *, code: str = "verification_incomplete") -> None:
        super().__init__(message)
        self.code = calculation_failure_code(code)


class SympyCalculationStepVerifier:
    """
    使用现有安全 SymPy 执行器验证计算步骤。
    """

    async def verify(
        self,
        *,
        task: CalculationTask,
        claimed_expression: str,
    ) -> CalculationVerificationOutcome:
        """
        在线程中重新执行数学任务并检查结果等价性。
        """
        try:
            return await asyncio.to_thread(
                self._verify_sync,
                task,
                claimed_expression,
            )
        except UnsafeMathExpressionError:
            # Unsafe/unsupported model claims are unverified data, not a crashed
            # tool. Keep strict parsing; emit no computed or matching fact. The
            # existing caller can then request semantic revision/escalation.
            raise CalculationStepVerificationError(
                "数学声明不符合受限输入契约，未能验证", code="input_rejected"
            ) from None

    @staticmethod
    def _verify_sync(
        task: CalculationTask,
        claimed_expression: str,
    ) -> CalculationVerificationOutcome:
        """
        同步执行数学任务和等价性判断。

        simplify 类型的步骤如果表达的是方程变形，
        应通过比较变形前后的解集判断方程是否等价，
        而不是把整个等式交给普通表达式解析器。
        """
        parser = SafeSympyExpressionParser()

        if task.operation == "simplify":
            before_equation = _split_equation(
                task.expression
            )

            after_equation = _split_equation(
                claimed_expression
            )

            if (
                before_equation is not None
                or after_equation is not None
            ):
                if (
                    before_equation is None
                    or after_equation is None
                ):
                    return CalculationVerificationOutcome(
                        matched=False,
                        computed_expression=(
                            task.expression
                        ),
                    )

                resolved_variable = _resolve_equation_variable(
                    before_equation=before_equation,
                    after_equation=after_equation,
                    variable_name=task.variable,
                )
                outcome = _verify_equivalent_equation_step(
                    before_equation=before_equation,
                    after_equation=after_equation,
                    variable_name=task.variable,
                    requested_domain=task.requested_domain,
                )
                source_domain = intersect_domains(
                    *(
                        _domain(parser, expression, resolved_variable)
                        for expression in (*before_equation, *after_equation)
                    )
                )
                requested_domain = task.requested_domain or source_domain
                if requested_domain is None or source_domain is None or not domain_covers(
                    source_domain, requested_domain
                ):
                    return _incomplete_outcome()
                if not outcome.succeeded:
                    return _incomplete_outcome()
                return CalculationVerificationOutcome(
                    matched=outcome.matched,
                    computed_expression=outcome.computed_expression,
                    applicability_domain=source_domain,
                    verified_domain=requested_domain,
                )

        execution = execute_calculation_task_internal(
            task
        )
        calculation_result = execution.public_result

        if (
            not calculation_result.success
            or calculation_result.exact_result is None
        ):
            raise CalculationStepVerificationError(
                "确定性数学任务执行失败", code="execution_failed"
            )

        computed_expression = calculation_result.exact_result
        computed_value = execution.value
        if computed_value is None:
            raise CalculationStepVerificationError("内部计算结果缺失", code="execution_failed")

        # The parser from the calculation is retained so external claims share
        # the exact request-local real symbols, but internal results are never
        # fed back through its text parser.
        parser = execution.parser
        if _multi_variable_domain_is_unknown(task, parser, claimed_expression):
            return _incomplete_outcome()
        variable_name = _verification_variable(task, parser, claimed_expression)
        source_domain = (
            "real"
            if variable_name is None
            else _domain(parser, task.expression, variable_name)
        )
        if task.operation == "solve" and variable_name is not None:
            right_domain = _domain(parser, task.right_expression, variable_name)
            source_domain = intersect_domains(source_domain, right_domain)
        requested_domain = task.requested_domain or source_domain
        if requested_domain is None or source_domain is None or not domain_covers(
            source_domain, requested_domain
        ):
            return _incomplete_outcome()

        if task.operation == "solve":
            applicability_domain = source_domain
            matched = _are_solution_sets_equivalent(
                parser=parser,
                computed_solutions=(list(computed_value) if isinstance(computed_value, tuple) else []),
                claimed_expression=claimed_expression,
                domain=requested_domain,
            )
            if matched is None:
                return _incomplete_outcome()

        elif task.operation == "integrate":
            claimed_domain = (
                "real"
                if variable_name is None
                else _domain(parser, claimed_expression, variable_name)
            )
            if claimed_domain is None or not domain_covers(
                claimed_domain, requested_domain
            ):
                return _incomplete_outcome()
            claimed = parser.parse(claimed_expression)
            if variable_name is None:
                return _incomplete_outcome()
            variable = parser.get_symbol(variable_name)
            integrand = parser.parse(task.expression)
            derivative_claim = simplify(diff(claimed, variable))
            matched = _equivalent_on_domain(
                derivative_claim, integrand, requested_domain, variable
            )
            # 保留安全执行器的原始反导数结果；仅当它在请求范围内并非实值
            # 等价表达式时，展示实际核验的导数事实（例如 log(Abs(x))）。
            computed_domain = execution.applicability_domain
            if matched and (
                computed_domain is None
                or not domain_covers(computed_domain, requested_domain)
            ):
                computed_expression = str(integrand)
            applicability_domain = claimed_domain

        else:
            claimed_domain = (
                "real"
                if variable_name is None
                else _domain(parser, claimed_expression, variable_name)
            )
            result_domain = calculation_result.applicability_domain
            applicability_domain = result_domain
            applicability_domain = intersect_domains(
                applicability_domain, claimed_domain
            )
            if applicability_domain is None or not domain_covers(
                applicability_domain, requested_domain
            ):
                return _incomplete_outcome()
            matched = _are_expressions_equivalent(
                left=computed_value if isinstance(computed_value, Expr) else None,
                right=parser.parse(claimed_expression),
                domain=requested_domain,
                variable=(parser.get_symbol(variable_name) if variable_name else None),
            )

        return CalculationVerificationOutcome(
            matched=matched,
            computed_expression=computed_expression,
            succeeded=True,
            applicability_domain=applicability_domain,
            verified_domain=requested_domain,
        )


def _incomplete_outcome() -> CalculationVerificationOutcome:
    return CalculationVerificationOutcome(
        matched=None,
        computed_expression=None,
        succeeded=False,
        applicability_domain=None,
        verified_domain=None,
        failure_code="scope_unproven",
    )


def _domain(
    parser: SafeSympyExpressionParser, expression: str, variable_name: str
) -> str | None:
    return infer_expression_domain(
        expression,
        variable_name,
        parse_ast=parser._parse_ast,
        convert_node=parser._convert_node,
        get_symbol=parser.get_symbol,
    )


def _verification_variable(
    task: CalculationTask,
    parser: SafeSympyExpressionParser,
    claimed_expression: str,
) -> str | None:
    if task.variable is not None:
        return task.variable
    names: set[str] = set()
    constants = set(parser.ALLOWED_CONSTANTS)
    functions = set(parser.ALLOWED_FUNCTIONS)
    for expression in (task.expression, claimed_expression):
        tree = parser._parse_ast(expression)
        names.update(
            node.id
            for node in ast.walk(tree)
            if isinstance(node, ast.Name)
            and node.id not in constants
            and node.id not in functions
        )
    # A scalar arithmetic identity has no domain variable to infer. Preserve
    # the requested coverage below; never invent x just because a scope is set.
    # Count AST names from BOTH sides, not simplified free_symbols: x/x must
    # retain its original exclusion and a variable in a claim must not vanish.
    if task.operation == "simplify" and not names:
        return None
    if task.operation == "simplify" and task.requested_domain is None:
        if len(names) > 1:
            expressions = (task.expression, claimed_expression)
            if all(not _requires_domain_analysis(parser._parse_ast(item)) for item in expressions):
                return None
            return None
    if len(names) != 1:
        raise CalculationStepVerificationError(
            "无法唯一确定数学范围变量", code="variable_ambiguous"
        )
    return next(iter(names))


def _requires_domain_analysis(tree: ast.Expression) -> bool:
    for node in ast.walk(tree):
        if isinstance(node, ast.BinOp):
            if isinstance(node.op, ast.Div) and any(
                isinstance(child, ast.Name)
                for child in ast.walk(node.right)
            ):
                return True
            if isinstance(node.op, ast.Pow) and isinstance(node.right, ast.UnaryOp) and any(
                isinstance(child, ast.Name)
                for child in ast.walk(node.left)
            ):
                if isinstance(node.right.op, ast.USub):
                    return True
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Name):
            if node.func.id in {"log", "sqrt", "tan", "asin", "acos"} and node.args and any(
                isinstance(child, ast.Name)
                for child in ast.walk(node.args[0])
            ):
                return True
    return False


def _multi_variable_domain_is_unknown(
    task: CalculationTask,
    parser: SafeSympyExpressionParser,
    claimed_expression: str,
) -> bool:
    if task.operation != "simplify" or task.requested_domain is not None:
        return False
    names: set[str] = set()
    ignored = set(parser.ALLOWED_CONSTANTS) | set(parser.ALLOWED_FUNCTIONS)
    for expression in (task.expression, claimed_expression):
        tree = parser._parse_ast(expression)
        names.update(
            node.id
            for node in ast.walk(tree)
            if isinstance(node, ast.Name) and node.id not in ignored
        )
    return len(names) > 1 and any(
        _requires_domain_analysis(parser._parse_ast(expression))
        for expression in (task.expression, claimed_expression)
    )


def _refine_on_domain(expression: Expr, domain: str, variable: Expr) -> Expr:
    if domain == "positive":
        return simplify(refine(expression, Q.positive(variable)))
    if domain == "negative":
        return simplify(refine(expression, Q.negative(variable)))
    return simplify(expression)


def _equivalent_on_domain(
    left: Expr, right: Expr, domain: str, variable: Expr
) -> bool:
    if domain == "nonzero":
        return all(
            simplify(
                _refine_on_domain(left, component, variable)
                - _refine_on_domain(right, component, variable)
            ) == 0
            for component in ("positive", "negative")
        )
    return simplify(
        _refine_on_domain(left, domain, variable)
        - _refine_on_domain(right, domain, variable)
    ) == 0

def _split_equation(
    text: str,
) -> tuple[str, str] | None:
    """
    将单等号形式的方程拆分为左右两侧。

    普通数学表达式返回 None。
    当前只接受恰好一个等号，
    避免把复杂或非法文本误判为方程。
    """
    parts = text.split("=")

    if len(parts) != 2:
        return None

    left = parts[0].strip()
    right = parts[1].strip()

    if not left or not right:
        return None

    return left, right

def _resolve_equation_variable(
    *,
    before_equation: tuple[str, str],
    after_equation: tuple[str, str],
    variable_name: str | None,
) -> str:
    """
    确定方程等价性验证使用的唯一变量。

    如果上游 CalculationTask 已明确提供 variable，
    则直接沿用。

    simplify 步骤允许 variable=None。
    此时从变形前后方程的四个表达式中，
    使用安全 SymPy Parser 收集自由变量。

    只有恰好存在一个自由变量时才允许推断；
    零个或多个变量都视为无法安全确定。
    """
    if variable_name is not None:
        return variable_name

    parser = SafeSympyExpressionParser()

    expressions = [
        *before_equation,
        *after_equation,
    ]

    symbol_names: set[str] = set()

    for expression in expressions:
        parsed_expression = parser.parse(
            expression
        )

        symbol_names.update(
            str(symbol)
            for symbol
            in parsed_expression.free_symbols
        )

    if len(symbol_names) != 1:
        raise CalculationStepVerificationError(
            "无法唯一确定方程验证变量"
        )

    return next(
        iter(symbol_names)
    )


def _verify_equivalent_equation_step(
    *,
    before_equation: tuple[str, str],
    after_equation: tuple[str, str],
    variable_name: str | None,
    requested_domain: str | None,
) -> CalculationVerificationOutcome:
    """
    通过比较解集验证两个一元方程是否等价。

    方程左右两侧分别转换为安全的 solve 任务，
    并复用现有 Safe SymPy 执行器求解。
    """
    resolved_variable = (
        _resolve_equation_variable(
            before_equation=before_equation,
            after_equation=after_equation,
            variable_name=variable_name,
        )
    )

    before_left, before_right = (
        before_equation
    )

    after_left, after_right = (
        after_equation
    )

    parser = SafeSympyExpressionParser()
    before_execution = execute_calculation_task_internal(
        CalculationTask(
            operation="solve",
            expression=before_left,
            right_expression=before_right,
            variable=resolved_variable,
        ), parser=parser,
    )

    after_execution = execute_calculation_task_internal(
        CalculationTask(
            operation="solve",
            expression=after_left,
            right_expression=after_right,
            variable=resolved_variable,
        ), parser=parser,
    )

    if (
        not before_execution.public_result.success
        or before_execution.public_result.exact_result is None
        or not after_execution.public_result.success
        or after_execution.public_result.exact_result is None
        or not isinstance(before_execution.value, tuple)
        or not isinstance(after_execution.value, tuple)
    ):
        raise CalculationStepVerificationError(
            "方程等价性验证执行失败"
        )

    before_result = before_execution.public_result
    parser = before_execution.parser

    # 两侧都是安全执行器实际算出的全局解集，不是模型直接提供的根列表。
    # 可对两侧按请求范围筛选；外部 claimed_expression 根列表则不可丢项。
    domain = requested_domain or "real"
    before_solutions = _solutions_in_domain(
        list(before_execution.value), domain
    )
    after_solutions = _solutions_in_domain(
        list(after_execution.value), domain
    )

    if before_solutions is None or after_solutions is None:
        return CalculationVerificationOutcome(
            matched=None,
            computed_expression=before_result.exact_result,
            succeeded=False,
        )

    return CalculationVerificationOutcome(
        matched=_solution_values_equivalent(before_solutions, after_solutions),
        computed_expression=(
            before_result.exact_result
        ),
    )

def _are_expressions_equivalent(
    *, left: Expr | None, right: Expr, domain: str,
    variable: Expr | None,
) -> bool:
    """
    判断两个普通数学表达式是否等价。
    """
    if left is None:
        return False
    if variable is None:
        return simplify(left - right) == 0
    return _equivalent_on_domain(
        left, right, domain, variable
    )


def _are_solution_sets_equivalent(
    *,
    parser: SafeSympyExpressionParser,
    computed_solutions: list[Expr],
    claimed_expression: str,
    domain: str = "real",
) -> bool | None:
    """
    判断两个方程解列表是否忽略顺序后数学等价。
    """
    claimed_solutions = (
        parser.parse_expression_sequence(
            claimed_expression
        )
    )

    computed_solutions = _solutions_in_domain(computed_solutions, domain)
    scoped_claims = _solutions_in_domain(claimed_solutions, domain)
    if computed_solutions is None or scoped_claims is None:
        return None
    # 程序复算的全局解可按请求范围筛选；声明却必须逐项有效，不能通过
    # 删除域外/非实根把一个错误列表变成正确列表（甚至变成空集）。
    if len(scoped_claims) != len(claimed_solutions):
        return False
    return _solution_values_equivalent(computed_solutions, scoped_claims)


def _solution_values_equivalent(
    computed_solutions: list[Expr], claimed_solutions: list[Expr]
) -> bool:
    """仅比较已按各自信任来源完成范围校验的解集，顺序不影响一致性。"""
    if len(computed_solutions) != len(
        claimed_solutions
    ):
        return False

    unmatched_claimed: list[Expr] = list(
        claimed_solutions
    )

    for computed_solution in computed_solutions:
        matched_index: int | None = None

        for index, claimed_solution in enumerate(
            unmatched_claimed
        ):
            if simplify(computed_solution - claimed_solution) == 0:
                matched_index = index
                break
            
        if matched_index is None:
            return False

        unmatched_claimed.pop(matched_index)

    return not unmatched_claimed


def _solutions_in_domain(solutions: list[Expr], domain: str) -> list[Expr] | None:
    """按有限范围契约过滤可证明为实数的有限解集；未知符号时拒绝完整核验。"""
    if domain not in {
        "real", "positive", "negative", "nonzero", "nonnegative", "nonpositive"
    }:
        return None
    selected: list[Expr] = []
    for solution in solutions:
        if solution.free_symbols or solution.is_real is not True:
            if solution.is_real is False:
                continue
            return None
        positive = solution.is_positive is True
        negative = solution.is_negative is True
        zero = solution.is_zero is True
        if not (positive or negative or zero):
            return None
        if domain == "real" or (
            domain == "positive" and positive
        ) or (
            domain == "negative" and negative
        ) or (
            domain == "nonzero" and (positive or negative)
        ) or (
            domain == "nonnegative" and (positive or zero)
        ) or (
            domain == "nonpositive" and (negative or zero)
        ):
            selected.append(solution)
    return selected
