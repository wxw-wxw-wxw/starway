# Starway 作业提交、附件与评分模块

本文档描述当前 Go 后端已经实现的作业提交、附件、评分和成绩发布行为。文档以代码现状为准，接口前缀均为 `/api/v1`，除注册、登录和健康检查外都需要：

```http
Authorization: Bearer <access_token>
```

## 一、数据结构与不可变规则

模块使用三层结构，既保证“每个学生对每份作业只有一个逻辑提交”，又完整保留每次重交内容。

| 层级 | 表 | 作用 | 关键约束 |
| --- | --- | --- | --- |
| 逻辑提交 | `assignment_submissions` | 代表某学生对某作业的唯一提交入口 | `(assignment_id, student_id)` 唯一；保存最新提交序号和乐观锁版本 |
| 提交次数 | `assignment_submission_attempts` | 保存首次提交和每次重新提交 | `(submission_id, attempt_number)` 唯一；正文和提交时间创建后不覆盖 |
| 附件元数据 | `submission_attachments` | 保存文件名、对象键、类型、大小和 SHA-256 摘要 | 对象键唯一；文件字节不进入 PostgreSQL |
| 请求幂等 | `assignment_submission_requests` | 记录客户端请求编号与请求指纹，并指向首次落库的提交次数 | `request_id` 是 UUID 主键；`request_fingerprint` 固定 32 字节且**故意不设唯一约束**（同内容配新编号是合法重交）；`attempt_id` 唯一并外键指向提交次数；历史提交不回填，幂等记录允许缺失 |

“每个学生只有一条提交记录”不是只保留最后一次内容。逻辑提交只有一条，但每次操作都会新增一条提交次数；旧次数的正文、附件和提交时间不会被覆盖。评分字段属于教师操作，可以在当前最新次数上更新。

### 首次提交、重新提交与并发

- 首次提交必须发送 `expected_submission_version=0`。
- 首次成功后逻辑提交的 `version` 为 `1`，第一次数为 `attempt_number=1`。
- 重新提交必须发送客户端最后读取到的逻辑提交 `version`。
- 每次成功重新提交都会把 `latest_attempt_number` 和 `version` 各加一，并新增提交次数。
- 仓储层通过唯一约束、事务和行锁串行化竞争请求。同一学生并发首次提交时只有一个请求成功；使用同一个旧版本并发重交时也只有一个请求成功，另一个返回 `submission_version_conflict`。
- 客户端遇到冲突后应重新读取学生提交历史，使用最新 `version` 再决定是否重试，不能盲目自动覆盖。

提交要求：活跃学生、已发布作业、未归档课程、有效选课，并且当前时间不晚于截止时间。当前实现不支持迟交；发布状态内允许重新提交。

### 请求编号幂等（G8）

提交必须带 `request_id`，且必须是 UUID；缺失、重复或格式非法返回 `400 invalid_submission_request_id`（表单里同一字段出现多次也按非法处理）。

服务端在**上传任何附件之前**先按「作业 + 学生 + 请求编号」查询幂等记录，并比较请求指纹。指纹按固定顺序覆盖：域名分隔串、作业编号、正文（含「有正文/无正文」标记）、期望逻辑提交版本、附件数量，以及按列表顺序的每个附件的序号、文件名、媒体类型、字节数和 SHA-256 摘要。指纹**刻意不包含**请求编号、时间与对象键，因此换一个新编号提交相同内容是一次合法的新提交，而附件字节不同、顺序不同、类型不同都会得到不同指纹。

- 首次提交：`201` + `replayed:false`，同时写入提交次数与幂等记录。
- 同编号同指纹重放：`200` + `replayed:true`，返回首次的提交与次数，**不新增提交次数、也不重新上传附件**。
- 同编号不同指纹：`409 submission_request_conflict`。该判断发生在读取并计算指纹之后、上传之前，本轮不会留下任何对象。
- 响应里的 `request_id` 取自数据库幂等记录，不是表单原值回显。
- 幂等检查早于提交窗口检查：作业截止、作业关闭或课程归档都不会挡住一次已经成功请求的重放；反之，新编号在截止后会被 `409 submission_deadline_passed` 拒绝。
- 数据库提交结果不确定（提交响应在网络中丢失）时返回 `503 submission_result_uncertain`，客户端必须用**同一个编号**重试；此时**不立即删除**已上传对象，因为赢家提交可能已经引用它们，改由孤儿清理按宽限期处理。

## 二、文本与附件规则

正文和附件至少存在一种。正文去除首尾空白后长度为 1 到 100000 个 Unicode 字符。

附件限制：

- 每次最多 5 个文件。
- 单文件必须大于 0，最大 20 MiB。
- 所有附件合计最大 100 MiB。
- 整个 `multipart/form-data`（多部分表单）请求最大 105 MiB。
- 文件名最多 255 个字符，不能包含路径、控制字符或可疑目录片段。
- 后端同时校验扩展名、客户端声明的媒体类型和文件头探测结果，三者不一致时拒绝。
- 上传采用流式读取，同时计算 SHA-256，不把完整文件一次性放入内存。

允许的扩展名：

- 图片：`.png`、`.jpg`、`.jpeg`、`.webp`
- 文档：`.pdf`
- 文本/代码：`.txt`、`.md`、`.csv`、`.json`、`.go`、`.py`、`.java`、`.js`、`.ts`、`.html`、`.css`、`.sql`
- 压缩与 Office Open XML：`.zip`、`.docx`、`.pptx`、`.xlsx`

数据库和 API 只保存、返回安全元数据；`object_key`（对象键）永远不出现在客户端响应中。

## 三、对象存储配置

### 内部地址与公开地址

`OBJECT_STORAGE_ENDPOINT` 是后端 SDK（软件开发工具包）访问存储服务的内部地址。例如后端和 MinIO 都在容器网络时可以是 `minio:9000`。

`OBJECT_STORAGE_PUBLIC_ENDPOINT` 是浏览器最终访问预签名地址时可解析的地址，例如 `localhost:9000` 或公网域名。它为空时沿用内部地址。两个地址都只写主机和可选端口，不带 `http://`、`https://`、路径或查询参数；协议由对应的 SSL 开关控制。

### 应用变量

| 变量 | 必需 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `OBJECT_STORAGE_ENDPOINT` | 是 | 无 | 后端访问 S3 兼容服务的主机和端口 |
| `OBJECT_STORAGE_PUBLIC_ENDPOINT` | 否 | 内部地址 | 生成浏览器下载地址使用的主机和端口 |
| `OBJECT_STORAGE_ACCESS_KEY` | 是 | 无 | 访问账号；不得提交真实值 |
| `OBJECT_STORAGE_SECRET_KEY` | 是 | 无 | 访问密钥；不得提交真实值或写入日志 |
| `OBJECT_STORAGE_BUCKET` | 是 | 无 | 已存在的私有存储桶名称 |
| `OBJECT_STORAGE_REGION` | 是 | `us-east-1` | S3 区域 |
| `OBJECT_STORAGE_USE_SSL` | 否 | `false` | 后端访问内部地址是否使用 HTTPS |
| `OBJECT_STORAGE_PUBLIC_USE_SSL` | 否 | 与内部开关一致 | 浏览器下载地址是否使用 HTTPS |
| `OBJECT_STORAGE_DOWNLOAD_TTL` | 否 | `5m` | 下载预签名地址有效期，允许 1 到 15 分钟 |
| `OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED` | 否 | `false` | 是否启用孤儿对象定时清理；完成真实存储集成测试后再显式开启 |
| `OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL` | 否 | `6h` | 清理间隔，最短 5 分钟 |
| `OBJECT_STORAGE_ORPHAN_GRACE_PERIOD` | 否 | `24h` | 对象清理宽限期，最短 24 小时 |

上传由后端直接流式写入对象存储，因此没有客户端上传预签名有效期配置。

### 本地 MinIO 示例

以下示例值只用于本地开发，实际使用时替换所有 `CHANGE_ME`，不要提交替换后的值：

```powershell
docker run --name starway-minio -p 9000:9000 -p 9001:9001 -e MINIO_ROOT_USER=CHANGE_ME_ACCESS_KEY -e MINIO_ROOT_PASSWORD=CHANGE_ME_SECRET_KEY -v starway-minio-data:/data quay.io/minio/minio server /data --console-address ":9001"
```

在 `http://localhost:9001` 登录控制台后：

1. 新建 `starway-submissions` 存储桶。
2. 保持访问策略为 Private（私有），不要开放匿名读写。
3. 为后端账号授予该存储桶的上传、列举、读取状态、删除和下载签名权限。

本地应用占位配置：

```dotenv
OBJECT_STORAGE_ENDPOINT=localhost:9000
OBJECT_STORAGE_PUBLIC_ENDPOINT=localhost:9000
OBJECT_STORAGE_ACCESS_KEY=CHANGE_ME_ACCESS_KEY
OBJECT_STORAGE_SECRET_KEY=CHANGE_ME_SECRET_KEY
OBJECT_STORAGE_BUCKET=starway-submissions
OBJECT_STORAGE_REGION=us-east-1
OBJECT_STORAGE_USE_SSL=false
OBJECT_STORAGE_PUBLIC_USE_SSL=false
OBJECT_STORAGE_DOWNLOAD_TTL=5m
OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED=false
OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL=6h
OBJECT_STORAGE_ORPHAN_GRACE_PERIOD=24h
```

生产环境必须使用私有存储桶、HTTPS、最小权限账号和密钥管理服务。服务不会自动创建存储桶。对象存储配置缺失或格式错误时拒绝启动；配置正确但存储桶暂时不可访问时以降级模式启动，并每 30 秒重新探测一次，恢复后自动回到正常状态。

降级期间，纯文本提交、提交历史、评分、成绩发布和其他课程功能继续可用；带附件提交和附件下载返回 `503 submission_storage_unavailable`。系统不会用内存临时保存附件，避免重启后产生数据库记录与文件不一致。

`GET /health` 始终返回 HTTP 200，便于作为进程存活检查。正常响应为：

```json
{
  "status": "ok",
  "dependencies": {
    "database": "available",
    "object_storage": "available"
  }
}
```

对象存储不可用时，`status` 为 `degraded`，`object_storage` 为 `unavailable`。业务接口仍会执行真实存储调用并处理实时错误，不会仅根据缓存健康状态拒绝请求。

## 四、数据库迁移

提交模块由迁移 `20260905224517_create_assignment_submissions.sql` 创建。G8 新增迁移 `20260920120000_create_assignment_submission_requests.sql` 建立请求级幂等表 `assignment_submission_requests`（`request_id` UUID 主键、32 字节指纹、`attempt_id` 唯一外键），同一批的 `20260917010000_create_auth_sessions.sql` 建立设备会话与刷新令牌表。已经执行过的旧迁移不可修改；后续结构变更必须创建时间戳更大的前向迁移。

PowerShell 中执行测试数据库迁移：

```powershell
$env:TEST_DATABASE_URL=((Get-Content -LiteralPath ".env.test" | Where-Object { $_ -match '^TEST_DATABASE_URL=' } | Select-Object -First 1) -replace '^TEST_DATABASE_URL=', '').Trim().Trim('"').Trim("'"); $env:GOOSE_DRIVER="postgres"; $env:GOOSE_MIGRATION_DIR="migrations"; $env:GOOSE_DBSTRING=$env:TEST_DATABASE_URL; goose validate; goose up; goose status
```

当前最新迁移版本应为 `20260920120000`。`goose validate` 只检查迁移文件格式和版本顺序；`goose up` 才会执行尚未应用的迁移。

## 五、8 个 API

所有时间使用 ISO 8601/RFC 3339 格式；精确分数使用字符串，例如 `"85.50"`。

| 编号 | 方法与路径 | 角色 | 成功结果 |
| --- | --- | --- | --- |
| 1 | `POST /api/v1/assignments/:assignment_id/submissions` | 学生 | `201`，新提交次数；同编号同指纹重放为 `200` + `replayed:true` |
| 2 | `GET /api/v1/assignments/:assignment_id/submissions/mine` | 学生本人 | `200`，自己的分页提交历史 |
| 3 | `GET /api/v1/assignments/:assignment_id/submissions` | 任课教师、管理员 | `200`，学生最新提交摘要列表 |
| 4 | `GET /api/v1/submissions/:submission_id/attempts` | 任课教师、管理员 | `200`，一个逻辑提交的分页次数历史 |
| 5 | `GET /api/v1/submission-attempts/:attempt_id` | 任课教师、管理员 | `200`，单次提交完整详情 |
| 6 | `PUT /api/v1/submission-attempts/:attempt_id/grade` | 任课教师、管理员 | `200`，评分或重新评分结果 |
| 7 | `POST /api/v1/assignments/:assignment_id/grades/publish` | 任课教师、管理员 | `200`，本次发布数量 |
| 8 | `GET /api/v1/submission-attachments/:attachment_id/download` | 附件所属学生、任课教师、管理员 | `302`，跳转到短期下载地址 |

分页接口使用 `limit` 和 `offset`：`limit` 允许 1 到 100，省略时使用服务默认值；`offset` 不能小于 0。响应同时返回 `total` 和 `has_more`，其中 `total` 是相同筛选条件下的完整结果数，`has_more` 表示当前页后是否还有数据。

### 1. 学生首次提交或重新提交

请求必须是多部分表单。`request_id` 和 `expected_submission_version` 都必须恰好出现一次，`files` 可以重复出现：

```powershell
curl.exe -X POST "http://localhost:8080/api/v1/assignments/<assignment_id>/submissions" -H "Authorization: Bearer <access_token>" -F "request_id=<uuid>" -F "expected_submission_version=0" -F "content=我的答案" -F "files=@answer.pdf;type=application/pdf"
```

首次提交使用版本 `0`；重交时把该值替换为学生历史接口返回的最新逻辑提交 `version`。`request_id` 由客户端生成（UUID），同一次提交的重试必须复用同一个编号；重试时正文、期望版本和附件必须与首次完全一致，否则会被判定为同编号不同内容。

```json
{
  "id": "<submission_id>",
  "assignment_id": "<assignment_id>",
  "student_id": "<student_id>",
  "request_id": "<uuid>",
  "replayed": false,
  "latest_attempt_number": 1,
  "version": 1,
  "attempt": {
    "id": "<attempt_id>",
    "submission_id": "<submission_id>",
    "attempt_number": 1,
    "content": "我的答案",
    "status": "submitted",
    "submitted_at": "2026-09-06T10:00:00Z",
    "version": 1,
    "attachments": [
      {
        "id": "<attachment_id>",
        "attempt_id": "<attempt_id>",
        "original_filename": "answer.pdf",
        "content_type": "application/pdf",
        "size_bytes": 1024,
        "sha256": "<64位小写十六进制摘要>",
        "created_at": "2026-09-06T10:00:00Z"
      }
    ],
    "created_at": "2026-09-06T10:00:00Z",
    "updated_at": "2026-09-06T10:00:00Z"
  },
  "created_at": "2026-09-06T10:00:00Z",
  "updated_at": "2026-09-06T10:00:00Z"
}
```

### 2. 学生查询自己的提交历史

```http
GET /api/v1/assignments/<assignment_id>/submissions/mine?limit=20&offset=0
```

返回逻辑提交、`attempts` 数组以及 `limit`、`offset`、`total`、`has_more`。未发布成绩会被业务层脱敏：即使教师已经评分，学生看到的该次数仍为 `status: "submitted"`，并且没有 `score`、`feedback`、`graded_at`、`grade_published_at`。发布后才返回这些字段。

### 3. 教师查询作业提交列表

```http
GET /api/v1/assignments/<assignment_id>/submissions?limit=20&offset=0
```

```json
{
  "items": [
    {
      "submission_id": "<submission_id>",
      "student_id": "<student_id>",
      "student_username": "student01",
      "submission_version": 2,
      "latest_attempt_number": 2,
      "latest_attempt_id": "<attempt_id>",
      "latest_submitted_at": "2026-09-06T10:30:00Z",
      "latest_attempt_status": "submitted",
      "score": null,
      "grade_published": false,
      "attachment_count": 1
    }
  ],
  "limit": 20,
  "offset": 0,
  "total": 47,
  "has_more": true
}
```

### 4. 教师查询一个学生的全部提交次数

```http
GET /api/v1/submissions/<submission_id>/attempts?limit=20&offset=0
```

返回逻辑提交字段、按新到旧排列的 `attempts` 以及 `limit`、`offset`、`total`、`has_more`。教师与管理员可以看到评分字段和附件安全元数据，但仍看不到对象键。

### 5. 教师查询单次提交详情

```http
GET /api/v1/submission-attempts/<attempt_id>
```

响应结构为：

```json
{
  "submission": {
    "id": "<submission_id>",
    "assignment_id": "<assignment_id>",
    "student_id": "<student_id>",
    "latest_attempt_number": 2,
    "version": 2
  },
  "attempt": {
    "id": "<attempt_id>",
    "submission_id": "<submission_id>",
    "attempt_number": 2,
    "content": "第二版答案",
    "status": "graded",
    "score": "90.00",
    "feedback": "论证清楚",
    "version": 2,
    "attachments": []
  }
}
```

实际响应还包含提交、评分、发布、创建和更新时间字段。

### 6. 单次评分与重新评分

只能评分当前最新提交次数，课程不能已归档，作业必须为 `published` 或 `closed`。`expected_version` 是提交次数的评分乐观锁版本。

```http
PUT /api/v1/submission-attempts/<attempt_id>/grade
Content-Type: application/json

{
  "expected_version": 1,
  "score": "90.00",
  "feedback": "论证清楚"
}
```

重新评分时字段采用三态语义：

- 省略字段：保留原值。
- 显式 `null`：清空原值。
- 提供字符串：覆盖原值。

有 `max_score` 的作业必须有分数，分数必须在 `0` 到满分之间；没有 `max_score` 的作业不允许分数，只能使用评语。一次更新后提交次数 `version` 加一；旧版本并发写入返回冲突。

### 7. 批量发布成绩

```http
POST /api/v1/assignments/<assignment_id>/grades/publish
```

```json
{
  "published_count": 12
}
```

一次短事务只发布该作业“当前最新、已经评分、尚未发布”的提交次数。重复调用是幂等的，没有新成绩时返回 `0`；并发调用不会重复发布。发布后学生历史接口才显示评分信息。

### 8. 附件授权下载

```powershell
curl.exe -i "http://localhost:8080/api/v1/submission-attachments/<attachment_id>/download" -H "Authorization: Bearer <access_token>"
```

后端先通过附件、提交次数、逻辑提交、作业和课程关系鉴权，再确认对象存在，最后返回 `302 Found` 和短期 `Location`。学生只能下载自己的附件；任课教师可以下载本课程附件；管理员可以下载全部附件。学生退课后仍可访问自己的历史附件，课程归档后原任课教师仍可访问，但其他学生或教师不能访问。

下载文件名会清理控制字符和路径字符；预签名地址必须是 HTTP 或 HTTPS。地址、对象键和密钥不会写入业务日志。

## 六、错误响应

统一 JSON 结构：

```json
{
  "code": "submission_version_conflict",
  "message": "提交版本已经发生变化，请刷新后重试"
}
```

| HTTP 状态 | 主要错误码 | 含义 |
| --- | --- | --- |
| `400` | `invalid_request`、`invalid_assignment_id`、`invalid_submission_id`、`invalid_submission_attempt_id`、`invalid_submission_attachment_id`、`invalid_submission_version`、`invalid_submission_request_id`、`invalid_submission_content`、`invalid_submission_file`、`invalid_pagination`、`invalid_grade_version`、`invalid_submission_grade` | 请求字段、编号、分页、正文、附件或评分不合法；`request_id` 缺失、重复或不是 UUID 时用 `invalid_submission_request_id` |
| `401` | 认证中间件错误码 | 缺少、无效或过期的访问令牌 |
| `403` | `submission_forbidden`、`submission_history_forbidden`、`submission_management_forbidden`、`submission_attachment_download_forbidden` | 用户状态、角色、选课关系或资源归属不允许该操作 |
| `404` | `user_not_found`、`assignment_not_found`、`course_not_found`、`submission_not_found`、`submission_attempt_not_found`、`submission_attachment_not_found` | 对应资源不存在 |
| `409` | `submission_version_conflict`、`submission_request_conflict`、`submission_file_changed`、`assignment_not_open_for_submission`、`archived_course_submission`、`submission_deadline_passed`、`submission_grade_conflict`、`assignment_not_gradable`、`archived_course_grading`、`grade_publication_conflict` | 并发版本或业务状态冲突；同一个 `request_id` 提交了不同内容时用 `submission_request_conflict`（在写存储之前返回） |
| `413` | `submission_request_too_large`、`submission_files_too_large` | 请求体、文件数量或大小超限 |
| `415` | `unsupported_submission_file_type` | 扩展名、声明类型或实际文件头不受支持/不一致 |
| `500` | `submission_attachment_inconsistent`、`internal_error` | 附件元数据与对象不一致或内部错误 |
| `503` | `submission_storage_unavailable`、`submission_safety_unavailable`、`submission_result_uncertain` | 对象存储或安全扫描暂时不可用；`submission_result_uncertain` 表示提交结果不确定，应使用同一个 `request_id` 重试而不是换编号 |

## 七、测试

常规检查：

```powershell
go test ./... -count=1
go vet ./...
goose validate
```

仓储测试会访问 `TEST_DATABASE_URL` 指向的测试库，并在独立测试事务/清理流程中验证数据库约束。覆盖重点包括：

- 并发首次提交和并发重新提交只有一个请求成功。
- 历史次数不被覆盖，版本和次数单调递增。
- 附件元数据约束、对象键唯一和安全 DTO（数据传输对象）。
- 文件类型、大小、文件名、流式摘要、上传失败和补偿删除。
- 学生/教师/管理员权限以及成绩发布前后的可见性。
- 单次评分、重新评分冲突和批量发布幂等性。
- 授权下载、恶意下载文件名和预签名地址校验。
- G8 请求级幂等：同编号同内容重放不重复上传（`PutCalls()` 只记 1 次）、同编号不同内容在写存储前返回冲突、并发同编号只有一个成功且落败方只清理自己上传的对象、提交结果不确定时不删除附件。

只跑幂等相关用例：

```powershell
go test ./internal/service -run 'SubmitAssignmentIdempotent|SubmissionFingerprint' -v -count=1
go test ./internal/repository -run 'CreateAttemptIdempotent|CommitResponseLost|CommitUncertain' -v -count=1
go test ./internal/handler -run 'TestSubmissionHandler_Submit_(Replay|RequestIDBoundary|TemporaryFilesRemoved|ErrorMapping|InvalidRequests)' -v -count=1
```

这三条命令都只用 `TEST_DATABASE_URL`；其中 `internal/repository` 里的
`submission_commit_uncertain_network_test.go` 会在数据库端注入故障（在收到客户端
`COMMIT` 后丢弃 `CommandComplete(COMMIT)` 并断开连接），用来断言「提交结果不确定」
这一真实网络分支，不依赖伪造的仓储替身。

### 可选 S3 集成测试

`.env.test.example` 提供 `TEST_OBJECT_STORAGE_*` 占位变量。测试进程不会自动读取该文件，需要先把测试专用值载入当前 PowerShell 环境，再执行：

```powershell
go test ./internal/storage -run TestS3ObjectStorage_Integration -v -count=1
```

必须设置：

- `TEST_OBJECT_STORAGE_ENDPOINT`
- `TEST_OBJECT_STORAGE_ACCESS_KEY`
- `TEST_OBJECT_STORAGE_SECRET_KEY`
- `TEST_OBJECT_STORAGE_BUCKET`
- `TEST_OBJECT_STORAGE_USE_SSL`

未设置时测试会明确跳过；设置后会验证上传、对象列举、状态查询、预签名下载和删除。请只使用隔离测试桶，绝不能指向生产桶。

## 八、一致性、补偿与已知后续工作

文件必须先上传对象存储，随后数据库事务才能写入提交次数和附件元数据。如果数据库写入或并发版本检查失败，业务层会在独立的短超时上下文中逐个删除本次已经上传的对象，这就是当前的补偿清理。

对象存储和 PostgreSQL 不是同一个事务系统，因此仍有孤儿对象风险，例如进程在上传成功后被强制终止，或对象存储在补偿删除时不可用。启用 `OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED` 后，后台任务会立即执行一轮清理，此后按配置间隔扫描 `submissions/` 前缀；只有修改时间超过宽限期且数据库中不存在 `object_key` 引用的对象才会删除。

清理默认关闭，必须在隔离桶完成真实 S3 兼容存储集成测试并确认账号具有列举、读取和删除权限后显式开启。宽限期不能短于 24 小时。若对象列举、数据库引用检查或删除失败，本轮会停止并记录告警，后续周期重试；尤其任一数据库引用检查失败时，会在开始删除前终止本轮，避免误删。多实例并发执行时，删除操作保持幂等。

G8 之后，多实例之间的这一轮清理由共享 Redis 租约锁串行化：拿到租约的实例才会扫描和删除，其它实例记录「锁被其他实例持有」并跳过本轮；Redis 不可用（包括启动时就没有可用客户端）时跳过本轮，而不是无锁裸跑删除。跳过不影响正确性，只是把本轮推迟到下一个周期；宽限期和数据库引用检查这两道删除安全兜底始终生效。

提交路径上的补偿删除有一条例外：当数据库写入的结果是「不确定」而不是「明确失败」时（例如提交事务的应答在网络上丢失），业务层不会立即删除本次已上传的对象，而是返回 `503 submission_result_uncertain`，让客户端用同一个 `request_id` 重试。之所以不删，是因为那次事务可能已经提交成功，此时删除对象会让已经落库的附件指向不存在的对象；重试命中重放后返回原结果；在开启孤儿清理的前提下，未被任何记录引用的对象最终会按宽限期回收。

仍未实现的进一步强化方案包括：

- 上传暂存区、确认标记或事务型 outbox（事务外发箱）任务。
- 对象存储事件回调和生命周期自动清理策略。
- 病毒扫描、内容安全扫描和异步文件转换。

这些是明确的后续增强项，不应通过修改已经执行过的迁移来补丁式实现。

另一个需要数据库演进时关注的点：评分人外键当前使用 `ON DELETE SET NULL`，而已评分记录的检查约束要求保留有效评分状态。若未来支持物理删除教师账号，应通过新的前向迁移改为保留审计身份或软删除用户；当前用户模型应继续采用状态禁用，不物理删除已参与评分的账号。
