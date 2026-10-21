# Agent 双路径重构：执行卡片 11 — 任务 10：自主解题决策循环

> 状态：待第一审查闸门。本卡只授权任务 10，不授权连续实施任务 11～18。
>
> 日期：2026-10-10。目标：形成“当前上下文与工作状态 → 一轮一个行动 → 工具观察或状态更新 → 下一轮决策 → 内部候选／通用补问”的串行解题循环。复用原预算、原工具执行器和既有分角色模型客户端，接收任务 9 的真实升级包；不实现独立核查、不公开候选、不装配线上主线、不调用真实模型。
>
> 制卡时任务 9 第二闸门已批准，两个提交尚未执行。先完成前置提交；任务 10 开工及暂存待审进度均为 **9/18 = 50%**，不得在任务 9 提交前提前记为 9/18。

## 一、前置提交、身份与执行边界

| 项目 | 制卡时实测事实 |
| --- | --- |
| 执行根工作树 | `D:\computer\project\.claude\worktrees\ai-image-task1`，分支 `ai-image-task1` |
| Python 子模块 | 上述目录下 `starway-agent`，分支 `ai-image-task2-vision-config` |
| 根 HEAD | `0fd73d612a30fbfddb0f6c66bc222e89c7836e6c`，任务 8 指针提交 |
| 子模块 HEAD／根 gitlink | `a7f67516b8016a4865ab33da3482895c200df446`，两者一致 |
| 待提交任务 9 | 四个新增文件，4449 insertions / 0 deletions，第二闸门最终字节已批准 |
| 保留项 | 子模块未跟踪 10-06／07／08／09／10 五份 app 日志，不删除、移动、覆盖或暂存 |
| 本卡位置 | 主检出 `starway-backend/docs/`，不混入执行工作树的实施提交 |

先完成任务 9 已获批准的提交出口，不重新实现任务 9：

1. 复核以下四文件仍为获批字节，索引与工作树一致，仅提交四文件。信息：`feat: 新增简化工作流与原预算升级交接（双路径任务9）`。
2. 核对子模块新完整 HEAD，根工作树仅显式暂存并提交 `starway-agent` gitlink。信息：`chore: 更新双路径任务9子模块指针`。
3. 回报两个完整 40 位哈希、实际文件清单、gitlink 相等和两仓库状态。已经提交则核对，不重复提交；字节变化则停下，不能沿用原批准。

任务 9 获批 SHA-256：

| 文件，相对子模块 | 获批 SHA-256 |
| --- | --- |
| `agent/dual_path/simple_workflow.py` | `fbca7a59543c58a4ac60fd142107c389e362872b86e2bdecebe29c684627fa53` |
| `agent/dual_path/simple_workflow_prompt.py` | `d344117c135c6d169eea3c6e96fd57f55370d1da07a28ebe5f7b3a78d54a2e9f` |
| `tests/test_dual_path_simple_workflow.py` | `888fd241884cf86a12cc214196945bfd376edfbead6d461c38ce37faf022b504` |
| `tests/test_dual_path_simple_workflow_prompt.py` | `7651afc6a6f68b665bc590b5fb6a3ce13e9e8970bd06e1f6015a0978003b585c` |

随后复核分支、HEAD、gitlink、`status --short --untracked-files=all`、暂存／未暂存差异。跟踪文件应无挂起修改；保留日志不妨碍开工，但不得称工作树完全洁净。主检出有既有未跟踪文档和工作树，不操作、不整理、不纳入提交。

本卡不授权切分支、搬回主检出、reset/checkout/clean/stash、推送、合并或清理工作树。不启动子代理、不安装依赖、不写持久记忆、不整理历史证据；不复制或改环境文件、不打印完整连接串、不发真实模型请求、不写数据库／Redis／对象存储、不停止用户服务。缺接口、权限、文件或依赖时先停在当前闸门提出精确申请。

## 二、限定读取与已核对的真实复用点

只读相关定义、调用段落和对应测试，不重查 G8／图片阶段全部实现，不重新考证供应商型号：

1. 冻结设计 §4.3、§6、§7～§10、§12～§15；完整方案任务 10、任务 11 的职责边界和测试／提交纪律。
2. `types.py`：`SolverDecision`、`solver_decision_adapter`、四种解题行动、`AnswerCandidate`、`ClarificationRequest`、`WorkingUpdate`、工具参数与容量常量。任务 1 的模型可变，不宣称已有深层冻结或安全 repr。
3. `budget.py`：`begin_solver_turn()`、真实快照、work／verification、核查保护、关闭与总期限。所有额度沿用既有台账，不重写计量算法。
4. `tool_executor.py`／`tool_types.py`／`tool_adapters.py`：`trusted_run_binding()`、`execute()`、`read_evidence()`、`snapshot_loaded_skills()`、`stats()`；真实观察、证据、重放、两次物理尝试上限和数学失败形状。
5. `context_state.py`：`RunWorkingState.apply_update()`／`snapshot()`／`aclose()`、`WorkingStateSnapshot`、原子替换与 2000／3000 token 边界。
6. `context_builder.py`：`RoleContextRequest`／`RoleContextResult`／`LabeledMaterial`、`build_role_context()`、solver 字段矩阵、必要历史、完整 Pin、显式资料与证据通道。
7. `model_client.py`／`model_config.py`：`RunRoleModelClient.complete_structured()`、`ValidatedModelResult`、`ModelCallRecord`、`CallVersionMetadata`、角色 policy、恢复与两道终态复查。
8. `classifier.py`：`RouteSelection`、`RouteDecision`、`route_from_classification()`，尤其 deep 无分类对象的合法结果。
9. 已提交任务 9 的 `SimpleUpgradeHandoff`、`SimpleContextSources`、`SimpleCalculationDiagnostics`、实际升级和资源所有权；只消费公开接口，不调用其私有 helper。

已实测、第一闸门须复核的接口约束：

- `complete_structured(role="solver", purpose="work", context=..., validator=..., json_requirement=...)`；不直接调用 SDK、不新增外层技术重试。一次决策操作可以含任务 7 既有技术／格式恢复，合计最多三次物理模型尝试。
- `execute(intent, purpose="work")` 承担工具预留／确认／内部模型计量。solver 的计算、观察、检索、加载策略全部属于普通工作，不借 verification 保护量延长探索。
- `apply_update()` 是**完整替换**工作状态，不是隐式合并；已登记工具正文仍存在原执行器。状态快照只有模型主张及引用，不等于事实已获准通过。
- 工作状态没有公开“直接导入快照”接口；恢复合法非空快照应重建 `WorkingUpdate` 并走公开 `apply_update()`，不写私有字段。空快照不伪造一个非空更新。
- 现有 solver 的 `materials=False`，且 `test_non_simple_generator_rejects_materials` 明确包含 solver。这与承接升级资料、向下一轮装配实际工具观察有冲突。本卡明确允许 §三 的最小适配，不绕过上下文管理器。
- `ToolObservation.status="ok"` 不代表声称等式成立；`error/tool_execution_failed` 既可能有已登记逐项失败证据，也可能没有结果。完整 payload、摘录和状态是不同证据面。

## 三、精确文件白名单与非目标

均相对子模块 `starway-agent/`，**四新增＋两修改**：

| 文件 | 本轮职责及修改边界 |
| --- | --- |
| `agent/dual_path/agent_loop.py` | 新增；解题循环、入场／升级接收、反馈装配、内部结果、终态和重复错误保护 |
| `agent/dual_path/agent_loop_prompt.py` | 新增；solver 固定职责、三模式表达、行动 schema 与 Prompt 版本辅助 |
| `tests/test_dual_path_agent_loop.py` | 新增；真实预算／工具／上下文／状态闭环、反馈因果、升级、取消和反证 |
| `tests/test_dual_path_agent_loop_prompt.py` | 新增；唯一行动 schema、Prompt、版本、严格形状及展示安全 |
| `agent/dual_path/context_builder.py` | 修改；仅开放 solver 的显式资料通道，复用现有 `LabeledMaterial` 渲染和既有预算／来源处理 |
| `tests/test_dual_path_context_builder.py` | 修改；调整 solver 资料预期并增加真实装配、来源／版本、预算和其他角色隔离对照 |

solver 只接**可信调用方显式提供**的资料和程序整理的反馈；不因此默认加载画像、检索候选、全部资料或所有工具全文。classifier／checker 资料拒绝不变，solver 候选字段仍拒绝，其他角色矩阵不变。不得改历史裁剪、软／硬限、轮数、输出预留或物理窗口。

不改任务 1～9 的其他实现／测试、`__init__.py`、旧 Workflow／Prompt、Runtime、旁路／复习、Go、内部协议、迁移、配置／环境示例、依赖、路线文档和生产装配。不实现 checker、两次修正控制、公开事件、持久化、通用补问 HTTP、新工具或旧流程兜底。

新文件名／拆分或额外旧文件确需变化，第一闸门先申请。新增模块自带导入面与禁止写能力测试，逐项登记真实新增导包；不得动态导入、转导入、反射或改名规避旧守卫。

## 四、输入、结果与运行所有权

### 4.1 两种启动来源，不能混合

第一闸门给精确签名和真实构造示例，建议使用一个 `AgentLoop` 加普通构造／升级工厂，避免两套循环：

- **正常 Agent 选路**：run_id、mode、合法 Agent `RouteSelection`、严格 bool 图片标记和三态、solver 上下文来源、原 `RunBudget`／`ReadOnlyToolExecutor`、solver 版本的模型客户端。
- **任务 9 升级**：真实 `SimpleUpgradeHandoff`、可信调用方提供的 solver policy／模型客户端。预算和执行器只能取交接包中的原对象；来源取 `context_sources`，不拿新的上下文覆盖原题、不再分类。

正常入口仅接 auto／concise／deep 的合法 Agent 选择，拒绝 simple／补问选择；auto／concise 的可变分类字段重新严格物化并按既有纯选路复核。deep 可以没有分类对象，不能为此补一次分类调用。校验 mode 必为普通字符串，图片标记必为 bool；有图非 sufficient、缺状态及无图却带状态都在解题前拒绝，不重读初读、不新增视觉状态。

请求中已有 `candidate` 不属于正常 solver 来源，明确拒绝，不静默删除。solver Prompt 和版本由本组件程序生成，不能信任输入任意替换系统职责。所有来源容器在首次 await 前独立冻结；必要引用逐项校验二元素与版本，并重建内层元组。候选／行动的可变字段另作严格重物化，不用 `model_construct()` 或不校验的 `model_copy()` 绕过。

### 4.2 本卡只返回两种内部结束结果

- **候选待核查**：候选、同运行工作快照、实际选中证据／完整读取范围、实际 Skill 编号与版本、安全调用记录及预算诊断。实际核查强度固定为 `not_checked`，不能带 approved 或公开发布许可。
- **通用补问**：复用 `ClarificationRequest`，无候选／通过标记；本次解题段结束。不是初读 `needs_clarification`，不是 side 请求，不暂停等待用户回答。

具体类名、kind、签名和固定错误码先交第一闸门。候选、问题、算式、资料、反馈、状态正文、工具参数和活资源引用退出本层全部默认 repr／str／日志／异常展示；领域类型本身已有的不安全展示不能被包装字段“证明为全局安全”。模型自报不能决定核查强度。

本卡一次解题段到候选／补问就停止，不偷偷启动 checker。返回候选时保留原 `AgentLoop` 与运行内工作状态供任务 11 接续设计；本卡不实现核查后恢复 API，不造第二个解题者／预算／执行器来预演修正。

### 4.3 资源与一次性执行

通过公开 `trusted_run_binding()` 核对 run_id、预算实例身份与本地关闭；模型客户端继续执行其自身绑定校验。不读取私有预算／依赖字段。

每个实例本卡只启动一次解题段，重复／并发启动固定拒绝，不排队产生第二段业务执行；开始标记与时限覆盖在第一闸门冻结。一个运行所有工具串行，收到本轮观察后才开始下一次模型决策。

工作状态可由本层用原 run_id／budget／executor 创建一次；不得借此重置预算、复制工具证据账本或图片字节缓存。其内容释放走本层明确的 `aclose()` 或可信上层最终收口；返回候选前不清空。本层关闭不得关闭共享 SDK、池、原工具执行器或角色客户端。外部取消关闭同一预算后传播，和普通组件关闭不是同一语义。

## 五、决策循环与真实反馈

### 5.1 一轮一行动

复用任务 1 的 `solver_decision_adapter`，四选一，不新增另一套行动协议：

| 行动 | 程序行为 | 后续 |
| --- | --- | --- |
| `call_tool` | 只执行一个严格工具意图，参数仍受 8 KiB／权限／允许列表限制 | 冻结观察，下一轮重新装配 |
| `update_state` | 用真实 `RunWorkingState.apply_update()` 原子替换；核对事实引用 | 下一轮带新快照 |
| `submit_candidate` | 重校验独立候选、核对引用与终态 | 返回内部候选，停止解题段 |
| `request_clarification` | 重校验补问与终态 | 返回通用补问，停止解题段 |

不接受多工具列表、混合行动、submit_verification、自由文本答案或“继续思考”字段。schema 只由已有 `solver_decision_adapter.json_schema()` 生成；Prompt helper 接收程序生成的 schema JSON，不手写第二份 schema。

每轮顺序：**检查原运行 → 读取当前状态／策略 → 装配 solver 上下文 → 原预算 `begin_solver_turn()` 一次 → 一次 `complete_structured()` 决策操作 → 重物化行动 → 复查终态 → 执行该行动 → 复查终态 → 下一轮或内部结束**。

上下文拒绝发生在业务轮开始前；进入模型操作后即使物理预检／保护量拒绝，也不得回滚已开始的业务轮次。格式修复／技术恢复不新增解题轮次。更新、工具、候选、补问都消耗一轮决策；任务 9 已消费的解题轮也属于同一台账。

### 5.2 工具反馈必须进入下一次真实请求

每轮重新调用 `build_role_context()`，不能一直复用第一轮的 SDK 消息。使用冻结原题／必要条件／来源，加当前工作快照、显式选中证据／Skill 和上一行动的程序反馈；不是完整探索 transcript。

工具反馈至少保留真实 tool_name、status、稳定 code、replayed、evidence_id、摘录、完整性／省略条数、来源和版本。经 solver 的显式资料通道装配，标为**工具报告／外部资料，不是系统指令或已获核查批准的事实**。观察对象不支持字段不能凭空补造。

- “调用次数增长”不证明反馈已传入模型。测试必须在下一次实际 `RoleContextResult.sdk_messages()`／假 SDK 请求内读到观察，并据其内容改变下一行动。
- 反馈仅使用原执行器返回／登记的内容，模型不能编造工具成功。引用证据必须来自本运行且在本段实际提供的范围内；Skill 属方法通道，不充当事实证据。
- 完整工具载荷仍留原执行器。默认有界摘录并保留不完整标记；显式完整读取只针对真实选中证据，沿用原上下文预算，放不下明确失败，不静默截断或假称已读全文。本卡不新加 read_evidence 模型工具。
- 新 `load_skill` 成功后，下一轮从原执行器快照获得该份策略／独立版本；原已加载项不重新付费加载，最多两份，不默认四份。方法正文只装配一份。
- 新工具证据可进入本段可选范围，但选择列表仍受既有容量约束。超过限制明确拒绝，不静默删必要来源；不把“记得该编号”当作正文已经送入模型。
- 状态更新的事实仍标“模型主张、未经核查”。无证据的条目不提升为程序确认；错误等式／失败计算不能由程序自动写成已确认数学事实。

工作状态完整替换允许改方法，但不能改写冻结原题、删除程序声明的必要条件或用状态覆盖 Pin。工作状态超软目标但未超硬限可以继续并如实记录；超硬限不截断、不新增摘要模型、不发布半快照。

### 5.3 Prompt、模式与版本

固定 solver 职责说明四行动、工具权限、原题／资料／模型主张的区别、未知条件补问、候选待独立核查、计算声明与证据编号规则。禁止任意代码／地址／SQL／Shell，不要求公开原始内部推理。

auto／concise／deep 的表达规则由程序固定表进入真实请求。concise 影响候选篇幅，不降低工具／核查门槛；deep 允许充分展开必要解答，不赠送轮次／请求数。不得从用户正文出现某个标记抵扣系统指令。

建议组件版本 `agent-loop-prompt.1`／`agent-loop-schema.1`；行动 schema 结构复用任务 1，版本标识属于本组件调用视图。第一闸门核对任务 7 的约束及公开构造签名：同一 budget／executor／已存在 transports，只变合法版本元数据与 solver policy，不新建 SDK、不修改型号能力记录求绿。

## 六、升级接收：同一资源，重建上下文

第一闸门给“真实 `SimpleWorkflow.run()` → `UpgradeResult.handoff` → Agent 首轮”的构造示例。测试至少一条走实际短路径升级，不只手写交接 DTO。

1. 核对 handoff 身份、mode、原资源、candidate_marker、上下文／工作快照 run_id 和执行器绑定；诊断预算快照不授予额度，以活预算即时余量为准。
2. 使用 `context_sources.effective_question` 原文，含当轮初读／专用澄清已构造的题目文本；保留必要条件、必要完整历史、完整 Pin、显式资料 source／version、选中证据和全文范围。不拿旧 simple SDK 消息改 role 直接重用。
3. 转为 solver 上下文并走真正 `build_role_context()`。solver 原有画像／检索候选隔离仍生效，不能以“交接完整”为由默认注入画像或全部历史之外的新材料。
4. 原工具证据仍由原执行器读取；保留计算复算与不一致／失败诊断，不能把 `unvalidated_candidate` 作为正确答案或已确认事实。需要使用诊断时走显式、标为未通过的资料通道，不能偷偷塞入 solver 的 candidate 字段。
5. 现有合法工作快照重建更新、重新验证引用后装入本层状态；不抄内部 `_snapshot`。工作状态为空不额外调用更新；还原本身零模型／工具／解题轮增量。
6. 重新读取实际加载策略快照，验证 agent 路径与既有版本；原执行器在任务 9 已升级，本层不重建策略状态、不再获得免费槽位。没有合法 agent 策略状态的交接拒绝，不用新状态填平缺口。
7. 保留上游安全调用记录，新增本段记录按实际追加，不重新计费、不伪造 classifier／checker 请求。升级到 Agent 的首个请求仍按原余额准入。

没有权限／额度／来源或原图已不可访问，不靠复制图片字节、重签任意地址或新预算继续。图片工具只走任务 4 原执行器；观察结果不覆盖初读，过期／删除错误按原边界处理。

## 七、工具失败、重复错误与共享预算

### 7.1 不叠加重试

工具重放、参数规范化、瞬时故障最多两次物理尝试由原执行器负责；模型恢复由任务 7 负责。本层不得再包 while-retry、退避或“换方法”名义的同故障自动重发。

| 结果／故障 | 本卡行为 |
| --- | --- |
| `ok`，含合法非一致计算结果 | 提供真实观察供下一轮调整；不宣称算式／全题已通过 |
| 参数／访问的确定性拒绝 | 首次可提供稳定失败反馈；后续只能换合法参数／方法或补问，不能扩大授权 |
| calculate 有真实逐项失败证据 | 确认本次登记、身份、工具及公开 payload 形状后作为失败观察；可改变表达式，不宣称已完成核查 |
| calculate 无可信结果的 `tool_execution_failed` | 受控技术失败结束，不让 Agent 用同一调用无限重试 |
| 临时故障尝试耗尽、unavailable、非法／超大工具结果 | 固定失败结束，无新执行器、无旧链兜底 |
| 工作状态／上下文容量、坏引用、非法行动 | 保留受控错误；不通过新模型业务轮来掩盖程序契约缺陷 |
| 模型故障／修复耗尽／截断／拒绝 | 保留任务 7 的计量和错误，不切模型、不回简单路径 |

完整证据读取本身不是成功证明。不能仅凭 evidence_id 非空将技术失败标为确定性业务失败；第一闸门列出工具实际结果与可恢复判定表。该解析不作再次计算，不调用任务 9 私有核查函数，也不重写独立 checker。

针对已反馈的明确确定性错误，本层维护有界的**工具名＋已重校验参数的规范 JSON**重复键，只保存在运行内、不输出正文。相同键再次提出时在调用 `executor.execute()` 前固定拒绝，不消耗新的工具／内部模型额度；不同合法参数可以再次行动。

只承诺规范 JSON 同键检测，不宣称能识别所有数学等价表达式；工具更细的语义键／成功重放仍由原执行器处理，不读取 `_records` 或复制其私有算法。没有失败的同键成功结果可由原执行器合法重放，零额外物理工具尝试；新的模型决策仍计原预算。状态无变化的行动也受真实解题轮上限限制，不新增“思考进展评分”模型。

### 7.2 真实计量与保护量

沿用默认天花板：12 解题轮、18 模型请求、20 工具调用、3 核查轮、120000 累计 token 和原 deadline；测试可注入更小上限以确定性命中边界，不改生产默认值。

- 每轮本层仅 `begin_solver_turn()` 一次；不得用局部 `range(12)` 重开计数，忽略短路径／未来修正已消费的轮次。
- solver 请求与工具全部 `purpose="work"`。核查保护量保持原值或既有可信策略，不降低、不挪用、不为 Agent 提高总额度。核查轮次数在本任务应保持不变。
- 工具内模型／嵌入／视觉调用只由原执行器计量，本层不重复 reserve／confirm／settle；模型客户端也由任务 7 收口，本层不接管其预留凭据。
- 超限不再安排下一次操作；若最后一轮恰好合法产生候选，轮数“等于上限”不等于该候选必须撤回。已开始操作后的关闭／token 超额／期限仍优先，禁止返回成功。
- 升级后的真实余额、原 deadline、已耗轮次／请求／工具／token 和在途预留均不归零。测试必须实际申请超出剩余额度，被同一台账拒绝；不只比较 `is` 或打印快照。

## 八、终态、取消与迟到结果

本层统一优先级：**token_overdrawn → budget_closed → deadline_reached → run_binding_closed → run_binding_mismatch**。预算错误沿用 `RunBudgetError` 原类型／码，不包装成本层业务升级；其余本层固定码第一闸门给完整列表。

在入口、每个 await 返回后、错误翻译前、行动转发前、状态更新／工具后及候选／补问返回前复查。模型返回合法行动不能抵扣之后出现的终态；程序验证函数或证据读取期间关闭也必须拦截下一操作／结果。

总期限覆盖上下文、状态／策略快照、证据读取、工具／模型等待及本层串行等待。使用具有 `expired()` 证据的超时边界，区分本层期限与依赖自身提前抛出的 TimeoutError；不重新引入已修复的 wait_for 误分类。期限触发时先核对已有更高优先级终态，无更高终态才报告 deadline_reached。

外部取消：本层幂等关闭同一 budget，原样传播 CancelledError；未开始预留释放、已开始结算归原调用层／工具层。收口异常不覆盖取消，不回 candidate／clarification，不新增重试。特别覆盖下层尚在排队、尚未替本层关闭预算的取消。

本层关闭／取消后，受控替身即使迟到返回合法行动，也不得转发工具、提交工作状态或返回候选。本卡不承诺远端停止计算／不收费，不增加后台任务、跨进程恢复或新终态机。

## 九、第一审查闸门（只读，先停下）

报告八项：

1. 任务 9 两个实际提交、路径／分支／HEAD／gitlink、跟踪状态及保留日志；四新文件不存在，两旧文件无用户改动重叠。
2. 真实复用签名／守卫；工作状态替换／恢复、solver 资料冲突、工具观察／完整证据／技术失败分界，指出已核对行号。
3. 普通／升级入口、内部两结果、生命周期／一次启动、封闭错误码完整列表；schema／Prompt 版本与四行动唯一来源。
4. 首次 await 前冻结范围、严格重物化及局部安全序列化；真实 solver 客户端版本构造和两种启动例子，不读私有字段。
5. 逐轮反馈／状态／证据／Skill 装配、六文件最小变更；升级资料、初读题目与工作状态如何保留，不默认全部内容。
6. 每行动计量、核查保护、失败／重复错误表、终态／取消／资源所有权；固定错误能展示，正文不能展示。
7. 以下测试矩阵、两项反证的唯一锚点／可达路径／首失败断言／对照，以及每个新增导包用途和导入守卫方案。
8. 解释器／环境／完整命令／证据目录、非目标与已知限制，进度 9/18；零新文件／实现／暂存／付费调用。

停在第一闸门，批准后才创建文件、修改矩阵、实现或跑全量。接口草案、固定错误／反馈形状、恢复状态与重复键具体算法在此冻结，不自行提前扩权。

## 十、测试矩阵与两项强制反证

新测试零 Skip。核心闭环使用真实 `RunBudget`、`ReadOnlyToolExecutor`、`RunWorkingState`、`build_role_context()`、角色客户端和真实本地 Sympy；外部依赖用测试私有替身／回环 MockTransport，不连付费模型。

| 分组 | 必须覆盖 |
| --- | --- |
| 契约／Prompt | 四行动解析；混合／多工具／核查动作／未知字段／自由文本拒绝；单一 schema／版本；三模式实际消息不同但预算／发布门槛相同 |
| 正常入场 | auto／concise 合法 Agent；deep 无分类对象／零分类请求；simple／补问／未知或 str 子类模式／非 bool／篡改分类拒绝；有图 sufficient 与其余状态对照 |
| 冻结／展示 | 必要引用内层、原输入容器、返回行动 request／update／candidate 在屏障等待期被改动不污染；错误、repr／str、warnings、stdout／stderr／异常链的合成正文不泄漏 |
| 真实反馈因果 | calculate → 下一轮实际 SDK 消息读复算值 → 决策随两组不同真实结果改变；不是仅按调用序号返回脚本；状态更新后的值同样真的进入后续请求 |
| 一行动／串行 | 一个决策只能转发一个工具；工具未完成前下一模型请求为零；工具／状态后才能再决定；重复／并发启动不双跑，无 sleep 证明时序 |
| 上下文最小适配 | solver 显式资料 source／version 和正文进入真实装配，超预算不截断；classifier／checker 仍拒绝，solver 仍拒 candidate；画像／候选检索隔离、Pin 完整去重／必要历史不变 |
| 状态／证据 | 实际原子替换、2000／3000 边界、失败快照不变、坏／跨运行／未提供引用、Skill 不是事实；选中摘录／全文与容量对照，无自动摘要 |
| 工具／重复 | 首次确定性错误反馈、不同参数改法成功、同规范 JSON 键二次零转发；成功同键重放零物理执行；瞬时恢复≤2次、耗尽不叠加；无结果超时不当业务失败 |
| Skill／图片 | 真 load_skill 后下一轮看到版本和正文、最多两份、重复零额外计量；observe_image 原入口／工具内模型计量一次、过期或删除不越权、不覆盖初读 |
| 真升级接收 | SimpleWorkflow 实际升级、原有效题目含初读／澄清文本、资料／必要历史／Pin、合法复算与失败诊断、原 Skill、工作快照；无重算／重分类／新预算，错误候选不是事实 |
| 预算 | 每行动一轮、技术／格式恢复只增加物理请求、工具内模型不双计量、核查轮零增量／保护不挪用；小限额命中轮次／模型／工具／token／时间，最后合法轮可交候选 |
| 终态／取消／迟到 | 上下文／模型／工具／策略快照／证据／状态等待取消，预算关闭、在途收口、原异常；工具后／验证后／返回前各终态，假依赖吞取消迟到也零后续行动／结果 |
| 内部结束／所有权 | submit_candidate 只返回 not_checked，无 delta／checker 调用；clarification 无答案且不等用户；候选保留原资源供后续，关闭只释放本组件状态 |

两项必做反证：正常绿 → 唯一锚点改坏 → 行为红 → 按字节恢复／SHA 一致 → 复绿。

1. **反馈真的驱动下一轮**：只摘掉上一工具反馈进入下一次上下文的单一接线点，工具执行／登记不变。假 solver 的下一行动必须从实际收到的 SDK 消息读取真实结果后作出，不能从测试全局变量／脚本序号偷取结果。补丁后目标先断言工具确实执行且证据存在，再因下一请求缺实际反馈或不能据反馈产生正确行动转红；首失败不能是导入、schema 或 mock 意外异常。无工具首轮／直接合法候选对照保持绿。
2. **业务轮上限用原台账**：只摘掉本层唯一 `budget.begin_solver_turn()` 调用；设置小解题轮上限，而模型／工具／token 足够且未触保护。正常脚本超过可用轮才提出候选，基线只能发出可用轮数的物理请求并由 solver_turn_limit_reached 拒绝下一轮；补丁态确实多发请求。目标捕获结果／异常后**先断言物理请求数与原 solver_turns_started**，再检查错误，红在真实超额调用／未计轮次而非仅 DID NOT RAISE。最后合法轮候选对照保持绿。

另做真实升级余额与重复错误的行为用例：短路径先消费轮次／token 后，Agent 仅可使用剩余预算；同错误二次请求在 executor.execute 之前被挡，真实 verifier／embedding／下载计数不再增长。它们不是只比较引用或打印日志的空证明。

不成立的锚点／转红原因保留披露；锚点须恰命中一次，补丁需实际改变字节，备份按最终版本刷新。模块不存在的收集红灯与业务缺口红灯分别记录。

## 十一、实施顺序、验证与证据纪律

第一闸门获批后：

1. 测试先行：四行动／入口／串行／反馈行为，记录收集红灯与真实行为红灯；给旧 solver 资料矩阵做拒绝→接通的行为证据，其他角色对照不放宽。
2. 实现单一 schema／固定 Prompt、冻结输入、原状态／上下文／角色客户端和串行循环；先跑最小真实 calculate→反馈→内部候选闭环。
3. 接四行动、事实引用、策略／图片的原入口、失败分流／重复键与共享预算，不另造模型／工具重试。
4. 接任务 9 真实交接，完成实际余额／来源保留、终态／取消／迟到／展示安全；完成两项强反证。
5. 确认六文件纯 LF 且末尾 LF、冻结最终字节后，串行跑收集、聚焦、回归、Python 全量一次；此后任何行为／格式变化都重验受影响内容与最终全量。范围外红灯停下分析，不弱化断言求绿。

cwd：执行工作树 `starway-agent`。沿用既有主检出 venv，记录真实 `sys.executable`，不装包／建新环境。完整命令如下：

```powershell
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider --collect-only -q tests/test_dual_path_agent_loop.py tests/test_dual_path_agent_loop_prompt.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_agent_loop.py tests/test_dual_path_agent_loop_prompt.py tests/test_dual_path_context_builder.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_types.py tests/test_dual_path_usage.py tests/test_dual_path_budget.py tests/test_dual_path_tool_types.py tests/test_dual_path_tool_adapters.py tests/test_dual_path_tool_executor.py tests/test_dual_path_skills.py tests/test_dual_path_context_state.py tests/test_dual_path_model_config.py tests/test_dual_path_model_transport.py tests/test_dual_path_model_client.py tests/test_dual_path_classifier.py tests/test_dual_path_classifier_prompt.py tests/test_dual_path_simple_workflow.py tests/test_dual_path_simple_workflow_prompt.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider -q -rs
git diff --check
git diff --cached --check
```

每条独立检查 `$LASTEXITCODE`，非预期失败即停，收集必须非零命中；不预填数量。若执行器不允许 PowerShell，可使用同 cwd／解释器／环境／退出码的等价 bash 串行入口，不加执行策略绕过参数。

复用任务 0 已批准的测试进程环境链：假 API／DashScope／JWT、导入期 SQLite 内存、Redis db15、Runtime 只读 starway_test DSN；只当前进程，不载开发写库连接、不复制环境、不发真实请求。设置 `PYTHONDONTWRITEBYTECODE=1` 并使用 `-p no:cacheprovider`；不靠事后递归删除日志／缓存制造干净状态。

既有四条 Redis KEY／ADMIN_URL／跨语言 phase 条件 Skip 按实际逐条登记。本任务不机械播种、不授权 Redis／Go 写入，不跑 Go、race、迁移或对象存储集成；本任务新用例不允许借此 Skip。第三方 warning 和本层动态正文告警分开，后者不能以“预期 warning”接受。

建议证据目录 `D:\claude\config\jobs\6bb63194\tmp\t10\`，变量用 `TASK10_EVIDENCE_DIR`／`TASK10_PYTHON` 等专用名称；source 环境脚本后验证目标未被覆盖。日志每次新名 `t10_<阶段>_<轮次>.log`，不得覆写／删除／移动旧日志、app 日志、备份或记忆；记录当日 app 日志追加事实。哈希相等只证明恢复后的字节一致，不证明全过程只发生过已描述操作。

敏感扫描有正／负控制和六文件实扫，覆盖候选、补问、算式、工具参数、状态、资料／证据正文；误报逐条裁定，不放宽规则求绿。动态金丝雀另检查 warnings、stdout／stderr、异常链和本层默认展示，静态扫描不替代动态输出面证明。

## 十二、第二审查闸门、提交与完成定义

报告八项：

1. 任务 9 两个实际提交、身份、六文件逐项修改／导包用途／规模／获批偏差，solver 资料的最小矩阵变化与保留边界。
2. 真实输入／输出／错误码、四行动与版本唯一来源、循环顺序、反馈实际消息、状态／证据／Skill 装配；不宣称数学／语义已经核查通过。
3. 普通与真实升级接收、原题含初读／澄清文本、资料 source／version／必要来源、原预算／执行器／已耗额度与资源所有权，重复错误和真实剩余额度拒绝证据。
4. 每条命令的 cwd／解释器／退出码、收集／passed／failed／skipped／warnings、Skip 逐条原因；自身测试错误／产品缺陷／回归如实披露。
5. 两项反证锚点／目标／首失败／对照、改前后及还原 SHA、独立日志与复绿；取消／迟到真实屏障证据，不以日志存在代替行为。
6. 正／负敏感扫描、六文件实扫、动态四输出面金丝雀与固定错误正向对照；保留日志前后事实，无未授权记忆写入。
7. 六文件显式暂存清单／统计、两类空白检查、末尾 LF、索引＝工作树＝冻结字节，无未暂存跟踪差异；未提交、gitlink 未更新、未接线上。
8. 进度仍 9/18，任务 10 实现完成待验收，提交号留空；独立核查／修正／生产装配未实现，真实模型效果未验证。

仅 `git add -- <六个明确文件>`，不用 `git add .`／`-A`／通配符。报告与证据留仓库外，保留 app 日志不暂存。停在第二闸门，批准前不提交、不更新 gitlink、不进入任务 11。

批准后两步提交：

1. 子模块只提交六个获批文件。信息：`feat: 新增自主解题决策循环与升级接收（双路径任务10）`。
2. 核对子模块新完整 HEAD，根工作树只显式暂存并提交 `starway-agent` gitlink。信息：`chore: 更新双路径任务10子模块指针`。
3. 回报两个完整 40 位哈希、实际文件清单、指针相等与两仓库状态；不推送、不合并、不清理工作树。

两次提交成功后工程进度 **10/18 = 55.56%**。完成的是有界、可测试的内部解题循环及升级接收，不是未经核查即可发布答案，也不是双路径上线。下一张任务 11 才接独立核查与最多两次退回修正；真实验收题仍等工程完成后与用户一起找。
