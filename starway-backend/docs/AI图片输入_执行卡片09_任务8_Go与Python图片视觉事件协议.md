# AI 图片输入执行卡片 09：任务 8——Go 与 Python 图片视觉事件协议

## 一、任务定位

本卡只定义 Go 后端与 Python Runtime（运行时）之间的图片输入和结构化视觉分析协议。

对应完整方案：

```text
任务 8：Go ↔ Python 图片与视觉事件协议
完成后阶段进度：8/16 = 50%
```

任务 7 已经让主线用户消息保存并返回有序图片；本任务在此基础上冻结下一阶段跨服务通信格式：

```text
Go AgentRuntimeRequest
→ 主线请求可以携带 0～3 个有序内部图片描述符
→ 旁路和复习请求明确禁止图片

Python AgentRuntimeEvent
→ progress: analyzing_images
→ vision_analysis: 严格结构化的三状态视觉结果
→ sufficient / needs_clarification / needs_reupload
```

本任务只定义、编解码和校验协议，不把图片描述符接入真实流式请求，也不调用视觉模型。

开始前只需完整阅读：

```text
D:\computer\project\starway-backend\docs\AI图片输入_执行卡片09_任务8_Go与Python图片视觉事件协议.md
D:\computer\project\starway-backend\internal\agentruntime\contract.go
D:\computer\project\starway-backend\internal\agentruntime\contract_test.go
D:\computer\project\starway-agent\contracts\agent_runtime.py
D:\computer\project\starway-agent\tests\test_agent_runtime_contract.py
```

如任务运行在 worktree（独立工作树）中，以 worktree 内同名文件和其中的 `starway-agent` 子模块为准。

为控制上下文和 Token（模型计费文本单位）消耗，不得重新扫描整个仓库，不得重新总结任务 0～7，不得启动子代理。只有本卡没有覆盖的真实函数签名，才允许做范围明确的只读检索。

## 二、开始条件

开始任务 8 前必须只读确认：

1. 任务 7 已经形成独立提交，不能仍停留在暂存区。
2. 根仓库当前 `HEAD` 是任务 7 提交，或明确包含任务 7 且没有其他混入提交。
3. Python 子模块工作区和暂存区为空，当前提交是根仓库记录的 gitlink（子模块指针）。
4. Go 当前 `ContractVersion` 与 Python 当前 `AGENT_RUNTIME_CONTRACT_VERSION` 都是 `1.1`。
5. 当前 Go/Python 请求都严格拒绝未知字段。
6. 当前事件类型是 `progress`、`delta`、`notice`、`completed`、`error`、`heartbeat`。
7. 当前进度枚举尚无 `analyzing_images`，事件枚举尚无 `vision_analysis`。
8. 当前 `main`、`side`、`review_generate`、`review_evaluate` 四种模式约束与测试均存在。
9. 当前纯文字请求和既有复习黄金 JSON 测试全绿。
10. 本任务没有迁移，不执行 `goose up`、`goose down` 或任何数据库写入。
11. 本任务不需要 PostgreSQL、Redis、MinIO、Go 服务或 Python Runtime 常驻进程。
12. 本任务不发起任何收费模型调用，不下载图片，不访问对象存储。
13. 四个协议代码/测试文件和七个版本回归夹具文件没有与用户修改重叠。

任务 7 未提交、Python 子模块不干净、根仓库 gitlink 与子模块提交不一致时，立即停止并报告；不得把任务 7 和任务 8 合并提交。

第一审查闸门只允许只读检查，不得修改文件、下载依赖、复制 `.env`、输出密钥、暂存或提交。

## 三、任务目标

本任务必须完整实现：

1. Go 与 Python 的内部协议版本同时从 `1.1` 升级为 `1.2`，不做单端兼容或静默降级。
2. 主线 Runtime 请求增加可选、有序的图片描述符数组。
3. 图片描述符包含图片编号、顺序、MIME、大小、宽高、SHA-256、短期读取地址和到期时间。
4. 描述符严格限制单图、总大小、尺寸、像素、摘要、URL 和到期时间。
5. 旁路和两种复习模式禁止携带图片描述符。
6. 空图片数组在 JSON 中省略，纯文字请求除协议版本外保持原有结构。
7. 进度枚举增加 `analyzing_images`。
8. 内部事件增加 `vision_analysis`，且只允许用于带图主线请求。
9. 冻结 `sufficient`、`needs_clarification`、`needs_reupload` 三种视觉业务状态。
10. 冻结 `explicit_text`、`explicit_marker`、`visual_layout` 三种证据来源。
11. 冻结结构化分析中的图片级转写、观察、质量问题、跨图说明、不确定项和归一化区域。
12. 三种状态分别严格校验必填字段和禁止字段。
13. 视觉结果中的图片编号和顺序必须与原始请求完全一致。
14. 结构化视觉分析紧凑 JSON 最大 64 KiB。
15. Go 与 Python 使用相同枚举、数量、长度、数值和交叉字段规则。
16. 双方严格拒绝未知字段、未知枚举、模式错配和非法事件载荷。
17. 校验错误不得包含 `fetch_url`、SHA-256、Base64 或其他内部敏感值。
18. 既有纯文字、旁路、复习和其他事件协议测试继续通过。

## 四、明确不做

本任务禁止实现或修改：

- 从数据库加载图片元数据。
- 在 Go 中生成 `fetch_url` 或调用 `PresignInternalRead`。
- Python 下载图片、跟随 URL、校验下载内容或转 Base64。
- Pillow、HTTP 客户端或视觉模型依赖。
- 视觉模型配置、提示词、一次修复或模型调用。
- 把视觉节点接入现有 workflow（工作流）。
- Go SSE 处理器对 `vision_analysis` 的持久化和浏览器事件映射。
- `message_vision_analyses` 仓储、澄清仓储或状态机。
- `needs_clarification` 的 HTTP 接口或继续运行。
- 图片历史、缓存投影、清理任务和可用性状态。
- 修改任何迁移、数据库模型、配置或环境变量。
- 修改任务 7 的提问 HTTP 请求、响应和业务服务。
- 给旁路、复习或旧版 `/ask` 接口增加图片能力。
- 为兼容 `1.1` 同时维护两套协议。
- 在错误文本、日志或测试失败信息中打印完整签名 URL 或摘要。

## 五、文件白名单与双仓库边界

Python 子模块只允许修改：

```text
starway-agent/contracts/agent_runtime.py
starway-agent/tests/test_agent_runtime_contract.py
starway-agent/tests/test_memory_retrieval_policy.py
starway-agent/tests/test_pin_drift_detector.py
starway-agent/tests/test_review_context_repository.py
starway-agent/tests/test_review_evaluate_workflow.py
starway-agent/tests/test_review_generate_workflow.py
starway-agent/tests/test_runtime_adapter.py
```

根仓库只允许修改：

```text
starway-backend/internal/agentruntime/contract.go
starway-backend/internal/agentruntime/contract_test.go
starway-backend/internal/agentruntime/health_test.go
starway-agent
```

根仓库中的 `starway-agent` 表示任务获批后更新子模块指针，不是复制 Python 文件。

完整执行方案曾把 `starway-agent/tests/test_ai_request_schemas.py` 列为建议文件。本任务不修改旧 `AIQuestionRequest`：它不是 Go 调用 Python Runtime 的内部协议入口。该测试文件只作为回归测试运行，不为制造改动而修改。

新增允许的七个回归夹具文件只可把硬编码协议版本字面量从 `1.1` 改成 `1.2`：

- Go `health_test.go` 只改三处健康响应夹具。
- 六个 Python 测试文件只改八处 `contract_version` 请求夹具。
- 不得借此调整断言、测试结构、工作流行为、健康判定或其他字段。

允许这些纯字面量修改，是因为生产协议版本升级后，旧夹具会被严格版本校验必然拒绝；不更新它们就无法同时满足 Go/Python 全量测试通过。它们不是新增业务范围。

明确不得修改：

```text
starway-backend/migrations/**
starway-backend/internal/model/**
starway-backend/internal/repository/**
starway-backend/internal/service/**
starway-backend/internal/handler/**
starway-backend/internal/router/**
starway-backend/internal/config/**
starway-backend/cmd/server/**
starway-backend/go.mod
starway-backend/go.sum
starway-agent/runtime_app.py
starway-agent/runtime_main.py
starway-agent/services/**
starway-agent/agent/**
starway-agent/core/**
starway-agent/requirements.txt
```

本任务不需要新增第三方依赖。`go.mod`、`go.sum` 或 `requirements.txt` 出现变化即视为范围越界，必须停止说明。

## 六、第一审查闸门：先冻结最终协议，不改文件

执行者开始后先提交第一审查闸门报告，至少包含：

1. 根工作树、分支、`HEAD`、任务 7 提交号和 `git status --short`。
2. Python 子模块路径、分支、`HEAD`、根 gitlink 和两处 `git status --short`。
3. 四个协议文件及七个版本回归夹具文件是否存在用户修改。
4. Go/Python 当前协议版本、请求结构、事件联合类型和严格解码入口。
5. 当前纯文字主线、旁路和复习模式的交叉字段规则。
6. 当前 Go `Validate`、`ValidateForMode`、`DecodeRequest`、`DecodeEvent` 的真实签名。
7. 当前 Python Pydantic（数据模型校验库）基类、事件 TypeAdapter 和模式校验入口的真实签名。
8. 第七节全部常量和图片描述符的最终字段草案。
9. 第八节视觉结构的全部类型、字段、JSON 名称和数量边界。
10. 第九节三状态必填/禁止矩阵。
11. 第十节事件、运行模式和原始请求交叉校验方案。
12. Go/Python 如何对同一图片编号、顺序和 64 KiB 得出一致结论。
13. 如何保证纯文字请求不输出空 `images` 字段。
14. 两份跨语言黄金 JSON 的最终字面量和字段顺序。
15. 完整测试矩阵及每个非法夹具预期由哪一层拒绝。
16. 每个预计新增导包及用途。
17. Python 与根仓库在第二闸门、批准后提交和更新 gitlink 的准确顺序。
18. 为什么本任务不修改旧 `AIQuestionRequest`、Runtime 路由、工作流、配置和依赖。

第一审查闸门确认前：

- 不修改任何文件。
- 不下载依赖。
- 不执行数据库或外部服务写入。
- 不暂存、不提交。

## 七、协议版本、请求图片描述符与边界

### 7.1 协议版本

Go：

```go
const ContractVersion = "1.2"
```

Python：

```python
AGENT_RUNTIME_CONTRACT_VERSION = "1.2"
```

所有 `Literal["1.1"]`、黄金请求和版本拒绝测试同步升级到 `1.2`。不接受 `1.1` 请求，也不增加兼容分支。

### 7.2 冻结常量

两端使用同一数值：

```text
MAX_RUNTIME_IMAGES = 3
MAX_RUNTIME_IMAGE_SIZE_BYTES = 10 * 1024 * 1024
MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES = 20 * 1024 * 1024
MAX_RUNTIME_IMAGE_DIMENSION = 4096
MAX_RUNTIME_IMAGE_PIXELS = 16_000_000
MAX_RUNTIME_IMAGE_FETCH_URL_LENGTH = 4096
MAX_VISION_ANALYSIS_BYTES = 64 * 1024
MAX_VISION_COMBINED_PROBLEM_TEXT_LENGTH = 20_000
MAX_VISION_TRANSCRIBED_TEXT_LENGTH = 20_000
MAX_VISION_OBSERVATIONS_PER_IMAGE = 64
MAX_VISION_QUALITY_ISSUES_PER_IMAGE = 16
MAX_VISION_CROSS_IMAGE_NOTES = 32
MAX_VISION_UNCERTAINTIES = 32
MAX_VISION_ITEM_TEXT_LENGTH = 2_000
MAX_VISION_CLARIFICATION_QUESTION_LENGTH = 1_000
MAX_VISION_REUPLOAD_REASON_LENGTH = 1_000
```

命名按语言现有风格转换，但数值和语义不得漂移。

### 7.3 内部图片描述符

JSON 结构固定为：

```json
{
  "id": "11111111-1111-4111-8111-111111111111",
  "ordinal": 1,
  "mime_type": "image/png",
  "size_bytes": 123456,
  "width": 1600,
  "height": 900,
  "sha256": "64位小写十六进制",
  "fetch_url": "短期内部读取地址",
  "expires_at": "带时区的RFC3339时间"
}
```

建议名称：

```go
type AgentRuntimeImage struct { ... }
```

```python
class AgentRuntimeImage(AgentRuntimeContractModel): ...
```

请求增加：

```go
Images []AgentRuntimeImage `json:"images,omitempty"`
```

```python
images: tuple[AgentRuntimeImage, ...] = ()
```

Python 序列化请求时必须移除空 `images`；Go 依靠 `omitempty`。现有纯文字黄金 JSON 除 `contract_version` 外不得新增空数组。

### 7.4 描述符校验

每张图片必须满足：

1. `id` 是 36 字节、小写、带连字符的规范 UUID 文本。
2. `ordinal` 必须等于它在数组中的一基位置，即第一张为 1、第二张为 2。
3. 图片编号不重复。
4. MIME 只能是 `image/jpeg`、`image/png`、`image/webp`。
5. `size_bytes` 在 1～10 MiB 之间。
6. `width`、`height` 在 1～4096 之间。
7. `width * height` 不超过 1600 万；Go 必须用不会整数溢出的写法判断。
8. `sha256` 必须是恰好 64 位的小写十六进制，不允许大写或前缀。
9. `fetch_url` 必须是合法绝对 `http` 或 `https` URL，长度 1～4096，包含主机，不含用户信息和 fragment（片段标识）；允许签名 query（查询参数）。
10. `expires_at` 必须带时区，并在协议校验时仍严格晚于当前时间。
11. 单次请求全部图片 `size_bytes` 之和不超过 20 MiB。

错误只说明字段和规则，不拼接图片编号、摘要或 URL 原值。

### 7.5 模式规则

| 模式 | 图片数组 |
| --- | --- |
| `main` | 允许 0～3 张 |
| `side` | 必须为空 |
| `review_generate` | 必须为空 |
| `review_evaluate` | 必须为空 |

## 八、结构化视觉分析协议

### 8.1 枚举

视觉状态：

```text
sufficient
needs_clarification
needs_reupload
```

证据来源：

```text
explicit_text
explicit_marker
visual_layout
```

质量问题代码：

```text
blur
cropped
occluded
glare
rotated
low_contrast
incomplete_page
other
```

`visual_layout` 只表示外观线索，不能被后续节点当成确定已知条件；协议必须保留来源，不能把三类证据压成无来源字符串。

### 8.2 区域

建议类型：

```text
AgentRuntimeVisionRegion
```

字段：

```json
{
  "image_id": "规范UUID",
  "x": 0.1,
  "y": 0.2,
  "width": 0.3,
  "height": 0.4
}
```

坐标全部有限且位于 0～1；`width`、`height` 严格大于 0；`x + width`、`y + height` 不超过 1。`image_id` 必须属于当前分析图片。

### 8.3 图片观察

```text
AgentRuntimeVisionObservation
```

字段：

```json
{
  "text": "AB垂直于CD",
  "evidence_source": "explicit_marker",
  "confidence": 0.98,
  "region": null
}
```

规则：

- `text` 非空、非纯空白、最多 2000 个 Unicode 字符。
- `evidence_source` 使用冻结枚举。
- `confidence` 是有限的 0～1 数值。
- `region` 可省略；出现时其 `image_id` 必须等于所属图片编号。

### 8.4 单图分析

```text
AgentRuntimeVisionImageAnalysis
```

字段：

```json
{
  "id": "图片编号",
  "ordinal": 1,
  "transcribed_text": "题目和公式的转写文本",
  "observations": [],
  "quality_issues": []
}
```

规则：

- `id` 和 `ordinal` 使用与请求描述符相同的规范形式。
- `transcribed_text` 最多 20000 个 Unicode 字符，可以为空但不能是只含空白的非空字符串。
- `observations` 最多 64 项。
- `quality_issues` 最多 16 项，元素必须来自质量问题枚举且不得重复。

### 8.5 跨图说明

```text
AgentRuntimeVisionCrossImageNote
```

字段：

```json
{
  "text": "第二张图是第一张图右侧区域的放大",
  "image_ids": ["图片1", "图片2"],
  "evidence_source": "explicit_text",
  "confidence": 0.9
}
```

规则：

- `text` 使用 2000 字符限制。
- `image_ids` 包含 2～3 个当前请求图片编号，规范、互不重复并保持语义顺序。
- 证据来源和置信度规则与图片观察一致。

### 8.6 不确定项

```text
AgentRuntimeVisionUncertainty
```

字段：

```json
{
  "description": "角标可能是30°，但末位模糊",
  "image_ids": ["图片1"],
  "region": null
}
```

规则：

- `description` 非空、非纯空白、最多 2000 字符。
- `image_ids` 包含 1～3 个当前请求图片编号，规范且互不重复。
- `region` 可省略；出现时其图片编号必须同时存在于 `image_ids`。

### 8.7 顶层视觉分析

建议类型：

```text
AgentRuntimeVisionAnalysis
```

JSON 字段固定为：

```json
{
  "schema_version": "1",
  "status": "sufficient",
  "combined_problem_text": "规范化后的完整题目",
  "images": [],
  "cross_image_notes": [],
  "uncertainties": [],
  "clarification_question": null,
  "reupload_reason": null
}
```

约束：

- `schema_version` 只能是字符串 `1`。
- `images` 必须有 1～3 项，编号、ordinal 和顺序互不重复。
- `cross_image_notes` 最多 32 项。
- `uncertainties` 最多 32 项。
- `combined_problem_text` 若出现，必须非空、非纯空白且最多 20000 字符。
- `clarification_question` 若出现，必须非空、非纯空白且最多 1000 字符。
- `reupload_reason` 若出现，必须非空、非纯空白且最多 1000 字符。
- 结构化分析紧凑 JSON 的 UTF-8 字节数不得超过 65536。
- 未声明字段一律拒绝。
- 不得出现 `fetch_url`、SHA-256、Base64、对象键、模型原始响应或推理链字段。

## 九、三状态交叉字段冻结

| 字段/行为 | `sufficient` | `needs_clarification` | `needs_reupload` |
| --- | --- | --- | --- |
| `combined_problem_text` | 必填 | 必填 | 禁止 |
| `clarification_question` | 禁止 | 必填 | 禁止 |
| `reupload_reason` | 禁止 | 禁止 | 必填 |
| `uncertainties` | 可空 | 至少 1 项 | 至少 1 项 |
| `cross_image_notes` | 可有 | 可有 | 必须为空 |
| 图片 `transcribed_text` | 可有 | 可有 | 必须为空 |
| 图片 `observations` | 可有 | 可有 | 必须为空 |
| 图片 `quality_issues` | 可有 | 可有 | 可有 |

禁止字段在 Go 中必须为 `nil`，在 Python 中必须为 `None`，序列化时应省略而不是输出空字符串。

`needs_reupload` 只保留质量问题和不确定原因，不能把不可靠的 OCR（光学字符识别）文本或关系当成可复用分析。

## 十、进度与视觉事件

### 10.1 新进度

进度枚举增加：

```text
analyzing_images
```

事件自身可严格解码，但模式校验还必须满足：

- 只允许 `main`。
- 原始请求必须至少有一张图片。
- 旁路、复习和纯文字主线不得发送该进度。

### 10.2 新事件

事件类型增加：

```text
vision_analysis
```

JSON 结构：

```json
{
  "request_id": "request-1",
  "type": "vision_analysis",
  "analysis": {
    "schema_version": "1",
    "status": "sufficient",
    "combined_problem_text": "……",
    "images": [],
    "cross_image_notes": [],
    "uncertainties": []
  }
}
```

它不是 `completed.output`，不得复用复习模式的隐藏输出联合类型。

Go 的 `AgentRuntimeEvent` 增加专用 `VisionAnalysis *AgentRuntimeVisionAnalysis` 字段；Python 增加独立 `AgentRuntimeVisionAnalysisEvent` 并加入带 discriminator（判别字段）的联合类型。

### 10.3 校验层次

保留现有入口并扩展：

```text
事件自身 Validate
→ 校验类型、结构、枚举、大小和三状态字段

ValidateForMode(mode)
→ vision_analysis/analyzing_images 只允许 main

ValidateForRequest(request)
→ 进一步要求原请求确实带图
→ analysis.images 与 request.images 编号、ordinal 和顺序完全一致
```

Go 建议新增：

```go
func (e AgentRuntimeEvent) ValidateForRequest(
    request AgentRuntimeRequest,
) error
```

Python 建议新增：

```python
def validate_agent_runtime_event_for_request(
    payload: object,
    request: AgentRuntimeRequest,
) -> AgentRuntimeEvent:
    ...
```

已有 `ValidateForMode` / `validate_agent_runtime_event_for_mode` 不删除，现有调用者和测试继续可用。任务 10 或任务 11 才把新请求级入口接入真实流式客户端。

## 十一、严格编解码与安全不变量

1. Go 请求和事件继续使用 `decodeStrictJSON`，未知字段和尾随第二个 JSON 必须拒绝。
2. Python 所有新模型继续继承 `AgentRuntimeContractModel`，保持 `extra="forbid"` 和 `frozen=True`。
3. Go `DecodeEvent` 必须为 `vision_analysis` 使用专用 payload，不能先解成宽松 map 再忽略字段。
4. Go 在解码 `analysis` 前先拒绝明显超过 64 KiB 的原始载荷；构造出的分析再以紧凑 JSON 复核大小。
5. Python 对构造出的模型按紧凑、排除 `None` 的 JSON 复核 64 KiB；边界测试使用 ASCII 固定夹具，避免两种 JSON 实现的转义差异形成伪边界。
6. 所有 URL、SHA-256、图片字节、Base64 和对象键不得写进校验错误。
7. `MarshalJSON` / Pydantic 序列化只输出当前事件允许的字段：视觉事件不能混入 `content`、`code`、`output`，其他事件不能混入 `analysis`。
8. 视觉分析内部图片列表独立校验合法；请求级校验再与原请求逐项比对，不能只比较集合。
9. 浮点置信度和区域坐标必须拒绝 NaN、正负无穷。
10. 所有 UUID 以规范小写文本比较，不能因大小写形成重复绕过。

## 十二、Go 实现边界

只在 `internal/agentruntime/contract.go` 中：

1. 升级协议版本。
2. 增加冻结常量、枚举和结构体。
3. 给请求增加 `Images`。
4. 扩展请求 `Validate` 和模式交叉校验。
5. 增加 `analyzing_images` 和 `vision_analysis`。
6. 扩展事件 `Validate`、`ValidateForMode`、`MarshalJSON`、`DecodeEvent`。
7. 新增请求级事件校验。
8. 增加不导出的通用校验辅助函数，但不得建立第二套宽松协议。

不得修改 Go Runtime HTTP 客户端、SSE 处理器、服务层或处理器。

如需要 URL 解析，只允许新增标准库 `net/url`；如需要浮点校验，只允许新增标准库 `math`。不得为 UUID 引入新依赖，复用并收紧现有 `isUUID` 和字符串校验即可。

## 十三、Python 实现边界

只在 `contracts/agent_runtime.py` 中：

1. 升级协议版本和请求 `Literal`。
2. 增加相同常量、枚举别名和 Pydantic 模型。
3. 给请求增加不可变图片序列，并在空序列时从序列化结果中省略。
4. 扩展模式交叉校验。
5. 增加视觉事件并加入判别联合类型。
6. 增加请求级事件校验入口。
7. 保持现有事件和复习输出行为兼容。

不得修改 Runtime 路由、工作流、服务、模型客户端或依赖。

Python UUID 字段必须增加 `mode="before"` 的规范文本守卫：输入必须本来就是规范小写 UUID 字符串，不能依靠 Pydantic 静默接受 URN、花括号或无连字符形式后再规范化。

## 十四、跨语言黄金夹具

两端测试必须各自保存完全相同的两份字面量，不新增共享生成脚本或跨仓库运行时依赖：

### 14.1 带一张图片的主线请求

必须包含：

- `contract_version: "1.2"`。
- 一条合法主线消息和上下文策略。
- 一张 ordinal=1 的 PNG 图片描述符。
- 固定小写 UUID、固定 64 位摘要、固定绝对签名 URL、固定未来到期时间。

Go 测试负责：按结构体编码后严格解码并逐字段比对；Python 测试负责解析同一字面量并按同一字段断言。

### 14.2 `sufficient` 视觉事件

必须包含：

- 与请求相同的 `request_id`、图片编号和 ordinal。
- 一条 `explicit_text` 观察。
- 一条 `explicit_marker` 观察。
- 一条 `visual_layout` 线索。
- 至少一个归一化 region。
- 合法 `combined_problem_text`。

Python 序列化出的字段结构必须能被 Go 严格解码；Go `ValidateForRequest` 与 Python请求级校验都必须接受。

黄金 JSON 不得含真实密钥、真实对象地址或本机路径；签名 URL 使用明显虚构的 `https://objects.test/...`。

## 十五、测试矩阵

### 15.1 双方共同的请求测试

至少覆盖：

1. 协议版本 `1.2` 接受，`1.1` 和未知版本拒绝。
2. 纯文字 main 序列化不出现 `images`。
3. main 接受 1、2、3 张并保持顺序。
4. 超过 3 张拒绝。
5. side、review_generate、review_evaluate 携带图片拒绝。
6. 图片 UUID 非法、非规范大写、重复拒绝。
7. ordinal 从 0 开始、跳号、重复、与数组位置不符拒绝。
8. MIME 三个白名单值接受，未知类型拒绝。
9. 单图大小 1 与 10 MiB 接受，0 和超限拒绝。
10. 总大小 20 MiB 接受，超限拒绝。
11. 宽高 1 与 4096 接受，0、超限和像素超限拒绝。
12. SHA-256 长度、非十六进制和大写拒绝。
13. URL 缺 scheme、非 HTTP(S)、缺 host、带 userinfo、带 fragment、超长拒绝。
14. 带签名 query 的 HTTP/HTTPS URL 接受。
15. `expires_at` 无时区、已到期或等于当前时间拒绝，明确未来接受。
16. 描述符未知字段拒绝。
17. 错误文本不含测试 URL 和测试摘要标记。
18. 调用校验不会修改输入数组或模型。

### 15.2 双方共同的分析结构测试

至少覆盖：

1. 三种状态各一份最小合法结构。
2. 未知状态、证据来源、质量问题拒绝。
3. `sufficient` 缺完整题目或带澄清/重传字段拒绝。
4. `needs_clarification` 缺问题、缺不确定项或带重传字段拒绝。
5. `needs_reupload` 缺原因、带题目、跨图说明、转写或观察拒绝。
6. 图片列表为空、超过 3、ID 重复、ordinal 非连续拒绝。
7. 转写、观察、质量问题、跨图说明和不确定项的数量边界。
8. 所有文本空白与长度边界。
9. 置信度 0、1 接受，越界和非有限值拒绝。
10. region 的四条边界、零面积、越界面积、未知图片拒绝。
11. observation 的 region 指向另一张图片拒绝。
12. 跨图说明少于两张、重复编号和未知编号拒绝。
13. 不确定项空图片、重复编号、未知编号和 region 不属于该项拒绝。
14. 未知字段拒绝。
15. 64 KiB 边界：紧凑 JSON 不超过上限接受，超过 1 字节拒绝。
16. 拒绝时错误不包含敏感测试标记。

### 15.3 事件与请求交叉测试

至少覆盖：

1. `progress: analyzing_images` 只接受带图 main 请求。
2. `vision_analysis` 只接受带图 main 请求。
3. 纯文字 main、side、两种 review 全部拒绝上述进度/事件。
4. 视觉事件请求编号不一致拒绝。
5. 分析图片缺少、多出、换图、换序、ordinal 不一致全部拒绝。
6. 合法黄金请求与黄金视觉事件双方都接受。
7. `vision_analysis` 混入 `content`、`output`、`code` 或未知字段拒绝。
8. 非视觉事件混入 `analysis` 拒绝。
9. 既有 progress、delta、notice、completed、error、heartbeat 全部回归通过。
10. 复习 completed.output 的模式约束保持不变。

### 15.4 反证要求

新增测试完成后至少做两次临时反证并恢复：

1. 临时移除 side/review 禁图判断，相关测试必须失败。
2. 临时把分析图片比较从有序逐项比较改成集合比较，换序测试必须失败。

反证只允许在未暂存的临时修改中完成；必须按字节恢复，最终差异中不得保留故意错误。

## 十六、预计新增导包

Go 生产文件可能新增：

- `math`：拒绝非有限置信度和区域坐标。
- `net/url`：严格解析内部读取地址。

Go 测试文件可能新增：

- `strings`：构造长度和敏感值测试。
- 其他现有标准库按实际夹具说明。

Python 生产文件可能新增：

- `datetime` / `timezone`：校验描述符到期时间。
- `math`：拒绝非有限浮点值。
- `urllib.parse`：如 Pydantic URL 类型无法保持两端完全相同的规则，使用标准库做显式 URL 校验。

不得新增第三方依赖。实际导包与上述不同，必须在第二审查闸门逐项解释用途。

## 十七、执行顺序与验证命令

### 17.1 实现顺序

1. 同时写 Go/Python 失败测试，先固定 `1.2`、描述符和黄金请求。
2. 实现两端请求结构与模式规则。
3. 写三状态、区域、证据和大小边界失败测试。
4. 实现两端视觉分析结构。
5. 写事件与请求交叉失败测试。
6. 实现 `analyzing_images`、`vision_analysis` 和请求级校验。
7. 做两次反证并完整恢复。
8. 运行聚焦、全量、静态和格式检查。
9. 分别精确暂存 Python 八个文件和 Go 三个文件，停在第二审查闸门。

### 17.2 Python 聚焦测试

在 Python 子模块目录执行：

```powershell
& ".\.venv\Scripts\python.exe" -m pytest `
  tests/test_agent_runtime_contract.py `
  tests/test_ai_request_schemas.py `
  -v -count=1
```

若本机 pytest 没有 `-count` 插件，删除 `-count=1`，如实报告实际命令；不得为了命令外观新增插件。

重复运行：

```powershell
& ".\.venv\Scripts\python.exe" -m pytest `
  tests/test_agent_runtime_contract.py `
  tests/test_ai_request_schemas.py `
  -q
```

### 17.3 Python 全量测试

```powershell
& ".\.venv\Scripts\python.exe" -m pytest -q
```

列出 PASS、FAIL、SKIP；任何与本任务相关的 Skip 都必须查明，不能只写“全绿”。

### 17.4 Python 静态编译

```powershell
& ".\.venv\Scripts\python.exe" -m compileall `
  contracts tests/test_agent_runtime_contract.py
```

### 17.5 Go 聚焦测试

```powershell
go test ./internal/agentruntime `
  -run '^(TestAgentRuntime|TestDecode|TestVision|TestContract)' `
  -v -count=1
```

若实际测试名不匹配正则，先列出测试名再收紧正则；不得用一个没有运行任何用例的命令充当通过证据。

重复运行：

```powershell
go test ./internal/agentruntime -count=3
```

### 17.6 Go 竞态、静态与全量

```powershell
go test -race ./internal/agentruntime -count=1
go vet ./internal/agentruntime
go test ./... -count=1
```

Windows ThreadSanitizer 若出现既有内存映射故障，允许按项目既有方案改在 WSL 运行；必须报告真实环境和命令，不得把未运行写成通过。

### 17.7 差异与敏感信息检查

分别在 Python 子模块和根仓库执行：

```powershell
git diff --check
git diff --cached --check
git status --short
```

额外检查新增差异中不得出现：

```text
真实 DATABASE_URL
真实 REDIS_URL
真实 MinIO/S3 凭据
真实模型密钥
真实签名 URL
Authorization/Cookie 值
Base64 图片正文
```

## 十八、第二审查闸门与暂存纪律

测试全部通过后：

1. 在 Python 子模块内只暂存：

```text
contracts/agent_runtime.py
tests/test_agent_runtime_contract.py
tests/test_memory_retrieval_policy.py
tests/test_pin_drift_detector.py
tests/test_review_context_repository.py
tests/test_review_evaluate_workflow.py
tests/test_review_generate_workflow.py
tests/test_runtime_adapter.py
```

2. 在根仓库只暂存：

```text
starway-backend/internal/agentruntime/contract.go
starway-backend/internal/agentruntime/contract_test.go
starway-backend/internal/agentruntime/health_test.go
```

3. 第二审查闸门前不要提交 Python，也不要暂存根仓库 gitlink；否则无法在一个闸门中审查两端真实协议差异。
4. 根仓库此时允许显示 ` M starway-agent`，这是子模块存在未提交修改，不代表已经更新 gitlink。
5. 不使用 `git add .`、`git add -A` 或目录级宽泛暂存。

第二审查闸门报告至少包含：

1. 两端协议版本和最终公共类型。
2. 描述符、三状态、证据来源、质量问题、数量和长度边界。
3. 模式和状态交叉规则。
4. `ValidateForRequest` 两端真实签名与比较逻辑。
5. 两份黄金 JSON 及双方验收结果。
6. 64 KiB 的计算口径和边界测试。
7. URL、摘要和错误脱敏测试。
8. 两次反证的真实失败摘要与恢复证据。
9. 每个修改文件和新增导包的用途。
10. Python 聚焦/全量/compileall 的真实命令、退出码和 PASS/FAIL/SKIP。
11. Go 聚焦/重复/-race/vet/全量的真实命令和结果。
12. Python 暂存清单、根仓库暂存清单及各自 diff 统计；七个回归文件必须逐项证明只改版本字面量。
13. `go.mod`、`go.sum`、`requirements.txt` 均未变化的证据。
14. 范围外改动、已知限制和未验证项。
15. 当前进度 `8/16 = 50%`。
16. 明确声明尚未提交。

第二审查闸门确认前不得提交。

## 十九、批准后的双提交顺序

审查批准后严格按顺序执行：

### 19.1 Python 子模块提交

```powershell
git -C D:\computer\project\starway-agent commit `
  -m "feat: 定义图片视觉运行时协议（图片任务8）"
```

实际使用 worktree 时，把路径替换为该 worktree 下的 `starway-agent`。

提交后确认 Python 子模块工作区为空并记录提交号。

### 19.2 根仓库更新 gitlink 并提交

Python 提交完成后，在根仓库显式暂存子模块指针：

```powershell
git add -- `
  starway-backend/internal/agentruntime/contract.go `
  starway-backend/internal/agentruntime/contract_test.go `
  starway-backend/internal/agentruntime/health_test.go `
  starway-agent
```

再次确认暂存区只包含三份 Go 文件和一条 gitlink 更新，再提交：

```powershell
git commit -m "feat: 扩展图片视觉运行时协议（图片任务8）"
```

禁止根仓库指向未提交的 Python 工作区状态。

## 二十、完成定义

只有同时满足以下条件，任务 8 才算完成：

- Go/Python 协议都升级到 `1.2`。
- 纯文字请求不出现空图片字段。
- main 接受合法有序图片，side/review 严格拒绝图片。
- 描述符的编号、顺序、MIME、大小、尺寸、像素、摘要、URL 和到期规则两端一致。
- `analyzing_images` 与 `vision_analysis` 已定义且只允许带图主线请求。
- 三状态、证据来源、区域、数组和文本边界两端一致。
- 三状态必填/禁止字段严格生效。
- 视觉结果图片与请求逐项一致，换图或换序会失败。
- 结构化视觉分析严格限制在 64 KiB。
- 未知字段和模式错配严格拒绝。
- 敏感 URL、摘要和图片正文不会出现在错误或测试产物中。
- 既有主线、旁路、复习和事件协议回归通过。
- Python 聚焦、全量和静态编译通过。
- Go 聚焦、重复、竞态、静态和全仓测试通过。
- Python 子模块先形成独立提交。
- 六个 Python 回归测试文件只更新八处协议版本字面量，Go 健康测试只更新三处版本字面量。
- 根仓库只提交三份 Go 文件和 Python gitlink。
- 任务报告完整，进度为 `8/16 = 50%`。

本任务完成后才能进入任务 9：Python 安全下载与结构化初次读图。

## 二十一、建议提交信息

Python 子模块：

```text
feat: 定义图片视觉运行时协议（图片任务8）
```

根仓库：

```text
feat: 扩展图片视觉运行时协议（图片任务8）
```
