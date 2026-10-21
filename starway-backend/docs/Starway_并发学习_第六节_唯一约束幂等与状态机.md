# Starway 并发学习复习笔记：第六节·唯一约束、幂等与状态机

> 学习状态：已完成第六节推演。本文区分现有实现、G8 计划和本轮静态审查发现的待修复点；没有修改业务代码。
>
> 前一节：[数据库事务、行锁与乐观并发控制](Starway_并发学习_第五节_数据库事务行锁与乐观并发控制.md)。

## 一句话定义

**唯一约束**规定某种数据库键最多对应几条记录；**幂等**规定同一业务请求重发时的可见效果与返回语义；**状态机**规定一条记录可从当前状态走向哪些后续状态。它们常一起使用，却不是同一个机制。

| 机制 | 它回答的问题 | 单独无法回答的问题 |
| --- | --- | --- |
| 唯一约束 | 能否出现两条相同键的数据库记录？ | 重复请求该返回原结果还是报错？ |
| 幂等逻辑 | 相同请求重发时怎样识别原操作并返回结果？ | 该运行是否允许从等待中进入运行中？ |
| 状态条件更新 | 当前状态和版本是否允许这一步转换？ | 两个不同请求编号能否同时各创建一条活跃运行？ |

`request_id`（请求编号）在这里代表**一次逻辑操作**。网络超时后重发原操作应沿用原编号；用户真正修改内容并发起新操作应使用新编号。幂等的目标不是“代码物理上恰好执行一次”，而是同一编号最终只对应一个可识别的业务结果。

## 先查再插入为什么不够

假设两个请求同时检查“编号 R1 不存在”：

| 时刻 | 请求 A | 请求 B |
| --- | --- | --- |
| 1 | 查询 R1，不存在 | — |
| 2 | — | 查询 R1，不存在 |
| 3 | 准备插入 R1 | 准备插入 R1 |

两次查询都可能是真的，却不能让两次插入都成功。数据库唯一约束是最后的裁判；“先查”仅能优化正常路径，不能取代约束。PostgreSQL 的 `ON CONFLICT`（冲突时执行替代动作）可让冲突方不插入新行，而不是直接让唯一冲突异常向上传递。[PostgreSQL 唯一约束文档](https://www.postgresql.org/docs/current/ddl-constraints.html)；[PostgreSQL `INSERT` 文档](https://www.postgresql.org/docs/current/sql-insert.html)

## 项目实例一：AI 请求编号的重放

[`20260907093404_create_ai_conversations.sql`](../migrations/20260907093404_create_ai_conversations.sql) 在 `agent_runs` 上定义 `UNIQUE (request_id)`：同一个请求编号不能产生两条运行记录。创建待运行记录时，[`reservePendingAgentRun`](../internal/repository/agent_run_repository.go) 执行：

```sql
INSERT INTO agent_runs (
    conversation_id,
    request_id,
    memory_search_mode
)
VALUES ($1, $2, $3)
ON CONFLICT (request_id)
    DO NOTHING
RETURNING id::text
```

只有真正插入的请求才从 `RETURNING`（返回插入的行）得到新编号。如果编号已被占用，仓储结束当前事务后按请求编号读取已有结果，再由 [`getIdempotentTurn`](../internal/repository/agent_run_repository.go) 核对用户、会话、问题内容、记忆检索模式等字段。这样唯一约束回答“只能有一个 R1”，业务校验再回答“这次 R1 重发是不是原问题”。

相同编号且内容等关键字段相同：返回已存在的用户消息、助手消息和运行，不重新创建一组。相同编号但内容不同：返回 `ErrAgentRunRequestConflict`（请求编号冲突）。现有 [`CreatePending` 幂等测试](../internal/repository/agent_run_repository_test.go)验证重发返回同一结果，且会话消息序号和版本不再推进；冲突测试验证同编号异内容被拒绝。

注意：唯一约束**本身**无法比较内容。如果只见到“R1 已存在”就直接返回旧运行，用户新提问会被错误地对应到旧回答；如果只报数据库重复键错误，原请求响应丢失后也无法自然取回结果。

## 项目实例二：不同编号也不能同时创建两个活跃运行

另一条前向迁移 [`20260910000000_enforce_agent_run_concurrency.sql`](../migrations/20260910000000_enforce_agent_run_concurrency.sql) 定义了部分唯一索引：

```sql
CREATE UNIQUE INDEX idx_agent_runs_conversation_mode_active_unique
    ON agent_runs (conversation_id, mode)
    WHERE status IN ('pending', 'running');
```

`WHERE` 使该索引只约束等待中或运行中的记录。因此，对**同一会话、同一模式**，不同请求编号 R1 和 R2 也不能同时各有一条活跃运行；完成或失败的历史记录仍可保留。仓储将对应唯一冲突转成 `ErrAgentRunActiveConflict`（已有活跃运行冲突）。这里守住的是**跨记录数量不变量**，不是某条记录的状态转移。[PostgreSQL 部分索引文档](https://www.postgresql.org/docs/current/indexes-partial.html)

两个数据库事务在索引插入竞争时可能短暂等待彼此结果，但这不等于业务接口会“一直卡住直到 R1 完成”。已有活跃记录确定后，R2 应被视为冲突。现有 [并发不同编号的仓储测试](../internal/repository/agent_run_repository_test.go)要求一个创建成功、另一个得到活跃冲突。

## 项目实例三：状态机限制一条运行如何前进

`agent_runs` 的数据库约束列出 `pending`（等待中）、`running`（运行中）、`completed`（已完成）、`failed`（失败）、`cancelled`（已取消）等合法值，并限制各状态的时间戳、错误字段组合。但数据库只看**更新后的这一行是否合法**，不会仅凭这些 `CHECK`（检查约束）自动知道一条记录过去经历了什么。

真正的转换限制还体现在仓储更新条件中。例如 [`AgentRunRepository.Start`](../internal/repository/agent_run_repository.go) 的关键条件是：

```sql
WHERE id = $1
    AND version = $2
    AND status = $5
```

这里 `$2` 是调用方期待的版本，`$5` 是等待中状态；满足条件才写入运行中并把版本加一。若旧版本或旧状态不再匹配，更新不到行，返回状态冲突。这是第五节的乐观并发控制与本节状态机结合的例子。**状态机管同一条记录的允许转换；部分唯一索引管多条记录之间的活跃数量。**

## 作业提交：有唯一父记录，但请求级幂等仍是 G8 计划

作业迁移中，`UNIQUE (assignment_id, student_id)` 使一名学生对一份作业只有一条**逻辑提交父记录**；`UNIQUE (submission_id, attempt_number)` 保证该父记录下每次提交的编号不重复。这不等于“学生只能提交一次”，也不等于“客户端原样重试就会取回原提交次数”。

当前 [`CreateSubmissionAttemptInput`](../internal/repository/submission_repository.go) 有预期版本、文本和附件，但没有请求编号。首次提交成功、HTTP 响应丢失后，客户端原样重发无法仅凭 `(assignment_id, student_id)` 确认“这是刚才那一次”，所以不能可靠地按请求编号返回原尝试。[G8 设计冻结文档](G8_多实例安全与Redis治理_设计冻结与面试知识.md)计划新增唯一请求编号及规范化内容指纹：同编号同内容返回原结果；同编号异内容报冲突；真正修改提交用新编号。这还是**计划**，不能写成当前已实现。

附件又带来数据库之外的对象存储副作用。即使最终只留下一个业务提交，网络请求或上传也可能重复执行；需要识别已提交的对象、补偿清理未引用对象。幂等说的是最终可见业务效果，不承诺所有底层步骤恰好执行一次。

## 本节推演订正

题设：A、B 同时用 R1 和相同问题创建；C 用 R1 和不同问题；D 用新编号 R2、相同会话和模式创建，且 R1 仍待运行。

| 请求 | 应有结果 | 真正起作用的机制 |
| --- | --- | --- |
| A/B | 只创建一套消息和运行；另一请求校验一致后返回同一套结果 | `request_id` 唯一约束 **加上** 幂等内容校验 |
| C | 拒绝把新问题对应到 R1，返回请求编号冲突 | 重复编号后的请求内容、归属校验；唯一约束只是触发识别 |
| D | 不能创建第二条同会话同模式的活跃运行 | `(conversation_id, mode)` 的**部分唯一索引**，不是状态机转移检查 |

你的回答正确指出了“只创建一次”和“新问题冲突”的结果；需要修正的是 D 的原因，以及“卡住”的含义。状态机回答“R1 这条运行能否从等待中变成运行中”，部分唯一索引才回答“R2 能否作为第二条活跃运行存在”。

### 本轮静态审查发现的待修复点

仓储会把 D 的冲突返回为 `ErrAgentRunActiveConflict`。但当前主线 [`ConversationHandler.Ask` 与 `writeConversationError`](../internal/handler/conversation.go) 直接透传该错误，而错误映射中没有处理这一项；默认分支是 HTTP 500。**按代码推断**，主线 D 的接口响应可能是 `internal_error`，不是应有的 409。旁路处理器已将同类活跃冲突映射为 409。本轮没有做端到端验证或修改业务代码，修复时应同时补主线处理器测试。不要把“数据库拒绝第二条运行”和“HTTP 已正确返回 409”混成一件事。

## 自测要点

1. **唯一键相同，是否直接返回旧业务结果？** 不行；还须核对用户与关键请求内容，否则新请求可能拿到旧结果。
2. **同一会话两个不同请求编号，为何仍可能冲突？** 因为活跃运行还受 `(conversation_id, mode)` 的部分唯一索引约束。
3. **数据库状态 `CHECK` 合法，是否代表状态转换过程也合法？** 不一定；需看更新语句中的旧状态、版本条件。
4. **一条逻辑作业提交记录，为何不等于请求级幂等？** 它不能识别“响应丢失后的原样重试”和“一次新的重新提交”。

下一节学习任务领取与租约：数据库如何让多个工作者领取不同任务，以及持有者崩溃后如何安全接管。
