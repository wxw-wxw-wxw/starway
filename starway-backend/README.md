# Starway Go 后端

Starway 是面向学生与教师的在线学堂后端。目前已经完成课程、选课、课时、学习进度、作业、提交、附件、评分和成绩发布，并完成 G6 AI 学习会话、主回答/旁路回答和 SSE 流式 Runtime 接入。G8 在此之上补齐多实例安全与 Redis 治理：PostgreSQL 权威设备会话、多维限流与受限本地降级、作业提交请求级幂等、已发布课程列表缓存和孤儿清理租约锁。Go 负责认证、权限、状态和持久化，Python Runtime 负责只读上下文、工作流和模型流式输出。

**完整项目日常启动优先用 [根目录说明](../README.md) 的 Docker 入口**（浏览器 `localhost:8088`，独立数据库）。下文是需要改 Go 代码时的原生开发方式，不能把两套数据库、端口与 `.env` 混用。

## 技术栈

截至 2026-10-18，双路径 Agent 的正式装配、HTTP 持久化与无付费跨服务验收已提交，前端 A–G 已交付；本机 Docker 已完成真实依赖、文本问答及保留数据重启验收。双路径仍默认关闭，legacy 仍是默认路径；模型质量、双路径默认切换、完整浏览器容器整链和公网部署不因此视为通过。具体边界见 [部署实跑报告](../deploy/VERIFICATION_REPORT.md)。

- [双路径运行与维护：本地启动、配置和测试](docs/Agent双路径重构_运行与维护.md)
- [双路径工程完成报告：提交、证据和未验证项](docs/Agent双路径重构_工程完成报告.md)
- [当前内部协议 1.5](../docs/api/agent-contract.md) / [系统职责与数据流](../docs/architecture/system-design.md)

以下 G6/G7/G8 内容保留各阶段背景；新主线的字段、步骤事件与正式正文规则以以上文档及 [AI 会话接口增量](docs/ai_conversations.md#十九-双路径主线增量2026-10-16) 为准。

- Go 1.26.4
- Gin：HTTP API（应用程序接口）框架
- PostgreSQL + pgx：关系数据与事务
- goose：数据库迁移
- MinIO Go SDK：S3（兼容对象存储协议）附件存储
- JWT（JSON Web Token，身份令牌）认证

## 本地启动

1. 准备 PostgreSQL 数据库和一个私有的 S3 兼容存储桶。
2. 复制 [.env.example](.env.example) 为本地未跟踪的 `.env`，填写数据库、JWT、对象存储和可选 Python Runtime 配置。对象存储变量及 MinIO 配置见 [作业提交与评分模块文档](docs/submission_and_grading.md#三对象存储配置)。
3. 执行数据库迁移：

```powershell
$env:GOOSE_DRIVER="postgres"; $env:GOOSE_MIGRATION_DIR="migrations"; $env:GOOSE_DBSTRING=$env:DATABASE_URL; goose up
```

4. （可选）进入 `starway-agent`，根据该项目的 `.env.example` 填写本地 `.env`。Go 与 Python 的 `AGENT_RUNTIME_SHARED_SECRET` 必须完全相同；Python 数据库账号必须只读并与 Go 指向同一数据库。Runtime 缺少数据库或模型配置时仍可启动，但健康状态为 `degraded`，请求返回可重试的安全错误：

```powershell
Set-Location D:\computer\project\starway-agent
& ".\.venv\Scripts\python.exe" -m uvicorn runtime_main:app --host 127.0.0.1 --port 8001 --env-file .env
```

5. 启动 Go 服务：

```powershell
go run ./cmd/server
```

服务默认监听 `8080` 端口，健康检查地址为 `GET /health`。对象存储或 Python Runtime 暂时不可访问时，服务以降级状态启动；附件、AI 流式请求分别返回安全的 `503`/SSE 错误，课程、查询、评分等普通业务继续可用。`/health` 的 `dependencies.redis` 反映 Redis 状态：Redis 不可用时进程继续服务，只在需要共享状态的路径（限流、课程缓存、孤儿清理锁）上回退。

G8 的认证与 Redis 相关启动要求：

- `AUTH_COOKIE_MODE=local` 只能用于本机 HTTP 开发，刷新 Cookie 不带 `__Host-` 前缀且 `Secure=false`；生产保持默认的 `production`，来源必须是 https。
- `AUTH_PUBLIC_ORIGIN` 只用于校验浏览器请求的 Origin。Cookie 未设置 Domain，因此由发送登录响应的 API 主机设置为 host-only Cookie；当前设计要求前端页面与 API 使用同一主机名，否则页面无法读取 CSRF Cookie。
- 生产默认是安全 Cookie（`__Host-` 前缀 + `Secure` + `HttpOnly`）。
- 旧版本签发的访问令牌不含 `sid`，G8 升级后会被拒绝，需要重新登录一次。
- Redis 连接与超时（`REDIS_URL`、`REDIS_CONNECT_TIMEOUT`、`REDIS_READ_TIMEOUT`）缺失或不可用时服务仍可启动，但限流改用更严格的进程内本地额度。

## 开发检查

先配置明确的测试数据库、Redis DB15、私有测试桶和 Python 只读连接。当前 Go 全量包含跨服务测试，环境缺失可能导致 Skip；必需 E2E 被 Skip 不能算验收通过。三个跨语言解释器变量及环境矩阵见 [运行与维护](docs/Agent双路径重构_运行与维护.md#测试与验收)。纯文档变更只做文档静态检查，不机械重跑业务全量。

```powershell
gofmt -w (rg --files cmd internal -g '*.go')
go mod tidy
go vet ./...
go test ./... -count=1
goose -dir migrations validate
git diff --check
```

Python Runtime 测试在 `starway-agent` 目录执行：

```powershell
& "D:\computer\project\starway-agent\.venv\Scripts\python.exe" -m pytest -q
```

仓储层集成测试使用 `.env.test` 中的 `TEST_DATABASE_URL`。不要提交 `.env`、`.env.test`、真实访问密钥或生产数据库地址；可以从 [.env.test.example](.env.test.example) 复制占位配置。

## AI 学习会话

G5 已经完成 `conversations`、`messages` 和 `agent_runs` 三张表，以及对应的仓储层、业务层、HTTP 处理器和认证路由。学生和教师可以创建自己的学习会话、查询会话列表、软删除会话、提交问题、读取消息历史，并通过 `request_id` 查询一次 Agent 运行的状态。

创建会话时必须使用受支持的学科 `math`/`physics` 和学段 `primary`/`middle`/`high`。当前提问接口原子创建用户消息、等待中的 AI 消息和状态为 `pending` 的 Agent 运行；随后通过 `POST /api/v1/agent-runs/:request_id/stream` 调用 Python Agent Runtime，并以 SSE（服务器发送事件）返回主回答或旁路回答。相同会话允许一个 main 与一个 side 并行，同模式运行互斥；失败或取消只能通过显式重试接口重试。

数据结构、幂等规则、运行状态机、7 个接口、错误码和测试方式见：

- [AI 会话数据基础与接口文档](docs/ai_conversations.md)
- [G6 Go 调用 Python 与 SSE 设计及面试知识](docs/G6_Go调用Python与SSE_设计冻结与面试知识.md)
- [G6 剩余工作完整执行方案](docs/G6_剩余工作完整执行方案.md)

## G7 记忆与上下文管理

G7 在 AI 会话上增加完整 Pin（固定锚点）、用户学习画像、可追溯学习事件、主线与旁路分层摘要，以及按需 `memory_search` / `memory_detail`。Go 是业务数据唯一写入方，Python Runtime 只读 PostgreSQL 和 Redis；Redis 仅保存可重建缓存，不可用时回退 PostgreSQL。Pin 偏离提醒通过非终态 SSE `notice` 发送，不会自动解除 Pin 或终止回答。

设计边界、上下文组装顺序、Token（模型计量单位）预算和面试知识见 [G7 设计冻结与面试知识](docs/G7_记忆与上下文管理_设计冻结与面试知识.md)；接口和本地验收步骤见 [AI 会话接口文档](docs/ai_conversations.md)，逐任务执行及当前验收状态见 [G7 完整执行方案](docs/G7_完整执行方案.md)。

截至 2026-09-14，G7 的自动化测试、应用库迁移、PostgreSQL/pgvector/Redis/真实 Embedding 集成及人工端到端验收均已完成。Redis 停止时会回退 PostgreSQL，恢复后 Go 会重新预热版本化缓存；记忆向量依赖异常时 `auto` 降级、`force` 返回可重试错误。此前唯一未执行的增强检查是需要 GCC 的 Go 竞态检测；2026-09-15 的 G7.1 收尾审计已在本机（MSYS2 UCRT64 GCC 16.2.0，`CGO_ENABLED=1`）补跑 `go test -race ./... -count=1` 并通过，该项不再记为未执行。

## G7.1 复习子 Agent

G7.1 在 G7 的学习事件之上增加复习子 Agent：学生对一次学习事件选择“需要复习”，Go 据此形成唯一复习计划（S0～S4 周期），到期后开始一场复习，由独立简化工作流生成题目与评价，结束后结算成一条汇总学习事件并推进周期。

- 计划：`POST /api/v1/me/learning-events/:event_id/review-decision` 建立或更新唯一计划；`GET /me/reviews/due` 查看到期，`POST /me/review-plans/:plan_id/{pause,resume,snooze}` 暂停、恢复和延后 24 小时，`DELETE /me/review-plans/:plan_id` 软删除。到期判定、早开始窗口和“再次犯错重置”见设计冻结文档第 14 节。
- 会话：`POST /me/review-plans/:plan_id/sessions` 开始复习，只创建状态与出题运行，不等模型；一个用户最多一场未结束复习。出题与评价都通过统一的 `POST /api/v1/agent-runs/:request_id/stream` 消费，对外事件为 `started` / `progress` / `delta` / `completed` / `error`，终态事件带 `next_action`（`answer` / `stream_next_question` / `retry` / `completed`）。
- 题目：一场自适应 1～3 题，下一题难度和整场结论都由 Go 按每次评价结果决定；一道题只接受一次正式答案，评价失败只能重试评价（`POST /agent-runs/:request_id/review-retries`），不能改写原答案。
- 结算：整场结束后在同一事务里写入唯一的 `review_summary` 学习事件并推进计划周期，不推进计划的失败恢复不会产生第二条事件。
- 向量：汇总事件通过现有 embedding 接口写入 1024 维向量，任务带租约和退避重试；向量依赖不可用时任务保留，恢复后由 Go 补齐，不回滚已经成功的结算。
- 追问：复习结束后可对已结束题目建立旁路多轮追问（`POST /me/review-sessions/:session_id/items/:item_id/side-threads`），追问不修改计划，也不修改会话结论。

复习专用配置在 `.env`（`.env.example` 有完整注释）：Python 侧 `AGENT_RUNTIME_REVIEW_GENERATION_MODEL` / `AGENT_RUNTIME_REVIEW_EVALUATION_MODEL` 与对应的连接、首字节和总超时；Go 侧 `AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT` 和 `AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT`（各 2 分钟）、`REVIEW_RUN_STALE_TTL`（必须明显长于上面两个总超时）、`REVIEW_CLEANUP_INTERVAL`、`REVIEW_EMBEDDING_SCAN_INTERVAL` 和 `REVIEW_EMBEDDING_BATCH_SIZE`。

启动方式和 G6/G7 相同：先按第 4 步启动 Python Runtime，再启动 Go 服务；复习用的是同一个 `POST /agent-runs/:request_id/stream` 入口，客户端不需要第二个流式连接。

验收命令：

```powershell
go test ./... -count=1
go test -race ./... -count=1
go test ./internal/handler -run 'ReviewSessionHandler' -v -count=1
```

```powershell
Set-Location D:\computer\project\starway-agent
& ".\.venv\Scripts\python.exe" -m pytest -q tests/test_review_generate_workflow.py tests/test_review_evaluate_workflow.py
```

状态机、判分与隐私边界、知识点目录和面试知识见：

- [G7.1 复习子 Agent 设计冻结与面试知识](docs/G7.1_复习子Agent_设计冻结与面试知识.md)
- [G7.1 数学物理知识点目录](docs/G7.1_数学物理知识点目录.md)
- [G7.1 完整执行方案](docs/G7.1_复习子Agent_完整执行方案.md)
- [AI 会话与 Agent 运行接口](docs/ai_conversations.md)

## G8 多实例安全与 Redis 治理

G8 让同一份代码的多个实例可以安全地并行服务：权限与提交事实留在 PostgreSQL，Redis 只承担可重建的共享状态，故障时安全降级而不是放行。

- **设备会话**：登录时在 PostgreSQL 创建设备会话并保存刷新令牌摘要；访问令牌本身不持久化，只携带指向设备会话的 `sid`。受保护请求用 `sid` 回查会话与用户状态，因此退出、退出全部、改密码和禁用账号对之后的新请求立即生效。刷新令牌是七天绝对期限且单次轮换：轮换后旧刷新令牌被标记为已使用，不能再次完成轮换；短并发窗口内重放返回 `409 refresh_conflict`，超出窗口的重放会撤销当前设备会话。
- **Cookie 与 CSRF**：刷新令牌只放在 `HttpOnly` + `SameSite=Strict` 的 Cookie 里；退出、退出全部和改密码这类账号状态变更额外要求 `Origin` 与 `X-Starway-CSRF` 请求头，请求头取值必须等于 CSRF Cookie。
- **多维限流**：登录主体、登录 IP、注册 IP、刷新会话、刷新 IP、AI 用户和 AI 全局七组额度在 Redis 里按命名空间共享，多个实例合计计数。Redis 不可用时改用进程内的受限降级额度（比正常额度更严格），不会因为 Redis 故障放行请求；跨实例总量类额度在降级时不参与判定，报告中如实标注本地回退只保证单进程。
- **客户端地址**：只有直接对端落在 `TRUSTED_PROXY_CIDRS` 内才解析 `X-Forwarded-For`，从右往左跳过受信网段，第一个非受信地址才是客户端地址；不信任来源自填的转发头一律忽略，`0.0.0.0/0` 与 `::/0` 会在启动时被拒绝。
- **提交幂等**：作业提交必须带 UUID `request_id`，服务端按「作业 + 学生 + 请求编号」记录请求指纹；同编号同内容重放返回原结果（`200` + `replayed:true`），同编号不同内容返回 `409 submission_request_conflict`，提交结果不确定时返回 `503` 且不立即删除附件。
- **课程列表缓存**：已发布课程列表按代号（generation）缓存 30 秒，课程内容变更轮换代号让旧页立刻失效，不同 `limit`/`offset` 不串页。
- **孤儿清理租约锁**：对象存储孤儿清理在共享 Redis 租约锁下运行，同一轮只有一个实例进入清理；Redis 不可用时跳过本轮而不是无锁执行，删除安全仍由宽限期和数据库引用检查兜底。

Redis 仍是可降级依赖：它不保存权限事实与提交事实，停止后 Go 会回退 PostgreSQL 读取或受限本地额度，恢复后无需重启进程即可重新使用共享状态。设计边界、验收结果与已知限制见 [G8 设计冻结与面试知识](docs/G8_多实例安全与Redis治理_设计冻结与面试知识.md) 和 [G8 完成验收报告](docs/G8_完成验收报告.md)。

## AI 图片输入（主线会话）

主线会话支持“文字 + 有序图片”提问：图片内容真实参与问题理解，并且可审计、可复用、可安全删除。接口清单、错误码、数据模型与设计取舍见 [AI 图片输入：设计冻结与面试知识](docs/AI图片输入_设计冻结与面试知识.md)，验收证据与边界见 [AI 图片输入完成验收报告](docs/AI图片输入_完成验收报告.md)。

- **先上传、再提问**：图片先经 `POST /api/v1/ai-images`（多部分正文）单独上传，拿到 `image_id` 后再在提问正文里按 `image_ids` 顺序引用；图片不会自动跟着历史消息，每次提问都要重新引用。上传按「用户 + 请求编号」幂等：同编号同内容重放返回原结果，同编号换文件返回 `409 image_upload_request_conflict`。
- **预览与删除**：`GET /api/v1/ai-images/:image_id/preview` 只返回短期授权地址，客户端拿不到对象键或长期地址；`DELETE /api/v1/ai-images/:image_id` 是软删且支持重放，已被消息引用的图片不能删除（`409 image_in_use`）。
- **环境分工**：Go 负责校验、写入私有对象存储、签发内部读取地址、绑定与清理；Python Runtime 用该地址自行下载，再二次校验（来源白名单、限长、SHA-256、真实格式与宽高）后才调用视觉模型，结果回到 Go 校验并落库。
- **三态结论**：读图结论是 `sufficient`／`needs_clarification`／`needs_reupload` 之一。只有 `sufficient` 进入主线解题；另外两种在**任何下游模型调用之前**结束本轮，正文就是澄清问题或重传原因，回答增量为零。需要澄清时会创建图片澄清，学生经 `POST /api/v1/image-clarifications/:clarification_id/answers` 回答后由新的运行继续。
- **重试复用**：直接重试带图主线时，只有模型名、提示词版本、持久化结构版本三个冻结字段与当前配置逐字一致才复用上一轮分析，复用发生在下载与读图之前；不兼容就重新下载重算。澄清继续运行走专用来源指纹，不与普通重试共用候选。
- **历史与缓存**：运行结束后写入主线近期历史缓存的视觉投影，与数据库里该次运行的投影逐字一致，缓存与数据库不会各说各话。
- **清理与暂停**：到期图片由清理服务按租约领取，删除对象后再写墓碑；租约过期可被其它实例接管，旧持有者即使拿着同一条记录也会被版本栅栏挡住。孤儿对象扫描在共享 Redis 租约锁下运行，Redis 不可用时跳过本轮而不是无锁删除。
- **安全与已知限制**：存储桶保持私有；历史响应、运行响应、日志与分析结果都不含对象键、内部读取签名、图片摘要或 Base64。本阶段只支持主线会话的图片，旁路问答与复习子 Agent 不接受图片；真实视觉模型的读图质量尚未人工验收（自动化验收使用可控假模型）。

## 作业提交、附件与评分

完整的数据结构、并发规则、8 个接口、请求响应示例、权限边界、错误码和测试方式见：

- [作业提交、附件与评分模块实施文档](docs/submission_and_grading.md)

关键安全约束：附件存储桶必须保持私有；API 响应和日志不暴露对象键、访问密钥或长期下载地址；下载必须先完成数据库授权，再生成短期预签名地址。
