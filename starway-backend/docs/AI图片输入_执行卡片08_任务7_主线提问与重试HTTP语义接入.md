# AI 图片输入执行卡片 08：任务 7——主线提问与重试 HTTP 语义接入

## 一、任务定位

本卡只把任务 6 已完成的图片绑定能力接入现有主线提问业务层和 HTTP（超文本传输协议）接口。

对应完整方案：

```text
任务 7：主线提问与重试 HTTP 语义接入
完成后阶段进度：7/16 = 43.75%
```

本任务形成的公开行为：

```text
POST /api/v1/conversations/:conversation_id/messages
→ 请求可携带有序 image_ids
→ 文字仍然必填
→ 服务层规范化图片编号并限制数量、重复项
→ 仓储在任务 6 的事务中校验所有权、状态、到期时间并绑定
→ 返回用户消息、助手占位、运行和安全的有序图片基础元数据

POST /api/v1/agent-runs/:request_id/retry
→ 请求仍然只接受新 request_id
→ 明确拒绝客户端出现 image_ids 字段
→ 服务使用已校验的绑定周期调用任务 6 重试仓储
→ 仓储自动复制父运行图片
→ 返回安全的有序图片基础元数据

GET /api/v1/agent-runs/:request_id
→ 同样返回该运行用户消息已绑定的安全图片基础元数据
```

开始前只需完整阅读：

```text
D:\computer\project\starway-backend\docs\AI图片输入_执行卡片08_任务7_主线提问与重试HTTP语义接入.md
D:\computer\project\starway-backend\internal\service\conversation_service.go
D:\computer\project\starway-backend\internal\service\conversation_service_test.go
D:\computer\project\starway-backend\internal\handler\conversation.go
D:\computer\project\starway-backend\internal\handler\conversation_test.go
D:\computer\project\starway-backend\cmd\server\main.go
D:\computer\project\starway-backend\cmd\server\main_test.go
D:\computer\project\starway-backend\internal\repository\agent_run_repository.go
D:\computer\project\starway-backend\internal\model\ai_image.go
```

如任务实际运行在 worktree（独立工作树）中，以该工作树内同名文件为准。

为控制上下文和 Token（模型计费文本单位）消耗，不得重新扫描整个仓库，不得重新总结任务 0～6，不得启动子代理。只有卡片未覆盖的真实签名，才允许进行范围明确的只读检索。

## 二、开始条件

开始任务 7 前必须只读确认：

1. 任务 6 已经形成独立提交，不能仍然只是暂存区改动。
2. 当前 `HEAD` 是任务 6 提交，或明确包含任务 6 提交且没有其他混入提交。
3. `CreatePendingAgentRunInput` 已有 `ImageIDs`、`BoundTTL`。
4. `RetryMainAgentRunInput` 只有 `BoundTTL`，没有 `ImageIDs`。
5. `AgentRunTurn` 已有按 ordinal 排序的 `Images []model.AIImage`。
6. 任务 6 聚焦、并发、竞态、静态和全仓测试已经通过。
7. `AIImageConfig` 已有经过校验的 `MaxImagesPerMessage` 和 `BoundTTL`。
8. 当前生产 `main.go` 已经只调用一次 `ValidatedAIImage()`，本任务必须复用该结果。
9. 当前工作树没有与本卡六个白名单文件重叠的用户修改。
10. 本任务没有迁移，不执行 `goose up`、`goose down` 或数据库结构写入。
11. 本任务的聚焦测试使用假仓储、假服务和纯映射测试，不要求启动 Redis、MinIO、Python Runtime 或 Go 服务。

任务 6 如果尚未提交，立即停止；不得把任务 6 和任务 7 放入同一个提交。

第一审查闸门只允许只读检查，不得复制 `.env`，不得输出连接串或密钥，不得启动或终止用户进程。

## 三、任务目标

本任务必须完整实现：

1. 主线提问 JSON 增加可选 `image_ids` 数组。
2. 没有 `image_ids`、`image_ids: null` 和空数组都表示纯文字请求。
3. 有图请求只允许一到配置上限张图片，首版上限不得超过数据库支持的三张。
4. 图片编号必须是合法 UUID；服务层规范化成标准 UUID 文本。
5. 同一图片使用不同 UUID 文本形式后仍视为重复。
6. 图片顺序是请求语义，服务层不得排序或修改顺序。
7. 即使携带图片，文字问题仍然必须非空且满足现有长度限制。
8. 图片格式错误必须在用户查询、会话查询、准入扣额和仓储写入之前拒绝。
9. 服务层把规范化的图片编号和已校验 `BoundTTL` 传给任务 6 仓储。
10. 纯文字请求保持原有业务、准入、状态码和响应兼容。
11. 主动重试 HTTP 请求不能重新指定图片；请求中只要出现 `image_ids` 字段，即使值是 `null` 或空数组，也必须明确拒绝。
12. 主动重试服务把已校验 `BoundTTL` 传给任务 6 仓储，由仓储复制父图片。
13. 提问、运行查询和重试响应都能返回按 ordinal 排列的安全图片基础元数据。
14. 纯文字响应不出现 `images` 字段，保持旧响应形状。
15. 图片响应不得泄露用户编号、上传幂等编号、对象键、SHA-256、内部读取地址、预览地址、ETag、清理状态或数据库内部字段。
16. 图片输入相关业务错误映射成稳定 HTTP 状态和错误码。
17. 不新增路由，不改变现有严格会话认证、限流或请求编号语义。
18. 生产服务必须显式使用 `AIImageConfig.MaxImagesPerMessage` 和 `AIImageConfig.BoundTTL`，不得硬编码七天。
19. 构造器必须拒绝非法图片选项，生产配置异常时失败关闭。
20. 旁路、复习、普通消息历史接口在本任务中不获得图片输入能力。

## 四、明确不做

本任务禁止实现或修改：

- Go 到 Python 的图片描述符、内部读取签名或视觉事件协议。
- Python 下载、Base64、多模态模型或结构化读图。
- `analyzing_images`、`vision_analysis` 或任何新 SSE（服务器发送事件）事件。
- 视觉分析表、澄清表、暂停运行、恢复运行或重传接口。
- 消息历史列表里的图片元数据；该能力属于后续任务 13。
- `availability` 的数据库时间判定；任务 13 再统一实现历史可用性。
- 图片清理、到期扫描、后台任务或孤儿对象扫描。
- 图片上传、预览和删除接口。
- 修改任务 6 的仓储、事务、指纹或并发实现。
- 修改任何迁移、模型、配置解析规则或环境变量。
- 给旁路或复习请求增加 `image_ids`。
- 修改路由路径或新增路由。
- 使用 Go 本机时间自行推算图片到期。
- 直接序列化 `model.AIImage`。
- 修改 Python 子模块。

## 五、文件白名单

只允许修改：

```text
starway-backend/internal/service/conversation_service.go
starway-backend/internal/service/conversation_service_test.go
starway-backend/internal/handler/conversation.go
starway-backend/internal/handler/conversation_test.go
starway-backend/cmd/server/main.go
starway-backend/cmd/server/main_test.go
```

明确不得修改：

```text
starway-backend/migrations/**
starway-backend/internal/model/**
starway-backend/internal/config/**
starway-backend/internal/repository/**
starway-backend/internal/router/**
starway-backend/internal/storage/**
starway-backend/internal/agentruntime/**
starway-backend/go.mod
starway-backend/go.sum
starway-agent/**
```

完整执行方案曾把 `internal/router/router_test.go` 列为建议文件，但本任务没有新增或修改路由：现有 Ask、GetRun、Retry 路径继续分发到同一处理器。因此不为了重复证明既有路由而修改路由测试。

完整执行方案没有列 `cmd/server/main.go`，但当前实现已经提供可配置的 `MaxImagesPerMessage` 和 `BoundTTL`。业务服务必须显式接收这两个已校验值，不能硬编码或忽略环境配置，所以本卡加入 `main.go/main_test.go`，只允许做纯配置映射和构造注入。

本任务不需要新增第三方依赖。`go.mod` 或 `go.sum` 出现变化即视为范围越界，必须停止说明。

## 六、第一审查闸门：先冻结接口，不改文件

执行者开始后先提交第一审查闸门报告，至少包含：

1. 当前工作树、分支、`HEAD`、任务 6 提交号和 `git status --short`。
2. 六个白名单文件是否存在用户修改。
3. 任务 6 三个结构的真实最终字段。
4. `AskConversationInput`、`RetryAgentRunInput`、`ConversationService` 和构造器的当前签名。
5. `AskConversation` 当前校验、用户、会话、准入和仓储调用顺序。
6. `RetryAgentRun` 当前归属预检、准入和仓储调用顺序。
7. 处理器 Ask、GetRun、Retry 的真实请求/响应结构。
8. `newAgentRunTurnResponse` 当前投影字段，证明它没有直接序列化仓储模型。
9. `AIImageConfig.MaxImagesPerMessage` 与 `BoundTTL` 的真实默认值和校验范围。
10. 生产 `main.go` 当前 `ValidatedAIImage()` 的调用位置和会话服务构造位置。
11. 第七节业务输入、选项和构造器的最终草案。
12. 第八节图片编号规范化的最终规则。
13. 第九节 HTTP 请求和安全响应 DTO 的最终草案。
14. 第十节完整错误映射表。
15. 为什么重试必须显式检测 `image_ids` 字段存在，而不能只在结构体中省略该字段。
16. 完整测试矩阵，包括调用顺序、限流零调用、安全字段和三条响应路径。
17. 每个预计新增导包及用途。
18. 为什么本任务不修改路由、仓储、模型、配置解析和 Python。

第一审查闸门确认前：

- 不修改任何白名单文件。
- 不执行数据库写入。
- 不下载依赖。
- 不暂存、不提交。

## 七、业务层结构与配置冻结

### 7.1 `AskConversationInput`

增加：

```go
ImageIDs []string
```

语义：

- nil、JSON null 和空数组最终都表示纯文字。
- 非空时顺序必须保留。
- 业务层返回一份新的规范化切片，不修改调用方切片。

### 7.2 `RetryAgentRunInput`

保持：

```go
type RetryAgentRunInput struct {
    RequestID string
}
```

禁止增加 `ImageIDs`。重试只能由仓储复制父运行图片。

### 7.3 会话图片选项

新增业务选项，建议命名：

```go
type ConversationImageOptions struct {
    MaxImagesPerMessage int
    BoundTTL time.Duration
}
```

`ConversationService` 保存规范化后的选项：

```go
imageOptions ConversationImageOptions
```

构造器改为显式接收：

```go
func NewConversationService(
    userReader ConversationUserReader,
    conversationRepository ConversationRepository,
    agentRunRepository ConversationAgentRunRepository,
    admission ratelimit.Admission,
    imageOptions ConversationImageOptions,
    contextCaches ...cache.ContextCache,
) (*ConversationService, error)
```

不使用新的可变参数或全局变量隐藏图片配置；所有生产和测试调用点都必须显式传入。

### 7.4 构造器校验

新增稳定错误：

```go
ErrInvalidConversationImageOptions
```

必须满足：

```text
MaxImagesPerMessage >= 1
MaxImagesPerMessage <= 3
BoundTTL > 0
```

错误优先级保持兼容：缺少 `admission` 时继续返回 `ErrConversationAdmissionRequired`；准入依赖有效后再校验图片选项。

不得在服务内部重新发明默认值。默认值已经由 `ValidatedAIImage()` 产生。

### 7.5 生产配置映射

在 `cmd/server/main.go` 新增纯映射：

```go
func conversationImageOptionsFromConfig(
    input config.AIImageConfig,
) service.ConversationImageOptions {
    return service.ConversationImageOptions{
        MaxImagesPerMessage: input.MaxImagesPerMessage,
        BoundTTL:            input.BoundTTL,
    }
}
```

然后在现有 `NewConversationService` 调用中显式传入。

要求：

- 复用已经调用过一次的 `aiImageConfig`。
- 不再次调用 `ValidatedAIImage()`。
- 不修改 `aiImageServiceOptionsFromConfig` 的七字段职责。
- 不把 `BoundTTL` 错传到上传服务的 `UnboundTTL`。
- 不在 `main.go` 硬编码 `7 * 24 * time.Hour`。

## 八、图片编号规范化冻结

在 `conversation_service.go` 增加不导出的辅助函数，建议：

```go
func normalizeConversationImageIDs(
    imageIDs []string,
    maxImages int,
) ([]string, error)
```

规则：

1. nil 或长度为零返回 nil。
2. 数量超过配置上限返回 `ErrInvalidConversationImageIDs`。
3. 配置上限已经由构造器保证不超过三。
4. 每一项必须是有效 UTF-8。
5. 每一项不得为空、带首尾空白或超过 64 字节。
6. 使用 `uuid.Parse` 解析并以 `parsed.String()` 输出规范 UUID。
7. 按规范 UUID 去重，因此大写、URN、无连字符等同一 UUID 形式不能绕过重复检查。
8. 返回顺序与输入语义顺序一致，绝不排序。
9. 不修改调用方切片。

新增稳定错误：

```go
ErrInvalidConversationImageIDs
```

服务层负责请求形状；仓储仍保留任务 6 的防御性校验和事务状态校验。

### 8.1 `AskConversation` 顺序

固定为：

```text
1. 校验 conversation_id
2. 规范化 request_id
3. 规范化并要求非空文字 content
4. 规范化 memory_search_mode
5. 规范化 image_ids
6. 查询并校验当前用户
7. 查询并校验普通主线会话
8. 对新 request_id 执行既有准入判定
9. 调用 CreatePending，传规范图片和配置 BoundTTL
10. 返回仓储 turn
```

这样格式非法、重复和超量图片不会消耗 AI 准入额度。

不得为了预先判断所有权或状态在服务层逐张查询图片；真实状态仍由任务 6 同一事务判定，避免检查与绑定之间的竞态。

### 8.2 仓储输入

调用必须包含：

```go
repository.CreatePendingAgentRunInput{
    ConversationID:   conversationID,
    UserID:           user.ID,
    RequestID:        requestID,
    UserContent:      content,
    MemorySearchMode: memorySearchMode,
    ImageIDs:         imageIDs,
    BoundTTL:         s.imageOptions.BoundTTL,
}
```

纯文字时也可以传配置 `BoundTTL`；任务 6 仓储会忽略零图片周期。不得根据是否带图复制两套调用代码。

### 8.3 `RetryAgentRun`

保持既有顺序，只在 `RetryMainAgentRunInput` 增加：

```go
BoundTTL: s.imageOptions.BoundTTL
```

服务输入中没有图片编号，也不查询父运行图片。父运行图片来源、状态校验、续期和幂等都由任务 6 仓储负责。

## 九、HTTP 请求与安全响应冻结

### 9.1 主线提问请求

扩展：

```go
type askConversationRequest struct {
    RequestID       string   `json:"request_id"`
    Content         string   `json:"content"`
    MemorySearchMode string  `json:"memory_search_mode"`
    ImageIDs        []string `json:"image_ids"`
}
```

处理器只负责 JSON 形状和字段转发；数量、UUID、重复与规范化由服务完成。

以下 JSON 都是纯文字：

```json
{"request_id":"r1","content":"问题"}
{"request_id":"r1","content":"问题","image_ids":null}
{"request_id":"r1","content":"问题","image_ids":[]}
```

`image_ids` 不是数组或数组成员不是字符串时，JSON 绑定失败并返回现有：

```text
400 invalid_request
```

### 9.2 重试字段存在检测

Gin 的普通 JSON 绑定默认会忽略未知字段，因此只从 `retryAgentRunRequest` 省略 `ImageIDs` 并不能证明“不接受客户端替换图片”。

请求结构增加只用于检测字段存在的原始字段：

```go
type retryAgentRunRequest struct {
    RequestID string          `json:"request_id"`
    ImageIDs  json.RawMessage `json:"image_ids"`
}
```

绑定后只要：

```go
len(request.ImageIDs) > 0
```

就返回：

```text
400 invalid_image_ids
主动重试不能重新指定图片
```

这必须拒绝：

```json
"image_ids": null
"image_ids": []
"image_ids": ["..."]
"image_ids": "..."
```

字段缺失时 `RawMessage == nil`，现有重试继续执行。原始值不得传给服务、仓储或日志。

### 9.3 安全图片响应

在 `conversation.go` 新增独立 DTO，不复用上传接口的 `aiImageResponse`：

```go
type agentRunImageResponse struct {
    ID               string `json:"id"`
    Ordinal          int    `json:"ordinal"`
    OriginalFilename string `json:"original_filename"`
    MIMEType         string `json:"mime_type"`
    SizeBytes        int64  `json:"size_bytes"`
    Width            int    `json:"width"`
    Height           int    `json:"height"`
}
```

扩展：

```go
type agentRunTurnResponse struct {
    UserMessage      conversationMessageResponse `json:"user_message"`
    AssistantMessage conversationMessageResponse `json:"assistant_message"`
    Run              agentRunResponse             `json:"run"`
    Images           []agentRunImageResponse      `json:"images,omitempty"`
}
```

映射规则：

- 遍历 `turn.Images`，ordinal 使用 `index + 1`。
- 保持仓储给出的顺序。
- 无图返回 nil，使 `omitempty` 保持旧 JSON 形状。
- 不读取本机时间，不计算 availability。
- 不生成预览地址。
- 不调用对象存储。

明确禁止图片响应出现：

```text
user_id
upload_request_id
object_key
sha256
status
last_effective_bound_at
expires_at
delete_after
delete_reason
cleanup_attempt_count
cleanup_lease_until
next_cleanup_at
deleted_at
version
created_at
updated_at
url
fetch_url
etag
```

注意：顶层 run 和 message 仍然有自己的 `status`、`version`、时间字段。泄露测试必须检查 `images[i]` 对象的键集合，不能对整个响应字符串粗暴禁止这些通用字段。

### 9.4 三条响应路径

以下三条必须统一调用 `newAgentRunTurnResponse`，从而返回同样的图片投影：

- Ask：`202 Accepted`。
- GetRun：`200 OK`。
- Retry：`202 Accepted`。

幂等重放继续沿用现有状态码，不在本任务新增 `replayed` 字段。

### 9.5 历史边界

`ListMessages` 当前只返回 `[]model.Message`，本任务不改变其结构，也不追加图片。任务 13 会增加历史图片元数据与 availability。

## 十、错误映射冻结

`writeConversationError` 增加：

| Go 错误 | HTTP | code | message |
|---|---:|---|---|
| `service.ErrInvalidConversationImageIDs` | 400 | `invalid_image_ids` | 图片编号列表格式无效 |
| `repository.ErrInvalidAIImageInput` | 400 | `invalid_image_ids` | 图片编号列表格式无效 |
| `repository.ErrAIImageNotFound` | 404 | `ai_image_not_found` | 图片不存在 |
| `repository.ErrAIImageExpired` | 409 | `ai_image_unavailable` | 图片已过期，请重新上传 |
| `repository.ErrAIImageNotBindable` | 409 | `ai_image_unavailable` | 图片当前不可用于提问，请重新上传 |
| `repository.ErrAIImageStateConflict` | 409 | `ai_image_unavailable` | 图片状态已经变化，请重新上传 |

重试请求中出现 `image_ids` 由处理器直接返回：

```text
400 invalid_image_ids
主动重试不能重新指定图片
```

保持不变：

- `ErrAgentRunRequestConflict` → `409 agent_request_conflict`。
- `ErrAgentRunRetryNotAllowed` → `409 agent_run_not_retryable`。
- `ErrAgentRunRetryConflict` → `409 agent_run_retry_conflict`。
- 未知数据库错误 → `500 internal_error` 并写内部日志。

日志不得新增 image ID 数组、对象键、文件名、摘要或签名地址。现有 `resource_id` 继续只记录会话编号或请求编号。

## 十一、测试矩阵

### 11.1 构造器和选项

至少覆盖：

1. 合法 `MaxImagesPerMessage=3`、正 `BoundTTL` 构造成功。
2. 最大图片数为 0、负数或大于 3 时失败。
3. `BoundTTL` 为 0 或负数时失败。
4. 缺少 admission 仍优先返回原 `ErrConversationAdmissionRequired`。
5. 所有既有构造器测试显式传合法选项，不隐藏默认值。

### 11.2 服务层主线提问

至少覆盖：

1. nil、空切片纯文字行为不变。
2. 一张、两张、三张图片成功。
3. 配置上限设置为二时，三张在服务层拒绝。
4. 非法 UUID 拒绝。
5. 空字符串、首尾空白和超长图片编号拒绝。
6. 同一 UUID 重复拒绝。
7. 同一 UUID 的不同文本形式重复仍拒绝。
8. 不同 UUID 文本形式规范化后传给仓储。
9. 图片顺序原样传给仓储，输入切片未被修改。
10. 有图片但正文为空或全空白，仍返回 `ErrInvalidConversationMessage`。
11. 图片格式非法时，用户读取、会话读取、准入和仓储全部零调用。
12. 新请求携图时准入只扣一次。
13. 相同 request ID 重放不重复扣准入，仍把图片语义交给仓储作最终幂等判断。
14. 仓储收到配置中的准确 `BoundTTL`。
15. 图片不存在、过期、不可绑定、状态冲突和请求指纹冲突原样向上传递。

### 11.3 服务层重试

至少覆盖：

1. 现有父运行归属和模式预检不变。
2. 仓储收到配置中的准确 `BoundTTL`。
3. 服务输入没有 `ImageIDs` 字段。
4. 相同重试 request ID 不重复扣准入。
5. 图片相关仓储错误原样向上传递。
6. 服务层不查询或重组父图片。

### 11.4 处理器请求

至少覆盖：

1. Ask 缺省 `image_ids`、null、空数组都转发为空。
2. Ask 合法一到三张按原顺序转发。
3. Ask 的 `image_ids` 不是数组返回 `400 invalid_request`，服务零调用。
4. Ask 数组成员不是字符串返回 `400 invalid_request`，服务零调用。
5. 服务返回 `ErrInvalidConversationImageIDs` 时映射 `400 invalid_image_ids`。
6. 图片存在但正文无效时映射原有 `invalid_conversation_message`。
7. Retry 请求缺少 `image_ids` 正常转发。
8. Retry 出现 null、空数组、非空数组、字符串四种 `image_ids` 均返回 `400 invalid_image_ids`，服务零调用。

### 11.5 错误映射

逐项覆盖第十节全部图片错误，并断言：

- HTTP 状态。
- code。
- message。
- 已知业务错误不写内部 error 日志。
- 未知错误仍写现有固定日志，但不包含图片编号数组或模型内部字段。

### 11.6 安全响应

对 Ask、GetRun、Retry 三条路径分别覆盖：

1. 两张图片按仓储顺序返回 ordinal 1、2。
2. 只出现第九节七个允许字段。
3. 使用键集合精确比较，禁止字段一个都没有。
4. 不直接序列化 `model.AIImage`。
5. 纯文字 turn 不出现 `images` 键。
6. 图片文件名包含 Unicode 或需要 JSON 转义的字符时仍返回合法 JSON，不进入日志。

### 11.7 生产映射

至少覆盖：

1. `conversationImageOptionsFromConfig` 只映射 `MaxImagesPerMessage` 和 `BoundTTL`。
2. 两项使用不同测试值，防止字段错位。
3. 零值输入原样映射，不在 mapper 中发明默认值。
4. 现有 `aiImageServiceOptionsFromConfig` 仍只映射原七项，不吸收 BoundTTL。
5. `main.go` 只调用一次 `ValidatedAIImage()` 并复用结果。

### 11.8 非目标接口回归

全仓测试必须证明：

- 旁路接口未修改。
- 复习接口未修改。
- 消息历史响应未修改。
- 路由数量和路径未修改。
- 上传、预览和删除图片接口未修改。

本任务不为这些接口新增无价值的重复测试文件；依靠现有测试和全仓回归即可。

## 十二、实现顺序

第一审查闸门确认后，严格按以下顺序：

1. 更新服务测试构造辅助函数，统一显式传合法图片选项。
2. 写构造器选项失败测试。
3. 新增 `ConversationImageOptions`、错误和构造器校验。
4. 写图片编号规范化和调用顺序失败测试。
5. 扩展 `AskConversationInput` 和 `AskConversation` 仓储输入。
6. 写重试 TTL 传递测试。
7. 扩展 `RetryAgentRun` 的仓储输入。
8. 写处理器请求形状与重试字段存在测试。
9. 扩展 Ask/Retry 请求 DTO。
10. 写三条路径安全响应和泄露测试。
11. 扩展 `agentRunTurnResponse` 显式安全投影。
12. 写图片错误映射测试。
13. 扩展 `writeConversationError`。
14. 写生产配置纯映射测试。
15. 增加 mapper 并注入 `NewConversationService`。
16. 运行聚焦、竞态、静态和全仓测试。
17. 只暂存六个白名单文件。
18. 输出第二审查闸门报告并停止，等待用户确认。

不得先修改生产代码再补测试；不得顺手实现任务 8 协议。

## 十三、验证命令

### 13.1 服务聚焦测试

```powershell
go test ./internal/service -run '^(TestConversationService_.*Image|TestNewConversationService_.*Image)' -v -count=1
```

执行者可以按最终命名微调正则，但必须用 `-list` 或 `=== RUN` 证明新测试确实命中，不能以零测试的成功退出冒充通过。

### 13.2 处理器聚焦测试

```powershell
go test ./internal/handler -run '^TestConversationHandler_.*Image' -v -count=1
```

### 13.3 生产映射测试

```powershell
go test ./cmd/server -run '^TestConversationImageOptionsFromConfig_' -v -count=1
```

### 13.4 重复与竞态

```powershell
go test ./internal/service ./internal/handler ./cmd/server -run '(ConversationService_.*Image|ConversationHandler_.*Image|ConversationImageOptionsFromConfig)' -count=3

go test -race ./internal/service ./internal/handler ./cmd/server -run '(ConversationService_.*Image|ConversationHandler_.*Image|ConversationImageOptionsFromConfig)' -count=1
```

如 Windows ThreadSanitizer 出现地址空间分配失败而不是代码竞态，必须如实报告，并在已有可用 Linux/WSL 环境中运行等价的无数据库聚焦命令；不得把环境失败写成通过。

### 13.5 静态与全仓

```powershell
go vet ./internal/service ./internal/handler ./cmd/server
go test ./... -count=1
git diff --check
git diff --cached --check
```

### 13.6 变更边界

```powershell
git status --short
git diff --name-only
git diff --cached --name-only
```

必须证明：

- 只有六个白名单文件变化。
- 路由文件没有变化。
- 仓储、模型、迁移和配置解析没有变化。
- `go.mod`、`go.sum` 没有变化。
- Python 子模块没有变化。
- 没有环境文件、密钥、日志、缓存、数据库文件或压缩包进入暂存区。

## 十四、导包说明要求

第二审查闸门必须逐个解释所有新增导包。

预期：

- `conversation_service.go` 新增 `time`：保存经过校验的图片绑定周期。
- `conversation_service.go` 新增 `github.com/google/uuid`：解析图片编号并输出规范 UUID 文本；该模块已经是现有依赖。
- `conversation.go` 新增 `encoding/json`：用 `json.RawMessage` 区分重试请求的 `image_ids` 字段缺失与显式 null/空数组。
- 测试文件如新增 `reflect`，用于证明输入切片不被修改或服务输入没有 `ImageIDs`。
- `main.go` 预计无需新增导包。
- 禁止引入第三方断言库。

如果实际新增导包不同，必须在第二闸门逐项说明原因。

## 十五、第二审查闸门报告

实现与测试完成后，先暂存白名单文件但不得提交。报告至少包含：

1. 六个文件的具体改动与原因。
2. `ConversationImageOptions`、构造器签名和校验规则。
3. 图片编号规范化、去重和顺序保留实现位置。
4. Ask 最终校验与调用顺序。
5. Retry 如何传入 BoundTTL 且没有客户端图片输入。
6. 为什么重试 HTTP 可以区分字段缺失、null 和空数组。
7. 三条响应路径的图片安全 DTO。
8. 图片对象允许字段和禁止字段泄露测试结果。
9. 纯文字响应为什么保持旧 JSON 形状。
10. 完整错误映射结果。
11. 生产配置如何只验证一次并注入会话服务。
12. 所有新增导包及用途。
13. 三组聚焦测试的真实命令、命中数量、PASS/FAIL/SKIP。
14. `-count=3`、`-race`、`go vet` 和全仓测试结果。
15. 两个 diff check 结果。
16. 暂存文件清单和 diff 统计。
17. 是否存在未验证项、环境失败或测试跳过。
18. 明确说明 Python 视觉协议、消息历史图片和 availability 尚未实现。
19. 阶段进度 `7/16 = 43.75%`。

报告不得只写“全部通过”，必须列出真实命令和响应摘要。

## 十六、提交规则

用户确认第二审查闸门后才允许提交。

只允许显式暂存：

```powershell
git add -- `
  starway-backend/internal/service/conversation_service.go `
  starway-backend/internal/service/conversation_service_test.go `
  starway-backend/internal/handler/conversation.go `
  starway-backend/internal/handler/conversation_test.go `
  starway-backend/cmd/server/main.go `
  starway-backend/cmd/server/main_test.go
```

禁止：

```text
git add .
git add -A
git commit -a
```

建议提交信息：

```text
feat: 接入主线提问图片与安全响应（图片任务7）
```

提交后报告：

- 提交号。
- `git status --short`。
- 提交文件清单。
- 最终进度 `7/16 = 43.75%`。
- 下一任务是任务 8：Go 与 Python 图片描述符及视觉事件协议。

## 十七、停止条件

出现以下任一情况必须停止，不得自行扩大范围：

1. 任务 6 尚未提交。
2. 六个白名单文件存在无法安全合并的用户修改。
3. 必须修改仓储、迁移、模型、配置解析、路由或 Python 才能完成。
4. 必须新增第三方依赖。
5. 生产图片配置无法在不二次解析环境变量的情况下传给会话服务。
6. 任务 6 最终结构与本卡开始条件不符。
7. 无法在不直接序列化 `model.AIImage` 的情况下构造安全响应。
8. 聚焦、竞态、静态或全仓测试失败。
9. 暂存区出现白名单外文件。

失败时停在任务 7 分析和修复，不得跳过、弱化测试、删除断言或提前进入任务 8。

## 十八、完成定义

只有同时满足以下条件，任务 7 才算完成：

- 主线提问接受零到配置上限张有序图片。
- 有图片时文字仍然必填。
- 图片编号在服务层规范化、去重并保留顺序。
- 非法图片输入不会查询用户、会话、扣准入额度或访问仓储。
- Ask 把配置图片上限和绑定周期正确传到任务 6 仓储。
- Retry 请求显式拒绝任何 `image_ids` 字段。
- Retry 服务把绑定周期传给任务 6 仓储并由仓储复制父图片。
- Ask、GetRun、Retry 返回相同的安全有序图片基础元数据。
- 纯文字响应不增加 `images` 字段。
- 图片响应没有任何内部对象、摘要、签名或清理字段。
- 图片错误映射稳定且不会泄露所有权或内部错误。
- 生产复用一次 `ValidatedAIImage()` 结果，不硬编码七天。
- 路由、仓储、模型、迁移、旁路、复习和 Python 没有变化。
- 聚焦、重复、竞态、静态和全仓测试满足要求。
- 只提交六个白名单文件。
- 第二审查闸门已经由用户确认。

任务 7 完成后，才允许进入任务 8，冻结并实现 Go 与 Python 的图片描述符和视觉事件协议。
