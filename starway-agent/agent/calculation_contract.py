"""共享的受限数学工具契约（仅固定文案与纯标准库常量）。"""

MATH_TOOL_CONTRACT_VERSION = "math-tool-contract.2"

# These are internal fixed classifications, not exception text or model input.
CALCULATION_FAILURE_MESSAGES: dict[str, str] = {
    "input_rejected": "表达式或声明不符合受限输入契约；按工具语法重新表达，不篡改数学结论。",
    "execution_failed": "安全计算未完成；不要把未完成当作声明错误或计算成功。",
    "scope_unproven": "未能证明请求范围的完整覆盖；保留原范围，不为通过校验而擅自缩小范围。",
    "variable_ambiguous": "无法唯一确定核查变量；仅在题意明确时填写 variable，不虚构变量或条件。",
    "verification_incomplete": "未能完成声明核查；不能据此判定声明错误。",
}


def calculation_failure_code(value: object) -> str:
    """Reject arbitrary supplied codes without reflecting them into feedback."""
    if type(value) is str and value in CALCULATION_FAILURE_MESSAGES:
        return value
    return "verification_incomplete"

MATH_TOOL_CONTRACT = """【受限数学工具 calculate】
用途：把一个可机械检查的局部运算交给程序；参数是 operation、expression 及所需变量/边界，不是整道自然语言题。
操作：simplify；differentiate（需 variable）；integrate（需 variable）；definite_integral（需 variable、lower_bound、upper_bound）；limit（需 variable、limit_point）；solve（需 variable，right_expression 默认为 0）。含 a、b 等参数可符号计算。
规范语法：乘法写 *，幂写 **，指数写 exp(x)，自然常数写 E，对数写 log(x)，平方根写 sqrt(x)。数学字段不用 LaTeX、Markdown、自然语言或省略乘号。E**x 仍因非整数幂限制而不支持；小写 e 是普通符号。候选正文仍可使用正常数学排版。
支持函数以程序白名单为准：sin、cos、tan、asin、acos、atan、exp、log、sqrt、Abs、sign；常量 pi、E、oo。不得调用其他函数、属性、下标、导入或代码。
范围仅接受 real、positive、negative、nonzero 四种一元实数声明。声明是本项核对要求，不是已证明的题设。程序会区分要求范围、表达式适用范围和实际验证覆盖；范围不能完整证明时返回未完成，不擅自缩小范围。
计算示例：{"tasks":[{"operation":"differentiate","expression":"(x-1)*exp(x)-a*x**2+b","variable":"x"}]}
核对示例：同一任务可附 claimed_expression="x*exp(x)-2*a*x"；不一致会如实报告。
求导与点值是两件事：differentiate("x**2", variable="x") 的声明应为 "2*x"，不是 x=2 时的点值 "4"；本工具没有隐式代入参数，点值另以 simplify("2*2") 核对。纯数值 simplify 不需要虚构 variable，合法的 requested_domain 也不会使常数变成含变量表达式。
solve 的 claimed_expression 必须是解的表达式列表字符串，例如 expression="3*x+2"、right_expression="8"、variable="x" 时写 claimed_expression="[2]"；不写 "x=2"、"x∈{2}" 或 LaTeX 解集。无解写 "[]"，多解如 "[-1,1]"。表达式不受支持时报告未能验证，不修改为正确声明冒充已核查。
用途边界：单次求导、化简或等式一致只证明该局部表达式事实，不证明整题的单调性、参数范围、零点唯一性或建模正确。不要虚构计算声明；工具失败表示未能验证，不等同于已证明错误。"""
