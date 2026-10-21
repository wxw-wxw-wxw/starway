# 执行卡：双路径模型失败诊断漏口补修

日期：2026-10-19。状态：2026-10-20 已通过复审并提交、部署至展示版 Runtime；本卡不是模型业务故障已修复的声明。

## 1. 目标、边界与停止点

修复已经确认的三处定位缺口：已知 `ModelClientError` 被记成 `unclassified`；失败前的角色/阶段仅留在内存；领域执行中途抛错时，专用诊断查询没有失败记录。

交付后，新发生的同类失败应能通过一次按 run_id 的查询，看到**固定错误码、实际观察到的阶段、该失败操作已有的安全尝试记录**，即使没有主结果也成立。

本轮先修定位能力，不猜测和修改尚未确认的业务根因。不得提高 Token/输出限制、关闭 thinking、放宽 JSON/字段校验、改模型/超时/重试次数、退回 legacy、调整预算或推进 RAG。不能用“日志现在更完整”宣称模型调用已经恢复成功。

完成实现、离线验证和中文报告后停止：**不暂存、不提交、不更新 gitlink、不部署、不重启、不修改真实配置、不做真实或付费模型复放。** 后续部署另获批准，真实根因有固定错误码等证据后再定修复范围。

## 2. 已知事实与开工基线

- 项目根目录 `D:/computer/project`，根 HEAD `f9170cf5c804e8a78e4ab5b39984fe1744140aa9`；Python 子模块 HEAD `547915f02428ee3f13dd184f9c00aa0679817c55`。开工只读重核 HEAD、状态及适用 AGENTS.md，不切回旧提交。
- 已有前端、读图、双路径全账号准入与模型能力等其他未提交改动；禁止覆盖、回滚、清理或混入本卡提交。
- 展示版已启用双路径；日志命名卷、非 root 权限、跨容器重建留存和有界查询已经实测。不要重复改造这些能力或关闭展示版来制造样本。
- 运行 `3b9fec37-652b-4ac9-b21d-1921cd0c527b`：初读约 4.024 秒，sufficient，无修复；随后 ModelClientError。
- 运行 `40615418-6c9b-47bf-b73b-3c1472ed6638`：复用 sufficient 视觉结果约 1 毫秒；随后 ModelClientError。
- 两次均为 auto、数据库 failed / agent_runtime_failed；最终路径、结果、核查和计量列为空，步骤为空。专用日志完整扫描零匹配。**空值不等于没有模型请求、零费用或尚未选路。**
- 当前证据不能确定是哪一个文字角色失败，更不能确定是截断、JSON、参数、超时或供应商问题。现有诊断不能追溯恢复两次错误对象中未落盘的 code/records。

## 3. 接线位置与允许文件

| 文件 | 本轮允许修改 |
| --- | --- |
| `starway-agent/agent/dual_path/model_client.py` | 仅在必要时导出从现有固定错误表派生的只读错误码集合；不改调用、解析、结算与恢复逻辑 |
| `starway-agent/services/answer_diagnostics.py` | 新增封闭的双路径阶段/失败事件、安全投影及终局槽位；复用原请求对象和 sink |
| `starway-agent/services/dual_path_runtime_bridge.py` | 为 StepRecorder 增加默认不启用的同步观察回调，在现有校验/登记后通知；不改编号、返回值或协议步骤 |
| `starway-agent/services/runtime_executor.py` | 接入请求级观察；领域失败时先记固定诊断再原样抛错；不提前发送步骤或改发布流程 |
| `starway-agent/services/runtime_stream_service.py` | 仅补安全日志分类，识别已知 ModelClientError 的合法固定码；不改公开错误帧 |
| `deploy/inspect_run.py` | 容器与宿主投影同步识别新事件，保持现有前置限额、总期限和进程回收 |
| `starway-agent/tests/test_answer_diagnostics.py`、`test_runtime_executor.py`、`test_runtime_stream_service.py`、`test_dual_path_runtime_bridge.py`、`test_dual_path_model_client.py` | 按实际修改增加承重及正反对照，已有断言不删不降级 |
| `deploy/test_inspect_run.py` | 新事件完整往返、敏感值与截断对照 |
| `deploy/README.md`、本卡、`docs/README.md`、原回答出口执行卡 | 新事件说明、证据、限制与状态；历史报告不重写成通过 |

不改 Go、前端、数据库/迁移、HTTP/SSE/NDJSON 契约、runtime_factory 选路和领域算法；不新增依赖、配置开关、公开日志接口或持久化计量表。确需其他路径先报告理由，不自行扩范围。

## 4. 具体实现契约

### F1：只识别已知固定错误，不信任任意异常的 code

`ModelClientError` 本来就有 code 和 records。日志分类只对这个明确的已知类型，读取并二次校验 code：类型必须是普通字符串，值必须属于调用层现有固定错误表；未知或读取失败仍记 `unclassified`。若导出错误码集合，必须从该表派生，不另写一份业务错误码来源。

保留已有 RuntimeWorkflowExecutionError 日志分类。其他异常即使自带 code，也不能直接回显。不得读取 str(exc)、args、repr、HTTP 响应正文或递归展开异常链；异常对象及记录不得被修改。

只改变日志可见性：原异常仍走既有 `_WorkflowFailure`、终止收口及公开错误映射。**不得直接把内部细分码塞进公开事件、改变数据库 error_code 或增加成功帧。**

### F2：阶段事实在发生时写日志，不等领域成功返回

复用现有 StepRecorder 和它已经校验过的 RecordedStep。新增可选同步观察回调：原校验与登记成功后才通知诊断；不认识的 fact 仍按原行为处理，原业务校验异常照旧传播。观察回调自身失败只能产生固定安全诊断，不能反向破坏登记或业务结果。

在 Runtime 执行器为每次请求接入同一 AnswerDiagnostics。新增 `dual_path_stage` 事件，只包含受控 role、stage、status、原 step sequence 和可空 duration_ms；不复制 action 参数、evidence_refs、问题或工具返回。

开始、成功、失败、跳过必须是实际观察，不可补造。日志立即记录，但协议步骤仍按既有位置转换/交付，不提前 yield、不新增 await、不绕过既有步骤校验。

分别保留“最后领域模型阶段”与实际模型尝试中的 role；工具阶段不能悄悄覆盖成模型失败角色。最后一条若是 succeeded，只能叫“最后观察到的成功阶段”，不得据此认定它是故障点。A/B 并发各自持有观察状态，不用全局可变字典。

### F3：失败没有主结果，也必须有专用终局证据

在 `_stream_dual_path` 的领域准备/执行失败出口记录一次 `dual_path_failure`，随后原样抛出。取消和生成器关闭保持既有语义，不包装为 ModelClientError。无阶段/无 records 的前置失败也能留下记录，未知字段为 null，并说明记录不可用。

失败事件包含基础关联字段，以及：

- `failure_kind`：固定 `model_client_error / other_error`；code 使用 F1 的固定校验结果。
- 最后已观察的领域阶段摘要：role/stage/status，可全部未知；字段名称明确是观察，不假称根因。
- `records_scope="failed_operation"`：attempts 仅来自这次错误携带的 records，不是该运行的完整调用账本。
- `attempt_records_count`：可核对的记录条数；没有可用记录时明确 unknown/不可用，不据此宣称零请求。合法的空 tuple 与坏形状要区分。
- `attempts`：最多 3 条，按原次序安全投影；超限必须有 `attempts_truncated=true`，不得扩大读取量或记录全部对象。
- 请求级 `truncated`：保留原事件上限的截断事实。

每条尝试只允许：role、attempt_kind、outcome、finish_label、failure_code、duration_ms，以及已有 charge 的 charged_tokens/source/is_estimated。所有字段严格校验，未知用 null/固定 unknown，不改写为已知 0 或 false。duration 必须是有限非负数且有范围上限；bool 不当整数。

role 取既有角色枚举；attempt_kind 取 original/technical_retry/format_repair；outcome 与 finish_label 从传输层现有封闭标签核对，不打印供应商未知原值。charge 是程序结算事实，可能是保守估算，不是账单；不得由字符数估 token，也不从尝试记录数回填数据库计量。

不记录 model 自由文本、版本自由文本、消息/正文/推理、原验证错误、URL/签名、图像、用户名、Cookie、密钥或 SDK 对象。坏字段只报告固定字段名/计数；不能因校验诊断输入而抛出新业务异常。

### F4：终局保留、查询与旧日志兼容

- 仍沿用 schema_version=1 的兼容扩展及现有 8 KiB/128 条限制；为双路径失败保留终局槽位，记录最多一次。成功主结果 prepared 仍是另一种观察事实，不等于 Go 提交成功。
- 达到阶段事件上限时，失败终局仍应可写并带 truncated；不能因为原实现只给 legacy generation_end 留槽而再次丢掉失败。
- 产生端、容器投影、宿主投影同步识别两个新事件及严格字段类型。非法值必须在容器输出前被拒绝，不能等宿主过滤。用真实往返测试约束三处规则，不只断言源码有字段名。
- 旧事件、旧 JSONL、已知 structure/0/false/null 和原查询行为保持兼容；新增事件不能把历史正常行判坏。
- 不放松已有文件/单行/总字节/记录数/900 KiB 容器输出/1 MiB 宿主输出/15 秒总期限，不重新引入阻塞读取线程、无界 close 或后台进程泄漏。
- 日志、观察器、投影失败不得增加模型调用或覆盖原错误。任何诊断终态都不触发业务 Fail/Cancel/成功发布。

## 5. 必须通过的离线矩阵

只用假模型、合成异常和临时日志；目标用例不得 Skip。

| 场景 | 承重断言 |
| --- | --- |
| 真实执行器中 classifier 抛 ModelClientError | started/failed 和一次 failure 均在；固定码、角色及已有尝试可查；无 prepared/completed 假成功；原异常/收口行为不变 |
| simple_generator、solver、checker 分别失败 | 参数化验证阶段归属，不能所有失败都写 classifier 或归给最后工具 |
| 无 records 的前置失败；未知异常带敏感 code | 有失败记录但不伪造调用数；未知 code 不回显；原异常仍相同 |
| truncated、invalid、transport 三类错误 | 分别可见 model_output_truncated、model_output_invalid、一个已知 model_transport_*；不能都变成 unclassified |
| 一次格式修复或技术重试后失败 | 原尝试顺序、种类、已有结算保留；诊断开/关物理调用次数相同，不为了补诊断重试 |
| 失败→写 JSONL→容器筛选→宿主投影 | 使用生产写入器产生记录，正式扫描/投影仍保留 code、阶段、attempts 与截断标记；不是手工拼一条恰好合法的 JSON |
| A/B 交错、工具插入、上限、重复捕获 | 不串身份；工具不冒充模型故障点；保留终局且只写一次；最后 succeeded 不被改称失败 |
| 取消、局部/总期限、提前关闭、sink/观察器抛错 | 原取消与期限分类、返回行为不变；不误报业务成功、不覆盖第一错误、不额外调用 |
| 注入敏感哨兵及非法类型 | 控制台、专用文件、容器输出、宿主结果都无哨兵；同时有可关联的合法诊断，不能靠“全不写”通过 |
| simple/agent/补问成功、legacy 正常与失败 | 原事实、正文、计量、步骤顺序及错误帧保持一致；不把正常成功记成失败 |

至少一条失败集成用例通过真实 RunRoleModelClient + 假传输触发，而不是所有用例都直接调用诊断方法。失败阶段用真实 StepRecorder 接线，保持请求工厂的既有授权与版本绑定，不用手造“同 run_id 就可信”的捷径。

补一项离线行为反证即可：临时摘掉失败事件接线，执行器失败→正式日志查询的目标用例转红，正常成功对照仍绿；按字节还原后复绿。无需多轮全仓冻结或真实付费证明。

## 6. 验证、报告与后续

测试进程禁用 dotenv，只注入合成凭据、内存 SQLite 和不可达测试 Redis；不读取真实配置或密钥。临时目录用本轮工作区专用目录，避免已知 Windows 沙箱临时目录权限问题；只清理本轮自有临时资源，不动历史日志或用户进程。

最终统一验证一次（在项目根，实际新增测试同族纳入）：

```powershell
& 'starway-agent/.venv/Scripts/python.exe' -m pytest -q starway-agent/tests/test_answer_diagnostics.py starway-agent/tests/test_runtime_executor.py starway-agent/tests/test_runtime_stream_service.py starway-agent/tests/test_dual_path_runtime_bridge.py starway-agent/tests/test_dual_path_model_client.py
& 'starway-agent/.venv/Scripts/python.exe' -m unittest discover -s deploy -p 'test_*.py' -v
git diff --check
git -C starway-agent diff --check
```

每条命令立即保存退出码，失败停止，不用最后一条成功覆盖前面的失败。补改动文件语法与哨兵检查。保持 Runtime 无旧 Web 配置的导入自检通过；查询工具仍可仅用标准库运行，不为了共用枚举把整套模型/数据库依赖引入宿主 CLI。

本卡不动全局日志初始化和业务策略，默认不重跑 Python/Go 全量、race、前端构建或真实依赖集成。若实际需要越出此范围，先报告，不用追加全量代替范围审批。

报告只需：实际文件、矩阵用例与断言、真实数量/退出码、一次反证与还原、完整失败查询样例（只含合成数据）、源码是否改动了原调用和异常行为、限制及 Git 状态。明确这修复了诊断缺口，不代表已经知道或解决两次真实 ModelClientError 的业务根因。

交报告后停止。批准部署后仍只更新 Runtime，保留旧日志/镜像、确认零在途、验证健康及新增事件查询；不改双路径开关、不启用 RAG。等用户下一次正常使用留下细分证据，再讨论真正业务根因及定点修复，不自动追加付费重跑。

## 7. 本轮实施与验证结果（2026-10-19）

### 实际接线

- `MODEL_CLIENT_ERROR_CODES` 从 `model_client.py` 现有固定错误消息表派生；调用、解析、结算、重试均未改。
- `StepRecorder` 在原校验和登记成功后同步通知可选观察器；`RuntimeWorkflowExecutor` 为双路径主线复用请求级 `AnswerDiagnostics`。领域异常先写一次 `dual_path_failure`，随后原样抛出；取消和生成器关闭仍走原分支。阶段观察只记录 role/stage/status/sequence/duration，不写 action/evidence/body。
- 失败事件仅投影已知固定错误码及失败对象已有的最多三条真实 `ModelCallRecord` 安全字段。未知异常 code、正文、版本、模型名和异常文本不落日志；合法空 records 与不可用记录形状分开表达。`generation_end` 与双路径失败各保留终局槽位。
- 容器扫描器和宿主查询器都识别并验证新事件。嵌套尝试字段按已知 schema 校验、额外字段只从输出投影中剥离；非法已知字段仍整条拒绝。错误码集合已核对与来源表完全一致。查询往返使用生产 JSONL handler 写入，经过容器 reader 后再由宿主投影，不是手工伪造生产输出。
- Runtime 日志分类只为真实 `ModelClientError` 显示已知固定码；未知异常自带的 code 不回显。公开错误帧、数据库终态、请求/模型/预算/重试行为未改。

### 离线证据

- 最终定向命令：`starway-agent/.venv/Scripts/python.exe -m pytest -q` 加本卡五个目标文件（`test_answer_diagnostics.py`、`test_runtime_executor.py`、`test_runtime_stream_service.py`、`test_dual_path_runtime_bridge.py`、`test_dual_path_model_client.py`），**220 passed，0 failed，0 skipped，退出码 0**。测试进程禁用 dotenv，使用进程级合成凭据、内存 SQLite、不可达的测试 Redis；无模型或真实服务请求。pytest-asyncio 在沙箱内无法创建 Windows 本地 socketpair，测试体未启动；同一命令经正常测试权限运行通过。
- 查询/部署离线命令：`python -m unittest discover -s deploy -p 'test_*.py' -v`，最终 **54 tests，OK，退出码 0**。首轮曾因测试输入含未知嵌套字段而整条拒绝（1 failure）；修正为剥离未知字段但继续验证/保留合法诊断后完整重跑通过。
- 语法检查：本卡所有修改的 Python 源码与测试 `py_compile`，退出码 0。`git diff --check` 与 `git -C starway-agent diff --check` 均退出码 0；Git 仅提示既有 LF/CRLF 转换，不是空白错误。
- 反证：暂时停用执行器失败事件接线后，目标测试在“缺少 `dual_path_failure`”行为断言处失败，退出码 1；同次运行的既有正常主线对照 **1 passed**。恢复接线后目标用例 **1 passed**，`runtime_executor.py` SHA-256 回到并匹配反证前的 `EA6B1CA96C55F8BD8D726CEDA693E3B851F7E625A653755516E9FD338C8E193A`。反证补丁仅在本机工作树短暂存在，未暂存。
- 真实 `RunRoleModelClient` + 假 `SingleShotModelTransport` 用例生成一次受控传输错误，并检查实际结算记录的角色、种类、固定码和 conservative charge 投影；运行器失败接线另有真实 `RuntimeWorkflowExecutor`/`StepRecorder` 行为测试。生产 writer → 容器筛选 → 宿主投影往返测试通过。模型客户端、Runtime 公开失败帧、步骤回调失败安全性及未知 code 不泄漏均在最终定向集内。
- 本轮新测试目标均非 Skip。没有运行 Python 全量、Go 全量或 race；按本卡边界不重跑全量，race 环境状态仍为未验证。本轮没有改 Go、协议、迁移、配置或生产环境。

实际定向命令（pytest 的 basetemp 是本轮专用目录，验证后已清理）：

```powershell
& '.\.venv\Scripts\python.exe' -m pytest -q --basetemp D:\computer\project\.tmp-dual-path-final-targeted2 tests/test_answer_diagnostics.py tests/test_runtime_executor.py tests/test_runtime_stream_service.py tests/test_dual_path_runtime_bridge.py tests/test_dual_path_model_client.py
& '.\starway-agent\.venv\Scripts\python.exe' -m unittest discover -s deploy -p 'test_*.py' -v
```

pytest 进程环境额外设置 `PYTHON_DOTENV_DISABLED=1`、合成 API/JWT 占位、内存 SQLite 与不可达测试 Redis；未读取 `.env`、未访问服务商端点。第一次 deploy 单测在本地输出过合成 rotation 文本，仅在终端测试输出，不写 app 日志或报告文件。

### 合成失败查询样例

以下是生产 writer 实际生成的失败事件形状；UUID 与异常内容均为合成数据，时间会随运行变化：

```json
{"schema_version":1,"timestamp":"2026-10-19T14:24:54.034980Z","request_id":"10000000-0000-4000-8000-000000000001","run_id":"20000000-0000-4000-8000-000000000002","seq":2,"elapsed_ms":0,"event":"dual_path_failure","failure_kind":"model_client_error","failure_code":"model_output_invalid","last_observed_role":"classifier","last_observed_stage":"classifying","last_observed_status":"failed","records_scope":"failed_operation","attempt_records_available":true,"attempt_records_count":0,"attempts":[],"attempts_truncated":false,"truncated":false}
```

这条记录表示错误对象携带了合法空 tuple；它只证明该失败对象没有尝试记录，不证明运行期间没有模型请求。实际查询仍按 UUID 使用既有 `deploy/inspect_run.py`；不会改变查询权限和输出上限。

### 停点与限制

- 只补齐诊断可见性，**不代表已知道或解决两次历史 `ModelClientError` 的业务根因**；历史日志无法恢复未记录的错误对象。
- 未部署、未重启、未真实复放或付费调用，未触碰真实环境变量、数据库、Redis、对象存储和历史 app 日志。没有暂存或提交，也未更新 gitlink。
- 全仓状态原本含其他用户改动；本轮只改本卡列出的 Python 诊断/测试、查询工具/测试与说明文档，未清理或回滚其他差异。

### 最终源码哈希（SHA-256）

```text
starway-agent/agent/dual_path/model_client.py 2507487B67613EA9E59781D63C75E2B30E087C6C1AD1745DE183F2CBF8968129
starway-agent/services/answer_diagnostics.py 911A701425FA7AEB6DF04721F982BD2B96F1CEAB1CD4C8C35152543384B8D615
starway-agent/services/dual_path_runtime_bridge.py 307EF480F64D0FABF039A4D2AF7AA763FBDB447D1465612D94C99DA0B4E32CE8
starway-agent/services/runtime_executor.py EA6B1CA96C55F8BD8D726CEDA693E3B851F7E625A653755516E9FD338C8E193A
starway-agent/services/runtime_stream_service.py 588131C1C774EBA7089AE11EAAB3C0961D4D8FA4E538B92BBDE747FA2863292C
starway-agent/tests/test_answer_diagnostics.py 35153D8467955883BCE7A66CF82F74EE77DD2548D91319056EF0626414E6C1F0
starway-agent/tests/test_runtime_executor.py 9AD302BD0EA438204CA148D320F6F1E1D195B2632D44496CE2FA7AC9AE095BDE
starway-agent/tests/test_runtime_stream_service.py CDA79A68868B0A1BBC6E5E3FDD9FCB5B2234E7D98869FB16DD745EA28252D904
starway-agent/tests/test_dual_path_runtime_bridge.py 9A4D302984446427AC329C7A9ECBD23EC84ADE4F3C2695FC3DA00565E9458437
starway-agent/tests/test_dual_path_model_client.py 62B6C3A42F634304CC46DEDCF0301A002EB5F4A8DF5734258EF11DD6B7B72046
deploy/inspect_run.py 43ECDD6C796963D3E107EC547F3DDBD8AEF329E9143EC6AD0B913B0BDD18C050
deploy/test_inspect_run.py 94714AE4CD42B0612D2D511B7D5991511ED6C5EEDEA4CAE8973544BFAF7439C2
deploy/README.md 9A21347A0577816E4287DCDBB6F57979E64695878E6896B716D50B317705E683
```

### 2026-10-20 复审补修增量

本节覆盖上述旧哈希和“容器/宿主均已剥离嵌套未知字段”的早期表述；它们只代表复审前字节，不应作为当前最终字节的验收依据。

- R1：容器 reader 在完成已知字段校验后，现为每条 attempt 显式重建白名单字典并替换原列表；合法的 `0`、`false`、`null` 均保留。部署测试将含 `model=SYNTHETIC_PRIVATE_MODEL_SENTINEL` 的合法事件送入容器 reader，检查原始 stdout、宿主投影均无哨兵，且记录仍在；将已知 `charged_tokens` 改成 bool 时容器与宿主均拒绝该行。
- R2：生产投影、容器校验、宿主校验同步接纳传输层实际固定标签 `refusal`、`empty_content`、`shape_invalid`、`content_too_large`、`content_encoding_invalid`；既有结束标签保留，未知值仍不会作为供应商原文输出。新增用例用生产 `_classify_response` 产生五种标签；查询器测试逐项通过容器与宿主。额外有一条真实 `RunRoleModelClient` + 假 transport，经正式 `RuntimeWorkflowExecutor` / `StepRecorder`、安全 JSONL writer、容器扫描器和宿主投影的非空 attempt 往返测试，实测 `refusal` 与已结算 token 记录一致。
- R3：保留通用 `last_observed_*`，另加 `last_model_*`。模型阶段仅从已登记且通过校验、role/stage 匹配的非 `call_tool` 步骤更新；`call_tool` 仍更新通用最近步骤，但绝不会冒充模型阶段。已知协议 action 全部保留，未知 action 不进入诊断事件。覆盖模型后接工具、只有 solver 工具、四种领域角色/阶段组合及 A/B 请求交错；终局状态原样保留（例如最后模型阶段可为 `succeeded`），不推断失败角色。

最终字节验证：

- `python -m pytest -q ... tests/test_answer_diagnostics.py tests/test_runtime_executor.py tests/test_dual_path_model_client.py`：135 passed，退出码 0。Windows 沙箱内的首次尝试卡在 pytest-asyncio 创建 socketpair；转用正常本机执行后完成。无真实模型或外部服务调用。
- `python -m unittest deploy.test_inspect_run -v`：13 tests OK，退出码 0。
- `python -m unittest discover -s deploy -p 'test_*.py' -v`：54 tests OK，退出码 0。沙箱内日志轮转测试曾因临时目录 ACL 报错，正常本机重跑全套通过。
- 对本轮五个 Python 源码/测试文件运行 `py_compile`：退出码 0；根仓库与子模块 `git diff --check`：退出码 0（仅 Git 对其他既有 CRLF 文件的换行提示，无空白错误）。
- 未跑 Python 全仓、Go 全仓或 race：此处是既有诊断功能的窄补修；Go 源码未改，race 仍按既有记录为环境阻塞、未验证。没有部署、提交或付费调用。

本轮涉及：`starway-agent/services/answer_diagnostics.py`、`starway-agent/tests/test_answer_diagnostics.py`、`starway-agent/tests/test_runtime_executor.py`、`deploy/inspect_run.py`、`deploy/test_inspect_run.py`，以及本报告。没有修改模型 transport、公开协议、Go 代码或真实环境。工作区未暂存、未提交；其他已有用户改动保留。

本轮最终字节 SHA-256：

```text
starway-agent/services/answer_diagnostics.py DB69BCB1A8AF3A1A3C3C5AB4D1D06D9442BFE584B9825DDA2E66F2E066E96640
starway-agent/tests/test_answer_diagnostics.py 206A828A3C2FB311FD6386DFA7E9CCF384D67892E92EB7AFBBCC90001BEAE60A
starway-agent/tests/test_runtime_executor.py 81FA7ED70B0CF987A23D7627A44D45C5CCB58BBDD40D242C0D8C2AA46F851CFE
deploy/inspect_run.py 42B1023BA8DFD487E4FC850B7025C1B6612DA31B81ABAEE9BFF41B8B4CA87900
deploy/test_inspect_run.py 01CB9EFEA58F949B1FB9537DBDD57D81A951092ABF4B0A101985F2E5849EE267
```

## 8. 2026-10-20 提交与部署

经用户单独批准，诊断源码及测试提交至 Python 子模块 `ad7ac0b5656bb04e89725cefe326bf7652a4954e`；查询工具、文档及 gitlink 提交至根仓库 `0cd91d15fd5e0b075145325282404b3952f6eff8`。其余已有改动未混入。

独立复审实测：原探针 10/10、五个目标文件 225 passed、部署离线测试 54 OK，均退出码 0；最新五项哈希一致。

部署前确认健康及在途运行数为 0，私密备份旧 Runtime 日志并保留回滚镜像。基于原运行镜像只覆盖五个已验收的诊断生产文件，不重建其他服务、不修改配置。部署后所有源码与预期清单一致，双路径 available、RAG disabled，日志卷和非 root 权限保持不变。

新合成失败标记 `5187cd1c-f53d-4a78-bd87-09bbfd0c2d3b` 的三条事件由正式查询工具读回：固定码、模型/工具阶段分离、非空 attempt 的 refusal 标签、已知 0/false 均保留。上次部署的旧合成标记仍可读到原两条事件。这些标记只写日志，不是业务运行、真实模型错误或答案质量证明。

未代用户复放任何真实/付费问题；等待用户正常使用后的新 run_id 定位真实根因。详情见[部署验收记录](../deploy/ANSWER_DIAGNOSTICS_DEPLOYMENT.md)。
