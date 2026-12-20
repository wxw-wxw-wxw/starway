# Starway Python Runtime

正式入口是 **`runtime_main:app`**，由 Go 通过内部协议 1.5 调用；浏览器不直接访问它。Runtime 读取独立只读 PostgreSQL/Redis，负责上下文、模型调用、图片初读、工具、核查与有界修正。业务写入和最终答案发布由 Go 负责。

## 推荐启动

完整展示直接使用 [根目录 Docker 入口](../README.md)，不需要在宿主机另外启动 Python。Docker 注入 `deploy/.local/runtime.env`，不会读取这里已有的 `.env`。

原生开发才执行以下步骤：

```powershell
cd D:/computer/project/starway-agent
# 已有 .venv 时不用重新创建；先确认解释器是项目使用的环境。
python -m venv .venv
& ./.venv/Scripts/python.exe -m pip install -r requirements.txt
```

复制 [.env.example](.env.example) 为不入库的 `.env` 并替换占位值：

- `AGENT_RUNTIME_DATABASE_URL` 必须使用独立只读账号，与 Go 指向同一个数据库，不能用 Go 写账号替代。
- `AGENT_RUNTIME_SHARED_SECRET` 必须与 Go 完全相同；真实模型 key/base/model 按供应商账号填写。
- Redis 用独立只读 ACL，只授上下文命名空间所需命令，不复用 Go 写凭据。
- 图片来源白名单填 Go 实际签发的完整来源；独立 `observe_image` 的内部 API 地址不使用时**不设置键**，不是写空字符串。
- 向量/教材能力所需 `DASHSCOPE_API_KEY` 可选；缺少时相关能力保持不可用。
- 双路径默认关闭，启用前需逐角色能力与名单核验，不通过关闭 thinking 或注入测试能力绕过。

准备好 Go 与依赖后启动：

```powershell
& ./.venv/Scripts/python.exe -m uvicorn runtime_main:app --host 127.0.0.1 --port 8001 --env-file .env
```

内部健康接口受共享密钥鉴权，不要把密钥放到浏览器、命令行 URL 或截图里。用 Go `/health` 或根目录 `stack.py check` 看整套状态；能启动进程不等于依赖或模型权限已可用。

## 依赖与测试

`requirements.txt` 是现有完整安装清单，包含正式 Runtime、旧 RAG/任务模块及测试依赖；不是最小生产依赖锁。直接导入的第三方包已核对，不为了瘦身随意删旧依赖。`httpx` 同时用于正式模型传输/图片下载，不只是测试。

```powershell
& ./.venv/Scripts/python.exe -m pip check
& ./.venv/Scripts/python.exe -m pytest tests/test_runtime_config.py -q
```

可选真实集成环境见 [.env.test.example](.env.test.example)。pytest 不自动加载该文件：测试入口须明确注入所需进程变量，缺环境的 Skip 不是实连通过。不能对 Docker 业务库运行写夹具，也不能让全量测试不经确认读取生产连接。

## 读代码入口与旧模块

- `runtime_main.py` / `runtime_app.py`：装配与内部 HTTP 边界。
- `agent/dual_path/runtime_factory.py`、`services/runtime_stream_service.py`：请求范围资源、终态与流服务。
- `agent/dual_path/`：单运行预算、求解、核查、修正与可信释放。
- `services/runtime_context_repository.py`：授权只读上下文。
- [协议与架构](../docs/README.md)、[双路径运行维护](../starway-backend/docs/Agent双路径重构_运行与维护.md)。

旧 `main.py`、`core/database.py`、`core/security.py`、Celery/预处理脚本仍保留历史用途：它们另读 `DATABASE_URL`（旧 MySQL/SQLAlchemy）、`REDIS_URL`、`JWT_SECRET_KEY`，不属于正式 Runtime 模板，也不是当前项目的认证入口。不要用 `uvicorn main:app` 代替正式启动，不要把旧账号表与 Go 权威业务库混为一谈。

原本机 `data/` 教材、`db/` Chroma 数据及历史日志保留；干净发布快照不包含这些数据，也不包含旧 ZIP 和真实 `.env`。此版 RAG 停用，不需要这些本地数据即可运行正式 Runtime。不要按“缓存”一键清除原本机数据。
