# 配置模板与依赖核对

核对日期：2026-10-18。依据本地当前源码、已安装依赖与现有部署，不查询供应商最新模型或升级软件版本；没有读取/复制真实 `.env` 的值，没有发模型请求。

## 2026-10-21 冻结复核

- `requirements.txt` 的 28 个直接依赖均有唯一固定版本，与当前虚拟环境逐项相符；`pip check` 无冲突。源码 AST 导入核对未发现新的第三方直接依赖漏列。`pdf_parser`、`text_chunker` 是旧脚本的本地模块，`test_dual_path_*` 是测试模块，不应误加为 PyPI 包。没有为“更新”而升级依赖。
- 前端 `package.json` 的 dependencies/devDependencies/engines 与唯一 `package-lock.json` 根记录完全一致；Go `go mod verify` 通过。没有 `npm update`、`go mod tidy` 或改传递依赖版本。
- 部署工具离线测试 57 项通过，包括公开配置模板覆盖、重复键、只读连接配置解析、正式入口隔离与日志工具。Go 新的 `AGENT_MAIN_DUAL_PATH_ALL_USERS` 已在 `.env.example` 说明；Runtime 五角色动态配置及当前预算起点见模板与预算策略。公开模板关闭双路径，不能与本机已显式启用的私有配置混为一谈。
- 干净发布只含 `.env.example` / `.env.test.example`，不含真实 `.env`、旧 `.env.test`、`deploy/.local/` 或本机测试口令。`.gitignore` 不能擦除旧历史；旧历史中的疑似硬编码密钥建议作废，发布采用全新单提交历史。
- 这是本机版本一致性检查，不是跨平台全传递依赖锁或漏洞扫描；未验证新机器的联网安装、模型效果及 Windows race。完整冻结结果见 [冻结记录](demo-v1-freeze.md)。

## 三套配置不要混用

| 用途 | 公开模板 | 实际读取 |
| --- | --- | --- |
| Docker 完整展示 | `deploy/stack.py` 的生成规则 | `deploy/.local/` 下分服务文件；不读取宿主机原生 `.env` |
| Go 原生开发 | `starway-backend/.env.example` | Go 本地 `.env` / 进程环境 |
| Python 正式 Runtime | `starway-agent/.env.example` | uvicorn 明确指定 `--env-file .env` / 进程环境 |
| 前端 | `starway-web/.env.example` | Vite 构建/开发配置，值可被浏览器看到 |
| 可选真实测试 | 两端 `.env.test.example` | 由测试入口注入进程；不是保存后测试自动加载 |

Go 与 Runtime 的共享密钥、数据库目标须一致，权限不一样：Go 写，Runtime 只读。测试只使用明确的 `starway_test` 和独立 Redis 测试库，不对 Docker 业务库 `starway` 跑写夹具。

## 发现与处理

1. **Go 生产模板没有发现字面量配置键遗漏。** 对照 `internal/config/config.go` 中环境键，现有模板覆盖；补充 HTTP 本机开发需要 `local` + `http://localhost:5173` 的说明，保留生产 HTTPS 默认值。
2. **Python 正式配置键没有发现字面量遗漏，但有两处值语义问题。** `AGENT_RUNTIME_INTERNAL_API_BASE_URL=` 会被代码判为非法，而非停用；改为注释示例，不启用时不设置。可选 `DASHSCOPE_API_KEY` 占位值原来会被视为已配置；改为注释，缺真实 key 就不冒充向量能力。没有修改配置解析规则或双路径开关。
3. **Go 测试模板缺两个解释器入口。** 补 `AGENT_RUNTIME_TEST_PYTHON`（健康黄金）、`TASK14_PYTHON`（跨语言探针），与已有 `TEST_PYTHON_EXECUTABLE` 指向同一个安装完整依赖的解释器。三个键是现有实现的差异，本次只补说明，不改测试选择逻辑。
4. **Python 可选集成环境缺独立模板。** 新增 `.env.test.example`，列只读 PG、memory/vision 专用连接、只读 Redis 与先播种后读取的跨语言阶段，全部默认注释。不能仅为了消除 Skip 填写未授权业务连接。
5. **前端缺唯一可选配置的说明。** 新增 `.env.example`，`VITE_API_BASE` 默认空值走同源；不需要配置模型 key，禁止将秘密放入 `VITE_*`。
6. **Python requirements 未发现业务源码直接导入的第三方包漏列。** AST 检查核心、领域、服务、DAO/模型、路由、任务、脚本的直接导入，与当前环境的包映射和清单对照；另核对 118 个测试/入口文件，亦未发现未列出的第三方导入。`fitz` 对应 PyMuPDF，`PIL` 对应 Pillow，`jwt` 对应 PyJWT。`httpx` 原在“自动化测试”下，实际上正式传输/图片下载也用，已移至 Web 依赖说明，版本不变、没有增删包或升级。

旧脚本 `scripts/test_qwen_api.py` 和 `scripts/knowledge_builder.py` 的 `pdf_parser` / `text_chunker` 是仓库本地模块路径引用，不是遗漏的 PyPI 依赖；这次不顺带修旧脚本导入布局，也不保证所有旧预处理入口可用。旧 Python Web 入口的 MySQL/JWT/Celery 与当前正式 Runtime 分离，见 [Python README](../starway-agent/README.md)。

Go 依赖使用现有 `go.mod` / `go.sum`；前端使用唯一 `package-lock.json` 和 `npm ci`，本次不执行 `go mod tidy`、`npm update` 或更新锁文件。Python 清单包含旧模块与测试，不是完整传递依赖 lock，也不是最小镜像清单；直接包全列不等于所有未来平台都可复现或无漏洞。

## 本次验证与限制

```powershell
cd D:/computer/project
& ./starway-agent/.venv/Scripts/python.exe -m unittest discover -s deploy -p test_configuration_examples.py -v
& ./starway-agent/.venv/Scripts/python.exe -m pip check
```

离线检查包含模板键覆盖、无重复生效键、用显式映射构造 Runtime 三类配置（不加载真实环境、不联网）、可选能力默认不伪装、三个解释器入口及依赖唯一固定版本。字面量检查不等于所有动态键都被穷举：双路径五角色的动态后缀已在 Runtime 模板注释列出，启用仍需逐角色核验实际模型能力。

本次实测：新增模板检查 **6/6**，连同既有部署/正式入口隔离/烟测装置离线测试合计 **37/37**，均退出 0；`pip check` 无依赖冲突；前端格式检查、两仓 `diff --check` 通过，13 份本次涉及文档的 100 个本地链接目标存在。最后只读 `stack.py check` 返回 READY，未调用模型。最初沙箱测试卡在 `tempfile.mkdtemp`（有调用栈），同一 37 项在获准本机环境 4.1 秒通过；只停止本轮卡住的测试进程，未停止用户服务。

当前 Docker 已从完整 requirements 构建并通过实际运行；这次依赖**版本与集合不变**，不为注释/模板更新重建或跑付费验收。没有重跑 Go/Python 全量、race 或重新制造真实集成数据。现行常用命令已去掉历史口令，但 Git 历史可能仍含旧值：如仍有效，请另外轮换，不擅自改数据库或账号。
