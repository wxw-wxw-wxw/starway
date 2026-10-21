# Starway AI 图片输入完整执行方案

工作目录：

```text
D:\computer\project
```

项目：

```text
Go Backend：D:\computer\project\starway-backend
Python Runtime：D:\computer\project\starway-agent
```

执行前必须完整阅读：

```text
D:\computer\project\starway-backend\docs\AI图片输入_设计冻结与面试知识.md
D:\computer\project\starway-backend\docs\G6_Go调用Python与SSE_设计冻结与面试知识.md
D:\computer\project\starway-backend\docs\G7_记忆与上下文管理_设计冻结与面试知识.md
D:\computer\project\starway-backend\docs\G8_多实例安全与Redis治理_设计冻结与面试知识.md
D:\computer\project\starway-backend\docs\submission_and_grading.md
```

其中《AI 图片输入：设计冻结与面试知识》是本阶段产品与架构事实来源。其他文档只用于理解现有协议、缓存、对象存储和多实例基础，不能用旧方案覆盖本阶段已经冻结的决定。

> **实施状态（2026-10-01）**：任务 0～16 已完成，工程实现与真实依赖（PostgreSQL／Redis／MinIO）端到端验收完成；真实视觉模型读图质量未验收。接口、错误码、复用判定与缓存一致性的代码事实见《AI 图片输入：设计冻结与面试知识》的「实施状态」小节；验收证据、边界与未完成项见《AI 图片输入完成验收报告》。

## 一、阶段边界

本阶段只实现主线会话的“文字 + 图片”提问：

```text
上传图片
→ 主线问题绑定有序图片
→ 初次读图
→ sufficient / needs_clarification / needs_reupload
→ 继续现有主线、询问用户或要求重传
```

明确不做：

- Agent 双路径分类器和自主决策 Agent。
- Agent 可调用的 `inspect_image` 细节读图工具。
- 解题 Skill。
- 旁路问答或复习子 Agent 的图片输入。
- 历史图片选择列表和旧图图库。
- 同一个运行暂停后等待用户输入并恢复。
- 缩略图、图片编辑、裁切和标注。
- 把视觉分析自动写入长期学习记忆或知识掌握状态。

## 二、总执行要求

严格按照任务 0 到任务 16 顺序执行。任务 0 是只读基线，不计实现进度；任务 1～16 每完成一个计 6.25%。

每个任务必须：

1. 开工前读取当前任务涉及的生产代码、测试和调用关系。
2. 先输出本任务准确的文件白名单、接口变化、测试矩阵和主要风险，经过审查后再修改。
3. 只修改当前任务卡片确认的文件；完整方案中的路径范围不是自动授权。
4. 对新增业务逻辑增加自动化测试，不依赖人工点击代替单元或集成测试。
5. 先运行聚焦测试，再运行本任务涉及仓库的全量测试。
6. Go 变更运行 `go test ./... -count=1` 和 `go vet ./...`。
7. Python 变更运行完整 `pytest`。
8. 迁移变更运行 `goose validate`，并在确认是测试数据库后执行迁移和真实仓储测试。
9. 涉及并发共享状态的 Go 任务运行对应包的 `go test -race`；环境无法运行时必须明确记为未验证。
10. 运行 `git diff --check`；提交前再运行 `git diff --cached --check`。
11. 测试全绿且任务目标完整后才提交。
12. 每个任务完成后在回答中生成任务报告，不新增任务报告文件。

发生失败时必须停在当前任务分析和修复，不得：

- 跳过失败测试或删除测试。
- 降低断言强度以换取通过。
- 把真实集成测试替换成只有模拟实现的测试。
- 把 `SKIPPED` 写成 `PASS`。
- 把真实模型的偶然成功当成控制流正确性的证明。
- 未完成本任务就提前修改后续任务文件。

## 三、工作区与 Git 规则

1. 保留开始时已有的用户修改和无关未跟踪文件。
2. `starway-agent` 是子模块；Python 修改先在子模块内提交，再由根仓库精确提交子模块指针。
3. 禁止使用 `git add .`、`git add -A` 或其他宽范围暂存。
4. 只精确暂存当前任务白名单内的文件。
5. 不修改任何已经执行过的旧迁移；数据库变化只能新增前向迁移。
6. 不提交 `.env`、密钥、日志、缓存、数据库文件、压缩包、临时图片、Base64 内容或模型原始输出。
7. 不清理、不恢复、不覆盖用户已有修改。
8. 任务卡片若发现必须修改白名单外文件，应停下说明依赖，由用户决定是否扩展范围。
9. 不在测试中清空共享 Redis、对象桶或整个测试数据库；只清理本测试生成且可证明归属的资源。

建议提交信息保持一个任务一个目标，例如：

```text
feat: add AI image persistence schema
feat: add secure image upload flow
feat: add structured vision analysis
test: cover AI image lifecycle integration
```

## 四、任务报告格式

每个任务完成后报告：

```text
任务编号与名称
完成状态
本轮修改文件
逐文件修改与原因
新增导包及每个包的用途
数据表、接口、契约与配置变化
本轮重点 Review 项
聚焦测试命令与结果摘要
Go/Python 全量测试命令与结果摘要
真实依赖集成测试与 Skip 情况
竞态检测结果或未验证原因
git diff --check 结果
提交哈希与提交信息
当前阶段完成百分比
```

不能只写“全部通过”。首次引入英文名词时要附中文含义，后续可以使用英文原名。

## 五、通用架构与安全不变量

1. PostgreSQL 是图片所有权、状态、引用、分析与澄清的持久化真相来源。
2. Redis 只负责缓存和多实例清理协调；Redis 故障不能造成误删。
3. 对象存储保持私有；Python 不持有 MinIO/S3 长期密钥。
4. Go 是视觉分析、澄清和生命周期状态的唯一业务写入方；Python Runtime 继续保持数据库只读。
5. 图片只能由所有者上传、绑定、预览和删除；知道图片 UUID 不代表有权限。
6. 临时签名地址、对象键、SHA-256、Base64 图片和模型原始响应不得进入普通日志或外部响应。
7. 文字问题必填，一次最多 3 张图片，顺序参与业务语义和幂等指纹。
8. `needs_clarification` 与 `needs_reupload` 必须在规划、检索、记忆、计算和解题前停止。
9. 图形外观不能自动成为已知条件；只有明确文字和明确标记可以成为确定证据。
10. 原图对象允许到期删除，但消息、元数据、视觉分析和回答历史必须保持可查看。
11. 图片绑定和清理必须以同一数据库行锁与状态机协调，不能只靠 Redis 锁。
12. 任何跨 PostgreSQL 与对象存储的写入都按补偿和最终一致设计，不能声称具有单一事务的强原子性。

## 六、统一测试基线

Go：

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-backend"
go test ./... -count=1
go vet ./...
goose -dir migrations validate
git diff --check
```

Python：

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-agent"
& ".\.venv\Scripts\python.exe" -m pytest -q
```

测试所需连接信息只能从本地未跟踪环境文件或当前进程环境加载，不得打印完整连接串、访问密钥、共享密钥和模型密钥。

---

# 任务 0：基线审查与范围确认

完成比例：0%。

## 目标

只读确认当前 Go、Python、PostgreSQL、Redis、MinIO、Runtime 协议、工作区和测试基线，不修改任何文件、不创建空提交。

## 必须核对

- 根仓库与 Python 子模块的分支、提交和 `git status --short`。
- 已有未提交文档和代码，记录后续不可覆盖的文件。
- 当前迁移列表、测试数据库名称、最新迁移和 `goose validate`。
- Go 全量测试与静态检查。
- Python 全量测试。
- 真实 PostgreSQL、Redis、MinIO 集成测试是否具备执行条件。
- 当前对象存储接口、公开预签名、孤儿扫描和分布式租约能力。
- 当前主线创建、主动重试、消息历史、SSE 协议和上下文缓存版本。
- Python 当前模型客户端是否支持多模态消息；依赖中是否已有图片解码库。
- DeepSeek 当前配置实际指向的模型及视觉调用是否需要独立配置；只核对配置，不发起收费调用。

## 完成条件

- 基线测试结果明确，所有 Skip 与环境阻碍单列。
- 给出后续任务实际文件映射和风险修正建议。
- 不深挖范围外缺陷；发现后只登记，不顺手修改。

---

# 任务 1：图片数据迁移与 Go 模型

完成比例：6.25%。

## 建议文件范围

```text
starway-backend/migrations/<新时间戳>_create_ai_images.sql
starway-backend/internal/model/ai_image.go
starway-backend/internal/model/image_vision_analysis.go
starway-backend/internal/model/image_clarification.go
starway-backend/internal/repository/ai_image_schema_test.go
starway-backend/internal/repository/test_main_test.go
```

## 目标

- 新建 `ai_images`、`message_images`、`message_vision_analyses`、`image_clarifications`。
- 落实所有权、上传请求幂等、图片状态、文件元数据、生命周期、清理租约和墓碑字段。
- 落实消息图片顺序与去重约束。
- 视觉分析保存源指纹、模型、提示词版本、结构化 JSONB 和精简投影，不保存临时地址或原始模型响应。
- 同一会话只允许一条待处理图片澄清；同一原问题首版最多澄清一次。
- 明确外键删除策略，不让会话删除立即误删仍被其他消息引用的用户图片。

## 测试与闸门

- 先审查完整 Up/Down 和约束矩阵，再允许在测试数据库执行 `goose up`。
- 在隔离事务或专用测试库验证 Up/Down/Up。
- 验证唯一约束、检查约束、外键、部分索引和非法状态组合。
- 迁移一旦执行，不得回改；发现设计错误必须新增修正迁移。

## 建议提交

```text
feat: add AI image persistence schema
```

---

# 任务 2：配置、图片依赖与对象存储签名基础

完成比例：12.5%。

## 建议文件范围

```text
starway-backend/go.mod
starway-backend/go.sum
starway-backend/.env.example
starway-backend/.env.test.example
starway-backend/internal/config/config.go
starway-backend/internal/config/config_test.go
starway-backend/internal/storage/object_storage.go
starway-backend/internal/storage/object_storage_test.go
starway-backend/internal/storage/s3.go
starway-backend/internal/storage/s3_test.go
starway-backend/internal/storage/storagetest/fake.go
starway-agent/requirements.txt
starway-agent/.env.example
starway-agent/core/runtime_config.py
starway-agent/tests/test_runtime_app.py
```

## 目标

- 增加图片大小、数量、像素、未绑定期限、绑定期限、清理间隔、批量和退避配置。
- 增加视觉模型、模型超时、提示词版本、最大结构输出和图片下载限制配置；模型默认 `deepseek-flash`，但不得在节点中硬编码。
- 如现有依赖不足，Go 增加 WebP 解码依赖，Python 增加 Pillow（图片解码库）；先核对后再修改依赖。
- 对象存储增加浏览器内联预览签名和 Python 内部读取签名；与现有附件下载签名使用不同输入/方法，防止误用。
- 内部读取地址默认约 2 分钟，浏览器预览默认约 5 分钟，均限制合理上下界。
- 测试假存储同步实现新接口并能记录调用。
- `.env.example` 只放无密钥示例。

## 测试

- 合法默认值、合法覆盖、非法大小/周期/来源/模型/超时。
- 浏览器签名是 inline 预览，现有附件签名仍是 attachment 下载。
- 内部与浏览器签名使用正确客户端和到期时间。
- 错误信息不包含端点凭据和对象键敏感信息。
- Go 与 Python 全量测试。

## 建议提交

```text
feat: configure AI image storage and vision
```

---

# 任务 3：图片元数据仓储与生命周期原语

完成比例：18.75%。

## 建议文件范围

```text
starway-backend/internal/repository/ai_image_repository.go
starway-backend/internal/repository/ai_image_repository_test.go
```

## 目标

- 创建上传记录并按 `(user_id, upload_request_id)` 实现幂等重放与冲突判断。
- 按用户读取图片，越权与不存在统一为 not found。
- 支持 `ready → delete_pending → deleting → deleted` 合法状态变化。
- 支持未引用图片逻辑删除、墓碑查询和有效绑定时间延期。
- 为后续绑定提供按图片编号排序锁行的事务原语。
- 本任务不访问对象存储，不实现后台扫描领取。

## 测试

- 首次创建、同请求同指纹重放、同请求不同指纹冲突。
- 两个连接并发创建相同请求，只有一个业务结果。
- 所有权隐藏、墓碑保留、重复删除幂等。
- 非法状态迁移、过期图片和 `deleting` 图片不可绑定。
- 数据库时间是到期与状态判断依据，不使用本机时钟决定持久化事实。

## 建议提交

```text
feat: add AI image repository primitives
```

---

# 任务 4：文件校验与图片业务服务

完成比例：25%。

## 建议文件范围

```text
starway-backend/internal/imageinput/validator.go
starway-backend/internal/imageinput/validator_test.go
starway-backend/internal/service/ai_image_service.go
starway-backend/internal/service/ai_image_service_test.go
```

## 目标

- 流式限制上传大小并计算 SHA-256，避免无界读入内存。
- 核对扩展名、声明 MIME、魔数、真实解码格式、宽高、总像素和动画状态。
- 只允许 JPEG、PNG、WebP。
- 生成不可预测、用户隔离的 `ai-images/` 对象键。
- 完成上传、数据库写入、数据库失败补偿删除、重复请求落败方安全清理。
- 完成预览授权与签名业务、未引用图片删除业务。
- 已引用图片删除返回独立冲突；对象缺失或元数据不一致不能静默签名。

## 测试

- 合法三种格式及全部边界值。
- 伪造扩展名/MIME、截断、解码炸弹边界、动画、超尺寸和超像素。
- 数据库失败补偿删除；删除失败保留可被孤儿扫描识别的对象。
- 同请求并发上传不会删除胜出对象。
- 预览和删除的所有权、过期、引用与重复操作。
- 测试不得把真实图片内容写入日志。

## 建议提交

```text
feat: add secure AI image service
```

---

# 任务 5：图片上传、预览与删除 HTTP 接口

完成比例：31.25%。

## 建议文件范围

```text
starway-backend/internal/handler/ai_image.go
starway-backend/internal/handler/ai_image_test.go
starway-backend/internal/router/router.go
starway-backend/internal/router/router_test.go
starway-backend/cmd/server/main.go
```

## 目标

- 增加单图 multipart 上传接口 `POST /api/v1/ai-images`。
- 增加授权预览接口 `GET /api/v1/ai-images/:image_id/preview`。
- 增加未引用图片删除接口 `DELETE /api/v1/ai-images/:image_id`。
- 上传响应区分首次 `201` 与幂等重放 `200`。
- 稳定映射格式非法、请求冲突、未找到、正在使用、已过期和对象存储不可用。
- 路由使用现有严格会话认证与请求日志，不输出 multipart 内容。

## 测试

- 空请求、缺文件、多个文件、过大请求体、非法请求编号。
- 上传首次/重放/冲突状态码和响应结构。
- 跨用户预览与删除统一 404。
- 预览响应不暴露对象键和内部读取地址。
- 路由鉴权与 main 依赖注入测试。

## 建议提交

```text
feat: expose AI image upload APIs
```

---

# 任务 6：主线消息图片绑定、指纹与重试仓储

完成比例：37.5%。

## 建议文件范围

```text
starway-backend/internal/repository/agent_run_repository.go
starway-backend/internal/repository/agent_run_repository_test.go
starway-backend/internal/repository/ai_image_repository.go
starway-backend/internal/repository/ai_image_repository_test.go
starway-backend/internal/model/conversation.go
```

## 目标

- 扩展主线 `CreatePending`：在同一事务中锁定有序图片、创建消息/运行、写引用并延期 7 天。
- 请求指纹纳入文字、记忆模式和顺序完全一致的图片编号。
- 相同请求编号同指纹重放；文字、模式、图片集合或顺序变化均冲突。
- 主动重试复制原消息图片引用并延期，不重新解释客户端传入的新图片。
- 重试为后续视觉分析复用保留原运行/消息来源关系。
- 不允许旁路和复习运行携带图片。

## 测试

- 0～3 张图片、有序保存、重复编号、越权、过期和删除中状态。
- 消息/运行/引用/到期延期的事务回滚。
- 同请求重放与四类指纹冲突。
- 重试复制顺序，不能篡改原图片引用。
- 并发绑定与状态更新不产生重复引用或部分写入。

## 建议提交

```text
feat: bind AI images to main conversation turns
```

---

# 任务 7：主线提问与重试 HTTP 语义接入

完成比例：43.75%。

## 建议文件范围

```text
starway-backend/internal/service/conversation_service.go
starway-backend/internal/service/conversation_service_test.go
starway-backend/internal/handler/conversation.go
starway-backend/internal/handler/conversation_test.go
starway-backend/internal/router/router_test.go
```

## 目标

- 主线提问请求增加 `image_ids`，文字仍必填。
- 服务层校验数量、重复、编号格式与主线模式边界。
- 对外返回安全的有序图片基础元数据，不返回对象键、摘要或签名地址。
- 主动重试不接受客户端重新指定图片。
- 图片相关错误与现有会话错误模型稳定映射。
- 纯文字主线行为完全兼容；旁路和复习接口不变化。

## 测试

- 纯文字回归、合法 1～3 图、图片但无文字、重复与超量。
- 越权、过期、删除中、请求冲突和存储依赖错误映射。
- 主动重试复制图片且不能换图。
- 路由和响应 JSON 不泄露内部字段。

## 建议提交

```text
feat: accept images in main conversation questions
```

---

# 任务 8：Go ↔ Python 图片与视觉事件协议

完成比例：50%。

## 建议文件范围

```text
starway-backend/internal/agentruntime/contract.go
starway-backend/internal/agentruntime/contract_test.go
starway-agent/contracts/agent_runtime.py
starway-agent/tests/test_agent_runtime_contract.py
starway-agent/tests/test_ai_request_schemas.py
```

## 目标

- 在新契约版本中为主线请求增加有序图片描述符。
- 描述符包含编号、顺序、MIME、大小、宽高、SHA-256、短期读取地址和到期时间。
- 旁路与复习模式明确禁止图片描述符。
- 增加 `analyzing_images` 高层进度和 `vision_analysis` 内部 SSE 事件。
- 冻结三状态结构、证据来源、字段数量和 64 KiB 上限。
- Go 与 Python 使用相同枚举和交叉字段规则，严格拒绝未知字段或模式错配。

## 测试

- 双方相同合法夹具都通过，相同非法夹具都拒绝。
- 图片顺序、重复、URL 到期、摘要格式、数值边界。
- 三状态各自必填/禁止字段。
- 旁路和复习携带图片时失败。
- 临时地址不得出现在安全错误文本中。

## 建议提交

Python 子模块：

```text
feat: define vision runtime contract
```

根仓库：

```text
feat: extend agent runtime vision protocol
```

---

# 任务 9：Python 安全下载与结构化初次读图

完成比例：56.25%。

## 建议文件范围

```text
starway-agent/services/vision_image_loader.py
starway-agent/services/vision_analysis_service.py
starway-agent/agent/clients/llm_client.py
starway-agent/agent/prompts/vision.py
starway-agent/agent/schemas.py
starway-agent/tests/test_vision_image_loader.py
starway-agent/tests/test_vision_analysis_service.py
starway-agent/tests/test_llm_client.py
starway-agent/tests/test_vision_prompts.py
```

## 目标

- 下载只允许配置中的对象存储来源，禁止重定向。
- 设置连接、响应头、流式读取和总超时；读取过程中限制总字节数。
- 下载后核对摘要、MIME、格式、尺寸和动画状态。
- 扩展模型客户端，使用户消息支持文字与多张 Base64 图片；系统/助手消息仍为文字。
- 实现初次读图提示词与严格数据模型，禁止解题和隐藏推理输出。
- 明确区分 `explicit_text`、`explicit_marker`、`visual_layout`。
- 非法结构最多修复一次，仍失败则返回稳定协议错误。

## 测试

- 使用本地假 HTTP 服务覆盖允许来源、端口、重定向、超长、截断、超时和摘要不符。
- 合法 JPEG/PNG/WebP 与伪造内容。
- 多图顺序和多模态请求结构。
- 三状态、数组上限、64 KiB、未知字段、区域坐标和证据来源。
- 修复零次/一次/再次失败的调用计数。
- 日志与异常不包含 Base64、临时地址和完整模型原始响应。

## 建议提交

```text
feat: add secure structured image analysis
```

---

# 任务 10：Python 三状态视觉闸门接入现有工作流

完成比例：62.5%。

## 建议文件范围

```text
starway-agent/services/runtime_dependencies.py
starway-agent/services/runtime_stream_service.py
starway-agent/services/runtime_executor.py
starway-agent/agent/runtime_adapter.py
starway-agent/agent/workflow.py
starway-agent/tests/test_runtime_dependencies.py
starway-agent/tests/test_runtime_stream_service.py
starway-agent/tests/test_runtime_executor.py
starway-agent/tests/test_runtime_adapter.py
starway-agent/tests/test_agent_workflow.py
```

## 目标

- 纯文字主线继续走现有工作流，不调用视觉服务。
- 有图片时必须先完成初次读图并发送 `vision_analysis`。
- `sufficient` 把完整分析注入本轮提示上下文，然后进入现有主线工作流。
- `needs_clarification` 与 `needs_reupload` 正常结束，不调用规划、检索、记忆、计算、解题、验证和修正节点。
- 视觉下载、模型和协议技术失败走可重试错误，不伪装成输入不足。
- 本任务不实现分类器或自主 Agent。

## 测试

- 纯文字零视觉调用。
- 三种状态的事件顺序和最终结果。
- 非充分状态对全部下游假依赖的调用次数为零。
- `sufficient` 只调用一次视觉分析，并正确进入现有工作流。
- 客户端取消、超时和模型异常正确清理资源。
- Python 全量测试。

## 建议提交

```text
feat: gate main workflow with vision analysis
```

---

# 任务 11：Go 流式视觉分析持久化与运行结果

完成比例：68.75%。

## 建议文件范围

```text
starway-backend/internal/repository/ai_image_repository.go
starway-backend/internal/repository/ai_image_repository_test.go
starway-backend/internal/service/agent_run_stream_service.go
starway-backend/internal/service/agent_run_stream_service_test.go
starway-backend/internal/handler/agent_run_stream.go
starway-backend/internal/handler/agent_run_stream_test.go
```

## 目标

- 构建 Runtime 请求时生成短期内部读取地址，不持久化该地址。
- 接收 `vision_analysis` 后在 Go 中独立严格校验并先持久化，再允许后续回答事件。
- 保存失败时取消流并返回可重试技术失败。
- `needs_clarification` 与 `needs_reupload` 作为正常运行结果映射到稳定客户端事件和下一步动作。
- 重试按源指纹、模型和提示词版本复用兼容的成功分析；不兼容时重新读图。
- 禁止 Delta 在分析持久化之前发送给客户端。

## 测试

- 正确事件顺序、重复 `vision_analysis`、缺失分析、分析后错误。
- Go 校验拒绝 Python 漏掉的非法结构。
- 持久化失败时下游 Delta 为零。
- 三状态对应的运行、消息和错误字段。
- 兼容重试视觉调用为零；输入或版本变化必须重做。
- 临时地址不进入数据库、日志和外部 SSE。

## 建议提交

```text
feat: persist vision analysis before answer streaming
```

---

# 任务 12：图片澄清与主线继续运行

完成比例：75%。

## 建议文件范围

```text
starway-backend/internal/repository/image_clarification_repository.go
starway-backend/internal/repository/image_clarification_repository_test.go
starway-backend/internal/repository/agent_run_repository.go
starway-backend/internal/repository/agent_run_repository_test.go
starway-backend/internal/service/image_clarification_service.go
starway-backend/internal/service/image_clarification_service_test.go
starway-backend/internal/handler/image_clarification.go
starway-backend/internal/handler/image_clarification_test.go
starway-backend/internal/router/router.go
starway-backend/internal/router/router_test.go
starway-backend/cmd/server/main.go
```

## 目标

- `needs_clarification` 原子创建待处理澄清并结束原运行。
- 增加 `POST /api/v1/image-clarifications/:id/answers`。
- 回答后原子保存答案、解决澄清、创建新主线消息/助手占位/运行并绑定原图和原分析。
- 同一回答请求幂等返回同一继续运行；不同回答或已解决状态返回冲突。
- 同一会话最多一个待处理澄清，同一原问题最多一次澄清。
- 继续运行强制携带原问题、完整视觉分析、澄清问题和回答。
- 前端可复用旁路小窗样式，但后端不复用旁路模式、接口或表。

## 测试

- 创建、授权、幂等、冲突、并发双回答和事务回滚。
- 跨用户统一 404。
- 继续运行的上下文完整性，即使原问题超出普通近期窗口。
- 澄清后仍不充分时要求重传，不创建第二条澄清。
- 原运行保持已完成，不被改回活跃状态。

## 建议提交

```text
feat: continue image questions after clarification
```

---

# 任务 13：历史图片、视觉上下文投影与缓存一致性

完成比例：81.25%。

## 建议文件范围

```text
starway-backend/internal/repository/agent_run_repository.go
starway-backend/internal/repository/agent_run_repository_test.go
starway-backend/internal/service/conversation_service.go
starway-backend/internal/service/conversation_service_test.go
starway-backend/internal/handler/conversation.go
starway-backend/internal/handler/conversation_test.go
starway-backend/internal/cache/context_cache.go
starway-backend/internal/cache/context_cache_test.go
starway-agent/services/runtime_context_repository.py
starway-agent/tests/test_runtime_context_repository.py
starway-agent/agent/nodes/build_prompt_context.py
starway-agent/tests/test_build_prompt_context.py
```

## 目标

- 消息历史返回有序安全元数据和 `availability`，不返回对象键、摘要和签名地址。
- 原图过期后仍返回文字、元数据、视觉分析和回答。
- 当前图片轮使用完整分析；普通近期历史只使用有界精简投影。
- 澄清继续运行强制加载完整原问题与分析，不受普通窗口截断。
- 更老摘要只保留明确条件、关键结论和未解决不确定项。
- 分析创建、澄清创建/解决和图片可用性变化递增上下文版本或使 Redis 缓存失效。
- 不把视觉结果自动转成长期学习记忆。

## 测试

- 有图/无图历史分页、顺序、过期状态与字段泄露检查。
- 完整分析与精简投影在不同上下文位置的选择。
- 澄清强制上下文不被近期窗口裁掉。
- Redis 命中时仍不会返回旧视觉状态。
- PostgreSQL 与 Redis 集成环境中的版本/失效验证。

## 建议提交

Python 子模块：

```text
feat: load bounded visual conversation context
```

根仓库：

```text
feat: expose AI image history and context
```

---

# 任务 14：数据库驱动的图片到期清理

完成比例：87.5%。

## 建议文件范围

```text
starway-backend/internal/repository/ai_image_repository.go
starway-backend/internal/repository/ai_image_repository_test.go
starway-backend/internal/service/ai_image_cleanup_service.go
starway-backend/internal/service/ai_image_cleanup_service_test.go
```

## 目标

- 未绑定 24 小时、最近有效使用 7 天、会话删除后无其他引用 24 小时的规则。
- 预览和查看历史不延期；首次提问、主动重试和澄清继续会延期。
- 使用 `FOR UPDATE SKIP LOCKED` 分批领取，设置数据库清理租约和 `deleting` 状态。
- 事务外幂等删除对象，成功完成墓碑，失败按有上限指数退避重排。
- 活跃运行或仍有效引用的图片不得删除。
- 绑定与清理按图片编号排序锁行，覆盖两种确定交错。
- 进程在删对象后、完成数据库前崩溃时可由租约过期接管。

## 测试

- 全部生命周期边界使用数据库时间或可控时钟，不真实等待。
- 多引用取最晚到期、预览不延期、重试/澄清延期。
- 两个清理工作者不重复领取同一批记录。
- 绑定先获得锁与清理先获得锁两种受控顺序。
- 对象不存在视为幂等成功，MinIO 失败保留可重试记录。
- 聚焦并发测试与对应包竞态检测。

## 建议提交

```text
feat: clean expired AI images safely
```

---

# 任务 15：多实例清理监控与对象孤儿扫描

完成比例：93.75%。

## 建议文件范围

```text
starway-backend/internal/service/orphan_cleanup_service.go
starway-backend/internal/service/orphan_cleanup_service_test.go
starway-backend/internal/service/ai_image_orphan_cleanup_service.go
starway-backend/internal/service/ai_image_orphan_cleanup_service_test.go
starway-backend/cmd/server/ai_image_cleanup_monitor.go
starway-backend/cmd/server/ai_image_cleanup_monitor_test.go
starway-backend/cmd/server/ai_image_cleanup_monitor_redis_integration_test.go
starway-backend/cmd/server/main.go
starway-backend/internal/handler/health.go
starway-backend/internal/handler/health_test.go
```

## 目标

- AI 图片数据库清理使用独立 Redis 租约资源名，不与作业附件清理互相阻塞。
- Redis 不可用时暂停本轮清理，正常业务继续。
- MinIO 不可用时退避，不能提前完成数据库记录。
- 扫描 `ai-images/` 前缀中超过 24 小时且数据库无记录的孤儿对象。
- 孤儿扫描与数据库驱动清理使用不同查询和指标，不做全桶无差别删除。
- 监控响应优雅关闭，退出时释放租约后再关闭 Redis 客户端。
- 健康状态如需暴露，只反映依赖可用性和清理是否暂停，不泄露键名或对象信息。

## 测试

- 单实例周期、两个实例互斥、租约丢失、Redis 断开与恢复。
- 只删除当前测试前缀且满足年龄/无记录条件的对象。
- 同前缀新对象、有数据库记录对象和其他业务对象均保留。
- graceful shutdown（优雅关闭）期间无关闭后使用 Redis、无重复清理。
- 真实 Redis 与 MinIO 集成测试必须显式运行并报告 Skip 数。

## 建议提交

```text
feat: coordinate AI image cleanup across instances
```

---

# 任务 16：端到端验收、文档同步与阶段收口

完成比例：100%。

## 建议文件范围

```text
starway-backend/README.md
starway-backend/.env.test.example
starway-backend/docs/AI图片输入_设计冻结与面试知识.md
starway-backend/docs/AI图片输入_完整执行方案.md
starway-backend/docs/ai_conversations.md
starway-backend/docs/AI图片输入_完成验收报告.md
starway-backend/internal/integration/<AI 图片端到端测试文件>
starway-agent/tests/<AI 图片 Runtime 集成测试文件>
docs/roadmap.md
starway后续计划.txt
```

执行卡片必须先复核实际测试应放在哪个已有包中，不能为了符合路径示例强行创建不符合仓库风格的目录。

## 目标

- 用真实 PostgreSQL、Redis、MinIO 和可控假视觉模型验证完整链路。
- 假模型记录调用次数，证明视觉分析复用、澄清继续和非充分状态不会误入下游。
- 验证对象存储/数据库跨系统失败、补偿、重试和最终一致。
- 验证敏感信息不会进入外部响应、数据库非预期字段和日志。
- 更新 README、AI 会话文档、配置示例、路线状态和完成验收报告。
- 生成后续人工真实模型验收清单，但按用户要求暂不预先固定具体图片和命令。

## 必须执行

### Go

```powershell
go test ./... -count=1
go vet ./...
goose -dir migrations validate
```

显式运行全部 PostgreSQL、Redis、MinIO 集成测试，最终报告必须列出 `PASS/FAIL/SKIP` 数。涉及并发的包执行 `go test -race`；本机不支持时保留未验证项，不得冒充完成。

### Python

```powershell
& ".\.venv\Scripts\python.exe" -m pytest -q
```

显式运行安全下载、多模态模型、三状态闸门和 Runtime 集成用例，并列出跳过项。

### 静态与安全检查

- `git diff --check` 与暂存差异检查。
- 格式化工具只处理本阶段文件，不做全仓机械重写。
- 扫描 `.env`、连接串、访问密钥、临时地址、Base64 和测试图片产物是否误入暂存区。
- 核对所有新增英文环境变量在 `.env.example` 中有无密钥说明。
- 核对旧接口、旁路和复习未被意外扩展为图片输入。

## 阶段完成定义

自动化、真实依赖集成、文档和安全检查全部完成后，可以写成“代码实现和自动化验收完成”。真实 DeepSeek 图片效果测试由用户在后续人工测试阶段执行；在人工用例完成前，验收报告必须把它明确列为待人工验证，不能写成真实视觉效果已经完全验收。

## 建议提交

```text
test: complete AI image input acceptance
```

## 七、任务依赖摘要

```text
任务 0 基线
  ↓
任务 1 数据结构 ───────────────┐
任务 2 配置与存储基础 ────────┤
  ↓                            │
任务 3 图片仓储                │
  ↓                            │
任务 4 图片业务服务            │
  ↓                            │
任务 5 图片 HTTP              │
  ↓                            │
任务 6 消息绑定与重试仓储      │
  ↓                            │
任务 7 主线 HTTP 接入          │
  ↓                            │
任务 8 跨服务协议 ←────────────┘
  ↓
任务 9 Python 安全读图
  ↓
任务 10 Python 三状态闸门
  ↓
任务 11 Go 流式持久化
  ↓
任务 12 澄清继续
  ↓
任务 13 历史与上下文
  ↓
任务 14 数据库清理
  ↓
任务 15 多实例监控与孤儿扫描
  ↓
任务 16 全量验收与文档
```

虽然任务 1 和任务 2 在技术上部分独立，执行仍按编号推进，避免两个仓库同时产生未提交的交叉改动。任务 8 之后的 Go/Python 契约必须同步提交和同步验收，不能只升级一端后继续后续任务。
