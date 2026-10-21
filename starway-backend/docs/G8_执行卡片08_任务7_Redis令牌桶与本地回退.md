# G8 执行卡片 08：任务 7——Redis 令牌桶与本地回退

> 状态：待审查、待执行。只完成任务 7；任务 6 审查通过但应先按既定流程提交。完成并提交后，实现进度为 7/16（43.75%）。本任务只提供多桶原子令牌桶、严格的进程内回退、配置和 `429` 所需的判定基础；任务 8 才把它接入登录、注册、刷新和 AI 路由，并实现可信代理来源 IP 解析。

## 开工闸门和文件范围

开工前确认执行分支已经包含任务 1～6 的提交，工作区干净或只有已说明修改。任务 7 没有迁移，不运行 `goose up`，也不读写 PostgreSQL、MinIO 或 Python 项目。

只允许修改以下文件：

1. `internal/ratelimit/limiter.go`、`internal/ratelimit/limiter_test.go`（新）：公共输入、判定结果、参数校验和降级编排。
2. `internal/ratelimit/local_limiter.go`、`internal/ratelimit/local_limiter_test.go`（新）：进程内原子多桶、可控时钟、容量上限与清理。
3. `internal/ratelimit/redis_limiter.go`、`internal/ratelimit/redis_limiter_test.go`（新）：Redis Lua 原子令牌桶、真实 Redis 集成测试和健康状态通知。
4. `internal/config/config.go`、`internal/config/config_test.go`：增加任务 7 的限流配置、默认值和严格校验。
5. `.env.example`：只增加不含密钥的限流配置示例与中文说明。

若按仓库现有命名风格需要把同一包内测试拆成 `redis_limiter_integration_test.go`，可以增加该文件，但不得扩展到其他目录。不得修改 `cmd/server/main.go`、`internal/router`、`internal/handler`、`internal/middleware`、`internal/health`、现有 Redis 缓存实现、认证服务、AI 业务、迁移、README 或 Python 子模块。不要新增第三方依赖；复用 `github.com/redis/go-redis/v9`。不要使用 `git add .`。

如果现有 Redis 客户端封装无法复用，不要重构 `internal/cache`：任务 7 的 Redis 令牌桶直接接收最小 Redis 执行接口或 `redis.UniversalClient`。客户端创建和生产装配留到任务 8，避免本轮产生两个互相拥有连接池生命周期的组件。

## 最小阅读与 Token 控制

只读取：G8 冻结文档第 6、11、15.2、17、18 节；`internal/config/config.go` 中 `Config`、`Load`、`ValidatedRedis` 的实现风格；`internal/cache/redis_context_cache.go` 的健康状态接口与 Redis 错误收敛方式；`internal/cache/redis_context_cache_test.go` 的 `TEST_REDIS_URL` 集成测试模式；`go.mod` 中现有 Redis 版本。不要重读认证、课程、作业、AI、G7 或全部路由代码，不启动子代理。

范围外发现只记录“文件＋现象＋建议归属任务”，不追查、不顺手修复。编码前先展示最终公共接口、Redis 状态格式、Lua 两阶段伪代码、回退策略和测试矩阵，等待用户审查后再实施。

## 冻结目标与非目标

本任务必须交付：

- 多个桶在一次请求中原子地“全部判断、全部扣减”；任一桶不满足时，所有桶都不得扣减。
- Redis 使用服务端时间，多个 Go 实例共享同一限额，不依赖各实例本机时钟一致。
- Redis 未配置、超时、断开或返回非法结果时，安全切换到更严格的进程内限额，并标记本次判定处于降级状态。
- 进程内回退同样支持多桶原子判定、并发安全、可控时钟、有限内存和明确的拒绝语义。
- 返回稳定的“允许/拒绝、建议等待时间、是否降级”结果，为任务 8 映射 `429 + Retry-After` 提供基础。
- 七组 Redis 正常额度和四组本地降级额度有集中配置、默认值和严格校验。

本任务明确不做：

- 不解析客户端 IP，不信任或读取 `X-Forwarded-For`；这是任务 8。
- 不修改任何 HTTP 路由，不真正返回 `429`，不创建 Gin 中间件；这是任务 8。
- 不决定登录用户名、IP、会话和用户的实际键；任务 8 负责规范化和哈希敏感主体。
- 不实现并发运行数、模型金额或 Token 成本预算；频率限制不等于成本上限。
- 不缓存会话有效性，不让 Redis 成为认证真相来源。
- 不实现课程缓存、分布式锁或后台任务抢占；分别属于任务 12、14、15。

## 建议的公共接口

接口名称可以按 Go 风格微调，但语义必须保持。建议放在 `internal/ratelimit`：

```go
type Bucket struct {
    Key         string
    Capacity    int64
    RefillEvery time.Duration
    Cost        int64
}

type Decision struct {
    Allowed    bool
    RetryAfter time.Duration
    Degraded   bool
}

type Limiter interface {
    Allow(ctx context.Context, buckets ...Bucket) (Decision, error)
}
```

需要一个稳定的参数错误，例如 `ErrInvalidBucket`；调用者配置或编程错误必须返回错误，不能伪装成“额度耗尽”。真实限流拒绝不返回错误，而是 `Allowed=false`。Redis 故障已经由本地回退成功接管时，也不把原始 Redis 错误返回给 HTTP 层：返回本地判定并令 `Degraded=true`，同时通知健康状态。只有本地回退自身无法安全判定时才返回固定、无凭据的不可用错误，而且不得默认放行。

`Decision` 应提供或配套一个把 `RetryAfter` 向上取整为正整数秒的辅助函数。拒绝时最小是 1 秒；允许时为 0。任务 8 使用它写 `Retry-After`，任务 7 本身不依赖 `net/http`。

### Bucket 参数规则

- 每次至少一个桶；桶数量设置小上限，例如不超过 8，防止误用导致 Lua 参数和锁内工作无限增长。
- `Key` 非空、长度有限、只能使用约定的安全 ASCII 字符；不得把用户名、Cookie、访问令牌、刷新令牌、完整 IP 或其他凭据原文放入键。任务 8 应传入规范化后哈希或非敏感稳定编号。
- 同一次请求中 `Key` 必须唯一，禁止同一个桶重复扣减。
- `Capacity > 0`、`RefillEvery > 0`、`Cost > 0` 且 `Cost <= Capacity`。
- 容量和恢复周期设置合理上限，保证 Redis Lua 数值计算不会溢出或丢失到不可接受的精度；非法配置在启动装配前被拒绝。
- 不得在日志、错误文本、指标标签或测试失败消息中输出完整 Redis URL、凭据或敏感键。

## Redis 原子令牌桶

### 1. 时间与状态

Lua 脚本必须使用 Redis `TIME` 作为同一批桶的统一观察时间，不能由 Go 传入 `time.Now()`。每个桶至少保存：

- 当前剩余额度；
- 上次计算额度的 Redis 时间；
- 有限 TTL，避免键永久增长。

内部可以使用定点单位或经过边界验证的数值表示，但必须避免因浮点误差让“刚好恢复一枚额度”的边界忽允许、忽拒绝。TTL 至少覆盖桶从空恢复到满所需时间，并有小幅安全余量；每次成功写状态时刷新 TTL。禁止无 TTL 的限流键。

Redis 键由统一命名空间、模式版本和调用方提供的安全桶键组成，例如 `starway:ratelimit:v1:<bucket-key>`。测试和不同部署必须能使用不同命名空间，不能执行 `FLUSHDB`、扫描或删除不属于本测试命名空间的键。

### 2. Lua 两阶段语义

一次 `Allow` 必须只执行一个原子脚本，逻辑固定为：

1. 用一次 Redis `TIME` 取得观察时间；
2. 读取并校验所有桶状态；缺失桶按“满桶、观察时间为当前时间”处理；
3. 只在内存变量中计算每个桶恢复后的额度；
4. 检查所有桶能否支付各自 `Cost`，并计算所有拒绝桶中最大的等待时间；
5. 任一桶不足：不扣减任何桶，也不写入部分成功状态，返回拒绝与建议等待时间；
6. 全部满足：对所有桶扣减并写回状态、设置 TTL，返回允许；
7. 返回值的数量、类型、范围不符合协议时，按 Redis 判定失败处理，进入本地回退，不得放行。

不得用 Go 循环逐个执行 `GET/SET`，不得用多个不受事务保护的 Redis 命令实现“多桶原子”。脚本缓存可以使用 `redis.NewScript`，由驱动处理 `EVALSHA` 与脚本未加载时回退。

### 3. Retry-After

拒绝等待时间应基于“缺少额度 / 恢复速度”向上取整。多桶拒绝取最大等待时间，确保建议等待后所有桶理论上都具备本次成本。结果不得为负数、零或溢出；异常结果进入安全回退。

## 进程内严格回退

Redis URL 未配置、没有 Redis 执行器、Redis 命令报错、超时、上下文未取消但协议非法时，使用进程内回退。请求上下文本身已经取消或超时时，直接返回上下文错误，不要继续消耗本地额度。

本地实现要求：

1. 一个互斥保护下完成所有桶的读取、恢复、判断和提交，保证同进程多桶原子；不要先逐桶修改再回滚。
2. 接收可注入时钟，单元测试不使用 `Sleep`；生产默认时钟可以是 `time.Now`。
3. 时钟回拨时把负的经过时间视为 0，不能凭空增加额度或产生负等待时间。
4. 拒绝请求不得消耗其他本来有额度的桶。
5. 状态表必须有最大条目数和过期清理。可在请求路径做有上限的机会式清理，不启动后台 goroutine。
6. 达到条目上限且清理后仍无法为新键建状态时，拒绝该请求或返回安全不可用错误；不得随机驱逐活动键后用“新满桶”放行。
7. 不暴露状态 map，不为测试增加生产后门；测试通过同包辅助或只读统计接口验证有界性。

进程内回退只能保证单进程限额。多个 Go 实例各有一份本地状态，合计额度可能按实例数放大；代码注释、健康状态和最终文档必须如实说明，不得把它描述为分布式安全限流。

## 正常额度与降级额度

### Redis 正常模式默认值

| 配置名称 | 容量 | 每恢复 1 次所需时间 |
| --- | ---: | ---: |
| 登录：IP＋规范化用户名 | 5 | 2 分钟 |
| 登录：IP 总量 | 30 | 2 秒 |
| 注册：IP | 30 | 1 分钟 |
| 刷新：设备会话 | 3 | 1 分钟 |
| 刷新：IP 总量 | 60 | 1 秒 |
| 新 AI 工作：用户共享桶 | 3 | 1 分钟 |
| 新 AI 工作：平台总量 | 12 | 5 秒 |

### Redis 故障或未配置时的固定收紧默认值

| 回退作用域 | 容量 | 每恢复 1 次所需时间 |
| --- | ---: | ---: |
| 登录：IP＋规范化用户名 | 2 | 5 分钟 |
| 注册：IP | 5 | 10 分钟 |
| 刷新：设备会话 | 2 | 5 分钟 |
| 新 AI 工作：用户共享桶 | 1 | 5 分钟 |

回退模式不声称能保证“登录 IP 总量、刷新 IP 总量、AI 全平台”三个跨实例总桶。任务 8 在 Redis 不可用时只应用上表四个可诚实保证的进程内作用域，不要伪造全局保证。

## 配置设计

在 `Config` 中增加集中限流配置，并提供 `ValidatedRateLimit()`。建议验证后的结构包含：命名空间、本地最大条目数、七组正常策略和四组降级策略。策略使用 `{Capacity int64, RefillEvery time.Duration}`，避免调用点散落魔法数字。

建议环境变量如下；若实现者为了遵循现有配置命名风格做等价微调，必须在审查闸门先展示：

```dotenv
RATE_LIMIT_NAMESPACE=starway:ratelimit:v1
RATE_LIMIT_LOCAL_MAX_ENTRIES=10000

RATE_LIMIT_LOGIN_PRINCIPAL_CAPACITY=5
RATE_LIMIT_LOGIN_PRINCIPAL_REFILL_EVERY=2m
RATE_LIMIT_LOGIN_IP_CAPACITY=30
RATE_LIMIT_LOGIN_IP_REFILL_EVERY=2s
RATE_LIMIT_REGISTER_IP_CAPACITY=30
RATE_LIMIT_REGISTER_IP_REFILL_EVERY=1m
RATE_LIMIT_REFRESH_SESSION_CAPACITY=3
RATE_LIMIT_REFRESH_SESSION_REFILL_EVERY=1m
RATE_LIMIT_REFRESH_IP_CAPACITY=60
RATE_LIMIT_REFRESH_IP_REFILL_EVERY=1s
RATE_LIMIT_AI_USER_CAPACITY=3
RATE_LIMIT_AI_USER_REFILL_EVERY=1m
RATE_LIMIT_AI_GLOBAL_CAPACITY=12
RATE_LIMIT_AI_GLOBAL_REFILL_EVERY=5s
```

四组降级策略先作为经过审查的安全默认值集中定义在验证后配置中，不额外开放环境变量，避免运维把降级额度调得比正常额度更宽。如果实现者认为必须可配置，应先展示并证明每组降级策略都不宽于对应正常策略，再等待用户确认。

配置校验至少包括：命名空间非空且字符/长度安全；最大条目数有合理上下界；容量和恢复周期为正且有上限；环境变量非法时返回不含秘密的明确错误。`REDIS_URL` 仍由现有 `ValidatedRedis()` 负责，本任务不要复制 Redis URL 解析逻辑。Redis 未配置不是限流配置错误，而是运行时选择本地回退。

`.env.example` 只写无密钥默认值和中文注释，并说明：同一环境的多个实例必须使用相同命名空间；测试、开发和生产应隔离 Redis 数据库或命名空间。

## 健康状态与错误边界

令牌桶组件只依赖最小健康上报接口，例如：

```go
type RedisStatusReporter interface {
    MarkAvailable()
    MarkUnavailable()
}
```

名称应与现有实现兼容，但不要为了复用而修改 `internal/health`。真实 Redis 脚本成功才标记 available；连接、超时或协议错误标记 unavailable。本地回退被使用时 `Decision.Degraded=true`。Redis 正常返回“额度不足”是业务拒绝，不是依赖故障，仍应标记 available。

任务 8 负责把该状态接到现有 `/health` 的 Redis 依赖，并负责日志。任务 7 不记录每次拒绝或每次 Redis 故障，避免敏感键泄露和日志风暴。

## 先审查的测试矩阵

实施者必须先展示公共接口、Lua 输入输出协议、Redis 键/TTL、配置结构和下列测试矩阵，等用户确认后再编码。

### 参数与配置测试

| 场景 | 必须断言 |
| --- | --- |
| 默认配置 | 七组正常额度、四组降级额度、命名空间和本地容量与冻结值一致 |
| 合法覆盖 | 容量和周期解析正确，不影响现有 Redis/记忆配置 |
| 非法容量、周期、命名空间、条目上限 | `ValidatedRateLimit` 返回固定配置错误，不包含 Redis URL 或凭据 |
| Redis 未配置 | 限流配置仍可验证，运行时允许进入本地回退 |
| 非法 Bucket | 空列表、重复键、非法字符、超长键、零/负数、成本大于容量均在访问状态前拒绝 |
| 等待秒数 | 向上取整、拒绝最小 1 秒、允许为 0、不会溢出 |

### 本地回退单元测试

| 场景 | 必须断言 |
| --- | --- |
| 初始突发与恢复 | 可连续通过到容量，用假时钟推进到边界后按恢复速度增加 |
| 多桶全通过 | 一次调用同时扣减所有桶 |
| 任一桶拒绝 | 所有桶都不扣减；等待时间取最大值 |
| 并发同键 | 大量 goroutine 下成功数不超过容量，无数据竞争 |
| 时钟回拨 | 不增加额度、不产生负等待时间 |
| 条目过期 | 只清理已安全过期状态，不错误重置活动桶 |
| 达到最大条目数 | 新键不因满桶初始化而放行；状态表保持有界 |
| 上下文取消 | 不消费本地额度，返回上下文错误 |

### Redis 单元与真实集成测试

| 场景 | 必须断言 |
| --- | --- |
| 两个独立 limiter/客户端 | 使用同一命名空间和桶键共享容量，证明不是进程内计数 |
| 多桶原子允许 | 两个桶都满足时一起扣减 |
| 第二桶拒绝 | 第一桶额度不被消耗；等待时间正确 |
| 恢复边界 | Redis 时间推进后在边界正确恢复，不依赖 Go 本机时间 |
| TTL | 状态键有正 TTL，且不会永久保存 |
| Redis 正常拒绝 | `Allowed=false`、`Degraded=false`、健康标记 available |
| 客户端关闭/命令失败 | 使用严格本地额度，`Degraded=true`、健康标记 unavailable，不把连接错误暴露给调用者 |
| Redis 返回非法协议 | 不 panic、不放行，进入本地回退 |
| Redis 恢复 | 后续脚本成功重新使用共享桶并标记 available；不要把本地额度合并进 Redis 或声称两者强一致 |

真实集成测试使用 `TEST_REDIS_URL`；未设置时可以明确 `Skip`，但任务提交前若本机 Redis 已启动，必须显式设置并跑通。测试使用每次随机的专属命名空间，结束时只删除该命名空间下已知键，不使用 `FLUSHDB`、`KEYS *` 或影响用户现有缓存的命令。

### 降级编排测试

| 场景 | 必须断言 |
| --- | --- |
| Redis 未配置 | 从第一次请求开始走本地收紧额度，`Degraded=true` |
| Redis 成功 | 只使用 Redis 正常额度，不额外扣本地额度 |
| Redis 失败 | 同一次请求立即按本地额度重新判定；不能因 Redis 错误放行 |
| Redis 在原子脚本结果不确定时断开 | 按本地规则判定；承认可能出现额外扣额，但业务层不得重复创建，任务 8 文档记录该边界 |
| Redis 恢复 | 下一次成功请求回到 Redis，共享额度继续生效 |

## 实施与审查顺序

1. 只读核对任务 6 已提交、`go.mod` 已有 go-redis、配置和 Redis 集成测试风格。
2. 展示接口、Lua 协议、配置、TTL 计算、内存上限和测试矩阵，等待审查。
3. 先写纯参数校验和本地回退测试，再实现本地限流器。
4. 写 Redis 脚本的协议测试与真实集成测试，再实现 Redis 限流器。
5. 实现“Redis 优先、失败转严格本地”的编排和健康通知测试。
6. 最后增加配置与 `.env.example`，不接入生产路由。
7. 运行聚焦、真实 Redis、全仓、静态与差异检查；只暂存白名单文件，等待用户审查后提交。

## 执行命令、审查与提交

本任务不需要 PostgreSQL。若执行全仓测试仍包含 PostgreSQL 集成测试，按项目既有方式只把 `.env.test` 的 `TEST_DATABASE_URL` 注入当前进程，不打印连接串、不复制环境文件。

至少执行：

```powershell
go test ./internal/ratelimit ./internal/config -run '^(TestRateLimit|TestLocalTokenBucket|TestRedisTokenBucket)' -v -count=1
if ($LASTEXITCODE -ne 0) { throw '任务 7 聚焦测试失败' }

$env:TEST_REDIS_URL = $env:REDIS_URL
go test ./internal/ratelimit -run '^TestRedisTokenBucket_Integration' -v -count=1
if ($LASTEXITCODE -ne 0) { throw '任务 7 真实 Redis 集成测试失败' }

go test ./... -count=1
if ($LASTEXITCODE -ne 0) { throw 'Go 全仓测试失败' }

go vet ./internal/ratelimit ./internal/config
if ($LASTEXITCODE -ne 0) { throw '任务 7 静态检查失败' }

git diff --check
if ($LASTEXITCODE -ne 0) { throw '差异检查失败' }
```

实施者必须确认聚焦正则确实命中本轮所有顶层测试，不能把 `[no tests to run]` 或集成测试 `SKIP` 当作完成。若 `REDIS_URL` 未在当前窗口配置，应从项目现有 `.env` 安全读取并只赋给进程变量，不得打印值；Redis 未启动就停在任务 7，不跳过真实集成测试提交。

若本机已有可用 C 编译器，再执行：

```powershell
go test -race ./internal/ratelimit -count=1
```

若缺少 C 编译器，本轮不临时安装，报告为任务 16 的人工验收项；普通并发测试仍必须执行。

只暂存本卡白名单文件，逐项检查：

```powershell
git diff --cached --name-only
git diff --cached --check
git diff --cached --stat
```

提交前等待用户审查完整暂存差异。重点人工审查：Lua 是否一次处理全部桶；第二个桶拒绝时第一个桶是否真的未扣减；是否使用 Redis 时间；键是否有 TTL；Redis 故障是否严格本地回退而非放行；本地 map 是否有界；是否错误声称本地回退能保证跨实例全局额度；是否提前接入了任何路由；错误或日志是否泄露键与 Redis 凭据。

任务报告必须列出修改文件与原因、新增导包及用途、Lua 状态格式与原子性说明、正常/降级额度、聚焦/真实 Redis/全仓/竞态测试的实际命令与结果、暂存审查结论、提交号及 `7/16 = 43.75%`。明确说明：任务 8 完成前，限流组件尚未对任何线上接口生效。
