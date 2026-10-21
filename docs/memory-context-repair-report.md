# 主线记忆上下文透传修补报告

首版日期：2026-10-18；验收更新：2026-10-19。状态：R1–R5 补修已通过独立离线复核，用户已批准本地提交；尚未部署，真实模型回忆质量未验证。

> 下文首版文件清单、410／3011／11 Skip、旧哈希和“未覆盖”说明均保留为历史过程，不作为最终字节结论。当前结论、补修内容和最新哈希以文末“2026-10-19 验收补记”为准。

## 改动摘要

修补 M1–M8：请求上下文先经授权 loader 取得，再冻结为请求私有快照；规划发生在普通上下文加载之后，依计划执行的记忆候选仍在规划后加载。历史保留真实消息 ID、版本、序号和状态；来源缺失时不补造。Pin、画像、摘要、检索候选、历史仍分开交给既有 `build_memory_context` 与 `TokenBudgetPolicy` 选择和预算。

每个实际模型阶段用自己的系统提示及完整当前任务载荷调用 `build_stage_messages`。SDK 收到的就是预算检查后的新消息列表，消息字段只有 `role`/`content`；来源元数据只留在内部快照。规划、数学提取、物理建模、结构化生成、核查、修正均经明确的 `conversation_state` 参数接线。成功结构化答案不再提前构造一个并不会使用的自由文本降级请求；只有实际进入降级时才装配并预算其消息。

没有新增数据库／Redis 查询、HTTP/Go 契约、配置阈值、模型调用阶段或输出预留；没有修改 Go、前端、迁移、真实环境配置或双路径角色契约。读图提示与诊断服务的既有用户改动保持原样；本卡不处理教材 RAG、长期身份画像或真实模型质量。

## 本卡文件

生产代码（23 个路径）：

- 新增：`agent/conversation_context.py`。
- 修改：`agent/schemas.py`、`agent/runtime_adapter.py`、`agent/nodes/build_prompt_context.py`、`agent/workflow.py`。
- 修改：`agent/planners/base.py`、`agent/planners/openai_planner.py`、`agent/nodes/plan_question.py`。
- 修改：`agent/extractors/base.py`、`agent/extractors/openai_math_extractor.py`、`agent/nodes/extract_calculation.py`。
- 修改：`agent/modelers/base.py`、`agent/modelers/openai_physics_modeler.py`、`agent/nodes/model_physics_problem.py`。
- 修改：`agent/solvers/base.py`、`agent/solvers/openai_solution_generator.py`、`agent/nodes/generate_solution_draft.py`。
- 修改：`agent/verifiers/solution_agent_base.py`、`agent/verifiers/openai_solution_verifier.py`、`agent/nodes/verify_solution_with_agent.py`。
- 修改：`agent/revisers/base.py`、`agent/revisers/openai_solution_reviser.py`、`agent/nodes/revise_solution_draft.py`。

测试（11 个路径）：新增 `tests/test_main_context_propagation.py`；修改 `tests/test_agent_workflow.py`、`tests/test_exception_log_leak_guard.py`、`tests/test_extract_calculation.py`、`tests/test_generate_solution_draft.py`、`tests/test_model_physics_problem.py`、`tests/test_openai_solution_generator.py`、`tests/test_plan_question.py`、`tests/test_revise_solution_draft.py`、`tests/test_verify_solution_with_agent.py`、`tests/test_workflow_structured_answer.py`。修改既有替身以显式接受新参数，没有用签名探测或 `TypeError` 回退隐藏上下文。

文档：更新本卡状态及 `docs/ai-reliability-follow-up.md`；新增本报告。未改用户已有的读图文件 `agent/prompts/vision.py`、`services/vision_analysis_service.py`、相关读图测试和 `services/vision_diagnostics.py`。

## 测试对应与边界

| 卡片项 | 证据与结果 | 未覆盖/限制 |
| --- | --- | --- |
| T1 历史事实到“我是谁”生成 | `test_main_context_propagation.py::test_solution_generator_sdk_messages_include_history_and_stage_payload` 捕获实际 SDK 消息，验证前文标记与当前问题；T1 有效性对照模拟漏历史并由同一断言拒绝。工作流结构化发布仍由既有流程测试覆盖。 | 使用捕获 SDK，不证明真实模型回忆质量。 |
| T2 原题继续第二问 | planner SDK 捕获测试验证原题、前序回答及当前追问均进入实际请求；任务提取调用签名及节点回归同步验证。 | 没有真实模型语义质量测试。 |
| T3 物理条件补充 | 物理建模节点与 SDK 实现接入同一快照构建器，`test_model_physics_problem.py` 与 `test_openai_physics_modeler.py` 纳入组合回归。 | 本轮未新增独立物理 SDK 捕获断言。 |
| T4 核查与修正 | verifier/reviser 的协议、节点和 OpenAI 实现均传入完整 `AgentState`；相关四组节点/客户端回归纳入组合测试。 | 未调用真实模型；本轮新增 SDK 捕获主要落在 planner 与结构化生成器。 |
| T5 自由文本降级 | `agent/workflow.py` 只在 `structured_answer_markdown is None` 时构建统一消息；`test_agent_workflow.py` 覆盖降级流程，`test_workflow_structured_answer.py` 锁定成功结构化答案不预算未使用的降级请求。预算超限用例断言 SDK 调用前拒绝。 | 未进行真实供应商调用。 |
| T6 Pin 去重 | `test_memory_context_builder.py` 覆盖 ID＋版本去重和版本差异；新增 T6 对照验证最终 SDK 消息保留 Pin 恰一次，并模拟“历史命中但发送丢失”时断言失败。 | 来源缺失身份保持未知，不伪造。 |
| T7 元数据/视觉投影 | Runtime 适配与 prompt-context 测试核对来源字段；SDK 捕获断言供应商消息仅有 `role`/`content`。 | 真实数据库视觉历史集成未运行。 |
| T8 单轮空上下文 | planner/生成器和工作流现有单轮回归纳入组合测试；未增加模型阶段或调用次数。 | 无。 |
| T9 失败/取消/账号会话过滤 | Runtime context repository、memory policy、review、side 等测试纳入组合；外部 PG 集成未启用。 | 本次未用真实 PostgreSQL 复验租户隔离。 |
| T10 预算边界 | 新测试以完整阶段载荷触发 `ContextBudgetExceeded`；组合回归通过。统一 builder 返回的消息直接交 SDK，不在检查后追加内容。 | 未调整任何阈值。 |
| T11 快照/A-B 隔离 | 新测试在快照建立后修改源历史，实际 SDK 请求仍见冻结内容；每个请求独立持有 `AgentState` 快照。 | 本轮没有新增并发 A/B SDK 交错压力用例，结论限于请求快照隔离与现有异步回归。 |
| T12 双路径、旁路、复习兼容 | dual-path context builder/state、side、review、runtime executor 与安全日志回归纳入组合测试；未更改双路径角色权限或必要来源拒绝。 | 真实外部服务集成未运行。 |

## 验证

所有最终命令均在 Python 子模块 `D:/computer/project/starway-agent` 执行，使用仓库既有 `.venv`。测试进程的 DB 使用内存 SQLite，Runtime 集成变量清空，Redis 指向不可达的本地测试端口；导入旧 AI service 所需的 `API_KEY` 是无效占位值，HTTP/HTTPS 外联指向本地拒绝代理，仅 `127.0.0.1`/`localhost` 回环测试豁免代理。没有手动读取或复制 `.env`；旧兼容模块在测试导入时可能调用默认 `load_dotenv()`，但上述 DB/Redis/API 值均在启动 pytest 前由进程环境覆盖，集成开关保持关闭。未访问真实数据库/Redis，未调用模型或付费 API。

- 最终组合命令（在测试文件参数前设置上述隔离环境变量）：

  ```powershell
  & '.venv/Scripts/python.exe' -m pytest -q `
    tests/test_workflow_structured_answer.py tests/test_runtime_adapter.py tests/test_build_prompt_context.py `
    tests/test_memory_context_builder.py tests/test_token_budget.py tests/test_plan_question.py `
    tests/test_openai_question_planner.py tests/test_extract_calculation.py tests/test_openai_math_extractor.py `
    tests/test_model_physics_problem.py tests/test_openai_physics_modeler.py tests/test_generate_solution_draft.py `
    tests/test_openai_solution_generator.py tests/test_verify_solution_with_agent.py tests/test_openai_solution_verifier.py `
    tests/test_revise_solution_draft.py tests/test_openai_solution_reviser.py tests/test_agent_workflow.py `
    tests/test_runtime_executor.py tests/test_main_context_propagation.py tests/test_runtime_context_repository.py `
    tests/test_memory_retrieval_policy.py tests/test_dual_path_context_builder.py tests/test_dual_path_context_state.py `
    tests/test_side_workflow.py tests/test_review_generate_workflow.py tests/test_review_evaluate_workflow.py `
    tests/test_exception_log_leak_guard.py
  ```

  退出码 0，**410 passed**。
- 最终全量：`python -m pytest -q -rs --tb=short`；退出码 0，**3011 passed、11 skipped**，耗时 212.82 秒。
- 11 个 Skip 均为刻意关闭的外部集成：PostgreSQL 6（Runtime DB 1、复习上下文 1、pgvector 1、视觉只读库 3）；Redis 5（真实 Redis 4、跨语言 Redis 1）。无必需透传测试 Skip。
- 语法：对本卡 Python 源码与测试执行 `python -m compileall -q <files>`，退出码 0。
- 空白：对本卡跟踪文件执行 `git diff --check -- <files>`，退出码 0。Git 仅提示一个既有 CRLF 转换提示，无空白错误。

验证过程中出现并已处理的非生产缺陷：第一次全量因旧模块导入时 `API_KEY` 为空而收集失败；随后本地拒绝代理未豁免回环，造成回环 E2E 测试失败，修正 `NO_PROXY` 后恢复。另有一个旧工作流测试仍 monkeypatch 已移除的 `build_chat_messages` 名称，已改为统一构建入口并更新期望顺序。最终组合与全量均在这些调整后的字节上通过。曾发现成功结构化路径预构建未使用的降级消息，已修复为仅实际降级时构建，并再次跑完最终验证。

## 状态与未验证项

- 子模块 HEAD：`2fca8798f49f3b70c37e594a58cf66611e71a1fc`；根仓库 HEAD：`1ae896739021f735b9064a6f61fc32db40a3a978`。两者保留用户原有工作区改动。
- 本卡代码未暂存、未提交、未更新 gitlink；没有部署或重启服务。
- 全真实模型回忆/推理质量、真实 PostgreSQL/Redis 记忆集成、并发 A/B 端到端交错未由本轮证明。不得据此宣称已修好真实模型“记住用户身份”、跨会话长期事实记忆或教材 RAG。
- 用户原有读图、前端、文档删除及其他修改保持未处理；本卡没有清理日志、缓存、历史资料或其他未跟踪文件。

关键文件 SHA-256（最终验证字节）：

- `agent/conversation_context.py`: `3278f9e1ba4bbaa216bd54f0833d5ab4f40233f211743459e203e2e45fc70c5e`
- `agent/schemas.py`: `351da3b437ab5196a66cacd12b7f58dc1c20d2d30a4118cd5c6a6e0c1c1bf1f6`
- `agent/workflow.py`: `847f82837e9cbc6565abd878cb11b09d6b1cf96f91e77ef77078fbc7fb4df8cc`
- `agent/runtime_adapter.py`: `0133d55cc2215719b98446ba319ccdb5c5e9abb97d3a7cf9d40fe31d9218a035`
- `tests/test_main_context_propagation.py`: `aa61718f3fc91a0ab99c733edca913d50c9ab93f290f0d1f52bdd05b84f4dd96`
- `tests/test_workflow_structured_answer.py`: `c6396d19038df8a9e60218a1978ba1d6e1e9cdef3f2107db662a8a9bfd3e5dae`

首版交付时未暂存、未提交，等待验收。后续状态见以下验收补记。

## 2026-10-19 验收补记

### R1–R5 已修复并独立复核的内容

- R1：新增 `additional_contexts` 正文入口，教材、物理建模、计算结果和冻结的旧长期记忆实际进入 SDK 消息；估算和预算检查针对同一份最终消息，不再只进入组件计量。
- R2：规划、数学提取、物理建模外层节点保留 `ContextBudgetExceeded` 的传播优先级，不把预算拒绝改成普通辅助故障降级；普通模型故障的既有降级对照仍通过。
- R3：基础请求上下文仅冻结一次；检索后通过 `merge_retrieval_candidates` 合并已授权候选，不重新读取可变历史／Pin／画像。主线上下文构建也读取同源快照；新增事件屏障及 A/B 交错对照。
- R4：历史版本未知且正文不同不再导致明确版本 Pin 丢失；同 ID 的确切正文相同允许安全去重。测试使用 Runtime 适配入口产生未知版本，而非只构造理想版本。
- R5：实际 SDK 捕获覆盖规划、数学提取、物理建模、生成、核查、修正六类客户端；生成器有效性对照在真实装配接缝替换后执行生产调用，不再只对手写消息做断言自测。Pin 安全负例不夸大为另一次独立源码突变驱动。

最终生产文件为首版列出的 23 项加 `services/memory_context_builder.py`，共 24 项；本卡测试仍为所列 11 项。`tests/test_main_context_propagation.py` 当前实际包含 12 条测试。

### 最终验证分账

| 证据来源 | 实际结果 | 说明 |
| --- | --- | --- |
| 审查方独立原件探针 | 11 passed，EXIT=0 | 上轮同一套为 9 failed／2 passed，本轮全部通过 |
| 审查方复跑新增正式测试文件 | 12 passed，EXIT=0 | 含六类 SDK 捕获、完整材料、未知版本 Pin 和 A/B 交错 |
| 审查方独立 28 文件组合 | 419 passed，EXIT=0 | 包含以上 12 条，不重复累计；命令的文件范围同本报告首版组合清单 |
| 执行者报告的受影响组合 | 168 passed | 用户在交付消息中转述，非审查方实测数字 |
| 执行者报告的 Python 全量 | 3021 passed、10 skipped、0 failed | 用户转述为隔离环境 PG／Redis 集成 Skip；审查方未重跑全量，当前报告未附最新 10 项逐项清单，因此不据此推断首版 11 项中哪项转为通过 |

审查运行禁用 dotenv 加载，使用合成数据、假 SDK、内存 SQLite及本地拒绝代理；未调用真实／付费模型、未连接真实业务数据库／Redis。没有调整阈值、模型设置、契约或双路径角色规则。最终提交前再次核对源码哈希和相关组合测试，具体退出码见本次提交操作记录。

最新关键文件 SHA-256：

- `agent/conversation_context.py`: `1b61f02c3b9bfd10dc1a06dc04614587e8d6805b17b5874265208897f4983356`
- `agent/schemas.py`: `351da3b437ab5196a66cacd12b7f58dc1c20d2d30a4118cd5c6a6e0c1c1bf1f6`
- `agent/workflow.py`: `ba04130fe57f36ba8e79189ea677f02a90323fc0fb53ae84ba41bbf1780ffb6a`
- `agent/runtime_adapter.py`: `0133d55cc2215719b98446ba319ccdb5c5e9abb97d3a7cf9d40fe31d9218a035`
- `services/memory_context_builder.py`: `7a9671d2c0a5fcc70783c766164f4b20931a36b2bb14268ec8c9596275516e9e`
- `tests/test_main_context_propagation.py`: `5ab5c3951e2cfbb3eedb8f49cab769b828c9c89c7a1c0d25b8c2d5674cd242d3`
- `tests/test_workflow_structured_answer.py`: `c6396d19038df8a9e60218a1978ba1d6e1e9cdef3f2107db662a8a9bfd3e5dae`

### 当前结论与授权

已修复所定位的“历史没有进入实际模型请求”及其同族代码缺陷；本轮离线验收通过。真实模型是否稳定利用上下文，仍需部署后在正常使用中验证。跨会话个人事实记忆、阈值调优和教材 RAG 不在本次修复范围。

用户于 2026-10-19 明确批准本地提交。本次只提交记忆修补及对应报告，根仓库登记子模块提交和修补卡；读图、前端、其他文档改动和用户删除项仍留在工作区，不随本次混入。没有获得本轮推送、部署或付费复放授权，故不执行这些操作。
