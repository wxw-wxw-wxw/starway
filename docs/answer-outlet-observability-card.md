# 执行卡：回答出口诊断与 Runtime 日志持久化

日期：2026-10-19。状态：代码与离线复核已通过，已完成本机 Runtime 部署及跨容器重建留存验收；无付费复放。

> 下述“不提交、不部署”是原实施阶段的停止约束；用户已另行批准本卡提交及部署，不包含其他工作区改动或 RAG 扩展。最终状态见[部署验收记录](../deploy/ANSWER_DIAGNOSTICS_DEPLOYMENT.md)及本卡第 10 节，初次实施报告保留作历史记录。

## 1. 目标与停止点

让下一次正常提问留下可关联、可保留、不会泄露正文的证据，回答三件事：

1. 实际走的是 legacy 结构化输出、legacy 自由文本兜底，还是双路径的 simple_workflow / agent？
2. 若走自由文本，前面的生成、核查、修正、渲染分别发生了什么？
3. Runtime 容器重建后，如何按运行编号查询这些事实？

只补可观测性，不改变解题结果、选路、降级、核查、发布守卫、预算、模型、重试次数或调用顺序。不增加模型调用，不做付费复放，不进入教材 RAG，不处理 Refresh Token。

执行者完成实现、离线验证和中文报告后停止：**不暂存、不提交、不更新 gitlink、不重启展示版、不推送。** 部署及容器重建实测按第 8 节另获批准后执行。禁止为了验证而再次发送那两道真实压轴题。

## 2. 已核对的起点与证据边界

- 根目录 `D:/computer/project`，当前记录的根 HEAD 为 `8f0a8dbab1d08ca023d535ac59e3d9731843329b`；Python 子模块为 `2d95d86a41646fbb1eaa61d999414aa5acb0126b`。开工重新只读核对，不强制切回记录的提交。
- 工作区已有双路径全账号准入、模型能力配置、聊天界面、会话及历史文档等未提交改动。禁止覆盖、还原、清理或混入本卡提交。
- 展示版现已启用双路径并面向所有账号；本卡不得关闭它来制造 legacy 样本。legacy 用离线替身覆盖。
- 2026-10-18 的两次历史压轴题属于 legacy，不是新双路径的 simple_workflow。根据持久化正文与代码，可高可信推断最终用了自由文本出口；原容器日志未保留，**不能确定具体哪一步导致兜底，也不能声称旧核查已通过**。
- [核心日志配置](../starway-agent/core/logger.py)已有控制台和按日文件日志，但 [Compose](../compose.yaml) 没有挂载 Runtime 的 `/app/logs`。Docker 控制台日志轮转不能保证删旧容器后仍可查。
- 本卡不能恢复已经丢失的历史日志，也不证明答案正确。Runtime 生成完成不等于 Go 完成事务提交成功。

## 3. 实施位置与文件范围

先读取适用的 `AGENTS.md`，再按下表实施。路径均相对项目根目录；已有测试优先原位扩展，不为凑文件数量新建。

| 位置 | 本卡允许的最小修改 |
| --- | --- |
| `starway-agent/services/answer_diagnostics.py`（新增） | 请求级诊断对象、封闭字段及枚举、安全序列化；不得依赖工作流造成循环导入 |
| `starway-agent/services/runtime_executor.py` | 用可信 Runtime 请求身份建立诊断；legacy 向下传递；双路径只投影已校验的冻结主结果 |
| `starway-agent/agent/workflow.py` | 逐阶段捕获实际结果与修正前后事实，不改原分支和异常传播 |
| `starway-agent/agent/nodes/generate_answer.py` | 在实际出口分支记录选择及生成器结局；不能只根据调用渲染器推断结构化输出 |
| `starway-agent/agent/nodes/generate_solution_draft.py`、`verify_solution_with_agent.py`、`revise_solution_draft.py` | 仅将本次链路中已有的原始异常告警改为固定安全分类；不改错误状态、分支或重试 |
| `starway-agent/core/logger.py` | 增加专用 JSONL sink；为新受管日志提供大小和数量上限，保留现有控制台行为 |
| `starway-agent/tests/test_answer_diagnostics.py`（新增） | 字段、隔离、脱敏、失败不干预、生成器生命周期测试 |
| `starway-agent/tests/test_workflow_structured_answer.py`、`test_generate_answer.py`、`test_agent_workflow.py`、`test_runtime_executor.py`、`test_dual_path_runtime_factory.py` | 实际链路接线与既有行为回归；仅修改需要覆盖的文件 |
| `compose.yaml`、`deploy/runtime.Dockerfile` | Runtime 日志命名卷；Dockerfile 仅在必须修正目录权限时改动 |
| `deploy/inspect_run.py`、`deploy/test_inspect_run.py`（新增），`deploy/test_deployment.py` | 只读诊断查询入口、输入/边界测试、挂载及权限静态断言 |
| `deploy/README.md`、本卡、`docs/README.md`、`docs/ai-reliability-follow-up.md` | 使用说明、结果和未验证项 |

阶段结果优先在 workflow 的实际调用边界记录；若必须深入节点才能区分结果，先说明具体缺口及新增路径，不默默扩大白名单。不改 Go、前端、数据库迁移、HTTP/SSE 协议、领域算法或真实 `.env`，不新增依赖。

现有 `AgentExecutionTrace` 是轻量评测对象，不能把其默认 `false` 当作“本次没有发生”的充分证据。采用独立的可选诊断参数，旧调用方不传也能运行；同一请求只维护一份诊断事实，不再复制一套可变业务状态。

## 4. 记录契约

### 4.1 身份与事件

每条专用记录都是单行 JSON，至少有 `schema_version=1`、UTC `timestamp`、`request_id`、`run_id`、请求内递增 `seq`、单调时钟计算的 `elapsed_ms`、固定枚举 `event`。

- 正式身份只取已验证的 `AgentRuntimeRequest`；`run_main_workflow` 向 core 传递，不能从用户文本或全局变量猜测。
- 直接 legacy 调用没有正式 run_id 时写 `null`，不要生成一个看似真实的运行编号。非 UUID 输入固定占位，不回显任意字符串。
- 一个请求一个对象；A/B 交错、取消、迟到回调不得串编号。不得用无归属的模块全局字典累计事实。

使用以下封闭事件：

| event | 触发点与含义 |
| --- | --- |
| `stage_result` | legacy 草稿生成、确定性核验、语义核查、修正、渲染的实际结果；带阶段及逻辑尝试序号 |
| `outlet_selected` | `generate_answer` 真正进入结构化或自由文本分支时；不是工作流的预估 |
| `generation_end` | 当前回答生成器自然耗尽、失败、取消或提前关闭；不是数据库完成事实 |
| `dual_path_result_prepared` | 双路径已有主结果完成桥接校验和既有发布资格复核后，投影同一份冻结结果；不是 HTTP 已送达或事务已提交 |
| `input_rejected` | 诊断输入不合法，只报告固定字段名，不回显原值；不得改变业务结果 |

`generation_end` 同一诊断对象最多一条，状态限 `finished / failed / cancelled / closed`；在 `finally` 无条件写 finished 是错误实现。消费方拿到一个 chunk 后关闭、依赖吞取消后迟到返回，都不能伪装成正常结束。选了出口但模型失败，仍保留“选择过但生成失败”的事实。

### 4.2 legacy：不要把“未阻塞”写成“整题验证正确”

- 阶段结果区分 `succeeded / failed / skipped / not_run`；核验决策另用受限字段，不把缺失报告默认为通过。
- 确定性核验记录实际检查数、跳过数、阻塞与否；零项检查不等于整题正确。语义核查保留既有固定 decision，不放入问题描述。
- 第一次失败或要求修正、修正后通过必须分别留下事件，不能只在结尾读取被覆盖后的 state。
- 实际出口使用 `legacy_structured / legacy_free_text`。自由文本结果不能继承上一份草稿的 approved，也不能标记为“已核查自由文本”。
- 自由文本出口携带固定 `fallback_reasons` 数组：按实际观察记录 `draft_unavailable / deterministic_blocked / semantic_not_approved / semantic_unavailable / revision_failed / render_failed / render_empty / unclassified`。允许多项，并由阶段事件解释；不把它称为已证明的根因链。
- 原因来自分支、报告及类型，不匹配异常字符串。渲染失败发生在核查 approved 之后时，要能明确看到“核查通过，但渲染失败后转自由文本”。
- `attempt` 是逻辑阶段序号，不是物理请求数。legacy 的物理请求数、token、费用未接到真实计量边界，本卡一律为 `null` 或省略并注明未知，禁止按节点数、输出字符数估算。

### 4.3 双路径：复用已有事实

从同一份已校验的主结果读取 `execution_path`、`result_kind`、`check_strength`、`termination_reason`、`upgraded_from_simple`、已有计量及修正次数；已知 0/false 原样保留，未知仍未知。不得重新按步骤重算，或只凭领域对象类型猜路径。

展示时可组合成 `dual_path_simple_workflow / dual_path_agent`；补问单独说明 `result_kind=clarification`，不得叫作“答案发布成功”。simple 升级 agent 不是 legacy 自由文本兜底。

不为了日志移动发布复核、插入异步等待、提前消费资格或重复构造主结果。Go 的既有运行事实/步骤仍是持久化权威来源；日志不能补写或更正数据库事实。

### 4.4 安全与失败隔离

- 字段、键名、枚举均封闭；不提供可直接透传任意 `**facts`、对象 repr 或异常消息的出口。每条不超过 8 KiB，每请求最多 128 条；截断须显式标记，不能把截断后的诊断当完整。
- 禁止记录题目、历史、Pin 正文、OCR、教材片段、模型输入/输出、思考过程、候选答案、图片、下载/签名 URL、用户名、Cookie、令牌、密钥、DSN、SDK 请求对象、异常原文、Pydantic input/context。
- 如需异常类别，使用固定分类与固定 `unknown_error`，不要无界打印异常类型自带信息。保留取消和原异常传播；不能捕获 `BaseException` 后当业务成功。
- 诊断失败不改变调用次数、原异常、回答字节、核查判据或发布结论。日志不可写时不递归重试；至多输出安全的 `answer_diagnostic_write_failed`，且说明这是 best-effort，不承诺强停/磁盘故障下必有末条。
- 本次触及的 workflow 兜底告警不得继续插入 `solution_*_error` 原文，改为固定诊断分类；不顺带宣称整个仓库历史日志已完成安全审计。

## 5. 持久化与只读查询

### 5.1 容器与文件

1. Compose 新增 Runtime 专用命名卷挂载 `/app/logs`，不挂项目源码或整个宿主目录；不得使用匿名卷、`down -v`、清空卷或扩大端口暴露。
2. 保持 Runtime `10001:10001` 非 root；新卷与已有卷都须验证可写。不使用 `chmod 777`，不永久改用 root。已有卷权限异常应明确停止并报告，不广泛 chown 宿主目录。
3. 新增专用 `answer_diagnostic_*.jsonl`，每行只有一个 JSON 对象；控制台可有固定 `answer_diagnostic` 前缀。不能只 `bind(extra)` 却让当前格式把 extra 丢掉。
4. 专用 sink 与新受管通用文件日志以不超过 **10 MiB** 的阈值轮转，各保留当前文件及最多 **7 个归档**；当前专用文件用 10 MiB，通用文件用 Loguru 的 `10 MB` 阈值。专用日志不压缩，便于有界查询。通用新文件使用新前缀 `runtime_app_`，不再向旧 sink 双写，也不让新清理规则误删旧 `app_*` 历史文件。
5. 上限是这两类新受管文件约 160 MiB 加单条写入余量，不是整个卷硬配额；旧文件、导出备份不在此上限内，要如实说明。日志及备份不得进入 Git、镜像构建上下文或公开 Web。
6. 新诊断统一显式走该 sink，不依赖 stdlib logger 恰好被 Loguru 接管；不接管所有第三方日志、不调高全局级别。

### 5.2 查询入口

新增标准库工具 `deploy/inspect_run.py`，支持下述只读入口，不读取或打印私密配置，不查询数据库、不增加角色权限、不调用模型：

```powershell
Set-Location 'D:/computer/project'
$env:PYTHONUTF8 = '1'
$env:PYTHONIOENCODING = 'utf-8'
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' deploy/inspect_run.py --run-id '<真实运行 UUID>'
# 也支持 --request-id；两者同时提供时必须同时匹配。
```

无过滤条件或非法 UUID 在任何 Docker/文件访问前拒绝。固定扫描专用日志文件，限制文件数、单行长度、总读取字节与子进程期限；不接受任意容器名、目录或 shell 片段。默认最多扫描 8 个文件、80 MiB、每行 8 KiB，子进程上限 15 秒。

通过参数数组调用 Compose，不拼接 shell；筛选须在容器内完成，宿主不接收整卷原始日志。输出只包含重新按白名单投影的匹配记录，按请求内 seq 整理；坏行只报计数，不能原样回显。若多进程/重复执行导致相同身份的 seq 冲突，明确标记歧义，不擅自拼成单次执行。

结果必须给出 `complete_scan / truncated / unavailable` 等扫描状态、匹配数和坏行数。完整扫描但未找到也只能说“保留窗口内未找到”；不是证明该运行没有发生。截断/不可读以非零退出，完整且零匹配可退出 0 但不得显示“运行通过”。查询不提供公开 HTTP 日志接口。

## 6. 离线承重用例

全部使用合成内容和假模型；目标用例不得 Skip，也不得只断言 logger 被调用。至少覆盖下列行为矩阵，同族用参数化减少重复：

| 场景 | 必须观察到的事实 |
| --- | --- |
| 草稿合格并渲染 | 出口 structured；自由文本客户端零调用；回答字节不变 |
| 草稿缺失、确定性阻塞、语义失败/不批准、修正失败 | 各自正确阶段结果；free_text 原因可区分；原有降级次数和异常不变 |
| 修正后成功 | 初次不批准及后次通过都在，最终 structured，不把全部尝试写成通过 |
| approved 后渲染失败/空串 | 出口 free_text，并明确 render_failed / render_empty，而非谎报结构化成功 |
| 自由文本失败、取消、消费方提前关闭 | 没有 finished 假终态；取消/原错误原样传播；无日志暗示 Go 已提交 |
| 双路径 simple / agent / 升级 / clarification | 投影冻结事实，0/false 保留；不多调用、不重复消费资格，不称为 legacy 兜底 |
| A/B 交错、旧调用方不传诊断 | 无身份/阶段串线；兼容既有入口；未知计量不被补 0 |
| sink 抛错、注入敏感哨兵 | 业务结果相同；题目、异常、URL、凭据等哨兵在控制台与专用文件均不出现；合法固定记录仍出现 |
| 轮转、查询 | 临时目录小阈值验证轮转上限与新文件隔离；非法参数零 I/O；精确筛选、坏行、歧义、截断、超时均有对照 |

补 **一项离线行为反证** 即可：将出口记录误改为“只要生成过草稿就算 structured”，目标用例必须红，正常结构化对照仍绿；按字节还原后复绿。不要为日志任务建立一套多轮全仓冻结闸门。

## 7. 验证与交付口径

开发期只跑受影响用例；最终在同一份字节上统一运行一次：

```powershell
Set-Location 'D:/computer/project/starway-agent'
$env:PYTHONUTF8 = '1'
$env:PYTHONIOENCODING = 'utf-8'
& '.venv/Scripts/python.exe' -m pytest -q tests/test_answer_diagnostics.py tests/test_generate_answer.py tests/test_workflow_structured_answer.py tests/test_agent_workflow.py tests/test_runtime_executor.py tests/test_dual_path_runtime_factory.py
# 立即记录 $LASTEXITCODE；失败即停止，不被下一条成功覆盖。

Set-Location 'D:/computer/project'
& 'starway-agent/.venv/Scripts/python.exe' -m unittest discover -s deploy -p 'test_*.py' -v
# 同样记录退出码。
git diff --check
git -C starway-agent diff --check
```

新增或实际触及其他测试文件时纳入这一次定向组合；不要跑不存在的文件。另做改动 Python 文件语法检查和敏感哨兵检查。若全局日志初始化行为改变，最终增加一次 Python 全量；否则不默认追加 Go/Python 全量、race、前端构建或真实模型测试。

报告只需：改动文件/接线位置、矩阵对应测试、实际数量与退出码、反证及恢复证据、脱敏结果、持久化是否实测、限制与当前 Git 状态。区分“执行者自证”“独立复核”“静态断言”“真实 Docker 实测”，不得互相顶替。

完成后更新本卡状态及运维说明并停止；**实施通过不自动授权部署或提交。**

## 8. 单独批准后：展示版部署与零模型验收

这部分未获本卡自动执行授权。报告通过、用户批准重建后才做：

1. 只读核对当前容器、活动请求及进程归属；若有在途生成，等待用户确认合适窗口，不强杀。
2. 在替换 Runtime 前，把旧容器现存日志导出到受保护且 Git 忽略的本机证据目录；不打印正文、不覆盖历史。导出失败先报告，不能先删容器再补备份。
3. 仅构建并重建 Runtime，保留现有网络命名空间及其他服务，不执行初始化、迁移、全栈 down/up 或卷清理。保持双路径全账号开通、RAG 关闭及现有模型配置不变。
4. 用仅含固定事件及随机 UUID 的合成诊断标记写入同一 sink，查询成功后再重建同一 Runtime；验证前后标记均能读到、UID 仍为 10001、新卷可写。此测试不创建业务运行、不调用模型。
5. 检查 Go 的 database/object_storage/redis/agent_runtime 与 Runtime 双路径就绪均保持可用；用查询工具演示按合成编号读取。未做真实复放，就写“日志留存链通过，真实问答诊断等下次正常使用”。
6. 失败时保留日志卷和备份，仅按事先记录的镜像/配置恢复 Runtime；不得用删除数据卷解决问题。交部署增量报告后停止，不趁机接 RAG。

验收底线：能准确区别“生成路径事实”和“最终提交事实”，能定位新发生的自由文本兜底阶段，容器替换后保留的日志仍可查；不能用更多日志换来更弱的安全边界或更多付费调用。

## 9. 初次实施报告（历史，2026-10-19）

本节保留初次交付时的数量、未部署状态及原实现描述，不能代替后续返工结果；例如旧 sink 双写和归档数量已在后续修正，当前状态以第 10 节为准。

### 实际修改

- Runtime 新增请求级 `AnswerDiagnostics`：只接受固定事件、阶段、出口、终态和降级原因；身份仅保留规范化 UUID。事件有序号、单调耗时、单条 8 KiB 上限和每请求 128 条上限；保留终态槽位；写入错误只报告固定诊断码，不干扰业务。
- `runtime_executor` 将诊断对象沿现有主线传给 `workflow`；出口只在真实生成分支登记。legacy 阶段按实际节点结果记录；双路径只在发布绑定校验后投影冻结主结果标量。生成结束只在确实选过回答出口时记录，关闭/失败不会伪装为成功。
- 相关节点的异常日志改为固定分类并保留异常类型名，不记录 `str(exc)`；全局 Loguru sink 显式关闭 `diagnose/backtrace`，新增独立 10 MiB × 8 文件受管日志 sink，原 `app_*` sink 未删未改其保留策略。
- 新诊断 JSONL 使用独立轮转文件；Compose 为 `/app/logs` 增加命名卷，镜像目录由 UID 10001 写入。新增 `deploy/inspect_run.py`：UUID 必填、固定 Compose 服务/命令、容器内筛选、白名单投影和文件/字节/行长/时间限制。
- 修改/新增代码与测试：`starway-agent/services/answer_diagnostics.py`、`services/runtime_executor.py`、`agent/workflow.py`、`agent/nodes/{generate_answer,generate_solution_draft,verify_solution_with_agent,revise_solution_draft}.py`、`core/logger.py`；测试 `tests/test_answer_diagnostics.py`、`test_generate_answer.py`、`test_runtime_executor.py`；根目录 `deploy/inspect_run.py`、`deploy/test_inspect_run.py`、`deploy/test_deployment.py`；装配/说明 `compose.yaml`、`deploy/runtime.Dockerfile`、`deploy/README.md`、`docs/README.md`、`docs/ai-reliability-follow-up.md`。

### 验证证据

- 最终定向集：`pytest -q tests/test_exception_log_leak_guard.py tests/test_answer_diagnostics.py tests/test_generate_answer.py tests/test_workflow_structured_answer.py tests/test_agent_workflow.py tests/test_runtime_executor.py tests/test_dual_path_runtime_factory.py`，**98 passed，退出码 0**。测试环境仅给导入期旧客户端一个进程级无效 API key；未发起模型请求。
- 部署离线测试：`python -m unittest discover -s deploy -p 'test_*.py' -v`，**48 tests OK，退出码 0**。覆盖 UUID/过滤/投影/截断/超时、Compose 卷、非 root 日志目录及轮转配置。
- Python 全量（最终生产代码字节）：**3031 passed，11 skipped，3 warnings，退出码 0，204.77s**。仅在测试进程使用无效 API/JWT 占位、内存 SQLite、不可连接的占位 Redis；dotenv 关闭。11 项为未配置的 PG/Redis 可选集成，逐项原因由 pytest 摘要列出。随后新增的专用文件/控制台敏感哨兵测试单独通过（1 passed，退出码 0）；它不改生产代码。
- 反证：临时把存在草稿但实际走自由文本的分支误记成结构化出口，真实 `test_diagnostic_outlet_matches_actual_generation_branch` 在 `legacy_free_text` 行为断言处失败（1 failed，退出码 1）。撤回反证后 `generate_answer.py` SHA-256 恢复为 `5EB2B1C87476D1107C3F4B8B5F37F467BC20E370C6578C1AA61F4AD36E679B98`，恢复后的最终定向测试通过。
- 新增独立哨兵测试把合成正文放在模型结果的非白名单字段，确认控制台与 JSONL 均不出现哨兵、同时保留安全事件和 UUID。`py_compile` 与根/子模块 `git diff --check` 均退出码 0；既有无关 CRLF 工作树仅有 Git 换行提示，无空白错误。

### 未验证与当前状态

- 代码/离线测试已完成；未重建或启动容器，未检验真实 Docker 命名卷写入、跨重建留存、运行中查询、UID 实际写权限或真实部署健康。持久化链尚未实测。
- 没有使用真实题目、真实模型或付费 API；诊断日志不能证明答案正确、数据库最终提交或供应商计费。
- Python 全量里曾有一次真实 Redis 只读探测超时；最终离线全量按既有可选集成门槛关闭 Redis URL，11 个可选集成因此跳过。未启动或更改任何服务。
- 根仓库与 `starway-agent` 工作树本来已有大量用户修改。本次未暂存、未提交、未清理历史日志或既有改动；不得把当前脏工作树整体提交。展示版部署仍需第 8 节单独批准。

## 10. 最终复核与部署（2026-10-19）

六组问题及继承 stdout 管道的收尾期限问题均已修复。审查方独立复跑 114 条受影响 Python 用例、52 条部署离线用例和完整 12 条审查探针，全部通过；执行者 Python 全量为 3036 passed / 11 skipped，未混同为审查方独立全量。

Python 诊断源码与测试已按显式路径单独提交，提交 `547915f02428ee3f13dd184f9c00aa0679817c55`；其他模型能力、读图、前端及清理改动未混入该提交。

用户批准后，仅重建 Runtime。旧日志已备份，配置指纹和其他五个容器均保持不变；实际 UID/GID 为 10001:10001，日志卷目录为同属主的 0750。通过同一诊断 sink 写入两条合成标记，再次重建 Runtime 后正式查询工具仍读到原两条记录。Go 核心依赖全 available，Runtime 双路径 available，RAG disabled。没有模型复放，也未创建业务运行；具体结果及仍未证明项见[部署验收记录](../deploy/ANSWER_DIAGNOSTICS_DEPLOYMENT.md)。

2026-10-19 后续补修：双路径模型失败的阶段与安全尝试证据由[失败诊断补修卡](dual-path-failure-diagnostics-repair-card.md)跟踪。本卡既有部署/留存结论不替代该补修的离线验证，也不表示两次历史 ModelClientError 的根因已知。
