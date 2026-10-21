# 修补执行卡：主线记忆上下文透传与出站消息一致性

日期：2026-10-18；验收更新：2026-10-19。状态：已通过 R1–R5 补修离线验收，用户已批准本地提交；尚未部署，真实模型回忆质量未验证。

> 下述“不提交”是原实施阶段的停止约束；用户于 2026-10-19 已单独批准本地提交，授权不包含推送、部署、付费复放或阈值／RAG 扩展。当前完成情况见 [Python 修补报告](../starway-agent/docs/memory-context-repair-report.md)。

目标：先修复已授权历史没有进入实际模型调用的问题；本卡不研究、不调整任何预算阈值，不接入教材 RAG，不扩展通用个人长期记忆。

## 1. 给执行者的任务与边界

在现有 Python 主线中，让理解前文所必需的历史、Pin 和问题背景，可靠到达规划、数学任务提取、物理建模、结构化生成、核查、修正及自由文本降级的实际模型请求。保持各阶段职责与现有发布守卫不变。

完成源码修补、离线回归及一次最终验证后，交中文报告并停下。**不暂存、不提交、不更新 gitlink、不部署、不重启用户服务，也不进入 RAG 或阈值调优。**

### 已核对的起点

- 根仓库：`D:/computer/project`，HEAD `1ae896739021f735b9064a6f61fc32db40a3a978`。
- Python 子模块：`D:/computer/project/starway-agent`，HEAD `2fca8798f49f3b70c37e594a58cf66611e71a1fc`。
- 工作区不是干净状态：已有读图提示／诊断、重试事实、聊天布局和文档改动，以及用户删除的历史材料。它们不是本卡的临时改动，禁止覆盖、还原、清理或一并提交。
- 开始时重新只读核对实际 HEAD、状态及适用的 `AGENTS.md`；与上述记录不同先说明，不要强制切回旧提交。

### 本卡明确不做

- 不改 Go、前端、数据库 schema、迁移、缓存协议或 Go ↔ Python HTTP 契约。
- 不改 `core/runtime_config.py` 中的轮数、Token 上限、输出预留、摘要阈值和 TTL；不改模型、thinking、超时、重试次数或供应商设置。
- 不修改真实 `.env`、Docker 配置、账号权限或真实业务数据。
- 不开启 RAG／双路径，不装新依赖，不新增模型调用阶段，不做付费复放。
- 不把“我是开发者”自动写成永久画像或账号角色，不重做学习事件抽取规则。
- 不趁机重构整个工作流、改造全部日志、清理旧接口或统一格式化整个目录。

## 2. 已确认的缺口与阅读位置

下列行号用于定位起点；实施后以函数名和实际代码为准。

| 编号 | 文件／函数 | 当前缺口 |
| --- | --- | --- |
| M1 | [主线构建节点](../starway-agent/agent/nodes/build_prompt_context.py#L330) `build_prompt_context` | 历史留在 `state.history`，而 `memory_context` 另存 Pin／画像／摘要等，不能把两者当成一份信息 |
| M2 | [生成节点](../starway-agent/agent/nodes/generate_solution_draft.py#L52) 与 [真实 SDK 生成器](../starway-agent/agent/solvers/openai_solution_generator.py#L144) | 调用协议没有近期历史，实际模型请求也没有历史消息 |
| M3 | [核查节点](../starway-agent/agent/nodes/verify_solution_with_agent.py#L51) 与 [SDK 核查器](../starway-agent/agent/verifiers/openai_solution_verifier.py#L116) | 没有统一传递前文问题背景 |
| M4 | [修正节点](../starway-agent/agent/nodes/revise_solution_draft.py#L79) 与 [SDK 修正器](../starway-agent/agent/revisers/openai_solution_reviser.py#L127) | 同族漏传，修正时可能失去原题与补充条件 |
| M5 | [规划节点](../starway-agent/agent/nodes/plan_question.py#L50)、[规划器](../starway-agent/agent/planners/openai_planner.py#L101)、[工作流](../starway-agent/agent/workflow.py#L138) | 规划只收当前问题；核心工作流的正式上下文加载还安排在规划之后 |
| M6 | [数学任务提取](../starway-agent/agent/nodes/extract_calculation.py#L61) 与 [物理建模](../starway-agent/agent/nodes/model_physics_problem.py#L95) | 缺少“继续上一题”所指的表达式、物理条件等前文 |
| M7 | [Runtime 历史适配](../starway-agent/agent/runtime_adapter.py#L43) `build_history_messages`，以及主线构建节点的历史回写 | 只保留 role/content，丢失真实消息 ID、版本、序号等来源信息；下游按身份去重、按序号判断摘要覆盖时可能没有依据 |
| M8 | [统一构建器](../starway-agent/services/memory_context_builder.py#L131)、主线构建节点与各 SDK 实现 | 统一构建器已生成 `messages`，但主线丢弃它后再次拼装；预算核对对象与最终发送内容不同源 |

### 不应误诊的部分

- [Runtime 读取仓储](../starway-agent/services/runtime_context_repository.py#L1017) 已有 Redis 读取、PG 回退、账号／会话／时间边界和 completed 完整轮次过滤。不能仅凭遗忘现象断言 Redis 没保存。
- [自由文本消息组装](../starway-agent/agent/prompts/chat.py#L138) 会读取 `state.history`；但 [答案输出节点](../starway-agent/agent/nodes/generate_answer.py#L121) 在结构化答案成功时直接输出，绕过自由文本模型调用。因此修自由文本入口本身不足以修结构化路径。
- M8 证明的是实现不一致，不等于已经证明某次真实请求超预算；不得把未复现的影响写成实测事故。
- 现有 [新双路径角色构建器](../starway-agent/agent/dual_path/context_builder.py) 有独立的必要来源与角色隔离契约，本卡不得放宽该契约。

## 3. 改动范围

下表是允许按需修改的生产文件，不要求为了凑清单全部改动。实施前在报告中列出实际选择；需要修改表外生产文件时先说明原因、等待确认。

| 分组 | 允许按需修改的路径，均相对 `starway-agent/` |
| --- | --- |
| 共享状态与消息装配 | `agent/schemas.py`、`agent/runtime_adapter.py`、`agent/nodes/build_prompt_context.py`、`agent/prompts/chat.py`、`services/memory_context_builder.py` |
| 工作流 | `agent/workflow.py`、`services/runtime_executor.py`；后者仅限必要的上下文接线 |
| 规划 | `agent/planners/base.py`、`agent/planners/openai_planner.py`、`agent/nodes/plan_question.py` |
| 数学任务提取 | `agent/extractors/base.py`、`agent/extractors/openai_math_extractor.py`、`agent/nodes/extract_calculation.py` |
| 物理建模 | `agent/modelers/base.py`、`agent/modelers/openai_physics_modeler.py`、`agent/nodes/model_physics_problem.py` |
| 解答生成 | `agent/solvers/base.py`、`agent/solvers/openai_solution_generator.py`、`agent/nodes/generate_solution_draft.py` |
| 核查 | `agent/verifiers/solution_agent_base.py`、`agent/verifiers/openai_solution_verifier.py`、`agent/nodes/verify_solution_with_agent.py` |
| 修正 | `agent/revisers/base.py`、`agent/revisers/openai_solution_reviser.py`、`agent/nodes/revise_solution_draft.py` |

允许新增一个小型共享实现模块及对应测试，建议 `agent/conversation_context.py`、`tests/test_conversation_context.py`，用于只读上下文快照与消息装配；若现有结构能干净容纳则不必新增。不得为每个角色各造一套上下文服务。

测试范围：上述模块的现有 `tests/test_*.py`、受内部签名调整影响的既有替身，以及最多一份跨阶段回归文件 `tests/test_main_context_propagation.py`。只改与本卡行为相关的断言，不批量重写夹具。

文档范围：本卡、`docs/ai-reliability-follow-up.md` 及完成报告。新模块若产生循环导入，不得用动态导入／裸 `Any`／静默空上下文掩盖；先调整模块依赖方向。

## 4. 实施方案与不变量

### 4.1 先冻结事实来源，再让各阶段使用

1. 复用已授权的 Runtime 上下文，不新增数据库／Redis 查询；旧 `/ai/ask` 兼容入口保留其现有加载来源。
2. 将历史转换为请求私有的只读快照，保留 user/assistant 角色、正文，以及已有的 ID、版本、序号和状态。来源没有的字段保持未知，不编造版本／序号。
3. Pin、摘要、画像、检索候选与历史保持可区分，不把它们全部塞进含义不明的 `memory_context` 长字符串。
4. 快照应在首次相关 await 前复制／冻结；只有 `frozen=True` 但内部仍共享可变字典不算完成。源列表或字典的后续改动不能改变本次已选上下文。
5. 历史内容是参考数据，不提升为系统指令；旧助手答案不是权威正确答案，不能覆盖用户后来明确补充的条件。

### 4.2 修正顺序，不制造新的循环依赖

1. 核心工作流先完成普通上下文加载，再进行需要理解前文的规划。
2. 规划前只准备当前阶段需要的基础上下文，不等待尚未发生的工具结果、教材检索或规划后长期记忆检索。
3. 依赖计划的长期记忆检索仍可在规划后执行；检索补充进入最终装配，但不回头改写已经发出的规划请求。
4. 数学提取与物理建模必须得到相同来源的题意背景，不只修最终回答。
5. 不新增一次“用模型重写成独立问题”的步骤，不修改用户原始消息或数据库正文。

### 4.3 统一装配：同一份事实，不是所有角色共享同一条系统提示

| 调用阶段 | 本卡要求 |
| --- | --- |
| 规划 | 能理解选定历史、Pin 中对当前问题有用的前文；不加入无关个性化规则 |
| 数学任务提取／物理建模 | 保留前题表达式、条件和本次补充；工具输出结构及校验规则不变 |
| 结构化解答生成 | 接收选定历史与合法 Pin／摘要／个性化材料，以及现有知识和工具结果 |
| 核查／修正 | 得到理解原题与补充条件所需的对话背景，外加当前草稿和核查材料；不把个人偏好当成事实正确性的准则 |
| 自由文本降级 | 使用同源上下文，保留现有降级资格和错误语义，不重复附加历史 |

保留各阶段既有系统规则、输出 Schema、模型参数和调用次数。内部协议的新增上下文参数应有明确类型，并同步节点、Protocol、真实实现及测试替身；不得通过捕获 `TypeError` 或检查签名来悄悄退回无上下文模式。

### 4.4 预算检查必须覆盖最终出站载荷

- 复用现有估算与裁剪算法，数值完全不变。
- 先按现有规则选定基础历史；各阶段从同源快照装配，不得自行再取未经授权／未经裁剪的全历史。
- 每个阶段使用自己的真实系统提示与完整任务载荷检查预算。核查／修正的草稿、报告等也计入，不能只检查历史正文。
- **预算检查后交给 SDK 的就是该份消息快照**；不能检查 A 后另拼 B，也不能为了补上下文在检查后再追加。
- 必要来源不能静默丢弃；无法在现有上限内安全容纳时显式拒绝。不要把预算错误吞进普通模型失败后，转而发起未检查的降级请求。
- 不改变输出预留为实际最大输出的含义，不重新设定模型的输出限制。
- 内部消息来源元数据与供应商 `messages` 分离，SDK 只接收其支持的字段。

### 4.5 去重与来源身份必须跟着最终消息走

- Pin 只有在本次最终消息里已出现同一消息 ID＋版本时才能省略；正文恰好相等不代表同一来源。
- Pin 版本与历史版本不同时，不得错误去重；来源缺失时采用不丢信息的明确策略，不能捏造身份。
- 同一 Pin 不能既作为历史又被重复附加；保证完整内容至少保留一份。
- 保留历史图片的既有有界视觉投影，既不重复注入，也不在普通历史中引入原始图片、下载 URL 或完整视觉 JSON。
- 若保留原来的 `state.history`／`state.memory_context` 供兼容使用，它们只能是受控投影，不能继续成为另一套独立的模型消息拼装源。

### 4.6 不得回归的契约

- completed 完整轮次过滤、当前消息之前的边界、账号／会话隔离不放松。
- 正式 Runtime 缓存未命中回退 PG 的行为不变。
- 新双路径 classifier／solver／checker 的角色隔离、必要引用硬拒绝和预算守卫不变；不能直接把 legacy 全历史无差别塞进新双路径所有角色。
- 旁路／复习若因共享构建器受影响，只做兼容回归，不扩展其产品功能。
- 确定性校验、语义核查、修正次数、发布条件、取消与期限语义不变。
- 不为了让“我是谁”测试通过而硬编码身份回答、绕过结构化输出或放宽核查。

## 5. 必须具备的离线验收

使用假 SDK／本地捕获替身，不联网、不付费。断言应落在真实实现即将提交给 SDK 的 `messages`，而不只是节点参数或 `state.history`。

| 编号 | 场景 | 关键断言 |
| --- | --- | --- |
| T1 | 第一轮“我是项目开发者”，第二轮“我是谁” | 结构化生成请求含第一轮标记与当前问题；正常输出仍经过既有核查和发布流程，不靠自由文本降级掩盖漏传 |
| T2 | 原题 → “继续第二问” | 规划、数学任务提取请求收到原题与当前追问；不新增模型重写调用 |
| T3 | 原物理题 → 补充摩擦／质量条件 | 建模请求收到前文及补充；当前条件不被旧助手结论覆盖 |
| T4 | 需要核查和修正的多轮题 | 真 SDK 核查／修正请求均保留必要背景；修正后的既有复核仍执行 |
| T5 | 结构化失败后的合法自由文本降级 | 历史完整、顺序正确、没有双份；生成预算错误不得借降级绕过 |
| T6 | Pin 已在历史／不在历史／版本不同 | 最终请求按身份与版本正确保留、去重；同文不同 ID 不误删 |
| T7 | 来源元数据与视觉投影 | 真实 ID／版本／序号穿过适配与裁剪；历史视觉投影一次且仅一次；SDK 不带内部来源字段 |
| T8 | 无历史、无 Pin 的正常单轮 | 空上下文对照正常；没有多发模型调用，没有为新接口吞掉业务错误 |
| T9 | cancelled／failed 轮、不同账号或会话 | 既有读取过滤继续成立，最终出站请求不混入负例标记；不能仅在夹具里手工删掉后声称验证了过滤 |
| T10 | 预算边界与消息同源 | 最终系统提示、历史、草稿及报告共同计量；超限 SDK 调用数为 0；检查后不追加／换回原始历史 |
| T11 | await 后源材料被修改，A/B 并发运行 | 本次消息保持冻结值；不同请求的历史、Pin、提示不串，不用全局可变快照 |
| T12 | 新双路径、旁路、复习兼容 | 既有角色隔离和必要引用负例仍拒绝；本卡不通过修改其正常契约取得全绿 |

T1 证明的是模型请求拿到了信息；若回答由假模型生成，只能称“上下文透传通过”，不能称真实模型回忆质量已验收。

补两项小型有效性对照即可，不另建大型反证框架：

1. 用受控替换模拟“生成请求漏掉历史”，目标 T1 必须因 SDK 消息缺少合成标记而失败，无历史正常对照仍通过。
2. 模拟“Pin 因历史中存在而省略，但历史未进入最终请求”，目标 T6 必须因最终消息丢失必要内容而失败。

可用测试级 monkeypatch 或隔离副本；不得在用户运行中的容器／部署源码上反复打突变补丁。语法错误、签名不匹配、网络失败、超时和空跑不算有效反证。

### 日志与隐私

- 必要诊断只记请求标识、阶段、历史轮数、各组件估算 Token、固定错误分类及是否拒绝等有界字段。
- 不打印用户对话、Pin、画像、模型请求／响应、视觉正文、凭据、签名 URL 或异常原文；测试使用合成标记。
- 复用现有日志体系，不新建公开日志接口；扩展到的调用点如会因新传入历史而把异常正文落盘，应在该点使用固定安全错误／类型，不扩大为全仓日志重构。

## 6. 验证流程：开发定向，结束统一验一次

### 开发期间

先用定向测试固定当前缺口，再逐组修补。优先覆盖：

- `tests/test_conversation_context.py`、`tests/test_main_context_propagation.py`，若采用本卡建议的新文件。
- `tests/test_runtime_adapter.py`、`tests/test_build_prompt_context.py`、`tests/test_memory_context_builder.py`、`tests/test_token_budget.py`。
- `tests/test_plan_question.py`、`tests/test_openai_question_planner.py`。
- `tests/test_extract_calculation.py`、`tests/test_openai_math_extractor.py`。
- `tests/test_model_physics_problem.py`、`tests/test_openai_physics_modeler.py`。
- 生成、核查、修正的节点测试及对应 `test_openai_solution_*.py`。
- `tests/test_agent_workflow.py`、`tests/test_runtime_executor.py`。

不要每改一个文件就重跑两端全量、浏览器或反证；不要为了增加测试数量复制同一证明。

### 最终字节

1. 一次组合回归覆盖上述实际受影响测试，并检查：
   - `test_runtime_context_repository.py`、`test_memory_retrieval_policy.py`；
   - `test_dual_path_context_builder.py`、`test_dual_path_context_state.py`；
   - `test_side_workflow.py`、`test_review_generate_workflow.py`、`test_review_evaluate_workflow.py`；
   - `test_exception_log_leak_guard.py`。
2. 在安全测试环境跑一次 Python 全量，保留真实退出码和 Skip 原因。不得继承生产数据库／Redis配置来凑集成通过；可选集成未配置就如实记录，必需透传测试不得 Skip。
3. 用项目既有检查方式检查本卡改动文件的语法、格式和空白；不要引入新工具，也不要全目录格式化。
4. 核对根仓库／子模块 diff 与状态，仅归因本卡的改动；确认阈值、模型配置、HTTP 契约、Go、前端及用户已有改动未被本卡误改。

本机可用解释器：`D:/computer/project/starway-agent/.venv/Scripts/python.exe`。若可用且测试环境已确认安全，在子模块目录执行：

```powershell
$taskPython = 'D:/computer/project/starway-agent/.venv/Scripts/python.exe'
$env:PYTHONUTF8 = '1'
& $taskPython -m pytest -q
$taskExit = $LASTEXITCODE
Write-Output "PYTHON_FULL_EXIT=$taskExit"
if ($taskExit -ne 0) { throw 'Python 全量未通过，请保留日志并停止交付。' }
```

若执行环境没有该解释器，先定位既有虚拟环境，不在本卡中安装依赖。需要启动真实依赖、写入业务数据或付费实测时，先停下请求新授权。

未改 Go／前端时不跑它们的全量与 race；本卡不要求浏览器走查或真实模型调用。最后一轮验证后若又修改相关源码／夹具，按影响重跑对应验证，并如实标明哪些完整结果属于旧字节。

## 7. 交付内容与停止条件

完成报告建议写到 `docs/memory-context-repair-report.md`，至少包含：

1. M1–M8 对应改处，实际改动文件及为何需要同步内部接口。
2. 上下文从加载、快照、裁剪到各阶段 SDK 请求的实际路径；是否还存在二次拼装。
3. T1–T12 各自对应的用例／断言与未覆盖部分；出站消息测试和真实模型质量证据分账。
4. 定向、组合、最终全量的命令、真实退出码、通过／失败／Skip 数；两项有效性对照的真实结果。
5. 发生过的失败及对测试预期的调整理由。无历史两条消息的既有断言可保留；有历史时不能再以“必须两条消息”限制合法输入。不得删除安全或归属断言来取得通过。
6. 现有阈值、HTTP／数据库契约、模型调用阶段和角色隔离均未改变的核对结果。
7. 未验证项、Git 状态、原有改动保留情况；不宣称已修真实模型质量、跨会话个人事实记忆或 RAG。

**交报告后停止，等待用户验收。不要自行暂存、提交、部署、付费复现、研究阈值或进入下一项。**
