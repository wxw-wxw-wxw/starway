# AI 图片输入执行卡片 06：任务 5——图片上传、预览与删除 HTTP 接口

## 一、任务定位

本卡只把任务 4 已完成的图片业务服务接入 HTTP（超文本传输协议）层、受保护路由和生产启动装配。

对应完整方案：

```text
任务 5：图片上传、预览与删除 HTTP 接口
完成后阶段进度：5/16 = 31.25%
```

本任务建立三条公开接口：

```text
POST   /api/v1/ai-images
GET    /api/v1/ai-images/:image_id/preview
DELETE /api/v1/ai-images/:image_id
```

三条接口都必须经过现有严格数据库会话认证。上传接口解析单图 `multipart/form-data`（多部分表单），预览接口只返回浏览器短期签名地址，删除接口只调度延迟删除，不直接删除对象。

本任务不修改任务 4 的文件校验、上传幂等、预览授权或删除状态机；HTTP 层只负责：

```text
认证上下文
→ 请求形状和请求体上限
→ 调用既有 AIImageService
→ 稳定状态码和安全 JSON
```

开始前只需完整阅读：

```text
D:\computer\project\starway-backend\docs\AI图片输入_执行卡片06_任务5_图片上传预览与删除HTTP接口.md
D:\computer\project\starway-backend\internal\service\ai_image_service.go
D:\computer\project\starway-backend\internal\repository\ai_image_repository.go
D:\computer\project\starway-backend\internal\model\ai_image.go
D:\computer\project\starway-backend\internal\handler\context.go
D:\computer\project\starway-backend\internal\handler\submission.go
D:\computer\project\starway-backend\internal\router\router.go
D:\computer\project\starway-backend\cmd\server\main.go
```

如任务实际运行在 worktree（独立工作树）中，以该工作树内同名文件为准。

为控制上下文和 Token（模型计费文本单位）消耗，不得重新扫描整个仓库，不得重新总结任务 0～4，不得启动子代理。只有卡片未覆盖的真实签名，才允许进行范围明确的只读检索。

## 二、开始条件

开始任务 5 前必须只读确认：

1. 任务 4 已经审查通过并形成独立提交，当前 `HEAD` 包含任务 4 提交。
2. 当前工作树没有任务 4 遗留的已暂存或未暂存代码。
3. `AIImageService` 已公开 `Upload`、`Preview`、`Delete`，并包含任务 4 最终错误哨兵。
4. `AIImageRepository` 已公开 `Create`、`GetByUploadRequestID`、`GetByIDForAccess` 和 `ScheduleDeletion`。
5. `AIImageConfig` 已由 `ValidatedAIImage()` 返回图片大小、尺寸、生命周期和预览时长配置。
6. 对象存储生产实例已经由 `HealthTrackedObjectStorage`（带健康状态追踪的对象存储包装器）统一包装。
7. 生产路由使用 `NewWithSessionAuth`，受保护路由使用数据库会话认证。
8. 当前工作树没有与本卡白名单重叠的用户修改。
9. 本任务没有迁移，不执行 `goose up`、`goose down` 或任何数据库结构写入。
10. 本任务的聚焦测试使用假业务服务，不要求启动 Redis、MinIO 或 Python Runtime。

如任务 4 尚未提交，立即停止；不得把任务 4 与任务 5 混入同一提交。

第一审查闸门只允许做只读检查，不得为了“确认环境”启动或终止用户进程，不得复制 `.env`，不得输出任何连接串或密钥。

## 三、任务目标

本任务必须完整实现：

1. 新增单图上传接口 `POST /api/v1/ai-images`。
2. 上传只接受严格的 `multipart/form-data`，且必须恰好包含一个 `request_id` 文本字段和一个 `file` 文件字段。
3. 上传请求体必须在读取前安装硬上限，不能先完整解析再判断大小。
4. 多部分表单产生的临时文件必须在每条已解析路径结束时清理。
5. 上传首次成功返回 `201 Created` 与 `replayed=false`。
6. 相同用户、相同请求编号、相同文件重放返回 `200 OK` 与 `replayed=true`。
7. 相同请求编号但文件不同返回 `409 image_upload_request_conflict`。
8. 新增授权预览接口 `GET /api/v1/ai-images/:image_id/preview`。
9. 预览只返回浏览器短期签名地址和有效秒数，不重定向、不续期。
10. 新增删除接口 `DELETE /api/v1/ai-images/:image_id`。
11. 首次进入延迟删除返回 `202 Accepted`；幂等重放返回 `200 OK`。
12. 已被消息引用的图片返回 `409 image_in_use`，不破坏历史引用。
13. 不存在与越权访问统一返回 `404 ai_image_not_found`。
14. 图片已过期、对象不存在或进入删除流程时，预览返回 `409 ai_image_unavailable`。
15. 对象存储、图片仓储和上传输入依赖故障使用稳定 `503`，不回显内部错误。
16. 所有响应都通过显式 DTO（数据传输对象）构造，不直接序列化 `model.AIImage`。
17. 响应和日志不得包含对象键、SHA-256、内部读取地址、清理租约、原图字节或 Base64。
18. 在生产 `main.go` 中创建图片仓储、服务和处理器，并注册到严格会话认证路由。
19. 生产图片服务必须复用现有 `HealthTrackedObjectStorage`，不得创建第二个 S3/MinIO 客户端。
20. 对象存储启动时不可用仍保持既有降级启动语义；不得因为新增图片服务恢复成启动强依赖。

## 四、明确不做

本任务禁止实现或修改：

- 主线消息的 `image_ids` 字段、图片绑定、请求指纹或运行创建。
- 一次提问最多三张图和三张图总字节数限制；这些属于任务 6。
- Go 到 Python 的图片描述符、内部读取签名或视觉 Runtime 调用。
- Python 下载、Base64、多模态模型、视觉分析、澄清和重传。
- 图片到期扫描、清理租约、后台定时器或孤儿对象扫描。
- 任何已经执行过的迁移。
- 任务 4 的 `imageinput`、图片服务、图片仓储或对象存储接口。
- 新增、修改或复用 AI 模型调用限流额度作为图片上传限流。
- 为上传接口扩展新的 Redis 限流配置；如后续需要独立上传配额，单独设计，不能消耗“提问/模型调用”额度。
- 浏览器预览重定向、公开桶、长期签名地址或内部读取地址复用。
- 把签名 URL 写入日志、数据库或普通错误响应。
- 修改 Python 子模块。

## 五、文件白名单

允许新增：

```text
starway-backend/internal/handler/ai_image.go
starway-backend/internal/handler/ai_image_test.go
starway-backend/cmd/server/main_test.go
```

允许进行最小修改：

```text
starway-backend/internal/router/router.go
starway-backend/internal/router/router_test.go
starway-backend/cmd/server/main.go
```

其中：

- `main_test.go` 只测试 AI 图片配置到业务/处理器选项的纯映射，不启动服务器，不连接真实依赖。
- `router.go` 只增加 AI 图片处理器接口、生产构造器依赖和三条受保护路由。
- 历史路由构造器继续可用；它们向内部 `newRouter` 显式传 `nil`，不得被迫依赖图片处理器。
- `NewWithSessionAuth` 是生产构造器，必须把 AI 图片处理器视为必需依赖；传 `nil` 应返回构造错误，防止生产环境静默少注册接口。
- `main.go` 只增加配置校验、依赖构造、显式选项映射和路由注入，不启动图片清理后台任务。

不得修改：

```text
starway-backend/migrations/**
starway-backend/internal/model/**
starway-backend/internal/config/**
starway-backend/internal/imageinput/**
starway-backend/internal/repository/**
starway-backend/internal/service/**
starway-backend/internal/storage/**
starway-backend/internal/middleware/**
starway-backend/internal/ratelimit/**
starway-backend/go.mod
starway-backend/go.sum
starway-agent/**
```

本任务不需要新依赖。`go.mod` 或 `go.sum` 出现任何变化都视为范围越界，必须先停止说明。

如确实需要白名单外文件，必须停在第一审查闸门说明原因，不得自行扩展。

## 六、第一审查闸门：先冻结真实接口，不改文件

执行者开始后先只读核对，并提交第一审查闸门报告。至少包含：

1. 当前工作树路径、分支、`HEAD`、任务 4 提交号和 `git status --short`。
2. 任务 4 最终 `AIImageService` 构造器、三个公开方法、输入输出结构和全部错误哨兵。
3. `AIImageRepository` 构造器和本任务实际需要的四个方法签名。
4. `AIImageConfig` 的最终字段，明确本任务只映射哪七项、哪些字段留给任务 6 或清理任务。
5. `HealthTrackedObjectStorage` 的真实类型以及 `main.go` 当前唯一对象存储实例。
6. 现有 `authenticatedUserID`、`errorResponse` 和 multipart 处理风格。
7. 第七节处理器接口、构造器和设置结构的最终草案。
8. 第八节多部分表单的字段、请求体上限、内存阈值和临时文件清理方案。
9. 第九节三个成功响应 DTO 的最终字段和状态码。
10. 第十节完整错误映射表，不能只写“参考现有错误”。
11. 路由构造器的最小修改方案，说明如何保持历史构造器兼容并让生产构造器失败关闭。
12. `main.go` 中配置、仓储、服务、处理器和路由的准确接入位置。
13. 完整测试矩阵，包括请求体上限、临时文件清理、响应字段泄露检查和严格认证。
14. 预计新增的每个导包及用途。

第一审查闸门确认前：

- 不创建或修改白名单文件。
- 不执行数据库写入。
- 不启动 MinIO、Redis、Python 或 Go 服务。
- 不暂存、不提交。

## 七、处理器接口与构造器冻结

### 7.1 最小业务接口

`internal/handler/ai_image.go` 内定义处理器所需的最小接口，不依赖具体服务结构：

```go
type AIImageService interface {
    Upload(
        context.Context,
        service.UploadAIImageInput,
    ) (*service.UploadAIImageResult, error)

    Preview(
        context.Context,
        string,
        string,
    ) (*service.AIImagePreviewResult, error)

    Delete(
        context.Context,
        string,
        string,
    ) (*repository.ScheduleAIImageDeletionResult, error)
}
```

不得把整个仓储或对象存储直接注入处理器；HTTP 层只调用任务 4 的业务服务。

### 7.2 设置与构造器

建议结构：

```go
type AIImageHandlerSettings struct {
    MaxFileBytes int64
}

func NewAIImageHandler(
    imageService AIImageService,
    settings AIImageHandlerSettings,
    logger *zap.Logger,
) (*AIImageHandler, error)
```

构造器必须失败关闭：

- `imageService == nil`：返回构造错误。
- `logger == nil`：返回构造错误。
- `MaxFileBytes <= 0`：返回构造错误。
- `MaxFileBytes + multipartOverheadBytes` 发生整数溢出：返回构造错误。

不得在请求处理中临时读取环境变量。

### 7.3 公开方法

处理器只公开：

```go
func (h *AIImageHandler) Upload(c *gin.Context)
func (h *AIImageHandler) Preview(c *gin.Context)
func (h *AIImageHandler) Delete(c *gin.Context)
```

三个方法都先通过 `authenticatedUserID` 读取严格认证中间件写入的用户编号。上下文缺失统一返回：

```text
500 missing_context
```

## 八、上传 multipart 契约冻结

### 8.1 请求格式

唯一合法形状：

```http
POST /api/v1/ai-images
Authorization: Bearer <access-token>
Content-Type: multipart/form-data; boundary=...

request_id=<规范 UUID>
file=<恰好一个文件>
```

字段规则：

- `request_id` 必须恰好出现一次。
- `file` 必须恰好出现一次，并且必须作为文件部分出现。
- 除 `request_id` 与 `file` 外不允许任何文本或文件字段。
- 重复 `request_id`、重复 `file`、空表单、缺文件、缺请求编号、未知字段都返回 `400 invalid_request`。
- `request_id` 必须是标准 `8-4-4-4-12` UUID 文本；允许十六进制字母大小写，传给业务层前规范化为小写 UUID。
- 非规范 UUID 返回 `400 invalid_ai_image_request_id`，且业务服务零调用。
- 文件名、文件 MIME、声明长度只来自 `multipart.FileHeader`，处理器不得相信它们已经合法；任务 4 服务负责最终校验。

### 8.2 请求体与内存上限

冻结常量：

```go
const aiImageMultipartOverheadBytes int64 = 1 << 20 // 1 MiB
const aiImageMultipartMemoryBytes int64 = 1 << 20   // 1 MiB
```

处理器构造时计算：

```text
maxRequestBodyBytes = MaxFileBytes + 1 MiB
```

含义：

- `MaxFileBytes` 是单文件硬上限，由 `ValidatedAIImage()` 提供。
- 额外 1 MiB 只容纳边界、头部和 `request_id` 等多部分表单开销，不扩大图片文件上限。
- 请求体先套 `http.MaxBytesReader`，再调用 `ParseMultipartForm(1 MiB)`。
- 大于 1 MiB 的文件部分允许由标准库暂存到系统临时目录，不能为了省事把 10 MiB 文件全部留在 multipart 内存区。
- 任务 4 仍会按实际文件字节再次执行单图大小校验；HTTP 请求体上限和业务文件上限是两层防线。

以下错误统一返回 `413 ai_image_request_too_large`：

- `http.MaxBytesReader` 返回 `*http.MaxBytesError`。
- multipart 解析返回 `multipart.ErrMessageTooLarge`。
- 服务错误链满足 `imageinput.ErrImageTooLarge`。

其他边界、缺失 boundary（边界标识）或损坏 multipart 返回 `400 invalid_request`。

### 8.3 临时文件生命周期

`ParseMultipartForm` 成功后必须立刻安装：

```go
defer c.Request.MultipartForm.RemoveAll()
```

所有后续路径都必须经过该清理，包括：

- 未知字段。
- 无效请求编号。
- 业务校验失败。
- 上传冲突。
- 对象存储或数据库故障。
- 首次成功和幂等重放。

处理器把 `FileHeader.Open` 作为延迟打开函数交给业务服务；业务服务在本次同步调用返回前完成打开、读取和关闭，因此 `RemoveAll` 不会提前删除仍在使用的临时文件。

不得在日志里记录 multipart 字段值、原文件名、文件头、图片内容或临时文件路径。

## 九、成功响应冻结

### 9.1 公共图片 DTO

禁止直接序列化 `model.AIImage`。使用显式安全结构：

```go
type aiImageResponse struct {
    ID                string     `json:"id"`
    UploadRequestID   string     `json:"upload_request_id"`
    OriginalFilename  string     `json:"original_filename"`
    MIMEType          string     `json:"mime_type"`
    SizeBytes         int64      `json:"size_bytes"`
    Width             int        `json:"width"`
    Height            int        `json:"height"`
    Status            string     `json:"status"`
    ExpiresAt         time.Time  `json:"expires_at"`
    DeleteAfter       *time.Time `json:"delete_after,omitempty"`
    DeletedAt         *time.Time `json:"deleted_at,omitempty"`
    Version           int        `json:"version"`
    CreatedAt         time.Time  `json:"created_at"`
    UpdatedAt         time.Time  `json:"updated_at"`
}
```

明确禁止加入：

```text
user_id
object_key
sha256
last_effective_bound_at
delete_reason
cleanup_attempt_count
cleanup_lease_until
next_cleanup_at
任何内部读取或签名信息
```

### 9.2 上传响应

```go
type aiImageUploadResponse struct {
    Image    aiImageResponse `json:"image"`
    Replayed bool            `json:"replayed"`
}
```

状态码：

```text
首次成功：201 Created，replayed=false
幂等重放：200 OK，replayed=true
```

`replayed` 不得使用 `omitempty`。

任务 4 的 `CleanupDeferred` 只用于运维告警，不返回给客户端。若为真，处理器只记录固定事件、用户编号和图片编号；不得记录候选对象键或底层删除错误。

### 9.3 预览响应

```go
type aiImagePreviewResponse struct {
    URL              string `json:"url"`
    ExpiresInSeconds int64  `json:"expires_in_seconds"`
}
```

成功返回 `200 OK`。同时设置：

```http
Cache-Control: no-store
Pragma: no-cache
```

不执行 HTTP 重定向，不把地址写入日志。`ExpiresInSeconds` 必须来自业务结果时长，不能用本机时间重新推算数据库图片到期时间。

### 9.4 删除响应

```go
type aiImageDeleteResponse struct {
    Image    aiImageResponse `json:"image"`
    Replayed bool            `json:"replayed"`
}
```

状态码：

```text
首次调度为 delete_pending：202 Accepted，replayed=false
已经处于 delete_pending / deleting / deleted：200 OK，replayed=true
```

删除响应不代表对象已经物理删除；`status` 与 `delete_after` 明确表达当前生命周期事实。

## 十、错误映射冻结

### 10.1 请求解析错误

| 场景 | HTTP | code | message |
| --- | ---: | --- | --- |
| 非 multipart、缺 boundary、损坏表单、缺字段、重复字段、未知字段 | 400 | `invalid_request` | `图片上传请求格式无效` |
| `request_id` 不是规范 UUID | 400 | `invalid_ai_image_request_id` | `图片上传请求编号格式无效` |
| `image_id` 不是规范 UUID | 400 | `invalid_ai_image_id` | `图片编号格式无效` |
| 请求体或图片超过上限 | 413 | `ai_image_request_too_large` | `图片上传请求超过大小限制` |

### 10.2 业务错误

错误匹配必须用 `errors.Is`，按最具体错误优先：

| 错误 | HTTP | code | message |
| --- | ---: | --- | --- |
| `service.ErrInvalidAIImage` | 400 | `invalid_ai_image` | `图片文件无效` |
| `repository.ErrAIImageUploadRequestConflict` | 409 | `image_upload_request_conflict` | `同一上传请求编号已用于其他图片` |
| `repository.ErrAIImageNotFound` | 404 | `ai_image_not_found` | `图片不存在` |
| `repository.ErrAIImageInUse` | 409 | `image_in_use` | `图片已被消息引用，不能删除` |
| `service.ErrAIImageObjectUnavailable` | 409 | `ai_image_unavailable` | `图片已过期或当前不可用` |
| `service.ErrAIImageInputUnavailable` | 503 | `ai_image_input_unavailable` | `图片上传暂时不可用，请稍后重试` |
| `repository.ErrAIImageCreateResultUncertain` | 503 | `image_upload_result_uncertain` | `图片上传结果暂时无法确认，请使用相同请求编号重试` |
| `service.ErrAIImageStorageUnavailable`、`service.ErrAIImageStorageInconsistent` | 503 | `object_storage_unavailable` | `图片存储服务暂时不可用，请稍后重试` |
| `service.ErrAIImageRepositoryUnavailable` | 503 | `ai_image_repository_unavailable` | `图片数据服务暂时不可用，请稍后重试` |
| `service.ErrAIImageRandomUnavailable`、`repository.ErrAIImageObjectKeyConflict`、仅有 `service.ErrAIImageCleanupFailed` | 503 | `ai_image_upload_unavailable` | `图片上传暂时不可用，请稍后重试` |
| 其他错误 | 500 | `internal_error` | `服务器内部错误` |

补充规则：

- `imageinput.ErrImageTooLarge` 必须在通用 `service.ErrInvalidAIImage` 之前匹配并返回 413。
- 预览与删除路径上的 `service.ErrInvalidAIImage` 或 `repository.ErrInvalidAIImageInput` 映射为 `400 invalid_ai_image_id`，不能映射成文件错误。
- 上传接口在调用服务前已经验证 `request_id`，所以服务返回的 `ErrInvalidAIImage` 只表示文件内容或文件元数据非法。
- 错误响应不得包含 `err.Error()` 的底层详情。
- 4xx 预期业务错误不记为 Error 日志。
- 5xx 只记录固定事件名、HTTP code、用户编号以及请求编号或图片编号；不得记录原文件名、对象键、摘要、签名 URL、请求体或底层敏感错误文本。
- 若业务接口返回 `(nil, nil)`，按 `500 internal_error` 失败关闭，不得产生空成功响应。

## 十一、路由接入冻结

### 11.1 路由接口

在 `internal/router/router.go` 增加：

```go
type AIImageHandler interface {
    Upload(c *gin.Context)
    Preview(c *gin.Context)
    Delete(c *gin.Context)
}
```

### 11.2 构造器兼容策略

- `newRouter` 增加一个显式 `AIImageHandler` 参数。
- 所有历史公开构造器继续保持原有签名，并在调用 `newRouter` 时传 `nil`。
- `NewWithSessionAuth` 增加显式 `AIImageHandler` 参数，并把它视为生产必需依赖。
- `NewWithSessionAuth` 收到 `nil` 图片处理器时返回明确构造错误，不静默生成缺少图片接口的生产路由。
- 不得把图片处理器塞进 `...SubmissionHandler`，不得使用 `...any`、反射或类型开关绕过类型系统。

### 11.3 注册位置

三条路由注册在 `protectedRoutes` 上：

```go
protectedRoutes.POST(
    "/ai-images",
    aiImageHandler.Upload,
)

protectedRoutes.GET(
    "/ai-images/:image_id/preview",
    aiImageHandler.Preview,
)

protectedRoutes.DELETE(
    "/ai-images/:image_id",
    aiImageHandler.Delete,
)
```

不得注册公开版本，不得绕过 `SessionAuth`，不得另外解析 JWT（JSON Web Token）。

## 十二、生产依赖注入冻结

### 12.1 配置校验

`main.go` 必须调用：

```go
aiImageConfig, err := cfg.ValidatedAIImage()
```

配置非法时记录固定启动错误并返回。日志可包含配置校验错误，但不得包含环境变量原始取值；配置层已经保证错误文本只包含变量名和固定原因。

### 12.2 选项映射

增加纯映射辅助函数，供 `main_test.go` 验证：

```go
func aiImageServiceOptionsFromConfig(
    input config.AIImageConfig,
) service.AIImageServiceOptions
```

本任务准确映射七项：

```text
MaxFileBytes
MaxWidth
MaxHeight
MaxPixels
UnboundTTL
DeleteDelay
PreviewTTL
```

以下配置本任务有意不传给图片服务：

```text
MaxImagesPerMessage  → 任务 6
BoundTTL             → 任务 6
InternalReadTTL      → 任务 7
CleanupInterval      → 任务 14
CleanupBatchSize     → 任务 14
CleanupLeaseTTL      → 任务 14
CleanupRetryBase     → 任务 14
CleanupRetryMax      → 任务 14
```

处理器设置只映射：

```go
handler.AIImageHandlerSettings{
    MaxFileBytes: aiImageConfig.MaxFileBytes,
}
```

### 12.3 构造顺序

在现有对象存储完成构造后：

```text
ValidatedAIImage
→ repository.NewAIImageRepository(dbPool)
→ service.NewAIImageService(
      aiImageRepository,
      objectStorage,
      aiImageServiceOptionsFromConfig(aiImageConfig),
  )
→ handler.NewAIImageHandler(
      aiImageService,
      handler settings,
      appLogger,
  )
→ router.NewWithSessionAuth(..., aiImageHandler, ...)
```

必须传入现有 `objectStorage` 健康追踪包装器。不得把底层 `s3ObjectStorage` 直接传给图片服务，也不得重新调用 `NewS3ObjectStorage`。

对象存储健康检查失败时，服务器仍按现有逻辑以 degraded（降级）状态启动；图片上传和预览请求届时由业务服务返回安全的 503。

## 十三、日志与安全不变量

1. `RequestLogger` 继续只记录方法、路径、状态与延迟，不增加请求体日志。
2. 不记录 multipart 内容、原始文件名、文件 MIME、文件长度、图片字节或 Base64。
3. 不记录 `ObjectKey`、`SHA256`、预览 URL、内部读取 URL 或存储端点。
4. 预览 URL 只存在于当前成功响应，不进入其他响应、数据库或日志。
5. 公开响应不包含 `UserID`，避免前端误把所有权字段当授权依据。
6. UUID 只是资源标识，不是权限；所有权始终由任务 4 的数据库查询验证。
7. 跨用户预览和删除与真实不存在必须使用相同 404 状态、code 和 message。
8. 图片存储不可用不能导致绕过所有权或返回对象元数据。
9. HTTP 层不得用 `time.Now()` 重新判断数据库图片是否过期。
10. 不得在处理器中直接调用对象存储或仓储。

## 十四、测试矩阵冻结

### 14.1 处理器构造与上下文

至少覆盖：

1. 合法依赖和设置构造成功。
2. nil 业务服务、nil logger、非正大小和加法溢出构造失败。
3. 三个方法缺少用户上下文都返回 `500 missing_context`，业务服务零调用。
4. 用户编号原样来自认证上下文，不从 multipart 或路由参数读取。

### 14.2 multipart 解析

至少覆盖：

1. 合法单图表单准确传递用户编号、规范请求编号、文件名、part MIME、声明大小和可读取内容。
2. 非 multipart、缺 boundary、空正文和损坏 multipart。
3. 缺 `request_id`、空编号、非规范 UUID、重复编号。
4. 缺 `file`、文件字段为空、重复文件。
5. 未知文本字段、未知文件字段、把 `file` 当文本、把 `request_id` 当文件。
6. 请求体恰好允许边界与超过 1 字节。
7. 文件超过 `MaxFileBytes` 但整个表单仍未超过 HTTP 余量时，由业务错误稳定映射为 413。
8. 用流式/有限 reader 构造超限正文，不能在测试中预分配巨大切片。
9. 解析后所有错误和成功路径都执行 `MultipartForm.RemoveAll()`。
10. 使用大于 1 MiB 的测试文件迫使标准库落临时文件，并验证处理器返回后临时目录没有本轮残留。

### 14.3 上传状态与响应

至少覆盖：

1. 首次上传 `201`、`replayed=false`。
2. 幂等重放 `200`、`replayed=true`。
3. `CleanupDeferred=true` 仍返回成功，但 JSON 不包含该字段、对象键或底层错误。
4. 上传冲突返回 409，响应不包含文件指纹。
5. 图片过大 413；其他图片校验错误 400。
6. 输入读取、随机源、对象存储、仓储和提交结果不确定错误逐项按第十节映射。
7. `(nil, nil)` 失败关闭为 500。
8. 响应中的 `upload_request_id` 来自业务结果中的数据库记录，不能直接回显 multipart 原值。
9. JSON 明确不含 `user_id`、`object_key`、`sha256`、`delete_reason`、`cleanup` 或图片内容。

### 14.4 预览

至少覆盖：

1. 合法预览返回 200、非空 URL、准确 `expires_in_seconds`。
2. 响应带 `Cache-Control: no-store` 与 `Pragma: no-cache`。
3. 处理器不重定向。
4. 非法图片编号 400，业务服务零调用。
5. 不存在和跨用户统一 404。
6. 到期、删除中或对象不存在统一 409 `ai_image_unavailable`。
7. 对象存储和仓储不可用分别返回稳定 503。
8. `(nil, nil)` 返回 500。
9. 错误日志和响应不包含签名 URL、对象键或底层敏感串。

### 14.5 删除

至少覆盖：

1. 首次调度返回 202 与 `replayed=false`。
2. 重复删除返回 200 与 `replayed=true`。
3. 已引用返回 409 `image_in_use`。
4. 不存在和跨用户统一 404。
5. 非法图片编号 400，业务服务零调用。
6. 仓储不可用 503，未知错误 500。
7. `(nil, nil)` 返回 500。
8. 响应不包含物理删除完成的虚假承诺，也不包含清理内部字段。

### 14.6 路由

至少覆盖：

1. `NewWithSessionAuth` 缺少 AI 图片处理器时构造失败。
2. 三条路径和 HTTP 方法准确注册。
3. 有效会话认证后调用正确处理器，并准确传递 `image_id` 路由参数。
4. 无令牌、旧式无 `sid` 令牌、撤销会话和禁用用户不能进入处理器。
5. 错误 HTTP 方法不能误命中其他图片方法。
6. 历史路由构造器继续编译、运行，未传图片处理器时不注册这三条路由。
7. 三条图片路由位于 `/api/v1` 且经过现有请求编号和请求日志中间件。

### 14.7 `main.go` 装配

至少覆盖：

1. 配置到 `AIImageServiceOptions` 的七项映射逐项准确。
2. 处理器的 `MaxFileBytes` 使用同一份已校验图片配置。
3. `go test ./cmd/server` 能证明构造签名与依赖注入完整编译。
4. 代码审查证明图片服务复用唯一 `objectStorage` 包装器，没有第二个 S3 客户端。
5. 代码审查证明本任务没有启动后台图片清理任务。

## 十五、新增导包说明要求

执行者在两个审查闸门都必须逐个说明新增导包用途。预期包括但不限于：

### `internal/handler/ai_image.go`

- `context`：定义最小业务接口。
- `encoding/hex` 或 `github.com/google/uuid`：校验并规范化 UUID；二选一，按最终实现说明。
- `errors`：识别请求体大小、图片、仓储与存储错误。
- `mime`：严格解析 multipart Content-Type 和 boundary。
- `mime/multipart`：识别多部分表单错误与文件头。
- `net/http`：请求体硬上限和 HTTP 状态码。
- `strings`：规范化编号或检查空白值。
- `time`：公开安全响应中的时间和预览有效秒数。
- `gin`：HTTP 上下文与 JSON 响应。
- `zap`：只记录不含图片敏感数据的固定运维事件。
- `imageinput`：识别图片过大细分错误。
- `model`：把数据库图片模型显式投影为安全 DTO。
- `repository`：识别图片仓储哨兵与删除结果。
- `service`：调用任务 4 图片业务输入输出和错误。

### 测试文件

- `bytes`：构造小型 multipart 正文。
- `context`：实现业务服务假对象。
- `encoding/json`：解析并断言安全响应。
- `io`：读取传入服务的文件内容并构造流式超限 reader。
- `mime/multipart`：生成真实多部分请求。
- `net/http`、`net/http/httptest`：执行处理器和路由请求。
- `os`、`path/filepath`：验证 multipart 临时文件已清理。
- `strings`：构造边界输入与敏感串泄露断言。
- `sync`：只在并发安全假对象确实需要时使用。
- `testing`、`time`：测试框架和固定时间夹具。

### `cmd/server/main.go` 与测试

- 原则上不应新增第三方包；复用现有 `config`、`handler`、`repository`、`service`。
- `main_test.go` 使用 `testing` 与 `time` 验证纯映射；如增加其他包必须说明原因。

如果最终没有使用某个包，不得为“与卡片一致”而保留无用导包；卡片未列出的包必须说明必要性。

## 十六、推荐实现顺序

第一审查闸门通过后按以下顺序实施：

1. 在测试中冻结处理器构造、multipart 形状和安全响应 DTO。
2. 实现处理器构造和严格 multipart 解析。
3. 实现上传成功、重放、冲突和完整错误映射。
4. 实现预览响应、安全缓存头和错误映射。
5. 实现删除首次/重放状态码和错误映射。
6. 完成临时文件清理与响应字段泄露测试。
7. 增加路由接口、生产构造器依赖和三条受保护路由。
8. 在 `main.go` 增加图片配置、仓储、服务、处理器和路由装配。
9. 增加配置到业务选项的纯映射测试。
10. 完成聚焦、全仓、静态和竞态测试。
11. 只暂存白名单文件，进入第二审查闸门。

每一类代码修改完成后，报告都要说明“为什么这样改”，不能只写“完成实现”。

## 十七、测试与验证命令

先运行处理器聚焦测试：

```powershell
go test ./internal/handler -run '^TestAIImageHandler_' -v -count=1
```

再运行路由与生产装配聚焦测试：

```powershell
go test ./internal/router -run 'AIImage|SessionAuth' -v -count=1
go test ./cmd/server -run '^TestAIImage' -v -count=1
```

竞态检测：

```powershell
go test -race ./internal/handler ./internal/router -run 'AIImage' -count=1
```

静态与全仓：

```powershell
go vet ./internal/handler ./internal/router ./cmd/server
go test ./... -count=1
git diff --check
git diff --cached --check
```

全仓测试如需 PostgreSQL，只从主检出的 `.env.test` 向当前进程加载 `TEST_DATABASE_URL`，不得复制该文件到 worktree，不得回显连接串。

本任务核心测试不依赖 Redis、MinIO 或 Python。不得因为这些服务未启动而跳过处理器和路由用例。

如 Windows ThreadSanitizer（线程消毒器）出现“无法分配虚拟地址”而不是 `DATA RACE`，必须如实记录为工具环境失败；可在 WSL 复跑不依赖数据库和外部服务的处理器/路由竞态测试，不得伪装成通过。

## 十八、第二审查闸门：测试全绿后先审查，不提交

全部实现与测试完成后，只显式暂存白名单文件，不得使用 `git add .`：

```powershell
git add -- `
  starway-backend/internal/handler/ai_image.go `
  starway-backend/internal/handler/ai_image_test.go `
  starway-backend/internal/router/router.go `
  starway-backend/internal/router/router_test.go `
  starway-backend/cmd/server/main.go `
  starway-backend/cmd/server/main_test.go
```

第二审查闸门报告至少包含：

1. 每个修改文件和每一类改动的原因。
2. 每个新增导包及用途。
3. 处理器构造器、业务接口和设置的最终签名。
4. multipart 请求体上限、内存阈值和临时文件清理为何不会造成无界读取或残留。
5. 首次上传、上传重放和上传冲突的实际 HTTP 语义。
6. 预览为何只返回短期地址、为何设置 `no-store`、为何不续期。
7. 删除为何首次 202、重放 200，以及为什么不直接删除对象。
8. 完整错误映射表与敏感信息防泄露证据。
9. 响应 DTO 明确排除的所有内部字段。
10. 路由如何证明三条接口全部经过严格会话认证。
11. `main.go` 如何证明复用唯一健康追踪对象存储实例，且存储不可用仍可降级启动。
12. 所有实际测试命令、退出码、PASS/FAIL/SKIP 数量和竞态结果。
13. `git status --short`、暂存文件清单、`git diff --cached --stat` 和两个 diff check 结果。
14. 是否存在未验证项、环境限制、范围外发现或后续任务依赖。
15. 明确声明尚未实现消息图片绑定、Python 视觉、澄清流程与后台清理。
16. 进度：`5/16 = 31.25%`。
17. 提交号留空，等待审查。

审查确认前不得提交。

## 十九、禁止事项

- 不修改已执行迁移。
- 不修改任务 4 的图片校验、仓储、服务或对象存储代码。
- 不扩大到任务 6 的消息绑定和请求指纹。
- 不接 Python，不生成内部读取签名，不调用视觉模型。
- 不增加第二套对象存储客户端。
- 不让对象存储不可用重新成为服务启动强依赖。
- 不把图片上传计入现有 AI 回答限流桶。
- 不直接序列化 `model.AIImage`。
- 不返回或记录对象键、摘要、内部读取地址、清理租约或图片原始内容。
- 不在预览接口执行重定向或延长图片寿命。
- 不直接物理删除用户请求删除的对象。
- 不用本机时间判断数据库图片是否过期。
- 不忽略 `(nil, nil)` 等依赖协议异常。
- 不遗漏 `MultipartForm.RemoveAll()`。
- 不使用 `sleep` 证明请求清理或并发正确性。
- 不修改或提交 `.env`、`.env.test`、密钥、日志、缓存、临时上传文件、数据库文件、压缩包或测试对象。
- 不提交 Python 子模块中的无关改动。
- 不使用 `git add .`。

## 二十、提交与完成定义

第二审查闸门确认后，才允许提交。建议提交信息：

```text
feat: 接入 AI 图片上传预览与删除接口（图片任务5）
```

任务 5 只有在以下条件全部满足时才完成：

1. 单图 multipart 请求形状和请求体上限严格生效。
2. 临时文件在全部成功与失败路径中完成清理。
3. 上传首次、幂等重放和冲突状态码符合冻结契约。
4. 预览只返回短期浏览器地址，不泄露对象内部信息、不续期。
5. 删除只调度延迟删除，首次与重放语义明确。
6. 不存在与越权统一 404；过期或删除中统一不可用语义。
7. 全部 4xx/5xx 错误使用稳定 code 和安全 message。
8. 三条接口全部挂在严格会话认证后的受保护路由。
9. 生产装配复用唯一健康追踪对象存储实例。
10. 对象存储不可用时仍保持既有降级启动行为。
11. 聚焦测试、全仓测试、静态检查和 diff 检查全绿。
12. 竞态检测通过，或仅存在已明确记录且可复现的本机 ThreadSanitizer 环境故障。
13. 只提交六个白名单文件，且不包含敏感信息或临时文件。
14. 第二审查闸门已经获得确认。
15. 报告提交号，阶段进度更新为 `5/16 = 31.25%`。

任务 5 完成后才能制作并进入任务 6：主线消息图片绑定、请求指纹与重试仓储。
