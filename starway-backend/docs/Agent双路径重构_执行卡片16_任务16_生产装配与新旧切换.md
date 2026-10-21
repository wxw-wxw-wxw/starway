# 执行卡片 16：任务 16——生产装配与新旧切换

生成日期：2026-10-13。

本卡可直接交给执行者。先完成已批准的任务 15 提交出口，再做任务 16 第一闸门只读取证并停下。第一闸门获批后，在白名单和冻结设计内自主集中实现、集中修补；开发期跑目标与受影响回归，冻结后每种语言的常规全量只安排一次。第二闸门人工验收前不提交任务 16、不更新 gitlink、不进入任务 17。

## §一 目标与非目标

### 1.1 要交付的能力

把已实现的预算、角色模型、上下文、六种工具、Skill、分类器、简化工作流、AgentLoop 和 RevisionController 接到正式 Runtime 工厂及 Go 正式装配。

- 默认仍走 legacy；仅显式配置的测试账号有资格使用 dual_path，不随机抽请求、不自动全量启用。
- 每请求创建独立的运行会话，只有一份 RunBudget、一份真实工具执行器及运行内状态；连接池、Redis、SDK/HTTP 连接和对象存储访问能力按既有生命周期共享。
- auto/concise 经真实分类；deep 直达 Agent、零分类请求；简化升级和核查修正沿用原预算、执行器、时限与来源。
- 初读、嵌入、图片观察及格式修复的真实模型请求都进入同一台账，实际开始才确认、开始后恰一次结算。
- Go 通用补问的来源正文、回答和必要消息引用真正进入 Python 角色装配，不能只在协议中搬运字段。
- 正式运行器交回真实领域签发的释放结果，沿用任务 14 的正文闸门、同步收口交接、身份核对、单次消费与终态复核。
- 新路径不可用或失败时固定拒绝，不再偷偷执行旧路径，不把 legacy 结果标成新核查通过。

“生产装配”指正式代码具备受控接线，不表示已做真实模型效果验收、已部署或已向用户开放。

### 1.2 必读材料

只读相关部分，不泛读全项目：

1. [协作规则](D:/computer/project/Starway_开发协作与学习规则.md)。
2. [冻结设计](D:/computer/project/starway-backend/docs/Agent双路径重构_设计冻结与面试知识.md)：§7～§18、§21。
3. [完整执行方案](D:/computer/project/starway-backend/docs/Agent双路径重构_完整执行方案.md)：任务 16、任务 17/18 边界、测试与提交纪律。
4. [任务 14 完整复盘](D:/computer/project/starway-backend/docs/Agent双路径重构_任务14_完整返工复盘与面试材料.md)：生命周期、发布、计量及同类出口审查；遇到具体边界再定位逐轮证据。
5. [任务 15 最终验收补证](D:/claude/config/jobs/6bb63194/tmp/t15/task15_final_acceptance_report.md)及其引用的第 3 版报告。任务 15 已获第二闸门批准，但本卡生成时仍未提交。

### 1.3 明确不做

- 不默认全量切换，不修改真实账号白名单或本机环境文件，不进行付费模型调用、线上影子双跑或供应商能力试探。
- 不修改协议版本 1.5，不新增数据库迁移，不改已执行迁移、public 约束或权威完成事务。
- 不另写预算、结算、核查、签发系统，不放宽 task 2/7/14 的安全守卫。
- 不重构 side/review/后台摘要和学习事件；兼容回归不是把它们改成双路径。
- 不实现前端、Docker、云部署、分布式调度或中间状态崩溃恢复；用户当前部署方向为本地，部署工作另卡处理。
- 不把本卡进程内正式工厂集成冒充任务 17 的完整跨进程端到端，也不提前做任务 18 全局文档同步。
- 不安装/更新工具依赖、不启动子代理、不写持久记忆、不删除/移动/覆盖任何既有 app 日志或证据。

## §二 前置提交出口与身份守卫

### 2.1 本卡生成时的真实现场

| 对象 | 目录 | 当前提交/状态 |
| --- | --- | --- |
| 根执行工作树 | `D:/computer/project/.claude/worktrees/ai-image-task1` | `e20088a681bf9daa8b221811d6ed091be46b1161`；任务 15 恰 22 个工程文件已暂存，未提交 |
| 执行子模块 | 上述目录的 `starway-agent` | `c4b5e4f6b59fe332423a97d42ec70abdc85f7fe5`；仅保留的未跟踪 logs |
| 根 gitlink | `160000 commit` | 同上子模块完整 SHA，任务 15 不更新它 |
| 主检出 | `D:/computer/project`，master | 不是执行目录；本卡文档保存在其 docs，不在这里实现工程代码 |

不要预填任务 15 未来提交 SHA，不把“已批准”写成“已提交”。若执行者收到卡片时已完成同内容提交，核实实际提交树、父提交和信息后只登记，不重复提交。

### 2.2 先完成已获批准的任务 15 出口

这是前置任务已有授权的提交，不是允许提前提交任务 16：

1. 先补任务 15 报告两处措辞：折叠反证实际有 5 个失败子用例；跨会话同 request_id 验证的是唯一预留等待后请求事实冲突，不是同会话活跃运行冲突。
2. 显式核对任务 15 的 22 文件清单、当前索引与工作树、冻结记录 `frozen_r3.txt` 加 `frozen_r3b.txt` 两测试覆盖项；其余 20 个文件不变。使用其已有最终验证证据，不为纯报告/提交再跑整套业务测试。
3. 仅根仓库提交已有任务 15 内容，固定信息：

```text
feat: 接入双路径主线业务与通用补问持久化（双路径任务15）
```

4. 不新建子模块提交、不暂存/更新 gitlink、不推送。记录实际完整根 SHA、父 SHA、子模块 HEAD 和 gitlink；任务 15 提交后进度为 15/18（83.33%）。
5. 只有前置出口已闭环、两仓跟踪文件暂存/未暂存差异为空，才开始任务 16 第一闸门。未跟踪 logs 保留披露，不称工作树完全洁净。

若字节、文件清单或身份出现非预期差异，保留现场并停下询问；不 reset/checkout/clean/stash、不切分支、不搬工程文件到主检出。

### 2.3 第一闸门记录身份

在执行工作树根逐条记录：branch、HEAD、status、diff、cached diff、git ls-tree HEAD starway-agent；对子模块同样记录 branch/HEAD/status/diff/cached diff。不要只记短 SHA。

证据目录：`D:/claude/config/jobs/6bb63194/tmp/t16/`。日志拒绝重名覆盖，任务 15 及更早证据只读保留。第一闸门允许仓库外报告/只读探针，不创建工程文件、不运行业务测试、不暂存任务 16。

## §三 第一闸门：必须一次性冻结的十项

下面是范围与行为要求，不是已经核实可直接调用的全套新签名。执行者必须以真实源码补齐签名、字段、依赖方向、固定错误码和构造例，交十项报告后停下：

1. 前置提交、完整身份、跟踪差异、各拟改/新增文件存在性和无用户改动重叠。
2. Go 默认旧路径、账号选择、Runtime 新能力就绪与 assembly 版本一致性的真值表；配置键、解析规则与启动固定时点。
3. Python 进程资源工厂与每请求会话的完整签名；首次 await 前的同步登记、请求冻结、重复登记和失败回滚。
4. classifier/simple/solver/checker/vision 配置与版本构造表；真实 SDK 重试关闭、能力记录、预留/窗口关系及当前未知项。
5. 六工具的真实生产依赖表：身份/授权来源、实际物理请求、计量边界、缺失策略、关闭归属；不能凭接口名称宣称已接通。
6. 普通/带图/通用继续/图片专用澄清四类 effective_question、初读、历史、Pin、条件、必要引用的装配例。
7. 三模式、分类补问、简化答案/补问/升级、Agent 核查/修正的调用顺序和真实签发链；特别列出当前接口缺口及最小补齐方案。
8. 全生命周期退出矩阵和资源所有权表，覆盖所有 await、交付/发布边界、取消、内部截止、关闭、收尾异常和迟到返回。
9. 测试矩阵、既有兼容范围、三项强制反证的唯一锚点/可达路径/行为首红/合法对照，以及两个语言的最终验证计划。
10. 文件白名单最终建议、每文件新增导包用途、导入守卫、具体环境/运行器/cwd/解释器和未证明事项。

尤其不能把实际 `MainRuntimeContext` 当成有 run_id 的对象；不能虚构同步工作快照、读客户端私有 policy，或混淆 AnswerMode 与 TokenBudgetPolicy.mode。

## §四 工程白名单草案：36 项

路径均相对执行工作树根。拟新增 6 项，其余为已有文件。第一闸门根据真实最小需要收敛；没有必要的文件不为凑数修改。范围外需求必须在第一闸门提出并获批，不能实现后才当作披露抵扣授权。

### 4.1 Python：24 项

| # | 文件 | 类型 | 限定用途 |
| ---: | --- | --- | --- |
| 1 | `starway-agent/agent/dual_path/runtime_factory.py` | 新增 | 纯运行装配、每请求会话、真实领域顺序与所有权 |
| 2 | `starway-agent/agent/dual_path/runtime_adapters.py` | 新增 | 初读单次计量、受控嵌入/课程及借用资源适配；不重写领域算法 |
| 3 | `starway-agent/tests/test_dual_path_runtime_factory.py` | 新增 | 正式工厂、模式/升级/核查/来源/并发/生命周期与反证 |
| 4 | `starway-agent/tests/test_dual_path_runtime_adapters.py` | 新增 | 实际物理请求、初读/嵌入/观察计量与权限边界 |
| 5 | `starway-agent/services/runtime_dependencies.py` | 修改 | 启动快照、共享资源、正式工厂、独立新能力健康及关闭链 |
| 6 | `starway-agent/tests/test_runtime_dependencies.py` | 修改 | 默认禁用、工厂启动/回滚/借用和就绪状态 |
| 7 | `starway-agent/services/runtime_executor.py` | 修改 | 单运行注入改为请求级获取；同步收口交接及实际运行会话 |
| 8 | `starway-agent/tests/test_runtime_executor.py` | 修改 | 入口登记、旧/新分支、初读三态及故障兼容 |
| 9 | `starway-agent/services/runtime_stream_service.py` | 修改 | 最小接收请求级会话关闭入口；保留任务 14 最终发布语义 |
| 10 | `starway-agent/tests/test_runtime_stream_service.py` | 修改 | 第一帧、末次等待、关闭/取消/迟到与共享服务并发 |
| 11 | `starway-agent/runtime_app.py` | 修改 | 新能力健康安全投影和真实 lifespan 接线，不增加外部业务接口 |
| 12 | `starway-agent/tests/test_runtime_app.py` | 修改 | 正式应用启动/健康/认证、关闭及 legacy 可用性 |
| 13 | `starway-agent/runtime_main.py` | 修改 | 仅在真实需要时适配正式工厂入口，不导入即联网 |
| 14 | `starway-agent/tests/test_runtime_dual_path_integration.py` | 修改 | 不再手工注入全部领域结果，走正式工厂和真实流服务 |
| 15 | `starway-agent/agent/dual_path/model_config.py` | 修改 | 必需的公开版本/配置装配缝；不放宽能力、不新增事实认证环境开关 |
| 16 | `starway-agent/tests/test_dual_path_model_config.py` | 修改 | 配置冻结、未知能力拒绝、旧默认与角色隔离 |
| 17 | `starway-agent/agent/dual_path/model_transport.py` | 修改 | 必需单次传输适配；保持 SDK 零隐式重试及 usage 安全映射 |
| 18 | `starway-agent/tests/test_dual_path_model_transport.py` | 修改 | 一次 HTTP、输出上限、多模态保序与 usage 对照 |
| 19 | `starway-agent/services/vision_analysis_service.py` | 修改 | 仅初读接线确需的公开能力；原三态/修复/复用规则不重写 |
| 20 | `starway-agent/tests/test_vision_analysis_service.py` | 修改 | 原初读兼容、修复上限和模型计量接线 |
| 21 | `starway-agent/agent/dual_path/simple_workflow.py` | 修改 | 分类补问确需的最小真实领域释放入口及全运行记录交接 |
| 22 | `starway-agent/tests/test_dual_path_simple_workflow.py` | 修改 | 新释放入口真实签发、来源/计量和旧路径对照；守卫只显式登记 |
| 23 | `starway-agent/services/dual_path_runtime_bridge.py` | 修改 | 仅新合法释放/全运行计量接线必要适配，不扩为裸候选放行 |
| 24 | `starway-agent/tests/test_dual_path_runtime_bridge.py` | 修改 | 签发、来源、计量与单次消费守卫不减弱 |

`runtime_adapters.py` 位于 dual_path 包内，避免包外业务直接依赖预算模块；不能用转导入躲避守卫。预算/usage、model_client、工具执行器、上下文仓储、AgentLoop/controller 生产源码不在此草案白名单；若真实复用缺接口，第一闸门申请最小扩展，不读其私有字段顶替公开接口。

### 4.2 Go：12 项

| # | 文件 | 类型 | 限定用途 |
| ---: | --- | --- | --- |
| 25 | `starway-backend/internal/config/config.go` | 修改 | 集中解析默认关闭、测试账号集合与必要 assembly 一致性配置 |
| 26 | `starway-backend/internal/config/config_test.go` | 修改 | 严格配置形状、默认关闭、重复/非法 UUID 及无凭据展示 |
| 27 | `starway-backend/internal/service/dual_path_admission.go` | 新增 | 实现现有 DualPathAdmission，固定配置加并发安全就绪视图 |
| 28 | `starway-backend/internal/service/dual_path_admission_test.go` | 新增 | allowlist/就绪/版本/禁用真值表，不造业务权威 map |
| 29 | `starway-backend/cmd/server/main.go` | 修改 | 同一 admission 注入提问与流服务，复用现有资源和关闭链 |
| 30 | `starway-backend/cmd/server/main_test.go` | 修改 | 正式装配默认及新能力不可用，不用真实模型 |
| 31 | `starway-backend/internal/service/conversation_service_test.go` | 修改 | 与任务 15 真实准入/重放/重试契约相容 |
| 32 | `starway-backend/internal/service/agent_run_stream_service_test.go` | 修改 | 已持久化选择、开始时快照、运行中不切换、无 fallback |
| 33 | `starway-backend/internal/agentruntime/client.go` | 修改 | 最小读取新能力健康与 assembly 标识，不改运行协议版本 |
| 34 | `starway-backend/internal/agentruntime/client_test.go` | 修改 | 新健康缺失/错误/不一致拒绝新能力，legacy 兼容 |
| 35 | `starway-backend/internal/agentruntime/health.go` | 修改 | 并发安全发布同一探测的完整就绪快照，原 Available 语义不变 |
| 36 | `starway-backend/internal/agentruntime/health_test.go` | 修改 | 健康快照一致性/失效/恢复与 race 对照 |

不修改 Task 15 仓储/Handler/迁移，不把旧测试整批搬迁，不删除既有有效用例。如果需要改 service 的生产签名，必须第一闸门说明为什么现有 Enabled(userID) 注入缝不够，再申请扩展。

## §五 配置、就绪、选择与回滚

### 5.1 配置草案及事实来源

- 复用已存在的 `AGENT_DUAL_PATH_ENABLED`，缺省 false。Python 角色配置继续用任务 7 的 `AGENT_DUAL_PATH_<ROLE>_...` 解析入口，不另建平行模型配置。
- Go 测试账号键建议 `AGENT_MAIN_DUAL_PATH_TEST_USER_IDS`：集中解析 canonical UUID 集合，空集合不给任何账号开放；不接受 `*`、百分比、每请求随机或模型选择账号。
- 账号键不放在模型解析器保留的 `AGENT_DUAL_PATH_` 角色命名空间里，避免 unknown_configuration_field；不能过滤未知角色键来假装修复配置。
- assembly 版本使用代码侧固定标识，第一闸门列真实值和兼容比较规则；模型/config/prompt/schema/Skill 各自版本仍读其真实来源，不用 assembly 标识覆盖它们。
- 不读/打印 .env 值；工厂显式接收环境映射的快照，启动后不再每轮读取 os.environ。报告只列键名、状态和非敏感版本。
- 多实例采用同部署配置和同版本制品的确定性账号规则；不宣称进程内集合可替代跨实例业务状态或能保证混版负载均衡一致。实际请求仍有严格协议、身份和能力拒绝。

### 5.2 双端新能力就绪

当前 Go `Available()` 和 Python workflow=available 只证明已有核心链可用，不证明双路径角色/初读/工具工厂完成装配。新增独立就绪字段必须两端同轮读写：

- Python 安全健康视图明确新能力 disabled/available/unavailable 与 assembly 标识；不泄露角色配置正文、URL、密钥或账号清单。
- Go 将同一次探测的就绪与版本作为一个并发安全快照读取。字段缺失/非法、探测失败/过期、版本不符，新能力不得认定 available。
- 就绪探测只验证本地装配/配置与既有必要依赖，零收费请求；“SDK 对象构造成功”不能冒充供应商能力或模型效果验证。
- 新能力构造失败不得把 legacy 的 model/workflow 可用状态伪报为新能力成功，也不应无故关闭仍可用的 legacy/side/review 资源。
- 可选记忆/课程/图片依赖的缺失策略逐项冻结：纯文字核心可用不等于所有工具可用；某工具未装配时按其既有固定码零物理调用，不塞永远成功的假适配器。

### 5.3 必须覆盖的选择表

| 持久化/请求事实 | 配置及能力 | 行为 |
| --- | --- | --- |
| 新提问，省略或 auto | 默认禁用/非测试账号 | 按任务 15 保存 legacy 的 NULL，不按已知 auto 新路径落库 |
| 新提问，concise/deep 或通用来源 | 无新能力资格 | 按既有固定 unavailable 拒绝，不能静默忽略用户模式 |
| 新提问，测试账号 | 显式启用且新能力就绪 | 准入 dual_path，保存明确模式，真实工厂执行 |
| 历史运行 AnswerMode=NULL | 后来开启新能力 | 永远 legacy，不追溯升级或补核查标签 |
| 新路径运行已持久化模式 | 开始前新能力不可用 | 固定拒绝，不回落 legacy、不重写运行事实 |
| 已开始的新路径运行 | 后续开关/健康变化 | 不替换其执行器、配置或预算；真实依赖故障仍按原冻结规则停止 |
| 相同请求重放 | 配置后来改变 | 保留任务 15 已冻结的事务内指纹/重放规则，零新增准入 |
| side/review | 任意新能力开关 | 仍原业务分支，新字段缺省不出现 |

回滚配置只影响后续新运行的选择，不改历史、不让已经选定的新运行转旧。请求总期限、用户取消或依赖关闭仍能终止当前运行；不把“冻结选择”解释为无视终态。

## §六 Python 正式工厂与请求级会话

### 6.1 必须解决的真实结构缺口

当前 `DualPathWorkflowDependencies` 只有 runner + 单份 DualPathRunBinding，而 RuntimeWorkflowExecutor 是进程共享对象。不能在 lifespan 里创建一个固定 run_id/budget/executor 供所有请求用，也不能在请求开始时重写共享字段。

第一闸门冻结最小请求级 provider/session 接口：

1. 进程工厂只持不可变配置与借用/拥有的共享资源。
2. `begin_dual_path_request(request)` 的正式路径同步取得本请求会话并核身份，先于第一帧、初读、上下文加载和任何运行器副作用。
3. 同步阶段只做严格冻结、配置/能力预检和无网络的运行对象构造；不能在同步函数中伪装 async I/O 已完成。
4. 本请求收口入口、会话、recorder、闭包和交付状态全是请求局部；重复登记受控拒绝，预检失败不占名额、不关闭别的预算。
5. 创建后的异步准备（context load/来源核对/策略装配）使用原剩余总期限，失败能释放已经取得的本请求资源。
6. 请求结束后有界关闭本请求拥有对象并移除登记；未退出任务继续在册且回收迟到结果，不按 run_id 留永久强引用集合。不在有效请求期间提早释放身份守卫依赖的资源。

若临时保留 Task 14 的显式测试注入形式，必须有真实正式 provider 用例；不能全部测试继续手工传一份绑定，正式入口仍 None。

### 6.2 统一预算与角色版本

- 复用 `RunBudgetLimits` 默认 12/18/20/3/120000 和 `VerificationReserve` 默认 1 模型/1 工具/12000 tokens；不新增一套计数，不把保护量当额外赠送。
- budget 在本次执行开始建立，覆盖初读、上下文等待、分类、升级、修正和收口前的实际调用；deadline 取请求真实剩余期限与主线总限的更严格值，用单调时钟锚定，不在首个模型调用后才开始计时。
- 本次来源继续/主动重试是新运行可有新预算；同一次简化升级/核查修正绝不重建 budget。
- 每个文字角色客户端使用该角色实际 prompt/schema 元数据；classifier/simple/solver/checker 不能全借 solver 版本。共享同一 executor/budget，solver 与 checker 按现有严格 binding 和 policy 身份要求构造。
- 复用 `SingleShotModelTransport`、`RunRoleModelClient` 和已批准结算算法；SDK `max_retries=0`，恢复上限在原调用层，不在工厂再套重试。
- 汇总初读/分类/生成/核查/工具模型事实，避免已知调用被漏报为 unknown 或只留下最后一段记录。确实混合的版本不能假冒一个单一角色版本，按现有协议可表达口径如实给值/未知，第一闸门列完整规则。

### 6.3 当前能力阻塞必须如实处理

本卡只依据当前代码记录，不宣称重新核对了供应商：`deepseek-flash/chat_thinking` 的 `output_limit_bounds_reasoning=None`，现有校验拒绝该未知模式；文字配置默认继承主线 thinking=true/high。

- 不把环境显式填写当“已核实能力”；不注入测试 capability 到生产，不改 unknown 为 true 求绿。
- 不自动关闭思考、缩小输出额度、换弱模型或默认 chat 以绕过拒绝。若用户以后另行授权模式/能力更新，另给事实和来源，不在此卡自行验证付费 API。
- 允许工程正向测试注入明确标注的测试能力记录；同时必须保留 shipped 记录下拒绝启用的负向对照。
- 正式工厂可以完成接线而当前默认思考配置仍不可就绪；报告分别标“装配实现完成”和“当前配置不可启用”，不能把测试放行写成真实模型可用。
- 物理窗口、允许生成总量、输出预留、真实参数支持和思考包含关系沿用任务 7 校验；usage 包含关系未知可保守结算，与输出上限约束未知不可启用是两回事。

## §七 初读、工具与来源闭环

### 7.1 初读模型计量不补记、不双记

当前初读 VisionLLMClient 返回 str，无法仅在服务返回后统计“调用一次”：一次格式修复会有两次物理请求，超时/取消也可能已开始。

- 复用 VisionAnalysisService 的下载、严格三态、最多一次格式修复和图片专用澄清/复用规则；通过本请求的单次客户端适配在真实发送边界 reserve→confirm→settle。
- 有可信 usage 使用真实映射；接口缺失如实保守估算。图片估算使用现有受控尺寸/估算器，不把 Base64 字符数当精确 token。
- 首次及修复分别计模型请求，初读不计工具；图片观察则使用现有组合预留，不能由工厂再套一次模型预留。
- 图片复用命中时零下载/零模型，不伪造新调用；图片非充分立即结束，零分类/solver/checker/后续工具，不能以无答案 completed 当已核查答案。
- 本地读图时限和外层总截止区分来源；取消先关闭同一 budget、开始后结算/未开始释放，迟到结果不能再触发分类。

### 7.2 六工具的接线责任

| 工具 | 正式依赖与不变量 |
| --- | --- |
| calculate | 复用安全 Sympy verifier 和真实批次适配，工具计 1、模型计 0，非任意执行 |
| load_skill | 每运行独立 RunSkillState，按实际 path simple/agent 初始化/受控升级；版本来自各条目，方法资料不当事实证据 |
| memory_search | 复用只读池/授权过滤及单次嵌入；嵌入必须经过已有计量门面，不能直连旧服务隐藏费用 |
| memory_detail | 身份、个性化开关和来源授权来自可信运行上下文；检索 off 不等于合法详情永久禁止 |
| course_search | 课程范围来自真实授权来源，默认空范围不是全课程；向量搜索如有嵌入只经传入门面，禁隐藏自动重试 |
| observe_image | Go 访问复核、既有安全下载器、真实视觉单次依赖和估算器四项同时接线，保留两秒授权总局部期限/签名时限/缓存身份 |

共享模型 SDK、向量 SDK、HTTP 客户端、只读池不得从私有字段“捞出来”；依赖工厂显式交给适配器。可复用连接，但不能把同步 embedding SDK 的线程取消说成远端调用已停止；台账修改留在事件循环，开始后仍收口，不能在线程里并发操作 RunBudget。

若课程库目前没有合法用户授权读取入口/真实数据面，或图片工具无法拿到 Go 内部访问地址及鉴权装配，必须第一闸门指出最小接口/文件需求；不得给全库权限、手工假数据或永久 unavailable 后宣称六工具全部正式接通。没有配置的可选能力可以固定拒绝，但已配置合法能力必须有真实适配正向测试。

工具 on_action 复用现有安全观察和封闭阶段表；步骤来自真实行动/真实模型阶段，不由模型正文自报。重放事实、观察失败诊断和失败关闭规则保持。报告区分安全记录实时交付还是完成后批量交付，不把缓冲步骤称实时进度。

### 7.3 通用补问真正影响下一次输入

- 请求已由 Go 权威来源仓储构造，Python 不按最近消息猜关联，不自己写库/改旧记录。
- `continuation_context.required_message_ids` 转成角色装配接受的 `(UUID, None)` 独立元组；协议没有版本时不伪造版本。
- 原题、之前必要来源、本次回答逐字保留，effective_question 用既有受控构造规则；当前充分初读的完整有效题面/必要条件应进入本轮，不只传 vision_state。
- classifier/simple/solver/checker 分别按允许通道装配必要来源；角色没有装配某 Pin 时，不用 Pin 编号抵扣历史引用。
- 真实 MainRuntimeContext 历史、Pin 及资料 source/version 来自既有只读仓储；required refs 必须在最终实际 SDK 消息里被其完整来源满足。
- 缺来源、超过轮数/硬预算明确拒绝，零部分输出，不加大窗口、不截断题干/Pin/必要条件、不用 Go best-effort 自检替代 Python 权威保留检查。
- 通用继续有图按冻结规则重新初读；不能扩大图片专用复用范围，或拿 compact 历史图投影冒充完整当前初读。

## §八 真实执行顺序与释放权威

1. 固定配置/选择，同步建立本请求会话和收口入口，核真实 executor/budget/run_id/mode。
2. 过图片初读三态；只在 sufficient 后继续。纯文字不伪造视觉状态。
3. 加载真实主线上下文、冻结来源并创建角色请求。
4. auto/concise 调真实 select_execution_path；deep 直接 Agent，不为它提前装配或调用分类模型。
5. 简单路径调用真实 SimpleWorkflow；升级用真实 SimpleUpgradeHandoff 和公开 from_upgrade(solver_policy=...)，原工具执行器/预算/Skill 状态不换。
6. Agent 交给真实 RevisionController；controller 自建 checker、借用 loop；核查轮次/工具/模型沿用各真实开始点，不额外计一轮。
7. 只交回真实、当前运行签发的领域释放。未经核查 AgentLoopCandidateResult、UpgradeResult、手工同类型 DTO 不能进正式正文。
8. 由既有桥接及 RuntimeStreamService 在末次等待后复查终态再编码交付；完成后再由所有者释放本请求资源。

当前 classifier 的 ClarificationSelection 不是已签发的 ClarificationResult；不能手工铸造绑定通过桥接。第一闸门必须给一个最小真实领域入口，将实际分类补问转为真实补问释放、冻结原预算/调用事实；不能为补问再调用生成器或核查器来“凑一个合法结果”。此入口不放宽裸候选/外部伪造结果拒绝。

`runner` 返回不等于流服务已完成发布。禁止 runner 的 finally 先 aclose 工具执行器/loop，导致桥接或最终 guard 必然看到 closed。关闭所有权应延续到成功终帧真实交付、终止性失败或生成器关闭之后；若设计需要新的请求级异步 cleanup 字段，第一闸门冻结完整签名及归属，复用原有有界机制。

## §九 生命周期一次性审查

实施前建立矩阵，按下列阶段×信号核对，不机械每格一用例，但所有可达故障出口都有处理点及承重证据：

- 阶段：启动部分构造；请求同步预检；已登记未首帧；初读；上下文/来源等待；模型/工具执行；已签发 runner 未返回；步骤转换/交付；主结果排队；Pin 终局等待；编码拒绝；终帧交付；正常关闭/迟到回收。
- 信号：外部取消（含收口期间再次取消）；内部总截止；依赖自己的 TimeoutError；budget 关闭/超支；共享依赖关闭；协议拒绝；回调/撤销/关闭自身失败；显式 aclose。

冻结不变量：

1. 预算终态优先 token_overdrawn→budget_closed→deadline_reached，外部 CancelledError 原样传播且清理不覆盖它；内部截止不能被下层取消关预算改判。
2. 已开始模型恰一次结算，未开始释放；不得由 factory 重结算 model_client/工具门面的预留。
3. 所有本请求任务先登记归属再等待；取消/关闭收口有 1.0s 上限，不二次无界 gather，未退出继续在册，迟到只回收不发布/不恢复。
4. 失败/取消/编码/观察不完整均按真实对象同一性撤销签发；弱引用自动回收不替代立即撤销；成功单次消费。
5. 不关闭借用共享资源。请求拥有 loop、controller、角色 facade、工具状态/证据/cache；进程拥有连接池/SDK/HTTP。具体顺序由第一闸门核实，关闭一个失败仍尝试其余。
6. 成功释放的冻结计量/版本/正文不受后续收尾或活动 budget 变化污染；成功终帧之后正常关闭不当失败。
7. A/B 共用一个进程工厂和流服务，取消/关闭/失败 A 只影响 A。相同 run_id 重复请求需拒绝或走既有正式幂等边界，不静默替换在途会话。
8. 诊断只用固定标签/类型/数字，关闭或撤销失败不静默，也不显示原 SDK/连接异常、正文、图片地址或线程局部变量。

## §十 自动化承重矩阵与三项反证

### 10.1 测试不能只证明“接口被调用”

正向用真实工厂、真实 RunBudget、真实工具执行器/Skill/上下文 builder、真实分类/简化/Agent/controller、真实流服务；模型只在最末单次传输使用可计数假 SDK 或 localhost MockTransport。不要 mock 掉本卡要证明的台账、来源装配、签发或发布守卫。

| 组 | 必需目标与对照 |
| --- | --- |
| A | default off 零新增双路径客户端/会话且不校验残留角色坏配置；legacy main/side/review 正常 |
| B | 测试账号/非名单、空名单、非法配置、健康缺字段/不可用/版本不符；真实业务准入零误开放 |
| C | 运行开始选择快照；切开关不改已开始链；旧记录仍 legacy；新路径失败零 legacy runner |
| D | 正式 runtime_main/lifespan 构造的新 provider 实际可被请求用，不是测试专用 factory |
| E | auto 简化答案/补问；concise 风险 Agent；deep 零分类；分类补问零额外生成/核查并真实签发 |
| F | 简化升级同 budget/executor/剩余额度，已有一份 Skill 可升级到两份，不能重置 token/12 轮限 |
| G | 真实 Agent approved、一次/两次修正与最终失败；候选零 delta，仅真实当前代次释放 |
| H | 初读首次/修复/超时/取消/复用/三态；物理请求数与模型台账逐项一致，初读工具数 0 |
| I | 六工具真实 executor 调用；嵌入/观察模型额外计数一次；课程授权过滤；缺依赖零网络/错误固定 |
| J | 通用继续 required refs 真到 SDK；缺一个来源/超窗拒绝；完整 Pin；画像/探索过程不混入 checker |
| K | 多角色真实请求版本、SDK max_retries=0、合法 total/缺 usage 保守、余额/核查保护阻断零后续请求 |
| L | A/B 并发共用服务、初读与 Pin 等待取消、第一帧停读、吞取消迟到、重复关闭与 owned 资源释放 |
| M | 部分启动失败逆序回滚、自建/借用资源边界、请求登记回收、有强引用的失败结果资格立即撤销 |
| N | 安全异常展示/warnings/stdout/stderr/日志、敏感扫描正负控制；协议 1.5 双向黄金与旧缺省字节 |

所有本卡必需新用例零 Skip。真实 PG/Redis/对象存储接线可使用已批准测试环境或明确注入的末端资源；分别标清真正外部命中、fake 和未完成，不能把 localhost 模型叫真实供应商。

### 10.2 三项强制行为反证

第一闸门先定真实唯一锚点；未实现前不编造行号。每项：基线绿→单点良构变异→目标先在业务事实/真实调用/台账断言转红→合法对照仍绿→按字节恢复→复绿。

1. **账号选择承重**：单点摘掉账号 membership 条件，其余 enabled/ready/version 保持合法。目标：非名单账号本应不准入，新路径真实物理请求/保存事实变了而红；合法名单对照不受影响。不能只测某个 helper 返回 bool。
2. **隐含模型计量承重**：摘掉新初读适配器真实发送边界唯一 confirm，不删工具执行器原计量。目标先断实际 HTTP==1，再断同运行 model_requests_started==1/恰一次 charge/in_flight==0；红必须在真实台账，不是 import/type/语法错误。纯文字或复用零初读对照仍绿。
3. **必要来源转交承重**：摘掉正式工厂把 continuation required refs 传入 RoleContextRequest 的唯一赋值。夹具用超软未超硬且必须保留的完整轮，记录真实 SDK 消息；目标红在必要原题/补充的完整来源被丢或缺来源未拒绝，普通非来源题对照绿。不能只断请求字段非空。

故障注入取消/并发用例覆盖生命周期，不要求每个矩阵格再跑一套补丁。若变异被另一个正确守卫挡住导致目标绿，记“反证无效”，收紧夹具/断言，不放宽实现、不把编译失败或其他子用例红计通过。

反证驱动须确认目标/对照自己的结果行、非零命中、真实退出码、锚点恰 1 次、补丁字节确实变化、还原 SHA 一致；失败自身应非零退出。

## §十一 集中实现、一次冻结、减少重复全量

### 11.1 第一闸门批准后按顺序自主推进

1. 仓库外落盘 wiring/selection/ownership/exit/test 矩阵，先补行为目标和正向对照。
2. 集中完成进程工厂、请求级会话、绑定/关闭责任，再完成模型/初读/工具单次适配。
3. 完成真实三模式、分类补问、升级、核查和必要来源装配。
4. 完成 Go 配置、账号 admission、双端新能力就绪及正式 main.go/lifespan 接线。
5. 一次性审查 §九 的所有同类出口；开发期只跑定向目标和受影响回归，有问题一次批量修同类缺口。
6. 做三项反证、并发/生命周期重复验证和跨语言黄金；格式、行尾、安全扫描先收口。
7. 冻结全部实际工程文件后运行最终链。最终链失败时先批量归因，明确哪些冻结字节变了，再重跑其受影响链；不要每补一个小点立即重跑双方全量。
8. 生成第二闸门报告、复算冻结/索引并停下。实现中无需小修逐次人工复核，但扩白名单、改协议/能力事实/权限或真实付费调用仍需批准。

### 11.2 环境和运行器

Python cwd 为执行子模块；现有解释器候选 `D:/computer/project/starway-agent/.venv/Scripts/python.exe`，先记录实际 sys.executable 和版本。复用此前测试进程环境链，不复制/写 .env；假密钥、导入期 SQLite、测试 Redis db15、只读 starway_test DSN 按现有守卫使用，第一闸门给出确切链。Go cwd 为执行工作树 starway-backend。

运行器放仓库外；环境/解释器/cwd 缺失立即非零退出；日志名拒空、路径分隔符/..、非法字符和已有文件。每条命令把真实退出码保存，不由 “N passed” 推断，不让 tee/最后成功命令吞失败。

### 11.3 冻结后的最终链

第一闸门用实际存在的文件/正则替换下列范围，不能把说明性尖括号原样执行：

**Python：**

1. 新工厂/适配器及所有受影响测试 collect-only，确认非零命中。
2. 上述聚焦 `-q -rs`；受影响 dual_path + Runtime/初读/记忆/legacy/side/review 明确回归集合，避免先整仓再紧接全量重复。
3. 关键并发/生命周期定向重复 3 次，各次目标命中数及退出码单独落盘。
4. 双向同源跨语言黄金定向验证；不得为取绿跳过一方向。
5. Python 全量 `-q -rs` 一次。既有 Redis 条件 Skip 逐条登记，新装配必需用例不能混入这些 Skip 当完成。

**Go：**

```powershell
go test -list '<冻结的任务16目标正则>' ./internal/config ./internal/agentruntime ./internal/service ./cmd/server
go test -count=1 -v -run '<同一目标正则>' ./internal/config ./internal/agentruntime ./internal/service ./cmd/server
go test -count=1 -run '<受影响旧路径/准入/选择兼容正则>' ./internal/agentruntime ./internal/service ./cmd/server
go test -count=1 ./...
go vet ./...
go build ./...
go test -race -count=1 ./internal/config ./internal/agentruntime ./internal/service
go test -race -count=3 -run '<新就绪快照/选择固定/并发装配正则>' ./internal/agentruntime ./internal/service ./cmd/server
```

常规全量和 race 承担不同性质，不互相替代。仓储/Handler 源码未变时不另追加一次 repository 整包 race；可引用 Task 15 同字节已通过证据并标时间/范围，Go 常规 ./... 仍包含其回归。不要把范围内没有命中/全部 Skip 写全绿。

Go/Python 全量如需同库资源不并行争用；PG 测试写入仅 Go 已批准隔离夹具、Python 只读；不得清 public 历史残留求绿。新资源先登记精确归属、独占随机名、独立有界清理、报告残留。所有 app 日志保留未暂存。

最终 `gofmt -l` 改动 Go 文件无输出；两仓 diff/check 与 cached/check 为 0；新文件纯 LF 且末尾 LF，已有文件不顺手全仓换行；索引原始 blob 与工作树逐字节一致，不能只说“归一化之后相同”。跑前/跑后 SHA 不变。

冻结后若只修报告，不跑业务全量；只有测试字节变更则补其定向证据及准确说明复用哪些生产同字节旧证据，避免虚称旧全量覆盖新测试。生产字节改变则重跑对应语言最终全量一次，未变语言证据可明确复用。

## §十二 第二闸门与提交出口

### 12.1 最终报告十二项

1. 前置任务 15 实际提交、两端身份、实际白名单/每文件规模与导包。
2. 最终配置键、默认值、账号/就绪/版本选择表及安全健康载荷。
3. 进程资源与每请求会话完整构造例、同步交接、公开 binding 对象同一性。
4. 五角色型号/模式/输出限制/能力记录/版本表；当前 shipped 拒绝项和测试注入严格区分。
5. 初读、格式修复、嵌入、六工具真实请求及同 budget 计量表，已知值/估算/缺失事实。
6. 三模式、真实分类补问、简化升级、Agent 核查/修正释放证据，不手工构造权威结果。
7. 通用补问 required refs 到实际 SDK 的完整链；Pin/图/条件/历史和超限拒绝。
8. 全退出矩阵、所有权、取消/期限归因、发布/单次消费/立即撤销与并发隔离证据。
9. 命令、cwd/工具链、退出码、命中/PASS/FAIL/SKIP 和真实依赖命中；失败过程如实保留。
10. 三项反证首失败行为、目标/对照结果、变化/恢复 SHA；无效反证/测试夹具缺陷单独披露。
11. 敏感扫描正/负控制、动态泄漏测试、资源/日志保留、冻结与索引原始字节核对。
12. 未证明项、范围偏差、当前配置实际可否启用、未提交状态和进度。

任务 16 第二闸门未批准前，进度仍 **15/18**。能力记录不允许当前思考模式时如实写不可启用，不宣称真实模型效果验证、默认已切新链或任务 17 完成。

### 12.2 获第二闸门批准后才提交

本卡预计两仓改动：先子模块，后根 Go 内容与 gitlink；全部显式字面路径 git add，提交前核实际清单/冻结/索引/--check，不把文档、证据、日志、环境或无关修改入索引。

子模块固定信息：

```text
feat: 装配双路径主线运行工厂与共享资源生命周期（双路径任务16）
```

根仓库固定信息：

```text
feat: 接入双路径测试账号选择与正式生产装配（双路径任务16）
```

根提交含获批 Go 文件和子模块实际新指针，核 gitlink == 子模块 HEAD；不能先写入预期 SHA。记录完整两端提交、真实选择配置和未跟踪日志。提交后进度 **16/18（88.89%）**。

不推送、不合并、不切分支、不清理工作树，不进入任务 17，不开启真实付费模型评测或改默认选择。下一卡由用户另行要求。

## §十三 可直接发给执行者的启动指令

读取本卡。先按 §二完成已批准的任务 15 根仓库提交出口并核完整 SHA/gitlink；若已提交同内容只核对不重复。随后按 §三完成任务 16 十项第一闸门只读报告，重点一次性核准请求级工厂、初读/隐含模型计量、必要来源转交、真实分类补问签发、双端就绪与资源所有权。

现在不创建任务 16 工程文件、不实现、不运行业务测试、不暂存任务 16。提交第一闸门报告后停下等待批准。获批后在冻结白名单内集中自主实现与补修，冻结后各语言一次常规全量，做到第二闸门完整报告再停；最终人工验收之前不提交任务 16、不更新 gitlink、不进入任务 17。
