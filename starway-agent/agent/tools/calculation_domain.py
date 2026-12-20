"""受限一元实数范围推导；无法归入有限契约时返回 None。"""

from __future__ import annotations

import ast
from typing import Callable

from sympy import Abs, S, Symbol, sign, simplify
from sympy.core.expr import Expr

from agent.schemas import CalculationScope

_BITS = {
    "negative": 0b001,
    "zero": 0b010,
    "positive": 0b100,
}
_MASKS: dict[str, int] = {
    "real": 0b111,
    "positive": 0b100,
    "negative": 0b001,
    "nonzero": 0b101,
    "nonnegative": 0b110,
    "nonpositive": 0b011,
}
_BY_MASK = {mask: name for name, mask in _MASKS.items()}


def infer_internal_expression_domain(
    expression: Expr, variable: Symbol | None
) -> CalculationScope | None:
    """保守分析执行器生成的数学树；不把内部来源等同于全实轴定义域。"""
    symbols = expression.free_symbols
    if not symbols:
        # Pow keeps SymPy's principal-value semantics even for an odd
        # denominator: (-8)**(1/3) is not the real cube root -2. Preserve
        # extended-real constants for the existing infinite-limit result path.
        return "real" if expression.is_extended_real is True else None
    if variable is None:
        if len(symbols) != 1:
            # 多元整式以及正数底数的实指数幂可证明为实值全域；其余
            # 受限节点无法映射到当前一元范围契约，保守返回未知。
            def supported_multivariate(node: Expr) -> bool:
                if not node.free_symbols:
                    return node.is_extended_real is True
                if node.is_Pow:
                    if node.exp.is_Integer:
                        if node.exp.is_negative and node.base.is_zero is not False:
                            return False
                        return supported_multivariate(node.base)
                    if node.exp.is_Rational:
                        if node.base.is_positive is True or (
                            node.exp.is_positive is True
                            and node.base.is_nonnegative is True
                        ):
                            return supported_multivariate(node.base)
                        return False
                    if (
                        node.base.is_positive is True
                        and node.exp.is_real is True
                    ):
                        return supported_multivariate(node.base) and supported_multivariate(node.exp)
                    return False
                if node.func.__name__ in {"exp", "Abs"}:
                    return all(supported_multivariate(arg) for arg in node.args if isinstance(arg, Expr))
                if node.func.__name__ in {"log", "sqrt", "tan", "asin", "acos", "sign"}:
                    return False
                return all(supported_multivariate(arg) for arg in node.args if isinstance(arg, Expr))
            return "real" if supported_multivariate(expression) else None
        variable = next(iter(symbols))

    mask = 0b111
    unknown = False

    def equivalent(left: Expr, right: Expr) -> bool:
        try:
            return simplify(left - right) == 0
        except Exception:
            return False

    def zero_exclusion(value: Expr) -> int | None:
        if value.is_number:
            return 0b111 if value.is_zero is False else None
        if value.is_positive is True or value.is_negative is True:
            return 0b111
        if equivalent(value, variable) or equivalent(value, -variable) or equivalent(value, variable**2):
            return 0b101
        if value.is_Mul:
            result = 0b111
            for factor in value.args:
                item = zero_exclusion(factor)
                if item is None:
                    return None
                result &= item
            return result
        if value.is_Pow and value.exp.is_Integer and value.exp.is_positive:
            return zero_exclusion(value.base)
        return None

    def positivity(value: Expr, strict: bool) -> int | None:
        if value.is_positive is True or (
            not strict and value.is_nonnegative is True
        ):
            return 0b111
        if value.is_number:
            if value.is_zero is True or value.is_negative is True:
                return 0
            return None
        if equivalent(value, variable):
            return 0b100 if strict else 0b110
        if equivalent(value, -variable):
            return 0b001 if strict else 0b011
        if equivalent(value, variable**2):
            return 0b101 if strict else 0b111
        if value.func == Abs and equivalent(value.args[0], variable):
            return 0b101 if strict else 0b111
        return None

    def visit(node: Expr) -> None:
        nonlocal mask, unknown
        if not node.free_symbols and node.is_extended_real is not True:
            unknown = True
            return
        if node.is_Pow:
            exponent = node.exp
            base = node.base
            if exponent.is_Integer:
                if exponent.is_negative:
                    constraint = zero_exclusion(base)
                    if constraint is None:
                        unknown = True
                    else:
                        mask &= constraint
            elif exponent.is_Rational:
                # Every noninteger principal power needs a nonnegative real
                # base, regardless of denominator parity. A negative exponent
                # additionally excludes zero; do not reinterpret Pow as real_root.
                if base.is_positive is True:
                    pass
                else:
                    constraint = positivity(base, strict=exponent.is_negative is True)
                    if constraint is None:
                        unknown = True
                    else:
                        mask &= constraint
            elif base.is_positive is not True or exponent.is_real is not True:
                unknown = True
        elif node.func == Abs:
            pass
        elif node.func.__name__ == "log":
            constraint = positivity(node.args[0], strict=True)
            if constraint is None:
                unknown = True
            else:
                mask &= constraint
        elif node.func.__name__ == "sqrt":
            constraint = positivity(node.args[0], strict=False)
            if constraint is None:
                unknown = True
            else:
                mask &= constraint
        elif node.func.__name__ in {"tan", "asin", "acos"}:
            unknown = True
        for child in node.args:
            if isinstance(child, Expr):
                visit(child)

    visit(expression)
    if unknown:
        return None
    return domain_from_mask(mask)


def domain_mask(value: str | None) -> int | None:
    return _MASKS.get(value) if value is not None else None


def domain_from_mask(value: int) -> CalculationScope | None:
    return _BY_MASK.get(value)  # type: ignore[return-value]


def domain_covers(covering: str | None, requested: str | None) -> bool:
    covering_mask = domain_mask(covering)
    requested_mask = domain_mask(requested)
    return (
        covering_mask is not None
        and requested_mask is not None
        and requested_mask & covering_mask == requested_mask
    )


def infer_expression_domain(
    expression: str,
    variable_name: str,
    *,
    parse_ast: Callable[[str], ast.Expression],
    convert_node: Callable[[ast.AST], Expr],
    get_symbol: Callable[[str], Symbol],
) -> CalculationScope | None:
    """只识别 x、-x、x**2 与常数边界形成的常见实域条件。

    所有其他分母、对数/根式参数与组合条件都保守返回 None，不把未知条件当全实轴。
    """
    try:
        tree = parse_ast(expression)
        variable = get_symbol(variable_name)
    except Exception:
        return None
    mask = 0b111
    unknown = False

    def apply(constraint: int | None) -> None:
        nonlocal mask, unknown
        if constraint is None:
            unknown = True
        else:
            mask &= constraint

    def equivalent(value: Expr, expected: Expr) -> bool:
        try:
            return simplify(value - expected) == 0
        except Exception:
            return False

    def zero_exclusion(value: Expr) -> int | None:
        if value.is_number:
            return 0b111 if value.is_zero is False else None
        if value.is_positive is True or value.is_negative is True:
            return 0b111
        if value.is_Mul:
            result = 0b111
            for factor in value.args:
                factor_domain = zero_exclusion(factor)
                if factor_domain is None:
                    return None
                result &= factor_domain
            return result
        if equivalent(value, variable) or equivalent(value, -variable):
            return 0b101
        if equivalent(value, variable**2):
            return 0b101
        if value.is_Pow and value.exp == S.Half and equivalent(value.base, variable):
            return 0b100
        if value.func == Abs and equivalent(value.args[0], variable):
            return 0b101
        return None

    def positivity(value: Expr, *, strict: bool) -> int | None:
        if value.is_number:
            positive = value.is_positive
            if positive is True:
                return 0b111
            if positive is False:
                return 0
            return None
        if value.func.__name__ == "exp":
            return 0b111
        if equivalent(value, variable):
            return 0b100 if strict else 0b110
        if equivalent(value, -variable):
            return 0b001 if strict else 0b011
        if equivalent(value, variable**2):
            return 0b101 if strict else 0b111
        if value.func == Abs and equivalent(value.args[0], variable):
            return 0b101 if strict else 0b111
        return None

    def visit(node: ast.AST) -> None:
        if isinstance(node, ast.BinOp):
            if isinstance(node.op, ast.Div):
                apply(zero_exclusion(convert_node(node.right)))
            elif isinstance(node.op, ast.Pow):
                exponent = convert_node(node.right)
                if exponent.is_negative is True:
                    apply(zero_exclusion(convert_node(node.left)))
            visit(node.left)
            visit(node.right)
        elif isinstance(node, ast.Call) and isinstance(node.func, ast.Name):
            if node.args:
                argument = convert_node(node.args[0])
                if node.func.id == "log":
                    apply(positivity(argument, strict=True))
                elif node.func.id == "sqrt":
                    apply(positivity(argument, strict=False))
                elif node.func.id in {"tan", "asin", "acos"}:
                    # tan has poles and inverse trigonometric functions have
                    # interval-valued domains that this finite mask cannot encode.
                    # Do not silently turn those unknown conditions into real.
                    apply(None)
                elif node.func.id not in {
                    "sin", "cos", "atan", "exp", "Abs", "sign"
                }:
                    apply(None)
                visit(node.args[0])
            else:
                apply(None)
        elif isinstance(node, ast.Compare):
            apply(None)
        elif isinstance(node, ast.UnaryOp):
            visit(node.operand)

    visit(tree.body)
    if unknown:
        return None
    return domain_from_mask(mask)


def intersect_domains(*values: str | None) -> CalculationScope | None:
    mask = 0b111
    for value in values:
        current = domain_mask(value)
        if current is None:
            return None
        mask &= current
    return domain_from_mask(mask)


def derivative_domain(
    source_expression: str,
    derivative_expression: str,
    source_domain: str | None,
    derivative_domain_value: str | None,
    *,
    parse_ast: Callable[[str], ast.Expression],
    convert_node: Callable[[ast.AST], Expr],
    get_symbol: Callable[[str], Symbol],
    variable_name: str,
) -> CalculationScope | None:
    """结合原定义域与实际数学结构判断可导范围，不只识别 Abs 的字面写法。"""
    try:
        tree = parse_ast(source_expression)
        # sqrt(x**2) 也会安全构造成 Abs(x)。在切换解析器源文本前保留
        # 数学对象；原 AST 的定义域约束已由 source_domain 单独保留。
        source = convert_node(tree.body)
        derivative_tree = parse_ast(derivative_expression)
        derivative = convert_node(derivative_tree.body)
        variable = get_symbol(variable_name)
    except Exception:
        return None
    has_abs_zero_at_variable = False
    has_unrepresented_abs_singularity = False

    def equivalent(left: Expr, right: Expr) -> bool:
        try:
            return simplify(left - right) == 0
        except Exception:
            return False

    def is_homogeneous_linear(value: Expr) -> bool:
        """限定识别非零常数倍的 x；其唯一零点可用 nonzero 表示。"""
        if equivalent(value, variable) or equivalent(value, -variable):
            return True
        if not value.is_Mul:
            return False
        factors = list(value.args)
        variable_factors = [factor for factor in factors if equivalent(factor, variable)]
        if len(variable_factors) != 1:
            return False
        coefficient = S.One
        for factor in factors:
            if factor in variable_factors:
                continue
            if not factor.is_number or factor.is_zero is not False:
                return False
            coefficient *= factor
        return coefficient.is_zero is False

    # 只检查本次安全构造的数学对象，不重新解析字符串或放宽输入语法。
    # Abs(x**2) 等平滑表达式构造后已化为 x**2，不会误删其零点。
    for absolute in source.atoms(Abs):
        argument = absolute.args[0]
        if is_homogeneous_linear(argument):
            has_abs_zero_at_variable = True
        elif equivalent(argument, variable**2):
            pass
        else:
            has_unrepresented_abs_singularity = True
    if has_unrepresented_abs_singularity and derivative.has(sign):
        return None
    if has_abs_zero_at_variable and derivative.has(sign):
        return intersect_domains(source_domain, derivative_domain_value, "nonzero")
    return intersect_domains(source_domain, derivative_domain_value)


def derivative_domain_objects(
    source: Expr,
    derivative: Expr,
    source_domain: str | None,
    derivative_domain_value: str | None,
    variable: Symbol,
) -> str | None:
    """对同次内部数学树推导可导范围；不重新读取展示字符串。"""
    singular_abs = False
    unknown_abs = False

    def equivalent(left: Expr, right: Expr) -> bool:
        try:
            return simplify(left - right) == 0
        except Exception:
            return False

    def homogeneous_linear(value: Expr) -> bool:
        if equivalent(value, variable) or equivalent(value, -variable):
            return True
        if not value.is_Mul:
            return False
        factors = list(value.args)
        variable_factors = [factor for factor in factors if equivalent(factor, variable)]
        if len(variable_factors) != 1:
            return False
        remaining = [factor for factor in factors if factor not in variable_factors]
        return all(
            factor.is_number and factor.is_zero is False
            for factor in remaining
        )

    for absolute in source.atoms(Abs):
        argument = absolute.args[0]
        if homogeneous_linear(argument):
            singular_abs = True
        elif equivalent(argument, variable**2):
            continue
        else:
            unknown_abs = True
    if unknown_abs and derivative.has(sign):
        return None
    if singular_abs and derivative.has(sign):
        return intersect_domains(source_domain, derivative_domain_value, "nonzero")
    return intersect_domains(source_domain, derivative_domain_value)
