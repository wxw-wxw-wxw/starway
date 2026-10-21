# Agent 双路径重构：执行卡片 07 — 任务 6：分角色上下文、临时状态与证据集合

> 状态：待第一审查闸门；本卡只授权任务 6，不是连续执行后续任务的许可。
>
> 日期：2026-10-08。目标：在隔离模块内实现可测试的角色输入装配与运行内状态，不接正式主线，不调用真实模型。
>
> 任务 5 第二闸门已批准；制卡时两次提交尚未落地。必须先完成下述前置提交，再开始任务 6 的只读闸门。工程开工进度应为 **5/18**，任务 6 暂存待审时仍为 5/18。

## 一、前置状态与执行纪律

| 项目 | 本次制卡核对事实 |
| --- | --- |
| 执行根工作树 | `D:\computer\project\.claude\worktrees\ai-image-task1`，分支 `ai-image-task1` |
| Python 子模块 | 上述目录下 `starway-agent`，分支 `ai-image-task2-vision-config` |
| 当前根 HEAD | `39a03b0c89e0ddfa27cd896fe5f78e2c9fb6e205`，任务 4 |
| 当前子模块 HEAD / gitlink | `ba887ed9589818a52f80a67102546dec737c9ed4`，任务 4，两者相同 |
| 任务 5 待提交内容 | 子模块六个获批文件，1969 insertions / 12 deletions；索引与工作树一致 |
| 保留项 | 三条未跟踪 `logs/app_2026-10-06.log`、`app_2026-10-07.log`、`app_2026-10-08.log`；不删除、移动或暂存 |
| 本卡保存位置 | 主检出 `starway-backend/docs/`，不因此把主检出或规划文档纳入实施提交 |

任务 5 提交顺序已获批准：子模块仅提交获批六文件，建议 `feat: 新增四类解题策略与按需加载（双路径任务5）`；随后根工作树核对子模块新 HEAD，仅暂存 gitlink，建议 `chore: 更新双路径任务5子模块指针`。执行前核对仍为已批准字节；如出现新差异，停止报告，不夹带任务 6。回报两个完整哈希及指针一致性，不预填提交号。

任务 6 开始前运行两端身份、最近提交、`git ls-files -s -- starway-agent`、`status --short --untracked-files=all`、未暂存与暂存差异核对。跟踪文件应无挂起改动；保留 app 日志不等于不准开工。主检出已有未跟踪规划文件，不顺手整理、提交或搬运。

规则：不 reset/clean/stash，不切分支或重建工作树；不安装依赖，不启动子代理，不写持久记忆；不复制 `.env` 或凭据；不写数据库、Redis、对象存储，不停止用户服务，不按进程名杀进程。仅当前卡片范围内实现，额外文件/权限/环境变更须先批准。无付费调用。

## 二、限定读取与当前可复用事实

按此顺序读取，不反复全文扫描旧报告：

1. 冻结设计 §6.2、§8、§9、§10.2、§15.1；完整执行方案只读任务 6 与测试/提交纪律。
2. 任务 5 卡片只读运行状态、资料边界、获批返工与提交出口；核对实际 `skills.py` 的独立版本、快照和容量签名，不改四份正文。
3. `agent/dual_path/types.py` 的 `WorkingUpdate`、`WorkingFact`、`AnswerCandidate`、证据编号/列表边界；`budget.py` 的 `snapshot()`、终态与剩余时间。
4. `tool_executor.py` 的构造、执行锁、`read_evidence()`、`aclose()`、`stats()`、Skill 状态；`tool_types.py` 的 `ToolEvidence`、`ToolSource`、`TrustedToolContext`。
5. `services/memory_context_builder.py` 的公开输入/输出与 `build_memory_context()`；只按需要追到近期完整轮次、Pin 身份去重、裁剪和物理窗口助手。
6. `services/token_budget.py` 的估算、`TokenBudgetPolicy`、`ContextBudgetExceeded`、`PinnedContextTooLarge`、`ensure_physical_window()`。
7. `agent/runtime_adapter.py` 的 `build_history_messages()`、`build_runtime_agent_state()`；`agent/vision_context.py` 的两个问题拼装函数；`runtime_context_repository.py` 只读 DTO，不读全部 SQL。
8. 对应既有上下文、Runtime 适配器、工具执行器测试及其导入面守卫；不扩大为旧工作流审计。

真实复用点：

- `ContextBuildRequest` 支持原题、完整轮次、Pin、画像、总览、检索候选、`tool_contexts`；`build_memory_context(request, policy)` 已实现主/旁路预算与去重，本轮只调用，不修改旧行为。
- `build_history_messages()` 已负责把紧凑历史视觉投影追加到用户消息，但输出仅 role/content。新适配必须保留原 Runtime 消息 id/version/sequence/status，不能丢掉身份后再做 Pin 去重。
- 当前初读分析和图片澄清三段问题已有纯拼装规则；复用它们，只注入一次，不重复追加 `runtime_vision_context`。
- 完整工具结果已在执行器 `_evidence` 中，以规范 JSON 字符串保存；`read_evidence()` 受原锁、预算、deadline 和关闭边界控制。不新建另一套完整结果仓库。
- Task 5 的策略是 `skill_guidance`，不是事实证据。新上下文要消费已加载快照，不绕过统一入口偷偷加载策略。

当前预算数字是代码默认值，不是本机环境实测值，也不是某个型号的已验证窗口。任务 7 才核对模型能力与角色配置；本轮测试显式传入策略。

## 三、精确文件白名单

所有路径相对子模块 `starway-agent/`：

| 文件 | 改动 |
| --- | --- |
| `agent/dual_path/context_state.py` | 新增：运行绑定、结构化工作状态、证据引用校验、冻结快照及释放 |
| `agent/dual_path/context_builder.py` | 新增：可信来源适配、角色选择、必要上下文、完整装配和预算检查 |
| `tests/test_dual_path_context_state.py` | 新增：状态、来源、原子更新、关闭/取消/隔离及容量测试 |
| `tests/test_dual_path_context_builder.py` | 新增：角色矩阵、Pin/视觉/历史保真、证据/Skill 去重及预算测试 |
| `agent/dual_path/tool_executor.py` | 最小增加可信只读接线接口，复用原证据和 Skill 状态，不重构执行/计量 |
| `tests/test_dual_path_tool_executor.py` | 接线/终态测试及必要的精确导入面守卫更新，保留安全意图 |

根工作树本任务仅更新子模块指针。不改 Go、协议、迁移、`.env`、依赖、画像/长期记忆服务、旧 `AgentState`、旧 Prompt/节点/工作流、`memory_context_builder.py`、`token_budget.py`、Runtime 仓储/执行器或任务 1～5 其他实现。确需扩展先列最小文件与具体理由，不能用动态导入或反射绕过守卫。

## 四、接口草案与运行绑定

以下名称/职责作为第一闸门草案；真实最终签名在闸门冻结，不能只照名字造第二套状态：

- `RunWorkingState`：持有可信运行绑定与当前结构化状态。建议构造入参包含可信 `run_id`、**原** `RunBudget`、**原** `ReadOnlyToolExecutor`。
- `WorkingStateSnapshot`：不可变值，含当前 facts/open_questions/method_adjustments、来源引用、完整渲染文本及本地估算；正文不进入 repr/错误/日志。
- `apply_update(update: WorkingUpdate)`：异步校验引用后原子替换当前结构化快照；`snapshot()` / `aclose()`：受终态保护的读取与幂等释放。
- `RoleContextRequest` / `RoleContextResult`、`build_role_context(...)`：角色、已校验的主线上下文、有效问题、必要条件、候选、工作快照、显式证据选择、已加载策略与显式 `TokenBudgetPolicy`。

新执行器接线建议：一个只读运行/预算绑定验证接口，以及在原锁与终态检查下返回冻结 Skill 快照的异步接口。`read_evidence()` 原样复用。只向可信编排暴露，不成为模型参数或新增工具；不公开可变 `_evidence` / `_records` / `_skill_state`，不交出整套身份或客户端。

必须验证 `run_id` 相同且预算是同一对象；同一编号但另一预算不能通过。工作状态只接管该执行器已有能力，不再次 claim Skill，不再构造工具执行器或预算。跨运行引用拒绝，编号形状合法不等于来自本运行。

输出冻结不能只靠类型注解或浅 frozen：内部消息采用不可变字段/元组；如提供 SDK 所需 list/dict 转换，每次返回新副本，外部修改不能污染后续请求。Pydantic 输入按当前字段独立重校验后深拷贝，不信任 `model_construct` / `model_copy(update=...)` 或事后变动。

## 五、结构化临时工作状态

复用 `WorkingUpdate` 的三类字段，不另存完整行动日志或推理链：事实/必要中间结果及证据编号、待解决问题、方法调整的简短原因。

1. 更新语义为**显式替换当前快照**，不是无限 append。原题、数值、单位、题面条件与初读结果另外作为只读必要输入保存，不能因工作状态替换而丢失。
2. facts 是模型提出的业务陈述；有证据编号只说明可追溯，不等于程序证明它正确。不能把用户画像、Skill 或模型自报当事实核查通过。
3. 校验全部引用来自当前执行器；未知/跨运行引用拒绝；`skill_guidance` 不能作为事实支持来源。无引用的模型陈述保持未证实含义，不补造来源。
4. 完整渲染估算目标 **2000**、硬上限 **3000** token。包含分节、编号、来源标签等实际发送内容；≤2000 为目标内，2000～3000 保留完整并给纯数字超软限指标，>3000 拒绝，旧快照逐字段不变。
5. 不用字符数冒充 token；不切字符串、不删除公式/单位、不只留下前几个 facts，不调用摘要模型自动压缩。超限由后续编排决定重写有效结构或结束，本轮不实现自动循环。
6. 所有校验/读取/编码/容量检查成功且最后运行检查通过后，一次同步提交；中间异常、超时、外部取消、关闭都不发布半快照。
7. 外层总 deadline 覆盖锁等待和引用读取。按 `asyncio.timeout(...).expired()` 区分本层到期与依赖提前抛出的裸 TimeoutError，沿用任务 3 的终态优先级，不把所有 TimeoutError 都改成 deadline。
8. 活跃更新被取消时关闭原共享预算并重抛取消；本地 `aclose()` 只释放本状态，不关闭共享客户端或预算。关闭期间在途读取晚到不得重新写入；完成的冻结旧副本不能“撤回”，但新读取/更新须拒绝。
9. 可使用本状态自己的更新锁保证原子性，但不能持有执行器原锁再递归调用 `read_evidence()` 造成死锁；不同运行无共享可变工作状态。

## 六、证据集合与按需读取

完整证据唯一权威存储仍是原执行器。新模块只持有有界引用/只读装配快照，不维护第二个长期或全局证据字典，不执行新工具、不重新检索或下载。

- 按显式选中的 evidence_id 读取；同编号稳定去重，保留选择顺序、来源及版本。不默认读取全部证据，不因“取不到”自动运行一次工具。
- 普通装配优先使用有界 excerpt，同时带 `excerpt_complete` / `omitted_items` 与来源；不能把不完整摘录标成完整。如果解题所需条件不在摘录内，由可信调用方显式选择读取**完整** payload，或拒绝当前装配，不能猜省略的内容。
- 完整 payload 读取后仍计入当前输入预算；超限整体拒绝，不自动退回摘录，也不截去数学条件。读取是运行内数据访问，不虚增工具/模型调用或假扣 token；真正请求计量由任务 7 完整输入预留与 usage 完成。
- 观察证据保留它自己的目标、观察与来源，不再把整份初读分析复制到每个观察片段；不得覆盖初读或历史投影。
- 来源 kind=skill / source_type=skill_guidance 必须转入方法资料通道，不包装成事实、verified 或“已核查”。同一 Skill 不能通过证据载荷和策略快照在一次输入中重复贴全文。
- 未选证据的正文不进入消息、repr、日志；未知引用错误仅含固定代码，不回显引用对应正文、payload 或原始异常。

## 七、分角色装配矩阵

本轮四种文本角色；读图角色已有独立输入，任务 7 再接模型客户端，不在这里复制视觉下载器。

| 角色 | 默认输入 | 禁止默认混入 |
| --- | --- | --- |
| `classifier` | 当前有效问题、当轮初读、程序声明的必要条件和理解指代所需完整近期轮次 | 候选、完整探索状态、工具全集、用户画像、全部长期记忆、四份 Skill 正文 |
| `simple_generator` | 有效问题、必要条件、必要完整历史/总览、完整 Pin、精简画像、显式资料与最多一份已加载 Skill | 其他运行数据、未加载策略、无关工具全集 |
| `solver` | 解题上下文、完整 Pin、当前工作快照、本步选中证据及最多两份已加载 Skill | 原始探索日志、未选择的完整证据全集 |
| `checker` | 原题与必要条件、候选、必要初读/历史/Pin和显式核查证据；可使用已加载 Skill 的对应核查清单 | 用户画像、解题者整份工作状态/方法探索、历史候选轨迹、把策略当证明 |

Pin 对简化生成和 solver 完整装配；classifier/checker 不默认带无关 Pin，但程序声明需要的 Pin 必须完整进入。不得用角色精简作为丢弃题目引用来源的理由。必要历史/摘要以可信选择显式声明，不由模型删去不利条件。

核查候选在本轮只是内部输入，不变成公开 delta；非 checker 请求不能携带/偷偷装入 candidate。核查清单由对应固定定义/版本获取，是方法提示、不新增 load_skill 调用；其余生成角色只装入已成功加载的正文，不装四份全集。

system_prompt 来自可信角色配置，本轮用固定测试提示，不实现完整解题/核查 Prompt。来源资料、图片文本、记忆、候选与工作陈述要有明确标签，不赋予工具权限或系统优先级。不凭文本过滤声称已解决全部提示注入。

## 八、保真、去重与预算装配

### 来源适配

- 输入是已经由 Runtime 权威校验的主线 DTO/请求，不发起第二次数据库查询，不创建旧可变 AgentState 作为新长期状态。
- 有效问题沿用 `build_vision_question` / `build_clarification_question` 或既有适配入口：纯文本原样保留；图片初读 JSON 一次；专用澄清原题+回答+本次分析一次。两种非充分状态不得装配为可解题输入，本轮只拒绝，不改现有三态流程。
- 历史内容复用 `build_history_messages()` 的唯一投影格式，同时保留原消息身份/状态和完整问答配对。不能把未完成/失败消息伪造成 completed，也不把完整历史分析、图片 URL/对象键/Base64 搬进普通上下文。
- Pin 按消息 id/version 去重，不按正文字符串相等去重。旧版的缺失版本兼容按现有助手规则，不自行改变；同 id 不同明确版本仍是不同来源。近期已带同版本 Pin 时不再追加；若该轮被淘汰，完整 Pin 单独保留。
- 总览继续尊重已有 coverage 范围。900/1200 是既有目标/上限，本轮不新造摘要任务或截断存储的摘要；不把无覆盖摘要声称为已覆盖必要条件。

### 预算

复用公开 `build_memory_context()`、估算器和物理窗口助手，在新模块外层做角色选择及必要性校验，不复制/修改旧选择算法或旧旁路行为。

- 默认近期最多5完整轮、软4000/硬5000；普通非Pin软14000/硬18000；实际 `TokenBudgetPolicy` 显式传入，测试用小边界策略。工作状态、候选、初读、选择证据、Skill、系统标签均属于非Pin输入。
- 必要问题/条件/候选/完整选中证据/所用策略不参与静默裁剪；可选资料和非必要完整历史按既有策略有序减量，不拆 user/assistant 配对。调用方标记为必要的历史来源若没有进入最终结果，必须明确拒绝，不能悄悄用未覆盖摘要顶替。
- 第一闸门说明如何与旧助手软裁剪协作：必要项在硬限内应尽量保留，不能故意先删必要来源再宣称成功；若复用接口确有阻碍，报告精确冲突，不擅改共享助手。
- Pin 不计普通裁剪额度，但消息中的真实Pin仍计完整物理输入和累计请求用量。只计一次，不能通过把非Pin字段假标成Pin绕过预算。
- 对**最终实际消息**重估（含每条消息封装开销），不能只把组件裸文本估算相加；总输入+输出预留必须严格小于物理窗口，等于也拒绝，沿用 `ensure_physical_window()` 的既有语义。
- 放不下必要非Pin内容时复用 `ContextBudgetExceeded`；物理窗口遇Pin过大沿用 `PinnedContextTooLarge`。本轮不自动启动用户补问，不压缩Pin，不换弱模型。
- 装配不预扣累计用量，不创建新的 RunBudget。返回完整估算与纯数字组件指标供任务7调用前预留；不要把本地估算写成供应商精确token。
- 角色选择后的最终状态检查必须在发布结果前；失败只返回稳定异常，不留下部分消息/缓存，不对外声明已核查通过。

## 九、第一审查闸门

先只读取证；不创建四个新文件、不修改白名单、不运行全量、不暂存。直接报告八项，可另存仓库外，但不能只给一个报告路径：

1. 任务5两个真实提交、两端身份/状态/gitlink、保留日志；工程5/18。
2. 六文件必要改动、新导包用途、旧导入守卫是否冲突；不绕守卫。
3. 上述状态/角色请求/结果/执行器接线的最终签名、同一运行与预算绑定、冻结方式。
4. 状态替换与证据校验顺序、3000硬限、关闭/取消/在途读晚到零提交、无死锁方案。
5. 四角色字段矩阵、必要性标记、checker隔离、策略与事实通道、全文/摘录区别。
6. Pin id/version保留、完整历史/投影/初读/澄清适配、旧助手复用与必要历史保留方案；软/硬/物理窗口的实际检测位置。
7. 测试矩阵、下述两项反证具体锚点与目标断言、完整命令和环境来源。
8. 范围偏差/阻碍、零代码修改/零付费；请求第一闸门批准。

需要生产签名变化或额外文件时停在此闸门。不要为先绿测试弱化必要条件、完整Pin、候选隔离或终态边界。

## 十、实施顺序与测试矩阵

批准后：先失败测试 → 最小可信只读接线 → 状态校验/原子更新/释放 → 来源适配 → 四角色装配 → 预算/去重 → 回归；不实现后续分类、解题循环、核查决定或生产入口。

| 组 | 必须证明的行为 |
| --- | --- |
| 绑定/不可变 | 错run、同run异预算拒绝；不同运行状态隔离；输入原地修改不影响已冻结状态；结果消息副本修改不污染后续装配 |
| 状态 | 2000目标、3000通过/3001拒绝（完整渲染估算）；非法/空更新、伪造字段、超限、错来源旧快照不变；替换不累积全轨迹；原题条件始终保留 |
| 生命周期 | 锁等待/引用读取受总deadline；依赖提前TimeoutError不冒充总deadline；外部取消原样传播；close幂等/不关共享资源；关闭后的晚到结果零提交 |
| 证据 | 正常读取原执行器真实登记项；未知/跨运行拒绝；只读选中项；全文/摘录标记不混淆；全文超限不退摘录；失败不调用工具重做；read不额外扣次数 |
| 角色 | 四角色各自正向字段；checker候选必需且不带画像/完整探索；classifier不带候选/Skill全集；已加载策略按版本，核查清单不等于事实证据 |
| 保真 | 公式、数值、单位、定义域、来源逐字符；初读一次、澄清三段一次、历史投影只追加用户消息；非充分拒绝；纯文字无视觉依赖 |
| Pin/轮次 | 同id同version一次、不同version不误删、同文异来源不误去重；Pin完整且不占普通裁剪额度；轮次成对、最多5轮；淘汰Pin轮后Pin仍单独完整保留 |
| 预算 | 普通软/硬界、工作状态和两份Skill真实计入、必要内容拒绝不截断；最终消息封装估算；物理窗口等于拒绝；Pin计物理/累计但装配不假扣共享预算 |
| 必要来源 | 可选旧轮可移除；声明必要的来源不能静默消失；摘要coverage不足不能顶替；正文超限不伪造成功 |
| 安全/兼容 | 合成敏感标记失败路径不进异常文案/repr/日志；服务端fetch_url、签名、密钥、图片Base64不混入普通资料；旧上下文、旁路、视觉及工具执行测试保持；没有后台摘要/真实模型调用 |

边界用可控估算夹具或构造合法文本测实际渲染值，不用字符数巧合充当token。时序用Event/屏障/可控时钟，无随机sleep。

安全扫描不是用户原题文本清洗器：不能因为用户正常正文含URL、字段名或特殊字符就删改问题。拦截的是不应装入普通消息的服务端访问元数据与敏感输出，不能以脱敏为由破坏题面条件。

仅两项强制行为反证：

1. 单点放宽工作状态3000硬限 → 3001更新的“旧快照未变/不发布超限状态”断言转红；3000正向对照保持绿。
2. 单点移除checker的角色隔离 → 带唯一画像/探索标记的真实最终messages断言转红；候选和必要证据正向对照仍绿。不能只靠错误文本或人为额外raise转红。

Pin去重/完整保留通过正常测试直接证明，不机械做第三套突变。临时补丁仅白名单、锚点恰命中一次、确有字节变化；备份/日志仓库外；还原逐字节核对并复跑目标。哈希一致只证明最终恢复，不证明过程中没有别的操作。

## 十一、测试环境与逐条命令

复用任务5已批准环境；已有venv、cwd为工作树子模块。新增测试只用内存/假依赖，不准备新DB夹具、Redis键、对象或进程。既有全量集成仍按批准矩阵执行。

仅测试进程加载：`PYTHONDONTWRITEBYTECODE=1`，旧导入配置 `DATABASE_URL=sqlite+aiosqlite:///:memory:`，Redis独立db15，API/DashScope/JWT使用前序固定假值。Runtime PG三个变量复用已批准的只读starway_test DSN，只在进程环境，不回显、不复制。SQLite不是Runtime PG替代；缺值或服务失败报告，不擅改权限或转开发库。

```powershell
Set-Location -LiteralPath "D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent"
$task6Python = "D:\computer\project\starway-agent\.venv\Scripts\python.exe"

& $task6Python -m pytest -p no:cacheprovider --collect-only -q tests/test_dual_path_context_state.py tests/test_dual_path_context_builder.py
if ($LASTEXITCODE -ne 0) { throw "任务6新测试收集失败" }

& $task6Python -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_context_state.py tests/test_dual_path_context_builder.py tests/test_dual_path_tool_executor.py
if ($LASTEXITCODE -ne 0) { throw "任务6状态、角色或工具接线聚焦失败" }

& $task6Python -m pytest -p no:cacheprovider -q -rs tests/test_memory_context_builder.py tests/test_token_budget.py tests/test_runtime_adapter.py tests/test_dual_path_skills.py tests/test_dual_path_types.py tests/test_dual_path_budget.py
if ($LASTEXITCODE -ne 0) { throw "任务6上下文、视觉、策略或共享预算回归失败" }

& $task6Python -m pytest -p no:cacheprovider -q -rs
if ($LASTEXITCODE -ne 0) { throw "任务6Python全量回归失败" }
```

PowerShell受限时可用等价bash；每条命令立即检查退出码，前一失败立即停，后续成功不能掩盖失败。新文件collect必须非零；聚焦/回归0FAIL、0Skip。全量每个Skip逐项解释；前序四条Redis条件Skip可如实保留，不为本任务机械播种，不把新增必做用例跳过。

省重复消耗：先聚焦修复、回归、两项反证并恢复；最终代码/测试冻结后完整Python套件一次。后续字节再变，重跑受影响聚焦/回归及全量，不以旧结果代替。只更新根gitlink不跑Go、race、迁移；不虚报执行。静态/编译使用已有工具，不安装linter。

证据用仓库外 `D:\claude\config\jobs\6bb63194\tmp\t6\logs`，变量 `TASK6_EVIDENCE_DIR`，source旧环境脚本后核对未覆盖，不用 `HERE`。独立新日志名；保留先红后绿、失败和反证记录，不删除/移动app日志或全局缓存，不主动写持久记忆。

## 十二、第二闸门、暂存与提交

敏感扫描须有合成正控制及干净负控制；对最终六文件和本轮日志扫描，命中逐项定性，不输出真实秘密。确认只改白名单，然后子模块显式暂存：

```powershell
git add -- agent/dual_path/context_state.py agent/dual_path/context_builder.py tests/test_dual_path_context_state.py tests/test_dual_path_context_builder.py agent/dual_path/tool_executor.py tests/test_dual_path_tool_executor.py
if ($LASTEXITCODE -ne 0) { throw "任务6精确暂存失败" }
git diff --cached --name-only
git diff --cached --stat
git diff --cached --check
if ($LASTEXITCODE -ne 0) { throw "任务6暂存空白检查失败" }
git diff --name-only
git -c core.quotePath=false status --short --untracked-files=all
```

逐文件核对索引blob等于最终验证工作树字节。根gitlink此时不暂存、不更新。第二闸门报告八项：

1. 前置提交/身份、六文件变化/规模/新增导包及获批偏差。
2. 同run同预算、无第二证据仓库、冻结/原子替换/关闭释放的实现证据。
3. 四角色实际字段、checker隔离、Skill方法边界和选中证据/全文策略。
4. 完整Pin及id/version去重、历史/投影/初读/澄清一次、必要来源保留证据。
5. 状态/普通/物理三种预算边界、实际消息估算、失败不截断、不假扣计数。
6. 完整命令/cwd/退出码/计数/每项Skip、先红后绿与两项反证还原；出现回归如实说明。
7. 索引与验证字节一致、敏感控制项、日志保留、无模型/DB写入/Go/协议/生产装配变更。
8. 进度仍5/18、提交号留空、任务6实现完成待审；真实模型效果未验证。

随后停止等批准：不提交、不推送、不更新gitlink、不进入任务7、不合并/清理工作树。

获批后先子模块仅提交六个实际获批文件，建议 `feat: 新增分角色上下文与运行内工作状态（双路径任务6）`；再核对子模块新完整HEAD，根工作树仅显式暂存starway-agent指针，建议 `chore: 更新双路径任务6子模块指针`。回报两项完整SHA、文件清单、指针相等及两仓库状态，保留日志单列。

两次提交完成后工程 **6/18**。退出条件是受控角色上下文、临时状态、证据选择和预算保真能力通过审查，不代表分类器、模型调用、Agent循环、独立核查或生产接线已完成。下一张为任务7“分角色模型客户端与配置”，另行制卡。
