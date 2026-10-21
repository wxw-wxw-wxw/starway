# Docker 部署实施与验证记录

日期：2026-10-17。状态：**代码实施完成，离线检查通过，容器验收待 Docker 环境就绪**。未提交、未推送。

后续更新：用户随后安装 Docker 并初始化配置，现已完成实跑验收，见 [VERIFICATION_REPORT.md](VERIFICATION_REPORT.md)。本文保留首次离线交付时的事实与过程披露；其中“未安装 Docker / 未进行付费调用 / 无 .local”描述的是当时状态，不是当前状态。

## 用户要求与落地

用户授权默认启用真实付费模型并开始实施。生成配置默认接通正式 Runtime / SDK，没有假 AI 开关或自动模型探活；密钥隐藏输入，只在运行期进入 Runtime，不进入构建参数或前端。双路径能力/白名单与付费开关不是同一回事，本批不绕过能力守卫，不自动关闭 thinking。

主要交付：

- 根 `compose.yaml`：前端、Go、正式 Runtime、PG/pgvector、Redis、MinIO、迁移、桶初始化，共 8 个服务；依赖等待与退出条件、有界健康探测、日志轮转、独立命名卷。
- `deploy/*.Dockerfile`：Go 多阶段编译、锁文件构建前端、Python 正式入口、固定源码版本构建 MinIO/mc。
- `deploy/stack.py`：交互初始化、服务范围凭据、拒绝覆盖、原子配置发布、端口预检、启动与全依赖就绪判定、状态/按需日志/保留卷停机；不读取现有 `.env`。
- PG 新卷角色初始化 + 迁移后的显式只读授权；Runtime 只有 14 张上下文/记忆/复习业务表和 users 的 id/status 列可读，没有认证会话/密码散列权限，没有未来新表自动读取权限。Go 使用非管理员应用角色；迁移单独使用管理员凭据。
- Redis 默认用户关闭；Go/Runtime 独立用户，Runtime 只允许固定上下文前缀的 GET 与必要连接命令。
- MinIO 私有桶与仅本桶应用策略；Go 不持有 MinIO root 凭据。
- Nginx 同源 API、SSE 禁缓冲/禁自动写重试、内部路由拒绝；8088/19000 仅宿主机回环可访问。
- `.dockerignore` 排除环境、日志、虚拟环境、归档、教材与 Chroma 数据；Runtime 只 COPY 明确代码目录，`.gitattributes` 固定部署文件 LF。
- `deploy/README.md`：完整前提、初始化/启动/健康/停机、费用语义、共享网络空间理由、故障与数据安全、待验收清单。

## 一处确实需要的生产修复

发现：`runtime_main → runtime_app → runtime_dependencies → runtime_executor → agent.workflow` 会在导入时加载旧存储节点，间接进入 `core.database`；后者依赖旧 MySQL/Redis 环境并加载 `.env`。本机配置可以遮蔽问题，干净镜像没有这份配置。

修复仅在子模块 `agent/workflow.py`：两处旧存储入口改成可被原有测试替换的异步委托，调用旧接口时才导入原节点。核心工作流和正式 Runtime 继续使用原有显式注入，不引入假数据库连接、不改求解/预算/发布语义。

修前行为证据：在新进程禁止导入 `core.database`，导入正式入口直接失败，首失败为 `FORMAL_RUNTIME_IMPORTS_LEGACY_DATABASE`。修后正式回归测试在干净环境变量、禁止 dotenv/旧数据库/全局 AI 模块和网络连接的进程里成功导入真实入口。不是只比较文件名或静态注释。

## 已实际完成的验证

| 检查 | 实际结果 | 边界 |
| --- | --- | --- |
| 部署工具与隔离入口测试 | 21 tests，exit 0 | 合成配置/临时目录，不连接业务依赖、不调用模型 |
| 受影响 Python 回归 | 226 passed，exit 0 | `test_agent_workflow.py`、`test_runtime_app.py`、`test_runtime_dependencies.py`、`test_runtime_executor.py` |
| 正式配置类解析生成的 Runtime 配置 | VALID；内部 API 配置有效 | 真正使用项目的 Settings/DatabaseSettings/MemorySettings；不连接数据库 |
| Docker Compose 官方 JSON Schema | PASS，exit 0 | 从 compose-spec 官方仓库只读取规范并用 jsonschema 校验；不是 Docker CLI 的 config 执行 |
| 编排依赖无环 + 端口发布范围 | PASS，exit 0 | 8 服务；只有 web 声明宿主机映射 |
| 三个 shell 脚本 `bash -n` | exit 0 | postgres-init / storage-init / migrate；未执行 SQL/初始化 |
| Git 空白检查 | 两仓 exit 0 | 保留已有无关改动 |

测试命令见 README；最终重复核对后的结果以终端记录为准。没有为了部署文件运行无关 Go/前端全量，没有把旧批次全量结果当本批 Docker 证据。

## 过程问题与处理

1. 初次离线测试在 Windows 沙箱临时目录创建处受限：用有界诊断确认停在 `tempfile.mkdtemp`，终止自己的测试进程后在获准的本机环境运行。没有修改系统权限或业务服务。
2. 第一轮自测暴露 `write_configuration` 默认路径在函数定义时绑定，导致测试替换 LOCAL 后仍向真实部署配置目录写入了**合成配置**。核对模型值确为合成标记后，精确删除本次 8 个生成文件和空目录；真实 `.env` 未触碰。改为调用时取路径，增加/保留不覆盖与失败不发布测试，最终通过。没有留下可误用的假密钥部署配置。
3. 一次静态校验命令因 PowerShell 引号失败，未执行任何部署；改为多行标准输入后重跑通过。网络与 shell 检查需要在受限沙箱外执行，均只有只读下载/语法检查。

## 尚未验证，不能冒充通过

本机 PATH 和默认安装路径都未找到 Docker CLI / Docker Desktop。没有安装 Docker、启用 WSL、修改防火墙，也没有以本机原生服务代替容器验收。

以下必须待 Docker 就绪后补：镜像拉取与真实构建、实际 `compose config --quiet`、空卷全迁移、实际角色/ACL 权限、新桶与 CORS、全部容器就绪、浏览器注册/登录/上传下载/真实 SSE、最小真实模型调用及供应商计费核对、保留卷停机/重启恢复。

尤其：model=available 是配置/装配健康，不证明 API key、模型权限、余额或生成质量。**本轮实际付费模型调用数为 0**。没有新增每日费用硬上限，使用时请在供应商侧设限额。模型能力不支持视觉/缺 DashScope 时不得宣称对应功能已验收。

仅固定版本标签/源码发行版，尚无本机拉取后的 digest/漏洞扫描证据。此方案是单机 HTTP 展示，不是 TLS、公网生产、高可用或灾备交付。

## 数据与 Git 边界

未连接或修改原生 PG/Redis/MinIO；未创建账号、改角色、写课程/学习事件；未启动或停止用户服务；未删除历史日志；未写真实 `.env`；未更新 gitlink、暂存、提交或推送。解释器导入/既有回归可能按原日志配置生成测试日志，历史日志原样保留。

原有 `Starway_开发协作与学习规则.md` 等无关变更与未跟踪资料均保留，不纳入本批。当前没有 `deploy/.local` 实际配置；待用户在隐藏输入中提供模型 key 后再初始化。

下一步：先安装/启动 Docker Desktop（Linux containers），再按 README 执行 `init → up → check`。全部依赖 READY 后才做一次短问题的真实付费验收；失败不循环重试，不自动清卷。
