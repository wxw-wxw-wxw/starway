# Starway 前端展示 · 批次 D：AI 旁路追问与固定上下文

日期：2026-10-16。交给 DeepSeek 执行。本文只规定下一批实现，不表示已经实现或授权提交。

基线：主检出 `D:/computer/project`，批次 C 已验收并提交 `271e901d56429ce435cda565a89f7e511411aed9`。交付目录 `D:/computer/project/starway-web`。C 最终正式测试 28 文件、449 条；这是历史基线，不要求凑固定增量。

## 1. 目标、范围与执行方式

交付一条简单可用的桌面链：**从主线已完成回答打开旁路 → 连续追问 → 查看历史、失败核对与显式重试 → 返回主线；设置、替换、解除当前会话 Pin，刷新后恢复。** 不做新的 AI 引擎或复杂窗口系统。

- 工程修改限 `starway-web/**`；允许必要 API/DTO、旁路状态与组件、工作台入口、路由导航、测试，以及共享传输层的最小适配。复用 A 的认证作用域、B 的 SSE 有界读取与安全 Markdown、C 已验证的资源归属/操作票据思想，不另建第二套认证或流解析器。
- 不改 Go/Python、数据库、迁移、`.env`、权限、存储策略或模型开关；不做 E/F/G、复习题目追问页面、旁路图片输入、任意文本选区服务端锚定、多标签同步或新增关闭线程接口。
- 本卡普通实现中途不设人工闸门。先核契约，按功能链自主实现，集中自查/补修，最后交报告人工验收。不暂存、提交、推送、更新 gitlink 或清理历史数据/日志/工作树。
- 保留已有用户改动与服务。若工具要求工作树隔离，必须从本次 C 提交继续，最终安全交付到主前端目录并比对，不能拿旧 A/B 工作树覆盖 C。
- 偏好最小可演示实现：AI 工作台右侧单个旁路面板（或抽屉），头部显示锚点，内部问答和输入；主线顶部一个 Pin 区。无需新依赖、全局状态库或大型组件重构。

先读根目录 `Starway_开发协作与学习规则.md` 的现行轻量流程；开工时核对真实 HEAD、未提交改动和本卡接口。不重读全部 Agent 返工史。

## 2. 必须核对的真实契约

依据：Go `internal/router/router.go`、`internal/handler/{side_interaction,conversation_pin,conversation}.go`、对应 service/repository，以及前端 `src/{auth,api/ai,stream,workbench,components/ai}`。下面均为 `/api/v1` 相对路径，开工仍核实际响应，不能拿主线 DTO 直接猜旁路形状。

| 能力 | 方法与路径 | 请求 / 成功响应要点 |
|---|---|---|
| 创建或取得锚点线程 | POST `/conversations/:conversation_id/side-threads` | `{anchor_message_id}`；新建 201、已有 200；直接返回 thread，不是主线 turn |
| 线程列表 | GET 同上 | `limit/offset`；`items/limit/offset/total/has_more` |
| 单线程 | GET `/side-threads/:side_thread_id` | thread 元数据，含会话和锚点 ID、version、关闭/删除时间 |
| 删除线程 | DELETE 同上 | JSON `{expected_version}`；200 返回已删除 thread；不是 204，也没有独立 close/reopen 路由 |
| 创建旁路轮次 | POST `/side-threads/:side_thread_id/interactions` | `{request_id,content,memory_search_mode?}`；202 `{thread,interaction,run}` |
| 轮次历史 | GET 同上 | 分页 `items/limit/offset/total/has_more`；每项含 `latest_run`，可缺省 |
| 单轮次 | GET `/side-interactions/:interaction_id` | interaction + 可选 latest_run；不是 `{user_message,assistant_message,run}` |
| 主动重试 | POST `/agent-runs/:request_id/side-retries` | URL 是父 request_id；正文新 `{request_id,memory_search_mode?}`，不重传问题；202 返回 interaction + latest_run |
| 请求号核对 | GET `/agent-runs/:request_id` | 通用运行查询；旁路两条主线消息可能为空，不能用 B 的必有双消息 parseTurn 硬读 |
| 输出流 | POST `/agent-runs/:request_id/stream` | 同一流入口，按后端 mode 分流；复用有界 fetch SSE，不用 EventSource |
| 读取 Pin | GET `/conversations/:conversation_id/pin` | 200 Pin 元数据；明确 `conversation_pin_not_found` 才是“无 Pin” |
| 创建/替换 Pin | PUT 同上 | `{message_id,message_version,expected_version}`；首次 expected_version=0 → 201，替换用当前 Pin version → 200 |
| 解除 Pin | DELETE 同上 | JSON `{expected_version}`；204，无 JSON 正文 |

旁路问题按后端 trim 后 1–5000 个 Unicode 字符；记忆检索仅 off/auto/force，省略为 auto。UI 可保持 auto，不为此单独造复杂设置。旁路没有 answer_mode、image_ids 或 source_run_id 输入，不能从主线表单顺手传播。

线程锚点是**当前用户主会话中已完成助手消息的完整 message.id**，不是 run.id/request_id、前端临时气泡编号或任意选中文字。Pin 同样绑定完整助手消息和它的真实 message.version。未落库、失败、仍输出的内容不得出现可用入口。不要混淆“旁路追问”和 B 的“补充并继续主线”。复习专用建线程路由留给 F，不放宽普通入口冒充复习支持。

## 3. 最小界面与正常闭环

1. 在符合条件的主线助手气泡提供“围绕这条回答追问”和“固定为上下文”；没有真实版本/归属时先取权威消息，不能猜 version=1。
2. 打开旁路先创建/取得线程，再加载历史。面板固定展示所属会话、锚点摘要和“查看原回答”；截短仅用于展示，不能把截短正文冒充服务端锚点。旧锚点不在当前历史页时，允许明确显示“原回答不在当前页”，不得拿另一条回答替换。
3. 可多轮追问、分页查看历史、显式刷新、停止接收、核对状态、对允许终态显式重试。每轮按 interaction.id 展示问答，重试更新该轮最新运行，不重复造气泡或改主线历史。
4. 旁路列表可重开已有线程；刷新后靠服务端列表/详情恢复，不把私密正文/token 写进 URL 或 localStorage。可以只持久化非敏感定位 ID，也可以完全靠服务端列表。
5. 删除线程二次确认，使用本线程最新版本；活跃冲突/版本冲突显示受控提示，保留现有内容，用户显式刷新后再决定。关闭抽屉只关闭界面/接收，不等于删除或服务端已取消。
6. 会话 Pin 区展示已知固定消息定位、版本和偏离提醒。支持设置、替换确认、解除确认、显式刷新。Pin 接口只有元数据，不自造 body 字段；只有拿到匹配 message.id/version 的真实正文才显示完整内容。
7. 收到 notice.code=`pin_drift` 显示非阻塞提醒，用户自行决定是否换 Pin；不自动解除、替换、重发问题或把提醒文字拼进答案。

## 4. 四类关键不变量：实现前成组考虑，避免逐轮打补丁

### 4.1 所有权与可操作性

- 每次读写/流在首个 await 前固定认证代次、会话、线程、interaction、request/run 身份及所需版本。回调、错误、finally、核对结果和页面切换均检查各自归属；旁路结果永不写入主线 activeRun/message。
- 认证变化立即清理旁路与 Pin 私有状态、草稿、错误和未决意图；页面/会话/锚点/线程切换作废旧作用域，取消监听及时回收。组件复用和 A→B→A 都要覆盖，不只靠关闭抽屉才清理。
- 就绪状态只来自已接纳的资源读结果；读取中/失败不是“无 Pin/无历史”。老请求不得打开新资源写入口。pending 按操作票据登记，旧 finally 只结算自己；不得把新资源永久锁住或过早解锁。
- 主线和旁路可独立接收；服务器可能因会话活跃旁路约束返回 `side_active_run_conflict`，展示真实限制，不承诺多旁路线程可无限并发，也不把整个应用串行化来掩盖串线。

### 4.2 写意图、未知结果与重试

- 新轮次/重试首次 await 前冻结新 request_id 和完整请求事实；父 request_id 与新 request_id 严格区分。双击零重复；回执核对线程/轮次/运行 mode=side、request_id 及关联字段后才接纳。
- 请求超时/断连/5xx 可能已创建：保留同号冻结意图，先按原 request_id 查运行，不生成新编号自动重发。通用查询的 mode/会话/side_interaction_id 必须匹配；随后用准确 interaction 读取答案。仅 latest_run 不等于原运行，重试切换后尤其不能误认。
- 没拿到 interaction.id 的未知创建仍必须能按 request_id 核对；不要仅实现“有 ID 时能恢复”。404/未查到不等于先前 POST 绝未执行，不能自动换号。提供保留原意图的显式核对/同号重放选项；恢复失败如实保持未知。
- 明确校验拒绝可以释放意图保留草稿；409 按固定码处理，不自动覆盖或循环；429 尊重 Retry-After。旁路创建当前可能先走准入再判仓储幂等，不声称同号重放必然零限流消耗，更不能自动密集重放。
- 主动重试只对服务端允许的 failed/cancelled 等实际终态，URL 走 side-retries，继承问题；不复用主线 retries，不因任何 503 就自动重试模型。新运行/未知运行未核对前不连续创建下一轮。

### 4.3 SSE、答案与退出

- 复用 B 的字节解码、帧上限、无进展/总时长上限、主动 reader.cancel、响应头/错误正文有界读取、完整尾部验证；共享层扩展必须保留 B 既有承重测试。
- **旁路合法 completed 不带 main_result**，正文来自 delta 汇总/权威 interaction.answer_content；不是 dual_path 主线结果，不能强加核查强度/候选身份。反过来旁路不得接受 main_result/视觉结果冒充合法完成。
- 流式 delta 可显示为“生成中草稿”，先不视为已完成答案；终帧只暂存候选，完整尾部合法才正式接纳。断流/取消/尾部坏帧撤销未确认正式展示，按原运行核对权威完成与答案，不把半截草稿写成历史事实。
- 覆盖正常完成、错误终帧、空 EOF、半帧、终帧后事件、运行号不符、停止/切换、源不响应取消与迟到回调。停止接收只承诺前端释放，不假称服务端预算已关闭；不新造取消接口。

### 4.4 Pin 版本与未知写回

- 明确读到 `conversation_pin_not_found` 才允许 expected_version=0；403/其他404/网络失败/尚未读取均不能当“无 Pin”。使用读取到的 Pin version，不与 message.version 混用，不本地自增。
- 替换/解除在首次 await 前冻结会话/目标消息/两类版本。409 `conversation_pin_version_conflict` 保留用户选择，提示显式重读，不自动“取新版本再覆盖”。消息不合格/归属错误按真实固定码显示。
- PUT/DELETE 回执丢失需先重读权威 Pin；读回不清楚就标“未确认”，不显示成功、不自动重复修改，也不凭页面上旧消息判定已解除。会话切换后旧响应不得更新新 Pin 或新提示。

## 5. 分层测试与最小承重矩阵

开发期只跑受影响测试。以下覆盖同族正反对照，不要求每个普通按钮做反证，不凑数量：

| 组 | 至少证明 |
|---|---|
| 真实 DTO | 201/200 建线程，202 新轮次联合响应，202 重试单轮次响应，列表 latest_run 可缺省，通用运行两消息为空，Pin 204 空体；非法类型不当未知 |
| 状态归属 | 主线/旁路同时回调互不污染；会话/线程切换、A→B→A、账号退出再登录、旧200/错误/finally均不能污染当前，当前资源仍可继续操作 |
| 写意图 | 双击一写；未知创建无 interaction.id 时同号可核对；错号/错线程回执拒收；重试用新号且不改问题；草稿成功清理只清自己的冻结内容 |
| 发布 | 正常 side delta+completed 合法，完整尾部后仅一条正式答案；缺终帧/坏尾部/错误流不发布；已持久化完成可核对恢复，main_result 混入拒绝 |
| 取消有界 | 挂起流/错误正文不配合取消也有界；关闭旁路不停止主线；旧旁路迟到不更新新线程；未决写仍保留核对入口 |
| Pin | 无 Pin/未知/读失败区分；首次0/替换当前版本/解除204；消息版本不符、409、写后断连重读；偏离只提示；刷新恢复和跨会话隔离 |
| 展示安全 | 两类 Markdown 都只走既有净化渲染，草稿标识、未知字段、删除确认、分页末页、关闭线程只读/不可写、版本冲突保留表单 |

关键守卫做 **两项良构变异** 即可：① 去掉旁路归属/发布关键守卫，目标在“错误正文出现在另一条线/错误答案被发布”的业务断言转红；② 去掉 Pin 当前会话/版本保护，目标在“发出错误版本/错会话写或污染当前状态”转红。每项配正常对照绿、字节恢复后绿；编译错误、零命中、另一层提前拦住不算证明。若单点受双重防御掩盖，选能区分该层责任的测试，不删更多生产守卫求红。

最终在交付目录统一一次 `npm.cmd run typecheck`、`npm.cmd run test:unit -- --run`、`npm.cmd run build`、`npm.cmd run format:check`，每条紧接记录真实退出码。依赖未改不用反复 npm ci；改锁才验证可复现。纯前端不跑 Go/Python 全量/race/迁移。成组补修后按影响选回归，不为每个小改反复全量。

## 6. 完整启动与真实浏览器：先验依赖，不撞降级限流

必须照 [本机服务启动与就绪检查](Starway_本机联调_服务启动与就绪检查.md) 的顺序核对：现有 PostgreSQL → Redis → MinIO →（有授权的 AI Runtime）→ Go → Vite。先查端口/PID，复用已批准用户实例；不要抢端口或停用户进程。配置读取取决于 cwd 和进程环境，不能以“Redis 已开”代替后端连接成功。

基础真实 CRUD 联调可直接复用已修正、无占位凭据的测试启动器：

```powershell
# 仅校验配置；不输出配置内容。
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1' -ValidateOnly
# 仅在 8080 空闲且确需自己启动时，独立终端执行并保持运行。
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1'
# 另一终端先检查；要求 PG/Redis/对象存储分别 available。
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1' -CheckHealth
Invoke-RestMethod 'http://localhost:8080/health' -TimeoutSec 3 |
    ConvertTo-Json -Depth 4
Set-Location D:/computer/project/starway-web
npm.cmd run dev
```

该脚本固定已批准测试目标 starway_test、Redis DB15、私有测试桶，**明确关闭 Runtime**，不能拿它验证真实生成。无须前端读取 MinIO 密钥；不缺项凑占位值，不清 Redis、不换账号绕429。健康仅整体200不算就绪；任一所需依赖不可用先定位，禁止继续不断登录/提问。

如已有明确授权的完整 AI 环境，按启动说明第3/4节从正确目录启动 Python `python -m uvicorn runtime_main:app --host 127.0.0.1 --port 8001 --env-file .env` 和 Go `go run ./cmd/server`；使用既有受控配置、同库只读账号及内部共享密钥，Go local Cookie/Origin 固定 `http://localhost:5173`。再要求 agent_runtime=available。旁路不依赖开启主线双路径名单，不擅自开关、改 thinking 或消耗付费模型。

真实浏览器最小走查：用**用户已批准测试账号/合成会话与已完成助手消息**，从页面进入旁路 → 真 API 创建/取得线程、历史/分页、发问202、显式 stream POST（Runtime 不可用时如实标503）→ 刷新重开 → Pin首次/替换/解除与刷新读回 → 删除本轮合成线程。Pin 消息与版本必须从真响应取得；不能直接 SQL 插一条“完成答案”伪装生成。不得使用新账号、提权、改既有角色；缺合适完成消息时尽早一次性说明，继续不阻塞的开发。

正常生成与并发退出展示可复用已有 CDP 网络层注入受控 side SSE，验证真实 DOM 中主线保持、旁路答案/公式可见、停止与迟到隔离、Pin提醒不改Pin；**不得向生产代码/VITE配置增加假AI开关**。证据按真Go CRUD、浏览器受控流、真实模型三类分开。没有付费授权时不要求真实模型调用，但不能把503或受控流叫“真实生成已通过”；真实CRUD若无合格来源则列为具体未验，不假绿。

测试写入仅限批准测试环境中本轮有归属的合成线程/轮次与 Pin；Pin 设置/解除会改会话事实，使用专属合成会话，不碰用户既有会话。通过公开接口删除本轮专属线程是本卡验收动作；其他账号、数据库行、对象和历史日志默认保留。结束登记本轮数据/PID，停止自己启动的进程，不碰用户服务。

## 7. 交付与停止点

证据放 `D:/computer/project/.claude/frontend-batch-d/`，保留一份当前有效简报：变更范围/真实接口、关键行为和两项反证、命令与退出码、真实浏览器/受控流分别的结果、依赖就绪证据、数据与进程归属、未验证项、Git状态。禁止日志打印凭据、Cookie/Bearer、DSN、签名URL、图片Base64或真实用户完整正文；合成正文也只保留必要标记。

交付前用完整生命周期检查一次：读/写/队列/流/核对/Pin分别在成功、失败、取消、切换、迟到和finally时属于谁、释放什么、还能否继续操作。一次列齐同族缺陷后再补修，不机械追加无边界完善。

完成标准：旁路与Pin的公开功能有真实可用入口；无已知串线/错误发布/未知变成功/版本覆盖等阻塞；验证与实际改动对应、限制如实列明。完成后交报告停下，**不提交、不进入 E**。本卡生成本身未启动服务、未新增测试数据、未实施 D。
