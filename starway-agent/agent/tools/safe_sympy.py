"""
受限的 SymPy 数学执行器。

安全设计：
1. 不直接使用 parse_expr() 或字符串 sympify()；
2. 使用 Python AST 解析表达式；
3. 只允许白名单节点、运算符、函数和常量；
4. 禁止属性访问、下标访问、导入、列表推导等语法；
5. 限制表达式长度、AST 节点数和幂指数大小。

当前支持：
- simplify：表达式化简；
- differentiate：求导；
- integrate：不定积分；
- definite_integral：定积分；
- limit：极限；
- solve：单变量方程求解。
"""

import ast
import io
import re
import tokenize
from dataclasses import dataclass
from typing import Any

from sympy import (
    Abs,
    E,
    Eq,
    Integer,
    Rational,
    Symbol,
    acos,
    asin,
    atan,
    cos,
    diff,
    exp,
    integrate,
    latex,
    limit,
    log,
    oo,
    pi,
    simplify,
    sin,
    sign,
    S,
    solve,
    sqrt,
    sstr,
    tan,
)
from sympy.core.expr import Expr
from sympy import nan, zoo

from agent.schemas import CalculationResult, CalculationTask
from agent.tools.calculation_domain import (
    derivative_domain_objects,
    infer_expression_domain,
    infer_internal_expression_domain,
    intersect_domains,
)
from core.logger import logger


class UnsafeMathExpressionError(ValueError):
    """
    数学表达式包含不允许的语法或超出安全限制。
    """


@dataclass(frozen=True)
class InternalCalculationResult:
    """单次安全执行的内部事实；数学对象不进入公开 DTO 或序列化层。"""

    public_result: CalculationResult
    parser: "SafeSympyExpressionParser"
    value: Expr | tuple[Expr, ...] | None
    source_domain: str | None
    applicability_domain: str | None


class SafeSympyExpressionParser:
    """
    使用 AST 白名单将字符串转换为 SymPy 表达式。

    Args:
        max_length:
            允许的表达式最大字符数。

        max_nodes:
            允许的 AST 最大节点数，防止构造异常复杂的输入。

        max_power:
            允许的整数幂绝对值上限。
    """

    ALLOWED_FUNCTIONS = {
        "sin": sin,
        "cos": cos,
        "tan": tan,
        "asin": asin,
        "acos": acos,
        "atan": atan,
        "exp": exp,
        "log": log,
        "sqrt": sqrt,
        "Abs": Abs,
        "sign": sign,
    }

    ALLOWED_CONSTANTS = {
        "pi": pi,
        "E": E,
        "oo": oo,
    }

    VARIABLE_PATTERN = re.compile(
        r"[A-Za-z][A-Za-z0-9_]*"
    )

    def __init__(
        self,
        *,
        max_length: int = 500,
        max_nodes: int = 100,
        max_power: int = 20,
    ):
        self._max_length = max_length
        self._max_nodes = max_nodes
        self._max_power = max_power
        self._symbols: dict[str, Symbol] = {}
        self._source = ""

    def get_symbol(self, name: str) -> Symbol:
        """
        获取或创建同名 SymPy Symbol。

        同一次解析过程中，相同变量名始终对应同一个 Symbol。
        """
        if not self.VARIABLE_PATTERN.fullmatch(name):
            raise UnsafeMathExpressionError(
                f"非法变量名：{name}"
            )

        if name.startswith("__"):
            raise UnsafeMathExpressionError(
                "不允许使用双下划线变量"
            )

        if name not in self._symbols:
            self._symbols[name] = Symbol(
                name,
                real=True,
            )

        return self._symbols[name]


    def parse(self, expression: str) -> Expr:
        """
        将受限数学字符串转换为 SymPy 表达式。
        """
        tree = self._parse_ast(expression)

        return self._convert_node(tree.body)

    def parse_expression_sequence(
        self,
        expression: str,
    ) -> list[Expr]:
        """
        安全解析由数学表达式组成的 List 或 Tuple。
    
        该方法用于解析 SymPy solve 返回的字符串，
        例如：
    
        - [2, 3]
        - (2, 3)
        - []
    
        Args:
            expression:
                只允许以 List 或 Tuple 作为顶层结构的表达式。
    
        Returns:
            list[Expr]:
                安全构造的 SymPy 表达式列表。
    
        Raises:
            UnsafeMathExpressionError:
                顶层结构不是 List 或 Tuple，
                或元素中包含非法语法。
        """
        tree = self._parse_ast(expression)
    
        if not isinstance(
            tree.body,
            (ast.List, ast.Tuple),
        ):
            raise UnsafeMathExpressionError(
                "方程解必须使用列表或元组表示"
            )
    
        return [
            self._convert_node(element)
            for element in tree.body.elts
        ]
    

    def _parse_ast(
        self,
        expression: str,
    ) -> ast.Expression:
        """
        对输入执行统一的长度、语法和复杂度校验。
        """
        normalized = expression.strip().replace(
            "^",
            "**",
        )

        if not normalized:
            raise UnsafeMathExpressionError(
                "数学表达式不能为空"
            )

        if len(normalized) > self._max_length:
            raise UnsafeMathExpressionError(
                "数学表达式长度超过限制"
            )

        _validate_numeric_tokens(normalized)

        try:
            tree = ast.parse(
                normalized,
                mode="eval",
            )
        except SyntaxError as exc:
            raise UnsafeMathExpressionError(
                "数学表达式语法错误"
            ) from exc

        node_count = sum(
            1
            for _ in ast.walk(tree)
        )

        if node_count > self._max_nodes:
            raise UnsafeMathExpressionError(
                "数学表达式复杂度超过限制"
            )

        self._source = normalized
        return tree

    def _convert_node(
        self,
        node: ast.AST,
    ) -> Expr:
        """
        递归地将允许的 AST 节点转换为 SymPy 对象。
        """
        if isinstance(node, ast.Constant):
            if isinstance(node.value, bool):
                raise UnsafeMathExpressionError(
                    "不允许布尔值"
                )

            if isinstance(node.value, (int, float)):
                token_text = ast.get_source_segment(self._source, node)
                if not isinstance(token_text, str):
                    raise UnsafeMathExpressionError("数字格式无法安全读取")
                return _exact_numeric_literal(token_text)

            raise UnsafeMathExpressionError(
                "只允许整数和小数常量"
            )

        if isinstance(node, ast.Name):
            if node.id in self.ALLOWED_CONSTANTS:
                return self.ALLOWED_CONSTANTS[node.id]

            return self.get_symbol(node.id)

        if isinstance(node, ast.UnaryOp):
            operand = self._convert_node(
                node.operand
            )

            if isinstance(node.op, ast.UAdd):
                return operand

            if isinstance(node.op, ast.USub):
                return -operand

            raise UnsafeMathExpressionError(
                "不允许该一元运算"
            )

        if isinstance(node, ast.BinOp):
            left = self._convert_node(node.left)
            right = self._convert_node(node.right)

            if isinstance(node.op, ast.Add):
                return left + right

            if isinstance(node.op, ast.Sub):
                return left - right

            if isinstance(node.op, ast.Mult):
                return left * right

            if isinstance(node.op, ast.Div):
                if right.is_zero is True:
                    raise UnsafeMathExpressionError("除数确定为零，未执行计算")
                return left / right

            if isinstance(node.op, ast.Pow):
                if left.is_zero is True and right.is_negative is True:
                    raise UnsafeMathExpressionError("零的负幂未定义，未执行计算")
                return self._build_power(
                    base=left,
                    exponent=right,
                )

            raise UnsafeMathExpressionError(
                "只允许加、减、乘、除和幂运算"
            )

        if isinstance(node, ast.Call):
            return self._build_function_call(node)

        # Attribute、Subscript、Lambda、ListComp 等节点
        # 都会进入这里并被拒绝。
        raise UnsafeMathExpressionError(
            f"不允许的表达式语法："
            f"{type(node).__name__}"
        )

    def _build_power(
        self,
        *,
        base: Expr,
        exponent: Expr,
    ) -> Expr:
        """
        构建受到范围限制的整数幂。
        """
        if not exponent.is_Integer:
            raise UnsafeMathExpressionError(
                "当前只允许整数幂"
            )

        exponent_value = int(exponent)

        if abs(exponent_value) > self._max_power:
            raise UnsafeMathExpressionError(
                "幂指数超过允许范围"
            )

        return base ** exponent_value

    def _build_function_call(
        self,
        node: ast.Call,
    ) -> Expr:
        """
        构建白名单中的单参数数学函数调用。
        """
        if not isinstance(node.func, ast.Name):
            raise UnsafeMathExpressionError(
                "不允许属性方法或动态函数调用"
            )

        function_name = node.func.id
        function = self.ALLOWED_FUNCTIONS.get(
            function_name
        )

        if function is None:
            raise UnsafeMathExpressionError(
                "不允许的数学函数"
            )

        if node.keywords:
            raise UnsafeMathExpressionError(
                "数学函数不允许关键字参数"
            )

        if len(node.args) != 1:
            raise UnsafeMathExpressionError(
                "当前数学函数只允许一个参数"
            )

        argument = self._convert_node(
            node.args[0]
        )

        return function(argument)


MAX_NUMERIC_LITERAL_DIGITS = 64
MAX_SCIENTIFIC_EXPONENT_ABS = 100
_DECIMAL_LITERAL = re.compile(
    r"(?:[0-9](?:_?[0-9])*(?:\.(?:[0-9](?:_?[0-9])*)?)?|\.(?:[0-9](?:_?[0-9])*))(?:[eE]([+-]?[0-9](?:_?[0-9])*))?\Z"
)


def _validate_numeric_tokens(expression: str) -> None:
    """在 AST/大整数构造前限制原始数字词元的位数与科学计数指数。"""
    try:
        tokens = tokenize.generate_tokens(io.StringIO(expression).readline)
        for token in tokens:
            if token.type != tokenize.NUMBER:
                continue
            raw = token.string
            digits = sum(character.isdigit() for character in raw.split("e")[0].split("E")[0])
            if digits > MAX_NUMERIC_LITERAL_DIGITS:
                raise UnsafeMathExpressionError("数字字面量超过长度限制")
            match = _DECIMAL_LITERAL.fullmatch(raw)
            if match and match.group(1) is not None:
                exponent_digits = match.group(1).lstrip("+-").replace("_", "")
                if len(exponent_digits) > len(str(MAX_SCIENTIFIC_EXPONENT_ABS)):
                    raise UnsafeMathExpressionError("科学计数指数超过限制")
                try:
                    exponent = int(match.group(1).replace("_", ""))
                except ValueError:
                    raise UnsafeMathExpressionError("科学计数指数超过限制") from None
                if abs(exponent) > MAX_SCIENTIFIC_EXPONENT_ABS:
                    raise UnsafeMathExpressionError("科学计数指数超过限制")
    except (tokenize.TokenError, IndentationError):
        # 语法错误仍由统一 AST 解析器给出固定反馈。
        return


def _exact_numeric_literal(raw: str) -> Expr:
    match = _DECIMAL_LITERAL.fullmatch(raw)
    if match is None:
        raise UnsafeMathExpressionError("数字字面量格式不受支持")
    raw = raw.replace("_", "")
    mantissa, _, exponent_text = raw.lower().partition("e")
    exponent = int(exponent_text) if exponent_text else 0
    if abs(exponent) > MAX_SCIENTIFIC_EXPONENT_ABS:
        raise UnsafeMathExpressionError("科学计数指数超过限制")
    whole, dot, fractional = mantissa.partition(".")
    digits = (whole or "0") + fractional
    numerator = int(digits)
    scale = len(fractional) - exponent
    if scale <= 0:
        return Integer(numerator * (10 ** (-scale)))
    return Rational(numerator, 10**scale)


def execute_calculation_task(
    task: CalculationTask,
) -> CalculationResult:
    """
    使用 SymPy 执行结构化数学任务。

    Args:
        task:
            已经过 Pydantic 校验的 CalculationTask。

    Returns:
        CalculationResult:
            成功时包含精确结果和 LaTeX；
            失败时包含安全错误信息。

    注意：
        该函数不会抛出普通解析或计算异常，
        而是将其转换为 success=False 的结果。
    """
    return execute_calculation_task_internal(task).public_result


MAX_INTERNAL_RESULT_NODES = 500
MAX_INTERNAL_SOLUTION_COUNT = 100
MAX_PUBLIC_RESULT_CHARS = 8192


def execute_calculation_task_internal(
    task: CalculationTask,
    *, parser: "SafeSympyExpressionParser | None" = None,
) -> InternalCalculationResult:
    """执行一次受限任务，并同时保留内部对象与兼容的公开结果投影。

    此接口只供同一请求内的确定性核查使用；不得缓存、序列化或跨请求传递。
    """
    parser = parser or SafeSympyExpressionParser()
    source_expression: Expr | None = None
    source_domain: str | None = None

    try:
        source_tree = parser._parse_ast(task.expression)
        source_expression = parser._convert_node(source_tree.body)
        source_domain = _infer_domain(parser, task.expression, task.variable)
        expression = source_expression
        
        input_text = task.expression
        
        if task.operation == "simplify":
            result: Any = simplify(expression)
        
        else:
            if not task.variable:
                raise ValueError(
                    f"{task.operation} 任务缺少 variable"
                )
        
            variable = parser.get_symbol(
                task.variable
            )
        
            if task.operation == "differentiate":
                result = diff(
                    expression,
                    variable,
                )
        
            elif task.operation == "integrate":
                result = integrate(
                    expression,
                    variable,
                )
        
            elif task.operation == "definite_integral":
                lower_bound = parser.parse(
                    task.lower_bound or ""
                )
        
                upper_bound = parser.parse(
                    task.upper_bound or ""
                )

                source_domain = _infer_domain(parser, task.expression, task.variable)
                if source_domain == "nonzero" and _interval_crosses_zero(
                    lower_bound, upper_bound
                ):
                    raise UnsafeMathExpressionError(
                        "定积分区间跨越被积表达式的奇点，未完成计算"
                    )
        
                result = integrate(
                    expression,
                    (
                        variable,
                        lower_bound,
                        upper_bound,
                    ),
                )
        
                input_text = (
                    f"integrate({task.expression}, "
                    f"{task.variable}, "
                    f"{task.lower_bound}, "
                    f"{task.upper_bound})"
                )
        
            elif task.operation == "limit":
                limit_point = parser.parse(
                    task.limit_point or ""
                )
        
                result = limit(
                    expression,
                    variable,
                    limit_point,
                )
        
                input_text = (
                    f"limit({task.expression}, "
                    f"{task.variable}, "
                    f"{task.limit_point})"
                )
        
            elif task.operation == "solve":
                right_expression = parser.parse(
                    task.right_expression
                )
        
                equation = Eq(
                    expression,
                    right_expression,
                )
        
                result = solve(
                    equation,
                    variable,
                )
        
                input_text = (
                    f"{task.expression} = "
                    f"{task.right_expression}"
                )
        
            else:
                raise ValueError(
                    f"不支持的数学操作：{task.operation}"
                )

        if _contains_indeterminate(result):
            raise UnsafeMathExpressionError("计算结果未定义，未作为成功结果返回")
        if task.operation != "limit" and _contains_infinity(result):
            raise UnsafeMathExpressionError("计算结果不是有限数学值，未作为成功结果返回")

        if isinstance(result, (list, tuple)):
            if len(result) > MAX_INTERNAL_SOLUTION_COUNT:
                raise UnsafeMathExpressionError("解的数量超过内部结果限制")
            internal_value: Expr | tuple[Expr, ...] = tuple(result)
        elif isinstance(result, Expr):
            internal_value = result
        else:
            raise UnsafeMathExpressionError("计算结果类型不受支持")

        if _internal_result_node_count(internal_value) > MAX_INTERNAL_RESULT_NODES:
            raise UnsafeMathExpressionError("内部计算结果复杂度超过限制")

        internal_variable_name = task.variable or _single_ast_variable(parser, task.expression)
        internal_domain = _internal_value_domain(
            internal_value,
            parser.get_symbol(internal_variable_name) if internal_variable_name else None,
        )
        applicability_domain = _task_result_domain(
            parser=parser,
            task=task,
            source_domain=source_domain,
            result_domain=internal_domain,
            source_expression=source_expression,
            result_expression=internal_value if isinstance(internal_value, Expr) else None,
        )

        exact_result = sstr(result)
        if len(exact_result) > MAX_PUBLIC_RESULT_CHARS:
            raise UnsafeMathExpressionError("计算结果文本超过输出限制")
        latex_result = latex(result)
        if len(latex_result) > MAX_PUBLIC_RESULT_CHARS:
            raise UnsafeMathExpressionError("计算结果文本超过输出限制")

        public_result = CalculationResult(
            operation=task.operation,
            success=True,
            input_text=input_text,
            exact_result=exact_result,
            latex_result=latex_result,
            applicability_domain=applicability_domain,
        )
        return InternalCalculationResult(
            public_result=public_result,
            parser=parser,
            value=internal_value,
            source_domain=source_domain,
            applicability_domain=applicability_domain,
        )

    except (
        UnsafeMathExpressionError,
        TypeError,
        ValueError,
    ) as exc:
        logger.warning(
            "数学任务未完成（operation={}, error_type={}）",
            task.operation,
            type(exc).__name__,
        )
        safe_error = (
            str(exc)
            if isinstance(exc, UnsafeMathExpressionError)
            else "数学任务未能完成"
        )

        return InternalCalculationResult(
            public_result=CalculationResult(
                operation=task.operation,
                success=False,
                input_text=task.expression,
                error=safe_error,
            ),
            parser=parser,
            value=None,
            source_domain=source_domain,
            applicability_domain=None,
        )

    except Exception as exc:
        # 未预期的 SymPy 内部异常只记录在服务端。
        # 只记类型名：异常原文可能夹带题目表达式，落盘即泄露。
        logger.error(
            "SymPy 执行数学任务时发生未预期异常"
            f"（错误类型={type(exc).__name__}）"
        )

        return InternalCalculationResult(
            public_result=CalculationResult(
                operation=task.operation,
                success=False,
                input_text=task.expression,
                error="数学工具执行失败",
            ),
            parser=parser,
            value=None,
            source_domain=source_domain,
            applicability_domain=None,
        )


def _infer_domain(
    parser: SafeSympyExpressionParser,
    expression: str,
    variable: str | None,
) -> str | None:
    if variable is None:
        try:
            tree = parser._parse_ast(expression)
        except Exception:
            return None
        ignored = set(parser.ALLOWED_CONSTANTS) | set(parser.ALLOWED_FUNCTIONS)
        names = {
            node.id
            for node in ast.walk(tree)
            if isinstance(node, ast.Name) and node.id not in ignored
        }
        if not names:
            return "real"
        if len(names) == 1:
            variable = next(iter(names))
        else:
            # 多变量普通代数表达式自然处处有定义；但本契约不能表达复合
            # 分母、根式/对数约束或区间型函数的多变量定义域。
            for node in ast.walk(tree):
                if isinstance(node, ast.BinOp):
                    if isinstance(node.op, ast.Div) and any(
                        isinstance(child, ast.Name)
                        and child.id not in ignored
                        for child in ast.walk(node.right)
                    ):
                        return None
                    if isinstance(node.op, ast.Pow) and any(
                        isinstance(child, ast.Name)
                        and child.id not in ignored
                        for child in ast.walk(node.left)
                    ):
                        exponent = parser._convert_node(node.right)
                        if exponent.is_negative is True:
                            return None
                if (
                    isinstance(node, ast.Call)
                    and isinstance(node.func, ast.Name)
                    and node.func.id in {"log", "sqrt", "tan", "asin", "acos"}
                    and node.args
                    and any(
                        isinstance(child, ast.Name)
                        and child.id not in ignored
                        for child in ast.walk(node.args[0])
                    )
                ):
                    return None
            return "real"
    return infer_expression_domain(
        expression,
        variable,
        parse_ast=parser._parse_ast,
        convert_node=parser._convert_node,
        get_symbol=parser.get_symbol,
    )


def _task_result_domain(
    *,
    parser: SafeSympyExpressionParser,
    task: CalculationTask,
    source_domain: str | None,
    result_domain: str | None,
    source_expression: Expr | None,
    result_expression: Expr | None,
) -> str | None:
    if (
        task.operation == "differentiate"
        and task.variable
        and source_expression is not None
        and result_expression is not None
    ):
        return derivative_domain_objects(
            source_expression, result_expression, source_domain, result_domain,
            parser.get_symbol(task.variable),
        )
    if task.operation == "solve":
        right_domain = _infer_domain(parser, task.right_expression, task.variable)
        return _intersect_domain_values(source_domain, right_domain)
    return _intersect_domain_values(source_domain, result_domain)


def _intersect_domain_values(*domains: str | None) -> str | None:
    return intersect_domains(*domains)


def _internal_result_node_count(value: Expr | tuple[Expr, ...]) -> int:
    expressions = value if isinstance(value, tuple) else (value,)
    total = 0
    estimated_numeric_chars = 0
    for expression in expressions:
        depth_stack = [(expression, 1)]
        while depth_stack:
            node, depth = depth_stack.pop()
            total += 1
            if total > MAX_INTERNAL_RESULT_NODES or depth > 100:
                return MAX_INTERNAL_RESULT_NODES + 1
            if isinstance(node, Integer) and abs(int(node)).bit_length() > 24_000:
                return MAX_INTERNAL_RESULT_NODES + 1
            if isinstance(node, Integer):
                estimated_numeric_chars += _integer_decimal_chars_upper_bound(int(node))
                if estimated_numeric_chars > MAX_PUBLIC_RESULT_CHARS:
                    return MAX_INTERNAL_RESULT_NODES + 1
            elif isinstance(node, Rational):
                if max(abs(int(node.p)).bit_length(), int(node.q).bit_length()) > 24_000:
                    return MAX_INTERNAL_RESULT_NODES + 1
                # Rational is atomic in SymPy: estimate both integer parts
                # before sstr/latex can materialize the public projection.
                estimated_numeric_chars += (
                    _integer_decimal_chars_upper_bound(int(node.p))
                    + _integer_decimal_chars_upper_bound(int(node.q))
                    + 1  # slash
                )
                if estimated_numeric_chars > MAX_PUBLIC_RESULT_CHARS:
                    return MAX_INTERNAL_RESULT_NODES + 1
            depth_stack.extend(
                (child, depth + 1) for child in getattr(node, "args", ())
                if isinstance(child, Expr)
            )
    return total


def _integer_decimal_chars_upper_bound(value: int) -> int:
    """Cheap conservative decimal width without formatting a huge integer."""
    magnitude = abs(value)
    bits = magnitude.bit_length()
    digits = max(1, (bits * 30_103 + 99_999) // 100_000)
    return digits + (1 if value < 0 else 0)


def _internal_value_domain(
    value: Expr | tuple[Expr, ...], variable: Symbol | None
) -> str | None:
    if isinstance(value, tuple):
        # A solution list is governed by the original equation domain, not a
        # single expression-wide applicability mask.
        return "real"
    return infer_internal_expression_domain(value, variable)


def _single_ast_variable(
    parser: SafeSympyExpressionParser, expression: str
) -> str | None:
    try:
        names = {
            node.id
            for node in ast.walk(parser._parse_ast(expression))
            if isinstance(node, ast.Name)
            and node.id not in parser.ALLOWED_CONSTANTS
            and node.id not in parser.ALLOWED_FUNCTIONS
        }
    except Exception:
        return None
    return next(iter(names)) if len(names) == 1 else None


def _contains_indeterminate(value: Any) -> bool:
    if isinstance(value, (list, tuple)):
        return any(_contains_indeterminate(item) for item in value)
    try:
        return bool(value.has(nan, zoo))
    except AttributeError:
        return value in (nan, zoo)


def _contains_infinity(value: Any) -> bool:
    if isinstance(value, (list, tuple)):
        return any(_contains_infinity(item) for item in value)
    try:
        return bool(value.has(S.Infinity, S.NegativeInfinity))
    except AttributeError:
        return value in (S.Infinity, S.NegativeInfinity)


def _interval_crosses_zero(lower: Expr, upper: Expr) -> bool:
    """有限实端点区间触及/跨越零时拒绝已知的 x=0 奇点。"""
    if lower.is_real is not True or upper.is_real is not True:
        return False
    lower_zero = lower.is_zero is True
    upper_zero = upper.is_zero is True
    return (
        lower_zero
        or upper_zero
        or (lower.is_negative is True and upper.is_positive is True)
        or (upper.is_negative is True and lower.is_positive is True)
    )
