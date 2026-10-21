# Starway 并发学习复习笔记：第七节·多工作者领取任务与租约

> 学习状态：第七节讲解与代码核对；保留课后推演题供复述。G8 专项执行卡片 02 已把“租约隔离写回”落到实现，本节相应段落改写为**已修复行为**，并保留“外部调用仍可能重复”的边界。
>
> 前一节：[唯一约束、幂等与状态机](Starway_并发学习_第六节_唯一约束幂等与状态机.md)。

## 一句话定义

**任务领取**让多个工作者尽量拿到不同的待办项；**租约**在领取后暂时指定处理者，并允许超时接管；**持有者令牌**防止被接管的旧工作者把新工作者的任务错误地标记为完成。三者不等于“外部调用只执行一次”。

这里的工作者可以是同一个 Go 进程里的不同协程，也可以是不同 Go 进程。它们的内存锁不一定共享，但访问同一张 PostgreSQL 任务表。

## 为什么任务队列适合 `SKIP LOCKED`

普通 `FOR UPDATE` 遇到已被其他事务锁住的行会等待；`FOR UPDATE SKIP LOCKED`（锁行但跳过当前锁不到的行）则可以继续挑下一条。PostgreSQL 明确说明这种读取可能看到不一致的行集合，适合多个消费者领取队列任务，不适合要求完整一致视图的一般业务查询。[PostgreSQL `SELECT` 锁定子句](https://www.postgresql.org/docs/current/sql-select.html#SQL-FOR-UPDATE-SHARE)

假设有任务 J1、J2：

| 时间 | 工作者 A | 工作者 B |
| --- | --- | --- |
| 1 | 在领取语句里锁住 J1，尚未提交 | 同时扫描任务表 |
| 2 | — | 跳过被锁的 J1，锁住 J2 |
| 3 | 把 J1 改成处理中并提交 | 把 J2 改成处理中并提交 |

“跳过”是对**当前行锁**的处理，不是宣称 J1 不存在，更不是公平排队保证。若只有 J1 且它被锁住，B 这一轮可以领不到任务，稍后再扫。项目的 [`ClaimNext`](../internal/repository/learning_event_embedding_repository.go) 对“没有可领取任务”和“候选都暂时被锁”都返回空；调用方不把空结果当成永久结束。

## 项目中的任务从哪来

[迁移文件](../migrations/20260917000000_create_learning_event_embedding_jobs.sql) 建立 `learning_event_embedding_jobs` 表，每条学习事件最多有一条向量化任务（`UNIQUE (learning_event_id)`）。重要列：

| 列 | 作用 |
| --- | --- |
| `status` | `pending` 待领、`processing` 处理中、`completed` 完成、`skipped` 无需处理 |
| `available_at` | 任务最早可再次领取的时间；失败退避时往后推 |
| `attempt_count` | 领取次数，不是成功次数 |
| `lease_token` | 每次领取重新生成的持有者令牌 |
| `lease_expires_at` | 允许其他工作者接管的时间 |
| `last_error_code` | 安全、有限长度的失败代号，不保存任意异常全文 |

学习事件写入与任务入队在同一个数据库事务中；事务提交后，后台工作者才在事务外调用向量服务。这样避免持有行锁等待模型接口；学习事件已提交但进程退出，也仍有待办任务可恢复。[入队实现](../internal/repository/learning_event_embedding_repository.go)；[后台处理实现](../internal/service/learning_event_embedding_service.go)。

## 逐行理解领取 SQL

[`ClaimNext`](../internal/repository/learning_event_embedding_repository.go) 的核心结构是：

```sql
WITH available_job AS (
    SELECT id
    FROM learning_event_embedding_jobs
    WHERE (status = 'pending' AND available_at <= NOW())
       OR (status = 'processing' AND lease_expires_at <= NOW())
    ORDER BY available_at, id
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
UPDATE learning_event_embedding_jobs AS job
SET status = 'processing',
    attempt_count = job.attempt_count + 1,
    lease_token = gen_random_uuid(),
    lease_expires_at = NOW() + ($1 * INTERVAL '1 second')
FROM available_job
WHERE job.id = available_job.id
RETURNING ...;
```

`WITH`（公用表表达式）先找一条可领任务并锁住它；同一条 SQL 的 `UPDATE` 再把它标为处理中、增加尝试次数、换发令牌和到期时间。`ORDER BY available_at, id` 给候选任务一个稳定排序，但被锁的行仍可被跳过，所以不是严格先进先出。无匹配行时，`RETURNING` 无结果，Go 仓储返回 `nil, nil`。

**数据库行锁只保持到领取语句所处事务结束**。当前实现通过连接池执行一条语句；它不会在后续几分钟的模型调用期间一直持有数据库行锁。后续的“暂归 A 处理”靠已经写入的 `status`、`lease_token`、`lease_expires_at` 表示。这是短暂物理行锁与较长逻辑租约的区别。PostgreSQL 行锁在事务结束时释放。[PostgreSQL 行级锁](https://www.postgresql.org/docs/current/explicit-locking.html#LOCKING-ROWS)

项目服务层每次申请 **5 分钟租约**，默认向量调用超时约 **20 秒**；后台每轮最多领取 `batchSize` 个任务。这里没有看到续租逻辑，因此耗时可能超过五分钟的处理仍有被接管风险。[服务层](../internal/service/learning_event_embedding_service.go)。

## 接管与旧工作者收尾

真正退出的进程不会“复活”；下表中的 A 是**长时间卡住或网络延迟，随后恢复**的工作者：

| 时间 | 数据库状态 | A | B |
| --- | --- | --- | --- |
| T0 | J1 为 `pending` | 领取 J1，拿到令牌 `α`，状态改为 `processing` | — |
| T1 | J1 的 `lease_expires_at` 已过 | 仍在等待外部调用 | — |
| T2 | B 接管后换发令牌 `β`，次数加一 | 仍持旧令牌 `α` | 领取同一个 J1 |
| T3 | 当前令牌是 `β` | 恢复后试图用旧令牌 `α` 写回向量并完成任务 | 继续处理 J1 |

[`Finish`、`Retry` 与 `CompleteWithEmbedding`](../internal/repository/learning_event_embedding_repository.go) 的更新条件都包含 `id`、`lease_token` 和 `status = 'processing'`。接管后数据库令牌已是 `β`，A 的旧令牌更新 0 行，仓储返回 `ErrLearningEventEmbeddingJobLeaseLost`；A 不能把 B 正在处理的任务标记完成或重新排队。带向量的完成多一步：它在同一个事务里先 `SELECT ... FOR UPDATE` 锁住任务行再核对令牌，所以旧持有者连事件都写不进去。仓储[接管测试](../internal/repository/learning_event_embedding_repository_test.go)验证了令牌更换、旧持有者收尾失败；[完成与重试测试](../internal/repository/learning_event_embedding_repository_test.go)验证了退避和终态。

要精确理解保护范围：当前 `Finish`/`Retry` 和 `CompleteWithEmbedding` 都**没有**把 `lease_expires_at > NOW()` 写进条件。若租约已到期但还没有人接管，旧令牌仍与数据库一致，它可能完成任务；一旦新工作者接管，旧令牌才会失效。令牌在此是“接管后防旧持有者写回与收尾”的保护，不是单凭时间就强制停止 Go 协程。

## 为什么这不是“恰好执行一次”

领取成功后，工作者在事务外依次读事件、调用向量服务，然后把“写回 `learning_events.embedding`”与“把任务标记完成”交给同一个数据库事务。[`processJob`](../internal/service/learning_event_embedding_service.go) 只在向量生成并校验通过后调用一次 [`CompleteWithEmbedding`](../internal/repository/learning_event_embedding_repository.go)：它先 `SELECT ... FOR UPDATE` 锁住任务行并核对 `lease_token`，再在同一事务里更新事件与任务，两者一起提交或一起回滚。外部向量调用仍留在事务之外，不会拿着行锁等模型接口。若在原子完成提交前进程退出（例如外部调用刚返回），事务没有提交，向量不会被写入，租约到期后任务会被重新领取并**再次调用向量服务**。因此任务处理遵循**可能重复执行、最终重试**的思路；唯一任务行并不意味着外部调用只发生一次。

这里曾经有一个实现缺口，现已修复：早期版本的完成路径分两步——[`LearningEventRepository.UpdateEmbedding`](../internal/repository/learning_event_repository.go) 按用户和事件编号直接写向量，**不核对任务租约令牌**，写完再调用 `Finish`。租约到期后仍写回的旧工作者 A 可以在 B 接管并写入之后用旧结果覆盖它，而 A 随后失败的 `Finish` 撤不回已经发生的写入。现在工作者的完成路径只走 `CompleteWithEmbedding`：写哪个事件以**锁定到的任务行**为准（调用方快照只用于核对，对不上按租约丢失处理），事件写入与任务收尾在同一个事务里，任何一步失败都整体回滚，不会留下“任务已完成但事件没有新向量”的中间态，更不会留下能被接管者覆盖的窗口。`UpdateEmbedding` 本身保留给其他调用方，只是不再被工作者使用。

仍然成立的边界：租约令牌保护的是**数据库写入与收尾**，不是外部调用。接管后旧持有者既写不进事件也完不成任务，但它在失去租约前已经发起的外部向量调用不会因此消失，重试时也会再次发起——本项目接受“可能重复调用、重复生成同一份向量”，不声称“外部调用恰好一次”。

## 为什么选课不能照搬 `SKIP LOCKED`

队列任务 J1 暂时被 A 锁住时，B **可以做 J2**；跳过 J1 不影响“每项任务最终有人做”的目标。选课只有最后一个名额时，B 不能因为课程行被 A 锁住就当成“没有这个课程”或改抢另一门课；它必须等待 A 提交或回滚，再依据**最新容量和人数**决定能否入选。因此[选课仓储](../internal/repository/enrollment_repository.go)对课程行使用普通 `FOR UPDATE` 串行检查，而不是跳过它。差别是业务语义，不是哪个 SQL 关键字更高级。

## 六个复习检查点

1. **共享边界**：两个不同 Go 进程不共享内存，但为什么都能领取同一数据库任务表？
2. **最坏交错**：A 锁着 J1 尚未提交时，B 为什么可以先拿 J2？B 看到空结果能推断队列永远空吗？
3. **保护范围**：领取时的行锁和五分钟租约分别在什么时候结束？
4. **失效恢复**：A 卡住到租约过期，B 接管后，A 用旧令牌调用 `Finish` 会怎样？若尚无人接管，结果是否相同？
5. **重复效果**：向量服务返回后、原子完成的事务提交前崩溃，为什么重试会再次调用向量服务？此时数据库里有没有“写了一半”的状态？
6. **反例**：为什么不能用 `SKIP LOCKED` 处理最后一个课程名额？

### 本节推演题

任务 J1、J2 均可领取。A、B 两个 Go 实例几乎同时执行 `ClaimNext`；A 领取 J1 后向量服务卡住。租约到期时 B 接管 J1；A 随后恢复，带着旧令牌 `α` 调用 `CompleteWithEmbedding`（写回向量并把任务标记完成）。

请按顺序回答：① 最初 A、B 各可能领到什么，为什么？② 接管后 J1 的 `attempt_count` 和令牌发生什么变化？③ A 的 `CompleteWithEmbedding` 能否成功？它会不会改动 `learning_events` 里的任何一行？④ 这套机制保证了什么、没有保证什么？

下一节是 G8 计划中的跨实例 Redis 协调与降级；本节讨论的是**已经存在**的 PostgreSQL 任务领取实现，不要把两者混为一谈。
