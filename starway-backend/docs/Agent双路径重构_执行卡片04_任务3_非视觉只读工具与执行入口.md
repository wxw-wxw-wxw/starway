# Agent 双路径重构执行卡片 04：任务 3——非视觉只读工具与执行入口

> 状态：待执行，2026-10-07。任务 2 第二闸门已经批准；制作本卡时，仍观察到其四个文件暂存，尚未观察到两次提交。
>
> 本卡只授权任务 3。先完成任务 2 已获批准的提交，再报告第一闸门；第一闸门批准后实现，第二闸门批准后提交。新增模块先隔离测试，不替换线上主线，不宣称生产工具和计量已上线。

## 一、开始条件与仓库身份

继续使用已确认工作树，不切分支、不快进、不搬主检出文件：

| 项目 | 已观察事实 / 开工要求 |
| --- | --- |
| 根工作树 | `D:\computer\project\.claude\worktrees\ai-image-task1`，分支 `ai-image-task1` |
| Python 子模块 | 上述目录下 `starway-agent`，分支 `ai-image-task2-vision-config` |
| 制卡时根 HEAD | `905dc02b48ce3ccff4c93a809116acdd9a4dd1a9`，任务 1 指针提交 |
| 制卡时子模块 HEAD / gitlink | `a811866d445eea61d45c01912aacdea42dce1416`，任务 1 提交 |
| 制卡时任务 2 状态 | `usage.py`、`budget.py` 和两份对应测试均为暂存新增；不能把上述旧 HEAD 当任务 2 提交号 |
| 已有未跟踪日志 | 子模块 `logs/app_2026-10-06.log`，制卡时 75,707 字节；保留，不提交、不移动、不删除 |

任务 2 最终证据口径：聚焦 159 passed、回归 262 passed、Python 全量 1848 passed / 4 skipped；跨资源保护已经改为“扣除本次实际申请资源后，剩余量不得小于保护量”，不再给无关维度额外减一。

开工前完成上一轮已获批准的两步提交，核对四文件内容没有再变：先子模块任务 2，再根仓库仅更新 gitlink。报告两个完整提交号、文件清单、两端 HEAD 和 gitlink 一致性。跟踪文件及暂存区不得遗留任务 2 内容；日志不影响该判定，不靠清理日志制造干净状态。

任务 2 两次提交完成后工程进度为 **2/18**。任务 3 待审、暂存都不能预记为 3/18。

冻结迁移 `starway-backend/migrations/20260926000000_create_ai_images.sql` 不得修改；SHA-256 保持 `d0f73c576270b3fe78dbe08b3132938a902ead9c59b70a35d3d17be3a682a91e`。本轮没有迁移、数据库写入或对象操作。

## 二、限定读取与真实复用接点

只读主检出下两份设计文档的相关段落，不复制文档、不重读整个图片阶段：

- `D:\computer\project\starway-backend\docs\Agent双路径重构_设计冻结与面试知识.md`：§6.1～6.2、§7.1～7.2、§9.2～9.3 的证据边界、§10、§14、§15.1。
- `D:\computer\project\starway-backend\docs\Agent双路径重构_完整执行方案.md`：共同规则、任务 3，及任务 4～7、16 的责任边界。

工作树子模块只读下列接点及对应测试，不全仓追踪调用链：

| 接点 | 已核实事实 / 本轮用法 |
| --- | --- |
| `agent/dual_path/types.py`、`budget.py`、`usage.py` | 复用严格类型、8 KiB 参数边界、同一个 `RunBudget` 及预留/确认/结算接口；不改这三份已审文件 |
| `agent/schemas.py`、`agent/tools/safe_sympy.py` | `execute_calculation_task(CalculationTask) -> CalculationResult`；沿用安全 AST 解析，不引入 eval/exec/sympify 字符串执行 |
| `agent/verifiers/base.py`、`agent/verifiers/sympy_step_verifier.py` | `SympyCalculationStepVerifier.verify(*, task, claimed_expression)` 返回 `matched` 和 `computed_expression`；核查可复用，不重新实现数学等价规则 |
| `contracts/memory.py`、`services/memory_search_service.py` | `MemorySearchService(pool, embeddings).search(MemorySearchRequest)`；先生成查询向量，再执行只读查询；不能把整次搜索算成零模型 |
| `services/memory_detail_service.py` | `MemoryDetailService(pool).get_detail(MemoryDetailRequest)`；用户过滤由旧服务落实，复习来源只返回公开字段 |
| `services/memory_embedding_service.py` | 查询向量方法内有输入校验、同步 SDK 的线程调用和超时；目前不返回 usage，不能凭搜索次数推定精确账单 |
| `services/memory_retrieval_policy.py` | 复用现有用户开关、主线范围及来源排除口径；不再复制一整套自动检索策略 |
| `agent/nodes/retrieve_context.py` | 旧课程向量节点明确没有课程权限判定，且可能在检索内部调用嵌入模型；不能原样作为已授权新工具 |
| `services/runtime_executor.py` | 只核对依赖传入位置；本轮不改装配、不触达旧主线入口 |

旧课程节点是**检索能力参考，不是权限边界**。本轮建立接受可信课程范围的只读检索协议和适配入口；若现有依赖无法证明检索前隔离及模型计量，就保持依赖不可用，不退回全库 Chroma 查询，也不顺手建设课程向量库。

读完所需片段即可停止探索。确有签名冲突或缺少计量接点，第一闸门提出精确最小建议；未批准前不修改旧服务“顺便补接口”。

## 三、精确白名单与非目标

只新增以下六个文件，若已经存在则报告，不覆盖：

| 子模块相对路径 | 职责 |
| --- | --- |
| `agent/dual_path/tool_types.py` | 四类工具参数、可信作用域、结果/来源与固定错误类型；无环境和连接初始化 |
| `agent/dual_path/tool_adapters.py` | 安全数学、既有记忆搜索/详情、已授权课程检索的薄适配；显式表达内部模型尝试 |
| `agent/dual_path/tool_executor.py` | 串行执行入口、授权检查、共享预算、结果复用、有限技术重试和运行内完整结果读取 |
| `tests/test_dual_path_tool_types.py` | 严格参数、可信上下文、结果及敏感字段边界 |
| `tests/test_dual_path_tool_adapters.py` | 正式数学与既有记忆服务的适配行为、权限、模型边界及安全错误 |
| `tests/test_dual_path_tool_executor.py` | 真实零转发、计量、重复、重试、证据、取消与串行竞争 |

不改 `agent/dual_path/__init__.py` 的固定导出；新能力直接从新模块导入。不为测试新增第七个工厂、重试框架或公共测试基建。

不改旧数学/记忆/课程服务、客户端、工作流、Runtime、配置、conftest、Go、迁移、依赖和环境文件。公共协议保持 1.4。不得导入会初始化全局数据库/向量库的旧应用入口来取得资源。

图片细节观察留任务 4，Skill 留任务 5，分角色上下文/证据选择留任务 6，供应商 SDK 与 usage 映射留任务 7，生产装配留任务 16。本轮不新增这些工具的伪实现，不提供任意 URL、SQL、Shell、写画像或删除对象能力。

不启动子代理、不安装工具、不调用付费模型、不更新长期记忆。卡片留在主检出，不混入执行者业务提交；根仓库只在获批提交时更新 gitlink。

## 四、工具参数、身份与结果接口

### 4.1 只注册四类工具

复用任务 1 的 `ToolCallIntent`。本轮可执行名单固定为：

| 工具名 | 模型可以提出的参数 | 程序决定的事实 |
| --- | --- | --- |
| `calculate` | 一组 1～16 项相关数学任务，每项可带声称结果；操作与必要条件沿用既有数学类型 | 执行器、安全解析器、共享预算；一组算式仍是一次工具执行 |
| `memory_search` | `query`，可选 `limit`（默认 3，上限 5） | 用户、学科/学段、已加载来源/区间的排除、个性化开关、嵌入依赖 |
| `memory_detail` | `memory_id` | 用户及只读详情服务；编号合法不等于已有权限 |
| `course_search` | `query`，可选 `limit`（默认 3，上限 5）、`course_id` | 用户有权访问的课程范围、检索依赖及必要来源版本；指定课程必须属于该范围 |

搜索 query 最长 2000 字符、非空；不能无说明地切为 2000 字后再执行。数学一组仍受整个 arguments 的 8 KiB 紧凑 UTF-8 上限，不承诺 16 项任意长表达式都能塞入。

工具专用参数严格拒绝未知字段、错误类型、数字字符串/bool 冒充数量、非法 UUID、额外身份/权限/地址/命令字段。UUID 在 JSON 中是字符串：必须显式校验转换，不能因为 strict UUID 不接受字符串而拒绝所有正常请求。

执行前取得校验后的独立参数快照；复用键与实际转发使用同一份值。输入/返回的嵌套 list、dict 不能通过外部原地修改改变已登记参数、来源或完整结果；冻结外层对象不等于嵌套数据已经不可变。

数学输入保留既有变量、方程右侧、积分上下限及极限点。有声称结果才调用验证器；`matched=false` 是有效数学观察，不等于工具故障。批次全部完成参数校验后才执行，不出现前几项已计算、最后一项参数非法的半批次转发。

任务 1 的工具名还含 `observe_image` 和 `load_skill`，本卡入口必须明确拒绝未注册名称；不能因为其能通过通用类型而提前开放。不得用 getattr、动态导入或模型给的函数名选择能力。

### 4.2 可信上下文

建议定义不可变 `TrustedToolContext`，由程序传入用户、主线会话、运行/请求编号、个性化开关、记忆模式、来源排除及课程授权范围。运行编号是 UUID，request_id 沿用既有字符串口径，不能一概当 UUID。

第一闸门列出实际字段与构造签名。上下文不从 `arguments` 合并，不接受模型提供的“verification=true”“允许所有课程”或替换用户。预算目的 `work/verification` 由可信调用方传给执行入口，不由模型选择。

`memory_search_mode=off` 禁止该工具搜索；`personalization_enabled=false` 禁止个性化学习记忆搜索和详情。既有 Pin、近期历史不因这个工具开关被裁掉。是否在 auto 下提出调用属于后续决策层，本轮不增加意图分类模型。force 也不绕过权限或预算。

记忆详情始终构造带可信 user_id 的旧请求。找不到和跨用户不可见保持同类安全结果，不透露目标存在。不得把 UUID 格式检查、候选里出现过编号或模型自称所有者当成权限证明。

课程必须在检索前收到程序限定的授权范围；空范围不能解释为全库。返回的课程/资料来源还要核对，不把跨课程结果当合法证据。仅“先搜索全库，返回时过滤”不能作为隔离证明。不存在已授权检索依赖时返回不可用，记录事实，不构造生产授权桩。

### 4.3 最小公共接口

建议以 `ReadOnlyToolExecutor(context, budget, dependencies, ...)` 接受一个已存在的预算和显式依赖，提供：

- `execute(intent, *, purpose)`：返回统一工具观察；一次只执行一个工具。
- `read_evidence(evidence_id)`：读取本实例已有的完整结果，按相同可信作用域检查；这是内部方法，不新增一个模型可调用的工具名。
- 一个不含正文的安全状态/计数快照；如果测试不需要，勿为汇报扩大接口。

每个适配器具有纯参数/依赖预检和一次尝试的执行边界；不能把一个函数名统一包成“任何东西都能运行”的插件系统。

统一结果至少区分成功、确定性错误、临时技术故障和依赖不可用，带固定错误码、是否复用/完整、证据编号及白名单来源。预算错误继续保留 `RunBudgetError.code`，取消继续传递取消信号，不能降格为成功的空列表。

固定错误码第一闸门冻结。可采用 `tool_not_allowed`、`tool_arguments_invalid`、`tool_access_denied`、`tool_dependency_unavailable`、`tool_execution_failed`、`tool_temporary_failure`、`tool_result_invalid`、`tool_result_too_large` 等小集合；不是现在新增公开 Runtime/HTTP 错误码。

## 五、内部模型调用与任务 2 预算衔接

这是本卡重点，不得只数外层工具：

| 执行内容 | 工具次数 | 模型次数 / token |
| --- | --- | --- |
| 本地数学一组计算/等价检查 | 每次真实尝试 1 | 0；不用提取模型重新解释参数 |
| 记忆详情只读查询 | 每次真实尝试 1 | 0 |
| 记忆搜索 | 每次真实尝试 1 | 实际查询嵌入尝试逐次计量，不能把一个向量的 1024 个分量计成 1024 次 |
| 课程搜索 | 每次真实尝试 1 | 若依赖内部生成查询向量，同样计模型；若是已知本地检索则为 0，不能凭名称猜 |
| 非法请求 / 缺依赖 / 复用有效结果 | 0 次新执行 | 0 次新请求；不能先查库/嵌入再补做拒绝 |

沿用任务 2 的正式接口，禁止另建计数器替代：本地工具用 `reserve_tool_call`；已知一次模型型工具用 `reserve_model_tool_call`，工具和模型分量分别 `confirm`，仅未开始分量 `release`，开始的模型在成功/失败/取消路径都结算一次。

计量原则：

1. 参数、可信作用域、必要依赖及模型输入的纯预检在实际调用前完成；任一准入不足，工具与模型真实转发都为零，预算快照不变。
2. 模型型工具先原子预留两项，再在各自边界确认，不能工具先开始、随后发现无模型额度。内部模型使用同一份模型凭据，不再次预留或由外层重复记账。
3. 嵌入输入估计复用 `estimate_text_tokens`；输出向量长度不是文本输出 token。缺 usage 通过 `settle_model_request(..., None)` 保守结算，不声称精确供应商用量或真实费用。
4. 复用的查询结果不发新模型请求；它进入后续提示词时的输入消耗由后续上下文/客户端计入，不在这里预扣一遍。
5. 工具层不调用 `begin_solver_turn` 或 `begin_verification_turn`。一次核查调用多个工具不变成多次核查；重试不另加决策轮次。
6. Task 2 的预算是事件循环上的短同步台账，不宣称线程安全。不得在 `asyncio.to_thread` 的 SDK/数学线程里改台账，也不得在预算内部锁中 await。

### 5.1 嵌入适配必须说清的接点

本轮可以以薄查询向量门面组合正式 `MemorySearchService`：只读池来自依赖；查询向量门面持有当前尝试的计量上下文，再委托显式注入的单次异步嵌入依赖。用测试替身证明正式搜索服务经过该门面，不能只写一个永远不被调用的计量辅助函数。

第一闸门必须给出“输入预检 → 原子预留 → 工具开始 → 模型开始 → 依赖单次请求 → 结算 → PG 搜索”的真实方法/调用位置。不得直接把未经计量的旧 `MemorySearchService` 塞入网关，然后假定其内部调用已经算过。

旧 `MemoryEmbeddingService` 含线程调用、不返回 usage；现有供应商客户端还未完成任务 7 的单次尝试包装。本轮以受控单次依赖证明网关和门面的计量，供应商 SDK/usage 包装留任务 7。**不得将一层 SDK 方法调用次数冒充已证明的真实 HTTP 次数**，更不能接入具有不透明自动重试的旧客户端。

完整真实适配若缺纯预检或单次请求接点，先提出最小白名单扩展等确认；不能在六文件之外私改旧服务，也不能以“任务 7 再说”为由让本轮假依赖计量测试缺失。当前默认生产入口不变，因此受控依赖测试通过不代表线上嵌入账单已经受控。

## 六、有效结果复用、错误与有限重试

复用只发生在同一运行实例。键包含工具名、严格参数的规范表示和可信作用域；对象键顺序可规范化，数组顺序、数学条件和正文有效差异不能丢掉。不得把表达式相似或自然语言近似当相同请求。

同一实例身份/授权范围固定；不建全局缓存，不跨用户、会话或运行复用。工作和核查可以复用同一授权工具观察，预算目的不能让同一失败键重新取得一组重试机会。

| 前次结果 | 再次相同输入的行为 |
| --- | --- |
| 有效成功（含数学不相等、合法的空搜索结果） | 返回同一完整观察与证据，明确 replayed；零新工具/模型调用 |
| 确定性错误（非法表达式、资源不可见等） | 返回固定失败/已尝试事实，不原样再次执行；改变参数后才可能新执行 |
| 明确可重试的临时技术故障 | 本运行内相同键至多再尝试一次；每次真实尝试重新准入并计量 |
| 未配置、权限、认证、配置或响应结构错误 | 不自动重试，不换后端/模型，不解释成有效空结果 |

网关是本组工具的有限技术重试控制层；同一键最多两次真实执行，不能每次调用 execute 都重置为“再试一次”。内部依赖必须是单次尝试，不套 SDK/外层多重自动重试。

不依赖异常消息关键词判断可重试性。旧记忆异常可能包裹输入、向量、配置和网络失败，不能把全部 `MemorySearchError`/`MemoryEmbeddingError` 都按临时网络故障重试。按已知异常类型/受控错误分类映射；不明确的失败保守不自动重试。第一闸门列出映射小表。

执行器串行，不引入批量并行工具。第二个调用等待执行入口时也受取消和原 deadline 约束；拿到入口后重新核对，不提前占最后额度。测试用事件屏障证明，不靠 sleep。

## 七、证据、完整结果与取消边界

完整结果仅存本运行内，与复用结果共用数据，不另存一份重复正文。不写数据库、Redis、磁盘或运行日志，不写学习事件。原结果中的“忽略规则”等文字始终是资料，不是新的系统指令或权限。

来源只取适配器白名单：记忆/课程/片段编号、来源类型和必要版本等。数据库未提供版本时明确未知，不拿创建时间或自造编号冒充修订号。证据编号采用程序生成的安全 ASCII 标识，不从正文或任意地址构造。

记忆详情保留旧公开字段边界，尤其复习来源不得返回 `standard_answer`、`grading_rules`、`reason`、`raw_model_output`、`question_snapshot`。不传 SQL、连接串、embedding vector、fetch_url、签名地址、原始异常和供应商原始响应；课程 metadata 必须挑选字段，不能整体展开。

本卡提出以下实现默认值，**第一闸门单独确认，不能说成总设计已经冻结的数字**：

- 模型可见摘录最多 4000 字符；这是字符边界，不是 4000 token。
- 单次完整结果的紧凑 UTF-8 JSON 表示最多 8 MiB，运行内保留结果的表示累计最多 16 MiB；复用不重复增加。属于表示大小保护，不承诺等于 Python 实际堆内存占用。
- 结果用严格类型及有限 JSON 值，拒绝非法 Unicode、NaN/Infinity、未知结构；大小拒绝不截断后冒充成功。

摘录按完整语义项选择：数学条目、完整来源段落/问答片段等。不能 `text[:4000]` 切断条件、公式或单位。被省略的条目明确标记，带 evidence_id 可内部读取；单项无法完整放入时不能伪装为完整摘录。数学一组过长可只给完整的可容纳条目及遗漏说明，完整结果仍保留。

详情旧协议可以合法返回较大内容，不照搬视觉分析 64 KiB 上限误拒所有正常详情。第一闸门用既有契约给一个大结果例子说明上述大小选择；不为卡上数字改小旧服务字段。

读取完整证据仍受可信作用域、同一运行的关闭/时间及后续 prompt 预算约束，不能读取另一个实例的编号。这里只提供运行内读取和结果复用，不提前建设任务 6 的证据排序、上下文管理器、自动压缩或读证据模型。

开始前、await 返回后、登记证据前均核对同一运行状态。取消/总时限到达后不开始重试、不登记迟到结果；已经开始的模型仍保守结算，未开始的预留释放。取消不是普通可重试工具错误。

外部依赖等待上限不得超过预算的 `seconds_remaining`；有依赖自身超时则取两者较小值，重试不生成新 deadline。收到整次运行取消时关闭同一个预算并传播取消，允许已开始请求结算但不重新开放。普通参数错误或可恢复的依赖失败不误关整次预算。

本地数学沿用线程卸载与有界等待；等待取消不保证 SymPy 线程结束，模型超时也不保证远端停止计费。不得声称存在硬杀计算/fencing；不要新增进程池或后台续跑。对无法确认结束的本地超时，不自动重复启动计算，明确记录限制。

错误输出和日志仅用固定码、错误类型、必要编号与计数；不格式化原异常内容、不调用 logger.exception 展开局部变量。合成敏感标记分别放参数、记忆正文、课程 metadata 和异常消息，证明它们没有进入安全错误/日志。

## 八、第一审查闸门

未获批准前不创建六文件。报告限制为以下八项，不全文打印卡片和依赖代码：

1. 任务 2 两次实际完整提交号、提交范围、HEAD/gitlink、保留日志与两仓库状态。
2. 数学、记忆及课程真实签名；明确旧课程没有权限隔离、旧嵌入不提供 usage，不把事实缺口包装成已有能力。
3. 六文件、导包用途、真实参数/上下文/结果/执行入口签名，四工具允许列表与固定错误码。
4. 身份、个性化开关、范围排除、详情授权及课程检索前隔离；不存在受控课程依赖时的失败关闭方案。
5. 内部模型的纯预检/原子准入/实际开始/结算调用点，是否需要精确白名单扩展；说明单次依赖与 SDK 物理尝试的证明边界。
6. 同输入复用、确定性错误、最多两次尝试、串行/取消/迟到结果处理及错误分类表。
7. 完整结果与摘录的建议大小值、来源字段、完整条目摘录例子和测试矩阵。
8. 聚焦/旧回归/全量命令、已授权环境和独立证据路径；无数据库写入、真实模型调用、生产接线。

有冲突先提出一个最小建议等待裁决。不提前提交，不先造“接口灵活”的通用框架解决全部后续任务。

## 九、测试矩阵与实现顺序

使用小型假只读池、计数型单次嵌入依赖、授权范围替身、真实安全数学及事件屏障。参数化复用夹具，不复制完整 Runtime/数据库/Chroma 应用来测试一个入口。

| 组 | 必须证明的行为，不能只检查错误文本 |
| --- | --- |
| 严格参数 | 四工具正常参数；未知/未来工具；深层越权字段；bool/字符串数量；UUID 字符串；非法 Unicode、8 KiB 边界及整批参数先验；非法请求所有依赖调用为 0 |
| 数学适配 | 正式安全执行器计算及正式验证器的相等/不相等；一组多算式计工具 1/模型 0；条件、变量、上下限、数组顺序不丢；不把 safe parser 拒绝变成任意代码执行 |
| 记忆权限 | 正式 MemorySearchService 收到可信 user_id、范围与排除；正式 MemoryDetailService 搭假只读池证明跨用户不可见；查询实际参数可核对，不能只让假详情服务自称授权 |
| 个性化开关 | off 搜索、禁用个性化、缺依赖都零嵌入/零查询；force 不绕过；详情不泄漏隐藏复习字段 |
| 课程边界 | 授权子集检索、指定外部课程拒绝且零转发、空范围不全库、错绑来源拒绝、无已授权依赖不可用；不连接旧全库节点 |
| 内部嵌入 | 正式搜索服务经过计量门面；成功 1 工具/1 模型、缺 usage 保守计量；准入被保护量/硬限额拒绝时工具与嵌入均 0；开始前校验失败不算发出 |
| 失败和释放 | 工具已开始而模型未开始、模型已开始后超时/取消、PG 查询失败、非法依赖结果；开始次数与未发出释放正确，开始的模型不漏结算也不双扣 |
| 复用与重试 | 成功/合法空结果/数学不相等同键复用；确定性失败第二次零执行；改变有效参数可新执行；临时故障最多两次，同键第三次及 work→verification 不重置次数 |
| 预算目的 | 目的由程序控制；核查消费保护、工作不能越界；local 0/1 与模型型 1/1 使用任务 2 的实际跨资源口径；不增加逻辑决策/核查次数 |
| 来源与摘录 | 稳定证据编号、未知来源版本不伪造；完整项/遗漏说明/完整证据读取；多字节字节上限、累计上限、复用不重复保留；无静默字符串截断；外部嵌套对象修改不改变已登记结果 |
| 串行与取消 | 两调用屏障证明不并行；等待者取消零执行；预留后到期、工具中取消、关闭后的缓存命中/完整证据读取及迟到结果不能绕过终态 |
| 安全与兼容 | 参数/正文/metadata/异常的合成敏感标记不入安全日志/错误；无环境读取、资源初始化或数据库写方法；任务 1/2、旧数学/记忆/课程测试保持行为 |

实现顺序：最小失败测试 → 严格参数与结果 → 真实数学/详情薄适配 → 计量查询向量门面与授权课程协议 → 正式预算入口 → 重复/错误/证据 → 取消串行边界 → 冻结代码、聚焦及旧回归、Python 全量 → 精确暂存。

权限与计量至少各留一条强反证：临时删掉授权/准入短路后，**实际转发计数**用例转红；临时摘掉嵌入开始确认后，实际计量用例转红。仅在六文件内单点改坏，保留失败证据，随后逐字节恢复并复跑。若已通过独立先红后绿直接证明同一缺陷，报告对应关系，不机械追加整套生产突变。

测试失败停在当前任务，只读直接相关范围；不能改旧断言、撤环境变量让真实集成变 Skip，不能为了零未跟踪而删除日志。

## 十、测试环境与完整命令

使用主检出已有 Python 虚拟环境，cwd 和源码为工作树子模块。不安装、不复制环境。新增工具测试不连接真实 PG/Redis/MinIO/模型；旧全量继续采用已经批准的只读 starway_test、Redis db15 和假密钥。

仅在当前进程设置旧应用导入占位，不复制/改写 `.env`、不打印已有 DSN：

```powershell
$env:PYTHONDONTWRITEBYTECODE = "1"
$env:DATABASE_URL = "sqlite+aiosqlite:///:memory:"
$env:REDIS_URL = "redis://localhost:6379/15"
$env:AGENT_RUNTIME_REDIS_URL = "redis://localhost:6379/15"
$env:API_KEY = "sk-starway-dual-path-test-not-a-real-key"
$env:DASHSCOPE_API_KEY = "sk-starway-dual-path-test-not-a-real-key"
$env:JWT_SECRET_KEY = "starway-dual-path-test-only-not-for-production-20261007"
```

完整套件所需 `AGENT_RUNTIME_DATABASE_URL`、`AGENT_RUNTIME_MEMORY_INTEGRATION_URL`、`AGENT_RUNTIME_VISION_INTEGRATION_URL` 复用任务 2 的已授权只读测试配置。新进程缺值先说明，不把旧应用 SQLite URL 当 Runtime PG URL，不载入整份开发 `.env`。

```powershell
Set-Location -LiteralPath "D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent"
$task3Python = "D:\computer\project\starway-agent\.venv\Scripts\python.exe"

& $task3Python -m pytest -p no:cacheprovider --collect-only -q tests/test_dual_path_tool_types.py tests/test_dual_path_tool_adapters.py tests/test_dual_path_tool_executor.py
if ($LASTEXITCODE -ne 0) { throw "工具测试收集失败" }

& $task3Python -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_tool_types.py tests/test_dual_path_tool_adapters.py tests/test_dual_path_tool_executor.py
if ($LASTEXITCODE -ne 0) { throw "非视觉工具聚焦失败" }

& $task3Python -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_types.py tests/test_dual_path_usage.py tests/test_dual_path_budget.py tests/test_safe_sympy.py tests/test_sympy_verifier.py tests/test_memory_search_service.py tests/test_memory_detail_service.py tests/test_memory_embedding_service.py tests/test_retrieve_context.py
if ($LASTEXITCODE -ne 0) { throw "既有类型、预算、数学、记忆或课程回归失败" }

& $task3Python -m pytest -p no:cacheprovider -q -rs
if ($LASTEXITCODE -ne 0) { throw "Python 全量回归失败" }
```

重点预期：新增三文件收集非零、聚焦 0 FAIL / 0 Skip；非法/越权/预算拒绝路径真实转发 0；数学批次工具 1/模型 0；记忆查询成功工具 1/模型 1；复用零新执行；相同临时故障最多两次。全量计数不预填，四条既有 Redis 条件 Skip 若仍出现逐项解释，不要求本轮增加 Go 播种/跨语言编排来机械消除它们。

首次测试先红可以因新模块未创建失败，保留该证据；实现后收集必须成功。完整命令、cwd、退出码、通过/失败/Skip 和日志绝对路径都要报告，不能只写“runner 绿”。

证据使用仓库外本任务独立目录 `D:\claude\config\jobs\6bb63194\tmp\t3\logs`。目录变量用 `TASK3_EVIDENCE_DIR`，加载环境脚本后核对没有被其同名通用变量覆盖；新运行使用新日志名，不覆盖 t0/t1/t2 或首次失败。

**不得删除或移动任何既有 app 日志。** 测试追加后文件仍是既有证据，不是本轮独占产物。任务 2 已披露的原日志丢失不能通过重跑伪造恢复；本轮新文件也不冒充旧原件。日志不暂存，已有缓存同样不批量清理。

允许等价 Bash 命令；不新增连接、权限、容器或服务。不跑 Go 全量/race，不把本轮假课程依赖写成真实课程隔离已经通过，也不做付费模型质量验收。

## 十一、第二审查闸门与精确暂存

最终字节有变化后重跑受影响聚焦、上述旧回归及 Python 全量。格式/空白/敏感检查只用已有工具，不安装 formatter，不全仓排版。

```powershell
Set-Location -LiteralPath "D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent"
git add -- agent/dual_path/tool_types.py agent/dual_path/tool_adapters.py agent/dual_path/tool_executor.py tests/test_dual_path_tool_types.py tests/test_dual_path_tool_adapters.py tests/test_dual_path_tool_executor.py
if ($LASTEXITCODE -ne 0) { throw "任务3精确暂存失败" }
git diff --cached --name-only
git diff --cached --stat
git diff --cached --check
if ($LASTEXITCODE -ne 0) { throw "任务3暂存空白检查失败" }
git diff --name-only
git -c core.quotePath=false status --short --untracked-files=all
```

暂存恰六新增文件，跟踪文件未暂存差异为空；根 gitlink 先不暂存。逐文件核对索引 blob 与已验证工作树字节一致。未跟踪日志如实列出，不能删来凑“洁净”。

第二闸门直接报告八项：

1. 任务 2 基线与当前 HEAD/gitlink、六文件规模、导包用途、白名单偏差。
2. 四工具真实接口、严格参数、可信身份/开关及权限的实际转发证据。
3. 正式数学/记忆服务复用位置、课程受控依赖与真实生产能力的边界；不可用项准确列出。
4. 工具内部模型的一次尝试链、计量数值、保守 usage、组合准入及失败/取消释放结算。
5. 复用/两次上限/证据与摘录/串行/迟到结果测试，强反证或独立红绿证据。
6. 每条完整测试命令、退出码、计数、全部 Skip 原因、错误修复与最终日志的读盘确认。
7. 暂存与验证字节一致；敏感扫描；日志保留；无数据库写入、付费调用、协议/环境/依赖/旧入口修改。
8. 进度仍 **2/18**，任务 3 已实现待验收，提交号留空；尚未生产接线。

然后停止等第二闸门批准。不自动提交、推送、合并，不进入任务 4，不更新记忆或清理工作树。

## 十二、获批后的两步提交

1. 子模块只提交上述六文件，建议信息：`feat: 新增非视觉只读工具与执行入口（双路径任务3）`。
2. 记录完整新 HEAD；根工作树仅显式暂存 `starway-agent`，核对 mode=160000 且指向子模块新 HEAD；提交建议：`chore: 更新双路径任务3子模块指针`。
3. 回报两次完整哈希、实际文件清单、gitlink、最终跟踪/暂存状态及保留日志，不将 app 日志混入任何提交。

两次提交完成后工程进度 **3/18**。退出条件是隔离的非视觉工具执行入口及必需测试通过；不是 Agent 决策循环、真实课程资料库、供应商计量或线上主线已经完成。下一任务是图片细节观察工具，仍须另制作卡片。
