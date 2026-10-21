# Agent 双路径重构执行卡片 01：任务 0——聚焦基线审查

> 状态：待执行，2026-10-05。
>
> 本卡片只授权任务 0 的限定取证与基线测试，不授权实现任务 1～18。先出第一闸门报告，经确认后运行业务基线测试；第二闸门通过后再制作任务 1 卡片。
>
> 任务 0 不计入实现百分比。当前工程进度仍为 **0/18**，真实模型效果待实现后共同选题验证。

## 一、目标与交付物

回答一个问题：**在保持旁路、复习和图片能力不变的前提下，新主线能够在哪里分步接入？**

只交付以下内容，直接写在回答中，不以临时报告路径代替正文：

1. 两仓库与测试环境基线。
2. 一份短调用关系图、一张复用与改造接点表。
3. 每条实际测试命令、退出码、结果与 Skip 原因。
4. 直接阻碍本阶段的问题，以及任务 1 建议文件白名单。

本轮不写实现方案长文、不设计所有未来接口、不重复验收整个 G6～图片阶段。

## 二、输入与读取纪律

首次完整阅读以下三份文件，后续只回查相关段落：

```text
D:\computer\project\Starway_开发协作与学习规则.md
D:\computer\project\starway-backend\docs\Agent双路径重构_设计冻结与面试知识.md
D:\computer\project\starway-backend\docs\Agent双路径重构_完整执行方案.md
```

用户后续约定优先于旧协作说明：**测试由执行者运行，并逐条向用户汇总命令和响应**。本轮没有业务修改授权。

- 先定位符号，再读该函数及直接依赖；不一次输出整个大型源码或测试文件。
- 不读取旧执行卡片、历史日志、其他工作树和附件，除非当前证据确实不足；扩展前说明具体原因。
- 只跟踪下表接点，不递归追读课程、作业、认证、复习和记忆全部实现。
- 同一事实取证一次后复用；测试失败后只重读失败接点，不反复全文阅读总方案。
- 不启动子代理。日志留仓库外，成功报告不粘贴完整测试输出或完整源码。

路径说明：后端目录属于根 Git 仓库；`starway-agent` 是独立的 Python 子模块，不是两个普通子目录。

## 三、授权与非目标

**源码与文档修改白名单：空。** 不新增生产文件、测试文件或仓库内报告。

允许读取现有代码与脱敏配置、执行只读探针；第一闸门批准后，允许现有测试在 `starway_test` 中写入和清理自身夹具。测试自带的隔离 schema、临时表和子进程行为须事前核对；这不是对开发库或任意数据库结构变更的授权。

禁止：

- 修改或格式化任何源码、测试、迁移、依赖、环境文件与用户笔记。
- `goose up/down/reset`、安装或升级依赖、准备新数据库账号或补授权。
- 付费模型调用、真实模型试题、浏览新型号或重做模型选型。
- 改协议号、接入分类器、构建 Agent 循环、关闭思考模式或改超时/预算。
- 调用 `git add/commit/reset/clean/stash`，切换分支，创建或清理工作树。
- 启动用户业务服务，停止用户 Redis/MinIO，按进程名杀进程。
- `FLUSHDB`、清空桶、按前缀批量删除 schema，或清理无法证明归属的历史产物。

测试若自产日志、缓存或临时资源，记录精确归属后只处理本轮产物；不要清空整个 `logs`、`__pycache__` 或缓存目录。没有安全清理方式时保留并披露。

## 四、开始条件与仓库身份

默认工作目录为 `D:\computer\project`，不自动沿用 Claude 工作树。若执行器实际被隔离在其他工作树，先报告两端路径、分支及差异，等待确认；不复制 `.env`，不搬回文件。

设计时快照仅供对比，不是重置目标：

| 项目 | 设计时快照 |
| --- | --- |
| 根 HEAD | `5bb8e0203aa5cd7332c9cfd300a53e8f0fdcc162` |
| Python HEAD / gitlink | `6a8704607accdfdf218d03ff1ac0eeef9219df6c` |
| 两端内部协议 | `1.4` |

```powershell
Set-Location -LiteralPath "D:\computer\project"
git rev-parse --show-toplevel
git branch --show-current
git rev-parse HEAD
git ls-tree HEAD -- starway-agent
git -c core.quotePath=false status --short --untracked-files=all
git diff --name-only
git diff --cached --name-only
git diff --check
git diff --cached --check

Set-Location -LiteralPath "D:\computer\project\starway-agent"
git rev-parse --show-toplevel
git branch --show-current
git rev-parse HEAD
git -c core.quotePath=false status --short --untracked-files=all
git diff --name-only
git diff --cached --name-only
git diff --check
git diff --cached --check
```

逐条检查退出码。区分“跟踪文件无改动”和“完全无未跟踪文件”；未跟踪设计文档、用户笔记不自动构成阻碍，也不属于本轮产物。HEAD 变化须说明实际差异，不能只因短号不同拒绝，也不能默认为同一基线。

开始与结束时记录下面冻结迁移的文件摘要。若不符，停下报告，不能修改迁移、摘要断言或行尾来造绿：

```powershell
Get-FileHash -Algorithm SHA256 -LiteralPath "D:\computer\project\starway-backend\migrations\20260926000000_create_ai_images.sql"
```

预期 SHA-256：`d0f73c576270b3fe78dbe08b3132938a902ead9c59b70a35d3d17be3a682a91e`。该文件已有精确 LF 规则；本卡不授权全仓行尾整理。

## 五、限定源码接点与核对问题

下表路径分别相对 Python 子模块或后端目录。每行只记录真实符号、签名和一处关键行号，不贴完整实现。

| 接点 | 优先文件 | 必须核对的事实 |
| --- | --- | --- |
| 主线入口与装配 | Python `services/runtime_executor.py`、`services/runtime_dependencies.py` | 主线依赖如何注入；旁路/复习分支在哪；新执行器如何并存而不默认上线 |
| 现有规划与解答 | Python `agent/workflow.py`、`agent/schemas.py` | `QuestionPlan` 与完整草稿职责不同；草稿、确定性/语义核查、一次修正、自由文本回退的真实顺序 |
| 模型接口 | Python `agent/clients/llm_client.py`；上行装配中直接用到的结构化客户端 | 当前参数、返回值、usage（用量）、思考设置、异常、取消与关闭；没有的能力明确写“未暴露” |
| 上下文与预算 | Python `agent/runtime_adapter.py`、`services/memory_context_builder.py`、`services/token_budget.py` | 历史/摘要/Pin/画像/视觉如何进入输入；单次上下文预算与新增累计运行预算的区别 |
| 数学工具与核查 | Python `agent/tools/safe_sympy.py`、`agent/nodes/verify_solution_draft.py` | 可直接包装的调用签名；核查能证明什么、哪些步骤不在确定性覆盖内 |
| 记忆与课程知识检索 | Python `services/memory_search_service.py`、`services/memory_detail_service.py`、`agent/nodes/retrieve_context.py` | 用户过滤、输入/输出、嵌入是否调用模型；现有向量检索是否实际装配，不能假设已有独立课程工具 |
| 图片初读与加载 | Python `services/vision_analysis_service.py`、`services/vision_image_loader.py`；主线入口 | 非充分三态是否在上下文/主线前短路；直接重试复用点；观察工具需复用哪些能力 |
| 协议与流式输出 | Python `contracts/agent_runtime.py`、`services/runtime_stream_service.py`；Go `internal/agentruntime/contract.go` | 版本、主线事件与完成载荷校验；发布正文前的核查与持久化边界 |
| Go 主线状态与持久化 | Go `internal/model/conversation.go`、`internal/service/agent_run_stream_service.go`、`internal/repository/agent_run_repository.go` | 状态、重试来源、成功落库、取消/失败规则及新元数据接点 |
| 图片绑定与专用澄清 | Go `internal/repository/ai_image_repository.go`、`internal/service/image_clarification_service.go` | 原图顺序、有效期、复用来源和一次性澄清边界；不把专用澄清当通用补问 |
| 配置与地址有效期 | Go `internal/config/config.go`；Python `core/runtime_config.py` | 内部签名 TTL、图片存储到期、主线总时限分别是什么；不假定初读签名可供后期工具继续使用 |

旁路/复习只读执行器中入口、依赖与输出分支，必要时查看对应函数签名，不展开其完整业务。

将结论画成最短调用关系，例如“Go 认证/准入 → Runtime → 可选初读闸门 → 现有主线 → Go 落库”。未来分类器、双路径、观察工具标为**待实现接点**，不能画成已上线。

## 六、测试环境预检与第一闸门

使用新的 PowerShell 进程。只从已有配置读取必要值到当前进程，不修改配置、不打印连接串。优先使用已明确授权的测试配置；缺值时请求精确补充，不猜密码、不把 Go 写账号交给 Python。

必需进程变量：

| 变量 | 用途与约束 |
| --- | --- |
| `TEST_DATABASE_URL` | Go 写测试库；已有来源为后端 `.env.test`，不得改用 `DATABASE_URL` |
| `TEST_AGENT_RUNTIME_DATABASE_URL` | Python 只读 `starway_test`；不得直接相信 Python `.env` 的开发库地址 |
| `TEST_PYTHON_EXECUTABLE` | 使用已有 `D:\computer\project\starway-agent\.venv\Scripts\python.exe`，不安装环境 |

读取 `.env.test` 时沿用现有 dotenv 解析或对明确键作唯一性检查；不得把整份配置输出到终端或复制到工作树。连接串预检还需核对端点属于本机已授权测试服务；遇到远端地址先请求确认。

记录 Go、Python、pytest 版本，并限制 Go 隐式下载：

```powershell
$env:GOTOOLCHAIN = "local"
$env:GOPROXY = "off"
$env:GOFLAGS = "-mod=readonly"
$env:TEST_PYTHON_EXECUTABLE = "D:\computer\project\starway-agent\.venv\Scripts\python.exe"
go version
& $env:TEST_PYTHON_EXECUTABLE --version
& $env:TEST_PYTHON_EXECUTABLE -m pytest --version
```

以上设置仅作用于本轮新开的进程，避免自动下载工具链/依赖或改写模块清单。缺工具或缓存依赖时停止提出环境操作，不自动安装。若工具不在 PATH，可使用已核实的本机绝对路径；权限阻碍不得靠切换数据库绕过。

**先复用现有只读守卫，不能仅根据 URL 路径或 `psql` 的结果判定安全：**

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-backend"
go test ./cmd/server -run '^TestAIImageE2EInitGuardProbesLiveDatabases$' -v -count=1
if ($LASTEXITCODE -ne 0) { throw "两端数据库守卫失败，禁止运行写库测试" }
```

还必须检查输出：**目标用例非零命中、PASS、0 Skip**。现有守卫包含连接串预检、pgx 实际目标解析、Go 与 Python 的 `SELECT current_database()`；预期两次实连探测、零写入，两端实际库名均为 `starway_test`。退出码 0 但 Skip 不算通过。

守卫后另用有界只读探针核对：测试库迁移与磁盘一致、主线/图片/记忆所需表存在；Python 账号有必要 SELECT、无对应持久表写权限且非超级用户；不要只凭账号名称判断。缺表/权限则停止，不执行迁移或 GRANT。不得对开发库作“顺便核对”。

检查 Python `tests/conftest.py` 的 Chroma 临时目录隔离、测试中的模型替身，以及 Go 集成夹具归属。现有 Go 仓储测试并非全部独占 schema，也不能并行启动多份全量套件；有其他测试或后台任务在写同一测试库时先协调，不停用户进程。

第一闸门报告只需：两仓库身份、已有改动边界、上述接点表、环境守卫结果、精确测试清单、阻碍和任务 1 白名单草案。**停止等待确认，不运行下节业务测试。**

## 七、第一闸门批准后的基线测试

测试矩阵：现有结构化解答/核查/回退、Runtime 主线/旁路/复习边界、协议校验、上下文与 Pin、图片三态/专用澄清/复用、真实 PostgreSQL 只读权限，以及两仓库全量回归。本轮不新增测试、行为突变或反证脚本。

沿用第六节同一进程变量，将经过实际驱动与库身份验证的只读 DSN 显式传给 Python 测试入口：

```powershell
if ([string]::IsNullOrWhiteSpace($env:TEST_AGENT_RUNTIME_DATABASE_URL)) {
    throw "缺少已验证的 Python 只读测试库配置"
}
$env:AGENT_RUNTIME_DATABASE_URL = $env:TEST_AGENT_RUNTIME_DATABASE_URL
$env:AGENT_RUNTIME_MEMORY_INTEGRATION_URL = $env:TEST_AGENT_RUNTIME_DATABASE_URL
$env:AGENT_RUNTIME_VISION_INTEGRATION_URL = $env:TEST_AGENT_RUNTIME_DATABASE_URL
```

设置后不得再载入开发 `.env` 覆盖它们。PostgreSQL 集成部分会使用临时表并尝试应被拒绝的零行写入；这不授权 Python 写持久业务数据。

### 7.1 Python 聚焦与真实只读 PostgreSQL

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-agent"
& $env:TEST_PYTHON_EXECUTABLE -m pytest -p no:cacheprovider -q -rs tests/test_agent_workflow.py tests/test_workflow_structured_answer.py tests/test_llm_client.py tests/test_runtime_executor.py tests/test_runtime_adapter.py tests/test_runtime_stream_service.py tests/test_agent_runtime_contract.py tests/test_memory_context_builder.py tests/test_token_budget.py tests/test_vision_analysis_service.py
if ($LASTEXITCODE -ne 0) { throw "Python 聚焦基线失败" }

& $env:TEST_PYTHON_EXECUTABLE -m pytest -p no:cacheprovider -q -rs tests/test_runtime_postgres_integration.py
if ($LASTEXITCODE -ne 0) { throw "真实 PostgreSQL 只读基线失败" }
```

两个命令都须非零命中、0 failed；真实 PostgreSQL 命令还必须 **0 skipped**。

### 7.2 Go 聚焦

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-backend"
go test ./internal/agentruntime -count=1
if ($LASTEXITCODE -ne 0) { throw "Go 协议基线失败" }

go test ./internal/service -run '^TestAgentRunStreamService_' -v -count=1
if ($LASTEXITCODE -ne 0) { throw "Go 主线流服务基线失败" }
```

检查实际测试命中，不把 `[no tests to run]` 当作通过。聚焦服务矩阵中的图片/澄清/取消用例只记录证据，不重新设计。

### 7.3 两仓库全量

```powershell
Set-Location -LiteralPath "D:\computer\project\starway-agent"
& $env:TEST_PYTHON_EXECUTABLE -m pytest -p no:cacheprovider -q -rs
if ($LASTEXITCODE -ne 0) { throw "Python 全量基线失败" }

Set-Location -LiteralPath "D:\computer\project\starway-backend"
go test ./... -count=1
if ($LASTEXITCODE -ne 0) { throw "Go 全量基线失败" }
```

串行运行，不同时重复启动套件。测试自身有输出即可保留日志；等待期间简短告知进度，不每隔几秒重复查询或重读代码。

### 7.4 集成与竞态的范围判定

- **必做**：上面的两端真实数据库守卫、Python 只读 PG 集成、聚焦与两仓库全量。环境缺失不能把它们改成可选。
- **已有配置则执行、无配置如实登记**：Redis/MinIO 和既有图片端到端用例随全量收集。只传入已确认的测试 Redis、测试桶及必要 `TEST_OBJECT_STORAGE_*` 值；不从开发配置自动派生、不指向生产桶。配置已提供却连接失败时，按失败停止，不撤掉变量让用例 Skip。
- 跨语言 Redis 预热/三相握手不列为任务 0 必做项；默认 Skip 要给出具体用例与原因，结论只写“本轮未复核”，不得写成通过或阶段最终完成。后续有相关改动的任务再专门闭环。
- 本轮没有并发代码修改，**不要求重跑全仓 `-race`**。不能引用旧记录声称本轮竞态通过，也不为此安装 GCC、改 WSL 或开防火墙。
- 全量里的 `[no test files]` 是无测试包，不是 Skip。测试数只从实际摘要/日志统计，不能把普通 `go test` 的包数换算成用例数。
- 模型只能是假对象或测试本地端点。现有套件若存在可能调用收费端点的路径，先停下提出隔离操作，不偷跑、不通过删除用例规避。

## 八、失败处置与停止条件

任何必做测试失败，停在当前任务：保存完整命令、退出码、失败用例和最短原因链，只定位相关接点。不得继续下一个任务，不改断言、不撤掉已配置集成环境、不宣称“基本全绿”。

- 环境问题：给出具体缺失服务、权限、变量或工具，以及所需最小操作，等授权。
- 真实基线缺陷：提出独立 **任务 0A** 的精确文件、修法与测试，经批准后才改；不能顺手修或混入任务 1。
- 既有无关工作区问题：只登记归属与影响，不替用户整理。若会使基线无法归因，停止说明。
- 相关接点尚无能力不是当前缺陷：例如统一 usage 计量、课程工具包装或后期图片地址续签，登记对应后续任务，不在任务 0补实现。

问题定位连续没有新证据时，停止扩展搜索并汇报，而不是重新审查全仓。成功命令不机械多跑；重试需说明第一次失败原因、环境是否变化，并保留原失败记录。

## 九、第二审查闸门与任务 1 准入

完成后复核第四节两仓库状态和迁移摘要，对照开始时记录逐项说明新增测试产物。不得通过清理用户文件取得“干净”。

报告按以下十项组织，通常控制在约 1500～2500 中文字；失败细节可另补，不粘贴成功日志全文：

1. 实际路径、分支、两个完整 HEAD 与 gitlink。
2. 开始/结束已有改动，哪些测试产物新增，如何证明其归属。
3. 最短主线调用关系图；旁路/复习边界；现有 Planner 的真实职责。
4. 复用表：当前符号及行号、可直接复用能力、需要包装/新增的职责。
5. 模型接口的用量/思考/取消支持事实，不推荐未核实型号。
6. 图片签名 TTL、存储到期、总时限及后期观察风险；只报告，不改配置。
7. 每条测试完整命令、退出码、命中/通过/失败/跳过或包级摘要；逐项 Skip 分类。
8. 重点 review：非充分短路、自由文本回退不可误标新核查成功、Pin 完整性、两类澄清不能混用、Go 写/Python 只读。
9. 当前阻碍与任务 0A（若有）；任务 1 建议精确白名单及每文件用途。任务 1 只做领域类型和决策契约，不预接模型、Go/HTTP 或公共协议。
10. 准入结论与真实进度：任务 0 已完成待审查/受阻；工程 **0/18**；无提交、无付费调用、未开始任务 1。

准入要求：必做测试通过、必需集成无 Skip、工作区未被业务修改、无未解决基线阻碍；可选未复核项明确隔离。用户确认第二闸门后才允许制作下一张卡片，不自动开始任务 1。

**任务 0 没有实现文件，不为凑提交新增仓库内报告或空提交。停止在第二闸门，等待用户审查。**
