# Starway AI 会话、主回答与旁路回答接口

本文档描述 G5 数据基础与 G6 Runtime（运行时）接入后的 AI 学习会话 HTTP API。Go 负责认证、权限、幂等、运行状态、回答持久化和 SSE（服务器发送事件）编码；独立 Python Runtime 负责只读上下文、主/旁路工作流和模型流式输出。

接口前缀均为 `/api/v1`，所有接口都需要有效的访问令牌：

2026-10-16 增量：双路径主线的 `answer_mode`、通用补问来源、`step` 和权威 `main_result` 见 [第十九节](#十九-双路径主线增量2026-10-16)。前文 G5–G8 为阶段沿革；当前内部协议为 [1.5](../../docs/api/agent-contract.md)，不是早期版本。

```http
Authorization: Bearer <access_token>
```

## 一 当前实现范围

G5 数据基础与 G6 Runtime 流式闭环已经完成以下链路：

1. 学生或教师创建自己的 AI 学习会话。
2. 客户端携带唯一 `request_id` 提交问题。
3. 后端在一个数据库事务中创建用户消息、等待中的 AI 消息和 Agent 运行记录。
4. 客户端可以分页读取会话和消息，并根据 `request_id` 查询运行状态。
5. 会话通过版本号执行软删除，避免旧页面覆盖较新的状态。

当前 `POST /conversations/:conversation_id/messages` 返回 `202 Accepted`。它表示请求已被记录并等待执行，不表示 AI 已经生成答案。客户端随后连接 AgentRun SSE 接口；需要持久化的正式结果完成事务成功后才发布对应 `completed`。完成可能是补问或图片三态提前结束，不能将任何完成事件都解释为正式答案。

## 二 数据模型

迁移 `20260907093404_create_ai_conversations.sql` 创建三张表。

| 表 | 作用 | 关键约束 |
| --- | --- | --- |
| `conversations` | 保存一个用户的 AI 学习会话及 Runtime 学科元数据 | 用户外键使用 `RESTRICT`；活跃会话按用户和更新时间索引；通过 `version` 进行乐观锁控制 |
| `messages` | 保存用户问题和 AI 回复 | `(conversation_id, sequence_number)` 唯一；角色仅允许 `user` 和 `assistant`；状态仅允许 `pending`、`completed`、`failed` |
| `agent_runs` | 记录一次从用户问题到 AI 回复的执行过程 | `request_id` 全局唯一；用户消息和 AI 消息各自最多关联一次运行；状态和时间字段受数据库检查约束保护 |

### 会话字段

- `title` 可选，最长 200 个 Unicode 字符。
- `subject` 必填，当前只允许 `math`、`physics`。
- `education_stage` 必填，当前只允许 `primary`、`middle`、`high`。
- `title` 的空白值会被规范化为 `null`；学科或学段缺失、空白、超长或不在白名单内时拒绝创建。
- `next_message_sequence` 从 1 开始，每次提问原子预留两个连续序号。
- `version` 从 1 开始。提问预留序号和软删除都会增加版本。
- `deleted_at` 非空表示会话已经软删除。软删除不会立即物理删除消息和运行记录，但这些数据不再允许通过用户接口访问。

### 消息规则

一次提问会创建两条连续消息：

1. 用户消息为 `role=user`、`status=completed`，保存规范化后的问题内容。
2. AI 占位消息为 `role=assistant`、`status=pending`，内容暂时为空。

消息正文去除首尾空白后必须包含 1 到 100000 个 Unicode 字符。G6 完成生成后，AI 消息将进入 `completed` 或 `failed` 状态。

### Agent 运行状态

允许的状态流转为：

```text
pending -> running -> completed
                   -> failed
pending -> cancelled
running -> cancelled
```

仓储层使用版本号和状态条件更新运行记录。AI 消息和运行终态在同一个事务中提交，避免出现“运行已经完成但回复仍处于等待状态”的不一致结果。

## 三 幂等与并发规则

`request_id` 是客户端为一次提问生成的幂等编号，长度为 1 到 100 个字符。推荐使用 UUID，例如浏览器生成的 `crypto.randomUUID()`。

- 第一次使用新的 `request_id` 时，数据库事务会创建一组用户消息、AI 占位消息和 Agent 运行。
- 使用相同用户、会话、问题内容和 `request_id` 重试时，接口返回原来的三条记录，不重复创建消息。
- 同一个 `request_id` 被不同用户、不同会话或不同问题内容使用时，返回 `409 agent_request_conflict`。
- 同一会话同一模式同一时刻只允许一条活跃主线运行（`pending` 或 `running`）。已有活跃运行期间，用不同的 `request_id` 再次提问会被数据库唯一索引拒绝，返回 `409 conversation_has_active_run`；活跃限制由数据库约束裁决，接口不新增进程内锁。
- 遇到 `409 conversation_has_active_run` 时，客户端应等待或查询原运行（`GET /api/v1/agent-runs/<request_id>`），待原运行结束后再提问。不要对本冲突无限自动重试，也不要靠更换 `request_id` 绕过活跃限制：唯一索引是最终裁决，换编号同样会被拒绝。
- 相同 `request_id`、相同内容的网络重试属于幂等取回，不受活跃运行限制影响，仍按上面的规则返回原记录。
- 同一会话发生并发提问时，数据库原子分配消息序号，保证消息不会使用重复序号。

幂等只能防止客户端重试造成的重复写入。G6 调用模型时仍需要在执行器侧检查运行状态，避免重复调用大模型。

## 四 权限边界

- 只有状态为 `active` 的学生和教师可以使用 AI 会话接口。
- 管理员当前不能创建或读取 AI 学习会话。
- 用户只能访问自己拥有的会话、消息和 Agent 运行。
- 查询其他用户资源时返回 `404`，不会通过 `403` 暴露资源是否存在。
- API 不返回 `agent_runs.error_message`。该字段可能包含模型服务、网络或内部实现细节；客户端只接收安全的 `error_code`。

## 五 分页规则

会话列表和消息列表使用 `limit` 与 `offset`：

- `limit` 省略时默认为 20，允许范围为 1 到 100。
- `offset` 省略时默认为 0，不能小于 0。
- 响应返回 `total` 和 `has_more`，便于前端判断是否继续加载。
- 消息分页从最新消息开始取窗口，但同一页中的消息按照序号从旧到新返回，前端可以直接按阅读顺序显示。

## 六 HTTP API

| 编号 | 方法与路径 | 成功状态 | 作用 |
| --- | --- | --- | --- |
| 1 | `POST /api/v1/conversations` | `201` | 创建会话 |
| 2 | `GET /api/v1/conversations` | `200` | 查询自己的会话列表 |
| 3 | `GET /api/v1/conversations/:conversation_id` | `200` | 查询一条会话 |
| 4 | `DELETE /api/v1/conversations/:conversation_id` | `200` | 根据版本号软删除会话 |
| 5 | `POST /api/v1/conversations/:conversation_id/messages` | `202` | 创建等待执行的 Agent 请求 |
| 6 | `GET /api/v1/conversations/:conversation_id/messages` | `200` | 查询消息历史 |
| 7 | `GET /api/v1/agent-runs/:request_id` | `200` | 查询一次运行及对应消息 |

### 创建会话

`title` 可以省略；`subject` 和 `education_stage` 必须使用 Runtime 支持的枚举值：

```http
POST /api/v1/conversations
Content-Type: application/json
```

```json
{
  "title": "高等数学复习",
  "subject": "math",
  "education_stage": "high"
}
```

响应示例：

```json
{
  "id": "<conversation_id>",
  "user_id": "<user_id>",
  "title": "高等数学复习",
  "subject": "math",
  "education_stage": "high",
  "version": 1,
  "created_at": "2026-09-07T10:00:00Z",
  "updated_at": "2026-09-07T10:00:00Z"
}
```

### 查询会话列表

```http
GET /api/v1/conversations?limit=20&offset=0
```

```json
{
  "items": [],
  "limit": 20,
  "offset": 0,
  "total": 0,
  "has_more": false
}
```

### 查询单个会话

```http
GET /api/v1/conversations/<conversation_id>
```

返回结构与创建会话相同。客户端执行删除前应通过该接口或列表接口读取最新 `version`。

### 软删除会话

```http
DELETE /api/v1/conversations/<conversation_id>
Content-Type: application/json
```

```json
{
  "expected_version": 1
}
```

如果服务器中的版本已经变化，返回 `409 conversation_update_conflict`。提问操作会增加会话版本，因此客户端不能长期缓存创建会话时得到的版本。

### 提交问题

```http
POST /api/v1/conversations/<conversation_id>/messages
Content-Type: application/json
```

```json
{
  "request_id": "<client_generated_request_id>",
  "content": "请解释牛顿第二定律"
}
```

成功时返回用户消息、等待中的 AI 消息和 Agent 运行：

```json
{
  "user_message": {
    "id": "<user_message_id>",
    "conversation_id": "<conversation_id>",
    "sequence_number": 1,
    "role": "user",
    "content": "请解释牛顿第二定律",
    "status": "completed",
    "version": 1,
    "created_at": "2026-09-07T10:01:00Z",
    "updated_at": "2026-09-07T10:01:00Z"
  },
  "assistant_message": {
    "id": "<assistant_message_id>",
    "conversation_id": "<conversation_id>",
    "sequence_number": 2,
    "role": "assistant",
    "content": "",
    "status": "pending",
    "version": 1,
    "created_at": "2026-09-07T10:01:00Z",
    "updated_at": "2026-09-07T10:01:00Z"
  },
  "run": {
    "id": "<agent_run_id>",
    "conversation_id": "<conversation_id>",
    "user_message_id": "<user_message_id>",
    "assistant_message_id": "<assistant_message_id>",
    "request_id": "<client_generated_request_id>",
    "status": "pending",
    "started_at": null,
    "finished_at": null,
    "error_code": null,
    "version": 1,
    "created_at": "2026-09-07T10:01:00Z",
    "updated_at": "2026-09-07T10:01:00Z"
  }
}
```

会话已有活跃主线运行（`pending` 或 `running`）时，用不同的 `request_id` 再次提问返回 `409 conversation_has_active_run`，提示客户端等待原运行结束后再提问。该响应不回显数据库唯一索引名、数据库报错或请求正文；相同 `request_id`、相同内容的重试仍按幂等规则返回原运行。

### 查询消息历史

```http
GET /api/v1/conversations/<conversation_id>/messages?limit=20&offset=0
```

响应返回 `items`、`limit`、`offset`、`total` 和 `has_more`。AI 消息由 G6 执行器从 `pending` 推进为 `completed` 或 `failed`；失败回答不保存不完整正文。

### 查询 Agent 运行

```http
GET /api/v1/agent-runs/<request_id>
```

响应结构与提交问题相同。客户端可以使用该接口恢复刷新页面前创建的运行，但 G6 完成后实时回答应优先使用 SSE 流，而不是高频轮询。运行所属会话被软删除后，该接口统一返回 `404 agent_run_not_found`，不向客户端暴露运行记录仍保留在数据库中的内部状态。

## 七 错误码

| HTTP 状态 | 错误码 | 含义 |
| --- | --- | --- |
| `400` | `invalid_request` | JSON 格式无效或缺少必需字段 |
| `400` | `invalid_conversation_id` | 会话编号不是有效 UUID |
| `400` | `invalid_conversation_metadata` | 标题非法，或学科/学习阶段缺失、不受支持、超出限制 |
| `400` | `invalid_pagination` | 分页参数不是整数或超出范围 |
| `400` | `invalid_conversation_version` | 会话版本不是有效正整数 |
| `400` | `invalid_agent_request_id` | 幂等请求编号为空或超过长度限制 |
| `400` | `invalid_conversation_message` | 问题为空或超过长度限制 |
| `403` | `ai_conversation_forbidden` | 当前用户角色不能使用 AI 会话 |
| `403` | `user_disabled` | 用户已经被禁用 |
| `404` | `user_not_found` | 当前用户不存在 |
| `404` | `conversation_not_found` | 会话不存在、已删除或不属于当前用户 |
| `404` | `agent_run_not_found` | 运行不存在、不属于当前用户或所属会话已经删除 |
| `409` | `conversation_update_conflict` | 会话版本已经变化或会话已被删除 |
| `409` | `agent_request_conflict` | `request_id` 已被不同请求占用 |
| `409` | `conversation_has_active_run` | 同一会话已有活跃主线运行：不同 `request_id` 的提问被拒，或删除会话时仍有未结束的运行 |
| `500` | `internal_error` | 未分类的服务器内部错误 |

## 八 数据库迁移和测试

已经执行过的迁移不可修改。后续调整数据结构时必须新增时间戳更大的前向迁移。

测试数据库执行迁移：

```powershell
$env:TEST_DATABASE_URL=((Get-Content -LiteralPath ".env.test" | Where-Object { $_ -match '^TEST_DATABASE_URL=' } | Select-Object -First 1) -replace '^TEST_DATABASE_URL=', '').Trim().Trim('"').Trim("'"); $env:GOOSE_DRIVER="postgres"; $env:GOOSE_MIGRATION_DIR="migrations"; $env:GOOSE_DBSTRING=$env:TEST_DATABASE_URL; goose validate; goose up; goose status
```

分层测试：

```powershell
go test ./internal/repository -run 'ConversationRepository|AgentRunRepository' -v -count=1
go test ./internal/service -run ConversationService -v -count=1
go test ./internal/handler -run ConversationHandler -v -count=1
go test ./internal/router -run ConversationRoutes -v -count=1
go test ./... -count=1
```

## 九 G6 接入边界

G6 已复用 Agent 运行状态机，没有创建第二套主线消息记录。Go 后端负责认证、会话权限、请求幂等、数据库状态和 SSE 对外连接；Python Runtime 负责只读上下文、推理与 Agent 编排。

当前边界包括：

- 冻结 Go 与 Python 的内部请求和事件协议。
- 从 `pending` 安全推进为 `running`，并处理完成、失败与取消。
- 将 Python 事件转换为稳定的 SSE 事件类型。
- 在客户端断开、超时和 Python 不可用时收敛数据库状态。
- 保证同一个 `request_id` 不会触发重复模型调用。

## 十 G6 Runtime 配置

Go 侧配置集中在 `internal/config`，关键变量如下：

| 变量 | 说明 | 默认/限制 |
| --- | --- | --- |
| `AGENT_RUNTIME_BASE_URL` | Python Runtime 基地址 | 与共享密钥都为空时禁用；只配置一个会降级 |
| `AGENT_RUNTIME_SHARED_SECRET` | Go 到 Python 的内部凭证 | 32–512 个可打印 ASCII 字符，不能含空白 |
| `AGENT_RUNTIME_CONNECT_TIMEOUT` | 建立连接超时 | 3 秒 |
| `AGENT_RUNTIME_RESPONSE_HEADER_TIMEOUT` | 等待响应头超时 | 5 秒 |
| `AGENT_RUNTIME_NO_EVENT_TIMEOUT` | 无事件超时 | 30 秒 |
| `AGENT_RUNTIME_MAIN_TOTAL_TIMEOUT` | main 总超时 | 9 分钟 |
| `AGENT_RUNTIME_SIDE_TOTAL_TIMEOUT` | side 总超时 | 3 分钟 |
| `AGENT_RUNTIME_CLEANUP_TIMEOUT` | 终态清理超时 | 3 秒 |

Python Runtime 使用独立变量，不读取旧 MySQL ORM：

| 变量 | 说明 |
| --- | --- |
| `AGENT_RUNTIME_SHARED_SECRET` | 与 Go 完全一致的内部凭证 |
| `AGENT_RUNTIME_DATABASE_URL` | Runtime 只读 PostgreSQL DSN |
| `AGENT_RUNTIME_DATABASE_MIN_POOL_SIZE` / `MAX_POOL_SIZE` | 有界连接池 |
| `AGENT_RUNTIME_DATABASE_COMMAND_TIMEOUT_SECONDS` | PostgreSQL 查询超时 |
| `AGENT_RUNTIME_MODEL_API_KEY` | 模型服务密钥，不提交到仓库 |
| `AGENT_RUNTIME_MODEL_BASE_URL` | OpenAI-compatible 模型地址 |
| `AGENT_RUNTIME_MAIN_MODEL` / `SIDE_MODEL` | 主回答和旁路模型名 |
| `AGENT_RUNTIME_MODEL_TIMEOUT_SECONDS` | 单次模型调用超时，默认 90 秒，最大 300 秒 |
| `AGENT_RUNTIME_RAG_ENABLED` | 是否启用可选 Chroma RAG |

Python 模块导入不建立数据库、模型或向量库连接；连接在 FastAPI lifespan
启动时显式创建，关闭时逆序释放。数据库或模型缺失时健康状态为 `degraded`，
请求返回可重试的安全错误；RAG 缺失只标记 `unavailable`，主/旁路仍可运行。

当前主回答和旁路默认都使用 `deepseek-flash`。规划、物理建模、结构化草稿、修订和主线自由文本生成启用高强度思考；数学任务提取、语义验证和旁路小窗口关闭思考。模型 SDK 自动重试关闭，失败由用户通过显式重试接口创建新运行，避免不确定网络故障造成重复计费和不可审计的重复生成。

## 十一 G6 流式事件

客户端创建问题或旁路轮次得到 `request_id` 后，连接：

```http
POST /api/v1/agent-runs/<request_id>/stream
Authorization: Bearer <access_token>
Accept: text/event-stream
```

标准事件顺序为 `started` → 若干 `progress`/`heartbeat`/`delta` → `completed` 或 `error`。
示例：

```text
event: started
data: {"run_id":"<run_id>","request_id":"<request_id>"}

event: progress
data: {"run_id":"<run_id>","request_id":"<request_id>","stage":"planning"}

event: delta
data: {"run_id":"<run_id>","request_id":"<request_id>","content":"答案片段"}

event: completed
data: {"run_id":"<run_id>","request_id":"<request_id>"}
```

心跳是 SSE 注释帧 `: heartbeat`，不携带 JSON。收到 `error` 后前端清除本次临时文本，
并根据 `retryable` 决定是否展示“回答失败，请重试”；服务不会自动重试模型调用。
Python 的 `completed` 只表示生成结束，Go 只有在数据库完整回答事务成功后才向浏览器发送 `completed`。

## 十二 旁路接口

旁路回答与主线消息隔离，线程围绕一条已完成的助手消息锚点创建：

| 方法 | 路径 | 作用 |
| --- | --- | --- |
| `POST` | `/conversations/:conversation_id/side-threads` | 创建或幂等取得锚点线程 |
| `GET` | `/conversations/:conversation_id/side-threads` | 分页查询线程 |
| `GET` / `DELETE` | `/side-threads/:side_thread_id` | 查询或按版本软删除线程 |
| `POST` | `/side-threads/:side_thread_id/interactions` | 创建旁路问题和 pending run |
| `GET` | `/side-threads/:side_thread_id/interactions` | 分页查询旁路历史 |
| `GET` | `/side-interactions/:interaction_id` | 查询旁路轮次及最新运行 |
| `POST` | `/agent-runs/:request_id/side-retries` | 重试失败/取消的旁路运行 |
| `POST` | `/agent-runs/:request_id/stream` | 主线和旁路共用 SSE 入口，按 `mode` 分流 |

每条旁路轮次只有一个问题记录，回答只在完整成功时写入；失败、取消、超时或断开保留空回答，
重试复用原轮次并创建不可分叉的 `retry_of_run_id`。同一会话允许一个 main 和一个 side 并行，
同模式运行互斥；旁路线程软删除后所有线程和轮次查询均返回资源不存在。

## 十三 错误码与安全边界

常见流式错误包括：

| 错误码 | 含义 | 是否可重试 |
| --- | --- | --- |
| `runtime_unavailable` | Go 无法连接 Python Runtime | 是 |
| `runtime_timeout` | 无事件或总处理超时 | 是 |
| `runtime_protocol_error` | Python 返回非法事件或顺序 | 是 |
| `runtime_answer_too_large` | 回答超过模式限制 | 是 |
| `model_unavailable` | Python 模型依赖不可用 | 是 |
| `agent_start_timeout` | pending 运行未在 TTL 内启动 | 是 |
| `conversation_has_active_run` / `side_active_run_conflict` | 删除或新建与活跃运行冲突 | 否，需等待或刷新 |

Go 不向客户端返回 Python 异常、数据库 DSN、对象键、访问密钥或完整请求正文；资源越权统一伪装为 `404`。

## 十四 迁移、自动化与人工验收命令

不要修改已经执行过的迁移。当前测试库应至少迁移到 `20260910000000`：

```powershell
$env:TEST_DATABASE_URL=((Get-Content -LiteralPath ".env.test" | Where-Object { $_ -match '^TEST_DATABASE_URL=' } | Select-Object -First 1) -replace '^TEST_DATABASE_URL=', '').Trim().Trim('"').Trim("'"); $env:GOOSE_DRIVER="postgres"; $env:GOOSE_MIGRATION_DIR="migrations"; $env:GOOSE_DBSTRING=$env:TEST_DATABASE_URL; goose validate; goose status
```

自动化测试：

```powershell
go test ./... -count=1
Set-Location D:\computer\project\starway-agent
& ".\.venv\Scripts\python.exe" -m pytest -q
```

可选 Python PostgreSQL 只读集成测试（未设置 DSN 时会明确跳过）：

```powershell
$env:AGENT_RUNTIME_DATABASE_URL=$env:TEST_DATABASE_URL
& ".\.venv\Scripts\python.exe" -m pytest tests/test_runtime_postgres_integration.py -q
```

具备模型密钥、PostgreSQL、Go 服务和 Python Runtime 后的人工主/旁路验收顺序：

1. 启动 Python：`uvicorn runtime_main:app --host 127.0.0.1 --port 8001`，确认 `/internal/v1/health`。
2. 启动 Go，确认 `/health` 的 `agent_runtime` 为 `available`。
3. 登录学生账号，创建会话和主问题，连接 `/agent-runs/<request_id>/stream`，检查 `started/delta/completed` 和数据库完整回答。
4. 以主回答助手消息 ID 创建 side thread，连续创建多轮旁路问题并连接同一 SSE 入口，确认主历史不混入旁路内容。
5. 主回答运行中对旧锚点发起 side，确认一个 main 与一个 side 能并行。
6. 停止 Python，确认 Go 普通接口仍可用、健康状态降级；验证流中断后运行失败/取消且回答为空，再调用重试接口。

截至 2026-09-11，已经人工完成真实 PostgreSQL 只读查询、Go 与 Python 健康探测、Runtime 故障降级与恢复、主回答完整流式闭环、两轮旁路回答、主/旁路历史隔离以及失败后显式重试验证。测试使用本地未跟踪环境变量，文档和提交均不保存真实数据库密码、共享密钥或模型密钥。

## 十五 G7 记忆、上下文和学习画像

G7 在 G5/G6 会话基础上增加用户个性化与可追溯记忆。Go 负责授权、写入、版本控制和生命周期；Python Runtime 通过只读 PostgreSQL/Redis 获取上下文、生成摘要和向量检索候选。Redis 是可丢失缓存，查询失败时回退 PostgreSQL；它不是业务数据真相来源。

### 用户可调用的 G7 接口

| 方法 | 路径 | 作用 |
| --- | --- | --- |
| `GET` | `/api/v1/conversations/:conversation_id/pin` | 查询当前会话固定回答的元数据 |
| `PUT` | `/api/v1/conversations/:conversation_id/pin` | 固定或原子替换一条已完成的助手回答 |
| `DELETE` | `/api/v1/conversations/:conversation_id/pin` | 按版本解除当前 Pin |
| `GET` | `/api/v1/me/learning-profile` | 读取当前用户学习画像 |
| `PATCH` | `/api/v1/me/learning-profile` | 按 `expected_version` 更新画像；用户明确设置优先于系统推断 |
| `GET` | `/api/v1/me/learning-events` | 按学科、学段、知识点、状态分页查询本人学习事件 |
| `POST` | `/api/v1/me/learning-events/:event_id/resolve` | 暂时斩掉/标记掌握一条学习事件 |
| `POST` | `/api/v1/me/learning-events/:event_id/restore` | 恢复此前斩掉的事件 |
| `POST` | `/api/v1/me/learning-events/:event_id/dispute` | 标记对事件结论有异议 |
| `DELETE` | `/api/v1/me/learning-events/:event_id` | 删除允许删除的 AI 派生事件 |

Pin 只保存引用及版本，不复制答案正文；Runtime 读取后把完整 Pin 放入上下文。每个主会话最多一个 Pin，不同会话互不影响。连续两次明显偏离后发送 `notice`，之后持续偏离不重复打扰；回到相关主题会重置计数。`notice` 是非终态事件，后续仍可收到 `delta` 和 `completed`，也不自动解除 Pin。

学习事件包含来源类型、来源编号、会话编号和可选的 AgentRun 编号；用户可以管理事件生命周期。G7 不把单次问答直接当作最终掌握度，也不实现复习调度、自动出题或复习子 Agent；复习子 Agent 属于后续独立 G7.1 阶段。

### 内部 Runtime 契约

以下接口只供受共享密钥保护的 Go/Python Runtime 内部调用，不是浏览器公开 API：

| 方法与路径 | 用途 |
| --- | --- |
| `POST /internal/v1/memory/embeddings` | 为 Go 待持久化的记忆生成并校验 `text-embedding-v4` 向量 |
| `POST /internal/v1/memory/search` | 按用户、学科、学段、状态及相似度筛选学习事件和历史分段 |
| `POST /internal/v1/memory/detail` | 仅按已授权记忆编号读取对应主线或旁路原始片段 |

主提问可设置 `memory_search_mode`：`off` 明确跳过向量记忆检索；`auto` 由固定 Workflow（工作流）结合问题类型决定是否检索；`force` 要求执行检索，检索能力不可用时返回可重试错误，不能悄悄当作普通回答继续。旧客户端省略该字段时使用服务端默认策略。

### 上下文顺序和预算

主线/旁路共用结构化上下文构建器，按以下顺序组装：

1. 系统规则。
2. 当前 Pin（若未已包含在历史中，完整加入且按消息编号和版本去重）。
3. 精简用户画像（个性化关闭时不加入）。
4. 当前会话总览摘要。
5. 按需检索到的学习事件和历史分段；去掉已在 Pin、锚点或近期历史中的来源。
6. 工具资料和教材知识库资料。
7. 有界的近期完整主线问答；旁路还会加入锚点和旁路近期问答。
8. 当前问题。

超出软预算时，先去掉低相关度检索项，再裁剪较旧旁路历史和较旧主线历史。Pin 不参与普通上下文软预算削减，不压缩、不静默截断；最终仍检查模型的真实物理上下文窗口，超限时安全拒绝。分段摘要覆盖有限的成功轮次，总览按边界重建，原始消息保留以供授权详情读取。

### G7 自动化与集成验收

测试库必须应用全部迁移至 `20260913000000_create_learning_event_extraction_jobs.sql`，并在该数据库安装 pgvector；不得修改或重放已执行迁移。

```powershell
goose -dir migrations validate
go test ./... -count=1
go vet ./...
Set-Location D:\computer\project\starway-agent
& ".\.venv\Scripts\python.exe" -m pytest -q
```

真实集成测试使用未跟踪 `.env` 中的 Runtime PostgreSQL/Redis URL，以及 `.env.test` 中带 pgvector 的隔离测试库。运行这些测试前，只设置进程级变量，不要把连接 URL、密码或 API 密钥打印到终端或提交到仓库。Go `-race` 需要本机安装受支持的 C 编译器；未安装时应记录为未执行，不能写成通过。本机已安装 MSYS2 UCRT64 GCC（16.2.0，`CGO_ENABLED=1`），2026-09-15 的 G7.1 收尾审计已执行 `go test -race ./... -count=1` 并通过。

截至 2026-09-14，人工 G7 端到端已验证：完整 Pin 与近期历史去重；连续偏离通知且回答继续；超过 10/50 轮的分段/总览边界；简单问题跳过记忆搜索、明确历史问题检索；学习事件来源反查和斩掉后不再命中；Redis 停止时 PostgreSQL 回退、恢复后健康与缓存预热恢复；向量依赖异常时 `auto` 降级与 `force` 可重试错误。Go 写入的版本化 Redis 信封也已由 Python 只读集成测试成功解析。完整执行结果见 [G7 完整执行方案](G7_完整执行方案.md)。

## 十六 G7.1 复习子 Agent

G7.1 复用本文档的会话、运行和 SSE 入口，不新增第二套流式协议。变化集中在三处：运行模式增加到四种、Runtime 内部事件词汇、以及复习运行在终态事件里多带的业务字段。

### 四种运行模式

| 模式 | 触发接口 | 输入来源 | 终态事件带什么 |
| --- | --- | --- | --- |
| `main` | `POST /conversations/:conversation_id/messages` | 请求携带消息与上下文策略 | 完整回答 |
| `side` | `POST /side-threads/:side_thread_id/interactions` | 请求携带旁路问题、锚点与上下文策略 | 完整回答 |
| `review_generate` | `POST /me/review-plans/:plan_id/sessions` | 请求只带 `review_session_id` 和 `review_item_id`，题目快照与学生画像由 Python 只读加载 | 题号、难度、公开题面、`next_action=answer` |
| `review_evaluate` | `POST /me/review-items/:item_id/answer` | 同上，评价依据是数据库里的题目快照、隐藏评分规则和本题学生答案 | 本题结论、整场结论、会话状态、`next_action` |

主线与旁路必须携带 `message` 与 `context_policy`；复习模式一个字段都不允许出现，题目正文也不进入 Go 到 Python 的请求。复习 Conversation 由启动接口内部创建，不出现在 `/conversations` 的创建、列表、历史和删除结果里。

### Runtime 内部事件

Go 到 Python 的内部流式协议（`POST /internal/v1/agent-runs/stream`，受共享密钥保护）只有以下六种事件，没有 `started`：`started` 是 Go 在写出响应头之前自己产生的对外事件。

| 内部事件 | 含义 | 是否对外可见 |
| --- | --- | --- |
| `progress` | 高层阶段变化，例如 `loading_context`、`planning`、`generating_answer` | 是，映射为对外 `progress` 与 `stage` |
| `delta` | 回答或题面的公开文本增量 | 是 |
| `notice` | 非终态提示，例如 Pin 偏离提醒 | 是，不改变回答继续 |
| `completed` | Python 认为本次生成结束 | 由 Go 在校验并落库后转成对外 `completed` |
| `error` | 安全错误，带 `code`、`message` 和 `retryable` | 是 |
| `heartbeat` | 保活信号 | 否，对外写成 SSE 注释帧 `: heartbeat` |

Python 的 `completed` 不代表业务成功：复习模式的题目、评价结论和会话状态都要由 Go 在事务里写入之后，才会向客户端发出真正的终态事件。

### 复习运行的对外 SSE

入口不变：

```http
POST /api/v1/agent-runs/<request_id>/stream
Authorization: Bearer <access_token>
Accept: text/event-stream
```

出题运行只发公开题面：

```text
event: started
data: {"run_id":"<run_id>","request_id":"<request_id>"}

event: progress
data: {"run_id":"<run_id>","request_id":"<request_id>","stage":"generating_answer","item_ordinal":1,"item_difficulty":"medium"}

event: delta
data: {"run_id":"<run_id>","request_id":"<request_id>","content":"解下列一元一次方程：…"}

event: completed
data: {"run_id":"<run_id>","request_id":"<request_id>","item_ordinal":1,"item_difficulty":"medium","next_action":"answer"}
```

评价运行在终态事件里带结论和下一步动作：

```text
event: completed
data: {"run_id":"<run_id>","request_id":"<request_id>","item_ordinal":1,"item_difficulty":"medium","result":"partial","next_action":"stream_next_question","next_request_id":"<下一题的运行编号>"}

event: completed
data: {"run_id":"<run_id>","request_id":"<request_id>","item_ordinal":3,"item_difficulty":"hard","result":"passed","session_result":"passed","session_status":"completed","next_action":"completed","next_review_at":"2026-09-18T09:00:00+08:00"}
```

`next_action` 的取值与文章开头 `main`/`side` 的模式无关，只描述复习会话：`answer` 等学生作答、`stream_next_question` 继续消费下一题、`retry` 需要显式重试、`completed` 整场结束。失败时发 `error`，带安全 `code`/`message` 和布尔 `retryable`；`retryable` 为真才允许调用 `POST /agent-runs/:request_id/review-retries`，且只能重试评价，不能改写原答案。

### 复习公开接口

| 方法 | 路径 | 作用 |
| --- | --- | --- |
| `POST` | `/api/v1/me/learning-events/:event_id/review-decision` | 按学习事件选择需要复习/已掌握，建立或更新唯一计划 |
| `GET` | `/api/v1/me/reviews/due` | 查询已到期的复习计划 |
| `GET` `DELETE` | `/api/v1/me/review-plans/:plan_id` | 读取详情、软删除计划 |
| `POST` | `/api/v1/me/review-plans/:plan_id/{pause,resume,snooze}` | 暂停、恢复、延后 24 小时 |
| `POST` `GET` | `/api/v1/me/review-plans/:plan_id/sessions` | 开始复习（返回已有未结束会话）、查询历史 |
| `GET` | `/api/v1/me/review-sessions/:session_id` | 会话详情、当前题与 `next_action` |
| `POST` | `/api/v1/me/review-items/:item_id/answer` | 提交本题唯一一次正式答案 |
| `POST` | `/api/v1/me/review-sessions/:session_id/self-assessment` | 整场转入学生自评 |
| `POST` | `/api/v1/me/review-sessions/:session_id/cancel` | 取消并释放唯一会话约束 |
| `POST` | `/api/v1/agent-runs/:request_id/review-retries` | 显式重试失败的评价运行 |
| `POST` | `/api/v1/me/review-sessions/:session_id/items/:item_id/side-threads` | 复习结束后对该题建立旁路多轮追问 |

复习模式没有新增内部 Runtime 接口：题目快照、隐藏评分规则和错因由 Go 写入 PostgreSQL，Python 只用只读账号读取，公共响应和普通日志都不包含标准答案、评分规则和模型内部推理。

### G7.1 自动化与真实集成验收

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-backend"
go test ./... -count=1
go test -race ./... -count=1
goose -dir migrations validate
```

```powershell
Set-Location D:\computer\project\starway-agent
& ".\.venv\Scripts\python.exe" -m pytest -q
```

真实依赖集成与人工端到端验收要求、逐条结论和已知限制见 [G7.1 完整执行方案](G7.1_复习子Agent_完整执行方案.md) 的任务 23；状态机、判分和隐私边界见 [G7.1 设计冻结与面试知识](G7.1_复习子Agent_设计冻结与面试知识.md)。

## 十七 G8 对 AI 接口的影响：认证与准入

本节只写 G8 改动中与 AI 接口直接相关的部分；设备会话、Cookie、CSRF 和七组限流的完整说明见 [G8 设计冻结与面试知识](G8_多实例安全与Redis治理_设计冻结与面试知识.md)，认证接口本身见 README，不在这里重复。

### 认证：访问令牌带会话编号

本文件里的全部接口都在受保护路由下，使用带会话编号（`sid`）的访问令牌，服务端按「用户 + 会话编号」回查 PostgreSQL 会话与用户状态。因此退出、退出全部、改密码和禁用账号对之后开始的新请求立即生效，不再只看令牌签名。会话已失效返回 `401 session_invalid`；查询会话所需的数据库不可用时返回 `503 auth_unavailable` 并**拒绝请求**，不会仅凭签名通过。旧版本签发的不含 `sid` 的访问令牌会被拒绝，需要重新登录一次。

### 准入：哪些 AI 请求消耗额度

新 AI 工作的额度判定在业务层完成，判定的是「是否发起新工作」，不是每个请求。与额度相关的接口：

| 接口 | 是否消耗 AI 额度 |
| --- | --- |
| `POST /api/v1/conversations/:conversation_id/messages`（主线提问） | 是 |
| `POST /api/v1/agent-runs/:request_id/retries`（主动重试） | 是 |
| `POST /api/v1/side-threads/:side_thread_id/interactions`（旁路轮次，含复习追问）与对应重试 | 是 |
| `POST /api/v1/me/review-plans/:plan_id/sessions`（开始复习） | 是 |
| `POST /api/v1/agent-runs/:request_id/review-retries`（复习运行重试） | 是 |
| `POST /api/v1/conversations/:conversation_id/side-threads`（只建旁路线程） | 否，额度在该线程第一次建轮次时扣 |
| `POST /api/v1/agent-runs/:request_id/stream`（流式输出） | 否 |
| `POST /api/v1/me/review-items/:item_id/answer`（同场复习作答与随后判分） | 否 |

主线、旁路和复习**共用同一个「AI 用户」额度**，不会因为换入口而成倍放大；另有跨实例合计的「AI 全平台」额度。两条规则值得记住：

- **同编号确认重放不重复计额**：额度判定之前先按「用户 + 请求编号」查询是否已有该运行，命中即直接返回原结果，不调用限流器、也不创建新工作。
- **已经在进行的工作不中途限流**：流式输出与同一场复习的后续步骤不重新准入，避免回答或复习进行到一半被额度打断。代价是这些后续运行不单独计入额度。

### 拒绝时的响应

额度耗尽返回 `429`，错误码 `rate_limited`，并带 `Retry-After` 响应头（秒，最小值 1）；客户端应等待该秒数后再发起新的请求。Redis 不可用时会改用更严格的**进程内**本地额度（AI 用户桶默认 1 次 / 5 分钟），仍然拒绝而不是放行；跨实例总量类额度在降级期间不参与判定。降级路径上没有任何可用额度桶时返回 `503 rate_limit_unavailable`，属于可重试的暂时不可用，不是额度耗尽。

上述准入在创建运行之前完成，因此被拒绝的请求不会留下半成品运行；但仓储层以并发冲突或重试冲突拒绝的请求，额度已经扣过一次，属于已知的计数偏严边界。

## 十八 AI 图片输入（主线）

主线会话支持“文字 + 有序图片”。图片先上传拿到编号，再在提问正文里按 `image_ids` 顺序引用；旁路问答与复习子 Agent 没有图片入口。设计取舍见《AI 图片输入：设计冻结与面试知识》，验收报告见《AI 图片输入完成验收报告》。

### 图片管理接口

| 方法 | 路径 | 成功 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/v1/ai-images` | 201（首次）／200（幂等重放） | 多部分正文，表单字段**恰好** `request_id` 与 `file` |
| GET | `/api/v1/ai-images/:image_id/preview` | 200 | 只签发短期授权地址，不读取对象内容 |
| DELETE | `/api/v1/ai-images/:image_id` | 200（首次与重放都返回快照） | 软删；被消息引用时拒绝 |
| POST | `/api/v1/image-clarifications/:clarification_id/answers` | 201（首次）／200（幂等重放） | 回答澄清并创建继续运行 |

上传与删除的响应都是 `{ "image": {...}, "replayed": <bool> }`。`image` 字段为 `id`、`upload_request_id`、`original_filename`、`mime_type`、`size_bytes`、`width`、`height`、`status`、`expires_at`、`delete_after`（可选）、`deleted_at`（可选）、`version`、`created_at`、`updated_at`；宽高与 `mime_type` 来自服务端真实解码，不是客户端声明。预览响应是 `{ "url": "...", "expires_in_seconds": <int> }`。

**预览地址与内部读取地址是两套东西**：`preview` 返回的是给浏览器用的短时授权地址；Runtime 使用的那份是 Go 在发起运行前内部签发、只对 Python 交付的 `fetch_url`（带到期时间）。两者都不进日志、不进历史响应，客户端也拿不到 `fetch_url`。

### 请求指纹与幂等

- 上传按「用户 + `request_id`」记请求指纹：同编号同内容重放返回原图片与 `replayed:true`，同编号换文件返回 `409 image_upload_request_conflict`。
- 提交结果不确定（例如写入后连接中断）返回 `503 image_upload_result_uncertain`，并保留候选对象交给孤儿扫描，不立即删除。
- 回答澄清按「澄清编号 + `request_id`」幂等，重放返回同一继续运行。

### 提问、重试与澄清语义

主线运行查询的 `run.has_retry` 和历史助手消息的 `run.has_retry` 是数据库计算的子运行存在性（布尔值，包含 false）。一个父运行最多创建一个重试子运行；同一新 request_id 的幂等重放不算再创建。前端在已重试的父运行上不再展示“重新尝试”，刷新/重启后仍以此权威事实判断，不用本地点击次数假装保证。历史子运行在另一页也不影响该字段。读到 false 后若其他页面抢先重试，最终仍由现有父运行锁与冲突规则裁决；未知提交应核对/同号重放，不生成新编号重复提交。这里限制的是每个运行，不是整条失败链只能有一次重试。

- 提问请求新增 `image_ids`（字符串数组，按语义顺序）：缺失、`null`、空数组都表示纯文本提问。跨用户的图片编号按“不存在”处理，不泄露存在性。
- 重试请求**不接受** `image_ids`：请求体里出现该字段即视为显式携带图片编号并被拒绝。重试的图片引用由服务端按父运行原顺序复制，并同步延期有效期。
- 图片只属于产生它的那条用户消息，不会被后续提问自动继承；每次带图提问都要重新引用。
- 需要澄清时，运行以零回答增量完成，并在完成事件与运行详情里给出 `clarification_id`；回答后由**新的运行**继续（不是恢复原运行），继续运行使用澄清专用来源指纹去匹配可复用分析。

### 历史里的图片与视觉分析

用户消息响应新增两个字段，纯文本消息下都省略，响应体与图片功能上线前逐字节一致：

- `images[]`：`id`、`ordinal`（顺序）、`original_filename`、`mime_type`、`size_bytes`、`width`、`height`、`availability`。**不含**对象键、SHA-256 摘要、删除原因、租约或任何临时地址。
- `vision_analysis`：原样携带已持久化的分析对象（含 `status`、`schema_version`、逐图结论与投影）。

`availability` 只有 `available` 与 `expired` 两种取值，它是**数据库当时**的可见性快照：历史读取不访问对象存储，因此它不承诺对象此刻可下载，也不代表图片会被隐藏——过期图片在历史里保留，重新提问需要重新上传。

运行详情响应另有两个可选字段：`images[]`（本次运行的图片引用）与 `image_clarification`（编号、问题、状态、版本与两个时间），后者是 SSE 最后一帧丢失后恢复澄清编号的唯一入口。

### 图片相关错误码

| 场景 | 状态 | 错误码 |
| --- | --- | --- |
| 上传编号非法 | 400 | `invalid_ai_image_request_id` |
| 图片编号非法 | 400 | `invalid_ai_image_id` |
| 图片内容/类型/尺寸不合法 | 400 | `invalid_ai_image` |
| 文件过大 | 413 | `ai_image_request_too_large` |
| 同编号换文件 | 409 | `image_upload_request_conflict` |
| 图片已被消息引用 | 409 | `image_in_use` |
| 图片不存在或不属于本人 | 404 | `ai_image_not_found` |
| 上传结果不确定 | 503 | `image_upload_result_uncertain` |
| 对象存储不可用 | 503 | `object_storage_unavailable` |
| 图片可用性判定所需依赖不可用 | 503 | `ai_image_input_unavailable` |
| 澄清编号非法 | 400 | `invalid_image_clarification_id` |
| 澄清回答为空或超长 | 400 | `invalid_image_clarification_answer` |
| 澄清不存在或不属于本人 | 404 | `image_clarification_not_found` |
| 澄清已被别的请求回答 | 409 | `image_clarification_conflict` |

读图阶段的技术失败以运行错误帧给出，错误码来自 Runtime 事件原样透出：`vision_image_unavailable`、`vision_model_unavailable`、`vision_output_invalid`、`vision_model_timeout`、`vision_image_timeout`、`vision_dependency_unavailable`、`vision_analysis_failed`；Go 侧“已收到结构化结果但没能落库”固定为 `vision_analysis_persistence_failed`。这些失败都是可重试的，运行落成 `failed`，不会写入半份分析，也不会产生回答增量。

## 十九 双路径主线增量（2026-10-16）

### 创建、继续与重试

仍使用 `POST /api/v1/conversations/:conversation_id/messages`，不是新的分类/解题公开端点。请求最小示例：

```json
{
  "request_id": "c0b93cd2-4012-49c0-8881-a8375a28ecb0",
  "content": "请解释这道题的解题思路",
  "answer_mode": "auto"
}
```

- `answer_mode` 可省略，或为普通字符串 `auto` / `concise` / `deep`；显式 null、空串、错误类型拒绝。auto/concise 不承诺简化直达；风险或不确定性会保守选 Agent。deep 零分类，仍受核查和预算约束。
- `source_run_id` 可省略；存在时必须是合法 UUID，指向本人同会话已完成的通用补问运行（`run_id`，不是 `request_id`）。`content` 填本次澄清回答。来源原题和必要历史由服务端重建，不靠客户端重发整段历史。
- 两个关键字段做与 JSON 解码一致的 Unicode 大小写折叠判重，转义同名键/长 s 别名也不能覆盖已有值。
- 普通新建在能力不可用时，省略/auto 保持 legacy；显式 concise/deep 或通用继续受控拒绝，不静默回落。既有请求的重放按持久化事实判定，不受之后开关翻转支配。
- 同 request_id 的模式、来源、会话、正文和有效有序图组均参与幂等核对；跨会话同编号是不同事实，返回冲突，不是重放。
- 通用补问继续不传 image_ids 时继承来源有序图组；显式有效新图组整体替换，不与旧图合并。图片专用 `/image-clarifications/:clarification_id/answers` 保持原职责，不等于通用补问入口。
- 主动重试仍用 `POST /api/v1/agent-runs/:request_id/retries`，新 request_id 由调用方提供；模式、来源和图片按父运行规则继承，不能由调用方重指定。

### 流与历史

创建响应 202 只表示运行已登记；仍通过 `POST /api/v1/agent-runs/:request_id/stream` 执行。

- legacy/side/review 保留各自既有增量行为。dual_path 主线增加 `step` 轻量事件；它是进展，不是已核查答案或完整思维链。
- dual_path 不发布解题正文 delta；正式正文仅在完成持久化之后的 completed.main_result.body 中出现。只有可信领域释放结果可进入完成事务，候选/升级交接包不可直接发布。
- answer 的 simple_workflow 强度只会是 structure/deterministic；agent 答案必须为 semantic。clarification 是补问，不带答案核查强度。
- 实时主结果可含 candidate_generation/candidate_id 或 missing_information；它们无独立持久化列，历史不伪造这些值。历史助手消息的 run 投影含运行标识与可空事实；未知保持 null，已知 0/false 不得当未知丢弃。
- 非充分初读可经既有图片三态分支结束，不产生解题答案或主结果；客户端不能将任何 completed 都解释为“成功答案”。
- 完成事务提交结果未知：不重跑模型、不追加覆盖赢家的 Fail/Cancel、不发 completed；查询运行/历史确认数据库权威状态，不能把 SSE 断开等同于数据库失败。

### 新增常见拒绝

| 情形 | HTTP（流开始前） | 固定码 |
|---|---|---|
| 模式/来源类型或值非法 | 400 | invalid_answer_mode / invalid_source_run_id |
| 关键字段重复 | 400 | duplicate_request_field |
| 来源不可用/越权/跨会话 | 404 | clarification_source_unavailable |
| 来源链环、超长或超窗 | 400 | clarification_chain_cycle / clarification_chain_too_deep / clarification_chain_out_of_context |
| 新能力不可用 | 503 | dual_path_unavailable |
| 准入锁等待超时 | 503（带 Retry-After） | agent_run_admission_timeout |
| 提交结果不确定 | 503 | run_outcome_unknown |

流开始后对应错误走 SSE，不能改写已经发出的 HTTP 状态。写入/flush/期限失败后停止追加帧。完整边界、配置及测试见 [运行与维护](Agent双路径重构_运行与维护.md)；内部字段不要直接当公开 HTTP 字段透传。
