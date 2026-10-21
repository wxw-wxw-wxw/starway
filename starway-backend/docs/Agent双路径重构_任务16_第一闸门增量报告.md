# Agent 双路径重构 · 任务 16 第一闸门增量报告

日期：2026-10-14  
用途：补充第一闸门原报告，不替代、不改写原报告；本版纳入评审修订与 2026-10-14 第一闸门批准裁决。  
范围：原始部分为只读源码/元数据核对与方案冻结；第一闸门批准后允许按 40 项有效白名单实现。任务 16 仍未提交、未推送、未更新 gitlink、未进入任务 17。

原第一闸门报告保留。任务 15 的批准提交出口已完成，根仓库提交为 `7cbf6880bc46a5d237d4f23cf3973004b2358396`，父提交 `e20088a681bf9daa8b221811d6ed091be46b1161`；子模块 HEAD 与根 gitlink 均为 `c4b5e4f6b59fe332423a97d42ec70abdc85f7fe5`。根仓库跟踪差异与暂存差异为空；子模块保留 8 个既有未跟踪 app 日志，不删除、不移动。当前进度 15/18，任务 16 实现开始，尚未暂存/提交。

## 第一闸门批准记录（2026-10-14）

用户已批准进入任务 16 实现，并将原卡片 36 项白名单扩为 40 项。新增 4 项仅限以下现有文件：`starway-agent/agent/dual_path/tool_adapters.py`、`starway-agent/agent/dual_path/tool_executor.py`、`starway-agent/tests/test_dual_path_tool_adapters.py`、`starway-agent/tests/test_dual_path_tool_executor.py`。批准职责是输出中立不可变结算事实、只转交原预算真实 `TokenCharge`、同步且每次最多一次观察；不得在工具层导入 `model_client`、重复预算操作、因 observer 故障静默丢记录继续发布，或伪造未知型号/版本。初读每个物理尝试分别记录；角色门面共享 SDK/transport/settings/policy/budget/executor 实例，solver/checker 版本分别通过真实守卫，Agent 正常入口使用 `for_route`/`from_upgrade`。

批准同时冻结两个独立进程、相反导入顺序的循环依赖冒烟验证；新增四文件纳入聚焦、受影响回归和冻结清单。任务 16 第二闸门完成前不提交、不更新 gitlink、不推送、不进入任务 17；默认旧路径、不改真实环境、不调用付费模型、不清理历史日志。

## 一、请求级工厂：完整接口、状态与两阶段时序

### 1.1 建议冻结的接口

接口放在获批新增的 `agent/dual_path/runtime_factory.py`；类名是任务 16 内部公开接口，不加入外部运行协议。

其中 `prepare_context()` / `bind_authorized_context()` 是本方案新增的请求级准备 API，已由第一闸门批准；它们只落在卡片已列的新增 `runtime_factory.py`（#1）内。终态回调 `close_request` 落在卡片已列的 `runtime_stream_service.py`（#9）内。工具侧 post-settlement 计量观察所需的 4 个扩展文件也已批准，实施边界见 §二与 §7.1；不得私自扩大职责或改用 executor 私有字段注入。

```python
class DualPathRequestFactory(Protocol):
    def begin(
        self, request: AgentRuntimeRequest
    ) -> "DualPathRequestSession": ...

    async def aclose(
        self, *, grace_seconds: float
    ) -> "FactoryCloseReport": ...


class DualPathRequestSession(Protocol):
    @property
    def run_id(self) -> UUID: ...

    @property
    def budget(self) -> RunBudget: ...

    @property
    def state(self) -> "RequestSessionState": ...

    def terminal_settler(self) -> RuntimeRunTerminalSettler: ...

    async def analyze_initial_images(
        self,
    ) -> VisionAnalysisResult | None: ...

    async def prepare_context(
        self, *, vision: VisionAnalysisResult | None
    ) -> "PreparedDualPathContext": ...

    def bind_authorized_context(
        self, prepared: "PreparedDualPathContext"
    ) -> None: ...

    async def run(
        self,
        *,
        on_step: Callable[[AgentRuntimeStep], None],
    ) -> object: ...

    def terminate(self, *, reason: "TerminalReason") -> None: ...

    async def aclose(
        self, *, reason: "TerminalReason", timeout_seconds: float
    ) -> "RequestCloseReport": ...
```

`PreparedDualPathContext` 是请求局部、冻结的数据包，不含第二份预算；至少含完整 `MainRuntimeContext`、可信来源快照、有效题面/必要条件、图片初读结果和构造 `TrustedToolContext` 所需的异步权限事实。它不允许调用方传入已构造的第二个 `RunBudget` 或替换 `request.run_id`。

`DualPathRequestFactory` 是 lifespan 级对象，只保存冻结的配置快照和共享资源借用/所有权表；`begin()` 是同步方法，不做 DB、Redis、HTTP 或模型 I/O。它以 `request.deadline_at` 与配置的主线总限取较早者：入口只读取一次 UTC 当前时间，将剩余秒数锚定到 `time.monotonic()`，同步创建唯一的 `RunBudget(deadline=monotonic_deadline, limits=RunBudgetLimits(), verification_reserve=VerificationReserve())`，同时创建活动会话与终态收口归属，并在返回前登记。卡片现有预算默认值为 12 solver turns、18 model requests、20 tool calls、3 verification turns、120000 tokens；verification reserve 为 1 model request、1 tool call、12000 tokens。超过/已过截止时返回既有固定 `deadline_reached`，不登记。

### 1.2 personalization 与工具上下文的一次性绑定

`personalization_enabled` 只能来自后续异步只读上下文加载。同步 `begin()` 不构造带“默认允许”值的 `TrustedToolContext`，也不构造 `ReadOnlyToolExecutor`。请求顺序如下：

1. `RuntimeStreamService` 首帧前同步调用现有 `RuntimeWorkflowExecutor.begin_dual_path_request(request)`。
2. **活动登记唯一归 `DualPathRequestFactory` 所有。** `RuntimeWorkflowExecutor` 不另建 session/settler 活动表，只把 factory 返回的不可变 handle 绑定到当前 invocation，并返回由 session 生成的 `RuntimeRunTerminalSettler`。factory 先校验 run_id/并发重复，再构造 provisional session；只在预算、settler、session 全部建成后一次性登记。失败时只关闭本次 provisional budget/自有对象，登记仍为零；不得留“预算建了但无人收口”的半状态。重复活动 `run_id` 返回固定 `dual_path_settler_already_handed_off`。
3. `_stream_dual_path` 从活动登记表取得同一 session。带图请求先经 `session.analyze_initial_images()`；非充分结果立即终止，不加载上下文、不创建工具执行器、不调用分类器。
4. 只有图片足够（或纯文字）后，`prepare_context()` 才异步调用现有只读 Runtime Context Repository，并冻结 `MainRuntimeContext.personalization_enabled`、记忆模式、可信图片目录/身份与来源引用。课程授权集合当前没有可信来源，固定为空。
5. `bind_authorized_context()` 严格只允许 `PREPARING -> PREPARED` 一次：从上述异步结果构造不可变 `TrustedToolContext`，再以该对象和 **同一个 `session.budget`** 创建 `ReadOnlyToolExecutor`、`RunRoleModelClient`、每运行 `RunSkillState` 和领域对象。任何字段缺失或不一致时失败关闭。严禁给 executor 私有 `_context` 赋值、替换 executor、或重建预算。
6. `run(*, on_step)` 不再接收 `prepared` 参数，只能使用 session 内部已绑定的 `_prepared`；调用前核对 `run_id`、请求指纹、budget 身份及 executor trusted binding。简化升级与核查修正继续沿用相同预算、工具执行器、技能状态和调用记录。

`prepare_context()` 只允许当前 session 调用一次，并在内部保存实际返回的对象。`bind_authorized_context(prepared)` 必须同时满足 `prepared is self._prepared`、不可猜测的 session nonce 匹配、`prepared.run_id == self.run_id`、请求指纹相等、预算字段不存在/未被替换；验证成功后消费该 prepared 一次并转 PREPARED。B session 的 prepared 交给 A 必须在任何对象构造/模型/工具调用前以 `dual_path_binding_mismatch` 拒绝。`run()` 只读 session 私有绑定，不接第二份 context。冻结数据类只是值不可变，不作为归属证明。

同步阶段只创建：冻结请求副本、`RunBudget`、会话状态/登记、终态 `RuntimeRunTerminalSettler`、同步 recorder 和配置引用。异步授权资料到齐后才创建：`TrustedToolContext`、`ReadOnlyToolExecutor` 与依赖该上下文的领域链。两个阶段之间预算对象保持同一对象身份。

### 1.3 与 `begin_dual_path_request` / `trusted_run_binding` 的兼容

`RuntimeStreamService` 继续通过现有同步 `begin_dual_path_request(request)` 取得终态入口，不改变“先于第一帧/异步副作用”的保证。方法内部不再读取 lifespan 级单一 `DualPathWorkflowDependencies.binding`；它改为向请求工厂取得 session，并将 session 与该入口配对。`RuntimeRunTerminalSettler` 的 `run_id`、预算关闭、已签发结果撤销均闭包绑定到此 session。

工具执行器准备完成后，session 只构造一个 run-local `ReadOnlyToolExecutor`。其公开 `trusted_run_binding()` 必须与 `request.run_id` 和 session 原 `budget` 同一性匹配；`RunRoleModelClient`、AgentLoop、SimpleWorkflow、RevisionController 继续使用各自现有公开 binding 验证，不读私有字段。初读发生在工具执行器构造前，但其模型 adapter 也持有同一个 budget，签发撤销记录由 session 保存；工具 executor 后来绑定时不回写、不替换该预算。

需要在白名单既有文件 `runtime_stream_service.py` 给 `RuntimeRunTerminalSettler` 增加明确的异步请求资源收尾回调：

```python
close_request: Callable[
    [TerminalReason, float], Awaitable[RequestCloseReport]
] | None
```

由流服务在终态交付/失败之后，以有界等待调用；同步 `close_budget` 和 `revoke_release` 仍按现有职责提供取消/终止入口。若评审不接受这个公开回调签名，必须先改方案；不能由 runner 的 `finally` 提前关闭请求资源。该文件及测试分别是卡片 #9/#10，无需新增白名单项。

### 1.4 请求会话状态表

| 状态 | 入口/允许操作 | 离开条件 |
|---|---|---|
| `REGISTERED` | 已同步建唯一预算、登记、可收口 | 开始图片初读或异步上下文准备；取消可直接终止 |
| `INITIAL_READING` | 同一预算的视觉 adapter 执行零/一次/两次真实发送 | 复用或读取完成；非充分转 `TERMINATING`；异常保留原码 |
| `PREPARING` | 只读加载上下文、来源与授权事实；无模型工具执行 | 成功后一次绑定 executor 转 `PREPARED`；失败转终止 |
| `PREPARED` | `TrustedToolContext`/executor/role clients 已一次性绑定同一预算 | 进入简化/Agent 领域链转 `RUNNING` |
| `RUNNING` | 分类、工具、生成、核查、升级；同一预算/绑定 | 真实领域释放或受控终止 |
| `RELEASED` | 释放对象已签发但尚未流交付；仍保留登记/资源 | 桥接与发布 guard 成功则 `PUBLISHING`；任何取消撤销 |
| `PUBLISHING` | 步骤已交付，完成帧尚未实际交给消费者；Pin 最终等待/编码/发布 | 终帧真实交付进入 `DELIVERED`；失败终止并撤销 |
| `TERMINATING` | 首个终止原因锁存；停止新行动，释放未开始预留，已开始尝试结算一次 | 仅当所有 owned task 实际结束、request-only 资源确已关闭才进入 `CLOSED`；否则保持 `TERMINATING` 并返回 incomplete，仍在 factory 登记 |
| `DELIVERED` | 成功帧已真实 yield；不再撤销成功结果 | 清理完成且无 owned task → `CLOSED`；有界收尾未完成 → `TERMINATING`（保留 completed 原因与活动登记，迟到任务真实退出后再关） |
| `CLOSED` | 请求私有资源已关闭/回收、活动登记已注销且无迟到任务 | 终态；共享资源不由 session 关闭 |

不允许状态逆转、重复 bind、重复 run 或关闭后执行。首个终止原因不可被后续 close 动作改写。

## 二、图片四类输入的实际流程与预算归属

所有主线请求先在同步登记时创建唯一 budget。初读的客户端替换应是逐次调用显式传入的适配器，不得原地修改进程共享 `VisionAnalysisService._client`。建议仅扩展白名单内 `VisionAnalysisService.analyze(request, *, client_override: VisionLLMClient | None = None)`；默认旧调用保持原行为。

| 输入 | 视觉/来源顺序 | 模型请求计数 | 工具计数/预算归属 |
|---|---|---:|---|
| 普通无图 | 同步登记 → 异步载入主上下文/权限 → 一次绑定工具上下文 → `deep` 直 Agent；`auto/concise` 分类后 simple 或 Agent | 无 vision；分类 0 或 1；后续真实角色每个物理发送独立计量 | 初读 0 工具；所有调用使用 session 唯一 budget |
| 普通带图 | 同步登记 → 检查兼容视觉候选；命中则零下载/零模型，否则安全下载 → 初读 1 次；仅首次格式非法时追加且最多 1 次修复 → sufficient 后才载入 context、Pin/来源、分类/解题 | 兼容复用 0；正常初读 1；需修复时 2；非充分不再有分类/solver/checker/tool | 初读只计模型不计工具；每次发送由发送边界 confirm、一次 settle；同一 budget |
| 通用继续 | Go 权威构造 continuation；若带图按普通带图规则全新初读，不接受扩大后的图片复用；然后装配原题/原补问/本次答案/必要引用 → 分类/解题 | 有图 1–2 vision；无图 0；`auto/concise` 分类 1，`deep` 0；后续按实际调用 | 所有真实请求同一 budget；来源不完整应在模型发送前固定拒绝 |
| 图片专用澄清继续 | 先检查兼容视觉复用：命中零下载/零模型；未命中则下载并走专用澄清提示，恰一次视觉调用，不进入普通格式修复；按澄清上下文/结论继续或终止 | compatible reuse 0；未命中正好 1；不做修复；仅符合 sufficiency 规则才有下游角色调用 | 初读只计模型不计工具；复用无物理计量；同一 budget |

`observe_image` 是领域工具调用，不是初读：沿用现有 Go 访问复核、安全下载器、图片模型和估算器四依赖全有或全无；该工具通过 `reserve_model_tool_call` 原子预留一个 tool+model，物理视觉发送只确认/结算这个组合预留，不能由视觉 adapter 再预留第二个模型请求。

每个物理模型请求（classifier、simple、solver、checker、vision 初读/修复/澄清、observe_image、实际发生的向量 embedding）在真实发送前 `reserve -> confirm`，开始后恰好一次 settle；没有开始只 release。可信 usage 按既有映射结算，不可用则用既有保守估算。`memory_detail`、`calculate`、`load_skill` 不产生模型请求；`memory_search` 的 embedding 通过 `MeasuredQueryEmbedding` 计量。禁用 SDK 隐式重试（模型传输 `max_retries=0`），不在 factory 再包一层重试。

调用记录不在物理发送边界预造。文字请求由 `RunRoleModelClient` 在预算结算完成后创建原始 `ModelCallRecord`；正常结果随领域 release 返回，受控模型错误从既有错误对象的 `records` 取得。session 在收到这些真实结果后按对象身份登记原对象；取消/终止且不发布的运行不伪造完整记录，也不把未结算调用写成成功记录。视觉初读/修复/专用澄清在 vision adapter 拿到真实 `VisionAnalysisResult` 及实际计量结果后生成对应记录；只有复用而无物理调用时不新增记录。

`memory_search` 的 embedding 与 `observe_image` 图片工具目前经 `ModelAttemptMeter` 结算，但 `settle_once()` 丢弃 `RunBudget.settle_model_request()` 返回的 `TokenCharge`，执行器也没有可供 session 读取的结算观察出口。因此不能声称当前有真实 `ModelCallRecord` 可供桥接。申请最小白名单扩展：`agent/dual_path/tool_adapters.py` 增加只读 `settled_charge`（仅一次真实 settle 成功后可读，失败/未开始为 `None`）；`agent/dual_path/tool_executor.py` 增加可选请求级 `settlement_observer`，在 embedding 与 observe_image 每个 meter 成功结算后，以真实 role/model/prompt/schema、attempt outcome、charge 和估算标志构造并交付不可变 `ModelCallRecord`。observer 不参与计量、不触发重试；observer 错误不得改写已完成预算结算。为其分别修改 `tests/test_dual_path_tool_adapters.py` 与 `tests/test_dual_path_tool_executor.py`，钉住恰一次、结算值一致及未开始/结算失败不产记录。当前卡片外需新增/修改路径共 4 个；这是必要接口扩展申请，不批准前不实现。session 仅接收 meter/RunRoleModelClient 在结算后创建的原记录对象，不在发送前登记“最终 charge”。

桥接增加的最小签名位于白名单 `services/dual_path_runtime_bridge.py`（#23）：`build_main_result*(..., session_call_records: tuple[ModelCallRecord, ...])`。release 中的文字记录必须在 session 终结快照中按对象身份恰出现一次。session 在全部真实 release/settlement 结果到齐后、bridge 发布 guard 前冻结记录；bridge 不重复追加 release tuple，而从同一对象快照汇总成功与受控失败的物理调用、估算标志和版本。取消或失败且不发布的运行不走成功 bridge。`RevisionController` 已累计 loop+checker，绝不再重复 append。保守视觉估算和文本精确 usage 一并参与 `usage_estimated`；预算快照仍是计数权威，记录不是第二本预算。release 记录不属于该快照或顺序不符时按 `dual_path_binding_mismatch` 拒绝发布。未知 usage 与不支持的输出边界分开：前者保守结算，后者保留当前拒绝。

## 三、课程权限与课程资料数据面分别冻结

### 3.1 授权判据

只按 `LessonService.ListCourseLessons` 和它调用的现有 helper：用户必须 active；管理员的 `canManageCourse` 为真；教师必须是该课程 `TeacherID`；否则只有学生访问 `published` 课程且 `HasActiveEnrollment(course.ID,user.ID)` 为真才通过。其余拒绝。不能用模型给出的 `course_id`、课程目录可见性或一段“课时描述”推导授权。

### 3.2 只读资料数据检查及结论

只读检查执行工作树 `starway-agent/db/chroma_math_db/chroma.sqlite3` 的 SQLite schema 与 metadata key 聚合，没有读出课程文本。当前集合只有 `langchain`；`embedding_metadata` 的键为 `Chapter`、`Section`、`Subsection`、`chroma:document`，分别有记录，但没有 `course_id`、`chunk_id` 或资料版本字段。现有 `retrieve_context` 也不承担上述 LessonService 权限检查。结论：当前资料不可安全区分具体课程、无法在检索前按授权范围过滤，也无法返回可信 source/version。

因此任务 16 的生产 `course_search` 不提供成功数据面。现有权限守卫先运行：授权课程集合为空时，保留既有顺序并返回 `tool_access_denied`；不得为了得到 unavailable 错误而改写/绕过权限守卫。若授权通过但课程资料检索依赖本身未接通，才返回既有 `tool_dependency_unavailable`。当前所有真实请求都因集合为空停在前一分支，零检索、零 embedding、零工具成功证据；报告不得写“六个工具全部生产接通”。本卡不新建课程资料库、不改运行协议、不授全库权限。后续若要打开此工具，需另行设计并授权具备可信课程/片段/版本标识、检索前过滤和来源返回的数据面；课时目录不是教材正文，旧 Chroma 文档不经标识回填/来源审计不得接入。该结论不阻止其余合法工具接线。

## 四、配置、健康 JSON 与选择快照

### 4.1 配置契约

| 键/来源 | 默认与解析 | 固定时点 |
|---|---|---|
| Python `AGENT_DUAL_PATH_ENABLED` | 缺省或显式 false = disabled；显式值非法时沿用 `DualPathModelSettings.from_environment()` 的 `model_configuration_invalid`，只记双路径配置错误并使 dual unavailable，不得吞成 false；legacy 保持 | Runtime lifespan 创建时读取一次显式 environment snapshot；请求不读 `os.environ` |
| 角色键 `AGENT_DUAL_PATH_<ROLE>_{MODEL,THINKING_ENABLED,REASONING_EFFORT,TIMEOUT_SECONDS,CONTEXT_WINDOW_TOKENS,OUTPUT_RESERVE_TOKENS,OUTPUT_LIMIT_TOKENS,OUTPUT_LIMIT_PARAMETER,TEMPERATURE,RESPONSE_FORMAT_JSON_OBJECT}` | 继续复用 `model_config.py`；默认文字模型 deepseek-flash、思考 true/high、窗口来自主线 settings、output reserve 默认 6000；OUTPUT_LIMIT_TOKENS/OUTPUT_LIMIT_PARAMETER 必须显式提供。vision 默认 deepseek-flash/chat、不思考、输出限制及参数必须显式提供 | 启动冻结为不可变 `RunModelConfigSnapshot`，每运行只引用快照 |
| Go `AGENT_MAIN_DUAL_PATH_TEST_USER_IDS` | 缺省空集合；严格 canonical UUID 列表解析；重复、空项、非 canonical/非法 UUID、`*` 均启动配置错误；不得把空解析成全用户 | Go 启动解析一次，`map[uuid.UUID]struct{}` 不外泄 |
| assembly 标识 | 固定代码常量 `dual-path-main-assembly-v1`；协议合同仍为 1.5，不替代每角色 config/prompt/schema/skill 版本 | 两端构建固定，Health 比较逐字相等；兼容语义变更时改代码并 bump |
| 资格开关 | Python `AGENT_DUAL_PATH_ENABLED` + Go UUID allowlist + 最新健康 snapshot=available/version 匹配；缺任一项即拒绝新双路径准入 | 仅新运行开始时评估一次；一旦记录选择 dual_path，运行内不因后续健康变化切换链路 |

现有任务 7 `deepseek-flash/chat_thinking` 的 `output_limit_bounds_reasoning=None` 仍是拒绝事实；不得自动关思考或将测试能力记录当生产真相。当前环境下应分别呈现“装配可用性状态”与“实际角色可运行性”；任何五角色必需配置未通过生产能力校验，整体 `dual_path.status` 不得是 `available`，legacy 仍可用。

### 4.2 Python Health 字段与 Go 类型

Python 对现有 `/internal/v1/health` 增加安全字段，不改其他 health 语义、不返回账号/配置/URL/密钥：

```json
{
  "status": "ok",
  "service": "starway-agent-runtime",
  "contract_version": "1.5",
  "dependencies": {"database":"available","model":"available","workflow":"available"},
  "dual_path": {
    "status": "disabled|unavailable|available",
    "assembly_version": "dual-path-main-assembly-v1",
    "checked_at": "2026-10-14T00:00:00.000000Z"
  }
}
```

`checked_at` 是同一个不可变 Python `RuntimeHealthSnapshot` 的 UTC RFC3339Nano 时间；它与 `status/version` 同一快照生成。Go JSON 类型建议：

```go
type dualPathHealthResponse struct {
    Status          string    `json:"status"`
    AssemblyVersion string    `json:"assembly_version"`
    CheckedAt       string    `json:"checked_at"`
}

type runtimeHealthWire struct {
    Status         string          `json:"status"`
    Service        string          `json:"service"`
    ContractVersion string         `json:"contract_version"`
    Dependencies   json.RawMessage `json:"dependencies"`
    DualPath       json.RawMessage `json:"dual_path"` // 独立二次解析；非法不影响 legacy
}

type RuntimeHealthSnapshot struct {
    LegacyAvailable bool
    DualPathStatus string
    AssemblyVersion string
    CheckedAt time.Time // Python 本次快照提供的时间
    ObservedAt time.Time // Go 完整读完该响应时记录，保留本地 monotonic 部分
    ProbeGeneration uint64
}
```

以上结构是方案签名，不是当前存在代码。Go 先将 HTTP body 解入 `runtimeHealthWire`，只依据既有核心字段更新 legacy 状态；再单独解析 `DualPath` RawMessage 到 `dualPathHealthResponse`，并校验 `CheckedAt` 格式。缺字段/未知 status/非法时间/错误 version 只把双路径置 `unavailable`，不得使整体 `json.Unmarshal` 失败、不得清掉 legacy 的 `Available()`。`dual_path` 缺失也等价于新能力 unavailable，不是整体 health 失败。单次探测解析完 legacy 与 dual 结果后，以一个 immutable pointer/锁替换整个 Go snapshot，禁止分字段 atomic store。探测 freshness 建议期限为 `2 * HealthCheckInterval + HealthCheckTimeout`；现有默认 30s/5s，因此 65 秒。比较用 Go 本地 `ObservedAt` 的 monotonic elapsed，避免 Python/Go 主机墙钟偏差；`CheckedAt` 仅作为该端快照时间及非未来/格式审计字段。过期即双路径 unavailable，legacy 状态不因双路径角色配置失败而误报 unavailable。健康黄金测试使用固定 Python clock 注入固定 `checked_at`，避免动态时间破坏逐字节比较；生产时钟仍为实际 UTC。

并发探测以单飞互斥序列化；每次探测开始分配递增 generation，提交前再次检查它仍是当前 generation，旧探测结果不得覆盖新结果（新探测失败时保留新失败状态，不接受旧成功回写）。启停/装配异常安全折叠为 `unavailable`，不让新工厂失败关闭原 legacy pool/client。生产新路径运行中不再逐轮重新选路，只能由请求自己的预算/依赖终态结束。

### 4.3 新旧选择真值表

| 请求/历史事实 | Go allowlist/Runtime health | 结果 |
|---|---|---|
| 新请求省略/auto | 默认禁用、用户不在名单、双路径配置错误、snapshot 无效/过期/版本不匹配、角色能力不满足，任一不合格 | task15 legacy `NULL`，保持旧请求字节/链路；其中显式配置错误记录为 dual unavailable，不伪装为 disabled |
| 新请求省略/auto | 用户在名单、配置有效、snapshot available 且版本匹配、角色能力校验通过 | 按 task15 固定选择规则持久化 dual selection/mode；运行期间不切路 |
| 新请求明确 concise/deep 或通用继续 | 任一准入项不满足 | 固定 `dual_path_unavailable`；不静默改为 legacy |
| 新请求已由 task15 事务固定为 dual_path | Python disabled/unavailable/stale/version mismatch 或角色能力失效 | 固定拒绝，不创建/保存新 dual run；不改已持久化选择，也不回退 legacy |
| 历史 `AnswerMode=NULL` | 后来 enable/健康恢复 | 永久 legacy，不追溯升级 |
| 已持久化 dual_path 运行 | 开始前 unavailable | 固定拒绝，不回退、不改事实 |
| 已开始 dual_path | 后续 health/开关变化 | 固定当前 session/budget/config；不换链；终态照常可取消/超时 |
| 同 request 重放 | 配置发生改变 | task15 事务内重放规则权威；不重复准入或新扣预算 |
| side/review | 任意状态 | 原分支；不触发新主线工厂 |

## 五、完整关闭/退出矩阵与资源所有权

| 发生点 | budget / 已开始调用 | 资格撤销 | 请求登记 | 请求对象/共享资源 |
|---|---|---|---|---|
| `begin()` 同步预检失败 | 未登记；无预留/调用 | 无 binding 可撤销 | 不登记 | 不关闭任何共享对象/其他 session |
| 登记后、首次 await 前取消 | 同一预算 close；未开始 reservation release | 撤销该 run 已签发资格（通常空） | 仍保持直到 `aclose` 完成 | 有界关闭仅请求对象 |
| 异步上下文准备失败 | 已开始 physical call 先由尝试 owner settle 恰一次；未开始只 release；保留原错误 | 撤销本 run release | 关闭完成后注销 | context/executor 若尚未构造只释放已拥有对象 |
| 初读下载/视觉等待 | 每次已 confirm 发送恰一次 settle；未开始只 release；局部超时与总 deadline 区分 | 非充分/异常关闭并撤销（无答案 release 通常为空） | 持有到 close 完成 | loader/共享 HTTP borrowed；不能 per-request close |
| classifier/model/tool 等待 | 内部 `deadline_reached` 先锁存；外部 CancelledError 原样传播；已开始一次结算，不重复调用；未开始 release | 已签发对象按身份撤销 | 不提前注销 | request-local executor/model views关闭；SDK/DB/Redis shared保持 |
| 模型/工具吞取消后迟到返回 | 发起边界 owner 负责 settle，禁止迟到后新调用；迟到 release 被撤销 | 迟到结果立即撤销 | 任务实际结束前仍在册 | 不关闭仍被任务使用的 shared resource |
| 释放已签发但 runner 未返回/未交桥接 | budget 关闭不抹掉已冻结释放快照 | revoke 同一 run 的签发对象 | 保持 | 不在 runner `finally` 关闭 executor/loop |
| 轻量步骤已 yield | budget/资格仍活到终态 guard；后续取消按终止处理 | 撤销未最终交付主结果 | 保持 | 请求会话未释放 |
| Pin 最终等待 | await 仍属于本次 request/deadline；到期保持 `deadline_reached` | 失败撤销；成功继续 guard | 保持 | Pin detector 与其共享服务不得被 session 关闭 |
| 编码/发布 guard 失败 | 捕获原始失败码后再 close；close 不可把 deadline 覆盖为 `budget_closed` | 撤销 release | 有界收口后注销 | 原故障/外部取消优先，不被 cleanup 异常覆盖 |
| 成功终帧已真实 yield | 使用已结算快照，不再撤销成功 release | 不撤销 | 终帧消费/生成器关闭后执行请求 close 并注销 | 只关请求自有资源，不关借用资源 |
| Runtime app shutdown | 先拒绝新双路径 session；取消/关闭活动 session，最多等待显式 grace；已开始请求照样恰一次 settle | 每项终止处理各自 release | 未退出任务保持登记，done callback 真退出后才注销；不能清空集合假称完成 | 活动会话清零后按 reverse order 关闭共享资源；宽限耗尽仍有借用者时回报 shutdown incomplete，不在活跃任务下强关共享池，不无限等待 |

`RuntimeRunTerminalSettler.close_budget/revoke_release` 仍是同步、幂等终止入口；异步 `close_request(reason, timeout)` 负责收回 request-only clients/对象、等待正在进行的本地关闭并在真实退出时注销。终止原因、request/factory/lifecycle close report 与 `close_request` Protocol 放在无 factory 依赖的既有 `services/runtime_stream_service.py`（卡片 #9），作为 stream 与 factory 共用的低层交接契约；factory 从 stream 导入 `RuntimeRunTerminalSettler` 与这些类型，stream 不得运行时导入 factory。`runtime_dependencies.py` 可依赖该契约，`runtime_app.py` 只消费 lifecycle close report。session/factory 的实现仍在新增 `agent/dual_path/runtime_factory.py`（#1）。因此没有 stream→factory 的运行时反向依赖，也没有循环。

```python
TerminalReason = Literal[
    "completed", "internal_deadline", "external_cancel",
    "runtime_error", "publish_failed", "application_shutdown",
]

@dataclass(frozen=True)
class RequestCloseReport:
    complete: bool
    reason: TerminalReason
    active_owned_tasks: int
    request_resources_closed: bool
    timed_out: bool

@dataclass(frozen=True)
class FactoryCloseReport:
    complete: bool
    active_sessions: int
    active_owned_tasks: int
    timed_out: bool

@dataclass(frozen=True)
class RuntimeLifecycleCloseReport:
    complete: bool
    factory: FactoryCloseReport
    shared_resources_closed: bool
```

`complete=False` 时 session 必须继续处于 `TERMINATING`、留在 factory 的唯一活动登记表；迟到 task 的 done callback 在真实退出、request-only resource 释放后才原子注销并转 `CLOSED`。`CLOSED` 的不变量是 owned task=0、请求资源已关、factory 登记已移除，不能与 incomplete 并存。

实际关闭交接：先让 factory 停止接新请求并以 grace 调 `factory.aclose()`；只有 `FactoryCloseReport.complete` 才进入共享资源关闭。`RuntimeWorkflowDependencies.close()` 对每个 closeable 按逆序独立尝试，单项异常只记固定资源类别与异常类型（不记录异常文本、URL 或对象 repr），随后继续关闭其余资源。关闭报告含 attempted/closed/failed 计数和安全失败类别；任何失败均 `complete=False`，不得提前标记全部关闭完成，并允许后续调用只重试失败项。只有全部成功才标记 complete。`RuntimeDependencyLifecycle.close()` 汇总 factory 与 shared close report；任一未完成都返回 `RuntimeLifecycleCloseReport(complete=False, ...)`，由 `runtime_app.py` 固定记录 shutdown-incomplete。测试计划覆盖首项/中间项失败仍尝试其余资源、后续只重试失败项、报告不虚报 complete、factory incomplete 时零共享资源调用、取消原样传播。所涉生产与测试文件均在卡片已有白名单（#5/#6、#7/#8、#11/#12），无新增路径。不得由外层 lifespan 再无条件关闭同一批共享资源，也不得无限等。

终止原因在 close 前锁存；`internal_deadline` 在锁存前已保留既有 `deadline_reached` 错误，`RunBudget.close()` 只禁止后续动作，不得重写为 `budget_closed`。外部取消原样传播，收尾异常只记固定诊断且不得覆盖原异常。开始后的请求恰一次 settle，未开始只 release。runner 返回不是请求生命周期结束：bridge、Pin 等待、编码/发布 guard 和终帧交付都完成后才可调用 close_request；请求资源不在 runner `finally` 提前关闭。

## 六、真实领域构造、补问签发、来源与计量交接

### 6.1 角色客户端版本与 policy（版本隔离门面）

实际配置入口是 `DualPathModelSettings.from_environment(...).freeze()`，不是不存在的 `RunModelConfigSnapshot.from_environment()`。真实四文字角色客户端构造形状如下：

```python
settings = DualPathModelSettings.from_environment(
    environment=environment_snapshot,
    runtime_settings=runtime_settings,
    runtime_memory_settings=runtime_memory_settings,
    versions=trusted_call_version_metadata,
)
base_snapshot = settings.freeze()
assert base_snapshot.enabled

TEXT_ROLES = ("classifier", "simple_generator", "solver", "checker")
transports = {
    role: SingleShotModelTransport(
        client=shared_model_client,
        role=role,
        settings=base_snapshot.settings_for(role),
    )
    for role in TEXT_ROLES
}
def client_for_versions(versions: CallVersionMetadata) -> RunRoleModelClient:
    # 复制轻量快照；角色 settings / policy 仍复用同一组不可变对象。
    snapshot = RunModelConfigSnapshot(
        enabled=True,
        _roles=base_snapshot.roles,
        _policies={role: base_snapshot.policy_for(role) for role in TEXT_ROLES},
        _versions=versions,
    )
    return RunRoleModelClient(
        executor=executor,
        run_id=request.run_id,
        budget=session.budget,
        snapshot=snapshot,
        transports=transports,  # 每个门面仍提供完整 transports 表
    )

classifier_client = client_for_versions(classifier_versions)
simple_client = client_for_versions(simple_generator_versions)
solver_client = client_for_versions(CallVersionMetadata(
    config_version=config_version,
    prompt_version="agent-loop-prompt.1",
    schema_version="agent-loop-schema.1",
))
checker_client = client_for_versions(CallVersionMetadata(
    config_version=config_version,
    prompt_version="checker-prompt.1",
    schema_version="checker-schema.1",
))
main_policy = base_snapshot.policy_for("solver")
assert all(base_snapshot.policy_for(role) is main_policy for role in TEXT_ROLES)
```

`classifier_versions` 与 `simple_generator_versions` 必须取各自真实 prompt/schema 常量及可信 config 版本。solver 和 checker 不能共享一个版本三元组：现有守卫分别要求 `agent-loop-prompt.1` / `agent-loop-schema.1` 与 `checker-prompt.1` / `checker-schema.1`。为此分别创建 snapshot/client 轻量门面，共享同一 SDK client、完整四角色 transports、每个 transport 原有 settings 对象、policy 对象、session budget 与 executor；各门面的版本快照独立，符合 `RunRoleModelClient` 构造时完整 transports 与 settings 身份检查，同时使 `ModelCallRecord` 的版本对应实际角色。

实际调用分配为：classifier 用 `classifier_client`，SimpleWorkflow 用 `simple_client`，AgentLoop 用 `solver_client`，RevisionController 用 `checker_client`。每个 `RoleContextRequest` 使用 base snapshot 中对应角色 policy；当前四文字角色共享同一 `main_policy` 对象。RevisionController 继续要求 `policy is loop.trusted_run_binding().policy`，并核对 checker binding 的 run_id/budget/executor。所有 normal Agent 入口必须走 `AgentLoop.for_route(...)`，以完成 mode/selection/context/binding 校验；禁止直接调用构造器绕过选路。简化升级沿用同一 session budget/executor/skill state，并通过 `AgentLoop.from_upgrade(...)` 消费真实 handoff。任一版本/角色装配失败只使新路径 unavailable，不破坏 legacy。

`RunModelConfigSnapshot.versions` 仍是单个经 `CallVersionMetadata` 校验的可信三元组；无需扩展该类型，按消费者要求创建版本隔离门面即可。初读现有 `VisionAnalysisResult` 提供 `model_name/prompt_version/persistence_schema_version/repaired`；adapter 对每个视觉物理 attempt 使用实际返回字段与真实计量，字段缺失按 unknown 处理，不借用文字角色版本。

### 6.2 三个领域流转例

**分类补问**：`auto/concise` → 构造 classifier `RoleContextRequest` → `select_execution_path()` 真调用 classifier → 收到 `ClarificationSelection`（重建字段/枚举、拒伪对象；records 来自这次模型响应）→ 新的 SimpleWorkflow 受控签发入口重新核验 selection 类型和值、本次 `run_id/answer_mode/budget/executor/model binding` 同一性及请求上下文来源 → 在真实领域释放点调用既有 `_release_binding(release_kind="clarification", ..., call_records=classifier_records)` → 交给现有 bridge 的合法 `ClarificationResult`。该入口不调用 generator/checker，不增请求；不能仅凭 `isinstance` 和 run_id 手造 binding。建议信号入口参数完整携带当前 `RoleContextRequest`、classifier `CallVersionMetadata` 与 immutable records；精确名称/参数是白名单内 `simple_workflow.py` 的最小公开扩展。

**简化路径**：`auto/concise` classifier `RouteSelection(path="simple_workflow")` → SimpleWorkflow 在同 budget/executor/session 下调用 simple_generator → 真候选执行证据引用检查/需要时运行计算工具 → 本地检查通过形成 `CheckedCandidateResult` 并由该 SimpleWorkflow 签发；若须升级则只交出真实 `SimpleUpgradeHandoff` → `AgentLoop.from_upgrade(handoff=..., model_client=..., solver_policy=...)` → 原 RunSkillState/工具/budget 延续，绝不创建第二预算。

**Agent 核查/修正**：`deep` 直接 Agent，不做 classifier 请求；`auto/concise` 路由到 agent 时直接使用 classifier 记录。用 solver RoleContextRequest 建 AgentLoop → loop 调 solver并用受控只读工具 → 真实候选交 RevisionController（controller 构造 checker，借用同 loop）→ checker 通过后签发 `ControllerRelease`；要求修正时复用同 budget/executor 并计既有轮次；checker 再次要求补问时必须由 controller 的真实澄清签发链形成 `ControllerClarification`。最终只接受 SimpleWorkflow/RevisionController 当前运行真实签发的结果，经 bridge 再次校验身份、对象同一性、计量快照及单次发布；不直接把 `AgentLoopCandidateResult`、`UpgradeResult` 或类型正确的伪 DTO 当答案。

### 6.3 continuation 来源从 Go 到 SDK 的完整链

Go 的 `ContinuationFactsProvider.LoadContinuationSource` 与 `VerifyContinuationWindow` 得到权威来源；创建事务确认后，请求含 source run/message IDs、source question、clarification question、当前 `answer_content` 和 `required_message_ids`，并校验 `answer_content == request.message.content`。Python 将每个 UUID 严格解析后冻结成新的 `(UUID, None)` tuple，保留消息次序/去重语义，不伪造 message version。工厂把这些 refs 同时传到 classifier/simple/solver/checker 各自对应的 `RoleContextRequest.required_message_ids`；实际 `build_role_context()` 通过 `MainRuntimeContext.history`/允许的 Pin 解析完整 `RuntimeMessage`/`RuntimeTurn`，在预算重建后把整轮与完整正文写入真实 `RoleContextResult.messages`，最后 `SingleShotModelTransport.complete_once(messages=...)` 冻结并发送这些 messages。任一 required ID 不在合法历史/Pin、版本/身份校验失败，必须在真实发送前 `required_source_missing|required_source_invalid` 固定拒绝；不能只贴编号或重复原题 text 冒充来源满足。

图片 sufficient 的完整题面/条件也要进入角色 `vision_state/required_conditions`；`MainRuntimeContext` 通过仓储异步取得，Pin 仅在相应角色显式装配后才满足 required ref。用户回答的正文与来源原文保持分字段，不能在合成 effective question 时丢弃 source message refs。

### 6.4 固定错误码交接表

| 场景 | 固定 code 与处置 |
|---|---|
| 工厂未装配/禁用/ready 失效/assembly 不匹配 | `dual_path_unavailable`；新请求失败关闭，不走 legacy fallback；HTTP 层沿用既有安全映射 |
| request/run/budget/executor binding 无法验证或不匹配 | `dual_path_binding_unverifiable` / `dual_path_binding_mismatch`；不关闭他人 budget、不发模型/工具 |
| 同 run 重复活动登记 | `dual_path_settler_already_handed_off` |
| 运行预算 | `deadline_reached`、`budget_closed`、`token_overdrawn` 原样保留；不要由 close 覆盖 |
| Runtime 核心依赖 | 既有 `runtime_dependency_unavailable` |
| 图片依赖缺失/读图失败 | `vision_dependency_unavailable`、既有具体 vision code、否则 `vision_analysis_failed`；技术下载失败不伪装成 `needs_reupload` |
| Tool 结果/权限/依赖 | 复用 `tool_access_denied`、`tool_dependency_unavailable`、`tool_execution_failed`、`tool_temporary_failure`、`tool_result_invalid`、`tool_result_too_large`、`tool_evidence_not_found` 等 `TOOL_ERROR_CODES`；课程授权集合当前为空，执行器既有优先级先返回 `tool_access_denied`；只有未来授权通过但资料依赖缺失时才是 `tool_dependency_unavailable` |
| 来源/上下文边界 | `required_source_missing`、`required_source_invalid`；缺源在模型发送前拒绝 |
| 配置/能力记录 | `AGENT_DUAL_PATH_ENABLED` 显式非法沿用 `model_configuration_invalid`，只将双路径置 unavailable；保留 model_config 的 `model_capability_missing`、`output_limit_missing`、`output_limit_semantics_unknown`、`version_metadata_missing`、`unknown_configuration_field` 等；健康不把其压成可用 |
| classifier/simple/agent/controller/bridge | 原领域固定 code 原样经 bridge；未登记为可重试的不要统一伪装成功或降级旧路径 |

不新增协议 version、不改变已有 domain code。新错误只允许为 request-session 状态冲突/关闭超时增加固定错误码并在 Gate2 列完整映射；优先复用上表已有 code。

## 七、修正白名单、承重测试与执行计划

### 7.1 原卡片 36 项与批准后的 40 项有效白名单

经卡片 §4 的编号清单逐项解析而非扫描全文中的反引号路径：Python 24 项、Go 12 项，共 36 项；实际存在 30 项、拟新增 6 项。只有以下 6 项当前不存在，未创建：

| # | 文件 | 状态/用途 |
|---:|---|---|
| 1 | `starway-agent/agent/dual_path/runtime_factory.py` | 新增请求工厂、session 状态和所有权 |
| 2 | `starway-agent/agent/dual_path/runtime_adapters.py` | 新增初读计量和借用资源适配；course_search 明确不可用 |
| 3 | `starway-agent/tests/test_dual_path_runtime_factory.py` | 新增正式工厂/session 生命周期承重测试 |
| 4 | `starway-agent/tests/test_dual_path_runtime_adapters.py` | 新增发送计量、图像规则与工具依赖测试 |
| 27 | `starway-backend/internal/service/dual_path_admission.go` | 新增测试账号资格与健康快照准入 |
| 28 | `starway-backend/internal/service/dual_path_admission_test.go` | 新增真实服务路径准入/不准入测试 |

其余 #5–26 和 #29–36（30 项）在当前工作树存在。原卡片白名单 36 项已按批准扩为 40 项：`starway-agent/agent/dual_path/tool_adapters.py`、`starway-agent/agent/dual_path/tool_executor.py`、`starway-agent/tests/test_dual_path_tool_adapters.py`、`starway-agent/tests/test_dual_path_tool_executor.py`。四项只用于中立结算事实与结算后观察；实现、聚焦/回归测试和最终冻结清单均按 40 项执行。报告正文中引用的 Go `lesson_service.go`、Python `tool_types.py`、Chroma DB、原验收报告等只是只读依据，不是任务 16 白名单，不得顺手加入。course_search 若要新增 auth/data surface，当前均不申请扩权。

### 7.2 每文件新增导入用途（计划；只有确实需要才增加）

| 编号 | 文件 | 预期新增导入/用途 |
|---:|---|---|
| 1 | `runtime_factory.py` | `asyncio/dataclasses/uuid/time`：会话/状态/截止；本包 `budget/model_config/model_client/tool_executor/context_builder/workflows`：构造同预算角色链；Runtime Context/vision：读取真实上下文，不导入 Go 私有协议实现 |
| 2 | `runtime_adapters.py` | 标准库 `asyncio/inspect`：单次等待/同步 embedding 适配；dual_path 的公开 `RunBudget/ModelTokenEstimate/ModelCallRecord` 和 Vision client Protocol：发送边界确认与结算；不导入模型 SDK 私有字段 |
| 3 | `test_dual_path_runtime_factory.py` | `asyncio/uuid/pytest`、既有公开 fixtures、context/model/budget/bridge 类型：运行级隔离与签发测试 |
| 4 | `test_dual_path_runtime_adapters.py` | `asyncio/httpx/pytest`、假传输/现有工具类型：物理请求计数、超时及零调用对照 |
| 5 | `runtime_dependencies.py` | `dataclasses/time/uuid` 及新 factory 的公开类型：启动快照、共享资源装配与请求工厂注册 |
| 6 | `test_runtime_dependencies.py` | `pytest/asyncio`、假 factory/client：配置缺失、启动失败回滚、生命周期与 ready status |
| 7 | `runtime_executor.py` | 新 session/factory Protocol 与 close report 类型；请求注册和按 request/run 取得 session，不引入第二预算 |
| 8 | `test_runtime_executor.py` | `asyncio/pytest`、真实 `AgentRuntimeRequest` 与 request session fakes：legacy/dual/vision/source 入口时序 |
| 9 | `runtime_stream_service.py` | `inspect/asyncio` 或 `Awaitable` 类型：异步有界 close hook 与无 factory 依赖的 close protocol/report；现有事件/stream 类型 |
| 10 | `test_runtime_stream_service.py` | `asyncio/pytest`：异步 close hook、Pin await、终帧与取消的事件顺序 |
| 11 | `runtime_app.py` | `datetime/time`：health checked_at；新快照类型，仅用于健康响应与 shutdown 顺序 |
| 12 | `test_runtime_app.py` | `datetime/json/pytest`：准确 JSON、关闭次序及 disabled/unavailable 对照 |
| 13 | `runtime_main.py` | 通常不需新依赖；若入口必须传启动环境快照，只加 factory builder 类型，不导入即联网 |
| 14 | `test_runtime_dual_path_integration.py` | `asyncio/uuid/pytest`、真实 Runtime factory/service 与现有 fake model：不手工铸造领域 release |
| 15 | `model_config.py` | `datetime/time` 若配置 snapshot 需要 generation；不得加能力 override 或新配置 secret |
| 16 | `test_dual_path_model_config.py` | `pytest`、现有 capability fixtures：默认关闭/未知能力拒绝/role metadata 不串用 |
| 17 | `model_transport.py` | 一般复用已有 `time/ModelCallRecord`；若要注入 send-boundary observer，只加公开 callback Protocol |
| 18 | `test_dual_path_model_transport.py` | `pytest/asyncio`、fake SDK：逐角色一次 HTTP、request kwargs、usage 与重试次数 |
| 19 | `vision_analysis_service.py` | 复用 `VisionLLMClient` Protocol/`VisionModelOutputError`；显式 per-call client override，不动实例共享 client |
| 20 | `test_vision_analysis_service.py` | `pytest/asyncio`/fake vision client：reuse/clarification/repair 的精确请求次数与顺序 |
| 21 | `simple_workflow.py` | 复用现有 `ClarificationSelection/CallVersionMetadata/Binding` 类型；不引入另一个 signer registry |
| 22 | `test_dual_path_simple_workflow.py` | `pytest` 与公开绑定/selection：真签发、错 run/budget/client 拒绝和 records 冻结 |
| 23 | `dual_path_runtime_bridge.py` | 仅新增领域签发结果所需公开类型；禁止 `Any`/类型伪造放行 |
| 24 | `test_dual_path_runtime_bridge.py` | `pytest`：签发主体同一性、一次消费及失败撤销 |
| 25 | `config.go` | 标准库 `strings/uuid`（如现有 UUID parser 可复用则不加）用于严格 canonical account list |
| 26 | `config_test.go` | `testing/strings`：UUID 默认/非法/重复/安全错误文本 |
| 27 | `dual_path_admission.go` | `sync/atomic`/`time`/`uuid`：allowlist 与不可变 readiness snapshot、freshness |
| 28 | `dual_path_admission_test.go` | `testing/time/uuid`：真正服务准入和并发快照，不只测 helper |
| 29 | `main.go` | 复用现有 `context/errors`；接同一 admission/client，不新增连接池 |
| 30 | `main_test.go` | 复用 `testing/httptest`：真实 wiring 默认旧链、新能力缺失不误关 legacy |
| 31 | `conversation_service_test.go` | 复用现有 repository/service fixtures：持久化 NULL/explicit selection 与请求重放 |
| 32 | `agent_run_stream_service_test.go` | 复用现有 fixtures：开始时选择快照、执行中 ready 波动不换链 |
| 33 | `client.go` | 复用 `encoding/json/time`：health 子结构严格解析，不改 contract 1.5 |
| 34 | `client_test.go` | `encoding/json/time/httptest`（现有者复用）：missing/invalid/stale/version mismatch 与 legacy |
| 35 | `health.go` | `sync/atomic` 或 `sync` + `time`：整对象原子快照/generation；保留 Available 语义 |
| 36 | `health_test.go` | `testing/sync/time`：旧探测不得覆盖新、过期/失败恢复与 race |

所有 import 都只是预计用途，不是要求凑依赖；禁止引入新第三方包或为了测试给生产公开 private accessor。版本门面验证放入卡片现有 `test_dual_path_runtime_factory.py` 与模型 transport/config 测试：四个客户端共享 settings/policy/budget/executor/transports 对象身份；solver/checker 分别通过真实版本守卫；故意把 checker 门面交给 solver 或反之必须在模型发送前转红。关闭验证除 lifecycle ×3 外，还覆盖共享资源序列首项/中间项 close 抛错后仍尝试剩余项、下一次只重试失败项、close report 永不虚报 complete。

### 7.3 三项承重反证夹具与首红断言

| 反证 | 唯一锚点/夹具 | 修改方向与必须首红 | 合法对照 |
|---|---|---|---|
| 账号准入 | 正式 Go ConversationService → 创建请求/持久化 selection → Runtime stream 与正式 Python endpoint/假模型；一名 allowlisted 测试账号、一名未列账号；实际检查存储选择、Python 路径调用数及完成事件 | 删除 admission 的 UUID membership 条件但保留 ready/config；未列账号也进入真实 `execution_selection=dual_path` 或执行 dual workflow 的第一个事实断言转红，不能只断言 `Enabled(user)==false/true` | allowlisted 账号在同一 health/config 下成功完成 dual; 默认关闭/旧账号仍 legacy |
| 初读计量 | 真实 VisionAnalysisService + fake transport 在物理 send 前记录 request_count；同一个 RunBudget；格式修复路径可断言两次 | 删除 send-boundary `confirm`；首先断言 `physical_requests==1`，再断言 same budget `model_requests_started==1`、恰一次 settle、`in_flight_tokens==0`。首失败必须是实际 HTTP 已发生而 ledger started 不匹配，不得先检查错误消息 | 图片复用命中下载/模型/预算增量全零；纯文字视觉调用零 |
| 必要来源 | 完整确定性 MainRuntimeContext：必要来源位于会被 soft-limit trimming 移出的旧轮、其余历史已固定；RuntimeContextRepository fixture 和真实 builder；假 SDK 仅捕获 messages 不推断答案 | source ref 以 `(UUID,None)` 从 continuation 传入并解析；单点删 factory assignment 后，在 soft-limit 场景断言 outbound SDK `messages` 缺少该完整源 marker，或 builder 未拒缺 source。断言引用/正文确切字节，不能以“模型是否答对”作断言 | 不在 required refs 的同样旧轮可以按 soft policy 截断；普通无 continuation 路径保持原有消息 |

账号反证必须断言实际新路径执行事实；初读反证先证实物理发送；来源反证只看确定性 builder/SDK payload。所有反证都单点修改、唯一目标首红、对照仍绿、按字节还原并核 SHA；不跑付费模型。

### 7.4 精确验证命令与运行器（第一闸门不执行）

Python 工作目录：`D:/computer/project/.claude/worktrees/ai-image-task1/starway-agent`；可核验解释器：`D:/computer/project/starway-agent/.venv/Scripts/python.exe`，版本 `3.13.8`。Go 工作目录：`D:/computer/project/.claude/worktrees/ai-image-task1/starway-backend`；工具链 `go1.26.4 windows/amd64`。不读取/回显 `.env` 内容；只在调用时通过既有受控测试环境脚本注入已批准的变量。

任务冻结后按命中检查→聚焦→回归→全量的顺序；其中最后各语言只跑一次常规全量：

```powershell
# Python: cwd starway-agent
# collect-only 预期新增 factory/adapters 两文件合计至少 18 个测试；必须非零命中。测试数由冻结行为覆盖决定，不设人为上限。
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' -m pytest --collect-only -q tests/test_dual_path_runtime_factory.py tests/test_dual_path_runtime_adapters.py
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' -m pytest -q -rs tests/test_dual_path_runtime_factory.py tests/test_dual_path_runtime_adapters.py
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' -m pytest -q -rs tests/test_runtime_dependencies.py tests/test_runtime_executor.py tests/test_runtime_stream_service.py tests/test_runtime_app.py tests/test_runtime_dual_path_integration.py tests/test_dual_path_model_config.py tests/test_dual_path_model_transport.py tests/test_vision_analysis_service.py tests/test_dual_path_simple_workflow.py tests/test_dual_path_runtime_bridge.py
# 仅生产字节冻结后最后一次常规全量
& 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' -m pytest -q -rs

# Go: cwd starway-backend
# 命名冻结后，先用同一非零命名正则核命中，再运行；聚焦最低命中：config >=4、agentruntime >=8、service >=12、cmd/server >=4 个顶层测试；任一包 0 命中即停止，不算通过；不因新增覆盖数超过预估而要求返工。
go test ./internal/config ./internal/agentruntime ./internal/service ./cmd/server -list '^(TestDualPath|TestRuntimeHealthDualPath|TestAgentRunStreamService_DualPath|TestRunDualPath)'
go test ./internal/config ./internal/agentruntime ./internal/service ./cmd/server -run '^(TestDualPath|TestRuntimeHealthDualPath|TestAgentRunStreamService_DualPath|TestRunDualPath)' -count=1
go test -count=1 ./...
go vet ./...
go build ./...
go test -race -count=1 ./internal/config ./internal/agentruntime ./internal/service
go test -race -count=3 -run '^(TestRuntimeHealthDualPath|TestAgentRunStreamService_DualPath|TestRunDualPath)' ./internal/agentruntime ./internal/service ./cmd/server
```

另冻结两项具体验证，不增加文件、不引入 pytest-repeat：

- **Python lifecycle ×3**：针对 `tests/test_runtime_dual_path_integration.py::test_dual_path_lifecycle_startup_shutdown` 用 PowerShell `1..3` 串行启动三个独立 pytest 进程（每轮单独日志/退出码），断言 factory 单一活动所有者、启动失败回滚、正常关闭共享资源恰一次、首项/中间项关闭失败仍继续其余资源、失败项可单独重试、incomplete 时保留借用者且不关闭共享资源；三轮均成功才通过：

```powershell
1..3 | ForEach-Object {
    $iteration = $_
    & 'D:/computer/project/starway-agent/.venv/Scripts/python.exe' -m pytest -q -rs tests/test_runtime_dual_path_integration.py::test_dual_path_lifecycle_startup_shutdown *> "D:/claude/config/jobs/6bb63194/tmp/t16/lifecycle_$iteration.log"
    if ($LASTEXITCODE -ne 0) { throw "lifecycle iteration $iteration failed with exit $LASTEXITCODE" }
}
```

- **Go↔Python 双向黄金**：Go `TestDualPathHealthGoldenCrossLanguage` 启动真实 Python test runtime，逐字节检查 Python `/internal/v1/health` 的 `dual_path` golden JSON，再由 Go parser 消费；健康 golden 的 `checked_at` 使用固定测试 clock。另一方向 Go 通过现有 contract 1.5 client 发出冻结 `AgentRuntimeRequest` golden；Python 测试入口捕获解码后的 request 字段，并按现有 Runtime→Go **NDJSON** 流协议回传事件，Go 比较 NDJSON 事件 golden（不是浏览器对外 SSE）。两向只复用白名单已有 Go/Python 测试文件与现有协议，不加新 fixture 文件、不改协议版本；实际运行仅假模型。精确运行命令：`go test ./internal/agentruntime -run '^TestDualPathHealthGoldenCrossLanguage$' -count=1`（预期恰命中 1 个顶层集成测试，零命中即失败）。

Gate2 报告必须列每一命令实际 collected/matched/PASS/FAIL/SKIP 和退出码；聚焦模式零命中不算通过。全量实际 Skip 逐条闭环，禁止把 `[no test files]` 写成测试 Skip。以上仅是未来计划，本报告出具时上述业务命令均未运行。

### 7.5 文件范围与导入守卫结论

卡片白名单是 36 项（不是 37 项）：30 个现存文件、6 个拟新增文件。当前没有工程文件新增/修改，也无任务 16 暂存。实施时 Python 包外模块不得导入 `agent.dual_path.budget/usage` 私有计量台账；本包 `runtime_factory.py`/`runtime_adapters.py` 可以按既有预算/工具公共接口构造并接线，不能以改名、鸭子类型或转导入绕过守卫。实现如需范围外数据/签名，须先另行获批；尤其不得为了课程资料改协议、加库或拿全库权限。

## 闸门结论与待确认项

本增量收口本轮新增评审问题：solver/checker 使用角色版本隔离门面并共享其余运行对象；模型记录在真实结算后由原对象合并；工具计量观察需要申请最小白名单扩展；无循环依赖的关闭契约置于 stream 层；资源关闭逐项尽力且失败不报告完成；Golden 测试使用 NDJSON 与固定健康时钟。课程资料停用结论、既有图片规则与健康选择方案已获认可，本轮不要求重新审批。

唯一功能限制明确为：课程授权逻辑有可信 Go 依据，但当前 Chroma 数据没有课程/片段/版本绑定；任务 16 `course_search` 受控不可用，不扩范围。双端 `dual_path` 健康与 assembly 版本目前尚未实现；确定值建议 `dual-path-main-assembly-v1`。图片专用澄清遵循现有三种计数情形，不采用“总是复用、不下载”的笼统解释。

**第一闸门结论：已批准并进入实现。** 角色隔离门面/`AgentLoop.for_route()`、结算后记录交接、关闭契约与逐资源关闭语义按本报告冻结；新增 4 个工具计量观察路径获批。课程资料停用、图片规则与健康选择沿用此前批准决定，不重新提请。实现完成后按卡片完成集中修补、最终冻结验证和第二闸门报告；在第二闸门最终验收批准前，不提交、不更新 gitlink、不推送、不进入任务 17。
