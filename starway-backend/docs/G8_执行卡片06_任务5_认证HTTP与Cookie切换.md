# G8 执行卡片 06：任务 5——认证 HTTP、Cookie 与严格路由切换

> 状态：待审查、待执行。只完成任务 5；任务 4 已在执行 worktree 提交为 `a48e70f`。完成并提交后，实现进度为 5/16（31.25%）。这是一轮**不可拆开的上线切换**：登录签发带 `sid` 的令牌、刷新接口与所有受保护路由切到数据库会话认证必须同时完成；不能只交付其中一半。

## 开工闸门和文件范围

确认当前执行分支包含任务 1～4 的提交，且工作区无未说明的覆盖性修改。读取测试数据库配置时不得打印连接串；任务 5 不包含迁移，不运行 `goose up`。只修改下列文件（新增文件标注“新”）：

1. `internal/service/session_login_service.go`（新）、`internal/service/session_login_service_test.go`（新）：登录后生成会话凭据、落库、签发新访问令牌与异常收口。
2. `internal/handler/auth.go`、`internal/handler/auth_test.go`：登录响应和新增刷新处理器的 HTTP 行为。若 Cookie/来源校验放入辅助文件，只能新增 `internal/handler/auth_cookie.go`、`internal/handler/auth_cookie_test.go`（新），不得扩散到通用中间件。
3. `internal/router/router.go`、`internal/router/router_test.go`：公开刷新路由、生产严格认证构造入口和路由测试。
4. `internal/config/config.go`、`internal/config/config_test.go`、`.env.example`：Cookie 模式、允许的来源和刷新窗口配置及其验证；只写示例值，不写真实密钥。
5. `cmd/server/main.go`：装配任务 2～4 的现有组件，生产路径使用严格路由。

不改已执行迁移、任务 2 仓储、任务 3 JWT/中间件、任务 4 刷新业务、课程/AI/Python、README 或无关测试。若确需修改白名单外文件，先交代阻碍、最小改动范围并等用户审查，不自行扩张。任务 6 才做退出、改密码与清 Cookie 接口；任务 7～8 才接入限流。

## 最小阅读与 Token 控制

只读 G8 冻结文档第 3、4、5、10 节；现有 `auth.go` 的登录函数与对应四个登录测试、`auth_service.go` 的 `Login`、任务 2 `CreateSession/RevokeSession` 签名、任务 3 `GenerateForSession/SessionAuth` 签名、任务 4 `Refresh` 的结果和错误、`router.go` 构造函数与认证挂载处、`main.go` 的认证装配段、`config.go` 的 JWT/Redis 配置段和 `.env.example`。不要为本任务重读 5000 行路由测试或全仓搜索；用定位命令读取所需片段。范围外发现只记“路径＋现象＋建议归属任务”，不追查、不顺手修复，不启动子代理。

## 先冻结的接口与安全边界

### 1. 登录建会话

`POST /api/v1/auth/login` 保留现有用户名/密码请求及 `access_token`、`token_type` 成功响应，但改为：验证凭据与启用状态 → 用 `crypto/rand` 分别生成至少 32 字节熵的原始刷新令牌和 CSRF 值 → 只将二者的 SHA-256 摘要交给 `CreateSession`，TTL 固定为首次登录起 **7×24×3600 秒** → 使用返回的用户 ID/会话 ID 调用 `GenerateForSession` → 最后才写 Cookie 和 JSON。不得再调用旧 `Generate(userID, role)`。同账号多次登录产生多条独立会话，不顶号。

原始刷新令牌和 CSRF 值只存在于本次成功响应需要的内存中，不落库、不写日志、不进入 JSON。签发失败发生在建会话之后时，应尽力撤销这条新会话；撤销失败也不得发送任何凭据，且不得伪称已清理成功。使用可控随机源/假依赖测失败顺序；不要因请求上下文已经取消就跳过可行的短超时清理。任务 5 不新建通用登录框架。

### 2. 刷新接口及响应

新增 `POST /api/v1/auth/refresh`，这是**公开路由**（没有访问令牌时也可调用），但不是无认证路由：必须先通过请求来源和 CSRF 校验，再把刷新 Cookie 原文及 CSRF 值交给任务 4 的 `RefreshService.Refresh`。成功时响应体仅有新 `access_token`、`token_type`；通过 `Set-Cookie` 写新的原始刷新令牌。会话绝对到期时间取任务 4 结果，不从刷新时刻重新计算七天。CSRF 值在当前会话内保持不变，不重写数据库哈希。

错误映射至少固定：无效/未知令牌、会话撤销或到期、已撤销的超窗重放 → `401`；用户禁用、CSRF 或来源不符 → `403`；五秒内并发败者 → `409`，**不发送清除或覆盖刷新/CSRF Cookie 的 `Set-Cookie`**；仓储/签发/随机源不可用 → `503`，也不改 Cookie。公开错误消息只能是固定文案，绝不直接输出任务 4 内部错误链或原始凭据。无效/过期 `401` 是否清 Cookie，先在测试矩阵中定为“不额外改 Cookie”，避免晚到响应覆盖其他请求刚写入的新 Cookie；任务 6 再提供主动清除行为。

### 3. Cookie 与 CSRF（跨站请求伪造防护）

正式环境使用同站前端/API（本地前端经代理）。生产刷新 Cookie：`HttpOnly`、`Secure`、`SameSite=Strict`、`Path=/`、不设 `Domain`，名称以 `__Host-` 开头；可读的 CSRF Cookie 保持 `Secure`、`SameSite=Strict`、`Path=/`、不设 `Domain`，但 `HttpOnly=false`。页面将 CSRF Cookie 值写入固定自定义请求头（建议 `X-Starway-CSRF`）；刷新处理器要求头与 Cookie **常量时间相等**，任务 4 服务再以存库摘要验证，不能仅靠双提交相等放行。

登录及刷新都要求请求 `Origin` 与配置的单一允许来源**精确一致**；缺失、`null`、多值、其他协议/主机/端口均拒绝，不执行密码验证、查库或写 Cookie。不要靠任意 `Host`、`Referer` 或 CORS 通配符替代来源验证。注册不设置 Cookie，保留既有接口语义。登录和刷新失败均不得写新的凭据；不要把刷新令牌放入响应体。

配置建议为 `AUTH_PUBLIC_ORIGIN`、`AUTH_COOKIE_MODE=production|local`、`AUTH_REFRESH_CONCURRENCY_WINDOW=5s`。生产模式默认启用且必须使用 HTTPS 来源和上述 `__Host-` 安全 Cookie；缺少/非法来源时启动失败，不静默降级。本地 HTTP 仅在**显式** `local` 模式、且来源主机严格为 `localhost` 或 `127.0.0.1` 时允许，使用不带 `__Host-` 前缀的本地 Cookie 名称且 `Secure=false`；不能让生产模式通过配置关闭 `Secure`。来源只接受纯 origin（协议＋主机＋可选端口），不带路径、查询、片段、用户信息或尾随斜杠。刷新窗口必须为正，默认 5 秒，装配时传入任务 4 服务。`.env.example` 只给说明性占位和本地示例，不保存真实 JWT/数据库/对象存储密钥。

### 4. 一次性路由切换

生产 `main.go` 必须创建会话仓储、登录会话服务、刷新服务和严格认证路由；`/api/v1` 下**所有现有受保护路由**统一使用 `middleware.SessionAuth(tokenManager, sessionRepository)`。旧版无 `sid` 的访问令牌在切换后返回 `401`，用户重新登录；数据库不可用时受保护请求返回 `503`，不得退回仅验签的旧中间件。公开 `/auth/register`、`/auth/login`、`/auth/refresh` 不挂受保护中间件。

现有 `router.go` 有多层历史构造函数，大量旧测试依赖它们。为减少无关改动，可保留旧构造入口供旧测试兼容，新增一个**明确要求会话查询依赖**的生产构造入口，并共用同一套路由注册代码；`main.go` 只能调用新入口。生产入口传入 `nil` 查询依赖必须拒绝启动/构造，绝不悄悄回退旧 `Auth`。不要复制整套路由或再叠一个隐式可选认证分支。新增路由测试明确覆盖生产入口，而非只跑旧入口的既有测试。若实施者有更小且更清晰的单一构造改法，可先交用户审查，但上线不变量不变。

## 先审查的测试矩阵

实施者先展示最终 HTTP 错误码、Cookie 名称/属性、配置字段和测试矩阵，再开始编码。测试以假会话仓储/服务及本地请求为主；任务 1～4 已分别覆盖真实数据库原子性和刷新业务。至少覆盖：

| 场景 | 必须断言 |
| --- | --- |
| 新登录成功；同账号第二次登录 | 两条独立会话；DB 只得摘要；响应只含带 `sid` 的访问令牌；原始刷新/CSRF 仅在各自 Cookie，不在 JSON/日志 |
| 登录密码错误、用户禁用、随机失败、建会话失败、签发失败 | 与既有 `401/403` 语义兼容；任何失败不写凭据；签发失败尽力撤销刚建的会话 |
| 生产与本地 Cookie | 名称、`HttpOnly`、`Secure`、`SameSite=Strict`、`Path=/`、无 `Domain`、原始到期时间；CSRF Cookie 可读、刷新 Cookie 不可读 |
| 来源错误或缺失；配置非法 | `403` 且零密码验证/零刷新服务调用；生产不允许 HTTP 或不安全 Cookie；local 只接受本机 HTTP 来源 |
| 刷新成功 | 请求头＝CSRF Cookie，服务仍会查存库摘要；新刷新 Cookie 写入，访问令牌只在 JSON，不续七天 |
| 缺 CSRF 头/值不等、缺刷新 Cookie | 拒绝，刷新服务零调用；不改 Cookie |
| 五秒并发冲突、数据库/签发不可用 | 分别 `409/503`；无 `Set-Cookie`，旧 Cookie 不被清空；不泄露内部错误 |
| 无效令牌、重放、会话失效、用户禁用 | 按上表 `401/403`，不错误放行；无新 Cookie |
| 生产严格路由：`/me` 与至少一条其他受保护路径 | 新 `sid` 令牌＋有效会话放行；旧令牌 `401`；撤销/到期 `401`；禁用 `403`；查库故障 `503`；所有拒绝不进入处理器 |
| 公开路由与分支隔离 | register/login/refresh 不要求访问令牌；`main.go` 使用严格构造；nil 会话查询不能回退旧认证 |

同时保留既有注册接口行为；旧登录测试应**更新**为新会话语义，不用新增测试掩盖旧测试失败。不要通过跳过、删测或只运行新测试来达成全绿。此轮无需实现退出和改密码；那属于任务 6。

## 执行、审查与报告

完成每个内部子段先跑相关聚焦测试；实现稳定后运行所属 Go 仓库全量测试一次。示例命令如下，正式执行时先核对正则命中本轮用例和所有退出码：

```powershell
go test ./internal/service ./internal/handler ./internal/router ./internal/config -run 'Test.*(SessionLogin|AuthHandler|AuthRefresh|RouterSessionAuth|AuthSessionConfig)' -v -count=1
if ($LASTEXITCODE -ne 0) { throw '任务 5 聚焦测试失败' }
go test ./... -count=1
if ($LASTEXITCODE -ne 0) { throw 'Go 全仓测试失败' }
git diff --check
if ($LASTEXITCODE -ne 0) { throw '差异检查失败' }
```

仅暂存本卡实际修改的明确文件，核对 `git diff --cached --name-only`、`git diff --cached --check` 和暂存差异；提交前让用户审查。尤其检查登录 `sid` 与 Cookie 同时签发、生产路由是否确实换成 `SessionAuth`、任何错误是否漏出原始刷新令牌、`409/503` 是否保留 Cookie、local 模式是否可能误用于生产。无需复制 `.env.test`、不打印任何连接串/密钥、不使用 `git add .`。需要手工端到端测试时只给命令和预期，不在本轮自动更改用户环境；完整双实例验收归任务 16。

切换后原有本地 `.env` 若未设置来源与 Cookie 模式，生产安全默认值会使服务拒绝启动。提交报告须给用户**不含密钥**的本地补充示例，例如 `AUTH_COOKIE_MODE=local`、`AUTH_PUBLIC_ORIGIN=http://localhost:8080`（若前端通过其他本机端口代理访问，应填浏览器实际发送的 `Origin`）；不要替用户改 `.env`，也不能为通过测试而降低生产校验。

报告列出每个修改文件和原因、全部新增导包用途、聚焦及全量测试的**实际命令和结果**、重点审查点、提交号和 `5/16 = 31.25%`。明确说明任务 6 的退出/改密码和任务 7～8 的限流尚未上线。
