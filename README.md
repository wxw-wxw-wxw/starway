# Starway 个性化学习平台

面向学生与教师的桌面 Web 项目：课程、课时与学习进度，作业提交/附件/评分发布，AI 文字与图片提问、旁路追问、固定上下文、学习画像/记录、复习中心与账号安全。

前端为 Vue 3 + TypeScript；Go 负责公开 API、认证、权限与权威持久化；Python Runtime 负责模型、工具和受预算约束的工作流。PostgreSQL 是业务事实来源，Redis 提供缓存/限流/租约，MinIO 保存私有图片与附件。

## 从哪里读起

| 场景 | 实现与验证 |
| --- | --- |
| 课程列表遇到高并发访问 | [列表回源与缓存](starway-backend/internal/service/published_course_list.go) · [UUID 布隆过滤器](starway-backend/internal/service/course_uuid_bloom.go) · [分页](starway-backend/internal/service/published_course_pagination.go) |
| 学生向 Polaris 提问 | [前端](starway-web/src/) · [Go 与 Python 通信协议](docs/api/agent-contract.md) · [双路径路由评测](docs/evals/03-routing.md) |
| 解题草稿存在错误或缺少条件 | [Agent 循环](starway-agent/agent/dual_path/agent_loop.py) · [Checker 核查与修正评测](docs/evals/05-checker-revision.md) · [全部评测报告](docs/evals/) |

## 首次运行

使用 Docker Desktop（Linux 容器）、Compose 2.30+ 和 Python 3.10+。一次克隆即可获取 Vue 前端、Go API 和 Python Runtime。后两者仍独立运行。

```powershell
git clone https://github.com/wxw-wxw-wxw/starway.git
cd starway
python deploy/stack.py init
python deploy/stack.py up
python deploy/stack.py check
```

首次运行时按[部署指南](deploy/README.md)准备模型密钥并通过交互提示输入。实际提问可能产生模型费用。已有配置时跳过 `init`，从项目根目录执行 `up` 和 `check`。看到 `READY` 后打开 **http://localhost:8088**。

这是独立的新 Docker 数据库 `starway`，**不会导入原生 `starway_test` 的账号/课程**。网页可选择学生或教师自行注册；后端仅允许这两种角色，管理员不开放公开注册，也不能通过登录入口切换权限。访问固定用 `localhost`，不要换成 `127.0.0.1`，否则 Cookie/签名来源可能不一致。

### 检查、日志与停止

```powershell
python deploy/stack.py status
python deploy/stack.py logs --service backend
python deploy/stack.py logs --service runtime
python deploy/stack.py logs --service web
python deploy/stack.py down
```

`up` 会利用构建缓存检查/构建镜像并启动整套服务；`check` 不生成问答、不产生模型费用。`down` 停本套服务但保留数据卷，下次 `up` 可继续使用。

登录后侧栏「系统状态」可手动读取健康快照，也可直接访问 `http://localhost:8088/health`。原始日志只在本机终端查看，网页不提供下载；日志可能含业务内容，分享前请脱敏。

**不要执行 `down -v`、清卷或 Docker prune 来“修复启动”**；不要删除 `deploy/.local/` 后重新初始化，旧卷口令会不匹配。普通重启不需要迁移宿主机数据库。`web` 共享网络空间，更新它时应通过完整的 `stack.py up`，不要只手工重建单个依赖容器。

### 模型费用与健康

真实付费模型默认接通，页面提问/复习及相关后台处理可能产生费用；请在供应商侧设额度。已完成的一轮真实文本问答不代表读图质量、所有复习链路或模型账单已验收。

双路径是独立开关：公开原生模板仍采用关闭的安全默认值；本机展示环境已显式开启并允许所有已认证用户。新克隆不会携带本机 `deploy/.local/` 配置，启用须按运行维护说明核对 Go 和 Runtime 两端开关、能力记录和健康快照，不能仅凭“付费模型可用”判断。此版教材 RAG 不启用，留待后续迭代。

启动后必须通过 `stack.py check`：依赖均 `available` 且整体 `ok`；**只有 HTTP 200、但状态 degraded 不算完整就绪**。Redis 不可用会触发更严格的本地限流，MinIO 不可用会让上传失败，不要在这种环境反复登录/发问。

## 原生开发：需要改代码时再用

| 模式 | 浏览器入口 | 数据与配置 |
| --- | --- | --- |
| Docker 展示 | `http://localhost:8088` | Compose 独立卷；`deploy/.local/`，不读取原生 `.env` |
| Vite + Go + Runtime | `http://localhost:5173` | 各组件本地 `.env`；Go `8080`、Runtime `8001`，自行启动 PG/Redis/MinIO |

原生开发须完整配置 Redis 与私有存储，不能用占位凭据启动后就把降级当正常。HTTP 开发使用 `AUTH_COOKIE_MODE=local`、`AUTH_PUBLIC_ORIGIN=http://localhost:5173`；生产模板的 HTTPS 默认值不要直接当本机配置。

- [Go 启动与测试](starway-backend/README.md)
- [Python 正式 Runtime 与依赖](starway-agent/README.md)
- [前端开发、验证与演示](starway-web/README.md)
- [配置模板与依赖核对](docs/configuration-and-dependencies.md)

模型密钥只在 Runtime 服务端；`VITE_*` 是公开构建配置，不能存任何秘密。

## 目录与文档

```text
starway-web/       Vue 前端
starway-backend/   Go API、仓储、迁移与测试
starway-agent/     Polaris Python Runtime、领域工作流与测试
deploy/           Docker、启动工具、部署验收（.local/ 不入库）
docs/             当前架构、协议、路线与文档索引
.claude/          本机执行证据、工作树和可恢复归档（不入库）
```

[文档索引](docs/README.md) · [系统设计](docs/architecture/system-design.md) · [内部协议 1.5](docs/api/agent-contract.md) · [后续路线](docs/roadmap.md) · [本机部署实跑结果与限制](deploy/VERIFICATION_REPORT.md) · [目录整理记录](docs/directory-maintenance.md)
