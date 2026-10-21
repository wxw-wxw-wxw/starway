# Starway 并发学习复习笔记：第五节·数据库事务、行锁与乐观并发控制

> 学习状态：已完成第五节“最后一个名额”推演。本文只解释现有实现，不修改业务代码或迁移。
>
> 前一节：[进程内共享状态与锁](Starway_并发学习_第四节_进程内共享状态与锁.md)。

## 一句话定义

**事务**把一组数据库操作组成“全部提交或全部撤销”的单元；**行锁**让争同一行的事务排队；**乐观并发控制**在写入时核对先前读到的版本或状态，发现已变化就拒绝本次写入。三者解决的问题不同，可以组合使用。

| 机制 | 首先保证什么 | 单独使用时不能保证什么 |
| --- | --- | --- |
| 事务 | 一组写入不留下半成品；未提交的写入不作为已提交结果暴露 | 默认不会把所有“先查再写”的请求自动串行化 |
| `FOR UPDATE`（锁定数据库行） | 同一行上的冲突锁请求等待事务结束 | 不自动保护所有绕开锁协议的写入路径 |
| 版本条件更新 | 只有版本、状态仍符合预期的写入才成功 | 不自动决定冲突后应重试、返回原结果还是放弃 |

事务中的“原子性”与 Go `atomic.Bool` 的“原子操作”名字相近，层次不同：前者关心**一组数据库写入要么整体生效、要么整体撤销**，后者关心**一个内存字段的单次读写不可拆分**。[PostgreSQL 事务文档](https://www.postgresql.org/docs/current/tutorial-transactions.html)

## 为什么仅有事务仍可能超额选课

假设课程容量为 1，原先没有学生，两个事务都按“统计人数 → 判断未满 → 插入选课”执行，却没有共同的协调点：

| 时刻 | 事务 A | 事务 B |
| --- | --- | --- |
| 1 | 查到人数 0 | — |
| 2 | — | 查到人数 0 |
| 3 | 插入学生 A 并提交 | — |
| 4 | — | 根据先前的 0 插入学生 B 并提交 |

两个事务各自都可能完整提交，最后存了两人。事务保证了各自的写入不是“做一半”，却没有阻止 B 使用过期的业务判断。这可以在**同一个 Go 进程里的两个并发请求**之间发生；无需启动 Go A、Go B 两个后端实例。

## 项目实例一：选课把课程行当作协调点

[`EnrollmentRepository.Enroll`](../internal/repository/enrollment_repository.go) 先开启事务，并安排失败路径回滚。以下代码为源文件的分段摘录：

```go
tx, err := r.db.Begin(
	ctx,
)

if err != nil {
	return nil, err
}

defer func() {
	_ = tx.Rollback(ctx)
}()
```

接着用同一个 `tx`（数据库事务对象）执行：

```go
const lockCourseQuery = `
	SELECT
		status,
		capacity
	FROM courses
	WHERE id = $1
	FOR UPDATE
`
```

这里锁定的是目标课程的**那一行**，不是整张 `courses` 表，也不是所有学生的选课记录。同一课程的第二个事务若也要取得冲突的课程行锁，就必须等待第一个事务提交或回滚；不同课程的请求不因为这同一行锁而互相等待。普通不加锁的读取也不等同于 `FOR UPDATE`。行锁在事务结束时释放。[PostgreSQL 行级锁文档](https://www.postgresql.org/docs/current/explicit-locking.html#LOCKING-ROWS)

代码拿到课程行锁后，才检查课程是否开放、学生是否已有选课，并在容量有限时统计有效选课：

```go
if capacity != nil {

	const countActiveQuery = `
		SELECT COUNT(*)
		FROM course_enrollments
		WHERE course_id = $1
			AND status = $2
	`

	var activeEnrollmentCount int

	err = tx.QueryRow(
		ctx,
		countActiveQuery,
		courseID,
		model.EnrollmentStatusActive,
	).Scan(
		&activeEnrollmentCount,
	)

	if err != nil {
		return nil, err
	}

	if activeEnrollmentCount >= *capacity {
		return nil, ErrCourseCapacityReached
	}
}
```

`capacity == nil` 表示不按这段逻辑限制人数；容量有限时，如果人数已达到容量就拒绝。未满则在同一事务中执行下面的插入，最后提交：

```go
const insertEnrollmentQuery = `
	INSERT INTO course_enrollments (
		course_id,
		student_id
	)
	VALUES ($1, $2)
	RETURNING
		id::text,
		course_id::text,
		student_id::text,
		status,
		created_at,
		updated_at
`
```

```go
if err := tx.Commit(
	ctx,
); err != nil {
	return nil, err
}
```

插入语句的 `RETURNING`（返回插入后的字段）供仓储扫描出选课记录；提交成功后，下一位等待同一课程行锁的事务才能继续。代码中的 `ctx` 是数据库调用的取消与超时上下文，不是锁本身。函数开头安排的回滚是失败路径的兜底；提交成功后再执行那个延迟回滚不会撤销已提交的事务，其错误被忽略。

为什么不只锁现有的 `course_enrollments` 行？当课程还没人选时，根本没有选课行可锁；即便有人选，也不能靠锁定“目前存在的几行”表示锁住“未来将插入的名额”。课程行是这门课所有正常选课路径都能找到的稳定协调点。

**边界**：这个设计要求所有影响容量判断的写入路径遵守同一事务协议。数据库行锁能跨 Go 进程协调，但若有人绕过这段业务代码直接插入选课记录，课程容量不会因此自动变成数据库 `CHECK` 约束。学生与课程的唯一约束可以防重复关系，不等于防超额。

## 重点推演：等待锁与重新读取，是两个阶段

前提：容量为 1、开始时人数为 0，没有第三个写入者；A 已取得课程行锁，B 正执行上面的 `SELECT ... FOR UPDATE`。代码没有显式指定隔离级别，以下按 PostgreSQL 通常默认的 `Read Committed`（读已提交）说明。[PostgreSQL 隔离级别文档](https://www.postgresql.org/docs/current/transaction-iso.html#XACT-READ-COMMITTED)

| 阶段 | 事务 A | 事务 B |
| --- | --- | --- |
| ① 争课程行锁 | 已持有课程行锁 | 停在 `SELECT ... FOR UPDATE`，**尚未执行统计人数的 SQL** |
| ② A 结束 | 若提交，A 的选课记录变成已提交数据；若回滚，该插入被撤销 | 取得课程行锁，继续运行函数 |
| ③ B 统计人数 | 已结束 | 才执行下一条 `SELECT COUNT(*)`；读已提交级别下，这条新语句按新快照读取已提交数据 |

所以你给出的结果正确：**A 回滚，B 查到 0，可继续报名；A 提交，B 查到 1，返回名额已满。**“等待锁”不等于“边等待边统计”。虽然 B 的事务可能早于 A 结束就启动了，`Read Committed` 下它之后执行的统计语句仍可看到 A 已提交的结果。

若换成更高的隔离级别，快照和冲突处理规则会不同，不能机械套用这条时间线；有时需要处理序列化失败。选择隔离级别也是实现的一部分，不是仅写了 `BEGIN` 就能忽略的问题。

现有 [`TestEnrollmentRepository_Enroll_ConcurrentLastSeat`](../internal/repository/enrollment_repository_test.go) 在同一 Go 进程启动两个协程同时争容量为 1 的课程，要求**一次成功、一次容量错误、数据库最终只有一条有效选课**。这测的是数据库业务不变量，不只是 Go 内存是否存在数据竞争。

## 项目实例二：AI 运行用版本条件更新

[`AgentRunRepository.Start`](../internal/repository/agent_run_repository.go) 把“等待中”运行切换为“运行中”。下面只摘录实际 SQL 的关键条件；返回列被省略，**这不是可以单独执行的完整 SQL**：

```sql
UPDATE agent_runs
SET
	status = $4,
	started_at = $3,
	version = version + 1,
	updated_at = GREATEST(
		NOW(),
		updated_at + INTERVAL '1 microsecond'
	)
WHERE id = $1
	AND version = $2
	AND status = $5
	AND $3 >= created_at
RETURNING
```

源文件实际把 `RETURNING` 后的列清单接在 `agentRunColumns` 常量上，所以上面只截取了 SQL 字符串中的部分。`$2` 是调用方传入的 `expectedVersion`（预期版本），`$5` 是预期的等待中状态。若 A、B 都拿着版本 3，A 更新成功后版本成为 4；B 再用“版本仍为 3 且仍在等待中”的条件更新，匹配不到行，仓储返回 `ErrAgentRunStateConflict`（运行状态冲突）。`UPDATE` 本身是一个数据库语句；这里的“乐观”指**应用没有提前持有行锁跨越漫长的前置处理**，不表示数据库内部完全不用锁。

冲突后不能盲目把同一更新反复执行：也许运行已经开始、已经失败，或被取消；应读取最新状态后按业务语义决定是返回现有结果、提示冲突还是允许新的操作。项目更复杂的运行终态保存还会组合事务、行锁和预期版本，说明悲观与乐观控制不是互斥阵营。

## 选型与常见误区

| 业务形态 | 更自然的起点 | 原因 |
| --- | --- | --- |
| 多人争同一有限容量，必须基于最新人数作判断 | 事务 + 稳定的课程行锁 | 让同一课程的检查与占位按顺序发生 |
| 读后需要处理一段时间，写入时能明确判断“版本已变” | 条件更新 + 版本号 | 避免在整个处理过程中长期占着行锁 |

1. **“事务就等于串行执行”**：不对；隔离级别和具体锁决定哪些交错可发生。
2. **“锁住课程行等于锁住整个数据库”**：不对；同一行上的冲突操作会等待，其他课程可继续处理。
3. **“有版本号就完全不用数据库锁”**：不对；条件 `UPDATE` 仍由数据库安全处理并发更新。
4. **“`go test -race` 全绿就证明不会超额”**：不对；它检测 Go 内存访问竞争，不理解数据库容量规则。

下节将继续看**唯一约束、请求编号、内容指纹与幂等**：它们解决“请求已经成功但客户端没收到响应，于是重发”时的另一类问题。
