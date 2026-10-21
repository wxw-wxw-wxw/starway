# Starway 前端执行卡片 06：批次 F · 复习中心

日期：2026-10-17。交给执行者直接按范围自主实施；普通中途点不停人工闸门，整组完成后交一份报告等待验收。

## 1. 目标、基线与不做的事

在现有桌面前端交付：**待复习/计划管理 → 开始复习 → 出题 → 作答评价 → 按服务端指示继续下一题或自评 → 整场结果与历史恢复**，并为已完成评价的题目提供真实的旁路追问入口。

- 主检出 `D:/computer/project`，前端 `D:/computer/project/starway-web`；E 已提交：`6a2f74a33d81d2611d874e3300a7997624290175`，仅20个前端文件。以此为基线，不从仍停在 A 的旧工作树覆盖交付。
- E 执行者正式全量600条通过；审查方最终产品21条、装置11条通过。数量只是历史记录，不以凑数量代替行为验证。E复核入口：`D:/computer/project/.claude/frontend-batch-e-review-20261017/acceptance_review.md`。
- 仅实现现有公开接口，学生有入口；教师/管理员无复习管理入口，直达路由受保护，最终授权仍由后端决定。
- 不做 G 的改密/全设备退出、移动端、复杂提醒系统、新状态库/组件库，不修改 Go/Python/协议/迁移/真实配置和权限。不新增题库、任意知识点建计划接口、图片作答或前端评分算法。
- 不自动开启 Runtime/双路径/付费模型；不调用模型造样本，不 SQL 插题目/完成事实，不创建账号、提权或清历史数据。
- **本卡允许实现和验证，不授权暂存、提交、推送或进入 G。** 超出上述范围先说明，普通组件拆分和内部签名自主决定。

## 2. 最小界面与允许修改面

| 页面 | 最小可用内容 |
|---|---|
| `/app/reviews` | 待复习与全部计划、真实状态筛选/分页、建议刷新间隔、进入计划 |
| `/app/reviews/plans/:planId` | 权威计划详情、暂停/恢复/推迟/删除、正常/提前开始、该计划历史场次分页 |
| `/app/reviews/sessions/:sessionId` | 当前题、作答、生成/评价进度、反馈、自评、下一步、重试/取消、整场结果、历题与追问 |

前端新增建议位置：`src/api/review/`（枚举、严格解析、接口），`src/review/`（计划和场次状态、复习事件校验/归约、provide/inject），三个页面及必要的小组件，配套 `tests/review.*.spec.ts` 和合成夹具。组织可调整，不为每个按钮造框架。

共享文件仅按必要最小改动：`src/main.ts`、`src/router/index.ts`、`src/layouts/AppSidebar.vue`、`src/api/errors.ts`，B的字节读取/HTTP设施、D的旁路API/store/组件，E的计划解析与事件页入口，以及对应测试。不得整体替换认证、B/D工作台或E状态机；共享边界改动补对应回归。

不默认新增依赖；复用现有 Vue、Element Plus、路由、Markdown/KaTeX/DOMPurify。已有 E `ReviewPlan` DTO 和解析适合复用时直接复用，不维护两份不一致的计划定义。计划公开数据不含知识点显示名时展示保守编号/已有授权标签，不虚构检索接口或用内部表查询补齐。

## 3. 已核对的真实接口

所有地址以下均省略 `/api/v1`；认证仍走A的SessionStore。开工时读实际实现，不以历史草案覆盖源码：`internal/router/router.go`、`internal/handler/review_plan.go`、`review_session.go`、`review_agent_stream.go`、`side_interaction.go`；业务语义在 `internal/service/review_{plan,session,agent}_service.go`，枚举在 `internal/model/review_{plan,session,item}.go`。

| 方法与地址 | 请求/结果要点 |
|---|---|
| GET `/me/reviews/due` | `limit/offset`；`items/total/has_more`及`poll_interval_seconds` |
| GET `/me/review-plans` | `status/limit/offset`；状态只有`active/paused` |
| GET `/me/review-plans/:planId` | 单计划、版本和服务端排期 |
| POST `…/:planId/pause`、`…/:planId/resume` | `{expected_version}`，200返回计划 |
| POST `…/:planId/snooze` | `{expected_version}`；固定由服务端延后24小时，不设计自定义日期，200返回计划 |
| DELETE `/me/review-plans/:planId` | **JSON body `{expected_version}`**，204；二次确认，不与E事件DELETE混淆 |
| POST `/me/review-plans/:planId/sessions` | `{request_id,allow_early}`，202返回场次；未到期须用户明确选提前复习 |
| GET `/me/review-plans/:planId/sessions` | `limit/offset`历史摘要，不含全部题目正文 |
| GET `/me/review-sessions/:sessionId` | 场次/题目/active_run/next_action/next_request_id，200 |
| POST `/me/review-items/:itemId/answer` | `{request_id,answer}`，202返回场次；去首尾非空、最长10000字符，中文/换行按真实后端文本口径 |
| POST `/me/review-sessions/:sessionId/self-assessment` | `{self_assessment:"mastered"或"needs_review"}`，200；不是E的事件review-decision |
| POST `/me/review-sessions/:sessionId/cancel` | 无需虚构版本/请求号，200返回权威场次 |
| POST `/agent-runs/:parentRequestId/review-retries` | `{request_id:新子运行编号}`，202；父编号与子编号分开冻结 |
| POST `/agent-runs/:requestId/stream` | 同一个公开流地址，复习走专属载荷，不能套主线main_result判据 |
| POST `/me/review-sessions/:sessionId/items/:itemId/side-threads` | 服务端选择锚点，**不传伪造anchor_message_id**；201新建/200复用，后续沿用D的线程与交互接口 |

没有公开的“任意创建复习计划”接口；计划来自E的合法复习判断等既有业务。不要把开始复习、自评、重试、取消、删除计划混成同一动作。

## 4. 服务端状态与下一步：不得由前端另推导业务

计划阶段S0–S4只展示，下一日期/阶段由后端计算；计划只有active/paused。每个学生最多一场未结束复习，`retryable_failed`仍占位置，最多3题，不自己添加第4题。

场次真实状态：`pending/generating/awaiting_answer/evaluating/awaiting_self_assessment/retryable_failed/completed/failed/cancelled`。题目状态按 `ReviewItemStatuses()` 逐项镜像；难度`basic/medium/advanced`，评价`passed/partial/failed`，结果来源`model/self_assessment`。

| 权威 next_action | 前端动作 |
|---|---|
| 详情的`stream` | 用`active_run/next_request_id`识别本次运行，提供明确的继续接收入口 |
| `answer` | 对权威`current_item.id`展示答题区，不凭题号猜ID |
| 流终帧的`stream_next_question` | 用服务端给的`next_request_id`继续出题；可用显式“继续下一题”，不再次POST开始、不生成下一题编号 |
| `self_assessment` | 展示用户自评，说明这是自评结论，不伪装模型高置信判断 |
| 详情的`retry` | 仅对可核验的失败父请求显式重试；不可盲猜父编号 |
| `completed` | **再看场次实际status**：completed显示结论；failed/cancelled分别展示失败/取消，不能统一“复习通过” |
| 缺省/未知/互相矛盾 | 受控提示并有界读取场次，不猜下一步、不自动创建新工作 |

正常开始可能复用同计划已有活跃场次，返回的运行编号不一定是本次新提交编号。识别后端这一合法分支，明确“继续已有复习”，不把它伪称新建成功，也不把所有差异当成坏回执。同号重放与不同事实冲突分别验证。

**真实恢复边界**：GET场次在retry状态不返回失败父运行编号（没有活跃运行时`active_run`缺省）。已知本次SSE/已核验意图的失败请求可重试；整页刷新丢失编号且无法用公开事实定位时，应解释限制、禁用无法定位的重试，并保留合法取消/历史入口。不得用场次UUID、题目UUID代替request_id，不靠枚举其他用户运行恢复；若要增强后端投影另请授权。保留原请求号的同号重放也不能伪装成“全新页面可无条件恢复所有未知动作”。

## 5. 所有权、写入未知与读写先后

F一次自查下面整类，不只补某个catch：

1. **三层票据**：认证代次、页面资源代次（计划/场次/题目含A→B→A）、每笔操作票据。首个await前冻结归属、请求号、答案/选择/版本/目标。成功、错误、finally及每个后续await都核对；身份改变清私有数据并重新可用，旧finally只结算自己的登记。
2. **权威读取就绪才可写**：新ID/筛选/分页读取中旧内容只读参考，错误不等于不存在。计划级操作与题目作答互不误绑；同目标在途/未知不能因切页或刷新解锁。先读取被接纳，再开放该资源按钮；draft与pending从真实票据推导。
3. **回执逐项绑定**：计划ID/非倒退版本/目标状态，场次plan_id、current_item.session_id、items归属、运行模式`review_generate/review_evaluate`、冻结意图与服务端next引用要自洽；缺省与类型损坏分开。200/202不自动等于这次动作已确认，不能把另一题/场/账号回执当成功。
4. **未知结果与恢复区**：网络/超时/5xx/坏回执按可能已写，不自动重发或换号。开始/答案/重试保留同号完整事实，提供核对、允许时同号重放、显式放弃及风险说明；晚回只清本次发送快照，不能清用户后来新草稿。自评/计划写没有幂等号，未知时先GET核对，不自动再POST；读列表缺项不能证明删除或计划事务成功。
5. **200/204与并发GET也要守顺序**：旧读取不得覆盖刚确认的写/复活删除；总数不能既用新列表又再次本地扣减。可保守失效后有界重读，items/total/has_more同源；末页变空可返回有效页。复用E经验，不再造跨模块全局事务平台。
6. **冲突和停止**：409保留草稿，明确服务端状态与显式重读选项，不自动覆盖/重放。点击“停止接收”只取消前端reader，不等于后端已取消；真正取消调用cancel并据200/权威GET确认，取消未知不能先写成cancelled。429尊重Retry-After，不换号绕过额度。

计划删除、提前开始、取消与覆盖草稿有绑定当前目标的明确确认。刷新/返回历史不得偷偷开启新模型工作；主动开始/交答案/继续下一题才进入相应模型步骤。

## 6. 复习流、内容权威与旁路

- 复用B的字节SSE解码和有界读取能力；在F实现专属校验/归约，必要时最小抽出通用transport，不复制第二套脆弱reader，也不把B所有判据一并放宽。
- 真实事件：`started/progress/delta/completed/error`，心跳是`: heartbeat`注释。校验本次`request_id/run_id`，允许字段`stage/content/item_ordinal/item_difficulty/result/session_result/session_status/next_action/next_request_id/next_review_at/code/message/retryable`按事件存在；`run_id`不是`request_id`。
- completed指**这条出题/评价运行**结束，不等于整场结束。delta/content不能重复拼接造成题目/反馈翻倍；题面和公开反馈分区显示，最后以完整有效序列和权威GET统一，不把半帧或错误流当正式结论。
- 帧字节上限、响应头/无字节/总等待/终帧后尾部检查、读取取消与清理均有界。重复终帧、终帧后事件、半帧、错Content-Type、身份错配、未知动作失败关闭并保留恢复入口；不自动重连/重试运行。正常用户继续下一题是新明确动作，不是断流重试。
- 只展示公开题面、本人答案、公开反馈、模型/自评结果；不渲染标准答案、grading_rules、内部reason/confidence或debug整包，即使替身额外夹带字段。Markdown与公式沿用既有安全渲染，不开放HTML或未经清洗的v-html。
- 历题追问仅在真实允许的“已完成评价且反馈已写回”时显示；创建用复习专属入口，其余线程/提问/历史/显式重试沿用D。GET场次没有普通conversation_id/锚点消息ID，不伪造；创建回执的thread才提供实际线程上下文。最小适配D的来源身份（复习场次+题目），不得污染普通主线会话/Pin；`side_review_not_settled`解释后停下。

到期提醒只做读：页面打开/重新可见可有界刷新、按`poll_interval_seconds`安排单一计时器（当前600秒，合法范围60–600）；切页/注销清理，焦点事件合并。提醒绝不自动POST开始/出题/评价，不擅自缩短轮询。

## 7. 完整启动与依赖检查（先做，避免再次降级限流）

必须先读并执行 [本机服务启动与就绪检查](Starway_本机联调_服务启动与就绪检查.md)。启动顺序：**已有PG → Redis → MinIO → 所需Runtime（若明确获准）→ Go → Vite**。先查看端口/进程归属，现有用户Go/Vite可复用，不重启/抢占、不关闭用户服务。

基础真实计划/认证联调使用既有修正启动器，不再使用缺Redis或占位MinIO的临时命令：

```powershell
# 不输出配置/密钥；ValidateOnly仅检查，不等于已就绪。
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1' -ValidateOnly
# 仅当8080无用户实例、确需自己启动时，在独立终端前台运行：
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1'
# 另一个终端检查，必须出现CORE_SERVICES_READY：
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1' -CheckHealth
$fHealth = Invoke-RestMethod 'http://localhost:8080/health' -TimeoutSec 3
if ($fHealth.dependencies.database -ne 'available' -or
    $fHealth.dependencies.redis -ne 'available' -or
    $fHealth.dependencies.object_storage -ne 'available') {
    throw 'PG/Redis/MinIO未就绪，停止正常走查；不要继续登录撞限流。'
}
Set-Location D:/computer/project/starway-web
npm.cmd run dev
```

使用已批准starway_test、Redis DB15和私有测试桶，Origin固定`http://localhost:5173`。基础启动器关闭Runtime：可测真实非模型路径，不能据此声称真实出题成功。已启动完整AI实例不要被该脚本替换。

需要完整AI时，先取得本次模型调用/费用授权，再用已有批准配置：在 `D:/computer/project/starway-agent` 运行 `.venv/Scripts/python.exe -m uvicorn runtime_main:app --host 127.0.0.1 --port 8001 --env-file .env`，随后从正确Go目录加载匹配共享密钥/同库只读配置并启动Go，要求健康`agent_runtime=available`。不为了健康改能力声明/关闭thinking/开启双路径，不把密钥交给前端。**本卡本身不授权这条付费链。** 无授权就完成下节受控正常链并如实列真实模型部分未验，不把503当正常出题证据。

PG/Redis/MinIO任一不available先停止真实走查，定位实际cwd、配置来源、旧变量、桶和权限；不能因health HTTP200就继续。429不清Redis、不换账号、不反复整页刷新；不开新Redis/MinIO数据目录，不写回.env。

## 8. 验证：开发定向、最终统一一次

| 组 | 必需行为，不用凑固定用例数 |
|---|---|
| API/权限 | 学生正常；教师/管理员零业务写；真实body/状态/省略字段；ID/类型损坏和隐藏字段不展示 |
| 计划 | 到期/全部真分页与轮询清理；暂停/恢复/24h推迟/带版本DELETE；409、未知、末页回退；旧GET不倒灌 |
| 场次 | 正常开始/复用、提前确认、已有另一场冲突、1–3题、answer/stream_next_question/self_assessment/终态各分支；不猜编号 |
| 意图 | 双击一次写，完整事实冻结、同号重放、不同事实冲突；开始/作答/重试未知恢复；错误目标/晚回不清新草稿 |
| 并发 | 账号/场/题A→B→A、旧成功/错误/finally、新读取前窗口、写后旧快照、当前操作仍可用，不只断数据没变 |
| 流/取消 | UTF-8跨块/多帧/尾部、delta+completed不重复、错身份/重复终态/非法动作、超时与reader吞取消；本地停止与服务器取消区别 |
| 实际页面 | 挂载真实组件+store+API点按钮；新场→题目→答案→评价→下一题/自评→结果→历史重开；空/错/未知恢复区仍可达；复习追问不覆盖主线 |

真实浏览器：使用既有获准合成学生，验证登录、真实计划/详情/历史读取及权限/空态；仅对已获准且明确属于该合成账号的数据做非付费操作，逐项登记版本和副作用。没有计划样本就如实说明，继续受控验证；不擅自通过review-decision创建不可回滚计划/自评，删除不用于清理历史。

**受控浏览器必须走完整正常场次**：出题→提交→评价→继续/自评→结果与重开，另验错误/未知与取消；精确method/path，回显本次请求事实。仅浏览器网络边界注入，不给生产源码/VITE配置加假AI开关。复用E已修护栏，模拟响应失败/未匹配业务写必须中止并使脚本非零，不能回落真实后端；测试公共实际入口、对象JSON/raw/204、在途收口。确认Vite真正服务的检出，统计请求而非被扣住的响应。

两项良构反证足够：①移除归属/回执绑定，使旧场或错题事实被错误接纳；②移除next_action/终态发布守卫，使错误下一步或未确认结论被实际展示/发起。目标行为红、合法对照绿、字节还原复绿，编译失败/零命中/另一层提前拦住不算。开发中不为每个按钮重跑全量。

集中完成后在交付目录各统一一次：`npm.cmd run typecheck`、`npm.cmd run test:unit -- --run`、`npm.cmd run build`、`npm.cmd run format:check`；每条立即记录真实退出码。依赖不变不重复npm ci；不跑无关Go/Python全量、race或迁移；仅文档/测试补充按变更风险跑对应验证并标清适用字节。

## 9. 报告与停止点

证据放 `D:/computer/project/.claude/frontend-batch-f/`。一份当前简报写清接口/页面、关键不变量和修改、实际命令退出码、真实/受控/未验证分账、脚本检出/哈希、自己启动/复用的进程、数据副作用和Git状态。不打印凭据、Cookie/Bearer、DSN、签名URL、真实提示/答案全文。

基线有大量既有未跟踪文档/历史日志，不加入本批提交，也不删移。不要更改旧E审查探针求绿；必要共享修改覆盖A/B/D/E相关回归。缺账号/样本或真实模型授权尽早一次说明，继续可做部分，不反复停闸或假称全部真实联调完成。

最终交报告停下，**不暂存、不提交、不进入G**。没有已知跨身份/题目污染、错误写入/发布、无限等待或不可恢复阻塞，验证与改动对应、限制如实列明，即可集中验收；不继续扩成通用工作流平台。
