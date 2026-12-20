# Starway · 个性化学习平台

学生可以选课、交作业、拍照提问，也可以选中 Polaris 回答中的一段继续追问。教师可以发布课程、批改作业并反馈成绩。

**[系统架构](#系统架构)　·　[课程与作业](#课程与作业)　·　[并发验证](#并发验证)　·　[Polaris](#polaris)　·　[评测结果](#评测结果)　·　[快速启动](#快速启动)**

![Starway 学生工作台，展示课程广场、Polaris、复习中心与学习记录](docs/showcase/dashboard.png)

学生工作台使用演示数据。银河背景来自 [ESO/S. Guisard](https://www.eso.org/public/images/eso0934a/)（[作者主页](https://www.eso.org/~sguisard) · [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)），页面做了缩放、裁切和暗色遮罩。

## 系统架构

一次提问经过两个独立服务。Go 负责鉴权、业务数据和对外接口，Python 负责模型调用与工具执行。浏览器只需连接 Go。

![浏览器通过 HTTP 提问，Go 调用 Python，内部 NDJSON 事件经 Go 校验后以 SSE 返回](docs/showcase/architecture.svg)

以答题进度为例，Python 每生成一个事件就输出一行 JSON。Go 核对事件所属请求、顺序和结束状态，再将允许公开的内容通过 SSE 发给浏览器。学生能看到处理进度，未经核查的草稿留在服务内部。

[前端事件处理](starway-web/src/api/ai/) · [内部通信协议](docs/api/agent-contract.md) · [发布链路测试](docs/evals/11-progress-and-answer-publication.md)

## 课程与作业

### 热门课程如何避免集中回源

一门课刚发布时，旧列表可能仍在缓存中，也可能还有查询没完成。Starway 用代号区分新旧列表。切换代号后，新请求读取新一代缓存，迟到的查询即使写入旧键，也不会覆盖新页。旧键自然过期，允许短暂的更新延迟。

![课程列表先查缓存，未命中时合并同页请求，跨实例协调重建并限制数据库并发](docs/showcase/cache.svg)

| 场景 | 处理方式 |
| --- | --- |
| 多个分页同时过期 | [页面缓存](starway-backend/internal/cache/redis_published_course_list_cache.go)在默认 30 秒 TTL 上随机减去最多 5 秒，错开过期时间。 |
| 热门页被同时访问 | [同页请求](starway-backend/internal/service/published_course_list.go)在实例内通过 Singleflight 共享查询。实例间使用 750 毫秒 Redis 租约，每 250 毫秒尝试续租。失去租约后禁止回填。 |
| 大量查询不存在的课程或教师 | 对[课程与教师 UUID](starway-backend/internal/service/course_uuid_bloom.go)和[教师姓名精确匹配](starway-backend/internal/service/teacher_name_bloom.go)使用布隆过滤器。[课程名与教师姓名包含查询](starway-backend/internal/service/published_course_search.go)短暂复用空结果。 |

### 多人抢最后一个名额，或重复提交同一份作业

- **[选课](starway-backend/internal/repository/enrollment_repository.go)**　在事务内用 `SELECT … FOR UPDATE` 锁定课程行，再检查开放状态与剩余容量，避免两个学生同时拿到最后一个名额。
- **[交作业](starway-backend/internal/repository/submission_repository.go)**　网络超时后用相同请求编号重试，可取回原提交结果。两个页面同时编辑时，服务端校验预期版本，防止旧页面覆盖新提交。
- **[接口限流](starway-backend/internal/ratelimit/redis_limiter.go)**　多个实例共享 Redis 令牌桶。一次 Lua 脚本完成各桶的恢复、判断与扣减，Redis 不可用时采用更严格的本地限制。

## 并发验证

为什么每个实例允许 4 个课程列表查询同时回源，却只让搜索占用其中 3 个？模糊搜索耗时较长，留一个名额可以让普通列表在搜索繁忙时继续加载。

| 服务层测试 | 观察结果 |
| --- | --- |
| 32 个请求同时读取同一页，首个请求中途取消 | 仓储层只收到 **1 次查询**，其余 **31 个请求**均拿到结果。 |
| Redis 故障，4 个不同页正在查询 | 重复页复用已有查询，第 5 个不同页收到繁忙响应，仓储调用保持 **4 次**。 |
| 3 个搜索占满搜索配额 | 新增搜索被拒绝，普通浏览仍能取得第 **4** 个名额。 |

[这 3 个测试](starway-backend/internal/service/published_course_list_test.go)各重复 10 次，全部通过。测试用模拟仓储控制请求重叠，验证查询次数和并发边界，不衡量线上 QPS 或 P99 延迟。

<details>
<summary>复现并发测试</summary>

```sh
cd starway-backend
go test ./internal/service -run '^TestPublishedCourse(ListSharesQueryAfterRequestCancellation|ListRedisFailureBoundsAndSharesQueries|SearchReservesBrowseQuerySlot)$' -count=10
```

</details>

## Polaris

同样是求加速度，已知公式和数值时可以直接代入。若题目要求分析两个物体的受力、分别列式并联立求解，Polaris 会优先交给 Agent 分步处理。

![简化路径处理常规题，复杂问题由 Solver 和 Checker 在有限次数内生成、验证和修正答案](docs/showcase/polaris.svg)

**双路径答题**　自动和简短模式根据题意分流，深度模式直接进入 Agent。简化路径发现风险时可以升级，沿用原请求预算。[Solver 生成候选解答](starway-agent/agent/dual_path/agent_loop.py)，Checker 最多核查 3 次、退回修正 2 次。缺少关键条件时可以向学生补问。

**分层上下文**　学生问“上一题为什么是负数”时，上一轮原始问答要传给生成器和核查器。选中一段文字追问时，还要标明具体选段。即使正文已在历史里出现，去重后也保留选段标记，避免模型选错讨论对象。

## 评测结果

评测分别检查选路、答案、上下文和发布行为。下面保留首轮失败案例，并标明每次复测的范围。

| 测试组 | 首轮发现 | 修改与复测 |
| --- | --- | --- |
| [R07 · 两物体联立建模](docs/evals/03-routing.md) | 自动和简短模式都把建模题当成公式代入。 | 补充分流判据。原题两种模式和两道代入对照题共 **4/4** 通过。 |
| [H01 / H02 · 上一轮引用](docs/evals/06-context-memory.md) | 生成器或核查器看不到上一轮原始问答。 | 补入必要历史，两组从 **0/2 → 2/2**。移除历史后仍能正确补问。 |
| [A02 · 选段追问](docs/evals/07-side-followup.md) | 两条记录都在历史里，模型却无法确定学生指的是哪条。 | 去重时保留锚点标记，同一套追问题从 **4/6 → 6/6**。 |
| [M01 · 先给提示](docs/evals/01-text-qa.md) | 学生要求提示，模型第一句就给出一次函数定义。 | 两条路径共用引导提示词后，公交刹车题通过，一次函数题仍会提前给答案。 |

以上是对应题组的结果。题集规模和复测范围不同，不能相加计算整体准确率。[12 份评测报告](docs/evals/)包含[教材检索可测性检查](docs/evals/12-textbook-rag-readiness.md)，公开版未启用教材 RAG。

[查看题集](starway-agent/evals/cases/) · [运行脚本](starway-agent/evals/) · [核查与修正的误判案例](docs/evals/05-checker-revision.md)

## 快速启动

准备 Docker Desktop（Linux 容器、Compose 2.30+）、Python 3.10+ 和模型服务密钥。首次在本机运行时执行以下命令。

```sh
git clone https://github.com/wxw-wxw-wxw/starway.git
cd starway
python deploy/stack.py init
python deploy/stack.py up
python deploy/stack.py check
```

看到 `READY` 后访问 [localhost:8088](http://localhost:8088)，注册学生或教师账号。请一直使用 `localhost`，避免切换主机名导致登录状态异常。

- **再次启动**　已有 `deploy/.local/` 配置时跳过 `init`。使用 `python deploy/stack.py down` 停止服务并保留数据卷。
- **模型费用**　密钥在初始化时交互输入。健康检查不调用模型，提问和复习可能产生费用。双路径默认关闭，需要按[部署指南](deploy/README.md)核对两端配置。
- **部署范围**　Docker 配置用于本机演示。数据库、私有文件和密钥不随仓库分发。

<details>
<summary>日常检查与原生开发</summary>

```sh
python deploy/stack.py status
python deploy/stack.py logs --service backend
python deploy/stack.py logs --service runtime
python deploy/stack.py logs --service web
```

检查 [健康状态](http://localhost:8088/health) 时，确认整体状态为 `ok`，依赖均为 `available`。日志可能含业务内容，分享前请脱敏。保留数据卷时也要保留对应的 `deploy/.local/`，以免重新生成的口令与数据卷不匹配。

原生开发使用 Vite（5173）、Go（8080）和 Runtime（8001），单独配置 PostgreSQL、Redis 和 MinIO。本机 HTTP 开发使用 `AUTH_COOKIE_MODE=local`、`AUTH_PUBLIC_ORIGIN=http://localhost:5173`。模型密钥只在 Runtime 服务端配置，不能放入公开的 `VITE_*` 变量。

</details>

[Vue 前端](starway-web/README.md) · [Go 后端](starway-backend/README.md) · [Python Runtime](starway-agent/README.md) · [配置说明](docs/configuration-and-dependencies.md) · [文档索引](docs/README.md)
