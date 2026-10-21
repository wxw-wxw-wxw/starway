# Agent 双路径重构：执行卡片 10 — 任务 9：简化工作流与升级交接

> 状态：待第一审查闸门。本卡只授权任务 9，不授权连续实施任务 10～18。
>
> 日期：2026-10-09。目标：形成“必要上下文 → 候选及计算任务 → 本地检查 → 内部候选或升级交接”的短路径，复用既有预算、工具、Skill、上下文与模型调用层；不恢复旧多阶段链，不发布答案，不接线上入口，不调用真实模型。
>
> 制卡时任务 8 第二闸门返工已获批准，但两步提交尚未执行。先完成前置提交；任务 9 开工及暂存待审进度均为 **8/18 = 44.44%**。

## 一、前置提交与执行边界

| 项目 | 制卡时实测事实 |
| --- | --- |
| 执行根工作树 | `D:\computer\project\.claude\worktrees\ai-image-task1`，分支 `ai-image-task1` |
| Python 子模块 | 上述目录下 `starway-agent`，分支 `ai-image-task2-vision-config` |
| 根 HEAD | `390e1a34d572fafb26e9370fe7163020c7cf41c0`，任务 7 指针提交 |
| 子模块 HEAD / 根 gitlink | `adf43426475bc75bc022b69339b9bc6fc9c30092`，任务 7，两者相同 |
| 待提交任务 8 | 四个新增文件，2135 insertions / 0 deletions，已批准最终字节 |
| 保留项 | 子模块未跟踪 10-06 / 07 / 08 / 09 四份 app 日志；不删除、移动、覆盖、暂存 |
| 本卡位置 | 主检出 `starway-backend/docs/`；不混入执行工作树实施提交 |

先完成已经获批的任务 8 提交出口，不重新实现任务 8：

1. 核对 `agent/dual_path/classifier.py`、`classifier_prompt.py` 与对应两个测试仍为获批字节，索引与工作树相等，只提交这四个文件。信息：`feat: 新增分类器与三种回答模式选路（双路径任务8）`。
2. 核对子模块新完整 HEAD，根工作树仅显式暂存并提交 `starway-agent` gitlink。信息：`chore: 更新双路径任务8子模块指针`。
3. 回报两个完整 40 位哈希、实际文件清单、gitlink 相等、两仓库状态。已经提交则核对，不重复提交；获批字节变化则停下，不沿用批准。

随后重新核对身份、`git ls-files -s -- starway-agent`、`status --short --untracked-files=all`、暂存与未暂存差异。跟踪文件应无挂起改动；保留日志不妨碍开工，但不得称工作树完全洁净。

本卡不授权切分支、搬回主检出、reset/checkout/clean/stash、推送或合并；不启动子代理、不安装依赖、不写持久记忆、不整理历史证据。不得复制/修改环境文件、打印完整连接串、调用付费模型、向真实模型端点发请求、写数据库/Redis/对象存储或停止用户服务。需要新增文件、接口或权限先停下申请。

## 二、限定读取与真实复用点

只读以下相关段落与签名，避免重查整段历史或供应商能力：

1. 冻结设计 §4.3、§5、§6、§9～§10、§12、§14；完整方案任务 9，以及测试/提交纪律。
2. `types.py`：`AnswerCandidate`、`CalculationCheck`、`ClarificationRequest`、`VerificationStrength`、容量常量与严格解析方式。复用类型，不改任务 1 基类或上限。
3. `classifier.py`：`RouteSelection`、`RouteDecision`、`RiskFlag`、`route_from_classification()`；消费真实选路结果，不再调用分类器、不复制第二套选路表。
4. `context_builder.py`：`RoleContextRequest` / `RoleContextResult`、`build_role_context()`、simple_generator 纳入表、必要历史/Pin、首次 await 前冻结和实际窗口口径。
5. `model_client.py` / `model_config.py`：`complete_structured()`、`ValidatedModelResult`、安全调用记录、`CallVersionMetadata`、三次物理尝试上限与两道终态复查。
6. `tool_executor.py` / `tool_types.py` / `tool_adapters.py`：`trusted_run_binding()`、`execute()`、`read_evidence()`、`snapshot_loaded_skills()`、`upgrade_execution_path("agent")`；calculate 参数及完整 payload 的真实形状。
7. `skills.py`、`context_state.py`、`budget.py`：运行内策略状态、工作快照、普通工作/核查用途、轮次与终态。只读必要测试和导入守卫，不重写既有算法。

已经核对、实现时必须复核的事实：

- calculate 一批 1～16 项；`CalculationCheck.claimed_expression` 必填。工具的 `status="ok"` 只代表批次执行成功，**不代表每项 `matched` 都是 true**。
- calculate payload 含逐项 `index`、操作及参数、`claimed_expression`、`succeeded`、`matched`、`computed_expression` 等；失败批次也可能登记 payload。不能仅看摘录、状态或某个非空证据编号。
- simple_generator 的上下文已有必要历史、完整 Pin、一个策略槽等规则；不重新实现历史裁剪或将图片充分性等同于图形推断正确。
- `upgrade_execution_path()` 复用原执行器、锁、预算和策略状态，升级本身零模型/零工具计量；未接线策略状态会拒绝。即使未装载任何 Skill，也必须有合法的运行内策略状态供升级。
- 任务 7 的版本元数据属于调用快照。分类版本不能冒充候选生成版本；同一预算不要求不同组件共用一个错误版本的调用层视图。

## 三、精确文件白名单

均相对子模块 `starway-agent/`，四个新增文件：

| 文件 | 职责 |
| --- | --- |
| `agent/dual_path/simple_workflow.py` | 简单生成契约、短路径执行、本地检查报告、内部结果与升级交接 |
| `agent/dual_path/simple_workflow_prompt.py` | 固定生成职责、模式表达规则、Prompt/schema 版本和 JSON 要求辅助 |
| `tests/test_dual_path_simple_workflow.py` | 真实预算/上下文/工具/客户端闭环、检查、失败、升级及反证 |
| `tests/test_dual_path_simple_workflow_prompt.py` | 契约/Prompt/版本一致性、职责限制与安全展示 |

根仓库仅在第二闸门批准后更新 gitlink。不改任务 1～8 的生产/测试文件、`__init__.py`、旧 Planner/数学提取/物理建模/修订 Prompt、旧 Workflow、Runtime、Go、协议、迁移、依赖、环境/示例、路线文档或生产装配。

名称或文件拆分若确需调整，在第一闸门说明后等待批准。守卫冲突必须指出实际断言，不能动态导入、改名或反射规避。本轮不得因为升级接收方尚未实现就提前实现 Agent 循环或核查器。

## 四、领域结果与接口草案

下列行为先冻结；确切类名、枚举、签名在第一闸门报告，不要求额外框架。

### 4.1 模型只提交一次受控生成结果

建议严格判别联合，三选一：

- `candidate`：复用 `AnswerCandidate`，另带有界、唯一、封闭的语义风险标记。风险复用任务 8 `RiskFlag`，不发明自由长解释或置信分数。
- `clarification`：复用 `ClarificationRequest`，不同时给候选、路径或“已核查”标记。
- `upgrade`：发现需探索/超出简单覆盖时提出内部升级意图，理由为封闭码，不执行 Agent、不返回自由文本兜底答案。

候选内容和计算检查是同一份结构化响应，不增加独立数学提取模型。模型不得自行声明 `approved`、实际检查强度、工具成功或伪造程序证据。非法 JSON、未知字段/kind、混合分支、空正文、超限/缺字段由单一 TypeAdapter 拒绝；只使用任务 7 已有格式修复。

Schema 由该适配器生成；Prompt helper 接收程序生成的 schema JSON，不手写第二份字段表、不循环导入。建议版本 `simple-workflow-prompt.1` / `simple-workflow-schema.1`；须核对任务 7 的标识约束并在第一闸门冻结。

### 4.2 程序返回三个内部分支

建议 `SimpleWorkflowResult` 判别联合：

1. `checked_candidate`：本卡简单路径检查门槛已通过的候选、真实检查报告、证据引用及安全调用记录。**仅内部返回，不是公开 delta，不伪造独立 checker 记录**。
2. `upgrade`：带程序升级理由与有效交接包，不同时返回可发布候选。
3. `clarification`：内部通用补问意图，无候选输出；HTTP/持久化闭环留任务 15。

检查报告复用 `VerificationStrength` 的实际语义：普通低风险概念可记录 structure；确定性数学逐项通过可记录 deterministic，但必须说明只证明所列计算等式，不能提升为全题语义/证明通过。本卡不做独立语义模型核查：发现定义域、单位、公式适用性、图形关系等语义风险时直接升级，符合冻结的“语义核查或升级”边界；独立核查器及修正闭环留任务 11。

### 4.3 输入、绑定与冻结

建议薄入口/运行对象消费：任务 8 的 `RouteSelection`、用户模式、严格 bool 图片标记及初读状态、simple_generator 的上下文请求、原运行编号/预算/工具执行器、对应角色模型客户端；如有已有工作快照也只按原来源交接。先给真实构造示例，再冻结具体签名。

- 只接受 auto/concise 的合法 simple 选择。Agent/deep/clarification 不进入本流程，零模型/零工具增量；不得重新分类或把 deep 强行拉回 simple。
- `RouteSelection` 外壳 frozen 不代表内部 `RouteDecision` 冻结。入口重新严格物化分类内容，并调用既有纯选路规则复核 simple 与模式一致；拒绝被篡改/不一致的选择，不复制策略算法。
- 有图仍须 sufficient；无图不要求视觉数据。有图缺状态、needs_clarification/needs_reupload 在生成前拒绝，不重新读图、不引入第四状态。
- 首次 await 前冻结模式、选择及全部会被本层延迟使用的容器；必要引用含内层二元素结构，不只复制外列表。模型结果在任何工具等待前重校验并独立物化；不得用 model_construct/不校验的 model_copy 绕过。
- 通过执行器公开 `trusted_run_binding()` 核对 run_id、同一预算对象、本地关闭；发送、工具后和结果交出前核对终态。不得读取模型客户端/执行器私有字段或新建替代预算。
- 输入/输出的候选、补问、题干、计算表达式、证据正文与上下文退出默认 repr/str、异常和日志。冻结外壳中的可变载荷只能声称独立副本，不能声称深层不可变。
- 一个流程实例只接受一次业务执行，不为重复/并发调用自动生成第二轮候选；具体拒绝码与开始边界在第一闸门冻结。取消关闭同一预算后原样传播，不成为升级结果。

## 五、短路径、检查门槛与计量

正常顺序：入口复核/冻结 → 原上下文装配 → 一次候选生成操作 → 核对事实引用与必要计算 → 本地检查报告或升级交接 → 返回内部结果。

### 5.1 上下文与候选生成

1. 使用真实 `build_role_context()`、`role="simple_generator"` 和固定生成 Prompt；保留当前有效题目、明确必要条件、必要历史、完整 Pin、足够的初读信息及按需选中的证据/策略。不要从用户正文抵扣程序指令。
2. optional Skill/检索由可信上游显式选择，沿用原执行器；本卡只消费已加载的最多一份 Skill，不默认加载四份、不默认检索画像/全部记忆/课程。测试要有真实 load_skill → 同一上下文的正向对照，计量归原预算；Skill 方法资料不是事实证据。
3. 调用既有 `complete_structured(role="simple_generator", purpose="work", ...)` 一次；不是一轮只允许一次物理尝试，技术恢复/格式修复仍由任务 7 各最多一次、合计≤3。本层不加重试/业务修订模型。
4. 候选业务轮次在准备好必要上下文、开始生成操作前通过原预算 `begin_solver_turn()` 计一次；物理恢复不另增业务轮次。分类已消耗的请求/token保留。预检/窗口拒绝发生在哪一步、是否已经开始业务轮次必须按真实顺序报告，不能把模型零请求等同于台账全零。
5. 不读全量旧规划，不默认数学提取/物理建模/独立修订；不流式透出原始响应，不以自由文本替代严格生成结果。

### 5.2 数学与引用必须真正核对

| 场景 | 本卡行为 |
| --- | --- |
| 普通概念、无计算检查、无新增语义风险 | 结构/非空/引用与已声明约束检查；记录 structure，不声称逻辑证明 |
| calculation / formula_substitution 却无计算检查 | 业务缺口，升级；不得当普通概念放行 |
| 概念分支显式携带计算检查 | 同样执行数学核对，不能靠任务标签跳过 |
| 逐项执行成功且所有声称等式 matched 为 true | 记录实际数学检查范围；无新增语义风险才返回内部候选 |
| 任一 matched 为 false，或可验证的任务未能完成 | 不放行；真实业务核查失败与技术失败按下述证据规则区分 |
| 算式全通过但仍有单位/定义域/公式/图形等风险 | 升级，不以数值正确抵扣语义风险 |
| 关键条件实际缺失 | 合法补问意图，不脑补、不绕过后继续解题 |

具体实现：

- 由候选的 `calculation_checks` 原序构造一次 calculate 批次，沿用完整参数与 8 KiB 工具入参约束，不截断、不静默漏项、不重新生成“更容易通过”的算式。本地核对使用 `purpose="verification"`；不能把生成/检索等普通工作借此放行。
- 从 **原执行器 `read_evidence()` 的完整 payload**核对 tool、数量、逐项位置、操作/参数/声称值对应关系和严格 bool 的 `succeeded` / `matched`；仅执行成功、摘录含“一致”、第一项通过或非空 ID 都不够。
- 匹配结论必须覆盖每项。None、缺字段、错序/错任务、数量不一致、伪造/跨运行证据不能变成通过；登记成功和读取成功各自不是审批。
- calculate 的 `error/tool_execution_failed` 不足以区分业务无解与依赖失败。只有真实、形状合法且对应本批任务的已登记逐项结果，才可将未完成任务记录为业务升级理由；没有可信结果的工具异常/本地超时按技术失败结束，不升级。第一闸门列出真实错误/证据表，不能笼统把所有 error 交 Agent 再算。
- 候选引用的已有事实证据必须在本运行执行器可读，且属于本轮实际选中来源；Skill 不得充当事实证明。程序新增的计算证据由程序附加，模型不能预先造编号。坏引用是受控契约错误，不默默删引用或把它当复杂度。
- 不做题干 NLP 完备性证明：所列计算是否覆盖所有自然语言断言仍属模型质量/后续核查边界，必须披露；不写“已证明所有公式和语义正确”。

本地确定性检查不启动独立 checker 模型、不调用 `begin_verification_turn()` 伪造核查轮；真正独立核查的轮次/保护策略由任务 11 接入。首次正常调用的额外计量应能说明：候选模型 1、业务轮次 1；有数学则 calculate 批次工具 1，无数学则 0；不计上游已发生的分类/读图/加载，不把它们从原台账抹掉。

## 六、一次升级、原状态交接与失败分流

### 6.1 交接必须保留什么

升级包至少含原 run_id、mode、有效题目/明确条件/必要来源、受控升级理由、候选（标为未通过，仅诊断用途）、已执行数学结果及合法证据 ID、实际所用 Skill 编号/独立版本、已有工作快照、安全调用记录与真实预算快照。

活资源仅为进程内的 **原 RunBudget 与原 ReadOnlyToolExecutor 引用**，退出 repr、不 JSON 化、不持久化。快照是诊断证据，不是授予下一阶段的新额度；接收方仍用原对象动态读取余量。不存在的新结果/工作状态不伪造；错误计算候选不能写成有效事实，正确的工具复算和不一致信息可以保留。

必要行为：

1. 只有有证据的业务原因可升级：覆盖范围改变、需探索、发现语义风险、漏列数学任务、等式不一致或真实确定性任务未完成。理由为封闭码，先交第一闸门。
2. 交接前调用原 `executor.upgrade_execution_path("agent")`，不自己改策略字段。即使已载一份策略，也仍为同一状态，之后最多两份；不重新加载已有策略。
3. 不能创建新预算/执行器/证据账本、重置 deadline、重算为“再给完整额度”、降低保护量、清零业务轮次或模型/工具/token计数。
4. 不关闭原执行器/调用层/工作状态/预算来“清理简单路径”，不提前清空证据或图片缓存；资源所有权留可信上层。异常/取消照既有收口，不对升级做终止收口。
5. 返回一次交接就停止。本卡用测试接收方验证交接，不实现 solver/checker 循环、不再次完整运行旧 Workflow、不触发 Agent 的首个模型请求。
6. 升级、最后一次证据读取或状态快照等待后再次查预算/绑定/deadline；已到终态不得返回可继续执行的交接。

各组件 Prompt/schema 版本如实独立：第一闸门提供用任务 7 公开构造器、原预算/原执行器创建本组件调用视图的示例。只允许版本元数据视图不同，不新建 SDK、不修改角色能力以求绿、不改任务 7 API；本任务不装配后续 Agent 的版本或客户端。

### 6.2 技术故障不是升级理由

| 情形 | 必须行为 |
| --- | --- |
| 候选存在有证据的业务缺口 | 交接有效结果；本层不再调用生成模型修订 |
| 模型服务故障/局部超时/格式非法/截断/拒绝 | 保留任务 7 的结算和受控错误；不交 Agent 再请求同一故障服务 |
| 工具不可用/无可信结果的执行失败、坏证据 | 固定错误结束；不靠新工具实例或伪造空结果继续 |
| 预算关闭、超额、耗尽、总时限、绑定关闭 | 既有终态优先；无候选/补问/升级发布，无外层恢复 |
| 外部取消 | 关闭同一预算、依已有开始边界释放/结算、原样抛 CancelledError |

不得新增未经分类的 catch-all→upgrade；不要把依赖自行抛的 TimeoutError 当总期限或可重试信号。总时限覆盖本层等待与调用，沿用带 expired() 证据的边界区分，不重新引入此前已修复的 wait_for 误分类。

## 七、第一审查闸门（只读，先停下）

报告八项：

1. 任务 8 两个实际提交、身份/gitlink/跟踪状态、保留日志；四新文件不存在、无用户改动重叠。
2. 真实复用签名、导入守卫、calculate 完整 payload/失败证据表；说明何处不能只检查 status。
3. 模型判别联合、程序三分支、错误/升级理由、实际检查强度、所有上限和安全展示草案；schema/Prompt 版本唯一来源。
4. 薄入口/输入/输出/升级包精确签名、首次 await 前深层容器冻结、运行绑定与一次性执行方案；不读私有字段的真实构造示例。
5. 顺序/计量表、上下文与可选已加载 Skill 接法、数学及语义风险门槛、不同组件版本交接；说明为何无需实现任务 10/11。
6. 业务失败/技术失败/取消/终态表，升级原预算原执行器及资源所有权；哪些证据支持有效事实、哪些仅为未通过候选。
7. 测试矩阵、下列两项行为反证的唯一锚点/可达路径/对照/首失败断言，以及新增导包用途。
8. 拟用环境/命令、范围与已知限制；零付费、零写库/对象、零新文件/暂存，进度 8/18。

等待批准。此闸门不创建四文件、不实现、不跑全量、不暂存。接口冲突给最小修订申请，不能为避免冲突偷偷扩大四文件白名单。

## 八、测试矩阵与两项强反证

新测试零 Skip；正常数学闭环用真实 `SympyCalculationStepVerifier`、真实工具执行器/证据账本；故障用测试私有替身。模型只用假 SDK/本地 MockTransport，不验证真实解题质量。

| 分组 | 必须覆盖 |
| --- | --- |
| 契约/Prompt | 三个合法生成分支；未知字段/kind、空内容、混合分支、风险重复/超限、计算参数/声称值边界；单一 schema；不含默认旧规划/修订阶段，不写数值通过即语义通过 |
| 入场/模式/图片 | auto/concise 合法 simple；deep/Agent/澄清/未知模式/严格 bool/篡改选择零调用；有图充分正向、三态/缺状态拒绝；concise 改表达不降检查门槛 |
| 上下文/冻结 | 真实 Task6→Task7→本层；必要完整轮/Pin、选中事实、已加载一份 Skill；无默认检索/读图；屏障期间修改分类内部字段/必要引用内层/候选检查列表不污染执行 |
| 本地检查 | 概念 structure；数学/公式缺检查升级；多项真 Sympy 全对、首/中/末项错、执行成功但 matched=false；概念带计算也检查；全对但有单位/图形等风险仍升级 |
| 证据 | 完整 payload 与任务逐项对应；错数量/位置/参数、None/伪 bool/缺字段、跨运行/未知 ID、Skill 当事实；不凭摘录放行；真实业务失败 payload 与无结果技术失败对照 |
| 短路径计量 | 正常生成恰一请求、业务轮一次、数学批次一次工具；不触发 Planner/提取/物理/修订/Agent；上游计量不归零；任务7技术/格式恢复有界、不加业务循环 |
| 升级/所有权 | 交接原预算/执行器，计数/保护/余量连续；真实证据可读，原策略版本保留、第二份策略升级后可加载；局部正确结果保留，错误候选不是事实；升级零新增模型/工具 |
| 失败/终态 | 模型与工具故障不升级；预算拦生成/计算/交接；结算/工具后和返回前关闭/超额/期限/绑定关闭；取消收口零在途，重复/并发不双生成；固定错误正向可见、正文金丝雀不泄漏 |

两项必做反证，正常绿 → 唯一锚点改坏 → 真行为红 → 字节恢复/SHA 一致 → 正常复绿：

1. **执行成功不等于算对**：只去掉逐项数学匹配拒绝，让真实 calculate 成功但含错误声称等式的候选错误进入 checked_candidate。目标先证明实际调用了 calculate 且完整证据为 `matched=false`，再断言程序必须升级；补丁必须红在错误放行断言，而不是收集/参数错误。全对对照保持绿。
2. **升级保留策略状态且真正切换路径**：只摘掉 `upgrade_execution_path("agent")` 调用，保留交接构造。用已经真实加载一份 Skill 的原执行器；正常交接后测试接收方通过该同一执行器装载第二份不同 Skill 必须成功、原份版本/证据保留。补丁态应因仍停留在简单路径而第二份被拒、在成功调用行为断言转红；只读原份/普通简单路径对照保持绿。不得通过新建策略状态让对照通过。

此外升级预算测试必须真实证明：先消耗原额度，交接后继续向 **交接中的预算**申请超过剩余工作额度仍被拒，计数/token不归零；不只断言 `is` 或抄一份快照。原实例身份、deadline连续性与同执行器证据可读也分别断言。测试接收方是最小调用探针，不实现 Agent 业务循环。

改坏后仍绿就是盲区，补测试再证明。模块不存在的收集红灯与业务红灯分开记录；不把日志文本不同、异常提前挡住目标断言或语法错误冒充反证。

## 九、实施顺序、验证与证据纪律

获批后：

1. 最小脚手架与行为测试先行；分别记录收集红灯、检查/交接缺口的行为红灯。
2. 实现严格生成契约与固定 Prompt，再接原上下文/角色客户端；保持一候选操作、不接旧链。
3. 接真实 calculate/完整证据检查、结构与风险门槛、受控结果；补真实预算和一次性执行测试。
4. 接原资源升级交接，补剩余额度与第二份 Skill 的行为测试；完成两项反证和安全展示/终态测试。
5. 冻结四文件最终字节后跑聚焦、回归、全量一次。随后任何行为/格式改动都重验受影响内容及最终全量，确认索引就是已验证字节；范围外红灯先停下分析，不顺手修。

cwd 为执行工作树 `starway-agent`。使用已有主检出虚拟环境，不装包、不建新环境：

```powershell
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest --collect-only -q tests/test_dual_path_simple_workflow.py tests/test_dual_path_simple_workflow_prompt.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -q -rs tests/test_dual_path_simple_workflow.py tests/test_dual_path_simple_workflow_prompt.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -q -rs tests/test_dual_path_types.py tests/test_dual_path_usage.py tests/test_dual_path_budget.py tests/test_dual_path_tool_types.py tests/test_dual_path_tool_adapters.py tests/test_dual_path_tool_executor.py tests/test_dual_path_skills.py tests/test_dual_path_context_builder.py tests/test_dual_path_context_state.py tests/test_dual_path_model_config.py tests/test_dual_path_model_transport.py tests/test_dual_path_model_client.py tests/test_dual_path_classifier.py tests/test_dual_path_classifier_prompt.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -q -rs
git diff --check
git diff --cached --check
```

每条单独检查 `$LASTEXITCODE`，非预期失败即停；若宿主不允 PowerShell，使用同 cwd/解释器/环境/退出码规则的等价 bash 串行入口，不加绕过策略参数。收集非零命中；报告实际 passed/failed/skipped/warnings，不预填用例数。

复用任务 0 已批准的测试进程环境装载链：假 API/DashScope/JWT、导入期 SQLite 内存、Redis db15、Runtime 只读 starway_test DSN；只当前进程、不抄环境文件、不载开发写库连接、不发真实模型请求。`PYTHONDONTWRITEBYTECODE=1`。环境缺失先报告，不自行扩权。

现有四条 Redis 条件 Skip 可逐条登记实际缺 KEY/ADMIN_URL/跨语言阶段的原因；本任务不机械播种、不授权 Go/Redis写入，不跑 Go、race、迁移或对象存储集成。不能将四条历史 Skip 移作本任务新用例的免测理由。

建议证据目录 `D:\claude\config\jobs\6bb63194\tmp\t9\`，使用 `TASK9_EVIDENCE_DIR` 等专用变量，防止 source 环境脚本覆盖通用变量。每次独立日志名，不覆盖/删除/移动旧日志、app 日志或反证备份；记录追加量。敏感扫描有正/负控制和四文件实扫，误报逐条裁定，不放宽规则求绿；至少覆盖候选/补问/计算表达式与证据正文。

## 十、第二审查闸门与精确暂存

报告八项：

1. 前置任务 8 两个提交、身份、逐文件变化/导包用途/获批偏差；四文件实际规模。
2. 最终模型联合、程序结果、Prompt/schema版本、上下文与数学/语义门槛；明确实际检查强度及不能证明的部分。
3. 原预算/执行器/策略状态/证据交接、合法调用与业务轮计量、剩余额度拒绝和第二份策略成功的真实证据；证明没有默认旧链/Agent首调用。
4. 每条命令的 cwd、解释器、退出码、收集及实际计数、Skip 逐条原因；红灯/自身测试错误/回归修复如实披露。
5. 两项反证锚点、可达行为、首失败断言、对照、改前/后/恢复 SHA-256 与独立日志；不成立的初探针也保留披露。
6. 正/负敏感扫描及四文件实扫、展示/错误金丝雀与安全标签正向对照，保留日志的前后状态。
7. 四文件显式暂存清单/统计、两类空白检查、索引 blob 与验证字节逐项一致、无未暂存跟踪变化；未提交、未更新 gitlink、未接线上。
8. 进度仍 8/18，任务 9 实现完成待验收；真实模型质量未验证、Agent及独立核查未实现，提交号留空。

只用显式路径暂存四文件，不用 `git add .`、`-A`、通配符。报告/日志置仓库外，app 日志保留不暂存。停在第二闸门，批准前不提交、不推送、不更新 gitlink、不进入任务 10。

## 十一、批准后的两步提交与完成定义

1. 子模块仅提交四个获批文件。信息：`feat: 新增简化工作流与原预算升级交接（双路径任务9）`。
2. 核对子模块新完整 HEAD，根工作树仅显式暂存并提交 `starway-agent` gitlink。信息：`chore: 更新双路径任务9子模块指针`。
3. 回报两个完整 40 位哈希、实际文件清单、指针相等及两仓库状态；不推送、不合并主检出、不清理工作树。

两次提交后工程进度 **9/18 = 50%**。完成的是可测试的内部简单短路径与升级接口：不是双路径线上上线、不是独立语义核查完成，也不承诺真实解题准确率/价格/延迟。后续任务 10 接 Agent 行动循环，任务 11 接独立核查与有限修正，统一发布/生产接线按后续卡片实施。
