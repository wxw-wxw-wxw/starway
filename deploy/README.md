# Starway 本机 Docker 部署

日常只需先启动 Docker Desktop，再在项目根执行 `python deploy/stack.py up`；看到 `READY` 后访问 `http://localhost:8088`。当前机器已经初始化，不重复 `init` 或 `smoke.py --paid`。完整项目导航见 [根 README](../README.md)，原生 `.env`/依赖说明见 [配置核对](../docs/configuration-and-dependencies.md)。

## 目标与当前状态

把前端、Go、正式 Python Runtime、PostgreSQL + pgvector、Redis、MinIO 放进一套独立的本机 Compose 环境。**真实付费模型默认接通**，不是脚本模型，也不会在失败时回退成假答案。模型密钥必须由你提供；启动/健康检查不为了探活自动花钱。

本批以部署层为主，不修改旧迁移、模型能力声明或前端行为。另修复一处被本机 `.env` 遮蔽的导入问题：`agent/workflow.py` 中两处旧存储入口改为调用时导入，正式 Runtime 不再因导入工作流就要求旧 MySQL/Redis 配置；旧接口仍委托原实现。

**2026-10-17 已完成实际镜像构建、空卷迁移、全部容器就绪、只读权限、图片上传/预览、一轮真实模型应用问答，以及保留卷停机恢复。** 详见 [实跑验收报告](VERIFICATION_REPORT.md)。下文操作是通用流程，不代表每次启动都会重复创建账号或付费问答。

这是 **Windows / Linux 上的单机、单副本、本地展示方案**，不是公网生产部署：HTTP、本地 Cookie、端口仅绑定宿主机回环。Docker Desktop 必须使用 Linux containers；Compose 至少 2.30。没有自动安装软件、启用 WSL 或修改防火墙的脚本。

## 1. 开始之前

1. 安装并启动 Docker Desktop，选择 Linux containers，确认 `docker info` 与 `docker compose version` 正常。
2. 确保 Python 3.10+ 可用；本机已有的项目解释器可直接用。
3. 确保 Git 子模块已有源码（`starway-agent/runtime_main.py` 存在）。
4. 确保 8088、19000 未被其他进程占用。**不用停你当前的 8080/8001/5173/5432/6379/9000 服务**。
5. 准备真实模型 API key、模型名和 HTTPS API base。工具不读取原有 `.env`，也不复用原有数据库口令。

## 2. 初始化配置（只做一次）

在项目根目录执行：

```powershell
cd D:/computer/project
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/stack.py init
```

交互输入模型 key（不回显）与模型名。默认 API base 是项目既有的 `https://api.deepseek.com`，默认模型名是项目既有的 `deepseek-flash`；**名称来自本项目配置，不代表供应商已验证你账号可用**。实际模型必须与你的服务商/额度一致。默认值不合适时，在同一个终端先设置非密钥配置，例如：

```powershell
$env:AGENT_RUNTIME_MODEL_BASE_URL = 'https://你的兼容服务地址/v1'
$env:AGENT_RUNTIME_MAIN_MODEL = '你的实际模型名'
# 然后运行 init；API key 仍在隐藏提示中输入。
```

可选沿用当前进程中的 `AGENT_RUNTIME_SIDE_MODEL`、`AGENT_RUNTIME_REVIEW_GENERATION_MODEL`、`AGENT_RUNTIME_REVIEW_EVALUATION_MODEL`、`AGENT_RUNTIME_VISION_MODEL`、`DASHSCOPE_API_KEY`。没有分别设置时五个生成角色使用同一模型名；图片能力取决于你选的模型，不能仅凭配置就宣称支持视觉。未提供 DashScope key 时向量检索/记忆向量补齐不可用，不伪造能力。

初始化会随机生成并隔离保存以下配置，位于 Git 忽略的 `deploy/.local/`：

- Go：应用数据库账号、可写 Redis 账号、仅本桶的对象存储账号、JWT 与内部共享密钥。
- Runtime：只读数据库账号、仅上下文 GET/PING 等必要命令的 Redis 账号、模型 key、内部共享密钥。不给数据库管理员或 MinIO root。数据库授权限定在正式上下文/记忆/复习需要的 14 张表和 users 的 id/status 两列，不授密码散列、认证会话表或未来表的自动读取权限。
- 迁移任务：仅迁移用数据库管理员连接。
- PG/MinIO 初始化：独立随机管理员凭据，用于本次新卷。

配置是**本地明文**而非保险箱：Docker 管理员/本机有权限的人能读文件和容器环境。POSIX 会设目录 700 / 配置 600；Redis ACL 仅含密码哈希，为容器 UID 读取设 644。Windows 的 chmod 不等于设置 NTFS ACL，请将项目目录访问限制在自己的账号，不要同步、截图或发出 `.local`。不要运行并传播 `docker compose config`（不带 `--quiet`）或 `docker inspect` 的环境输出。

拒绝覆盖已有配置，防止随机换口令后旧卷无法登录。更换模型配置只编辑 `.local/runtime.env` 的对应项，然后重新创建 Runtime；**不要用删除配置重跑 init 来做口令轮换**。

## 3. 构建并启动

```powershell
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/stack.py up
```

第一次会安装镜像内依赖、编译 Go/前端和固定版本 MinIO/客户端，耗时与网络/内存有关。Python 为保持现有正式运行时兼容，使用完整的已有 requirements，镜像会比较大；本批不另做依赖裁剪重构。

启动顺序由 Compose 控制：

1. PG 健康后运行原有 goose 迁移及固定 Runtime 只读授权；只针对新容器库 `starway`，不连接宿主机 `starway_test`。
2. MinIO 健康后创建私有桶、关闭匿名访问、创建仅本桶的应用用户。
3. Redis 健康、迁移与桶初始化成功后启动 Go。
4. Go 进程启动后启动 Runtime，避免 Go 与 Runtime 互等健康造成死锁。
5. 最终入口逐项要求 `database/object_storage/redis/agent_runtime=available` 且整体 `ok`，再额外核 Runtime 的数据库、模型装配、工作流、Redis、复习装配。**200 + degraded 不算成功**。

只有看到 `READY` 才进入浏览器联调；失败保持数据与日志，不清卷、不继续刷登录/提问以免重复触发降级限流。

入口：**http://localhost:8088**。必须用 `localhost`，不要改成 `127.0.0.1` 或局域网 IP：Cookie Origin 和对象签名地址按此前者固定。新库没有旧账号与课程；2026-10-18 起公开注册可选择学生或教师，后端验证并保存真实角色。初始化不自动创建账号，不改既有账号角色；管理员仍禁止公开注册。

## 4. 为什么共享网络空间

`web` 容器持有一份 Compose 网络空间；Go、Runtime、MinIO 和桶初始化加入它。文件系统与环境变量仍分别隔离，没有 host network 或 Docker socket 挂载。

| 地址 | 用途 | 宿主机是否暴露 |
| --- | --- | --- |
| `localhost:8088` | Nginx 前端与同源 `/api/` | 仅 127.0.0.1 |
| `localhost:19000` | MinIO 签名下载/预览 | 仅 127.0.0.1 |
| `127.0.0.1:8080` | Go 内部访问 | 不发布 |
| `127.0.0.1:8001` | 鉴权 Runtime 内部接口 | 不发布 |
| `127.0.0.1:19001` | MinIO console | 不发布 |
| `postgres:5432` / `redis:6379` | Compose 网络内依赖 | 不发布 |

这样浏览器与 Runtime 能用**同一个签名主机/端口**下载图片；Runtime→Go 仍走原先允许的明文回环地址，不放宽 SSRF 白名单或内部 API 校验。Nginx 只转发公开 API 和 Go health，`/internal/` 返回 404。SSE 禁缓存/缓冲、保留 Origin，读超时 650 秒覆盖现有主线期限；代理不自动重试写请求。

代价：共享网络空间中的组件不是彼此的网络安全隔离边界；它们同属可信本地应用。单独更新 `web` 或更改网络需整组重建，不能独立水平扩容。需要公网域名/TLS/多副本时，应另做部署方案，不能直接把端口改为 `0.0.0.0`。

## 5. 付费模型与双路径分开看

- 默认真实模型链：主线 legacy、旁路、复习等使用正式 SDK，网页实际操作可能产生费用；后台摘要/学习信息提取等也可能触发模型请求。请在服务商侧设置额度/限额，**本方案没有新增日消费硬上限**。
- 健康检查只证明依赖连接与模型装配，**不证明 key、模型权限、余额或真实生成质量**；不会循环发模型探活。
- 双路径继续默认 `false`、allowlist 为空。开启付费 ≠ 自动关闭 thinking ≠ 编造能力记录。要开启双路径，仍需按现有任务 16 规则核验角色能力、版本和账号白名单，在两端配置后重新验收；本批不自动扩大准入。
- 2026-10-19 用户另行批准本机展示版全账号开启：Go 额外设置 `AGENT_MAIN_DUAL_PATH_ALL_USERS=true`，Python 显式配置五个角色的输出限制与参数；四个文字角色保持 thinking。此项只覆盖已有展示版私有配置，`init` 仍保持安全关闭默认值。Runtime 健康检查在开关开启时还要求 `dual_path.status=available`，不能用 legacy 健康冒充。既有运行保留原路径，新请求按当前准入选择。
- `course_search` 等原有能力限制不因 Docker 自动消失；缺少凭据的向量能力也不伪造成功。

最小真实验收：注册/登录→建会话→发一条极短纯文本问题→观察真实 SSE 成功终帧与权威答案读回。2026-10-17 已完成一轮；服务商账单/物理调用次数未独立测量，不能把“一轮问答”说成“一次模型物理请求”。图片上传与预览已实测；带图模型问答和真实浏览器视觉验收仍未做。

可选装置（不在正常 `up` 中自动运行）：

```powershell
# 仅检查健康，不付费、不创建业务数据：
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/smoke.py
# 显式付费验收，一轮工作流可能发起多个模型物理请求：
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/smoke.py --paid
```

`--paid` 会在独立 Docker 库创建一个合成学生、一条会话/问答和一张极小合成图片，均保留登记；账号口令只保存在 `.local/smoke-account.json`，运行意图在首次准入前保存到 `.local/smoke-run.json`。已有运行登记时会拒绝再次付费执行，必须先人工核对旧结果，不能为重跑而直接删除登记。当前环境已完成这次验收，**不需要再运行 `--paid`**。首次使用网页请注册自己的新账号；这里是新库，不会自动出现原生开发库的账号与历史数据。

## 6. 日常操作、故障和数据安全

```powershell
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/stack.py check
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/stack.py status
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/stack.py logs --service backend
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/stack.py logs --service runtime
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/stack.py down
```

`down` 只停本 Compose 项目，**不加 `--volumes`、不 prune、不停原生服务**；PG/Redis/MinIO 的命名卷保留，下次 `up` 继续使用。不要手工执行 `down -v`，那会销毁新环境中的账号、课程、图片等数据。

故障分类：

- Docker 缺失/未启动：先处理 Docker；工具不自行装软件或修改 WSL。
- 8088/19000 被占：确定进程归属后由你决定，不自动杀进程。
- 构建拉取失败：检查 Docker 网络/代理；所有模型 key 在运行期注入，不需要放进 build args。
- Windows 旧终端：入口会查找按用户安装的 Docker，并只给子进程补上同目录凭据助手的 PATH；不会永久修改系统 PATH。Windows 已有 HTTP/HTTPS 代理会在未显式指定进程代理时被本次 Docker 子进程继承，解决原生构建认证访问未走系统代理的问题；不改 Docker Desktop 全局设置、不传为 build args、不写进镜像。没有可用代理时不会凭空选择第三方镜像源。
- 迁移或初始化失败：看对应 `migrate` / `postgres` / `storage-init` 日志，先备份再修；初始化脚本只在空 PG 卷自动运行，不能假设重启会修复半初始化卷。
- health degraded：分别检查 Redis、桶与 Runtime；不要继续登录/提问把严格兜底限流当正常环境。
- model 装配 available 但请求失败：检查供应商 key、模型名与能力、费用额度；不能靠健康探测判断付费请求成功。

日志只按需展示最近 100 行，Docker 日志轮转 10MiB×3；Nginx 关闭 URL access log，避免签名地址和认证查询参数泄露。**现有业务日志不保证全都无个人数据**，分享前仍应脱敏。工具不删除/移动历史日志。

### Runtime 回答出口诊断与日志查询

Runtime 新增专用 `answer_diagnostic.jsonl`，只记录请求/运行 UUID、请求内序号与耗时、实际回答出口、封闭的阶段结果/决策、固定降级原因，以及双路径冻结主结果中的路径/终态/计量标量。它不记录问题、历史、Pin、OCR、教材片段、模型输入输出、图片或签名地址、异常原文、账号或凭据。它是尽力而为的诊断，不是答案正确性、Go 事务提交或供应商计费凭证。

双路径失败补充 `dual_path_stage`（已登记的角色/阶段/状态事实）和 `dual_path_failure`（固定错误码、最后观察到的阶段、失败操作携带的最多三条安全尝试摘要）。尝试记录只表示 Runtime 调用层已有的结算事实，不是供应商账单；没有记录表示未知，不代表零模型请求。旧日志/协议不变。该诊断补齐的是定位证据，不代表已确定或修复真实请求的业务根因。

Runtime 的 `/app/logs` 使用独立命名卷 `runtime-logs`。新诊断 JSONL 和新 `runtime_app_*.log` 各自按大小轮转、最多保留 7 个归档；旧 `app_*` 文件保留，但不再向旧 sink 双写。该数量上限不是整个卷硬配额，旧文件和人工备份不计入。诊断文件按 10 MiB、通用文件按 Loguru 的 `10 MB` 阈值轮转；部署是否已实测，见[回答出口诊断部署验收记录](ANSWER_DIAGNOSTICS_DEPLOYMENT.md)，不能仅凭源码有挂载就宣称已生效。

经单独批准部署并生成新日志后，可按真实运行 UUID 查询（没有过滤条件会在访问 Docker 前拒绝；同时传入两种编号时按 AND 匹配）：

```powershell
Set-Location 'D:/computer/project'
$env:PYTHONUTF8 = '1'
$env:PYTHONIOENCODING = 'utf-8'
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/inspect_run.py --run-id '<真实运行 UUID>'
```

需要中文阶段时间线和失败摘要时，在同一命令后加 `--format text`（默认仍为 JSON，现有脚本不受影响）。人类视图在宿主渲染已有脱敏记录，不需要重新运行问题或调用模型：

```powershell
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/inspect_run.py --run-id '<真实运行 UUID>' --format text
```

人类视图使用北京时间 `+08:00`、短运行编号和中文角色/阶段；终局展示完整定位编号及本次失败操作的尝试摘要。短编号只用于阅读，不用于关联或查询。`核查阶段结束` 不等于核查通过，`主结果已准备` 不等于 Go 已提交；尝试中的 token 不是整轮总量或供应商账单。扫描/展示截断仍明确提示并返回非零。详见[日志可读性说明](../docs/runtime-log-readability.md)。

控制台新排版在 Runtime 更新后生效；专用 JSONL、通用文件日志的原始诊断消息与 UTC 时间不改写，也不清理历史日志。只更新宿主查询工具即可用人类模式阅读保留窗口内的旧诊断。

查询固定扫描诊断文件，最多 8 个文件、80 MiB、每行 8 KiB、1024 条匹配记录；容器输出最多 900 KiB，宿主读取最多 1 MiB。Docker 查询使用 15 秒总期限覆盖进程退出和输出管道排空；筛选在容器内完成，宿主只收到白名单投影。`complete_scan` 且未命中仅表示“保留窗口内未找到”；`truncated` / `unavailable` 为非零退出，不能据不完整扫描判断运行事实。请求事件自己的 `truncated` 与扫描状态分开，序号冲突会标记 `ambiguous`，不自动拼接。查询不会创建业务运行或调用模型。

备份：正式保留数据后，应另安排 PG 逻辑备份和 MinIO 对象备份，备份文件同样可能含隐私。本批不自动导出你的业务数据，也不宣称已有灾备。

## 7. 验证边界与命令

```powershell
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' -m unittest discover -s deploy -p 'test_*.py' -v
```

离线测试覆盖：配置生成与失败清理/拒绝覆盖、key 原样注入且不打印、凭据隔离、只读 ACL/数据库授权规则、付费默认接通但不绕过双路径、就绪失败关闭、端口冲突、Compose 版本/项目隔离、保留数据停机、SSE 代理规则、公开配置模板等。正式入口导入测试需 Runtime 依赖已安装，在子进程禁止旧数据库/全局 AI 装配、dotenv 读取与网络连接；旧工作流原套件也应按影响回归。这些离线测试不是容器运行证明。

已实跑的项目和各自证据见 [实跑验收报告](VERIFICATION_REPORT.md)。尚未做公网 TLS、真实浏览器整链、带图模型问答、双路径重新准入、供应商账单对账、完整灾备还原或负载压测；不要用本机验收替代这些事项。

技术依据：[Compose 启动顺序](https://docs.docker.com/compose/how-tos/startup-order/)、[Compose 服务与 raw env_file](https://docs.docker.com/reference/compose-file/services/)、[pgvector 官方镜像标签](https://github.com/pgvector/pgvector#docker)、[MinIO 固定源码版本](https://github.com/minio/minio/releases/tag/RELEASE.2025-10-15T17-29-55Z)、[mc 固定源码版本](https://github.com/minio/mc/releases/tag/RELEASE.2025-08-13T08-35-41Z)、[Nginx 反向代理](https://docs.nginx.com/nginx/admin-guide/web-server/reverse-proxy/)。镜像/源码按显式版本固定，没有使用 latest，但尚未生成拉取后镜像 digest 或做漏洞扫描，不宣称供应链已完全审计。
