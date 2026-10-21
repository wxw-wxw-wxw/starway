# Agent 双路径重构执行卡片 02：任务 1——领域类型与决策契约

> 状态：待执行，2026-10-06。任务 0 第二闸门通过；工程实现仍为 **0/18**。
>
> 本卡只授权任务 1。第一闸门批准后才能实现；第二闸门批准后才能提交。完成本任务只表示内部类型可测试，不表示分类器、Agent 或新协议已经接入。

## 一、任务 0 验收与开始条件

基线必做项已通过：Python 聚焦 562 passed、真实只读 PostgreSQL 6 passed、Go 协议及主线流服务聚焦通过、Python 全量 1453 passed / 4 skipped、Go 全量 17 包 ok / 3 包无测试文件。此前两次 Python 收集失败保留为历史记录，不计为最终通过结果。

基线可选项的边界保持明确：四个 Python Redis 用例未复核；Go 图片端到端因没有 MinIO 测试配置跳过。Go 全量日志为非详细输出，**不能据此声称其他 Go 用例全部 0 Skip，或把这五项当作全仓唯一未复核项**。执行者补充报告口径即可，不为补统计机械重跑整仓。

任务 0 报告末尾提到自动更新记忆：需补充实际路径和变更用途，但不要求打印记忆内容或擅自回滚。此行为不属于约定交付；本卡禁止未经用户明确请求更新任何长期记忆或索引。

本任务继续使用已确认的工作树，不快进、不切分支、不搬文件：

| 项目 | 开始基线 |
| --- | --- |
| 根目录 | `D:\computer\project\.claude\worktrees\ai-image-task1` |
| 根分支 / HEAD | `ai-image-task1` / `6918e8355f63a5a04017367fb6d306ce5d767ce1` |
| Python 目录 | 上述目录下 `starway-agent` |
| Python 分支 / HEAD | `ai-image-task2-vision-config` / `6a8704607accdfdf218d03ff1ac0eeef9219df6c` |
| 根 gitlink | 与上述 Python HEAD 相同 |
| 主检出差异 | 主检出多一个 `.gitattributes` 提交；本轮不处理 |
| 已有未跟踪产物 | Python `logs/app_2026-10-05.log`、`logs/app_2026-10-06.log`；保留，不提交 |

核对两仓库 HEAD、gitlink、跟踪文件差异与暂存区；已有日志不构成要求用户清理的阻碍。发现新业务改动或白名单重叠时停止报告，不能 reset、clean、stash 或改名取得“干净”。

## 二、限定读取

从主检出只读获取以下文档，不复制到工作树，不重复阅读全部历史方案：

```text
D:\computer\project\starway-backend\docs\Agent双路径重构_设计冻结与面试知识.md
  重点：§4～7、§9.3、§12.1、§13、§15.1
D:\computer\project\starway-backend\docs\Agent双路径重构_完整执行方案.md
  重点：任务 1、共同规则、卡片闸门与测试纪律
```

工作树内只读以下类型与测试风格接点：

- `starway-agent/agent/schemas.py`：类型别名、`CalculationTask`、集合默认值、现有校验器。
- `starway-agent/contracts/agent_runtime.py`：`Annotated`、`Literal`、`ConfigDict`、`TypeAdapter` 的既有用法；不改公开契约。
- `starway-agent/tests/test_agent_state.py`、`tests/test_solution_schemas.py`：中文用例说明、`ValidationError` 和可变默认值测试。
- `starway-agent/tests/conftest.py`：只回查任务 0 已核实的测试隔离，不重审整文件。

不重读工作流、模型工厂、数据库仓储和 Go 业务；必要签名不足时只说明并定位一处直接依赖。不要启动子代理，不生成全仓扫描或大规模反证脚本。

## 三、精确文件白名单

只允许新增以下三个 Python 文件：

| 子模块相对路径 | 用途 |
| --- | --- |
| `agent/dual_path/__init__.py` | 明确导出本轮公共内部类型；无执行器、客户端或启动副作用 |
| `agent/dual_path/types.py` | 类型别名、最小数据模型、单行动联合类型与校验 |
| `tests/test_dual_path_types.py` | 类型及无效组合的聚焦测试 |

不得修改 `agent/__init__.py`、旧 `schemas.py`、工作流、Runtime、配置、公共协议、Go、迁移、依赖、环境或已有测试。不得新增 README、示例脚本、测试工厂模块、仓库内报告。

获批提交时，根仓库额外只允许更新 `starway-agent` gitlink。当前卡片文档保存在主检出，**不纳入执行者本次业务提交**。

## 四、本轮要做什么

建立只依赖标准库、已安装 Pydantic 和必要既有纯类型的内部领域模块。保持中文文档字符串、清楚的类型注解和现有 Pydantic 校验风格，不引入新框架。

以下是本卡的最小接口方案；第一闸门列实际类名、字段、限制与 JSON 示例，经确认后冻结。不得据此提前实现后续任务。

### 4.1 独立维度的类型别名

| 建议名称 | 建议值 | 含义 |
| --- | --- | --- |
| `AnswerMode` | `auto` / `concise` / `deep` | 用户回答模式，不等于执行路径 |
| `ExecutionPath` | `simple_workflow` / `agent` | 新主线双路径，不包含业务 `main/side` 模式 |
| `ToolName` | `calculate` / `memory_search` / `memory_detail` / `observe_image` / `course_search` / `load_skill` | 内部受控能力编号，进入枚举不代表工具已可用 |
| `VerificationStrength` | `not_checked` / `structure` / `deterministic` / `semantic` | 区分检查强度，不称任何一档为严格正确性证明 |
| `ProgressRole` | `classifier` / `simple_generator` / `solver` / `checker` / `system` | 程序编排使用的角色标签，不由模型选择身份 |
| `ProgressStage` | `classifying` / `retrieving` / `observing_image` / `calculating` / `generating_candidate` / `checking` / `revising` | 可重复的高层阶段，没有虚假完成百分比 |

优先用 `Literal` 与既有风格一致。以上名称是内部类型细化，不修改 API 字段或协议号。`legacy` 执行器选择、分类风险码、完整工具结果与预算对象分别留给相关后续任务。

### 4.2 候选与补问

| 模型 | 最小内容与不变量 |
| --- | --- |
| `CalculationCheck` | 既有数学任务形状 + 非空 `claimed_expression`；不执行计算，不另造数学表达式解析器 |
| `AnswerCandidate` | 非空 `content`、`calculation_checks`、`evidence_ids`；没有 `approved`、`verified` 或自动核查通过字段 |
| `ClarificationRequest` | 非空 `question`、明确的 `missing_information`；不能带候选正文或核查成功标记 |

候选是**未发布、未获准通过的内容**，不能将构造成功视为核查通过。通用补问也不是已经解答。

数学任务复用现有 `CalculationTask` 校验规则。新入口的嵌套未知字段必须拒绝，可在本文件用最小受控子类/包装校验解决；不得改旧类型的兼容行为，也不得复制整套数学模型。第一闸门说明具体做法。

通用补问只描述缺什么信息；不含用户/会话/来源运行编号、不继承图片、不恢复运行。这些可信来源与业务操作留任务 13～15，不与初读 `needs_clarification` 状态混用。

### 4.3 单轮行动

使用 `Annotated` + 判别字段 `kind` 的联合类型，或同等严格的一选一结构。优先采用既有契约中的判别联合风格：

| `kind` | 唯一载荷 | 用途 |
| --- | --- | --- |
| `call_tool` | `request: ToolCallIntent` | 最多一个工具请求 |
| `update_state` | `update: WorkingUpdate` | 必要事实、待解决问题和简短方法调整 |
| `submit_candidate` | `candidate: AnswerCandidate` | 交核查，不是发布最终答案 |
| `request_clarification` | `clarification: ClarificationRequest` | 交程序生成通用补问 |
| `submit_verification` | `verification: VerificationResult` | 核查者提交检查结果 |

- `SolverDecision` 只接受前四种；`CheckerDecision` 接受 `call_tool`、`update_state`、`submit_verification`。核查者必须能请求工具，不能被设计为只回一个布尔值。
- 简化生成可复用候选/补问两个变体；不增加复杂的简化路径循环。
- 未知 `kind`、缺载荷、双载荷、其他动作字段、批量工具数组均拒绝。禁止 `publish_answer`、`continue_thinking`、任意执行动作。
- 不给模型决策添加可信 `user_id`、`conversation_id`、`run_id`、角色或执行权限字段。

`ToolCallIntent` 本轮只包含受控 `tool_name` 与对象型 JSON `arguments`。允许必要资源编号（如 `memory_id`、`image_id`），但禁止保留的身份/权限键及任意下载地址字段；第一闸门列拒绝规则。

参数值须为有限、可编码的 JSON 数据，拒绝任意 Python 对象与 NaN/Infinity。**这不是每个工具的完整参数 schema 或授权验证**；精确参数、资源归属、重复调用与实际执行留任务 3～5，不在此文件造网关。

`WorkingUpdate` 只做最小结构：必要业务事实及其证据引用、待解决问题、简短方法调整。不新增完整计划树、轨迹、Token 裁剪器或状态合并算法；本轮拒绝全部为空的“更新”。事实字段可能包含必要公式、条件和单位，不要求自然语言摘要替代。

类型模型不接受 `thought`、`chain_of_thought`、`full_trace` 等原始内部推理字段；但**仅靠字段校验不能识别自由文本中的所有敏感内容**。不声称这一层完成了内容脱敏，实际日志/公开投影仍须受程序控制。

### 4.4 核查结果

`VerificationResult` 至少包含 `decision`、`strength`、`issues`、可选 `clarification`：

| 决定 | 组合规则 |
| --- | --- |
| `approved` | `issues` 为空、无补问、`strength != not_checked` |
| `revision_required` | 至少一个具体问题、无补问、不是 `not_checked` |
| `clarification_required` | 必须有通用补问、`issues` 为空；不得与批准/修正同时成立 |

问题项采用最小 `VerificationIssue`：受控问题类别 + 非空具体描述 + 证据引用。类别覆盖计算、公式/条件、逻辑、单位、定义域、引用与答案不切题即可，不扩展通用错误系统。

核查声明不是程序已完成核查的证明。可信编排后续还要绑定当前候选、角色和实际检查，不能由模型自报标签直接放行。核查次数、两次退回上限、输出正文闸门均留后续任务实现。

### 4.5 安全进度

`SafeProgress` 只含正整数 `sequence`、受控 `role` 和 `stage`。可通过只读属性或固定映射取得中文高层描述，例如“正在核查答案”；不接受模型填写的自由文本描述。

拒绝正文、工具参数、工具结果、签名 URL、Base64、原始推理和百分比字段。阶段允许重复；**单个类型只能校验编号为正整数，跨事件严格递增由后续编排器/协议负责**。不要在本轮实现序列计数器或发 SSE。

## 五、校验与容量口径

新模型拒绝未知字段与错误基础类型；字符串不能隐式接收数字，编号不能接收 bool/浮点数。不要通过改旧模型、删除多余字段或容错转换来“修复”非法载荷。

采用最少必要的共享常量和辅助函数，第一闸门确认以下内部上限：

| 内容 | 建议边界 |
| --- | --- |
| 候选正文 | 1～100000 字符，与当前主线答案字符上限口径一致 |
| 补问正文 | 1～2000 字符 |
| 具体问题/业务事实/方法调整单项 | 最多 1000 字符 |
| 计算检查 | 最多 16 项 |
| 每个证据引用列表 | 最多 32 项；编号 1～64 个受控 ASCII 字符；拒重复编号，保留原顺序 |
| 缺失信息/待解决问题/方法调整列表 | 各最多 8 项；单项不得全空白 |
| 工作事实/核查问题列表 | 各最多 16 项 |
| 工具参数对象 | 紧凑 UTF-8 JSON 最多 8 KiB；仅本载荷，不是工具结果上限 |
| 进度编号 | 严格整数，1～`2^63-1` |

字符限制与 UTF-8 字节限制分开测试。只用去空白判空，**不改写有效候选/补问的原字符串**，保留换行、公式和单位。数学任务沿用既有规范化行为，需在报告单独说明。

列表使用 `default_factory`，不能共享可变默认值。合法类型应能生成 JSON Schema 并通过 JSON 编码/解码往返；序列化输出只包含定义的字段。

这些上限是内部结构防膨胀边界，不是 Token 预算、正确性标准或 UI 产品轮数限制。不得硬编码本轮共享运行计数、模型名或配置开关。

## 六、第一审查闸门

未获批准前只读取证，不创建三个白名单文件。报告控制为一份紧凑接口表，必须包含：

1. 两仓库完整 HEAD、gitlink、已有日志及零跟踪文件改动。
2. 新模块与现有类型的关系、复用数学任务方案、导入的包及用途。
3. 实际名称、全部字段/类型/默认值、容量常量与一选一规则；标明与本卡草案的任何差异。
4. 解题、核查、简化生成三类合法 JSON 示例，以及双行动、核查失败却批准、补问混答案三个非法示例。
5. 下节测试矩阵和精确命令；测试环境是否复用已批准配置、是否存在缺值或潜在真实调用。
6. 白名单是否恰三文件；无模型/执行/预算/持久化接入、无新依赖。

如果认为字段不足，先说明哪个已冻结要求无法表达及最小补充，不扩成完整 Agent 框架。第一闸门结束后停下等待确认。

## 七、聚焦测试矩阵

优先参数化和短夹具，不复制大量相似测试或另造模型客户端。以下覆盖的是**新增类型行为**，不是所有后续运行行为：

| 组 | 至少覆盖 |
| --- | --- |
| 模式与路径 | 全部合法值；未知值；`main/side/legacy` 不冒充新双路径；模式与路径可独立表达 |
| 解题动作 | 四种合法变体；未知动作、缺载荷、双载荷、字段错配、批量工具拒绝 |
| 核查动作 | 独立工具请求合法；提交核查合法；提交候选不能冒充核查动作 |
| 工具意图 | 受控工具名、对象参数、纯 JSON；未知工具、身份/权限/下载字段、非 JSON 对象、非有限数和超限参数拒绝 |
| 候选与数学 | 普通概念候选合法；有类型化计算检查合法；数学必要参数/未知嵌套字段拒绝；候选没有核查成功或发布能力 |
| 通用补问 | 中文补问、明确缺失信息；空白、空缺失项、携带候选/成功标记/可信来源字段拒绝 |
| 工作更新 | 必要事实、公式/单位与证据引用；全空更新与原始推理字段拒绝；不执行状态合并 |
| 核查组合 | 三种决定全部合法；批准带问题、修正无问题、批准未检查、补问缺载荷、双决定拒绝 |
| 进度 | 固定描述、阶段可重复、合法序号；0/负数/bool/浮点/超界、任意描述/正文/百分比拒绝 |
| 边界 | 正好上限/上限+1；全空白；中文多字节；UTF-8 字节与字符不混用；有效原文/顺序不变 |
| 默认值与往返 | 不同实例集合独立；解题/核查 JSON 往返、JSON Schema 判别字段完整；未知字段不是静默丢弃 |
| 模块边界 | 只有纯类型依赖，无工作流/客户端/DB/文件读写/日志调用；导出明确，不改旧公共契约 |

不要求逐条制作生产突变反证；本轮类型校验直接用非法实例/载荷转红即可。若测试失败，修实现或补必要用例，不能放宽规则迎合错误数据。

## 八、实现顺序

1. 首先新增聚焦测试的最小正常/非法载荷用例；保留首次因缺模块失败或校验未实现的红灯证据。
2. 实现类型别名、最小模型与包导出，逐组通过校验矩阵。不预埋未使用执行函数。
3. 补齐边界、核查组合、工具 JSON、集合隔离和序列化用例。
4. 检查旧类型/公共协议零变化，以及新模块没有外部调用。
5. 代码冻结后运行聚焦、指定旧类型回归、Python 全量；每条实际命令报告退出码与摘要。
6. 检查最终 diff、白名单、导入用途和原有日志归属，精确暂存三文件，停在第二闸门。

中途问题只定位新增类型和直接类型依赖。基线环境重新故障时先停下，不顺手修 conftest、旧模型客户端或 Go。

## 九、测试环境与命令

Python 使用已有主检出虚拟环境，但 cwd 与测试源码必须是执行工作树的子模块。禁止复制/安装虚拟环境、载入整份开发 `.env`、使用真实模型密钥。

聚焦类型测试不需要 PG/Redis/MinIO。Python 全量复用任务 0 已批准的隔离配置；若新进程没有 Runtime 只读 PG 配置，不猜值、不连开发库。相关默认可选集成 Skip 如实列出；本轮纯类型任务没有新增必须专门补跑的真实依赖。

仅在当前进程使用以下旧应用导入占位配置，防止再次发生收集缺值；它们不是允许请求真实模型服务：

```powershell
$env:PYTHONDONTWRITEBYTECODE = "1"
$env:DATABASE_URL = "sqlite+aiosqlite:///:memory:"
$env:REDIS_URL = "redis://localhost:6379/15"
$env:AGENT_RUNTIME_REDIS_URL = "redis://localhost:6379/15"
$env:API_KEY = "sk-starway-dual-path-test-not-a-real-key"
$env:DASHSCOPE_API_KEY = "sk-starway-dual-path-test-not-a-real-key"
$env:JWT_SECRET_KEY = "starway-dual-path-test-only-not-for-production-20261006"
```

已有 Runtime PG 变量若复用，必须仍指已验证的只读 `starway_test`，不得被旧应用 `DATABASE_URL` 覆盖。Redis 只操作本轮精确归属键、不清库；已有固定键冲突或实际模型请求风险出现则停止。MinIO 不自动派生。

```powershell
Set-Location -LiteralPath "D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent"
$task1Python = "D:\computer\project\starway-agent\.venv\Scripts\python.exe"

& $task1Python -m pytest -p no:cacheprovider --collect-only -q tests/test_dual_path_types.py
if ($LASTEXITCODE -ne 0) { throw "新增类型测试收集失败" }

& $task1Python -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_types.py
if ($LASTEXITCODE -ne 0) { throw "新增领域类型测试失败" }

& $task1Python -m pytest -p no:cacheprovider -q -rs tests/test_agent_state.py tests/test_solution_schemas.py tests/test_agent_runtime_contract.py
if ($LASTEXITCODE -ne 0) { throw "既有类型或公共契约回归失败" }

& $task1Python -m pytest -p no:cacheprovider -q -rs
if ($LASTEXITCODE -ne 0) { throw "Python 全量回归失败" }
```

新增文件收集与运行必须非零命中、0 Skip；旧类型回归必须通过。全量 Skip 逐用例列原因，不把任务 0 的结果或包数冒充本轮结果。

这是 Python 内部类型任务，Go 没有源码改动；**不要求 Go 全量、竞态、跨语言握手或付费模型**。根 gitlink 更新不能算成 Go 功能修改，也不能宣传新路径已上线。

## 十、最终字节与第二审查闸门

只对三个新增文件检查格式/空白，沿用仓库已有工具，不安装 formatter、不整仓改格式。运行后的日志/缓存与任务 0 产物区分，只按精确归属处理新产物；旧日志继续保留。

按以下顺序显式暂存子模块三文件：

```powershell
Set-Location -LiteralPath "D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent"
git add -- agent/dual_path/__init__.py agent/dual_path/types.py tests/test_dual_path_types.py
if ($LASTEXITCODE -ne 0) { throw "精确暂存失败" }
git diff --cached --name-only
git diff --cached --stat
git diff --cached --check
if ($LASTEXITCODE -ne 0) { throw "暂存空白检查失败" }
git diff --name-only
git -c core.quotePath=false status --short --untracked-files=all
```

暂存区必须恰三文件；未暂存跟踪改动为零。根仓库仍不暂存 gitlink。已经验证的文件字节若改变，重跑受影响聚焦和 Python 全量，不用“只改了一行”免除。

第二闸门报告直接写在回答中：

1. 两仓库 HEAD、三文件与规模、导包用途、范围偏差。
2. 最终字段/联合类型/限制，及一轮行动和核查结果组合的实际规则。
3. 每条命令、退出码、实际用例数、失败与 Skip；首次红灯证据及修复说明。
4. 重点 review：候选不等于批准、补问不等于答案、核查可独立调用工具、身份不来自模型、纯类型不冒充授权/Token 治理。
5. 旧协议仍 1.4、旧主线/旁路/复习/图片行为未改；没有任何执行器接线。
6. 全量实际结果、白名单暂存摘要、既有与新增产物归属；无付费调用、无环境/依赖/数据库变更。
7. 进度仍 **0/18**，任务 1 已实现待验收，提交号留空。

停止等待批准，不自动提交、不进入任务 2、不自动更新记忆。

## 十一、获批后的两仓库提交

只有第二闸门明确批准后执行。若 Git 权限或执行器守卫拒绝，报告后停下，不绕过、不搬文件：

1. 核对子模块暂存仍恰三文件且为已验证字节，提交建议：`feat: 定义双路径领域类型与决策契约（双路径任务1）`。
2. 记录子模块完整新 HEAD，回到工作树根；确认根暂存区无其他内容，仅 `git add -- starway-agent`。
3. 用 `git ls-files --stage -- starway-agent` 核对 `160000` 指针逐字符等于子模块新 HEAD，再提交建议：`chore: 更新双路径任务1子模块指针`。
4. 报告两个真实完整提交号、gitlink、两仓库剩余产物。未经授权不推送、合并、切分支或快进主检出。

获批且两次提交完成后，工程进度为 **1/18**。只具备内部领域类型；分类器、工具网关、预算、Agent 循环、核查和新协议尚未实现，不对外宣称自主决策能力已可用。
