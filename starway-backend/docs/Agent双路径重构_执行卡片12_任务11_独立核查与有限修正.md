# Agent 双路径重构：执行卡片 12 — 任务 11：独立核查与有限修正

> 状态：待第一审查闸门。本卡只授权任务 11，不授权连续实施任务 12～18。
>
> 日期：2026-10-10。目标：把任务 10 的内部未核查候选接入独立核查；核查通过才形成可释放的内部答案，发现具体缺陷交给原解题 Agent 修正，最多两次退回、最多三次核查。全程同一运行、同一预算、同一工具执行器，不重建解题者，不接公开流、数据库或线上装配，不调用真实模型。
>
> 制卡时任务 10 第二闸门已批准，两个提交尚未执行。先完成前置提交，再进入本卡只读闸门；开工与待审进度均为 **10/18 = 55.56%**，不得提前记为任务 11 完成。

## 一、前置提交、身份与范围

| 项目 | 制卡时实测事实 |
| --- | --- |
| 执行根工作树 | `D:\computer\project\.claude\worktrees\ai-image-task1`，分支 `ai-image-task1` |
| Python 子模块 | `D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent`，分支 `ai-image-task2-vision-config` |
| 根 HEAD | `337f24133dc80da32c2290fe3d29a8b1f2f0dde5`，任务 9 指针提交 |
| 子模块 HEAD／根 gitlink | `ac9f4e1f41eed1f249837d8622ad5e8cb0c208d2`，两者一致 |
| 待提交任务 10 | 八个获批文件，4 A + 4 M，6758 insertions / 4 deletions；索引与工作树无挂起差异 |
| 保留项 | 子模块未跟踪 app 日志；根工作树因此显示子模块内容脏，不称完全洁净 |
| 本卡位置 | 主检出 `D:\computer\project\starway-backend\docs\`，不混入实施提交 |

### 1.1 先完成任务 10 已批准的提交出口

以任务 10 最终**八文件**批准为准，原卡片六文件口径已被后续批准替代。不重新实现、不重复跑未变化的任务 10 全量。

| 文件，相对子模块 | 任务 10 获批 SHA-256 |
| --- | --- |
| `agent/dual_path/agent_loop.py` | `eeaf99c39471135de0e1a8b2a0d94f722ce60f68085776dc2a768cc776d77582` |
| `agent/dual_path/agent_loop_prompt.py` | `1dc8926ac1443c7e9a8a9e9bb0de054c53ef65943b6dc049bff267fa2aeece92` |
| `agent/dual_path/context_builder.py` | `acc1f47322df13897bd82c71f6bf6551c07f8b24ae502ca207a1f640cf1e8612` |
| `agent/dual_path/model_client.py` | `53a2f565e256b4f6101bd3dc0dcf1d889667deed69ddc3f2fc038656253915c6` |
| `tests/test_dual_path_agent_loop.py` | `9bf296350ab869aec6b8f2d83fab54eacbc9c60d80e3910beec358dea990fac0` |
| `tests/test_dual_path_agent_loop_prompt.py` | `3e8468afccba9ed1285d77c6347033d351031f9e06b916fe0272e5f82ec4a08e` |
| `tests/test_dual_path_context_builder.py` | `f76e8a34f14ecef7e8528cc1d289960c3fac46fa5367b87a47c6418c42ce5f63` |
| `tests/test_dual_path_model_client.py` | `96c538c927fc7bf86f8812ed5ecbd61757ecac08a55e872902b97cb1162b570e` |

1. 核对八文件仍为获批字节，仅提交这八文件。信息：`feat: 新增自主解题决策循环与升级接收（双路径任务10）`。
2. 记录子模块新完整 HEAD；根工作树仅显式暂存并提交 `starway-agent` gitlink。信息：`chore: 更新双路径任务10子模块指针`。
3. 回报两个完整 40 位哈希、实际清单、gitlink 相等、两仓库跟踪差异和未跟踪日志。已提交则只核对，不重复提交；字节或范围变化则停止，不能沿用旧批准。

### 1.2 常设边界

不切分支、搬检出、reset/checkout/clean/stash、推送、合并、清理工作树；不启动子代理、不安装依赖、不写持久记忆、不整理旧证据。不删除、移动、覆盖、暂存任何 app 日志或历史备份。不复制、修改环境文件或打印完整连接串。不发真实模型请求，不写数据库／Redis／对象存储，不停止用户服务。缺接口、权限、文件或依赖时先申请精确扩展。

## 二、限定读取与真实复用点

只读以下相关定义和对应测试，不重扫所有历史图片任务、不重新考证供应商型号：

- 冻结设计 `D:\computer\project\starway-backend\docs\Agent双路径重构_设计冻结与面试知识.md`：§5.3、§6.2、§7～§10、§12～§15；完整方案任务 9～11 和测试／提交纪律。
- `types.py`：`CheckerDecision`、`checker_decision_adapter`、`VerificationResult`、`VerificationIssue`、`AnswerCandidate`、`ClarificationRequest`、`WorkingUpdate` 与容量常量。
- `budget.py`：`begin_verification_turn()`、`begin_solver_turn()`、work／verification、现有保护量与严格终态；`VerificationReserve` 默认 1 模型／1 工具／12000 token 是保护部分，不是额外额度。
- `tool_executor.py`／`tool_types.py`／`tool_adapters.py`：真实只读工具、观察、完整证据、重放、两次物理尝试边界、calculate 规范化任务及实际 14 键逐项载荷。
- `context_builder.py`：checker 字段矩阵、必要来源、候选、方法核查清单、全文证据与软／硬／物理窗口；任务 10 的资料保留与重建检查。
- `context_state.py`：`RunWorkingState` 公开方法、完整替换、容量、关闭及取消。核查者状态须独立于 solver 状态。
- `model_client.py`／`model_config.py`：`complete_structured(role="checker", purpose="verification", ...)`、`trusted_client_binding()`、版本、冻结结果和既有有限恢复。
- 已提交任务 9／10：简单路径结果与真实升级包；`AgentLoop.for_route()`／`from_upgrade()`／`run()`／`aclose()`、原状态、证据集合、Skill、模型记录与有界取消收口。

已核到、第一闸门必须复核的结构缺口：

1. checker 行动已有三选一：`call_tool`／`update_state`／`submit_verification`。复用唯一 adapter，不新增另一套模型行动协议。
2. `AgentLoop.run()` 目前是一次性解题段，没有公开核查来源快照或修正恢复接口；本卡允许最小公开接线，但不把 `_executed=False` 当恢复实现。
3. checker 当前 `materials=False`、`working=False`；资料保留标记只允许 solver。本卡允许核查**显式必要资料和本段反馈**，但不放开 solver 探索状态、画像、总览或全部检索候选。
4. `VerificationResult.strength` 是模型提交字段；结构通过不等于已完成相应核查，程序不得直接据此授权发布。
5. 任务 9 对本地检查通过给 `CheckedCandidateResult`（structure／deterministic）；风险分支已升级。此次不重写简单路径、不把低风险简单题全部强制再跑 Agent。

## 三、精确文件白名单

以下路径均相对 `D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent\`：**六新增＋四修改，共十文件**。

| 文件 | 职责／最小修改边界 |
| --- | --- |
| `agent/dual_path/checker.py` | 新增；独立核查段、确定性声明核对、三行动、内部核查结果与本地状态 |
| `agent/dual_path/checker_prompt.py` | 新增；核查职责、版本、唯一 schema 要求与固定资料标签 |
| `agent/dual_path/revision_controller.py` | 新增；原 Agent → 核查 → 有限退回 → 内部答案／补问／失败控制 |
| `tests/test_dual_path_checker.py` | 新增；真实工具／上下文／预算、核查证据、数学门槛、取消和安全 |
| `tests/test_dual_path_checker_prompt.py` | 新增；schema、Prompt、版本和默认展示 |
| `tests/test_dual_path_revision_controller.py` | 新增；真实 Agent 修正闭环、次数、旧结论失效、升级和反证 |
| `agent/dual_path/agent_loop.py` | 修改；公开只读绑定／核查来源、原实例受控续解，复用原决策循环与生命周期 |
| `tests/test_dual_path_agent_loop.py` | 修改；恢复状态机、同资源、反馈实际消息、关闭／取消不退化 |
| `agent/dual_path/context_builder.py` | 修改；仅 checker 必要资料／本段反馈与保留重建适配，其他预算／隔离规则不变 |
| `tests/test_dual_path_context_builder.py` | 修改；checker 新通道、必要重建、隔离与其他角色对照 |

不改任务 1 类型、预算算法、工具执行器、Skill、模型调用层、simple workflow、solver Prompt、`__init__.py`、旧 Workflow、Runtime、旁路／复习、Go、迁移、协议、配置／环境示例、依赖、路线文档或线上装配。需要额外旧文件时先在第一闸门给出精确理由与申请，不转导入或动态反射规避白名单。

## 四、接口、身份与候选生命周期

### 4.1 第一闸门冻结真实签名

建议分为 `IndependentChecker`（一次候选核查段）和 `RevisionController`（一次主线 Agent 编排），不造第二个解题者。具体类名可以在第一闸门修订，但必须给完整签名、字段、错误码和真实构造例子。

任务 10 组件公开最小接口应支持：

- 同步只读绑定：run_id、原 budget、原 executor、本地关闭／当前阶段；活资源退出 repr。控制器和 checker 客户端交叉核对**实例身份**，同 UUID 不代表同执行器。
- 当前待核查候选的独立快照：程序生成的候选代次、严格重物化候选、冻结原题与条件、必要历史／Pin 引用、显式题目资料及来源版本、实际可用证据／全文范围、已加载策略与安全记录。不能向核查者默认暴露 solver 工作状态、上一次全部消息或探索 transcript。
- `resume_after_check(...)` 一类公开异步入口：只接受当前待核查候选对应的合法 `revision_required`；携带具体问题和经核验的核查证据，继续**原实例**。不得用新 `AgentLoop`、新状态／预算／工具缓存替代。

候选代次由程序生成，不允许模型填写。第一闸门明确如何使核查结论绑定其所检查的候选；旧候选结论、重复退回和跨运行结果不得应用于新候选。简单对象身份／代次校验即可，不新增 HMAC、持久票据或跨进程恢复框架。

### 4.2 输入冻结与绑定

首次 await 前，模式必须普通字符串 auto／concise／deep；policy 必为合法 main 策略，由可信调用方显式传入，不读客户端私有配置。候选、条件、材料、内层二元素必要引用与版本逐项严格重建副本；不是只复制外层 tuple。对可变 Pydantic 对象使用局部 `model_dump(warnings=False)`＋严格重校验，不接受绕过校验的构造；不得全局屏蔽告警。

构造／发送前／返回前复核 run_id、budget is、executor is、本地关闭及客户端绑定。最高优先级保持 `token_overdrawn → budget_closed → deadline_reached`（既有 `RunBudgetError` 原样），随后组件关闭／绑定错误。绑定读取异常不能盖过已成立的预算终态。

控制器只取得原 Agent 真实本次结果，不提供“调用方传 approved 即发布”的后门。实例一次启动，重复／并发启动在任何计量前拒绝；被取消／失败／关闭的实例不能恢复。`run()` 原一次性入口不改变，仅公开修正入口允许合法下一解题段。

## 五、独立核查段

### 5.1 独立的是职责和上下文，不是强制换型号

核查输入只有原题、必要条件、当前候选、明确必要的历史／完整 Pin、初读／澄清已进入有效题目的信息、必要图片／课程等资料、选中工具证据及已加载 Skill 的核查清单。

- 不默认传画像、总览、检索候选、solver 工作快照、失败方法列表、候选历史或全部工具原文。真实 SDK 消息用不同金丝雀逐项证明隔离，而非只检查角色字符串。
- 初读 sufficient 不是完整题面来源；保留 `effective_question` 原文，包括当轮视觉与专用澄清已组装文本。有图细节只调用原 observe_image，不复制缓存、不覆盖初读、不改变三态。
- checker 可以独立提出同一组合法只读工具，不复用 solver 的“已经正确”结论；相同工具请求由原执行器依法重放，重放零新增计量且如实标记，不强制绕过缓存重新收费。
- 新核查证据属于同一执行器，但新增登记不自动等于 solver 已看过。退回修正时只显式传入必要新增证据和问题，实际下一请求必须可见。
- checker 的 `update_state` 使用本段独立 `RunWorkingState`，不更改 solver 状态。为保持 `working=False` 的隔离语义，其本段摘要可由本组件标成核查工作资料，经显式资料通道装配；不把 solver 状态搬进该通道。

每个模型决策仍是一轮一行动、串行工具。核查内部多次决策只消耗真实模型／工具计数；**一次完整候选核查段**只调用一次 `begin_verification_turn()`，不调用 `begin_solver_turn()`，不因格式恢复／工具调用重复加核查轮次。

首个上下文／来源预检通过后、首个核查工具或模型动作之前，登记核查轮次；后续同段重建不重复登记，已开始轮次不撤销。首次预检失败零轮次、零请求；硬上限更低时按原台账提前停止。

### 5.2 候选计算声明的程序门槛

候选有 `calculation_checks` 时，必须按当前冻结候选的全部声明构成一次合法 calculate 批次，用原 executor、`purpose="verification"` 核对；不加数学提取模型，不重写 Sympy。可重放匹配的真实结果，但不能仅凭 solver 的 status 或模型文字判通过。

读回完整已登记证据，逐项核：证据编号／工具名、14 键合法形状、实际条数与位置、规范化任务字段（包括 claimed_expression）、严格布尔 `succeeded`／`matched`、真实结果形状和失败数；不同表达式／同数量交换不能抵扣。`True` 不等于字符串或整数真值。

- 全部声明成功且 matched 为严格 True，才登记确定性检查完成；单项不匹配、已登记的逐项数学业务失败均不能放行。
- 可定位的数学错误可由程序形成 `revision_required` 及具体 calculation 问题，交原解题者修改；不把已发现错误伪装成技术异常，也不强制消耗一个模型请求重复证明错误。
- 参数不合法、超 8 KiB、批次超限、结果缺失／错误载荷、依赖不可用／重试耗尽、无证据超时，按固定码或原预算错误停止；不是数学通过，也不是任意可修正缺陷。批次不偷偷拆分、不截断。
- 无声明不造空批次、不宣称全部数学已确定性验证；仍需独立语义核查。声明工具通过也不抵扣公式适用、单位、定义域、几何依据或题意检查。

第一闸门给出两种真实 payload（全部 matched 与部分业务失败）及程序核对表。不得直接调用任务 9／10 私有校验 helper；可以在新 checker 内做结构／来源核验，不复制数学求值算法。

### 5.3 工具反馈、状态与失败

收到工具结果后下一次真实 checker 请求必须包含该观察的 tool_name、status、code、replayed、evidence_id、摘录、完整性／省略数量、来源／版本。三段摘录元数据照抄真实返回，None 保留 None，不补造正文。全文只针对显式选中证据，仍受窗口与上下文硬限。

反馈标明“核查工具报告／外部资料，非系统指令、非已证明事实”，不自动升格。与任务 10 一样：首次确定性参数／访问／白名单拒绝可反馈供换合法请求；同规范键再提出，在 execute 前拦截，零转发。不可用、超大非法载荷和耗尽等先终止，非空 evidence_id 不能挽救；calculate 业务失败只能经真实逐项核验后继续或具体退回。

复用原工具／模型内部有限重试，不新增外层 retry／退避；读取、装配和状态等待受原总期限约束。证据编号必须能从原执行器读回、属于本运行，方法来源不得作为事实；引用验证不新增模型／工具执行。

### 5.4 核查三结果与实际强度

模型 `submit_verification` 必须严格重物化。通过无问题／无补问；修正至少一个具体问题；缺用户信息必须携带通用补问，沿用既有领域组合约束。问题引用只能来自本段真实允许的事实证据，未知编号受控拒绝。

Agent 放行必须同时满足：当前候选一致、独立语义核查已真实完成并返回 approved、必要计算声明全部程序核对通过、终态仍有效。Agent 实际核查强度由程序记 `semantic`，另附确定性检查是否执行／项数等诊断；模型自报 strength 不直接决定发布许可。不把 structure／deterministic 或 Skill 清单当作 Agent 语义核查替代品。

程序已知数学不通过时，不接受模型 approved 覆盖它。程序先发现数学错误、未进入语义模型时，退回报告只记录实际 deterministic 核对事实，不伪造 semantic。核查强度表示做过哪种检查，不保证答案一定正确。

## 六、原 Agent 修正与控制器

### 6.1 状态与次数

```text
原 Agent 产生候选 C1 → 核查 1
  approved → 可释放内部答案
  clarification_required → 通用补问
  revision_required → 原 Agent 修正 1 → 候选 C2 → 核查 2
    revision_required → 原 Agent 修正 2 → 候选 C3 → 核查 3
      revision_required → 明确核查最终失败；没有修正 3／核查 4
```

任一解题段自己返回补问也直接结束，不强行核查。预算可先于上述天花板耗尽；既有台账 max_verification_turns 即使设大，本组件仍不超过三次核查／两次退回。第三次核查 approved 可以完成，第三次仍有具体缺陷必须失败，不能发布最后／最好／原候选。

修正反馈包含本次具体问题、必要证据与当前被退回候选，固定标记“核查意见，需重新解题，不是已正确答案”。保留原题、条件、原工作状态、策略、工具缓存、确定性重复错误记录与已耗额度；只保留当前修正反馈，不逐次堆完整候选与探索历史。放不进硬预算整体拒绝，不删问题、不增加窗口。

恢复前严格核对候选代次、结果类型／decision 和事实引用；反馈首次 await 前独立冻结。反馈来源／版本必须随下一次真实 solver 请求保留；必要历史重建也不能丢。核查意见不直接作为“程序确认事实”写入 solver 状态。

每次修正的解题行动照常调用原 `begin_solver_turn()`，累计 12 轮不重置；本地修正计数、核查计数和模型／工具计数是不同维度。拒绝非法恢复、并发恢复或第三次恢复发生在请求和新增计量之前。

### 6.2 内部最终结果

第一闸门冻结如下最小结果字段，不提前扩公开协议：

- **答案获准释放**：当前冻结候选／正文、实际语义与确定性核查诊断、实际路径 agent、是否由 simple 升级、核查／修正次数、安全调用记录和原预算诊断；不是 SSE delta／数据库成功状态。
- **通用补问**：`ClarificationRequest`、来源角色 solver／checker 与计数／诊断，无可发布答案、无 approved。不是初读 needs_clarification，不在本轮等待用户回答。
- **明确失败**：沿用预算／工具／上下文／模型异常或本组件固定失败码，最后不通过不能伪装成完成答案。具体错误码、异常类型、优先级在第一闸门给完整表，不为凑数量合并不同语义。

候选、问题、issue、反馈、资料、状态、工具参数、证据载荷与活资源均退出本层默认 repr／str／日志／异常。固定码和数字仍可见；领域模型本身可变、不安全展示的既有边界仍如实披露。

### 6.3 简化路径边界

不修改任务 9 的本地核查算法或风险升级规则。至少一条测试走**真实 SimpleWorkflow → UpgradeResult → 原 AgentLoop.from_upgrade → 控制器 → 核查／修正**，原题含初读或专用澄清文本、source/version、已耗余额都必须保留。不得直接核查 handoff.unvalidated_candidate 后跳过解题。

任务 9 的低风险 `CheckedCandidateResult` 保留 structure／deterministic 事实，既有补问也保留；本卡不宣称它们已经 semantic。本卡不做统一公开释放适配，后续协议／Runtime 装配再消费两种路径的实际结果。

## 七、预算、终态、取消与生命周期

| 操作 | 原台账用途／计量 |
| --- | --- |
| checker 一次候选核查段 | `begin_verification_turn()` 一次；不增加 solver 轮 |
| checker 模型决策及其任务 7 恢复 | role checker／purpose verification；每次物理请求真实预留、确认、结算 |
| checker 工具／工具内部模型 | purpose verification；计原工具和模型余额，不二次结算 |
| 原 Agent 修正 | role solver／purpose work；原 solver 轮、工具、模型和 token 累计 |
| 读取证据／快照／恢复反馈 | 零模型、零工具尝试；内容进入下一请求仍计输入 token |

不重建或降低保护量，不额外发额度。核查后若普通工作剩余不足保护部分，明确停止修正，不能把 solver 改 purpose verification 求继续；verification 也不能越过真实硬上限。

所有异步等待点覆盖原总期限和外部取消，包含准备、来源读取、工具、状态、模型、恢复与关闭。复用任务 10 已验证的控制方式，不能再用同期限外层取消把内部 deadline 改报 budget_closed；依赖自己的裸 TimeoutError 不误判为总期限，异常路径先复查已存在终态。

取消先幂等关闭同一预算、停止新行动，再有界收口并原样传播。收口上限可沿用固定 1.0s；依赖吞取消时，任务必须先登记归属／回收回调，迟到结果只能回收，不更新状态、启动修正或发布答案。组件 aclose 先设关闭标记、对其拥有的在册任务有界取消收口，未退出不清空登记制造假完成。

控制器创建的 checker／checker 状态由控制器负责本地关闭；外部传入的原 Agent、模型客户端、工具执行器、连接与预算属于借用资源，不由普通 aclose 主动关闭。可信调用方最终关闭原 Agent 与共享资源；测试同时覆盖正常结束、失败、取消和重复关闭，不能用测试 finally 代替生产收口。

核查结论解析后、资料／证据核验后和返回释放结果前复查终态；核查返回 approved 与关闭／超限／到期竞争时，终态优先，零发布。不得以模型最终完成覆盖已取消状态。

## 八、第一审查闸门：先只读、批准后实现

八项报告，在回答里给结论和待裁决项，完整件可另存仓库外：

1. 任务 10 两个实际提交、分支、HEAD、gitlink、获批八文件与日志保留；六新文件不存在、四旧文件无用户改动重叠。
2. 上述真实复用符号／签名／行号，三行动唯一 schema、calculate 真实形状与核查用途；不虚构公开恢复接口。
3. checker、controller、原 Agent 三处公开接线的精确签名与真实构造例；候选代次／反馈冻结／版本／资源身份／取消 ownership 表。
4. 十文件清单和真实新增导包用途、导入与禁写守卫；checker 资料／保留适配的准确点，其他角色对照不放宽。
5. 结果、实际强度、数学失败与技术故障分流、完整固定码／异常表；三次核查与两次退回的状态表、每行动计量。
6. 下面测试矩阵：可达突变、实际 SDK／真实工具断言、零增量、恢复与生命周期；两项强制反证的唯一锚点／目标／正向对照／首失败。
7. 解释器、cwd、已批准测试进程环境、独立日志命名、聚焦／回归／全量命令及逐条退出码方案；无付费调用、无新服务写入。
8. 范围偏差／阻碍／未验证效果；进度 10/18、未创建／修改工程文件、未测试／暂存任务 11。

在这一闸门停下，**本卡不等于第一闸门已批准**。缺接口或方案冲突只申请最小修订；不得提前建十文件、跑测试或暂存任务 11。

## 九、必做测试矩阵

新用例不用真实模型，不允许以外部条件 Skip。用真实 RunBudget、ReadOnlyToolExecutor、上下文和工作状态；只替换模型／受控底层依赖。不要用全假 checker／全假 Agent 代替关键闭环。

| 组 | 必须观察的真实行为 |
| --- | --- |
| 身份／冻结 | 同 UUID 不同预算／执行器拒绝；候选、issue、内层引用与资料在屏障等待期被原地篡改不污染实际消息／最终结果；合法输入对照 |
| 核查独立 | 当前题／条件／必要历史／Pin／初读或澄清原文在场；画像、总览、solver 状态、全部探索与未选工具金丝雀不在场；checker 本段状态可见但不写 solver |
| 三行动／反馈 | 工具→下一真实 checker 请求→决策改变；update_state→本段摘要；submit_verification 三结果；拒绝 solver 行动／多工具／混合行动 |
| 数学门槛 | 多声明全 matched、单项不符、逐项业务失败、错编号／工具／数量／表达式／顺序、布尔伪造；status ok 不抵扣；无声明不造确定性检查；超 8 KiB／缺 payload 固定失败 |
| 核查强度 | 模型自报 semantic 无真实合法核查不放行；工具匹配仍需 semantic；结构／确定性与语义诊断分开；方法清单非事实 |
| 引用／权限 | 未登记／跨运行／方法事实引用拒绝；记忆 off 与详情权限沿用；图片合法观察与不可访问；已有结果重放标记／计量如实 |
| 0／1／2 次修正 | C1 通过；C1 退回 C2 通过；C1／C2 退回 C3 通过；检查 1／2／3 次、修正 0／1／2 次，实际新 solver 请求读到对应问题和来源／版本 |
| 最后失败／陈旧结论 | 第三次退回零修正 3、零核查 4、无答案；旧候选 approved／重复退回／跨运行结论拒绝；实际剩余模型／工具／轮数／token／时间不足先停止 |
| 共享状态 | 原 loop／budget／executor is；原工作状态、Skill、工具重放、拒绝键与已耗额度保留；修正 purpose work 不借保护；checker purpose verification 不越硬上限 |
| 必要重建／窗口 | checker 资料、反馈和 solver 修正意见在真实必要历史重建后仍在场；soft 内／超 soft 但 hard 内／超 hard 配对；不提高轮数或输出／物理窗口、不截断 |
| 补问／升级 | solver 与 checker 通用补问都结束、无发布；至少真实 SimpleWorkflow 升级完整闭环；低风险简单路径行为回归、不误写 semantic |
| 终态／取消／关闭 | 解析期间／引用等待／恢复等待／发布前关闭、超额与到期优先；内部到期／裸 TimeoutError／外部取消区分；吞取消任务有界、仍归属、正常路径释放后回收、重复关闭 |
| 安全／导入 | repr/str、warnings、stdout/stderr、异常展示金丝雀；固定码正对照；新生产模块精确导入集合与禁写／禁裸 SDK／禁任意执行守卫，不规避旧断言 |

不得只断言 DTO 含字段；来源／反馈验证以真实 `RoleContextResult.sdk_messages()` 和假 SDK 请求为准。用事件／通道确定时序，sleep 只能作为超时失败兜底，不证明竞争。保留 Task 10 的有界收口／资源边界／一次性入口用例，不删除旧测试换绿。

## 十、两项强制反证

第一闸门先冻结唯一生产锚点、可达路径、目标与对照；只在十文件内临时补丁、仓库外备份、按字节还原。不是为每条普通用例机械做突变。

1. **未通过不得释放**：只摘掉控制器“revision_required 不得走答案放行”的守卫／分支，使真实 checker 返回具体缺陷时会错误释放。目标夹具让核查持续退回，基线最终应失败且无答案；先证明真实候选、至少一次核查请求与具体结果／计量已发生，再断言没有答案，并核对原 Agent 确实收到修正。另有退回后通过的对照，最终只释放新候选、不释放旧候选。红必须落在释放／继续解题行为断言，不能仅因编译、schema 或假模型脚本耗尽；approved 正向对照保持绿。锚点实现若不支持单点补丁，先在第一闸门调整反证方案，不硬凑恒真测试。
2. **最多两次退回**：仅去掉唯一第三次退回上限短路；模型／工具脚本至少提供第四候选及第四核查，令错误额外调用可达。测试先暂存结果／异常，先断言真实核查请求数恰三、真实 solver 请求与修正次数不增，再查最终失败码。红必须显示多一次修正／核查，而非脚本意外耗尽；第三次通过的合法对照仍绿。预算夹具必须足够，不让另一个硬上限掩盖缺陷。

记录补丁锚点恰命中一次、改前后 SHA 确实变化、首个失败、对照结果、还原 SHA 相等与复绿。受影响生产文件变化后重做对应反证；未变文件保留既有证据，不混用旧备份还原新字节。

## 十一、实施顺序与验证

第一闸门获批后：

1. 测试先行：收集缺模块红灯与真实行为红灯分开；先钉原 Agent 的公开绑定／来源／受控恢复和 checker 矩阵最小变化。
2. 实现单一 schema／固定 Prompt、独立来源、数学声明核验和真实 checker 工具反馈，先跑一条核查通过闭环。
3. 实现原实例续解与控制器：0／1／2 修正、最后失败、陈旧结论、原余额与实际消息反馈。
4. 接真实简单升级、必要资料重建、终态／取消／有界 ownership／关闭、安全展示与两项反证。
5. 行为和格式完成后冻结最终十文件，串行收集、聚焦、既有回归、Python 全量；之后变化按真实影响重验并完成最终全量，不沿用旧字节绿灯。

cwd 固定 `D:\computer\project\.claude\worktrees\ai-image-task1\starway-agent`；解释器复用 `D:\computer\project\starway-agent\.venv\Scripts\python.exe`，记录实际 sys.executable。复用任务 0 已批准的进程测试环境：假密钥、导入期 SQLite 内存、Redis db15、Runtime 只读 starway_test DSN，绝不加载开发写连接；不新建 venv／装包。设置 `PYTHONDONTWRITEBYTECODE=1`、禁 pytest 缓存。

以下为该 cwd 下完整目标命令；逐条独立记录退出码，非预期失败即停，收集必须非零命中：

```powershell
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider --collect-only -q tests/test_dual_path_checker.py tests/test_dual_path_checker_prompt.py tests/test_dual_path_revision_controller.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_checker.py tests/test_dual_path_checker_prompt.py tests/test_dual_path_revision_controller.py tests/test_dual_path_agent_loop.py tests/test_dual_path_context_builder.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider -q -rs tests/test_dual_path_types.py tests/test_dual_path_usage.py tests/test_dual_path_budget.py tests/test_dual_path_tool_types.py tests/test_dual_path_tool_adapters.py tests/test_dual_path_tool_executor.py tests/test_dual_path_image_observation.py tests/test_dual_path_skills.py tests/test_dual_path_context_state.py tests/test_dual_path_model_config.py tests/test_dual_path_model_transport.py tests/test_dual_path_model_client.py tests/test_dual_path_classifier.py tests/test_dual_path_classifier_prompt.py tests/test_dual_path_simple_workflow.py tests/test_dual_path_simple_workflow_prompt.py tests/test_dual_path_agent_loop_prompt.py
& 'D:\computer\project\starway-agent\.venv\Scripts\python.exe' -m pytest -p no:cacheprovider -q -rs
git diff --check
git diff --cached --check
```

若执行器不能用 PowerShell，可用相同解释器／cwd／环境的等价 bash 串行命令，不绕过执行策略。四条既有 Redis 条件 Skip 逐项登记，本卡不机械播种，不授权 Go／Redis 写入；新测试零 Skip。本卡纯 Python，不跑 Go／race／迁移／MinIO，不虚报两端验证。

证据建议 `D:\claude\config\jobs\6bb63194\tmp\t11\`，专用变量 `TASK11_PYTHON`／`TASK11_EVIDENCE_DIR`；source 既有环境脚本后确认变量未被覆盖。每轮独立新日志名 `t11_<阶段>_<轮次>.log`，记录命令、退出码、计数与关键断言；不得覆盖、移动或删除旧日志／app 日志／备份／记忆。

敏感扫描有正／负控制和十文件实扫，覆盖候选、补问、issue、算式、资料、状态、工具参数与证据正文；误报逐条定性，不放宽规则求绿。动态序列化／错误路径金丝雀检查四输出面，不能拿静态扫描替代。保留既有文件原格式；新增文件纯 LF＋末尾 LF，既有换行修正如有必要单独披露并重新验证最终字节。

## 十二、第二审查闸门与提交

八项报告：

1. 任务 10 实际两提交、十文件修改原因／导包用途／规模／获批偏差，真实接口和唯一 schema／版本。
2. 核查独立输入、数学门槛、三行动／三结果、实际强度、证据／Skill／图片权限；真实消息而非字段存在证明。
3. 原 Agent 修正、0／1／2 次、最后失败、候选代次、简化升级、同资源／原余额、终态与 ownership 关闭证据。
4. 完整命令／cwd／解释器／退出码／计数／Skip／warning，先红后绿、夹具错误／产品缺陷／回归与未证明项。
5. 两项反证的锚点、行为首失败、对照、补丁变化、字节还原和复绿；不用异常型意外失败冒充计划行为。
6. 敏感扫描与动态输出面、固定错误正对照；日志增长／保留事实、无付费／未写记忆／未扩环境。
7. 十文件显式暂存清单、stat、两类空白检查、逐文件索引＝工作树＝冻结字节；无未暂存源码，日志不暂存，gitlink 不更新。
8. 进度仍 10/18，任务 11 实现完成待验收、提交号留空；未装配线上、未扩公开协议、真实模型质量待验收。

仅 `git add -- <十个明确文件>`，不用 `git add .`／`-A`／通配符。停在第二闸门，批准前不提交、不更新 gitlink、不进入任务 12。

批准后两步提交：

1. 子模块只提交获批十文件。信息：`feat: 新增独立核查与有限修正控制（双路径任务11）`。
2. 核对子模块新完整 HEAD，根工作树只显式暂存并提交 `starway-agent` gitlink。信息：`chore: 更新双路径任务11子模块指针`。
3. 回报两完整 40 位哈希、实际文件清单、指针相等、两仓库跟踪状态及未跟踪日志；不推送、不合并、不清理工作树。

两步提交并核对成功后工程进度 **11/18 = 61.11%**。完成的是 Python 内部双路径解题／核查／有限修正能力，不是新主线上线，也不证明真实解题准确率。下一张任务 12 才进入 Go 运行扩展与轻量步骤数据基础。

## 十三、后续边界

真实验收题仍在工程完成后与用户一起找、逐批确认费用再执行。不得以本卡为付费试题或默认切换新主线的授权。

当前阶段之后还需主线前端与工程部署收口；用户已选择**先本地部署**，云服务器／公网／云端发布留到后续实习准备，不是本卡或本阶段的完成条件。
