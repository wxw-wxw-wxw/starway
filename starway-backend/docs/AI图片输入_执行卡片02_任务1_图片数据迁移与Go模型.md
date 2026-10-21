# AI 图片输入执行卡片 02：任务 1——图片数据迁移与 Go 模型

## 一、任务定位

本卡只完成 AI 图片输入阶段的数据结构，不实现仓储、文件上传、对象存储、HTTP 接口、视觉模型调用或后台清理。

对应完整方案：

```text
任务 1：图片数据迁移与 Go 模型
完成后阶段进度：1/16 = 6.25%
```

开始前必须完整阅读：

```text
D:\computer\project\starway-backend\docs\AI图片输入_设计冻结与面试知识.md
D:\computer\project\starway-backend\docs\AI图片输入_完整执行方案.md
D:\computer\project\starway-backend\docs\AI图片输入_执行卡片01_任务0_基线审查.md
```

任务 0 与任务 0A 已完成。不得重新修改其 Python 测试隔离实现，也不得把本任务扩展为图片上传功能。

## 二、任务目标

新增一条前向迁移和对应 Go 领域模型，建立四张表：

```text
ai_images
message_images
message_vision_analyses
image_clarifications
```

必须落实：

1. 用户图片所有权与上传请求幂等键。
2. 图片文件元数据、内容摘要、生命周期状态和清理租约字段。
3. 用户消息对最多三张图片的有序引用。
4. 视觉分析与“文字问题 + 有序图片”的源指纹关联。
5. 单会话最多一条待处理澄清、同一原问题首版最多澄清一次。
6. 明确、可测试的外键删除策略、检查约束、唯一约束和部分索引。
7. 原图对象删除后仍保留消息历史、文件展示元数据、视觉分析和上传幂等墓碑。

## 三、明确不做

本任务禁止实现或修改：

- 图片仓储方法和业务错误。
- 文件解码、MIME 校验、SHA-256 计算或对象上传。
- MinIO/S3 接口和签名地址。
- handler、router、service、main 依赖注入。
- 主线消息创建、请求指纹和重试流程。
- Go 与 Python Runtime 协议。
- Python 代码、依赖或环境配置。
- Redis 锁、后台扫描和对象孤儿清理。
- 任何已执行过的旧迁移。

任务 1 只建立“数据库能够表达什么”，不提前实现“业务如何操作这些数据”。

## 四、文件白名单

只允许新增以下文件：

```text
starway-backend/migrations/20260926000000_create_ai_images.sql
starway-backend/internal/model/ai_image.go
starway-backend/internal/model/image_vision_analysis.go
starway-backend/internal/model/image_clarification.go
starway-backend/internal/repository/ai_image_schema_test.go
```

本任务不应修改：

```text
starway-backend/internal/repository/test_main_test.go
starway-backend/internal/model/conversation.go
starway-backend/go.mod
starway-backend/go.sum
```

现有 `setupTestDB` 和会话结构夹具可在同一个 `repository` 测试包中直接复用。若确认必须修改白名单外文件，立即停止并说明原因，不得自行扩展范围。

## 五、第一个审查闸门：先设计，不改文件

执行者开始后先做只读核对，在修改任何文件前提交第一份审查报告，至少包含：

1. 当前根仓库分支、HEAD 和 `git status --short`。
2. 当前最新迁移编号，确认 `20260926000000` 未被占用。
3. 当前测试数据库名称、用户和已应用迁移版本；不得打印密码。
4. 四张表的完整字段表：字段名、SQL 类型、是否为空、默认值和用途。
5. 完整 Up/Down 草案。
6. 所有约束和索引的名字、条件及保护的不变量。
7. 四张表的外键删除策略及理由。
8. Go 模型结构和常量列表。
9. 自动化测试矩阵。
10. 本任务预计新增的导包及用途。

第一审查闸门未确认前：

- 不创建迁移文件。
- 不执行 `goose up`、`goose down` 或数据库写入。
- 不修改 Go 文件。
- 不提交。

## 六、冻结的数据结构语义

以下是第一审查闸门必须保持的产品语义。SQL 类型和约束表达可以按 PostgreSQL 风格微调，但不能改变含义。

### 6.1 `ai_images`

建议字段：

```text
id
user_id
upload_request_id
object_key
original_filename
mime_type
size_bytes
width
height
sha256
status
last_effective_bound_at
expires_at
delete_after
delete_reason
cleanup_attempt_count
cleanup_lease_until
next_cleanup_at
created_at
updated_at
deleted_at
version
```

冻结要求：

- `id` 使用 UUID，默认由 PostgreSQL 生成。
- `user_id` 必填，引用 `users(id)`，使用 `ON DELETE RESTRICT`；不能因删除用户行而直接丢失对象清理依据。
- `upload_request_id` 使用与现有请求编号一致的有界字符串，去除首尾空白后长度为 1～100。
- `(user_id, upload_request_id)` 唯一；图片变成墓碑后该幂等键仍然保留。
- `object_key` 在对象仍存在或等待删除时必填且全局唯一；进入最终 `deleted` 后允许清空，避免永久保存无用的存储定位信息。
- `original_filename` 是有界非空展示字段，不参与幂等指纹。
- `mime_type` 只允许 `image/jpeg`、`image/png`、`image/webp`。
- `size_bytes` 范围为 1～10 MiB。
- `width`、`height` 范围均为 1～4096。
- `width * height` 使用足够宽的整数计算并限制为不超过 1600 万，避免整数溢出。
- `sha256` 使用 `BYTEA`，固定 32 字节；不得保存十六进制文本冒充原始摘要。
- `status` 只允许 `ready`、`delete_pending`、`deleting`、`deleted`。
- `cleanup_attempt_count` 从 0 开始且不能为负。
- `version` 从 1 开始。
- `expires_at` 必须晚于创建时间。
- `updated_at`、有效绑定时间、删除时间、清理租约时间和下一次清理时间必须满足合理的时间顺序。

状态组合至少保证：

- `ready`：没有 `deleted_at` 和清理租约。
- `delete_pending`：具有删除原因、删除时间和下一次清理时间；没有 `deleted_at` 和清理租约。
- `deleting`：具有删除原因、删除时间和清理租约；没有 `deleted_at`。
- `deleted`：具有删除原因、删除时间和 `deleted_at`；不再持有清理租约或下一次清理时间，`object_key` 允许为空。
- `deleted_at IS NOT NULL` 当且仅当状态为 `deleted`。

需要的索引至少包括：

- 用户上传请求幂等唯一键。
- 非空对象键唯一索引。
- 用户按创建时间读取图片的索引。
- `ready` 图片到期扫描索引。
- `delete_pending`/`deleting` 清理领取索引。

索引必须服务后续明确查询，不为了“可能有用”无边界增加。

### 6.2 `message_images`

字段：

```text
message_id
image_id
ordinal
created_at
```

冻结要求：

- `message_id` 引用 `messages(id)`，使用 `ON DELETE CASCADE`；消息删除时只删除引用关系。
- `image_id` 引用 `ai_images(id)`，使用 `ON DELETE RESTRICT`；存在引用时不能物理删除图片墓碑。
- `(message_id, ordinal)` 唯一。
- `(message_id, image_id)` 唯一。
- `ordinal` 只能是 1、2、3，因此数据库能够保证一条消息最多引用三张图片。
- 序号连续性、消息角色必须为用户、消息与图片属于同一用户等跨行规则留给后续事务业务层验证，不用触发器实现。

### 6.3 `message_vision_analyses`

建议字段：

```text
id
message_id
agent_run_id
source_fingerprint
status
model_name
prompt_version
schema_version
analysis_json
compact_projection
created_at
updated_at
version
```

冻结要求：

- `message_id` 引用 `messages(id)`，会话/消息删除时级联删除分析。
- `agent_run_id` 引用 `agent_runs(id)`；删除策略必须在第一审查闸门说明，不能留下悬空引用。
- `source_fingerprint` 使用固定 32 字节 `BYTEA`。
- `status` 只允许 `sufficient`、`needs_clarification`、`needs_reupload`。
- `analysis_json` 使用 `JSONB`，必须是 JSON 对象，序列化文本不得超过 64 KiB。
- `compact_projection` 是有界非空文本，不保存临时 URL、Base64 或模型原始推理链。
- 模型、提示词版本和结构版本均为有界非空字段。
- 同一 `message_id + source_fingerprint` 只能有一条结果，支持同一原消息的重试复用。
- `agent_run_id` 对应的运行不能产生多条视觉分析。
- 不把 `source_fingerprint` 设为全局唯一；两条独立消息可能具有相同文字和图片内容，不能因此互相抢占关联行。

### 6.4 `image_clarifications`

建议字段：

```text
id
conversation_id
source_message_id
source_run_id
question_content
answer_content
status
answer_request_id
continuation_request_id
resolved_at
created_at
updated_at
version
```

冻结要求：

- 会话、来源消息和来源运行都建立明确外键；删除策略必须与会话级联删除一致，并在第一审查闸门解释。
- `status` 只允许 `pending`、`resolved`、`abandoned`。
- `question_content` 是有界非空文本。
- `answer_content` 为空或是有界非空文本。
- 请求编号使用与现有运行请求编号一致的 1～100 字符规则。
- `pending` 状态不能提前带回答、回答请求编号、继续运行请求编号或 `resolved_at`。
- `resolved` 状态必须具有回答、两个请求编号和 `resolved_at`。
- `abandoned` 必须具有终止时间，不能具有继续运行请求编号。
- 同一会话同时最多一条 `pending`，使用部分唯一索引完成。
- 同一个 `source_message_id` 最多一条澄清，保证首版不会对同一原问题无限追问。
- 非空 `answer_request_id` 和 `continuation_request_id` 分别唯一，支持幂等处理。
- 跨表“消息、运行必须属于同一会话”留给业务事务验证，不修改旧表增加复合唯一键，也不增加数据库触发器。

## 七、Go 模型要求

### 7.1 `internal/model/ai_image.go`

至少定义：

```text
AIImageStatusReady
AIImageStatusDeletePending
AIImageStatusDeleting
AIImageStatusDeleted
AIImage
MessageImage
```

模型字段与迁移字段一一对应：

- PostgreSQL `BYTEA` 在 Go 中使用 `[]byte`。
- 可空字符串、时间使用指针。
- `size_bytes` 使用 `int64`。
- 版本和尺寸使用 `int`，图片顺序使用 `int`。
- 模型不添加面向 HTTP 的 JSON 标签，不在模型层暴露安全响应契约。

### 7.2 `internal/model/image_vision_analysis.go`

至少定义：

```text
VisionAnalysisStatusSufficient
VisionAnalysisStatusNeedsClarification
VisionAnalysisStatusNeedsReupload
MessageVisionAnalysis
```

`analysis_json` 推荐使用 `json.RawMessage`，表达“已经过校验但仍保持 JSON 原文”的领域含义；不得在模型里使用 `map[string]any` 绕过后续严格结构校验。

### 7.3 `internal/model/image_clarification.go`

至少定义：

```text
ImageClarificationStatusPending
ImageClarificationStatusResolved
ImageClarificationStatusAbandoned
ImageClarification
```

模型只表示持久化事实，不在本任务增加状态迁移方法或业务服务。

## 八、导包要求

本任务预计只需要标准库：

- `time`：表示创建、更新、到期、租约和删除时间。
- `encoding/json`：通过 `json.RawMessage` 表达视觉分析 JSONB 内容。

结构测试按实际使用引入：

- `context`：执行测试数据库查询。
- `errors`：识别 PostgreSQL 约束错误。
- `testing`：定义测试与子测试。
- `time`：构造时间边界数据。
- `pgconn`：读取 SQLSTATE 和约束名。
- `pgxpool`：仅在辅助函数签名确实需要时使用连接池类型。

每个新增导包都要在任务报告中说明用途。禁止为了方便引入新的第三方依赖。

## 九、结构测试矩阵

新增测试文件统一使用前缀：

```text
TestAIImageSchema_
```

至少覆盖：

### 9.1 迁移结构

- 四张表、关键字段、字段类型存在。
- 所有外键及 `ON DELETE` 行为符合设计。
- 关键部分索引和唯一索引存在且条件正确。
- Down 按 `image_clarifications → message_vision_analyses → message_images → ai_images` 顺序删除。
- Up/Down/Up 后结构一致。

### 9.2 `ai_images`

- 合法 `ready` 图片可以插入。
- 同一用户相同上传请求编号被唯一约束拒绝。
- 不同用户可以使用相同上传请求编号。
- 非空对象键全局唯一；最终墓碑允许清空对象键。
- SHA-256 非 32 字节被拒绝。
- 文件大小为 0、超过 10 MiB 被拒绝。
- 宽高为 0、超过 4096、总像素超过 1600 万被拒绝。
- 非法 MIME、非法状态、负清理次数、版本小于 1 被拒绝。
- 各状态的合法组合能够插入。
- 各状态缺少必填时间、原因或租约时被对应检查约束拒绝。
- `deleted_at` 与 `deleted` 状态双向一致。
- 时间倒序被拒绝。

### 9.3 `message_images`

- 合法 1、2、3 顺序可以插入。
- `ordinal=0` 和 `ordinal=4` 被拒绝。
- 同一消息重复顺序被拒绝。
- 同一消息重复图片被拒绝。
- 删除消息会删除引用，但不会删除 `ai_images` 行。
- 被消息引用的图片行不能被物理删除。
- 不存在的消息或图片编号被外键拒绝。

### 9.4 `message_vision_analyses`

- 三种合法状态分别可以插入。
- 非法状态、错误摘要长度、非对象 JSON、超过 64 KiB JSON 被拒绝。
- 空模型名、提示词版本、结构版本或精简投影被拒绝。
- 同一消息与同一源指纹重复被拒绝。
- 相同源指纹用于不同消息时允许。
- 同一运行重复分析被拒绝。
- 外键删除行为符合第一审查闸门冻结结果。

### 9.5 `image_clarifications`

- 三种状态的合法组合分别可以插入。
- 非法状态和非法字段组合被拒绝。
- 同一会话第二条 `pending` 被拒绝，已有记录变成终态后允许创建其他来源的澄清。
- 同一来源消息无论原记录处于什么状态，都不能创建第二条澄清。
- 两类请求编号分别验证唯一性和长度。
- 会话、消息、运行外键和删除行为符合设计。

### 9.6 安全字段

通过数据库目录和 Go 模型反向检查确认不存在以下字段：

```text
signed_url
preview_url
base64
raw_model_response
reasoning_content
```

测试错误信息不得打印对象键、摘要内容、连接串或密钥。

## 十、迁移执行安全流程

### 10.1 修改前只读守卫

从 `.env.test` 加载 `TEST_DATABASE_URL`，但不得输出完整连接串。必须先查询并确认：

```sql
SELECT current_database(), current_user;
SELECT MAX(version_id) FILTER (WHERE is_applied) FROM goose_db_version;
```

要求：

- 数据库必须是 `starway_test`。
- 当前已应用最新版本必须与仓库现状一致。
- 四张新表在第一次 Up 前必须不存在。

任一条件不符合立即停止，不执行迁移。

### 10.2 第一审查闸门确认后

依次执行：

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-backend"
goose -dir migrations validate
goose -dir migrations status
goose -dir migrations up
```

`GOOSE_DRIVER`、`GOOSE_DBSTRING`、`GOOSE_MIGRATION_DIR` 可以使用当前 PowerShell 进程变量设置，但不得写入仓库文件或打印密钥。

### 10.3 Up/Down/Up

只允许在确认无误的 `starway_test` 上执行：

1. `goose up` 应只应用本任务的新迁移。
2. 运行结构聚焦测试。
3. `goose down` 应只回退本任务的新迁移。
4. 查询确认四张新表均不存在，旧表仍存在。
5. 再执行 `goose up`。
6. 再运行结构聚焦测试。
7. 最终数据库必须停在新迁移已应用状态。

如果新迁移已经被执行后才发现设计错误，不得修改原文件伪造历史；立即停止，由用户决定是否回退未共享的本地测试迁移，或新增修正迁移。

## 十一、验证命令

聚焦测试：

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-backend"
go test ./internal/repository -run '^TestAIImageSchema_' -v -count=1
```

模型与仓储包测试：

```powershell
go test ./internal/model ./internal/repository -count=1
```

Go 全量测试和静态检查：

```powershell
go test ./... -count=1
go vet ./...
```

迁移与格式检查：

```powershell
goose -dir migrations validate
gofmt -l internal/model/ai_image.go internal/model/image_vision_analysis.go internal/model/image_clarification.go internal/repository/ai_image_schema_test.go
git diff --check
```

本任务没有进程内共享状态和 goroutine 并发逻辑，不要求竞态检测。数据库约束并发行为在后续仓储任务验证，不能把本任务普通结构测试写成并发仓储已经通过。

## 十二、第二个审查闸门：测试后、提交前

完成代码和全部验证后，只精确暂存白名单中的五个文件：

```text
migrations/20260926000000_create_ai_images.sql
internal/model/ai_image.go
internal/model/image_vision_analysis.go
internal/model/image_clarification.go
internal/repository/ai_image_schema_test.go
```

禁止使用：

```text
git add .
git add -A
```

提交前必须输出：

1. 五个文件的逐文件改动与原因。
2. 完整 Up/Down 内容。
3. 所有约束和索引清单。
4. 新增导包及每个包的用途。
5. 聚焦、模型/仓储、全量、静态和迁移验证的真实命令与结果。
6. Up/Down/Up 的实际结果。
7. 每一个失败、Skip 和环境限制；不得省略。
8. `git diff --check` 和 `git diff --cached --check` 结果。
9. `git status --short`，区分本任务文件与用户既有内容。
10. 暂存文件清单和差异统计。
11. 重点 Review：删除策略、状态组合、JSONB 大小限制、对象键墓碑策略和 Down 顺序。

第二审查闸门确认前不得提交。

## 十三、提交与完成定义

审查通过后提交信息：

```text
feat: add AI image persistence schema
```

完成条件：

- 四张表和三个 Go 模型文件完整落地。
- 迁移最终在测试数据库处于已应用状态。
- Up/Down/Up、约束、外键、索引和安全字段测试全部通过。
- Go 全量测试、`go vet`、`goose validate`、格式与差异检查全部通过。
- 只提交白名单内五个文件。
- 报告提交哈希。
- 阶段进度更新为 `1/16 = 6.25%`。
- 明确提醒：此时只有数据结构，尚未提供图片上传接口，也不能对外宣称图片输入功能可用。

