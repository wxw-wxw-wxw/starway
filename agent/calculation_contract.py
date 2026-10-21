"""共享的受限数学工具契约（仅固定文案与纯标准库常量）。"""

MATH_TOOL_CONTRACT_VERSION = "math-tool-contract.1"

MATH_TOOL_CONTRACT = """【受限数学工具 calculate】
用途：把一个可机械检查的局部运算交给程序；参数是 operation、expression 及所需变量/边界，不是整道自然语言题。
操作：simplify；differentiate（需 variable）；integrate（需 variable）；definite_integral（需 variable、lower_bound、upper_bound）；limit（需 variable、limit_point）；solve（需 variable，right_expression 默认为 0）。含 a、b 等参数可符号计算。
规范语法：乘法写 *，幂写 **，指数写 exp(x)，自然常数写 E，对数写 log(x)，平方根写 sqrt(x)。数学字段不用 LaTeX、Markdown、自然语言或省略乘号。E**x 仍因非整数幂限制而不支持；小写 e 是普通符号。候选正文仍可使用正常数学排版。
支持函数以程序白名单为准：sin、cos、tan、asin、acos、atan、exp、log、sqrt、Abs、sign；常量 pi、E、oo。不得调用其他函数、属性、下标、导入或代码。
范围仅接受 real、positive、negative、nonzero 四种一元实数声明。声明是本项核对要求，不是已证明的题设。程序会区分要求范围、表达式适用范围和实际验证覆盖；范围不能完整证明时返回未完成，不擅自缩小范围。
计算示例：{"tasks":[{"operation":"differentiate","expression":"(x-1)*exp(x)-a*x**2+b","variable":"x"}]}
核对示例：同一任务可附 claimed_expression="x*exp(x)-2*a*x"；不一致会如实报告。
用途边界：单次求导、化简或等式一致只证明该局部表达式事实，不证明整题的单调性、参数范围、零点唯一性或建模正确。不要虚构计算声明；工具失败表示未能验证，不等同于已证明错误。"""
