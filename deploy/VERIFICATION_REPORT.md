# Docker 部署实跑验收报告

日期：2026-10-17。结论：**本机容器部署与最小真实应用链已通过，服务保留运行；未暂存、未提交、未推送。**

入口：http://localhost:8088 。这是独立新库，首次使用请注册自己的账号，原生开发库数据没有被迁入或改动。

## 1. 环境与实际启动

- Docker Desktop 4.95.0，Engine 29.8.2，Compose v5.6.0，context `desktop-linux`，服务端 `linux/amd64`。
- 4 类 Dockerfile（Go/迁移、前端、正式 Runtime、MinIO/初始化）实际构建成功，Compose 的 8 个服务已创建。
- PG 空卷上完整执行既有迁移与 Runtime 只读授权；桶初始化完成。`migrate` / `storage-init` 最终均为 `Exited (0)`，不是失败或漏启动。
- 其余 6 个常驻服务均 `healthy`；Go 综合状态 `ok`，database / object_storage / redis / agent_runtime 全 `available`；Runtime 单独就绪检查也通过。
- 真实 `docker compose config --quiet` 退出码 0，未打印模型/数据库密钥。
- 只发布 `127.0.0.1:8088` 和 `127.0.0.1:19000`。PG/Redis 的 `5432/tcp` / `6379/tcp` 只是镜像内部端口，不是宿主机端口映射。

## 2. 实际权限，不只检查授权脚本文本

在正式 Runtime 容器使用它自己的环境凭据执行，退出码 0：

- 实连库 `starway`、账号 `starway_reader`、`default_transaction_read_only=on`。
- messages 可 SELECT，不可 INSERT。
- auth_sessions 不可 SELECT；users.password_hash 不可 SELECT；users.id/status 可读。
- Redis PING 与授权上下文前缀 GET 成功。
- Redis SET 被 `NoPermissionError` 拒绝；其他命名空间 GET 同样拒绝。探针使用随机自有键，若错误允许写也仅 1 秒 TTL；本轮实际未写入。

证据：本机 `.claude/docker-deployment-20261017/permissions.log`。

## 3. 真实付费应用验收

真实 HTTP → Nginx → Go 鉴权/仓储 → 正式 Python Runtime → 用户配置的真实模型服务，没有脚本模型或响应替身。`deploy/smoke.py --paid` 退出码 0。

8 个检查通过：合成学生注册；登录且 refresh Cookie 的 HttpOnly 属性存在；鉴权 me；真实图片上传；签名预览实际字节与上传 PNG 一致且 CORS 响应匹配前端 Origin；真实问答 SSE 完成；读回权威运行/助手答案与 SSE 一致；CSRF 退出成功。

SSE 完整读到 EOF：started=1、progress=2、delta=1、completed=1，无 error、重复终帧或终帧后事件。本次是纯文本问答，未做带图模型推理。

保留的本轮合成数据：

| 对象 | ID |
| --- | --- |
| 学生 | `ffa82343-d391-4dcc-bfed-02b33ee5fb4d` |
| 会话 | `2b2fb771-42da-4c50-97ff-edffe64d0e0a` |
| 请求 | `49990fd1-9b5d-4c4a-9b3d-6160c2bd885a` |
| 运行 | `37898062-d020-43c0-824b-0b64634c0649` |
| 图片 | `c7aab698-ba6b-435a-afb6-4cb8377c8c6e` |

账号口令只存于 Git 忽略的 `deploy/.local/smoke-account.json`，不复制到本报告。运行意图在准入前持久登记，已存在登记就不允许再启动另一轮付费验收；没有自动重试或自动删登记。

**这里只证明一轮真实工作流成功，不等于一次模型物理调用。** 物理调用数、供应商 usage/费用未独立对账；应用后台摘要/提取也可能调用模型，不宣称费用精确统计。后续恢复核对没有主动新建问答。

## 4. 停机与恢复

只对 `starway-local` 执行不带 `--volumes` 的 down，再 up；没有 prune、重建卷、旋转口令或停止原生服务。

- down 退出码 0；最终恢复 up 退出码 0，所有常驻依赖再次 healthy。
- 重启前后同一运行 completed、助手消息 completed、合成用户数 1，正文 SHA-256 完全相同：`c9b0dfd4b4e7322de252865184f7a157c8f9877fd147f30df93d55eeca58cebc`。
- 额外 HTTP 恢复检查 9 项通过：4 个 SPA 路由、实际构建的 JS 资源、公开 internal 路由 404、原图片预览字节仍一致、原 completed 运行可读、再次登录后正常退出。无新问答。

这些是实际 HTTP/存储验收，不是真实浏览器 DOM/交互验收。

## 5. 构建中发现并修复的问题

1. 首次构建访问 `auth.docker.io` 直连超时，退出码 1。宿主机现有代理访问同端点 HTTP 200、直连失败；只为本次 Docker 子进程继承用户已有代理后构建成功。入口已实现 Windows 系统代理继承，保留显式进程代理优先级，不修改全局代理、不换镜像源、不传入 build args。
2. 保留卷重启第一次 up 找不到 `docker-credential-desktop`，退出码 1：旧终端未继承新安装 PATH，备用绝对路径只能找到主程序，找不到其同目录助手。修复为仅对子进程补 Docker bin 路径，新增离线测试；再次 up 成功。不禁用凭据存储、不复制认证令牌。
3. 延续首次离线交付的正式入口修复：旧 MySQL/Redis 依赖延迟到旧接口调用时导入，不把本机 `.env` 装进镜像。实际 Runtime 已从干净镜像启动成功。

失败日志全部保留，没有把首次失败改写为通过。

## 6. 测试分账与证据

- 本次部署入口/代理/凭据助手路径/防重复付费/SSE 装置离线套件在最终文件上复核：**31 tests，退出码 0**。日志 `final_offline.log`。
- 生产修复的 4 个受影响 Python 模块，先前在当前 `agent/workflow.py` 字节上 226 passed；本次该文件未再变动，不重复冒充新一次全量运行。
- 前端在真实镜像构建中执行 typecheck + Vite build；Go server / goose / MinIO / mc 在真实镜像中编译；Runtime requirements 在真实 Linux 镜像安装成功。
- 未跑无关 Go/Python/前端全量，未将历史结果冒充本轮全量或 race。
- 本机证据目录：`.claude/docker-deployment-20261017/`。包括首次网络失败日志、成功启动日志、smoke 日志、权限日志、重启失败及恢复日志、重启前后 JSON 与 HTTP 恢复日志；日志未纳入 Git 暂存。
- 对 31 个部署源文件/本轮日志等检查范围，使用本次真实配置中的秘密值（仅在扫描进程内读取）逐项匹配：命中 0；阳性控制 HIT、阴性控制 CLEAN。范围不包含故意保存配置的 `.local`，也不等于对全项目历史日志做完所有凭据模式审计。`.local` 配置、合成账号口令与运行登记均实际命中 Git 忽略规则。

## 7. 未证明项与安全边界

未验：真实浏览器整链、带图模型问答、双路径重新准入、完整课程/复习全场链、公网 TLS、多副本、压测、完整备份还原、供应商账单精确对账和镜像漏洞扫描。现有双路径 false / allowlist 空保持，不能因开启付费而伪造能力或扩大权限。

模型凭据只在运行期配置中，前端不持有；本地 `.local` 是明文配置而非保险箱。本机有权限的用户/Docker 管理员仍可读取，不能上传或分享。已有原生服务、开发库、历史日志和无关工作树改动未清理。

Git：根 HEAD `60b3050`，子模块 HEAD / gitlink `ee29a0e449a466c973bf1677248be0a7b987043d`，未更新 gitlink、未暂存/提交/推送。Docker 服务保留运行，供用户访问。
