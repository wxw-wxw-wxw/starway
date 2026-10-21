# Starway 前端展示 · 批次 E：学习画像与学习记录

日期：2026-10-17。供 DeepSeek 执行；本文只生成卡片，不表示已经实现。

主交付根：`D:/computer/project`；前端：`D:/computer/project/starway-web`。批次 D 已验收并提交 `be8ad7ce7da54c476a050a40804275ad4fbaa256`（21个前端文件）。正式单测514条为历史基线，不要求凑固定增量。

## 1. 目标、边界与工作方式

交付简单可用的桌面闭环：**查看/修改自己的学习偏好 → 查看、筛选和分页学习记录 → 标记已掌握、恢复、异议、删除允许删除的记录 → 学生对知识点记录“已掌握/需要复习”的判断。** 复习出题、作答和计划管理留到 F。

- 工程修改限 `starway-web/**`。复用 Vue/TypeScript/Element Plus、A/D 的认证代次与请求作用域、C 的资源票据/分页；可新增 `src/api/learning/`、画像与记录页面/组件/测试，最小改动错误映射、路由和侧栏。不加新框架、全局状态库、复杂图表或重复认证设施。
- 建议两个页面：`/app/learning-profile`（学习偏好）、`/app/learning-records`（学习记录）。记录详情用展开区/抽屉即可；后端没有单事件GET，不凭空造详情接口。
- 不改 Go/Python、数据库/迁移、真实 `.env`、角色/权限、模型开关或存储策略；不写事件提取/向量检索后台、不做管理员后台、任意事件创建/编辑或全局数据导出。
- 普通中途点自主推进，不停人工第一闸门；整组自查、补修后统一报告人工验收。不暂存、提交、推送、改 gitlink、清理数据/日志或启动 F。
- 先读根 `Starway_开发协作与学习规则.md`，核对主HEAD和已有修改。隔离工作树应从本次D提交开始；不要沿用A的旧HEAD交付整棵前端，不能覆盖用户后来改动。只为路径/权限扩大或重大外部副作用询问，不逐函数审批。

## 2. 最小资料与已核对的公开契约

只读需要的代码：前端 `src/auth/sessionStore.ts`、`src/api/{http,readers,errors}.ts`、`src/courses/`、路由侧栏、现有测试helper；后端 `internal/router/router.go`、`internal/handler/{learning_profile,learning_event,review_plan}.go`、相应 service/model，冲突时再定向读仓储与测试。不要重读全部Agent返工史。

统一前缀 `/api/v1`。下表按当前源码核对，实施时仍实读完整DTO与业务规则，不用文档简写猜字段。

| 能力 | 方法与路径 | 契约重点 |
|---|---|---|
| 读取画像 | GET `/me/learning-profile` | 200；无持久化记录时也返回安全默认画像，version=0，不是404；时间字段可缺省 |
| 更新画像 | PATCH 同上 | `{expected_version,...实际修改字段}`，200完整画像；版本取真实读取，首次0，不本地自增 |
| 查询事件 | GET `/me/learning-events` | query仅 `subject/education_stage/knowledge_point_key/status/limit/offset`；返回 `items/limit/offset/total/has_more` |
| 标记记录已掌握 | POST `/me/learning-events/:event_id/resolve` | `{expected_version}`，200更新后的**原事件**；还可能新增可追溯正向自评记录，不是“删除该事件” |
| 恢复记录 | POST `/me/learning-events/:event_id/restore` | `{expected_version}`，200事件 |
| 提出异议 | POST `/me/learning-events/:event_id/dispute` | `{expected_version}`，200事件；没有自由文本异议字段 |
| 删除记录 | DELETE `/me/learning-events/:event_id` | 无业务正文，204；不要添加后端不存在的expected_version或批量清空 |
| 学生复习判断 | POST `/me/learning-events/:event_id/review-decision` | `{decision:"mastered"或"needs_review",event_version}`；200判断结果与可选plan，不是learningEvent DTO |

画像与事件基础接口面向**有效学生/教师本人**，不是管理员管理他人；review-decision仅学生，教师不显示该写入口。`/me`身份来自认证，不接收客户端user_id替代权限。

## 3. 画像表单：用户偏好，不是模型替用户下结论

- 可空文本：`education_stage`、`grade_level`、`primary_subject`、`learning_goal`，后端trim后上限分别50/50/100/1000个Unicode字符，禁止NUL。它们是偏好文本，不能直接套主线会话学科/学段严格枚举导致既有自由文本读不出来；可给建议项但允许合法原值。
- 枚举：`detail_level=concise/standard/detailed`，`guidance_mode=hint_first/direct`。布尔：`prefer_examples/prefer_formulas/prefer_visuals/proactive_correction/review_reminders/personalization_enabled`，false必须原样保存，不能被`||默认值`吞掉。
- 四个文本的“省略=不修改”“null=明确清空”分开；枚举和布尔不能用null清空。只PATCH实际改动，无变化不发空补丁。显示/编辑/提交快照分离，保存期间可锁表单，或只清理与发送快照一致的草稿，不能覆盖后来编辑。
- 初始默认是服务端明确返回的默认，不宣称已保存。GET失败/未完成不能用本地默认当version=0去写。默认version=0时created_at/updated_at省略合法；已知0/false与缺失、非法类型分别处理。
- 保存必须核对返回user_id属于当前账号，完整回执与当前操作归属一致；缺字段/坏类型不假成功。409 `learning_profile_version_conflict` 保留草稿与选择，提供“显式读取最新（先确认会覆盖草稿）”和取消/继续编辑，不自动取新版本重发。
- 网络/超时/5xx/坏回执按“保存未确认”处理，先读回权威画像供用户核对，不换版本自动重试。首次0保存后端先Create再Patch，失败不一定零写入；不能把错误或重新读到默认值解释为“肯定没有发生任何变化”。

## 4. 学习记录与允许操作

- 列表展示知识点名称、摘要、事件类型、来源、证据方向/强度、置信度、状态、发生时间；可展开来源ID、版本等事实。置信度是证据元数据，不是成绩或能力百分比。摘要优先普通文本渲染，不能未经净化v-html。
- 状态真实值：`active/resolved_by_user/hidden/disputed/superseded`；方向 `positive/neutral/negative`；强度 `low/medium/high`。来源至少包含 `main/side/user_action/review/assignment_submission/teacher_feedback/course_progress/practice`，按真实model保留，不把非AI来源归成可删除AI。
- `event_type`是字符串而非已冻结的穷举枚举，安全展示未知类型，不让一条新事件类型打坏整页。`knowledge_point_id`及学科/学段/来源会话等可缺省；缺失显示未提供，非法非空类型不静默吞成未知。
- 默认按服务端排序；真分页（默认20，后端上限实施时核对），切筛选回第0页，快速筛选/翻页只接纳当前读结果。没有source_type/时间/全文搜索query就不伪造服务端筛选；本批不额外造客户端全库搜索。删除最后一条/状态变更后离开筛选集合要合理返回有效页，不永久空页或丢失前进/后退入口。
- 状态按钮按后端规则：active可resolve，但 `event_type=user_self_assessment` 不可resolve；resolved_by_user可restore；active且source_type为main/side才可dispute。hidden/disputed/superseded只展示，不造不存在的“恢复异议/撤销替换”动作。正式权限仍由后端判。
- DELETE只给main/side派生记录，其他正式业务来源不能删；二次确认绑定**该事件及所属账号**，明确只删学习记录、不删会话/提交。409/来源不可用等固定码显示真实原因，不拿删除失败当成功从列表抹掉。无批量删除。
- `resolve`会补正向自评，`restore`恢复原关注状态；不要客户端造一条自评、改其摘要或自行推断所有同知识点事件已经清除。resolve内部可能先变原状态、后补自评，失败同样应按未知读回，不宣称整个动作零变化。
- 来源导航保守：有真实conversation_id时可跳现有AI会话；source_agent_run_id是内部run.id，不是request_id，不能直接拼GET `/agent-runs/:request_id`。source_id随source_type不同，不统一当作业/消息/提交ID。无法经现有接口精确定位时只显示来源信息和限制，不发猜测请求、不新造后端反查。

## 5. 学生复习判断：接通入口，不提前做F

在有规范knowledge_point_id的记录上提供独立“知识点自评/复习安排”动作：已掌握(mastered)、需要复习(needs_review)。与上节“标记这一条记录已掌握(resolve)”区别说明：前者可创建/更新复习计划，后者是事件生命周期操作；**一次点击不能串行调用两套接口**。

- 请求字段是event_version，不是expected_version；decision仅两值。使用事件真实版本，不猜排期、阶段、next_review_at，不传客户端时间。
- 回执含 `decision_recorded/plan_created/plan_updated/knowledge_point_resolved/assessment_event_id` 与可选plan；按实际布尔和plan事实展示，“已记录”不等于“一定新建计划”。没有plan不编造；计划暂停不宣称已自动恢复。
- 没knowledge_point_id时解释暂不能安排，不猜编号；服务端409 `review_decision_knowledge_point_missing` 仍受控处理。事件/计划冲突分别保留选择，显式刷新，不自动连续自评。
- 自评可能写自评事件和改变计划；未知结果不自动重发、换事件或改版本重试。用现有事件列表和确有plan.id时的GET `/me/review-plans/:plan_id` **只读核对**已知事实；若无法唯一确认本次判断，应保留未确认并解释，不把另一次自评当本次成功。
- 本批最多展示回执计划摘要/已记录提示，不实现计划列表管理、开始复习/出题/SSE/作答，也不挂一个尚不存在的F路由按钮。为F保留可复用DTO，不另造调度系统。

## 6. 一次覆盖生命周期：身份、并发、未知与可操作性

- 所有读写在首await前冻结：认证代次、页面/筛选/资源代次、事件ID/版本或画像版本、操作票据与输入副本。每个成功/catch/finally/后续await均按同一归属处理；过期分支不能通过写“unknown/conflict/error”污染新资源。
- 退出/登录/失效同步作废scope并清私有数据与组件草稿、删除确认、未确认动作；当前新身份应无需整页刷新即可继续操作。不要在main导入时只建一次永远失效的scope。
- 原始资源A→B→A、翻页/筛选、离页再回、读写交错都覆盖。busy按操作票据结算，只清自己那张；读取就绪只由**被接纳**的结果推导，不在loader未验归属前写共享就绪标志。旧回执不覆盖新值，也不把新页面永远锁住。
- 事件行写按行或事件身份锁定，互斥同一条的resolve/restore/dispute/delete/decision；不同记录无需全局串行。防双击必须在store/操作入口同步生效，不只靠模板disabled。确认框随目标/账号变化作废。
- 409不自动覆写；403/404不泄漏他人存在性；429尊重Retry-After；未知写保留原目标/动作与核对入口。没有单事件GET，不能虚构它或把“当前筛选页没找到”当删除成功。需要核对时明确使用服务端支持的筛选/分页；遍历有界，找不到保持未确认，不能无限轮询。
- 不因省请求而放宽身份/版本/DTO校验；也不为每个普通按钮再造复杂全局意图系统。复用小范围已验证模式，按本卡功能闭环收口。

## 7. 测试矩阵、真实浏览器与环境

开发期只跑受影响范围，关键测试至少包括以下同族正反对照：

| 组 | 至少证明 |
|---|---|
| DTO与表单 | 画像默认version0/缺时间、null清空、false不丢、仅改字段、非法值零写；事件缺可选字段与新event_type；review-decision不同回执形状 |
| 所有权 | 身份变化清数据且重新可用；筛选/分页/账号A-B-A；旧成功、旧错误、旧finally不污染新资源，当前表单仍可操作 |
| 画像保存 | 正常保存并刷新恢复；409保草稿/显式覆盖确认；在途双击一写；回执丢失读回但不假成功；晚回不清新草稿 |
| 事件动作 | resolve/restore/dispute真实准入矩阵、非AI删除零请求、二次确认归属、过期版本与来源失败、未知不会直接移除；分页末页变空可恢复 |
| 复习判断 | 教师不发；无规范知识点提示；请求event_version与回执布尔/可选plan正确；未知不重发/不伪造计划；不自动调用resolve |
| 实际组件 | 挂载真实页面与注入的真实store/API，点按钮能发正确方法/路径/版本；正常/冲突/未知提示即使空列表/无持久化画像也可见，恢复按钮可用 |

必要的良构行为反证**两项即可**：①去掉资源/身份归属守卫，目标在旧值/旧错误影响当前资源的业务断言转红；②去掉版本或操作资格保护，目标在错误请求实际发出/错误成功被接纳上转红。各有合法对照、按字节恢复后复绿。别给每个CRUD重打整套；编译失败/零命中/另一层拦住不算守卫证据。

真实联调先照 [本机服务启动与就绪检查](Starway_本机联调_服务启动与就绪检查.md)，顺序为现有PG→Redis→MinIO→Go→Vite；已有用户服务先核对复用，不抢端口/停服务。E不需要启动Runtime或发模型请求。

```powershell
# 基础测试启动器，仅读批准配置，不输出密钥。端口已有用户Go时只核对复用，不重复启动。
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1' -ValidateOnly
# 确需自己启动时在独立终端执行并保持运行：
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1'
# 另一终端：必须PG/Redis/对象存储各available，不能只看HTTP200。
& 'D:/computer/project/.claude/frontend-batch-b/start_backend.ps1' -CheckHealth
Invoke-RestMethod 'http://localhost:8080/health' -TimeoutSec 3 | ConvertTo-Json -Depth 4
Set-Location D:/computer/project/starway-web
npm.cmd run dev
```

测试目标starway_test、Redis DB15、已有私有测试桶；浏览器Origin固定 `http://localhost:5173`。基础启动器会关闭Runtime，不要替换/重启用户已运行的完整AI实例；E允许Runtime未启导致整体degraded，但PG/Redis/MinIO必须正常。依赖失败先定位cwd/实际配置/旧变量，不在降级限流下撞登录、换账号或清Redis。

真实浏览器使用已批准合成学生账号与其专属数据：画像读取→修改少量偏好保存200→刷新/重进仍保留（含false/清空）→真实事件列表筛选/分页。对**可证明为该合成账号专属**的现有事件走允许的状态/自评操作，删除只针对明确可丢弃的本轮专属AI派生记录；登记事件/自评/计划副作用，不操作真实用户记录。

没有合适事件时尽早一次说明缺少的样本/权限，继续开发与受控验证；没有公开创建事件接口，**不直接SQL插记录、不调用模型造样本、不新建账号/提权、不修改后端提取开关**。可用既有CDP接口替身覆盖事件动作、冲突、删除、自评与页面展示，生产代码/VITE配置不得加假数据开关。真实空列表/受控事件链/真实事件修改必须分开记账，不把缺样本写成已完成真实事件全闭环。

浏览器脚本落证据目录可复现，按请求计数而不是扣住响应后数响应；替身精确按方法+路径匹配，回显本次提交ID/版本。联调先确认Vite实际服务的检出及源码版本，不仅比对另一棵工作树。日志不打印凭据、Cookie/Bearer、DSN、完整真实画像/事件正文或真实用户隐私。

## 8. 最终交付与停止点

整组完成后在交付目录统一一次 `npm.cmd run typecheck`、`npm.cmd run test:unit -- --run`、`npm.cmd run build`、`npm.cmd run format:check`，每条立即记录真实退出码。依赖未改不反复npm ci；纯前端不跑Go/Python全量/race/迁移。不删旧承重断言、不开passWithNoTests、strict不降级。

证据放 `D:/computer/project/.claude/frontend-batch-e/`。一份当前简报足够：变更/真实接口、正常与冲突/未知/归属证据、独立探针与执行者结果区分、实际命令/退出码、真浏览器与受控链分账、数据/进程归属、限制与Git状态。只停自己明确拥有的PID；旧配置/数据/日志不擅自清理。用户提供凭据使用安全路径，不让其贴密钥。

完成后交报告停下，**不提交、不进入F**。没有已知身份污染、错误写入/假成功、不可恢复的阻塞，验证与改动对应、限制说明清楚即可验收；不把本卡扩成无限复盘或架构重写。本次生成卡片未实施E、未启动服务、未写业务数据。
