# AI 图片输入 —— 完成验收报告（任务 16）

本文件是总方案要求保留的**阶段持久文档**：记录 AI 图片输入阶段（任务 1～16）实际落地的接口、
数据模型、验收证据、允许字段边界与已知限制。临时闸门报告、命令日志与一次性脚本都在仓库外，
不进版本库。

- 阶段：AI 图片输入（主线会话支持"文字 + 有序图片"）
- 本卡：任务 16 —— 端到端验收、文档同步与阶段收口
- 记录日期：2026-10-01
- 验收环境：Go 1.26.4；PostgreSQL 测试库 `starway_test`；Redis 测试库号 15；
  MinIO 测试桶 `starway-test-submissions`；Python 取自既有虚拟环境
- 真实模型调用次数：**0**

## 一、任务 1～15 提交号

Python 侧（`starway-agent` 子模块）：

| 任务 | 提交 | 内容 |
| --- | --- | --- |
| 0A | `d45c5a1` | 隔离 Chroma 测试持久化目录 |
| 9 | `923a314`（根仓库） | 安全结构化读图运行时 |
| 11 | `99c8c99` | 扩展视觉分析持久化协议 |
| 12 | `9aaadb1` | 增加图片澄清继续运行协议 |
| 13 | `6d23e47` | 投影历史图片视觉上下文并统一缓存一致性 |

Go 侧（根仓库 `starway-backend`）：

| 任务 | 提交 | 内容 |
| --- | --- | --- |
| 0A | `442c0c2` | 更新 `starway-agent` 子模块指针 |
| 1 | `3ac5a11` | AI 图片持久化 schema |
| 2 | `2c30747` | 配置 AI 图片存储与视觉 |
| 3 | `5645c00` | AI 图片元数据仓储与生命周期原语 |
| 4 | `2848f14` | AI 图片文件校验与图片业务服务 |
| 5 | `dceb961` | 上传预览与删除接口 |
| 6 | `44186e5` | 主线消息绑定 AI 图片并支持重试 |
| 7 | `fa409b3` | 主线提问图片与安全响应 |
| 8 | `9a7d3e5` | 扩展图片视觉运行时协议 |
| 9 | `923a314` | 更新安全结构化读图运行时 |
| 10 | `2bfb5ec` | 接入图片视觉运行时闸门 |
| 11 | `94f9b03` | 持久化视觉分析并冻结三状态结果 |
| 12 | `1fca985` | 闭环图片澄清与主线继续运行 |
| 13 | `80ae0a2` | 投影历史图片视觉上下文并统一缓存一致性 |
| 14 | `0753d13` | 安全清理到期 AI 图片与回收数据库租约 |
| 15 | `1296eac` | 接入 AI 图片清理监控与安全孤儿扫描 |

任务 14／15 为纯 Go 改动，Python 侧指针自任务 13 起保持不变，本卡开始时核对的
`starway-agent` gitlink 为 `6d23e471d41c5138733a89c2c69b81ee33719c08`，与卡片 §2.1 的预期一致。

任务 16 的提交号在第二闸门获批后产生，本文件不预填不存在的哈希。

## 二、本任务实际改动文件（原白名单 15 项；第一轮追加批准 3 项；本轮返工追加批准 15 项；合计 31 个文件）

| 文件 | 类型 | 原因 |
| --- | --- | --- |
| `starway-backend/cmd/server/ai_image_e2e_integration_test.go` | 新增 | Go 端到端集成测试，12 个顶层场景（含 6 个子用例） |
| `starway-agent/tests/ai_image_e2e_runtime.py` | 新增 | 测试专属 Runtime 装配与入口（假模型） |
| `starway-agent/tests/test_ai_image_e2e_runtime.py` | 新增 | 验证假模型、计数器与入口契约的单测 |
| `starway-backend/cmd/server/main.go` | 修改 | 接通生产澄清仓储（已获单独批准的一行装配） |
| `starway-backend/internal/cache/redis_context_cache_test.go` | 修改 | 跨语言握手三相位（播种／读回／精确清理） |
| `starway-backend/cmd/server/main_test.go` | 修改 | **追加批准**：固定生产澄清装配的回归用例 |
| `starway-agent/services/runtime_stream_service.py` | 修改 | **追加批准**：最小修复错误路径的异常回溯展开（见 12.4） |
| `starway-agent/tests/test_runtime_stream_service.py` | 修改 | **追加批准**：上述修复的合成标记测试与正向对照 |
| `starway-agent/tests/test_exception_log_leak_guard.py` | 新增·**本轮追加批准** | 三个真实工作流节点错误路径的双渠道标记断言、正向对照与反证锚点 |
| `starway-agent/core/logger.py` | 修改·**本轮追加批准** | 控制台与文件两个 sink 显式关闭 `diagnose`／`backtrace`（12.4 根因） |
| `starway-agent/DAO/memory_dao.py` | 修改·**本轮追加批准** | 12.4：删除记忆失败分支只记类型名 |
| `starway-agent/agent/nodes/extract_calculation.py` | 修改·**本轮追加批准** | 12.4：数学任务提取未预期分支只记类型名 |
| `starway-agent/agent/nodes/generate_answer.py` | 修改·**本轮追加批准** | 12.4：调用模型失败分支只记类型名 |
| `starway-agent/agent/nodes/generate_solution_draft.py` | 修改·**本轮追加批准** | 12.4：草稿生成未预期分支只记类型名 |
| `starway-agent/agent/nodes/model_physics_problem.py` | 修改·**本轮追加批准** | 12.4：物理建模未预期分支只记类型名 |
| `starway-agent/agent/nodes/render_solution_draft.py` | 修改·**本轮追加批准** | 12.4：草稿渲染失败分支（标准库 logging）只记类型名 |
| `starway-agent/agent/nodes/revise_solution_draft.py` | 修改·**本轮追加批准** | 12.4：Revision Agent 未预期分支（标准库）只记类型名 |
| `starway-agent/agent/nodes/verify_solution_draft.py` | 修改·**本轮追加批准** | 12.4：确定性验证失败分支（标准库）只记类型名 |
| `starway-agent/agent/nodes/verify_solution_with_agent.py` | 修改·**本轮追加批准** | 12.4：Verification Agent 未预期分支（标准库）只记类型名 |
| `starway-agent/agent/tools/safe_sympy.py` | 修改·**本轮追加批准** | 12.4：SymPy 未预期异常分支只记类型名 |
| `starway-agent/agent/workflow.py` | 修改·**本轮追加批准** | 12.4：三处（问题规划兜底、最终回答失败、会话保存失败） |
| `starway-agent/main.py` | 修改·**本轮追加批准** | 12.4：500 全局兜底——删去相邻一行直接打印 `{exc}`，两行合一并只记类型名 |
| `starway-agent/runtime_app.py` | 修改·**本轮追加批准** | 12.4：两处初始化失败分支只记类型名 |
| `starway-backend/README.md` | 修改 | 主线图片流程、环境分工、三态、清理暂停、安全与限制 |
| `starway-backend/.env.test.example` | 修改 | 新增测试依赖变量的无密钥占位说明 |
| `starway-backend/docs/AI图片输入_设计冻结与面试知识.md` | 新增 | 契约、数据模型、设计取舍 |
| `starway-backend/docs/AI图片输入_完整执行方案.md` | 新增 | 全阶段实施状态 |
| `starway-backend/docs/AI图片输入_完成验收报告.md` | 新增 | 本文件 |
| `starway-backend/docs/ai_conversations.md` | 修改 | 实际接口／JSON／状态码／错误码与语义 |
| `docs/roadmap.md` | 修改 | 本阶段工程完成、真实模型效果待人工 |
| `starway后续计划.txt` | 修改 | 下一阶段路线同步 |

未变化、因此未纳入的文件：`starway-backend/.env.example`、`starway-agent/.env.example`
（首闸门确认为"确无说明缺口"，不为凑数而改）。

实际改动代码规模（行数按本轮返工后的工作树实测，2026-10-01）：

~~~text
starway-backend/cmd/server/ai_image_e2e_integration_test.go   6621 行（新增）
starway-agent/tests/ai_image_e2e_runtime.py                   2057 行（新增）
starway-agent/tests/test_ai_image_e2e_runtime.py               655 行（新增）
starway-agent/tests/test_exception_log_leak_guard.py            541 行（新增）
starway-backend/cmd/server/main_test.go                        1223 行（修改，追加用例）
starway-agent/services/runtime_stream_service.py                999 行（修改一处分支）
starway-agent/tests/test_runtime_stream_service.py             2255 行（修改，追加用例）
starway-backend/cmd/server/main.go                             2351 行（修改，一行装配）
12.4 的 14 个异常日志修复文件                              合计 +85 −36 行
~~~

新增 import 仅用于测试文件自身：Go 侧为标准库 `bytes`／`context`／`encoding/json`／
`net/http`／`net/url`／`strings`／`time` 与 `github.com/jackc/pgx/v5`（生产依赖，
测试里用于驱动解析复检与实连接探测）；Python 侧为 `asyncio`／`argparse`／
`dataclasses`／`json`／`pathlib` 等。没有为测试引入新的生产依赖。

生产代码的改动共 15 个文件：`services/runtime_stream_service.py`（错误分支日志写法）与
本轮 12.4 的 `core/logger.py` + 13 个调用点。全部只改错误分支的日志文本与 sink 参数，
**不改控制流、返回值、异常类型或对外契约**；逐条对照见 12.4。

## 三、端到端拓扑与真实／假依赖分界

~~~text
Go 测试进程（cmd/server，package main）
  ├── httptest + 真实生产 router／handler／service／repository（无替身）
  ├── PostgreSQL：独占随机 schema（长度 18），
  │     Go 写入连接池 + Python 只读连接池（search_path 钉在同一 schema）
  └── HTTP 回环 → 测试 Runtime 进程（Python）
        └── 真实生产服务链：runtime_stream_service → runtime_executor
              └── 假模型：确定性模板 + 计数器 + 一次性故障注入
~~~

**真实实现（不是替身）**：Go 的 HTTP 路由、鉴权、校验、幂等、事务与租约逻辑；
Python 的 `RuntimeStreamService`／`RuntimeWorkflowExecutor`／协议校验／复用判定／持久化编排。

**假依赖（测试专属）**：不是"只有模型是假的"。按实际装配逐项列出：

| 位置 | 替身 | 性质 |
| --- | --- | --- |
| Python 视觉模型 | `FakeVisionModelClient` | 按场景返回确定性三态结论与模板正文 |
| Python 主线七个节点 | `_CountingPlanner`／`_CountingMathExtractor`／`_CountingPhysicsModeler`／`_CountingDraftGenerator`／`_CountingStepVerifier`／`_CountingVerificationAgent`／`_CountingRevisionAgent` | 确定性桩，带计数器与一次性故障注入；**计算步骤校验与解答校验是桩，不是真实求解器** |
| Python 自由文本流式客户端 | `_CountingAnswerStream` | 确定性假流式；**结构化解答路径不会调用它** |
| Python 旁路客户端 | `_CountingAnswerStream`（旁路实例） | 同上；旁路不接受图片，本卡只保证它同样没有真实模型 |
| Python 记忆检索 | `_EmptyMemorySearch` | **返回空候选**，不访问嵌入或向量端点 |
| Go：本用例不触达的处理器 | `aiImageE2EUntouchedStub` | 全部非 nil，路由表与生产逐位一致；一旦被调用立刻记录失败并返回 **501**。本轮 12 个场景均未触达它们，但它们是替身而非真实处理器 |
| Go：图片准入 | `conversationImageAdmissionStub`（定义在 `cmd/server/main_test.go`） | **恒放行**，不触发任何真实限流逻辑 |

因此"假"的边界不止模型输出：**计算与解答校验、记忆检索、未触达处理器、准入限流**在本轮都不是真实实现。
真实的是被断言的行为所在的生产代码路径（见上一段），本入口不挂到生产 Runtime，也不新增生产调试路由或假模型开关。

**Go 到 Python 的确切接线**：Go 通过子进程启动测试 Runtime，进程以一行
`E2E_RUNTIME_READY {"base_url": ..., "control_url": ..., "pid": ...}` 在标准输出上宣告就绪；
Go 解析该行后开始用 `base_url` 走真实 HTTP 请求，用 `control_url` 切换场景／注入故障／下发关闭信号。
两条地址都只在回环上监听。

## 四、12 个顶层场景

| 场景 | 断言要点 |
| --- | --- |
| `upload_preview_idempotency` | 上传幂等（同编号同内容重放、同编号换文件 409）；预览只给短签名 |
| `ownership_and_mainline_boundary` | 越权访问他人图片被拒；旁路／复习不接受图片 |
| `ordered_sufficient_single_and_multi_image` | 有序多图进入同一问题理解；顺序被保真 |
| `non_sufficient_gates` | `needs_clarification`／`needs_reupload` 在任何下游调用前结束 |
| `clarification_continue` | 回答澄清后由新运行继续，来源指纹走澄清专用口径 |
| `retry_reuse_and_recompute` | 兼容重试在下载与读图之前复用；不兼容则重算 |
| `history_cache_consistency` | 本轮主线近期缓存键**恰好 1 个**；Runtime 侧对同一份历史来源分别读真实 Redis 与真实 PostgreSQL 并逐字段比对；合成标记证明"确实读到 Redis"；历史／运行响应字段扫描 |
| `persistence_and_download_failures` | 下载不可达／模型不可用／持续不合协议／一次修复即纠正 |
| `upload_compensation_and_orphans` | 上传补偿；孤儿对象扫描在租约锁下运行 |
| `expiry_and_tombstone` | 到期清理：先删对象再写墓碑；软删可重放；**另含"已完成带图回答的原图"到期后的保留验证**（消息、展示元数据、分析保留，预览不可用，见 6.2） |
| `lease_and_recovery` | 租约过期可被接管；旧持有者被版本栅栏挡住 |
| `exit_and_safety` | 停止监控后在途续租与独立释放收尾；字段与日志无非预期敏感信息 |

（顶层 12 项；其中 `non_sufficient_gates` 带 2 个子用例、
`persistence_and_download_failures` 带 4 个子用例，子用例合计 6 项。）

## 五、三态、澄清与重试复用的实际调用计数

计数器由测试 Runtime 提供，Go 侧通过控制接口读取，因此是**行为事实**而不是日志推断：

- **三态**：`sufficient` 进入主线解题；`needs_clarification` 与 `needs_reupload` 的
  **下游模型调用增量为 0**（无零命中证明）：两次非充分运行都以"下游调用计数与运行前逐位相等"
  作为断言，而不是"没有看到调用日志"。
- **澄清**：澄清回答后由**新的运行**继续，澄清专用来源指纹与普通重试候选**不共用**。
- **重试复用**：兼容重试在**下载与读图之前**命中复用早退，因此下载计数与模型调用计数均不增长；
  不兼容重试则两个计数都增长，构成对照。

## 六、缓存一致性、历史等价与原图删除后的历史

本节有**两条不同的读取链路**，证据分开列，不混为一谈：

- **① Go 历史接口**（`GET /conversations/:id/messages`）：这是 Go 侧对外的历史读取路径。
  **该路径直连 PostgreSQL，中间没有缓存层**——`ConversationService.ListMessages` 走到仓储为止，
  不读 `ContextCache`（`contextCache` 只被置顶服务使用）。因此这里**不存在**"缓存未命中回落"这回事，
  本报告不这样描述。本轮对这条路径的实际断言只有两条：
  (a) 响应**原始字节**的字段安全扫描（不得含内部读取地址、对象键、摘要、Base64、存储签名，
  带非空／可解析／确属本轮消息的空证明防护）；(b) 原图到期清理之后，该图片消息与紧随的助手回答
  仍然读得到（见 6.2）。消息与投影的**逐字段一致性**走的是第 ② 条那条链路与 Go 直查数据库列，
  **不是**这条接口。
- **② Python Runtime 的上下文读取**：`RuntimeContextRepository._load_main_history` 是 Runtime 侧
  唯一决定"读缓存还是回落数据库"的方法。它读的是生产按"为**下一轮**预热"口径写入的近期上下文缓存，
  键形如 `starway:g7:context:v2:main:recent:<user>:<conversation>:before:<boundary>:limit:<limit>:v:<data_version>`，
  信封 `schema_version = 2`。**上面那条 Go 断言不能替代这一条**：二者读的不是同一个缓存键，
  也不是同一段代码。

### 6.1 Runtime 上下文读取的实测证据（本轮新增）

Go 侧不再只检查键前缀，而是：

1. 从本轮真实 Redis 里取出**恰好 1 个**主线近期键（0 个或 ≥2 个一律判失败），并把该字面键交给 Runtime 进程的
   测试私有探针 `/control/context-probe`；
2. 探针按本轮**真实业务请求**记下的 user／conversation 校验键归属，再按键自身的 boundary／limit／data_version
   对**同一份历史来源**做两次真实读取并逐字段比对：
   - 经正式上下文仓储读**真实 Redis**；
   - 经同一仓储的**禁用缓存实例**（`redis_client=None`）读**真实 PostgreSQL**。
   两侧读数规范化（时间戳统一到 UTC 瞬时）后逐字段比较，差异必须为空。**不停止用户 Redis**，
   也不以"黄金键握手"代替本轮动态业务数据的验证。
3. **区分"真读了 Redis"与"恰好与数据库相同"**：把缓存原文里那条投影字段换成合成标记再读一次——
   标记只存在于 Redis，数据库不可能含有它；读数中出现标记才算命中。读完立即按原字节还原并复验逐字节一致，
   Go 侧再独立复核还原后的信封确实不再含标记、且投影回到数据库值。

**如实披露（探针的两处口径选择）**：

- 探针调用的是 `_load_main_history`（同为生产方法）而**不是** `load()`。`load()` 额外要求该运行仍处于
  `running`（行查询带 `run.status = 'running'` 与当前行匹配），**已完成的那一轮读不了**；`_load_main_history`
  才是同仓储里真正做缓存命中／回落判断的那个方法。
- 扰动使用的写连接是**测试私有**的 `redis.asyncio` 管理连接。生产 Runtime 的 Redis 客户端按设计只读
  （只有 `get`／`ping`／`close`）。该连接只写本轮那一个字面键，带 `keepttl=True` 以保持原 TTL，
  不使用 `FLUSHDB`／`FLUSHALL`、不做前缀扫描、不停止用户 Redis。
- 探针的任何前置校验不通过都返回 409，Go 侧按 `t.Fatalf` 处理：**不允许把"探不了"读成"通过"**。
- 两者都靠测试私有的控制接口，只在回环上监听，不进生产 Runtime。

### 6.2 原图删除后的历史（本轮新增：对"已完成带图回答"的那一张做真实到期清理）

对本轮**已经完成带图回答**的原图执行真实到期清理（写入过期时间后跑真实的 `Cleanup`），逐项断言：

| 断言 | 结果 |
| --- | --- |
| 对象在 MinIO 里确实不存在 | 通过（`Stat` 返回不存在，且用真实存储而非替身） |
| 墓碑：`status = 'deleted'`、`deleted_at` 非空 | 通过 |
| 展示元数据逐字段不变（文件名／类型／大小／宽高／sha256／上传幂等键／创建时间） | 通过 |
| 运行→消息指针不变、`message_images` 引用数仍为 1 | 通过 |
| 分析状态与 `compact_projection` 不变 | 通过 |
| 预览接口返回不可用 | 通过 |
| 历史接口仍能看到该图片消息与紧随的助手回答 | 通过 |

## 七、补偿、孤儿、到期、接管与 Redis 调度证据

- **上传补偿**：写入失败时按"本轮明确创建的键允许集合"精确清理，异常上传也能只清自己的对象。
- **孤儿扫描**：在共享 Redis 租约锁下运行；Redis 不可用时**跳过本轮**而不是无锁删除。
- **到期清理**：按租约领取 → 删除对象 → 写墓碑；`used_at`／`revoked_at`／期限一律用数据库
  `NOW()` 写入，避免多实例时钟偏差。
- **接管**：租约过期后可被其它实例接管；旧持有者即使拿着同一条记录也会被版本栅栏挡住
  （e2e 中有专门场景，并在 `-count=3` 下复跑）。
- **停止**：停止监控后等待在途续租与独立释放收尾，再结束完成通道。

### 7.1 上述清理与监控结论所引用的既有用例（列名，不含糊指代）

以下结论不是本次新写的断言，而是**本轮复跑**的既有用例，测试名逐一列出：

| 结论 | 引用的测试 |
| --- | --- |
| 到期清理的领取／删除／墓碑／退避／部分成功 | `TestAIImageCleanupService_DeletesAndCompletes`、`_MissingObjectCompletes`、`_ObjectFailureRequeuesWithBackoff`、`_PartialBatchContinues`、`_CompleteFailureKeepsDeleting` |
| 不确定即不删（领取不确定／租约失效／非法领取） | `TestAIImageCleanupService_ClaimUncertaintyDoesNoDelete`、`_LeaseInvalidDoesNoDelete`、`_InvalidClaimDoesNoDelete` |
| 取消与超时边界 | `TestAIImageCleanupService_CancellationStopsLaterItems`、`_CancelledBeforeClaim`、`_CancellationDuringClaimStillInvalidates`、`_DeleteTimeoutFollowsRemainingLease` |
| 清理不泄漏敏感错误 | `TestAIImageCleanupService_SensitiveErrorsDoNotLeak` |
| 孤儿扫描：引用核对、数据库错误零删除、存储错误、取消 | `TestOrphanCleanupService_Cleanup`、`_DatabaseErrorDeletesNothing`、`_StorageErrors`、`_CleanupCancelledBeforeStart`、`_CleanupCancelledDuringReferenceChecks`、`_CleanupCancelledAfterFirstDelete` |
| 监控轮次、无租约零清理、顺序不重入 | `TestRunAIImageCleanupRound_NoLeaseZeroCleanups`、`TestMonitorAIImageCleanup_ImmediateFirstRoundAndPeriod`、`_SequentialNoReentry`、`_CountsDoNotMix` |
| 续租失效／失败与父取消的区分 | `TestMonitorAIImageCleanup_RenewLossCancelsSecondChannel`、`_RenewFailureKeepsMonitorRunning`、`_ParentCancelNotRenewFailure` |
| **停止后等待在途续租与独立释放收尾** | `TestMonitorAIImageCleanup_ExitWaitsForReleaseThenClosesSharedClient`、`_ReleaseOnceAfterRenewerExit`、`_ReleaseWaitsForInFlightRenew`、`_ReleaseFailureOnlyWarns`、`_ReleaseNotOwnedWarns` |
| 监控日志不泄漏键 | `TestMonitorAIImageCleanup_LogsDoNotLeakKeys` |
| 真实 Redis 下的监控与孤儿扫描 | `TestMonitorAIImageCleanup_RedisIntegration`、`TestMonitorOrphanObjects_RedisIntegration` |
| 真实 S3 下的清理 | `TestAIImageCleanupService_S3Integration`、`TestOrphanCleanupService_S3Integration` |

**边界声明（防止把两件事混为一谈）**：上表"停止收尾"一行的证据来自 **Go 监控自己的用例**，
**不是**"Python 测试进程退出了"——Python 进程退出只证明测试 Runtime 关掉了，**不能**当作
Go 监控释放共享租约的证明。反之亦然：Go 监控的释放也不证明 Python 侧已退出。
二者各有各的用例（Python 侧见第十一节与 `test_ai_image_e2e_runtime.py` 的入口测试）。

## 八、本轮资源归属与清理结果

| 资源 | 归属标记 | 清理方式 | 结果 |
| --- | --- | --- | --- |
| PostgreSQL schema | 每轮随机的独占 schema（长度 18） | 测试结束删除该 schema | 已清理 |
| Redis 键 | 本轮记录的确切键清单 | 按字面键精确 `DEL`，`EXISTS` 复验为 0 | 已清理 |
| 对象存储对象 | `ai-images/integration/<后缀>/` 前缀 | 精确前缀 + 显式创建键允许集合双重守卫 | 已清理 |
| Python 测试进程 | 子进程 pid 由 Go 侧持有 | 先发关闭信号，再回收 | 已退出 |
| 日志／缓存目录 | 仓库外临时目录 | 仓库外，无需入库 | 不在仓库 |

未清理项：无遗留。Redis 删除只针对本轮创建的两个字面键，未使用 `FLUSHDB`／`FLUSHALL`，
未做前缀扫描批量删除。

**清理结果的复核方式（不是"测试自己说清干净了"）**：

- schema：跑完全部用例（含十次刻意转红的反证运行、`-json` 全量、两个竞态运行与 `-count=3`）后，
  用只读查询 `information_schema.schemata` 统计测试库里 `aie2e\_%` 的**实际残留数 = 0**。
  反证运行是用例失败退出的，`t.Cleanup` 仍然执行，所以"失败运行也不留 schema"是被数出来的，
  不是被假定的。
- 对象：到期清理场景用真实存储 `Stat` 断言对象不存在（该断言已被反证 E 证明非空——把删除改成
  静默空操作时它立即转红）。
- Redis：本轮新增的缓存探针只对**已存在的本轮那一个字面键**做临时改写并 `keepttl` 还原，
  不新增键；因此本轮的键清单没有变化。

## 九、验证链：命令、退出码与计数口径

### 9.1 Go 侧（`-json` 计数，包级／顶层／子用例分开统计）

| 步骤 | 命令 | 退出码 | 结果 |
| --- | --- | --- | --- |
| 1 | `go test ./cmd/server -list '^TestAIImageEndToEnd_Integration$'` | 0 | 列出该顶层用例 |
| 2 | `go test ./cmd/server -run '^TestAIImageEndToEnd_Integration$' -v -count=1` | 0 | 12 个顶层场景 + 6 个子用例全部 PASS，用时 7.27 s；日志含写入守卫证据行（实连探测 2 次、写入语句 41 条，见 9.5） |
| 3 | `go test ./... -json -count=1` | 0 | 顶层 **1895 pass / 0 fail / 1 skip**（较首闸门轮 +4：新增的数据库守卫用例）；子用例 **3885 pass / 0 fail / 0 skip**；包级 17 pass / 0 fail / 3 skip |
| 4 | `go vet ./...` | 0 | 无告警（输出 0 字节） |
| 5 | `go build ./...` | 0 | 通过 |
| 6 | `goose -dir migrations validate` | 0 | 通过 |
| 7 | `go test -race ./cmd/server -run '^TestAIImageEndToEnd_Integration$'` 与 `go test -race ./internal/cache` | 0 | 两包均 `ok`（9.10 s／1.44 s），`DATA RACE` 出现 **0** 次。本轮 Go 侧改动只落在 `cmd/server` 的测试文件与其守护的跨语言缓存用例上，故竞态检查按**相关包**跑；首闸门轮的九包全量 `-race` 结论（同样 0 次）不受影响 |
| 8 | 并发关键用例 `-count=3` | 0 | `cmd/server` `ok`（23.0 s），即端到端用例连跑三遍无失败、无残留 |
| 9 | 排版检查（CRLF 归一化后判 `gofmt`；并单独列出 `cmd/server` 的 `gofmt -l`） | 0 | 本轮改动的四个 Go 文件全部通过；`gofmt -l` 只列出两个**本轮未触碰**的既有文件（`orphan_cleanup_monitor_redis_integration_test.go`、`orphan_cleanup_monitor_test.go`，`git status` 里没有它们） |
| 10 | 空白检查（三处仓库的 `git diff --check`／`--cached --check`） | 0 | 根仓库、`starway-backend`、`starway-agent` 均无空白错误（只有 CRLF 提示，非错误） |

**Skip 明细（逐项写原因、是否专用闭环、剩余限制）**：

| Skip | 原因 | 是否闭环 | 剩余限制 |
| --- | --- | --- | --- |
| 顶层 `internal/cache TestRedisContextCache_CrossLanguageHandshake`（1 项） | 普通全量运行没有设置 `TEST_REDIS_CROSS_LANGUAGE_PHASE`，该用例只在播种／读回／清理三相位下有意义 | **已闭环** | 三相位 X1→X2→X3 编排运行 2 passed、0 skipped，Go 侧日志确认已按字面键精确删除两把握手键并复验 `EXISTS` 为 0；单独跑全量时仍会 Skip，属设计使然 |
| 包级 `internal/logger`、`internal/model`、`internal/storage/storagetest`（3 项） | `go test` 对 `[no test files]` 的包发出的伪 skip | 不适用 | 不是测试被跳过，这三个包没有测试文件 |

因此本阶段必需的真实集成与跨语言闭环在编排运行中 **0 Skip**；Go 全量里唯一一个真实 Skip 已由专用编排闭环。

计数口径：全量运行使用 `go test ./... -json -count=1`，从真实 action 事件里统计
PASS／FAIL／SKIP，**包级、顶层、子用例分别计数**；不做第二次全量运行。并发关键用例单独
`-count=3`，而不是让整个仓库跑三遍。凡是无法从此口径得出的计数，本报告不填。

**口径更正**：本节早先版本写过"当前版本的 `-json` 输出不包含子用例级别的 action 事件"，
该说法**不成立**，已删除。实测：对顶层用例单独跑
`go test ./cmd/server -run '^TestAIImageEndToEnd_Integration$' -json -count=1`，
事件流里子用例级别的事件是**真实存在**的——`Action` 为 `run` 的事件 18 条、`pass` 18 条
（12 个顶层场景 + 6 个子用例），子用例名以 `TestAIImageEndToEnd_Integration/<子用例>` 形式出现在
`Test` 字段里（例如 `.../non_sufficient_gates/needs_clarification`、
`.../persistence_and_download_failures/<<中文子用例名>>`）。因此三项计数都可以直接来自事件流，
不靠汇总行推算。

### 9.2 Python 侧

| 命令 | 退出码 | 结果 |
| --- | --- | --- |
| `pytest --collect-only -q tests/test_ai_image_e2e_runtime.py` | 0 | 收集 40 项 |
| 聚焦六文件（首闸门口径） | 0 | **296 passed** |
| 聚焦七文件（上述六文件 + 本轮新增的 `tests/test_exception_log_leak_guard.py`） | 0 | **305 passed**（+9 = 泄露防护 7 项 + 数据库探测 2 项） |
| `python -m compileall`（新增文件与 `services/`／`core/`／`contracts/`） | 0 | 无语法错误 |
| `pytest -q -rs`（全量） | 0 | **1455 passed, 2 skipped**（较首闸门轮 +9，同上） |
| `pytest -v`（真实 PG／Redis 两文件，独立跑） | 0 | 9 passed, 2 skipped（2 个 Skip 的闭环见 9.3） |

### 9.3 每一个 Skip 及是否闭环

| Skip 位置 | 原因 | 是否闭环 | 闭环方式与剩余限制 |
| --- | --- | --- | --- |
| `tests/test_runtime_redis_integration.py:65` | 未设置 `AGENT_RUNTIME_REDIS_INTEGRATION_KEY`，需要 Go 预热一把测试键 | **已闭环** | 编排运行 R1→R2→R3：Go 先播种，再把该键交给 Python；R2 结果 11 passed, **0 skipped** |
| `tests/test_runtime_redis_integration.py:175` | 未设置 `TEST_REDIS_CROSS_LANGUAGE_PHASE=read`，需要 Go 写好的 v2 主键 | **已闭环** | 三相位握手 X1（Go 播种）→ X2（Python 只读校验并写旁线键，2 passed）→ X3（Go 读回并按字面键精确删除，`EXISTS` 复验为 0） |

两处 Skip 都是**本阶段必需的跨语言闭环项**，已在编排运行中转为必须命中的真实断言，
最终 **0 Skip**。除此之外全量套件没有其它 Skip。剩余限制：这两个用例需要 Go 侧先播种／后清理，
单独跑 Python 文件时仍会 Skip，这是设计使然（键不能由被测方自己造）。

### 9.4 静态检查、格式化与迁移

| 检查 | 结果 |
| --- | --- |
| `go vet ./...` | 通过（见 9.1 表） |
| `go build ./...` | 通过 |
| `goose -dir migrations validate` | 通过 |
| `gofmt -l`（本轮改动的 Go 文件） | 无输出 |
| `python -m compileall` | 通过 |
| 两仓库 `git diff --check` 与 `git diff --cached --check` | 无空白错误 |

CRLF 注意：本仓库工作副本为 CRLF，判断排版前先归一化行尾，并与 `HEAD` 版本比对，
避免把"整文件换行差异"误判为排版问题。

### 9.5 测试库写入守卫（本轮返工新增：四层，缺一层就拒绝任何写入）

**要防的不是"路径写错"，而是"路径看着对、驱动实际连到别的库"**：pgx 会用连接串里的
`dbname=` 查询参数**覆盖路径里的库名**，`/starway_test?dbname=starway` 能通过"只看路径"
的检查，实际连的却是 `starway`。本轮先用一个用例把这个前提钉死（`pgx.ParseConfig` 解析后
`config.Database` 确实等于查询参数里的库名），再据此建四层守卫。

**四层顺序**（任何一层不通过，都在建 schema、授权与其它写入**之前** `t.Fatalf` 退出）：

| 层 | 检查 | 失败时的错误文本（**不含连接串**） |
| --- | --- | --- |
| 1 | 写入侧 DSN 预检：非空、可被 `url.Parse` 解析、路径库名必须是 `starway_test` | `…路径指向的库是 "x"，不是 starway_test` |
| 2 | **驱动解析复检**：同一连接串交给 `pgx.ParseConfig`，`config.Database` 必须是 `starway_test` | `…驱动解析出的目标库是 "x"，不是 starway_test` |
| 3 | 只读侧 DSN 同样走 1+2（后端读图用的是另一条连接串，不能只守一条） | 同上 |
| 4 | **实连接探测**：分别由 **Go**（`pgx.ConnectConfig`）与 **Python**（子进程 `asyncpg`）执行 `SELECT current_database()`，两者都必须返回 `starway_test` | `…实连读到的库是 "x"，不是 starway_test` |

**探测的硬约束**：

- 两层探测都套超时（Go 侧 `context.WithTimeout` 20s、Python 侧 `asyncio.wait_for` 15s），超时即失败；
- 错误只以 `%T` 报类型，**绝不回显连接串**；Python 探测只从环境变量读 DSN，失败时只打印
  `db_probe_failed=<类型名>` 并返回退出码 2；
- 探测位于 `createAIImageE2EEnv` 的最开头，晚于它的所有写入都不可能执行——但这不靠阅读顺序
  断言，而由下面的计数器**证明**。

**"零写入"是被计数的，不是被声称的**：`aiImageE2EInitTrace{WriteStatements, LiveProbes}` 在每条
写语句之后自增；初始化末尾自检 `WriteStatements == 1 + len(statements) + 2` 且 `LiveProbes == 2`，
任一不符即失败——所以拒绝路径里"写入计数为 0"不会被"语句根本没被统计到"伪证。跑通时打印的证据行：

~~~text
写入守卫：连接串预检 + 驱动解析复检通过，Go 与 Python 实连探测均返回 starway_test（探测次数=2，写入语句=41）
~~~

**新增 Go 用例**（`cmd/server/ai_image_e2e_integration_test.go`）：

| 用例 | 断言 |
| --- | --- |
| `TestAIImageE2EDatabaseGuardAcceptsTestDatabaseTarget` | 测试库 DSN 被接受并返回 `starway_test`；`/starway` 被拒；空串被拒 |
| `TestAIImageE2ECheckProbedDatabaseNameJudgesBothWays` | 探测名相等才通过，不等必须报错 |
| `TestAIImageE2EInitGuardProbesLiveDatabases` | 无环境变量时 Skip；有则必须真实探测 2 次且**写入 0 次** |
| `TestAIImageE2EDatabaseGuardRejectsDriverLevelTarget` | **路径看似测试库、驱动目标不同**的绕过串被拒；**零写入** |

第 4 个用例正是冲着评审给出的绕过构造写的：连接串形如
`postgres://<用户>:<口令>@<地址>/starway_test?dbname=<不存在的库>`，地址指向不可达端口。
用例先自证前提（路径名确实是 `starway_test`、驱动解析出的确实是那个不存在的库），再断言守卫
的错误文本里**只有不存在的库名，不含用户、口令与地址**，最后断言 ensure 函数确实失败且
`LiveProbes == 0`、`WriteStatements == 0`。**这个用例全程不连任何可达数据库**——反证不在开发库
上造 DDL。

**Python 侧探测入口**：`tests/ai_image_e2e_runtime.py` 新增 `--db-probe <环境变量名>` 子命令，
只从该环境变量读 DSN、执行 `SELECT current_database()` 并把结果按固定前缀写到 stdout；
其单测（`tests/test_ai_image_e2e_runtime.py`）断言"失败时 stdout 为空、stderr 只有类型名、
连接串里的用户／口令／地址／`dbname=` 一个都不出现"。

## 十、行为反证（十项）

反证纪律：补丁前存字节备份与 sha256，待替换片段必须**恰好命中 1 次**（命中 0 次或多次一律非零退出），
补丁后 sha256 必须变化，还原后逐字节比对 sha256 必须与备份一致。**每次只动一个目标**，
跑完立即按字节还原再动下一个。

| 反证 | 目标文件 | 一次补丁 | 转红位置（实际断言文本） |
| --- | --- | --- | --- |
| A：视觉复用早退 | `services/vision_analysis_service.py` | `if reused is not None:` → `and False` | 兼容重试复用断言 |
| B：非充分状态闸门 | `services/runtime_executor.py` | 早退的 `return` → `pass` | **下游零调用计数断言**（见下） |
| C：缓存真实命中 | `tests/ai_image_e2e_runtime.py` | 扰动后的重读改走"不读 Redis"的仓储 | `扰动后缓存读数没有浮现合成标记（可见投影数=1）` |
| D：墓碑保留展示元数据 | `internal/repository/ai_image_repository.go` | 完成删除的 `SET` 顺带改写 `original_filename` | `墓碑必须保留图片展示元数据（文件名／类型／大小／宽高／摘要）` |
| E：对象真实删除 | `internal/storage/s3.go` | `RemoveObject` 之前插入提前 `return nil` | `期望对象不存在，实际错误=<nil>` |
| F：驱动解析复检 | `cmd/server/ai_image_e2e_integration_test.go` | 去掉 `config.Database != starway_test` 那一层 | `--- FAIL: TestAIImageE2EDatabaseGuardRejectsDriverLevelTarget` |
| G：实连探测的判定基准 | `cmd/server/ai_image_e2e_integration_test.go` | 把期望库名改成不存在的名字 | `--- FAIL: TestAIImageE2ECheckProbedDatabaseNameJudgesBothWays`、`--- FAIL: TestAIImageE2EInitGuardProbesLiveDatabases`（红文本里带着"实连返回的库是 `starway_test`"，证明探测真读到了库名） |
| H：最终回答节点日志写法 | `agent/workflow.py` | 改回 `logger.exception` | `test_exception_log_leak_guard.py:283`：`assert 'SYNTHETIC_NODE_MESSAGE_MARKER_5a71cd' not in …`（红输出里同时出现 loguru 的 `Traceback` 段） |
| I：sink 的 `diagnose`／`backtrace` | `core/logger.py` | 去掉两个显式 `False` | 配置层钉子用例：`assert True is False` |
| J：标准库节点日志写法 | `agent/nodes/generate_solution_draft.py` | 改回标准库 `logger.exception` | `test_exception_log_leak_guard.py:387`：同一消息标记被写进 `exc_text`（`falsify_c.log` 记录实际触发文件） |

十项都不是因日志或编译错误而转红，而是断言在真实运行中失败。十项补丁均已按字节还原，
还原后 sha256 与备份一致（C 的备份摘要 `ebd1dc2b…`、D `362682be…`、E `97b37d85…`），
还原后复跑为绿。**反证 F／G 的连接行为要分开说**：F 的绕过构造指向**不可达端口**，全程不连任何
可达数据库；G 改的是期望库名，其实连用例**确实连接了 `starway_test`**，但只执行
`SELECT current_database()`（库名查询），探测闸门用例断言写入计数为 0——两者都**没有执行任何
DDL**，也没有为了反证在开发库上执行任何 DDL。（该事实由 `falsify_e.log` 的红输出记录：
"Go 实连探测返回的库是 `starway_test`"。）

### 10.1 反证 B 的返工：现在真的命中"零调用"断言

早先版本的反证 B **转红在错误帧断言处就停了，没有走到计数断言**——那样得到的证据只能说明
"闸门去掉后行为变了"，**不能**说明"零调用计数断言被触发"。本轮做了两处返工：

1. **断言重排**：把"出现 error 帧"从抢占式的致命断言改为同一次运行里并列报告的非致命断言，
   计数断言不再被它挡住。
2. **补正向对照**：在**充分状态**下要求 `context_load`／`vision_model`／`vision_download` 至少各发生一次。
   缺这条，"零调用"也可能只是计数没埋上、永远为真。正向对照的计数按本场景真实经过的链路选，
   **不含 `answer_stream`**——该计数只由自由文本假流式客户端递增，结构化解答路径不会调用它，
   放进正向对照会把合法分支判成失败（这是计数器选错，不是闸门失效）。

返工后重跑的实际结果（补丁生效、`runtime_executor.py` 摘要在补丁后变化）：

~~~text
ai_image_e2e_integration_test.go:2033: 计数 context_load 期望 0，实际 1
ai_image_e2e_integration_test.go:2033: 计数 plan 期望 0，实际 1
ai_image_e2e_integration_test.go:2033: 计数 solution_draft 期望 0，实际 1
ai_image_e2e_integration_test.go:2033: 计数 solution_verify 期望 0，实际 1
ai_image_e2e_integration_test.go:2036: 事件流出现 error 帧：agent_runtime_failed / AI 服务暂时不可用，请稍后重试
--- FAIL: TestAIImageEndToEnd_Integration/non_sufficient_gates/needs_clarification
--- FAIL: TestAIImageEndToEnd_Integration/non_sufficient_gates/needs_reupload
~~~

即：**计数断言确实被触发**（四个计数各自从 0 涨到 1），错误帧观察也在同一轮并列报出。
两个非充分子用例同时转红。

## 十一、文档同步清单

| 文档 | 同步内容 |
| --- | --- |
| `README.md` | 主线图片流程、环境分工、先上传后提问、三态、Redis 清理暂停、安全与已知限制；未把旧 `/ask`、旁路或复习写成支持图片 |
| `docs/ai_conversations.md` | 实际接口／JSON／状态码／错误码、请求指纹与重试／澄清语义、有序历史字段、过期与可用性；**预览地址与内部 `fetch_url` 明确分开** |
| `docs/AI图片输入_设计冻结与面试知识.md` | 实施状态与实际接口，Runtime 1.4、缓存一致性、`repaired`、澄清专用来源指纹；**新增 12.1 节**记录错误路径日志回溯与异常原文的**两层修复**（sink 开关 + 16 处调用点）与**残留 8 处**的边界，并在 14.2 节补上对应的测试口径 |
| `docs/AI图片输入_完整执行方案.md` | 全阶段实施状态；保留冻结非目标与后续迭代 |
| `.env.test.example` | 新增测试依赖变量的无密钥占位说明 |
| `.env.example`（两仓库） | 核对为确无缺口，**未修改**；未新增任何生产调试开关 |
| `docs/roadmap.md`／`starway后续计划.txt` | 仅同步本阶段工程完成、真实模型效果待人工、下一阶段仍按已讨论路线 |
| 本文件 | 阶段持久文档 |

口径提示：分析 JSON 内部的 `schema_version = "1"` 与持久化列使用的 `vision-analysis-v1`
是**两个不同口径**，文档中不混用。

## 十二、敏感信息扫描结论

### 12.1 合成控制项（先证明扫描真的会命中）

10 条规则各配 1 条合成样本，全部命中；另配 1 条干净文本作为**误报控制**，命中为 0。
自检通过，说明"没扫到"不是规则失效造成的假象。

规则集：带凭据的连接串／模型密钥／云厂商访问密钥／JWT／对象存储签名参数／私钥块／
硬编码口令字段／base64 图片载荷／生产对象键格式／本机绝对路径。扫描只报文件名、规则名与长度，
**从不回显命中内容**，脚本内不写任何真实连接串或密钥。

### 12.2 实际结果

| 扫描对象 | 结果 |
| --- | --- |
| 本轮日志一（`starway-agent/logs/app_2026-10-01.log`，231 909 字节 / 1 332 行：全量 pytest、端到端与返工前的运行） | 命中 51 处，**全部**为"本机绝对路径"；凭据／密钥／JWT／签名／摘要／对象键／Base64 **均为 0** |
| 本轮日志二（`starway-agent/logs/app_2026-10-02.log`，107 370 字节 / 599 行：返工后的聚焦与全量运行） | 命中 8 处，**全部**为"本机绝对路径"；其它规则同样为 0 |
| 日志中的内部契约字段 | 两份日志逐字段计数：`fetch_url`＝0、`sha256`＝0、`data:image`＝0、`X-Amz-Signature`＝0、`object_key`＝0 |
| 日志中的合成标记 | 消息标记 23 处（日志一）＋3 处（日志二）、局部变量标记 7 处（日志一）＋0 处（日志二）。逐行核对来源：**全部**是测试内**正向对照**用例与**反证运行**（把修复临时改回 `logger.exception` 的那几次）的刻意写入，没有一处来自真实节点的失败路径——真实节点的判定是在日志**增量**上做的，且被反证 A～C、H、J 证明该增量断言确实能被触发 |
| 两份日志的去向 | 按 12.3 第 4 条在提交前删除，不入库 |
| 普通历史响应（`GET /conversations/:id/messages`） | 无禁止标记；扫描带空证明防护、形状守卫与正／负控制项 |
| 运行响应（`GET /agent-runs/:request_id`） | 无禁止标记；守卫要求响应确属本轮运行且带本轮图片快照 |
| 本轮暂存差异（根仓库 369 154 字节 + 子模块 141 586 字节，导出仓库外后扫描） | 命中 18 处：**11 处"本机绝对路径" + 7 处"带凭据的连接串"**；逐处核对后**全部**落在允许位置（见 12.3 第 5、6 条），**真实泄漏 0 处**；其余 8 类规则（模型密钥／云厂商密钥／JWT／对象存储签名／私钥块／硬编码口令／Base64 图片载荷／生产对象键）命中**均为 0** |

### 12.3 允许位置与脱敏边界（明确写进报告的允许字段名单）

1. **`ai_images` 内部元数据**允许保存对象键与摘要（数据库列，不是响应字段）。
2. **专用 preview 响应**允许返回浏览器用的短时签名。
3. **任务 15 孤儿扫描的手工夹具**允许出现前缀 `ai-images/integration/<后缀>/`。
4. **测试进程日志**允许出现本机绝对路径（工作树文件路径），且该日志在提交前删除、不入库。
5. **用户自撰源文档的抬头**允许出现本机绝对路径：`AI图片输入_完整执行方案.md` 的"工作目录／项目／
   执行前必读"三段是用户源文档原文（与主检出同文件逐字一致，2026-09-25），按卡片 §三
   "获批的源文档纳入文档白名单"原样带入，不改写用户内容。暂存差异里 11 处本机绝对路径中，
   10 处来自这三段与其中的 `Set-Location` 命令；余下 1 处是差异文件的 hunk 头（`@@ … @@`
   后跟 `Set-Location` 加一条本机路径，git 取上下文行当函数名的产物），不是被提交的仓库内容。
   本报告以内层引用说明该 hunk 头时一律用占位符转写，不让报告自身成为命中来源。
6. **形如连接串的合成占位**允许出现。本轮暂存差异里"带凭据的连接串"共 **7 处**，逐处列明：
   - `starway-backend/.env.test.example` ×1：`TEST_AGENT_RUNTIME_DATABASE_URL` 的只读占位——主机
     `localhost:5432`、库名 `starway_test`，用户名与口令都是全大写说明文字（只读账号模板），
     属卡片 §九 明确允许的"无密钥占位说明"；该判定由独立分类器给出，分类器带 2 条**反控制项**
     （形如真实凭据的样本必须判为"需要人工确认"），防止放宽口径后把真实凭据一起放行。
   - `starway-backend/cmd/server/ai_image_e2e_integration_test.go` ×4：守卫用例自造的串——
     注释里的形例（单字母占位）、正向用例的 `probe_user`＋字面量口令 `placeholder`＋本机回环地址、
     负向用例把库名换成 `/starway`、以及带 `%s` 拼装的绕过构造（`guard_probe_user`＋同一口令，
     地址指向**不可达端口**）。
   - `starway-agent/tests/test_ai_image_e2e_runtime.py` ×1：探测失败用例里指向 `127.0.0.1:1` 的同类串。
   - 本报告自身 ×1：说明绕过构造时一律用尖括号占位（`<用户>`／`<口令>`／`<地址>`），不带真实取值。
   这些串里的账号名在测试库上**不存在**（只读账号是模板名），口令是字面量 `placeholder`，
   主机是本机回环或不可达地址，**不构成凭据**；测试与守卫都只从环境变量读取真实 DSN。
7. **测试日志里的合成标记**允许出现：`SYNTHETIC_NODE_MESSAGE_MARKER_…`／`SYNTHETIC_NODE_LOCAL_MARKER_…`
   只在本测试文件内构造，逐行来源核对为正向对照与反证运行的**刻意写入**（见 12.2）；该日志按第 4 条
   在提交前删除。**不含**任何真实用户内容、模型输出或内部契约字段。

明确**不得**出现的位置：普通历史响应、运行响应、分析 JSON 与非预期字段中不得含内部读取签名、
对象键、摘要、Base64 载荷、模型原始输出或密钥。本轮扫描结果为 0 命中。

### 12.4 错误路径的异常回溯与异常原文：本轮返工已修复

**第一层发现（第一轮返工已修）**：`services/runtime_stream_service.py` 的 `except Exception` 分支
调用 `logger.exception`，回溯格式化会**展开抛出点的栈帧局部变量**，把 `VisionAnalysisResult`
的字段写进日志（10 行）。本轮该值是假模型的合成模板文本，换成真实模型就会把模型派生分析文本落盘。

**第二层发现（本轮返工的核心）**：只把这一处改掉不够。问题有两层，而且**互相独立**：

1. **全局默认**：`core/logger.py` 建 logger 时没关 loguru 的默认渲染，`diagnose`／`backtrace`
   默认开着——**任何**走 Loguru 的 `logger.exception` 都会连同栈帧局部变量一起打印，此类站点全仓共
   **11 处**；其余 **5 处**走标准库 `logging`（带 `exc_info` 时异常原文会进 `exc_text`）。合计 16 处。
2. **关掉这两个开关仍不能消除异常文本泄露**：异常原文（`str(exc)`）是**消息的一部分**，
   `diagnose=False` 只挡栈帧局部变量，挡不住它。`main.py:120` 更是**直接把异常原文插进日志**：
   500 全局兜底的 `原因:{exc}` 那一行。本轮用合成标记在**两个输出渠道**上分别验证了这两层。

**处置（本轮返工；两个动作都做，任一单独做都不够）**：

| 动作 | 范围 | 内容 |
| --- | --- | --- |
| 根部关渲染 | `core/logger.py` 的控制台与文件两个 sink | 显式 `diagnose=False, backtrace=False`，并写明这只挡栈帧局部变量、不挡异常原文，调用方仍不得回显 `{exc}` |
| 调用点改写 | §12.4 原列的 16 处（13 个文件；**11 处 Loguru + 5 处标准库 `logging`**）+ `main.py` 相邻的一行直接打印 | 一律改为 `logger.error`，只记**固定描述 + 安全错误类型名（`type(exc).__name__`）+ 必要编号**（`request_id`／`username`／`memory_id`／`step_id`）；异常原文、`args`、`repr`、模型内容一律不回显 |

改后全仓（排除 `.venv`／`logs` 与测试）**已无生产 `logger.exception` 调用**——`grep` 命中的只剩
注释与测试里刻意模拟"修复前写法"的正向对照。

**验证（合成标记 + 双渠道 + 三个真实节点）**：

| 项 | 内容 |
| --- | --- |
| 覆盖范围 | 三个**真实工作流节点**的失败路径（最终回答生成、问题规划兜底、结构化草稿生成），不是只测外层流服务；前两个走 loguru 站点，第三个走标准库 `logging` 站点 |
| 合成标记 | 两个标记只在本测试内构造：一个进异常文本与异常 `args`（回显文本就泄露），另一个**只存在于抛出点的栈帧局部变量**（只有展开栈帧才可能出现） |
| 两个输出渠道 | 控制台（生产 sink 绑在 pytest 采集对象上无法直接读，改用**参数完全一致的镜像 sink** 读同一 logger 的输出）与文件（`logs/app_*.log` 的增量，且断言增量非空，防止"本次没写日志"变成空证明） |
| 配置层钉子 | 直接断言两个 sink 的 `_exception_formatter._diagnose is False`／`_backtrace is False`，防止后人把开关改回去 |
| 正常分类可见性（正向对照） | 断言日志里**仍有**固定描述、错误类型名与请求编号——修的是"不回显内容"，不是"看不见错误" |
| 对照 1（loguru 旧写法） | 同样的判定口径套回 `logger.exception`：消息标记与局部变量标记**都会**被写出来——"缺席"是修复的结果，不是采不到 |
| 对照 2（默认 diagnose） | 未关 `diagnose` 的 sink：局部变量标记**会**出现——证明该标记确实只有栈帧展开才会泄露 |
| 对照 3（标准库） | 标准库 `logger.exception` 会把异常原文写进 `exc_text`；只看 `record.getMessage()` 会漏判，故断言合并 `getMessage() + exc_text + caplog.text` |
| 行为反证（三项，一次一个补丁） | ① 改回 `logger.exception` → 工作流节点用例转红；② 把 sink 开关改回默认 → 钉住配置的用例转红；③ 把标准库节点（`generate_solution_draft.py`）改回 `logger.exception` → 标准库用例转红。三项均按字节还原并复跑通过 |

**残留披露（超出本轮授权范围，如实记录未改）**：全仓还有 **8 处**日志会写出异常原文或模型全文，
按"只处理 §12.4 的 16 处 + `main.py` 相邻一行"的授权边界，本轮**未动**：

| 文件 | 行 | 内容 |
| --- | --- | --- |
| `agent/extractors/openai_math_extractor.py` | 120–125 | `logger.warning(..., str(exc), content[:2000])`：**直接打印模型原始输出** |
| `agent/extractors/openai_math_extractor.py` | 144–149 | 同类，打印 `json_payload[:2000]` |
| `agent/modelers/openai_physics_modeler.py` | 144–150 | 同类，打印 `content[:2000]` |
| `agent/modelers/openai_physics_modeler.py` | 170–176 | 同类，打印 `json_payload[:2000]` |
| `agent/solvers/openai_solution_generator.py` | 169–174 | 同类，打印 `content[:2000]` |
| `agent/nodes/extract_calculation.py` | 70–73 | `logger.warning(f"…：{exc}")`——受控领域异常 `MathTaskExtractionError` 的文本（消息由本仓代码撰写，不含模型原文） |
| `agent/nodes/generate_solution_draft.py` | 69–72 | 同类，`SolutionDraftGenerationError` |
| `agent/nodes/model_physics_problem.py` | 110–113 | 同类，`PhysicsModelingError` |

前 5 处是**同一类**（"模型输出不可解析"时的诊断日志，为排查 JSON 解析失败而打印原文），
正确修法是只记长度／哈希／结构摘要；后 3 处是**受控领域异常**，其文本是分类信息而非模型内容，
属"正常错误分类可见性"，本轮刻意保留。两类都不在 12.4 原清单内，**不扩权、不改**，列为后续项。

另外两处也如实记录：`.env.test.example` 中的 DSN 命中均为**无密钥占位**；`README.md` 与
`ai_conversations.md` 中的本机绝对路径命中**全部是改动前既有内容**（已用
`git diff | grep '^+.*[A-Za-z]:[\\/](computer|Users)'` 核对，新增行 0 处）。

## 十三、人工真实模型验收准备（本阶段不做收费调用）

**已自动验证 vs 未验证**必须分开看：

- **已自动验证（假模型控制流）**：上传／幂等／预览／删除、越权与边界、有序多图、三态分流、
  非充分在**任何下游调用前**结束、澄清继续运行、兼容重试在下载前复用、不兼容重算、
  缓存与数据库一致、下载／模型／协议各类失败分支、补偿与孤儿、到期与墓碑、租约接管与版本栅栏、
  停止收尾与字段安全。上述证据来自确定性假模型与真实生产代码路径。
- **未验证（真实模型读图质量）**：真实视觉模型对真实图片的理解质量、几何标注识别、
  含糊图片的澄清措辞是否合理、不可读图片的重传提示是否可操作。**这些无法由假模型代替。**

后续由用户提供用例时，再给完整中文步骤、命令与重点预期，届时单独确认收费调用次数与预算。
现在只列方向、观察点与待验证清单：

| 待验证项 | 观察点 | 对照预期 |
| --- | --- | --- |
| 清晰单图 | 结论应为 `sufficient`，正文进入解题 | 分析 JSON 三态与正文一致 |
| 多图顺序 | 顺序影响问题理解，投影保留次序 | 换序后理解随之变化 |
| 几何明确标记 | 标注的角度／边长被正确读出 | 与人工读数一致 |
| 不能凭外观推断 | 不应把外观当已知条件 | 不出现"看起来很相似"式推断 |
| 局部歧义澄清 | 结论应为 `needs_clarification`，问题可操作 | 正文即澄清问题，回答增量为零 |
| 不可读重传 | 结论应为 `needs_reupload`，原因具体 | 正文即重传原因，回答增量为零 |
| 分析修复与技术错误 | 一次修复能纠正的记录 `repaired` | 持续不合协议则失败而非静默降级 |
| 兼容重试复用 | 同图同题重试不重新下载与读图 | 兼容三字段逐字一致才复用 |
| 澄清后的新运行与历史 | 新运行继续主线，历史可见两轮 | 澄清专用来源指纹不与普通重试共用 |
| 原图过期后重传提示 | 预览不可用，重传提示可操作 | 历史仍保留该轮消息与分析 |

## 十四、已知限制与不在范围

- **TOCTOU**：预览授权与对象实际存在之间仍存在时间窗口，属既有设计边界。
- **Redis 租约**：租约依赖 Redis 可用性；不可用时孤儿扫描跳过本轮（安全优先于覆盖）。
- **枚举内存**：键枚举使用游标，单轮仍会把命中的键读入内存，超大批量时需要分页上限。
- **任务 14 已披露事项（原文保留，不在本卡"补证明"）**：任务 14 的反证脚本 `t14_counter_proofs.sh`
  旧版第 23–28 行按 `nspname ~ '^(aiclean_|aiinteg_)'` 枚举并 `DROP` 了**两个 schema**
  （`aiclean_b9b7abbb9326`、`aiclean_936e3692545d`）。该次删除只在控制台打印过、**stdout 未落盘**，
  没有可独立引用的日志；两个名字只在任务 14 的报告与会话记录中留档。
  归属证据只到"结构相符"：`aiclean_` 建 schema 的助手只存在于本任务新写的测试文件中，
  反证 ④ 以 `-timeout 45s` 终止用例时 `t.Cleanup` 不执行、两次超时运行各留下一个 schema，
  与"恰好两个且均为 `aiclean_` 前缀"相符；但随机后缀无法把名字与某一次运行一一对应，
  "前缀匹配"宽于"可证明由本轮创建"，也无法独立排除其他进程在同一时刻创建同前缀 schema。
  **因此这不是严格的归属证明。** 处置：该段已停用（改为只读发现、不再执行删除）；任务 14 起隔离
  schema 在创建时用 `t.Logf` 记录精确名，删除只按该精确名执行。任务 14 的报告**不再声明**
  "未触及其他测试数据"等未经证明的结论。
  本卡按办理要求**保留该披露原样**：不通过新清理、也不通过改写事实描述来"补证明"。
  （本节早先版本把它写成"清理删除路径曾在早期实现中出现过顺序问题"，属于改写事实，已更正。）
- **对象删除顺序**（与本卡相关的独立一条）：到期清理按"按租约领取 → 删除对象 → 写墓碑"的顺序执行，
  对象删除由精确前缀 + 显式创建键允许集合双重守卫。这与上面那条 schema 归属缺口是**两件事**，
  不互相替代。
- **错误路径日志回溯与异常原文**：本轮返工已修完 §12.4 的 16 处，并在 `core/logger.py` 关闭
  loguru 的 `diagnose`／`backtrace` 两个 sink（见 12.4）。**残留**：全仓另有 **8 处**日志会写出
  异常原文或**模型原始输出**（5 处 `content[:2000]`／`json_payload[:2000]` + 3 处受控领域异常文本），
  超出本轮授权边界，未改，已在 12.4 逐条列出。
- **不在范围**：生产代码重构、新迁移、协议升级、依赖升级、前端、历史图库、`inspect_image` 工具、
  Agent 双路径、解题 Skill、长期学习记忆建模、同一运行暂停恢复。

## 十五、对照阶段完成定义

**这张表是"证据状态"，不是批准结论。** 第二道闸门尚未由人工批准，本节**不做全 PASS 声明**，
未验证项与残留项如实单列，不用"后续限制"代替"未验证"。

| 项 | 结论 |
| --- | --- |
| 接口、数据模型、三态、澄清、重试复用 | **PASS** |
| Go 历史接口（直连 PostgreSQL，无缓存层，见第六节①） | **PASS**（字段级安全扫描 + 删图后仍可读） |
| Runtime 上下文缓存的真实命中与真实回落（6.1） | **PASS**（含标记证明与逐字段比对） |
| 原图删除后历史：消息、展示元数据、分析保留，预览不可用（6.2） | **PASS** |
| 补偿、孤儿、到期、接管、停止 | **PASS** |
| 跨语言 Redis 闭环（两处原 Skip） | **PASS**（0 Skip） |
| Go／Python 全量与真实依赖专用运行 | **PASS** |
| 行为反证（十项，一次一个补丁） | **PASS** |
| 非充分闸门的"零调用"断言 | **PASS**（含充分状态正向对照，见 10.1） |
| 测试库写入守卫（连接串预检＋驱动解析＋Go／Python 实连） | **PASS**（含"路径对、驱动错"绕过用例与零写入计数，见 9.5） |
| 文档同步（8 文档＋配置例子） | **PASS** |
| 敏感扫描（合成控制项＋实际扫描） | **PASS**（0 真实泄漏） |
| 错误路径日志泄露（§12.4 的 16 处 + 根部 sink） | **已修复**（三节点双渠道标记断言＋三项反证，见 12.4） |
| 日志残留：5 处打印模型原文 + 3 处受控领域异常文本 | **未改**（超出本轮授权边界，已逐条披露，见 12.4） |
| 任务 14 前缀删 schema 的归属证据缺口 | **未证明**（只到"结构相符"，见十四节） |
| 人工真实模型读图质量 | **未验证**（本阶段不收费调用） |
| 生产代码重构、依赖升级、前端等 | **不在范围／后续项** |

## 十六、过程披露（供审查判断可信度）

- 本卡开始时卡片 §2.1 记录的任务 15 状态为"十文件已暂存但未提交"；实际执行前先完成并核对了
  任务 15 的提交（`1296eac`），未把任务 15 的改动混进本卡。
- Python 侧在本工作树没有 `.env`：`core/database.py` 在**模块导入期**就 `load_dotenv()` 并
  `create_async_engine(DATABASE_URL)`，因此收集阶段会直接崩溃。按既有批准口径，把测试 DSN 与
  必要凭据**注入进程**（不把 `.env` 复制进工作树、不打印取值），并把所有运行时 DSN 统一钉在
  测试库与测试 Redis 上。
- 反证 B 的转红位置与计划不同（见第十节），已如实记录而非按计划宣称。
- **行为反证触碰了白名单外的文件，全部是临时补丁且已按字节还原**：反证 B 改的是
  `services/runtime_executor.py`，反证 D 改的是 `internal/repository/ai_image_repository.go`，
  反证 E 改的是 `internal/storage/s3.go`。三者都不在本卡白名单内。做法是：补丁前存字节备份与 sha256，
  锚点必须**恰好命中 1 次**才允许写入（0 次或多次一律非零退出，杜绝"补丁没命中却报通过"的空证明），
  跑完立即用备份字节还原并复验 sha256 一致，随后复跑为绿。这三个文件在工作树里相对 `HEAD`
  **没有任何改动**（`git status`／`git diff` 为空）。本轮新增的反证 F～J 落在
  `cmd/server/ai_image_e2e_integration_test.go`、`agent/workflow.py`、`core/logger.py`、
  `agent/nodes/generate_solution_draft.py`——**四者都在本轮批准的白名单内**，同样按"精确命中 1 次 →
  跑红 → 按字节还原 → 复跑绿"的纪律执行，还原后 `git diff` 只含正式修复内容。
- **本报告自身修正过的事实**（发现即改，不保留原说法）：① 早先写"假依赖只有模型本身"，实际还有
  未触达的 501 处理器桩、恒放行的准入替身、空记忆检索与计算／校验桩，已按实际装配改成明细表；
  ② 早先把 Go 历史接口的读取与 Runtime 上下文缓存的读取混在一条里说，二者读的不是同一个键、
  也不是同一段代码，已拆成两条并分别给证据；③ 早先写"当前版本的 `-json` 输出不包含子用例级别的
  action 事件"，实测不成立（子用例级 `run`／`pass` 事件各 18 条），已删除错误说法并写入口径更正；
  ④ 早先写"清理删除路径曾出现过顺序问题"，这是对任务 14 披露的改写，已改回原文披露（前缀删 schema
  的归属证据缺口）；⑤ 早先表格在安全缺陷尚未处置、所需证据尚未齐备时给出全 PASS 观感，
  已改为"证据状态"并把未验证／未证明项单列；⑥ 早先把"反证 F／G 全程不连任何可达数据库"合成一句，
  实际 F 的绕过串指向不可达端口、G 的实连用例连接了 `starway_test` 只做库名查询（`falsify_e.log`
  记录），已拆开更正；反证 J 的目标文件早先写成 `render_solution_draft.py`，实际触发的是
  `generate_solution_draft.py`（`falsify_c.log` 记录），已更正；⑦ 日志渠道分类早先写
  "12 处 loguru／4 处标准库"，逐文件核实的实际为 **11／5**（`core.logger` 的 Loguru 11 处 +
  标准库 `logging` 5 处），报告与测试文件注释均已更正。
- **正向对照选错过计数器**：10.1 的正向对照最初把 `answer_stream` 放进要求"至少发生一次"的名单，
  结果充分状态下它是 0，用例转红。原因是 `answer_stream` 只由自由文本假流式客户端递增，
  而 `sufficient_single` 走的是结构化解答路径、不会调用它。这是**计数器选错**，不是闸门失效；
  改成 `context_load`／`vision_model`／`vision_download` 后对照成立。该教训已写进 10.1。
- 历史响应字段扫描在实现过程中先按 `"messages"` 猜测响应形状而失败；改为按生产结构体
  `conversationMessageListResponse` 的真实字段（`items`／`total`）与运行响应
  `agentRunTurnResponse` 的真实字段（`run`／`user_message`／顶层 `images`）重建守卫，
  并加了正／负控制项，避免空证明。
- **数据库守卫的第一版为什么不够**：第一版只检查连接串**路径**里的库名，评审给出的绕过是
  `?dbname=` 查询参数会覆盖路径——只用字符串形状判断就守不住。本轮先写一个用例把 pgx 的这个
  行为钉成事实（解析结果确实等于查询参数里的库名），再改成"预检 → 驱动解析复检 → Go 实连 →
  Python 实连"四层，后两层是**对真实连接结果的独立判断**，不再依赖连接串长什么样。
- **日志修复的两层教训**：第一轮只把 `runtime_stream_service.py` 一处从 `logger.exception`
  改成 `logger.error`；本轮才发现第二层——**只关闭 `diagnose`／`backtrace` 并不能消除异常文本
  泄露**，异常原文是消息的一部分。所以处置必须两件事同时做，验证也必须用两个合成标记分别覆盖
  "异常消息里的内容"与"只存在于抛出点局部变量里的内容"，并在控制台与文件两个渠道各查一遍。
  中间还先用一个独立探针脚本确认了 loguru 的 `diagnose` **只展开失败行引用到的变量**，
  才定下"局部变量标记只在帧展开时出现"这个口径——这是实验结论，不是从文档推断的。
