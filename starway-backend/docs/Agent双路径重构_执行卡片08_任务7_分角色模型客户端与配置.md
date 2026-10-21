# Agent 双路径重构：执行卡片 08 — 任务 7：分角色模型客户端与配置

> 状态：待第一审查闸门；本卡只授权任务 7，不授权连续实施任务 8～18。
>
> 日期：2026-10-08。目标：提供可独立测试的角色配置、单次模型传输与共享预算调用层，保持思考能力、结构化输出、有限恢复和安全异常边界；不装配线上主线，不调用付费模型。
>
> 任务 6 第二闸门已批准，但制卡时两次提交尚未完成。先按第一节提交任务 6，再开始本任务。开工进度应为 **6/18 = 33.33%**；任务 7 暂存待审时仍为 6/18。

## 一、前置提交与执行纪律

| 项目 | 制卡时实测事实 |
| --- | --- |
| 执行根工作树 | `D:\computer\project\.claude\worktrees\ai-image-task1`，分支 `ai-image-task1` |
| Python 子模块 | 上述目录下 `starway-agent`，分支 `ai-image-task2-vision-config` |
| 根 HEAD | `ce4a8b39f2de3b1d98330504cb3f3c3e6cb48e5e`，任务 5 指针提交 |
| 子模块 HEAD / 根 gitlink | `00b8129d407d220821f2afd7868f6a4de21e4afc`，任务 5，两者相同 |
| 待提交任务 6 | 六个获批文件，4127 insertions / 0 deletions；不得混入本任务 |
| 保留项 | 子模块未跟踪 `logs/`；现存 app 日志全部保留，不删除、移动、覆盖或暂存 |
| 本卡位置 | 主检出 `starway-backend/docs/`；不因此纳入执行工作树实施提交 |

先执行已获批准的任务 6 提交出口：

1. 核对仍为第二闸门最终字节，子模块仅提交 `context_builder.py`、`context_state.py`、`tool_executor.py` 及其对应三个获批测试文件。建议信息：`feat: 新增分角色上下文与运行内工作状态（双路径任务6）`。
2. 核对子模块新完整 HEAD，根工作树仅显式暂存并提交 `starway-agent` gitlink。建议信息：`chore: 更新双路径任务6子模块指针`。
3. 回报两个完整 40 位哈希、实际文件清单、gitlink 相等和两仓库状态；不预填提交号。若字节已变或已提交，先核对真实状态，不重复提交。

两次提交后重新核对两端分支/HEAD、`git ls-files -s -- starway-agent`、`status --short --untracked-files=all`、未暂存/暂存差异。跟踪文件应无挂起改动；保留 app 日志不妨碍开工，但不能据此宣称工作树完全洁净。

实施纪律：不切分支，不搬回主检出，不 reset/checkout/clean/stash；不安装依赖、不启动子代理、不写持久记忆；不复制/修改 `.env` 或凭据、不打印完整连接串；不写数据库/Redis/对象存储、不停止任何用户服务、不按进程名杀进程。所有模型测试使用假依赖或本地 MockTransport，**不向真实模型端点发请求**。新增权限、文件或范围先停下申请。

历史日志删除事项已披露，不重复“清理”或伪造恢复；现同名日志不视为丢失原件的替代。规划文档与主检出的其他未跟踪文件不整理、不提交。

## 二、限定读取与复用事实

按顺序只读相关接口和分支，不反复全文阅读旧任务报告：

1. 冻结设计 §10、§11、§14、§15.1；完整方案只读任务 7 和测试/提交纪律。
2. `agent/dual_path/usage.py`、`budget.py`：中立用量、预留/确认/结算/释放、终态、核查保护和剩余时间；不重写计费算法。
3. `context_builder.py` 的 `RoleContextResult`、SDK 副本转换；`context_state.py`、`tool_executor.py` 只读运行绑定/关闭入口。不改任务 6 装配与裁剪。
4. `types.py` 的领域模型、`solver_decision_adapter`、`checker_decision_adapter`；分类领域输出留任务 8，不能在这里实现分类器。
5. `agent/clients/llm_client.py` 的流式/视觉接口及安全异常；`services/runtime_dependencies.py` 只读 SDK 创建、主/旁路思考配置、视觉和共享连接生命周期。
6. `core/runtime_config.py` 只读既有模型、密钥、超时和视觉配置；`services/token_budget.py` 只读完整消息估算与 `TokenBudgetPolicy`/物理窗口检查。
7. `image_observation.py` 的 `VisionObservationCapability`、`MeasuredVisionObservation` 与用量边界；`vision_analysis_service.py` 只读初读既有修复上限。禁止复制视觉下载/授权/解析链。
8. 已安装 SDK 的 `with_options`、请求参数与 usage 字段，以及本任务相关既有测试/导入守卫。只读已安装代码，不升级依赖。

已核对的复用事实：

- Runtime 现有 SDK 创建已显式 `max_retries=0`，主线流式适配显式 `thinking_enabled=True`、`reasoning_effort="high"`；不得在新层默认关闭或悄悄借用旁路禁思考策略。
- 旧流式接口只产文本片段，旧视觉接口只产字符串，均不足以完整传递 usage。新层直接适配已有 SDK 的一次调用，不修改旧接口、不假装从字符串恢复供应商用量。
- `ReportedModelUsage` 的 `None` 是未知，真实零与缺失不同；`ModelTokenEstimate.output_reserve_tokens` 已包含推理预留，不能再相加。最终结算复用 `settle_model_request()`。
- 任务 6 的角色结果冻结了消息，但不含运行身份与完整模型配置。新层显式绑定原运行/原预算，并对实际发送副本重新估算；不能把旧 metrics 当成任意型号窗口的准入证明。
- `observe_image` 已在执行器预留模型＋工具并由 `MeasuredVisionObservation` 确认/结算。新视觉传输适配只发一次，不能再套一个预算调用层造成双计量。

本轮第一闸门核对型号能力时，可只读供应商官方文档，记录链接/核对日期/适用型号与模式，不发模型请求。不能用 OpenAI SDK 字段存在证明兼容供应商支持它，更不能只凭型号名或配置大数值证明窗口。

## 三、精确文件白名单

路径均相对子模块 `starway-agent/`，六个新增文件：

| 文件 | 职责 |
| --- | --- |
| `agent/dual_path/model_config.py` | 五角色配置、能力声明、启用校验、不可变运行快照与安全版本元数据 |
| `agent/dual_path/model_transport.py` | 既有 SDK 单次传输、请求参数、usage 映射、安全错误和视觉单次桥接 |
| `agent/dual_path/model_client.py` | 四文字角色调用、原预算绑定、严格领域解析、有限恢复和安全调用记录 |
| `tests/test_dual_path_model_config.py` | 配置、冻结、能力/窗口/输出约束、禁用与无关密钥测试 |
| `tests/test_dual_path_model_transport.py` | 假 SDK/MockTransport、一次调用、usage、思考参数、错误泄漏与视觉边界 |
| `tests/test_dual_path_model_client.py` | 真实预算＋真实上下文结果的调用、恢复、取消、计量与反证测试 |

根工作树仅在最终获批后更新 gitlink。不改 Go、协议、迁移、依赖、环境文件/示例、旧全局客户端、Runtime 工厂/执行器、Prompt、工作流、长期记忆或任务 1～6 实现。配置示例和生产装配留后续卡片。

发现既有导入守卫与合法消费冲突，先报告具体文件/断言、提出最小白名单扩展；不动态导入、改名或反射规避，不把所有业务模块豁免。六文件名称可在第一闸门提出等价调整，获批前不创建。

## 四、接口与配置冻结草案

名称/职责作为草案，真实签名在第一闸门冻结，不要求照名称制造多余抽象：

- `RoleModelSettings`、`ModelCapabilities`：五个逻辑角色 `classifier / simple_generator / solver / checker / vision`。前四个对应任务 6 角色；vision 只提供视觉配置与单次适配，不塞入文字上下文角色联合。
- `DualPathModelSettings.from_environment(environment, runtime_settings, ...)`：显式注入映射与已有配置；不得导入旧 `core.database`/`ai_service` 触发全局客户端或自动加载环境文件。
- `RunModelConfigSnapshot`：运行开始冻结五角色配置及受控配置版本；同型号可承担多个角色。快照深层不可变，不保存密钥，不把 endpoint/Prompt/响应放进 repr 或观测。
- `SingleShotModelTransport.complete_once(...)`：一次物理请求，返回内部正文＋中立 usage＋受控结束原因；不预留/结算预算，不自动重试、不格式修复、不发布答案。
- `RunRoleModelClient.complete_structured(...)`：绑定可信 `run_id`、**原** `RunBudget` 和上述快照，消费 `RoleContextResult`、角色及程序提供的输出校验器。四文字角色共用一个预算，不为每个角色或每次重试创建台账。
- `ModelCallRecord` / `ValidatedModelResult`：输出领域值与每次尝试的安全元数据（角色、实际型号、版本、尝试种类、耗时、TokenCharge/异常标签）；正文/推理内容不进入日志、错误或默认 repr。
- 视觉桥接暴露任务 4 所需 `capability`/`complete_observation(messages=...)`，内部仅调用单次传输并返回字符串。初读只留复用接点，不改已有三态/修复/持久化。

文字结构校验复用任务 1 的模型/TypeAdapter；solver/checker 行动必须一选一，不能把未知 action 当成功。分类 schema 在任务 8 提供，本任务以严格测试领域模型证明通用调用契约，不提前写分类 Prompt/选路逻辑。校验器仅由可信程序注入，不成为用户/模型可填写的参数。

配置规则：

1. 新开关建议 `AGENT_DUAL_PATH_ENABLED`，默认 false。禁用时不创建客户端，不要求补齐角色窗口/密钥，不改变旧 Runtime 启动；本任务不把开关接入线上。
2. 角色型号默认继承已有 main/vision 配置，不宣称已有型号已经是最佳轻量/高能力档。建议角色覆盖前缀 `AGENT_DUAL_PATH_<ROLE>_`；型号、超时、输出预留、窗口、思考/能力参数的精确键名与继承表先交第一闸门。
3. 复用现有 SDK/密钥来源，不新增五套 API Key 或供应商。SDK 由外部可信工厂注入；新层不拥有共享底层连接，不关闭它，不读取/记录密钥。若需 `with_options(max_retries=0)`，只创建共享连接的视图，不改原客户端全局参数。
4. 启用时必须有可核对的窗口、单次输出上限和供应商参数语义。能力包含适用型号/模式、输出上限参数、推理是否计入该上限与 usage 包含关系；未知 usage 可保守计量，**未知输出约束不能伪装为已强制有界**。
5. 文字调用总输出预留首版沿用 6000 的设计起点（包含推理，不是额外 6000），不机械用于所有型号；视觉沿用已有明确边界。模型不支持该值/窗口或思考模式时先报告，不静默降低输出、关思考或换弱模型求绿。
6. solver/checker 默认保持已有主线思考配置；classifier/simple_generator 未覆盖时也不能隐式继承旁路的 disabled。只有明确配置且供应商支持时才传相应思考/推理参数；无原始推理内容观测。
7. 温度、超时等数字拒绝 bool、NaN/Inf、负值及非法范围；未知字段拒绝。字符串环境变量在专门解析边界转换后严格校验；错误为固定码/固定消息，不回显输入或秘密。
8. 窗口/输出/请求参数必须来自**同一冻结角色设置**。为任务 6 提供纯策略映射，保留软/硬/近期轮数设置；不修改原上下文或提高裁剪上限。真实发送前再次确认 `估算完整输入 + 包含推理的输出预留 < 该模式窗口`，等于也拒绝。
9. 快照复制调用方可变容器；环境/配置后续变动只影响下一运行。config/prompt/schema 版本由可信调用方明确提供并校验，Skill/工具版本沿用已有事实，不造重复注册表。禁止中途热切换、自动备用型号或按异常偷偷改供应商。

## 五、单次传输与用量能力

文字首版使用非流式结构化调用，`stream=False`；最终答案流式发布由后续任务负责。不得把中间推理/未核查候选直接流给用户。

1. 传输严格一次 SDK create；关闭 SDK/包装层隐式重试。请求只用受控参数，不接受任意 kwargs/extra_body 绕过输出或模型限制。`response_format`、输出上限参数及思考字段按供应商能力映射，不凭 SDK 兼容接口猜测。
2. 正文只接受明确可用的单候选字符串；工具调用、拒绝、空响应、错误 shape 与未知结束状态不得冒充领域成功。`length`/截断明确失败，不能把截断 JSON 当正确答案或通过小输出额度迫使停止思考。
3. usage 只在此层做供应商映射：prompt/input、completion/output、reasoning、total、包含关系进入 `ReportedModelUsage`。缺失保留 None；非法数值保守处理并标明异常事实，不能强转 bool/字符串/负数或影响已开始请求收口。
4. 不能由 `completion_tokens_details.reasoning_tokens` 字段存在推定所有兼容供应商都把推理计入 completion。按已核对能力给关系；未知为 None，结算留任务 2 算法。
5. cached_tokens 不从实际输入/累计 token 中自行扣除，不把费用折扣当 token 未发生。不解析价格、不报告精确金额。
6. 返回正文以紧凑 UTF-8 **64 KiB** 为应用层接受上限，孤立代理字符编码失败固定拒绝；不截断后继续解析。该检查在 SDK 响应形成后发生，不宣称它能限制网络层总接收内存。
7. SDK/HTTP 异常只映射受控类别；不保留原始异常作为 cause/context，不输出 ValidationError/SDK 原始文本、响应、URL、签名、Base64、题干或局部变量。不是只写 `raise ... from None` 就算异常链安全，测试须检查实际链及格式化文本。

视觉桥接保证任务 4 的单请求/强制输出上限能力，返回字符串不追加恢复循环。当前视觉门面仍按已有保守计量，不在本任务改其 usage 契约；这项限制必须写进报告。初读全链共享预算接线和视觉实际 usage 进一步贯通留生产装配/后续卡片，不声称已经上线。

## 六、共享预算、冻结和期限

一次结构化操作的流程：完整输入冻结/校验 → 物理窗口检查 → 原预算预留 → 发送边界确认 → 单次传输 → 恰一次结算 → 终态复查 → 严格领域解析或有限恢复。

1. 角色、快照与上下文结果必须一致；跨角色结果拒绝。构造验证可信运行编号/原预算绑定，不从 SDK 消息或模型输出读取运行身份。调用开始前冻结全部发送消息与辅助结构，首次 await 后外部变动不能改变本次请求。
2. 用真实发送副本估算全部 system/user/assistant/schema/修复提示/Pin；复用 `estimate_message_tokens`/完整消息估算口径。不能只算问题、旧 metrics 或错误摘要；Pin 每次实际发送都重新计入。
3. `purpose` 由可信编排决定：普通角色为 work，checker 为 verification；工具内部核查用途保留既有规则。不新增核查轮次/solver 轮次计数，这些由后续业务编排控制。
4. SDK create 紧前确认模型边界，确认与调用之间不插额外 await。未发送预检失败/取消释放预留；已开始成功、失败、超时、取消均结算一次；有合法 usage 用它，没有按任务 2 保守结算，不能退款成零。
5. 任意解析、用量映射或异常收口失败不能留下 in_flight；不能为“修复异常”重复 settle。结算可能把台账置为 token_overdrawn，之后禁止返回业务成功/安排新请求；closed/超限优先，沿用既有固定预算错误。
6. 同一操作总 deadline 覆盖排队/并发锁等待、传输、解析、退避和格式修复；每次尝试局部超时取角色超时与剩余总时间的较小值，不重新起运行计时器。
7. 用 `asyncio.timeout(...).expired()` 区分本层期限与依赖提前 TimeoutError。外层总期限到达 → deadline_reached、不重试；受控局部/SDK 超时且预算仍有效 → 有限技术恢复；裸依赖 TimeoutError → 保守不可用，不能假称总 deadline 或推定可重试。
8. 外部取消先关闭**同一个**预算、收口当前预留/结算后原样传播 CancelledError；不能吞取消返回模型成功。结束后的迟到响应禁止返回成功或触发恢复。共享 SDK 不由运行层关闭。
9. 如使用串行锁，锁等待也计入总期限，等待前冻结输入；如支持并发，预留必须在 await 前原子完成，每个凭据独立收口。不得通过新建预算/新客户端“解决”并发。

## 七、有限恢复：一个操作最多三次物理请求

本轮冻结上限：原请求一次＋**技术重试最多一次**＋**格式修复最多一次**，总物理请求最多三次；两种额度在整个操作内共享，不按阶段重置。

| 情形 | 行为 |
| --- | --- |
| 合法领域 JSON | 返回领域结果；不自动执行其工具，不等于答案已核查通过 |
| 非空、有界正文但 JSON/领域格式非法 | 最多一次格式修复；不是重新解题/重新规划 |
| 修复仍非法 | 固定 model_output_invalid；不得再调用 |
| 明确受控连接/局部超时、429、5xx | 同一型号最多一次技术重试；逐次预留/确认/结算 |
| 认证/权限/参数/配置、截断/拒绝、未知错误 | 不自动重试，不格式修复，不弱模型降级 |
| 总期限/预算终态/外部取消 | 立即收口，不安排新尝试 |

技术恢复可发生在原请求或修复请求，但整个操作只能使用一次。例如“技术失败→成功但格式非法→修复”共三次；“格式非法→修复技术失败→重试修复”也共三次，不能重新从原请求开始或再获一个修复名额。被本地预算拒绝的未发送尝试不伪算物理请求。

修复保留本角色原始有效上下文、完整必要条件/Pin、原 schema 和固定短指令，把错误输出明确标为不可信待修格式材料；不携带画像/探索等本角色禁止字段。修复提示的异常摘要仅受控错误码/类别，不贴 SDK/Pydantic 异常。

重建后重新估算和验证窗口；放不下就明确拒绝，不截断原题/Pin/错误输出，不另调摘要模型。修复输出仍严格校验，不能当作可信补丁合并非法对象。退避只用一次有界等待并受原 deadline 约束，不执行隐藏循环或无限 Retry-After；精确规则第一闸门冻结。

业务修正、换方法、升级路径、核查反馈不由这一层自动执行。次数/耗时/用量按实际角色和尝试种类记录，不记录原始思考链或敏感正文。

## 八、第一审查闸门（只读，先停）

报告八项后等待批准，不创建六文件、不写代码/数据库、不跑全量、不暂存：

1. 任务 6 实际两项提交、两仓库状态、gitlink 相等、现存日志保留清单。
2. 六文件是否存在/有用户改动；限定读取的真实复用点与潜在守卫冲突。
3. 五角色配置/继承表、准确环境键名、禁用行为、纯策略映射与冻结签名。
4. 当前型号/模式能力表：官方只读来源与日期、窗口/输出/推理包含关系、SDK 参数映射；逐项区分已核对/未知。不能以未知能力放行生产配置。
5. 单次传输、预算调用层、视觉桥接的签名与职责；确认视觉不双计量、旧路径不接新层。
6. 各失败阶段的释放/结算表、总/局部/裸超时与取消分类、三次上限恢复树。
7. 测试矩阵、两项反证的唯一锚点、正向对照和实际断言；新增 import 各自用途。
8. 只复用现有测试环境、无付费/无新密钥/无生产接线，进度仍 6/18；确需扩权先列精确原因。

能力资料不足时可提出“显式配置＋拒绝未知能力”的最小实现，不编造具体型号参数。第一闸门审批配置契约，不是准许测试真实模型质量或支付调用费用。

## 九、测试矩阵与两项强反证

新增测试使用真实 RunBudget、真实任务 6 结果/策略、脚本假 SDK；只对模型/时钟/网络做替身。禁止付费端点；真实 SDK 测试使用 MockTransport，验证请求次数而非只看 wrapper 计数。

| 组 | 必测项 |
| --- | --- |
| 配置 | 默认禁用零创建/不要求无关密钥；五角色独立覆盖＋同型号合法；solver/checker 思考保持；非法数值/未知字段拒绝不回显；配置深层冻结与下一运行更新；窗口/输出未知拒绝；策略与实际参数同源 |
| 传输 | 单次 create、SDK 重试为零、共享底层不关闭；正确输出上限/思考参数、无流式；严格结束状态/正文形状/64 KiB/非法 UTF-8；视觉 capability＋单次请求，外层已有模型/工具计数不翻倍 |
| 用量 | 完整 usage/缺失/真实零/非法数值；推理包含 true/false/未知；total 与分项矛盾；缓存输入不扣；格式非法也先结算；供应商字段映射不复制任务 2 算法 |
| 预算 | 预检拒绝零请求/零变化；确认紧邻发送；成功/SDK异常/解析失败/取消均无悬挂；模型、token、核查保护阻止恢复；实际超估后超限禁止成功；每次修复/重试重新扣模型次数和 Pin 输入 |
| 上下文 | 错角色拒绝、实际消息＋schema＋修复材料全估算；窗口低于/等于/高于边界；必要内容不能截断；等待期间修改原容器不影响本次；外部修改 SDK 副本不污染下一调用 |
| 恢复 | 原成功一次；格式修复两次；技术重试两次；两类恢复交错最多三次；第二次格式非法/第四次企图零调用；错误类别正/负对照；不换型号/不关思考；退避受总期限约束 |
| 期限/取消 | 锁等待超时未发送释放；局部慢请求与总期限先到；提前裸 TimeoutError 非 deadline；外部取消关闭原预算且传播；已开始/未开始两态结算/释放；迟到返回不发布成功 |
| 安全 | 合成题干/响应/推理/密钥/签名/URL标记不在 repr、异常链、格式化日志及安全记录；正向错误分类仍可见；测试不构造/关闭生产客户端，不新增持久化 |

先写实际行为测试，红灯必须跑到目标断言；缺模块的收集错误只算脚手架证据。恢复/取消测试优先用事件屏障和注入时钟；总局部期限至少一项用可控异步慢响应证明，不能只在等待结束后检查时间。

仅两项强反证，不机械扩大突变数量：

1. 移除发送边界预算 confirm → 在实际 SDK 已调用之后，已开始次数/保守结算的真实台账断言转红；先断言调用与计量，再判错误，不能以凭据状态异常代替行为证据。不能靠编译失败/缺方法/额外人为 raise 当证据。
2. 单点把新适配视图的 SDK `max_retries=0` 改成 1 → MockTransport 的“503 后若再次请求则 200”脚本出现第二次底层 HTTP 请求，单次传输只许一次的计数断言转红；无故障正向对照仍绿。只改新视图，不修改旧工厂或已安装 SDK，不连真实端点。三次总上限和交错恢复树另由正常矩阵直接证明。

临时补丁仅白名单，锚点恰命中一次、实际字节变化；备份仓库外。目标转红后按字节恢复、核对 SHA-256 并复跑绿。哈希只证明最终恢复，不证明过程中没有其他操作。若测试未命中预定断言，先修测试与披露，不伪造结论。

## 十、测试环境、命令与证据成本

cwd 为执行工作树子模块；Python 固定使用主检出现有 venv。复用任务 6 已批准的**当前测试进程**环境，不落环境文件：`PYTHONDONTWRITEBYTECODE=1`、旧导入 `DATABASE_URL=sqlite+aiosqlite:///:memory:`、测试 Redis db15、固定假 API/DashScope/JWT 值、Runtime 已批准的只读 starway_test DSN。SQLite 不替代 Runtime PG；不自行提高权限/改开发库或补真实密钥。

新增测试不需要真实数据库/Redis/MinIO、不新建夹具。既有全量依赖仍按批准矩阵；缺环境/服务时停报告，不擅自启动、停服或绕过。

```powershell
Set-Location -LiteralPath "D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent"
$task7Python = "D:\computer\project\starway-agent\.venv\Scripts\python.exe"

& $task7Python -m pytest -p no:cacheprovider --collect-only -q tests/test_dual_path_model_config.py tests/test_dual_path_model_transport.py tests/test_dual_path_model_client.py
if ($LASTEXITCODE -ne 0) { throw "任务7新测试收集失败" }

& $task7Python -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_model_config.py tests/test_dual_path_model_transport.py tests/test_dual_path_model_client.py
if ($LASTEXITCODE -ne 0) { throw "任务7模型与预算聚焦失败" }

& $task7Python -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_usage.py tests/test_dual_path_budget.py tests/test_dual_path_context_builder.py tests/test_dual_path_context_state.py tests/test_dual_path_tool_executor.py tests/test_llm_client.py tests/test_runtime_dependencies.py tests/test_token_budget.py
if ($LASTEXITCODE -ne 0) { throw "任务7预算、上下文、视觉或旧客户端回归失败" }

& $task7Python -m pytest -p no:cacheprovider -q -rs
if ($LASTEXITCODE -ne 0) { throw "任务7Python全量回归失败" }
```

PowerShell 受限可用等价 bash；每条立即检查退出码，前一失败不能被后续成功掩盖。先在第一闸门核对以上既有测试路径确实存在；新测试收集非零，聚焦/回归 0 FAIL、0 Skip。

前序全量四条 Redis 条件 Skip 可逐项解释保留（INTEGRATION_KEY、ADMIN_URL 的两个场景、CROSS_LANGUAGE_PHASE=read），不为本任务机械播种；新增必做用例不能 Skip。记录实际命令/cwd/日志/计数，不把探针执行成功当测试红灯。

节省重复消耗：聚焦修复→既有回归→两项反证还原→最终代码/测试冻结后全量一次；字节再变则重跑受影响聚焦/回归和全量。根只更新 gitlink，不跑 Go/race/迁移；不安装静态工具、不全仓重排版。

证据目录 `D:\claude\config\jobs\6bb63194\tmp\t7\logs`；变量用 `TASK7_EVIDENCE_DIR`，source 旧环境脚本后核对路径不被覆盖，不复用 `HERE`。新日志名独立，保留失败/红绿/反证记录，不删除或移动任何 app 日志，不写持久记忆。

## 十一、第二闸门、精确暂存与提交出口

对最终六文件与本轮日志做敏感扫描，带合成正控制、干净负控制；命中逐项定性，不放宽规则求绿，不打印真实秘密。核对无范围外修改，子模块仅显式暂存：

```powershell
git add -- agent/dual_path/model_config.py agent/dual_path/model_transport.py agent/dual_path/model_client.py tests/test_dual_path_model_config.py tests/test_dual_path_model_transport.py tests/test_dual_path_model_client.py
if ($LASTEXITCODE -ne 0) { throw "任务7精确暂存失败" }
git diff --cached --name-only
git diff --cached --stat
git diff --cached --check
if ($LASTEXITCODE -ne 0) { throw "任务7暂存空白检查失败" }
git diff --name-only
git -c core.quotePath=false status --short --untracked-files=all
```

逐文件核对索引 blob 等于最终已验证工作树；根 gitlink 此时不暂存/更新。第二闸门报告八项：

1. 任务 6 实际提交、两端身份；六文件改动/导包/规模与获批偏差。
2. 五角色配置与能力证据、窗口/输出/思考参数同源、冻结/禁用/共享客户端生命周期。
3. 每次实际请求的预留→确认→结算、usage 映射/缺失事实、核查保护与迟到/取消收口；视觉不双计量。
4. 结构化领域输出和三次上限恢复树、真实请求次数/逐次用量/Pin重计；不自动业务修正、不弱降级。
5. 总/局部/裸超时、发送前/后取消、预算超限、实际消息与修复窗口边界测试。
6. 完整命令/退出码/计数/每项 Skip、行为先红后绿、两项反证转红与字节恢复；回归/工具失误如实披露。
7. 最终冻结与索引相等、敏感扫描控制项、app 日志保留、零真实模型调用/无 Go/协议/生产装配改动。
8. 进度仍 6/18，任务 7 实现完成待审、提交号留空；型号质量/速度/真实费用未验证，视觉 usage 贯通及线上接线未完成。

随后停止等批准：不提交、不推送、不更新 gitlink、不进入任务 8、不合并/清理工作树。

获批后先子模块仅提交实际获批文件，建议 `feat: 新增分角色模型配置与预算调用层（双路径任务7）`；再核对子模块新完整 HEAD，根工作树仅暂存 `starway-agent`，建议 `chore: 更新双路径任务7子模块指针`。回报两个完整 SHA、清单、指针一致性与保留日志。

两次提交完成后工程 **7/18 = 38.89%**。本任务交付的是受控模型调用基础设施，不等于分类/自主 Agent/独立核查已经上线。下一张为任务 8“分类器与三种回答模式”，另行制卡。
