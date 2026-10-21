# Starway 本机联调：服务启动与就绪检查

更新：2026-10-16。供所有后续前端执行卡共同引用。**先通过所需依赖检查，再开始浏览器走查；不能在 Redis 降级限流下反复撞接口、换账号/会话或等待很久求绿。**

本说明提供命令，不构成安装软件、创建账号/桶、修改真实配置、迁移、清库、开启双路径或付费模型调用授权。复用现有本机环境，缺权限先说明。

## 1. 固定目录、配置与进程归属

主检出：Go `D:/computer/project/starway-backend`；Python `D:/computer/project/starway-agent`；前端 `D:/computer/project/starway-web`。如在 worktree 联调，明确本次 Go/Python/前端分别用哪棵树和配置，不能混用别的检出 `.env`。

- Go 的 `godotenv.Load()` 从**进程启动工作目录**找 `.env`；终端已有环境变量优先，默认不会被文件覆盖。文件改了不等于已运行进程更新了；核对后在正确目录重启自己的进程。
- Python 下面的启动命令显式给 `--env-file .env`，但它也不能替代对已有进程环境的核对。
- 不默认删除终端变量或覆盖 `.env`。下方少量非秘密进程变量只用于明确的本地启动；若与用户现有环境不一致，先确认。
- 浏览器只访问 Go。MinIO 密钥由 Go 的受控配置加载，**前端走真实上传/预览不需要读取或持有这份密钥**；不能把“前端没有 MinIO 密钥”当作放弃成功路径联调的理由。
- 启动前查看端口和已有实例。发现用户已经运行的服务，应先检查复用条件，不强杀、不再抢端口、不创建第二份数据库/Redis/MinIO 数据目录。

```powershell
Get-NetTCPConnection -State Listen -ErrorAction SilentlyContinue |
    Where-Object { $_.LocalPort -in @(5432,6379,9000,9001,8001,8080,5173) } |
    Select-Object LocalAddress,LocalPort,OwningProcess
```

记录自己启动进程的 PID、启动时间、用途和配置来源（只记路径，不记内容）。后台启动使用隐藏窗口。结束时只停自己明确拥有的进程，不能按端口或 `server.exe` 名称批量杀进程；用户的 Go、Redis、MinIO 等保持原样。

## 2. 先启动基础依赖：PostgreSQL → Redis → MinIO

### PostgreSQL

复用本机已安装服务，先查看实际名称：

```powershell
Get-Service | Where-Object { $_.Name -like '*postgres*' } |
    Select-Object Name,Status
# 若确实未启动，由有权限的操作者使用上面查到的精确服务名：
# Start-Service -Name '<实际 PostgreSQL 服务名>'
```

Go `DATABASE_URL` 与 Python 只读 `AGENT_RUNTIME_DATABASE_URL` 应指向同一个已批准库。测试用 `starway_test`，不自动建立/重建数据库、执行迁移或用 Go 写账号代替 Python 只读账号。5432 监听只是可达线索，最终以 Go 数据库健康和实际权限为准。

### Redis

使用现有 Windows 服务、原启动脚本或已安装的运行方式，不为本任务另装 Redis/WSL/Docker。不切换原数据目录、ACL 或安全策略。已有原生安装时启动形状如下（不是本机真实安装路径）：

```powershell
# 单独终端，填现有安装目录及原配置路径：
& '<Redis安装目录>/redis-server.exe' '<现有redis.conf的绝对路径>'
```

已有 `redis-cli` 且本机不要求认证时，可只读检查：

```powershell
redis-cli -h 127.0.0.1 -p 6379 PING
# 期望 PONG；如要求认证，走原受控凭据方式，不把密码写进命令或日志。
```

Go 的开发地址通常为 `REDIS_URL=redis://127.0.0.1:6379/0`，最终使用已批准配置。集成测试单独使用 DB15/隔离命名空间，不把 DB0/DB15 随意互换；不能 FLUSHDB/FLUSHALL。

**PONG 不等于后端已连接**：Go 可能读了另一份配置、端口/认证不匹配或旧环境变量覆盖。必须继续确认 `/health.dependencies.redis == available`。

### MinIO

先复用已有实例。如需操作者启动已有原生安装，保留**现有数据目录与原有凭据**：

```powershell
# 单独终端；占位路径必须换成已有路径，不能另建空目录冒充原存储：
& '<MinIO安装目录>/minio.exe' server '<现有MinIO数据目录>' `
    --address '127.0.0.1:9000' --console-address '127.0.0.1:9001'
```

9000 是对象 API，9001 是控制台。不要把 Go `OBJECT_STORAGE_ENDPOINT` 配到 9001。只读探测：

```powershell
(Invoke-WebRequest 'http://127.0.0.1:9000/minio/health/live' -TimeoutSec 3).StatusCode
(Invoke-WebRequest 'http://127.0.0.1:9000/minio/health/ready' -TimeoutSec 3).StatusCode
# 两者通常应为 200，但只说明 MinIO 服务就绪。
```

还要由 Go 核验配置的私有桶存在且凭据有权访问。核对键名（**不打印密钥值**）：OBJECT_STORAGE_ENDPOINT / PUBLIC_ENDPOINT、ACCESS_KEY / SECRET_KEY、BUCKET、REGION、USE_SSL / PUBLIC_USE_SSL。现有开发/测试桶按实际配置使用，不擅自创建、改公开或替换桶。

**MinIO 首页能打开、health 返回 200，都不能替代 Go 的 CheckBucket。** 若 Go 对象存储仍不可用，检查端点、HTTP/HTTPS、凭据、桶名及访问权限，而不是盲目重传图片。

## 3. 配置完整 AI 时启动 Python Runtime（普通界面联调可明确不启）

先确认本次模式：

- **基础联调**：认证/会话/图片等真实 Go 功能，要求 PG、Redis、MinIO 可用；Python 可明确未启，但不能声称真实模型生成已验证。
- **完整 AI 联调**：再要求 Python 可用、两端共享密钥匹配、同库只读连接、所需模型配置与图片允许来源齐全。真实调用必须另有费用/模型授权。
- **故障测试**：可专门注入 503/429/依赖失败，但应先建立正常基线；环境意外降级不能当作所有正常路径都测过。

完整 AI 启动形状如下，复用已安装的虚拟环境，不安装新运行时：

```powershell
# 终端 A
Set-Location D:/computer/project/starway-agent
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' `
    -m uvicorn runtime_main:app --host 127.0.0.1 --port 8001 --env-file .env
```

仅加载已批准配置，不输出共享密钥/只读口令/模型 API key。Go `AGENT_RUNTIME_BASE_URL` 指向这次 Runtime（通常 http://127.0.0.1:8001），两端 `AGENT_RUNTIME_SHARED_SECRET` 完全一致；Python 还需同库只读连接和原有模型配置。内部健康 `/internal/v1/health` 需要内部认证，不将其匿名 401 误认为服务没开，也不把共享密钥交给前端。

双路径两端开关与 Go allowlist 保持原批准状态，默认关闭。**Runtime 核心可用不等于双路径工厂可用，更不等于授权付费。** 不为了健康变绿自动关闭 thinking、注入测试能力记录或开启名单。详见 [双路径运行与维护](Agent双路径重构_运行与维护.md)。

## 4. 从正确目录启动 Go

批次 B 的基础测试已有修正启动器：[脚本说明](../../.claude/frontend-batch-b/start_backend_README.md)。它从已授权 `.env` 读取真实 Redis/MinIO 配置，同时保留 `.env.test` 的 starway_test 目标、Redis DB15 和私有测试桶，拒绝缺项/占位配置，不启 Runtime、不付费、不改原文件。可先 `-ValidateOnly`，需要启动时执行脚本，另一终端用 `-CheckHealth`；不能继续沿用缺 REDIS_URL 和占位存储凭据的旧临时命令。通用开发/完整 AI 场景仍使用下方及第三节的明确配置，不把测试启动器的 Runtime disabled 当作完整 AI 环境。

```powershell
# 终端 B：先确认本目录 .env 是本次已批准环境，且端口没有用户实例占用。
Set-Location D:/computer/project/starway-backend
$env:APP_PORT = '8080'
$env:AUTH_COOKIE_MODE = 'local'
$env:AUTH_PUBLIC_ORIGIN = 'http://localhost:5173'
# 仅在本次明确使用无密码本机 Redis DB0 时，可显式设置以下非秘密地址；
# 如原配置有认证/TLS/其他 DB，保持原配置，不能照抄覆盖：
# $env:REDIS_URL = 'redis://127.0.0.1:6379/0'
go run ./cmd/server
```

保持终端打开；其他窗口执行下一节。不要在启动命令后紧接着退出终端，也不要把一次测试夹具启动的临时 server 当成长期后端。

Go 若未启动就先检查固定启动错误（database connection failed / invalid configuration 等），不在网页里不停刷新。不要粘贴完整启动配置或可能含 DSN 的原始日志；只保留安全分类与必要上下文。

## 5. 浏览器走查前的硬性就绪检查

先快速查看：

```powershell
Invoke-RestMethod 'http://localhost:8080/live' -TimeoutSec 3
Invoke-RestMethod 'http://localhost:8080/health' -TimeoutSec 3 |
    ConvertTo-Json -Depth 4
```

`/live=ok` 只表示 Go 活着；`/health` 返回 HTTP 200 也可能 `status=degraded`。按依赖字段判断，不能只读状态码。

执行者在每次真实浏览器联调前运行以下有界检查；它只读取健康接口，**不发登录、提问或模型请求**：

```powershell
# 完整 AI 联调改成 $true；基础联调可为 $false，但报告必须写明 AI 未就绪。
$runtimeRequired = $false
$lastHealth = $null
$servicesReady = $false
for ($attempt = 1; $attempt -le 12; $attempt++) {
    try {
        $lastHealth = Invoke-RestMethod 'http://localhost:8080/health' `
            -TimeoutSec 3 -ErrorAction Stop
        $deps = $lastHealth.dependencies
        $servicesReady = $deps.database -eq 'available' -and `
            $deps.redis -eq 'available' -and `
            $deps.object_storage -eq 'available' -and `
            ((-not $runtimeRequired) -or $deps.agent_runtime -eq 'available')
    } catch { $servicesReady = $false }
    if ($servicesReady) { break }
    if ($attempt -lt 12) { Start-Sleep -Seconds 2 }
}
if ($null -ne $lastHealth) {
    $lastHealth | ConvertTo-Json -Depth 4
}
if (-not $servicesReady) {
    throw '本次所需依赖未就绪：停止正常浏览器验收，先定位环境；禁止继续撞限流。'
}
"REQUIRED_SERVICES_READY runtimeRequired=$runtimeRequired"
```

Go 通常每 30 秒重新探测依赖；已连接服务启动后可给一次有界恢复时间。配置文件变化需要重启自己的 Go，不能无限等后台探测读取新配置。探测期间一直失败就停止，不把循环扩成十几分钟。

基础联调允许 agent_runtime=disabled/unavailable 导致总体 degraded，**但 PG/Redis/MinIO 必须各自 available**。完整 AI 联调还要 Runtime available；双路径额外按装配/名单规则核对，不用核心健康冒充。

## 6. 最后启动前端

```powershell
# 终端 C
Set-Location D:/computer/project/starway-web
npm.cmd run dev
```

浏览器固定打开 **http://localhost:5173**。本机代理到 Go 127.0.0.1:8080；浏览器主机名必须与 AUTH_PUBLIC_ORIGIN 一致，不把 localhost 与 127.0.0.1 混作同一 Origin。端口冲突先辨认实例，不自动换 5174 或关闭来源校验。

## 7. 限流与失败排查：不要用试错消耗额度

- Redis 正常才能正常验证共享限流路径。降级登录主体桶当前容量 2、补充间隔 5 分钟；这不是简单的“固定窗口每 5 分钟 2 次”。登录认证失败也可能已消耗准入额度。
- **AI 新工作限流按用户桶 + 平台总桶，不按会话。** 主线/旁路/复习共用用户额度；换会话不会恢复它。不要把所有 429 一概写成“每次被拒也扣额”，应以实际限流逻辑与响应为准。
- 429 尊重 Retry-After，不循环提交、不换账号或 request_id 绕过，不放宽/停用守卫，不清 Redis 键。环境不就绪先修环境，不靠反复重启来重置本地桶。
- Redis PONG、MinIO ready 都正常但 Go 不可用：先检查运行目录、配置文件路径、终端旧变量、当前监听 PID；再检查 Redis 认证/地址和 MinIO 桶/凭据。不能直接断言是 `.env` 写错，也不能靠端口占用证明 Go 已用正确配置。
- 图片 503：先看 object_storage 是否 available；前端无需自行掌握对象存储密钥。Go 健康通过后仍失败，按实际固定错误码继续调查，不能将所有 503 归为同一原因。
- 只有 Runtime 故障时可继续已就绪的非 AI 页面联调，但这属于明确拆分范围，不代表 AI 正常链路验收通过。

## 8. 每次交付必须记录的最小环境证据

只记录：所用检出/配置文件路径、测试或开发目标名（不含 DSN）、自己拥有/复用的服务、就绪检查时间与上述安全健康 JSON、浏览器 Origin、本轮真实链/脚本链/未验证链。结束记录自己启动的 PID 是否已退出，用户实例未被触碰。

后续执行卡在“真实联调”之前必须引用本说明，明确 runtimeRequired 模式和所需 available 项。没有通过检查就不能开始正常登录/上传/生成走查；故障注入例外单独标注，不能伪装成正常环境。
