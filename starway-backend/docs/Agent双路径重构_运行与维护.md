# 双路径 Agent：本地运行、配置与维护

更新：2026-10-16。适用代码基线为任务 17 已提交树；[工程完成报告](Agent双路径重构_工程完成报告.md) 列出真实验证和限制。本文是说明，不是启动、迁移、付费或切换授权。

## 当前启用边界

默认继续 legacy。新 main 路径必须同时满足：

1. Go `AGENT_DUAL_PATH_ENABLED=true`；
2. 用户在 `AGENT_MAIN_DUAL_PATH_TEST_USER_IDS` 的规范、唯一 UUID 集合内；
3. Python 正式请求工厂装配成功，健康为 available；
4. 健康装配版本恰为 `dual-path-main-assembly-v1`，快照仍新鲜。

默认健康周期 30s、探测超时 5s，对应 TTL `2 × interval + timeout = 65s`。远端 checked_at 的未来容差为 1s；实际过期仍按本机 ObservedAt 单调时间计算。核心健康成功不代表新能力就绪。

普通提问省略/auto 在新能力不可用时保持 legacy；显式 concise/deep、通用补问继续以及已按新路径准入的运行不会静默降级。每次 Stream 启动先取持久化选择，之后不随健康或开关重新选路。

## 配置与能力记录

Go 复制 [后端示例](../.env.example) 到本地未跟踪 `.env`；Python 复制 [Runtime 示例](../../starway-agent/.env.example) 到自己的 `.env`。禁止提交实际配置，或将两个不同检出的 `.env` 当作可互换的测试环境。

| 归属 | 配置 / 用途 |
|---|---|
| 两端 | AGENT_RUNTIME_SHARED_SECRET 完全相同；仅内部调用使用 |
| Go | DATABASE_URL 为正确业务库写连接；AGENT_RUNTIME_BASE_URL 指向本次 Python 服务 |
| Python | AGENT_RUNTIME_DATABASE_URL 为同库独立只读角色；AGENT_RUNTIME_REDIS_URL 为只读缓存凭据 |
| Python | AGENT_RUNTIME_MODEL_API_KEY / BASE_URL 及既有 main/vision/review 配置；不与测试假依赖混同 |
| 新路径 | 两端各自的 AGENT_DUAL_PATH_ENABLED；Go 名单；Python 五角色冻结配置 |
| 图片 | 私有桶、短期授权、AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS；observe_image 另需 AGENT_RUNTIME_INTERNAL_API_BASE_URL |

Python 角色前缀是 `AGENT_DUAL_PATH_<ROLE>_`，ROLE 为 CLASSIFIER / SIMPLE_GENERATOR / SOLVER / CHECKER / VISION。

- 公共后缀：MODEL、TIMEOUT_SECONDS、TEMPERATURE、CONTEXT_WINDOW_TOKENS、OUTPUT_RESERVE_TOKENS、OUTPUT_LIMIT_TOKENS、OUTPUT_LIMIT_PARAMETER、RESPONSE_FORMAT_JSON_OBJECT。
- 文字角色另有 THINKING_ENABLED、REASONING_EFFORT；vision 不接受这两个选项。
- 所有角色启用时必须显式配置 OUTPUT_LIMIT_TOKENS 和 OUTPUT_LIMIT_PARAMETER。窗口必须与代码能力记录一致，生成总量不得超过能力上限，预留必须覆盖允许生成总量。
- 文字角色默认 thinking=true、effort=high。2026-10-19 按 [Chat Completions 官方定义](https://api-docs.deepseek.com/api/create-chat-completion/)复核：`max_tokens` 限制整个 completion，reasoning tokens 属于 completion 的分项，因此更新 `deepseek-flash/chat_thinking` 的输出边界记录。其他未知能力仍拒绝启用，显式环境数值不能把未知变已确认；不得自动关 thinking 或注入测试记录让健康变绿。这是文档能力核对，不是实际模型质量验收。

2026-10-19 新增显式全账号范围 `AGENT_MAIN_DUAL_PATH_ALL_USERS=true`（Go，默认 false）。只有总开关开启、请求身份合法且 Runtime 快照新鲜并版本匹配时才准入；false 时保持原 UUID 白名单规则。覆盖后续新注册账号，不改既有运行的持久化选择，不改变认证、角色或业务资源归属校验。
- “usage 是否已含 reasoning”未知只影响保守结算，不能与“输出是否真正有界”未知混为一谈。
- 能力数值是代码内有来源的记录，不是本文对供应商现状的重新认证。需要变更时单独核实、评审；本文不给一份假称真实可用的一键启用配方。

`course_search` 当前生产工厂未注入课程检索依赖，保持受控不可用；不能拿课程描述冒充教材。`observe_image` 已有生产接线，但必须具备当前运行/用户消息/图片目录、Go 访问复查与视觉依赖；没有这些前置条件仍拒绝。脚本模型对这条链的通过不是视觉质量认证。

## 本地启动

先确认你运行的是包含上述提交的检出目录。本轮代码位于 worktree，提交并不会自动合并回另一个主目录；不要用新 Go 配旧 Python 或反过来。

1. 准备本地 PG（项目迁移含 pgvector 相关要求）、Redis 和私有 MinIO/S3 测试/开发桶。开发数据、测试数据库、Redis DB、对象桶分开，禁止把演示命令指向生产。
2. 为 Python 准备独立只读账号；业务库授权由管理员管理，不能照搬测试夹具的临时 schema 授权当生产角色方案。不要用 Go 写账号替代它。
3. 如需迁移，先确认目标 DATABASE_URL；goose 不会替你加载任意 `.env`，必须通过已批准的配置方式提供环境。下面仅展示命令，本文未执行：

```powershell
Set-Location '<检出根>/starway-backend'
if (-not $env:DATABASE_URL) { throw '先确认并提供目标数据库环境变量' }
$env:GOOSE_DRIVER = 'postgres'
$env:GOOSE_MIGRATION_DIR = 'migrations'
$env:GOOSE_DBSTRING = $env:DATABASE_URL
goose validate
goose status
# 只有核准目标与待执行迁移后，才执行 goose up；不为重跑测试执行 Down。
```

4. 先启动 Python，再启动 Go。使用本机已有虚拟环境，不把全局系统 Python 当作等价依赖：

```powershell
# 终端 A：先把两个路径替换为本机实际值，配置保持默认关闭新能力。
Set-Location '<检出根>/starway-agent'
& '<已有虚拟环境>/Scripts/python.exe' -m uvicorn runtime_main:app `
  --host 127.0.0.1 --port 8001 --env-file .env
```

```powershell
# 终端 B
Set-Location '<检出根>/starway-backend'
go run ./cmd/server
```

Go 默认 8080，Python 示例监听 8001；Go `/health` 与 Python 内部 `/internal/v1/health` 的职责不同，内部请求需要认证。缺失可选依赖时可降级，但不能把 HTTP 200 核心健康当新路径可用。

本轮没有实际启动服务、改变真实 `.env` 或开启名单。先本地可复现，云部署后置；未交付 Docker Compose，不宣称“一条命令容器运行”。

## 测试与验收

### 环境矩阵

| 变量 | 验证用途 / 约束 |
|---|---|
| TEST_DATABASE_URL | Go 测试写连接，明确指向 starway_test；写入前有 URL/驱动/实连目标库守卫 |
| TEST_AGENT_RUNTIME_DATABASE_URL | Python 测试只读角色、同一 starway_test；测试所有者只向本轮隔离 schema 授 USAGE/SELECT |
| TEST_REDIS_URL | 跨服务要求驱动最终解析为 DB15；query 覆盖路径也必须核对，不能用 DB0 |
| TEST_OBJECT_STORAGE_* | ENDPOINT、ACCESS_KEY、SECRET_KEY、BUCKET、USE_SSL；私有测试桶，精确清理本轮成功上传对象 |
| TEST_PYTHON_EXECUTABLE | 跨服务 Python 装置使用的已有虚拟环境解释器 |
| AGENT_RUNTIME_TEST_PYTHON | Go 健康/跨语言测试的 Python 解释器 |
| TASK14_PYTHON | 既有任务 14 黄金测试的解释器入口 |

三个解释器变量应指向同一项目环境。实际凭据通过本地未跟踪配置或当前测试进程提供，不能写进本文/脚本参数/日志。不要把 `.env.test.example` 当作已注入的真实测试配置。

仅做普通代码回归时按影响选范围；最终工程验收须确认必需 E2E 真运行。`requireDualPathE2EEnv` 对缺配置会 Skip，因此“go test 退出 0”并不能单独证明跨服务执行。任务 17 的实际执行日志另有非零命中记录。独立可选 PG/Redis Skip 也须与必需 E2E 分开。

```powershell
Set-Location '<检出根>/starway-backend'
$env:TEST_PYTHON_EXECUTABLE = '<已有虚拟环境>/Scripts/python.exe'
$env:AGENT_RUNTIME_TEST_PYTHON = $env:TEST_PYTHON_EXECUTABLE
$env:TASK14_PYTHON = $env:TEST_PYTHON_EXECUTABLE
$env:PYTHONIOENCODING = 'utf-8'
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
$OutputEncoding = [Console]::OutputEncoding

# 上表测试资源和只读角色准备好后再执行；所有路径均应替换。
go test ./cmd/server -run '^(TestDualPathEndToEnd_|TestDualPathE2E)' -count=1 -v -timeout 15m
# 关键日志应出现实际场景 PASS，不能是 SKIP；失败即停止，不继续用后续绿覆盖。
```

需要最终全量时才安排以下命令，不在每次补文档时重复：

```powershell
go test ./... -count=1 -timeout 20m
go vet ./...
go build ./...
# 仅已有可运行 race 环境使用；本机 TSAN error 87/cgo 失败不能算 race 通过。
# go test -race ./internal/service ./internal/handler ./internal/repository -count=1
```

Python 在子模块目录用同一解释器执行 `-m pytest -q -rs`。Go 测试进程的 TEST_* 不等于 Python 单独 pytest 的专用变量；AGENT_RUNTIME_DATABASE_URL、AGENT_RUNTIME_MEMORY_INTEGRATION_URL、AGENT_RUNTIME_VISION_INTEGRATION_URL、AGENT_RUNTIME_REDIS_URL 及跨语言 Redis 阶段须分别按各集成测试准备。不要机械播种或删 Skip 求绿。

每条命令立即保存真实退出码，保留失败过程与唯一日志名；不得只凭摘要中的 passed 推断全命令成功。日常开发用新行为/受影响回归，成组修完后再安排最终全量；纯文档只查链接、字段、示例和敏感信息。

## 诊断与维护

| 现象 | 先核对 | 不要做 |
|---|---|---|
| 核心健康正常但 dual_path_unavailable | 名单、冻结配置与能力、装配版本、新鲜度、正确的服务进程/检出 | 关闭守卫、重放付费请求或自动改思考模式 |
| 健康 Python 黄金子进程失败 | 三个解释器变量、虚拟环境依赖 | 把包失败写成 Go 全量通过 |
| PG 只读预检失败 | 同库、真实 PostgreSQL 角色、连接权限及驱动探测 | 用应用 users 表账号当 PG 角色；回显凭据 |
| run_outcome_unknown | 查运行和历史权威事实 | 立即 Fail/Cancel、再次执行模型或覆盖赢家 |
| trajectory_incomplete | 明确允许降级的步骤存储故障 | 将取消、期限、协议错误全部吞成告警 |
| 中文乱码 | Console、管道和 Python UTF-8 设置，原日志字节 | 改业务断言或用乱码猜固定码 |

收口失败保留安全诊断；任务归属不能清空求“已清理”，迟到结果不进入新行动。共享预算/执行器/SDK 的拥有者按契约关闭，单个失败请求不能关闭其他请求资源。清理数据库、Redis 或对象存储必须按精确归属与单独授权，不清历史 app 日志。
