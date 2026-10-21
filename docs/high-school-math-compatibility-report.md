# 高中常见数学表达式兼容性检查

日期：2026-10-20。原始基线保留；下方追加本卡实施与离线验证结果。

后续计划补充（同日）：HS-MATH-2/4/5/6 已纳入[扩充后的执行卡](math-tool-input-contract-repair-card.md)。第 1–5 节保留原始修补前数字与日志；末尾增量不覆盖基线。

## 1. 结论

不只有 `e^x` 写法问题。发现了 **6 个可复现的核查/计算缺口**，其中有些由工具自己生成的结果触发，不能只靠模型 Prompt 解决。

新增矩阵位于 [test_high_school_math_compatibility.py](../starway-agent/tests/test_high_school_math_compatibility.py)，共 **163 项**：

- 57 组合法任务，各检查执行输出与真实验证器核对，共 114 项。
- 38 项不支持写法/安全边界的明确拒绝。
- 5 项普通符号不被当成常数/乘法别名的观察。
- 6 项额外对照：真实错误导数、小数恒等式、除零、非零实数上的对数原函数参照、周期解、恒等方程。

实际关闭 xfail 标记运行：**157 passed / 6 failed，退出码 1**。这 6 项不是通过，也不是 Skip。

正式保存的测试对已知缺口使用 `xfail(strict=True, raises=指定异常)`，避免把一个探查用例集变成无条件阻断全工程的红灯；修复后 XPASS 会失败，必须撤掉对应标记。配合既有两份数学测试定向回归：**185 passed / 6 xfailed，退出码 0**。退出码 0 不表示数学缺口已经修好。

## 2. 六项可复现缺口

| 编号 | 输入/操作 | 实际观察 | 影响 |
| --- | --- | --- | --- |
| HS-MATH-1 | 化简 `a*exp((n-1)*log(2))` | 工具得到 `2**(n-1)*a`，核查器读回时拒绝非整数幂 | 模型输入规范也可能核查失败；等比数列类任务会遇到 |
| HS-MATH-2 | 求导 `Abs(x)` | 工具得到 `sign(x)`，但核查器函数白名单没有 sign | 算出了结果却无法读回；这不证明绝对值在 x=0 可导 |
| HS-MATH-3 | 不定积分 `sqrt(x)` | 工具得到 `2*x**(3/2)/3`，核查器拒绝分数幂；即便声明写为 `2*x*sqrt(x)/3+C` 仍失败 | 输入与声明都合规，工具自己的输出不合规 |
| HS-MATH-4 | 不定积分 `1/x`，声明 `log(Abs(x))+C` | 工具原函数为 `log(x)`，验证器把合法实数原函数判为 matched=false | 缺少定义域/分段条件处理；独立参照验证了正负非零点，不把 x=0 纳入 |
| HS-MATH-5 | 化简 `0.1+0.2-0.3`，声明 `0` | 得到 `5.55111512312578e-17`，核查 matched=false | 浮点构造误差导致十进制精确恒等式误判；不能用全局放宽误差草率修复 |
| HS-MATH-6 | 化简 `1/0` | `success=True, exact_result='zoo'` | 未定义/非有限结果没有被区别为普通有限计算之外的状态 |

这些是本地执行器/验证器证据，不声称已重现线上整个 Agent 的最终失败，也不推断历史每次工具失败都由同一原因造成。

## 3. 输入说明与能力边界

以下并非都要放开，更不应为了测试变绿移除安全规则：

| 自然写法/能力 | 当前行为与正确理解 |
| --- | --- |
| `e^x`、`E**x`、`2**x`、`x**(1/2)` | 当前拒绝非整数幂；指数可用 `exp(x)`，平方根可用 `sqrt(x)`。固定正底数指数可表达为 `exp(x*log(2))`，但化简后仍可能遇到 HS-MATH-1 |
| `ln(x)`、`lg(x)`、`log(x,2)` | 当前拒绝；使用 `log(x)`、`log(x)/log(10)`、`log(x)/log(2)` |
| `abs(x)`、`arcsin(x)` | 当前拒绝；对应白名单是 `Abs(x)`、`asin(x)` |
| `2x`、LaTeX、Unicode 乘除/根号、表达式字段里的 `=`、不等式 | 不是当前工具输入语言；方程左右侧用结构化字段分别提交 |
| `sin(30°)`、向量、排列组合函数、分段函数 | 当前语言未覆盖这些写法/任务；三角函数参数使用弧度，不把 `sin(30)` 当 sin30° |
| `e`、`xy`、`PI`、`I` | 当前被当普通实符号；不是自然常数、x*y、圆周率或虚数单位。没有报错不代表模型表达了原意 |
| `solve(sin(x)=0)` | 当前输出 `[0, pi]`，但 2*pi 等也是解；有限列表不能当作完整周期解集 |
| `solve(x=x)` 与 `solve(x**2+1=0)` | 当前都返回 `[]`；不能一概把空列表翻译成“无解” |
| 约分、对数、绝对值、根式、参数表达式 | 局部计算/代数一致性不等于定义域、不等式、参数条件和整题证明已经成立 |

已验证正常对照包括：分式、整数幂、根式常数、三角恒等式/特殊角、换底对数、含参数求导、本题 `exp(x)` 规范求导、若干定积分/极限/实根方程以及故意给错导数的拒绝。

积分、极限和反三角函数是对工具已有能力的补充测试，不表示这些全部属于当前高中必修课程。此矩阵不是穷举所有高中表达式。

## 4. 接线位置与后续修补边界

- [安全数学执行器](../starway-agent/agent/tools/safe_sympy.py)：函数白名单、整数幂限制、Float 构造、solve 结果及成功返回。
- [核查器](../starway-agent/agent/verifiers/sympy_step_verifier.py)：计算输出重新经过输入解析器；普通表达式和不定积分的等价比较。
- [契约与四项修补卡](math-tool-input-contract-repair-card.md)：补共享说明、实际出站、失败反馈与 HS-MATH-2/4/5/6；未实施前不能宣称已修。

HS-MATH-1/2/3 是“工具输出语言与输入语言不闭合”；4/5/6 涉及定义域、数值精度和异常数值结果。按扩充卡的授权范围实施，继续保持受限解析与执行预算；不全局字符串替换、不跳过核查或将失败当一致。HS-MATH-1/3 的专门修补仍未授权。

## 5. 复跑方法与证据

PowerShell，在 `D:/computer/project/starway-agent` 运行。只启用本测试需要的 pytest-asyncio，跳过含 Chroma/Web 初始化的全局 conftest；新矩阵与两份既有数学测试不依赖其夹具。

```powershell
$env:PYTHON_DOTENV_DISABLED = '1'
$env:PYTHONUTF8 = '1'
$env:PYTHONIOENCODING = 'utf-8'
$env:PYTEST_DISABLE_PLUGIN_AUTOLOAD = '1'
$env:DATABASE_URL = 'sqlite+aiosqlite:///:memory:'
$env:REDIS_URL = 'redis://127.0.0.1:1/15'
$env:API_KEY = 'offline-placeholder'
$taskPython = 'D:/computer/project/starway-agent/.venv/Scripts/python.exe'

# 查看真实红灯：预期 157 passed、6 failed，退出 1。
& $taskPython -m pytest tests/test_high_school_math_compatibility.py `
  --runxfail --noconftest -p pytest_asyncio.plugin -p no:cacheprovider -q -ra
"EXIT=$LASTEXITCODE"

# 保存已知缺口标记后的定向回归：预期 185 passed、6 xfailed，退出 0。
& $taskPython -m pytest tests/test_high_school_math_compatibility.py `
  tests/test_safe_sympy.py tests/test_sympy_verifier.py `
  --noconftest -p pytest_asyncio.plugin -p no:cacheprovider -q -ra
"EXIT=$LASTEXITCODE"
```

私有日志：`D:/computer/project/.claude/high-school-math-20261020/`。

- `unmasked-defects.log`：最终矩阵移除 xfail 遮罩后的六项失败与原始结果。
- `focused-final.log`：最终字节与既有数学测试的定向回归。
- `baseline-local.log`：初次 10 failed；其中 6 条是测试的输出格式预期不正确（浮点显示精度、等价化简/求导表示等），已纠正，不能列为产品缺陷。另 4 条为本报告 HS-MATH-1～4。

沙箱内测试启动/异步执行停滞，已停止，未计结果；正式证据来自获准的本机离线环境。没有全仓测试、外部服务连接、模型请求、生产文件修改或部署。

## 7. 数学工具输入契约修补增量（2026-10-20）

本节只记录修补后的状态；第 1–6 节的修补前基线、失败数量及日志归属保持原样。

- 新增共享纯标准库数学契约 `agent/calculation_contract.py`，由 solver、checker、simple_generator 三个真实模型请求的 JSON 要求共同注入；三种角色现有权限边界不变。Prompt 版本随正文提升，范围结果字段同步严格键集。
- 输入继续使用受限 AST；工具语法明确为 `*`、`**`、`exp(x)`、`E`、`log(x)`、`sqrt(x)`。不自动改写模型参数，不扩大任意函数、任意分数幂或符号幂。小数按原始数字词元构造 Rational；上限为每个十进制数字词元 64 位、科学计数指数绝对值 100，且在指数整数构造前检查长度。`2.0` 因精确构造成为整数 2，因此 `x**2.0` 进入既有整数幂限制；真正非整数幂仍拒绝。
- 请求范围只允许 `real`、`positive`、`negative`、`nonzero`；程序实际适用范围另用封闭的 `CalculationScope` 表示，可包括 `nonnegative`/`nonpositive`。结果分别携带请求范围、适用范围和已验证覆盖范围。无法可靠证明域、零点或多变量域条件时返回 `succeeded=false, matched=null`；已证明不一致仍是 `succeeded=true, matched=false`。
- `Abs(x)` 的 `sign(x)` 仅在非零范围核验，全实轴返回未完成；`Abs(x**2)` 保留零点可导正向对照。`1/x` 的 `log(Abs(x))+C` 按正/负分量核验；负半轴与非零全域不会把只适用于正半轴的 `log(x)` 冒充为覆盖事实。除零与零的负幂在构造时拒绝，运算后再检查 `nan`/`zoo`；合法无穷极限仍可成功，跨零发散定积分不作为有限值成功。
- 高中兼容矩阵现为 162 项：57 组合法计算/核查对、37 项拒绝写法与安全边界、5 项符号名对照、6 项补充对照。相较原 163 项，唯一计数变化是 `x**2.0` 不再作为拒绝项；`x**0.5`、符号指数及其他危险输入仍有拒绝断言。矩阵最终为 **161 passed / 1 xfailed**；唯一 xfail 是未纳入本卡的 HS-MATH-1（工具输出符号幂后不能由受限核查器读回）。HS-MATH-3 的平方根积分核查已由本次验证路径实际修复，XPASS 后移除了旧标记。对含未知约分点的有理式和多变量参数分母，计算可成功但核查按契约返回未完成，未伪称定义域覆盖。
- 实际出站与消费证据：真实 solver、checker、simple_generator 假 SDK 请求均断言包含同一契约；`CalculationBatchAdapter` 使用真实 `SympyCalculationStepVerifier`；checker 的真实请求断言同时携带要求范围、结果适用范围和实际覆盖范围。未执行真实或付费模型请求。

最终定向命令（`starway-agent`，项目现有 `.venv`，离线假 SDK）：

```powershell
python -m compileall -q agent tests/test_calculation_contract.py tests/test_high_school_math_compatibility.py tests/test_dual_path_agent_loop.py tests/test_dual_path_checker.py tests/test_dual_path_simple_workflow.py tests/test_dual_path_tool_adapters.py
python -m pytest tests/test_calculation_contract.py tests/test_sympy_verifier.py tests/test_high_school_math_compatibility.py tests/test_safe_sympy.py tests/test_execute_calculation.py tests/test_dual_path_agent_loop_prompt.py tests/test_dual_path_checker_prompt.py tests/test_dual_path_simple_workflow_prompt.py tests/test_dual_path_tool_adapters.py tests/test_dual_path_checker.py tests/test_dual_path_tool_types.py tests/test_dual_path_types.py tests/test_dual_path_simple_workflow.py tests/test_dual_path_agent_loop.py -q --disable-warnings
```

最终退出码 0：**780 passed / 1 xfailed / 0 failed**，21.89 秒；compileall 退出码 0。Windows asyncio 定向测试在获准的本地测试进程中运行；未安装依赖、连接外部服务或调用模型。三项反证均真实转红并恢复：①临时移除 solver 实际出站的共享契约，solver 目标断言失败、simple_generator 对照通过；②临时将数字构造恢复为 SymPy Float，小数恒等式和五个精确词元断言共 6 项失败；③临时让范围覆盖判断恒为真，Abs 零点和 `x/x` 原定义域两项断言失败。三处恢复后文件哈希回到各自变异前记录值；之后仅对数字指数文本增加了同一拒绝边界的前置位数检查，并在上述最终命令中复验。

最终字节 SHA-256（反证恢复后的关键文件）：

| 文件 | SHA-256 |
| --- | --- |
| `agent/dual_path/agent_loop_prompt.py` | `FB3C5077DF4045C170E52E696AFD749FEC8C00CF8EC43A247B7FA558CB1461CF` |
| `agent/tools/safe_sympy.py` | `42563125FBEF025CAC8FB14DA083FD36B86252F6B3235606EB37C7A884E6B94A` |
| `agent/tools/calculation_domain.py` | `8A71DAD61D09237CAF184F9AF5CBF296CB8F64FC936A712638E5A6244EAE5FAC` |
| `agent/verifiers/sympy_step_verifier.py` | `DE1165427B1457F21DF390F40ABAEB328BB9D873424BE7C428018EE794FBD9A8` |

源码与测试保持未暂存、未提交；本轮只修改本卡白名单涉及的 Agent 数学契约/测试及本报告与文档导航。

本卡未运行 Python 全仓、Go、race、真实依赖或模型测试；未修改公开协议、路由、预算/工具选择、Go、前端或迁移。符号幂闭合、周期解完整性、恒等方程/无解区分、输出截断及整题数学证明仍不在本卡结论内。原始第 1–6 节证据和历史日志未删除或移动。

## 8. 复核二同族缺口直接修补（2026-10-20）

本节是最新字节的实施记录，前面的 780 条与哈希仍保留为当时证据，不替换为新结果。

本轮修改：

- `agent/tools/calculation_domain.py`：可导性判断使用安全构造的实际数学树识别 Abs，不再只匹配原 AST 的函数名。`sqrt(x**2)` 与等价写法的零点不会被误标为可导；原 AST 推导的定义域仍保留，`Abs(x**2)` 等原有平滑正例不被误伤，未知复合情形继续保守收口。
- `agent/verifiers/sympy_step_verifier.py`：仅程序复算的全局根列表可按请求范围过滤，外部声明中的域外/非实根不能静默丢弃后判一致；未知参数根继续未完成。补齐自然范围 nonnegative/nonpositive 的零点解处理。两个方程的等价变形仍对双方真实计算出的解集按范围比较，不将它们误当外部根列表；实际改变全实数解集的变形仍被拒绝。
- `tests/test_calculation_contract.py`：新增 18 条正反回归，覆盖根式别名、原约分条件、错误根不丢项、正确空集/正负根/零点解、未知参数及方程变形双向对照。
- `tests/test_high_school_math_compatibility.py`：tangent 求导的执行输出断言保留；核对改为明确期待未完成，因为当前有限范围契约不能表达 tan 的全部极点。不是恢复全实轴误放行，也没有新增 Skip/xfail。矩阵计数仍为 162 项。

最终字节验证：

- 受影响的数学、参数、适配器、solver/checker/simple 链路 14 份正式测试，加原 14 条和复核二 6 条独立探针，合计 **830 passed / 1 xfailed / 0 failed / 0 skipped，EXIT=0**，21.86 秒。独立文件未修改；实际 executor→AgentLoop→假 SDK 的纯计算条件出站测试也包含在内。
- 唯一 xfail 仍为 HS-MATH-1 符号幂输出；本轮没有放开外部符号幂、调用模型或修改相关预算/重试策略。
- 本轮四个代码/测试文件 `py_compile` 退出码 0；差异空白检查及新增/未跟踪文件的行尾空白检查通过，两仓索引为空。
- 最终日志：`D:/computer/project/.claude/math-contract-review-20261020/repair-final-v2.log`。合成配置、禁用 dotenv/外部测试插件，使用项目现有 Python 和工作区临时目录；没有安装依赖或连接真实业务服务。
- 过程中补充了方程变形的来源区分对照，首次为 1 failed / 2 passed，之后修正并纳入最终回归。日志 `equation-origin-before.log` 保留；早一版 827 passed 的 `repair-final.log` 也保留，不冒充最新字节证据。

本轮仅在既有改动上修补上述两个生产文件与两个测试文件，并追加本文。其余源码/配置没有修改；旧审查报告、失败日志及历史运行日志不删除或移动。未运行全仓、Go、race、真实模型/付费调用；未暂存、未提交、未部署。

## 9. 符号幂内部结果闭合（2026-10-20）

按[符号幂输出闭合修补执行卡](symbolic-power-internal-result-repair-card.md)实施方案二：内部核查传递同一次受限执行产生的 SymPy 对象，公开结果仍只包含原有可序列化字段。

- `agent/tools/safe_sympy.py` 新增请求内冻结容器 `InternalCalculationResult`，保存 `CalculationResult` 投影、该请求的安全解析器/实符号上下文、内部标量或不可变解元组、从原始外部输入先行推导的定义域及内部结果适用域。`execute_calculation_task()` 仍是原有公开入口并只执行一次；验证器使用内部入口，不重新运算。内部对象不进入 DTO、证据、JSON、日志或缓存。
- `agent/tools/calculation_domain.py` 对内部树作保守范围推导：支持正数底数的实符号幂、受限的变量分数幂、分母零点、根式/对数与绝对值可导范围；未知底数、无法表达的复合范围、`tan/asin/acos` 仍返回未知。原输入的 AST 限制先转换成独立来源范围，与内部树范围相交；`x/x` 的零点限制不会被化简结果 `1` 抹掉。
- `agent/verifiers/sympy_step_verifier.py` 的标量、求导、积分、解列表及方程变形比较均使用实际内部对象。外部声称仍通过严格 AST；普通任务只执行一次，方程变形仍且仅仍分别求解前后方程两次。未使用展示字符串回读的兼容分支。
- 新增 `tests/test_symbolic_math_results.py`；扩充高中矩阵并撤除 HS-MATH-1 的 xfail；在真实 `CalculationBatchAdapter` 和 AgentLoop 假 SDK 下一轮请求中验证同一公开投影可消费。外部 `E**x`、`2**x`、`x**0.5` 等限制未放宽。
- 内部结果界限：最多 500 个树节点、深度 100、每任务最多 100 个解；数字树与公开投影估算上限为 8192 字符，公开 exact/LaTeX 各自也限制为 8192 字符。超限走既有受控失败，不以结果来源可信为由放宽资源限制。

最终固定字节离线验证：卡片 §5 列出的 15 个 Python 测试文件，使用项目 `.venv`、禁用 dotenv/插件自动加载、SQLite 内存占位、不可连接的 Redis 占位、假 SDK 与本地 SymPy；命令退出码 **0**，结果 **830 passed / 0 failed / 0 skipped / 0 xfailed**（21.42 秒）。其中高中矩阵的 **162 项全部通过，0 xfailed**。相关 Python 文件 `py_compile` 退出码 0；根仓库及子模块 `git diff --check` 通过。没有连接数据库、Redis、对象存储或模型端点；未运行全仓、Go、race。

两项强制反证均在最终代码逻辑上执行，变异后恢复文件 SHA-256 与变异前一致：

1. 将验证器临时改回 `parser.parse(computed_expression)`：HS-MATH-1 用例因严格整数幂解析而失败（`UnsafeMathExpressionError`），1 failed；普通多项式对照通过，1 passed。还原后关键用例在最终组合中通过。
2. 将 `domain_covers` 临时改为恒真：`x/x` 请求全实数范围的用例错误放行而失败，1 failed；合法多项式对照通过，1 passed。还原后关键用例在最终组合中通过。

反证还原后的关键文件 SHA-256：

| 文件 | SHA-256 |
| --- | --- |
| `starway-agent/agent/tools/safe_sympy.py` | `7494A648BB52AFFE952EDFFB2B7F65C120C098B98D8CDD12824330A51E751959` |
| `starway-agent/agent/tools/calculation_domain.py` | `A46119083160F6480440FDEEEB583753BC8F649C26F5A2A6B1B0F661C189786F` |
| `starway-agent/agent/verifiers/sympy_step_verifier.py` | `DE7F336A3C860791984A46AC96D9C0DFACA080F1A8CDE79228067F83DFF04E9F` |

本轮另改 `tests/test_symbolic_math_results.py`、`tests/test_high_school_math_compatibility.py`、`tests/test_dual_path_tool_adapters.py`、`tests/test_dual_path_agent_loop.py`，以及根 `docs/README.md` 和本卡状态。工作区其他既有改动均保留。未暂存、未提交、未更新 gitlink、未部署。仍不在结论范围内：任意外部符号幂、周期方程完整解、恒等方程/无解歧义、通用多元/复数分支定义域及整题证明正确性。

## 10. 内部主值幂定义域同族收口（2026-10-20）

本节为复核二之后的直接修补记录；原报告和反例日志保留，不覆盖为新结果。

- 仅修改生产文件 `agent/tools/calculation_domain.py`：所有非整数有理幂按实际 SymPy 主值语义处理，不因分母为奇数就允许负底数。`x**(1/3)` 的可表达实值范围为 nonnegative，`x**(-1/3)` 为 positive；负号底数对应非正/负半轴。未知的复合/多元条件保守返回未知，不暗中改写为 real_root。
- 无自由变量的快速路径要求已证明为扩展实值；单变量与多变量树中的非实常量也不能绕过检查。保留正底数、已证明非负底数的正有理幂、合法整数幂以及已有无穷极限通道。这里的扩展实值仅用于既有极限结果适用域，不改变普通运算的非有限结果拒绝。
- `tests/test_symbolic_math_results.py` 新增 29 条正式正反用例，覆盖符号/常量/多变量主值幂、三分之二/五分之一幂、非实常量子树及正负范围内合法 exp 输入的实际求导/积分核查；正确声明通过、乘错系数的声明拒绝。正式文件由 19 项增为 48 项。外部语法、安全限制、预算和公开投影未改变；`safe_sympy.py` 与验证器本轮字节未动。

最终字节一次组合：原 15 份正式测试（861 项）加两份原审查探针（12+7 项），合计 **880 passed / 0 failed / 0 skipped / 0 xfailed，EXIT=0**，21.70 秒。正式与探针分账，不将 880 称为正式全量；高中矩阵原 162 项包含其中并全部通过。原探针文件没有修改。新文件与原探针的先行同步组合为 67 passed；随后只调整测试常量的导入方式，该最终字节已包含在上述组合中。

本地离线环境沿用禁用 dotenv/插件自动加载、合成配置和假 SDK；已知沙箱异步限制未反复重试，最终组合在获准本机离线环境完成。两份改动 Python 文件 `py_compile` 退出 0，作用域内差异/行尾空白检查通过，两仓索引为空。

最终关键哈希：`calculation_domain.py` 为 `23AEAC7A621822498D5D9A521938FCA9995BFE6708E4E3BA9C694AB295E0C877`；`test_symbolic_math_results.py` 为 `EE84EC0EBC899796EAE46F4BD3A740AD85FB166BAE9B3BF78E10F8DC3C734840`。证据：`.claude/symbolic-result-review-20261020/principal-power-final.log` 与 `principal-power-fix.md`。本轮未重新执行生产文件变异；旧失败探针到未修改探针的最终通过构成前后行为证据，不冒称新增反证全过程。

未运行全仓、Go、race、浏览器或真实业务服务/模型；未暂存、未提交、未更新 gitlink、未部署。历史日志及工作区其他改动保持原样；上述既有能力限制仍然适用，不将局部核查改进声称为整题数学完备性。
