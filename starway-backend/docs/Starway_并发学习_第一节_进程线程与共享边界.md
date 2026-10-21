# Starway 并发学习复习笔记：第一节·进程、线程与共享边界

> 学习状态：已完成第一节推演。下一节学习 Go 协程、通道与任务生命周期。
>
> 本文是概念复习笔记，不是新增实现说明；“双 Go 实例”是用于推演的部署场景，不代表当前本地服务已经采用双实例。

## 一分钟回顾

- **进程**：运行中的一份程序，有自己的地址空间和资源。Go 后端、Python Runtime、PostgreSQL、Redis 可以是相互独立的进程。两个 Go 后端进程默认不共享普通全局变量。
- **线程**：进程内由操作系统调度的执行单位。同一进程内的线程共享该进程的地址空间，各自保有执行上下文和调用栈。
- **并发**：多个任务在同一段时间内推进，可能只是交替执行。**并行**：多个任务在同一时刻分别占用处理器执行。
- **I/O（输入输出）等待**：例如等待数据库、模型或网络响应；它与持续占用 CPU（处理器）计算不是同一种负担。
- **共享范围决定保护位置**：进程内的锁只协调同一进程；要保护多个 Go 实例共同修改的业务数据，应让它们共同访问的数据库负责裁决。

以上“进程有独立地址空间、同一进程的线程共享地址空间”的定义可对照 [Microsoft 的进程与线程说明](https://learn.microsoft.com/en-us/windows/win32/procthread/about-processes-and-threads)。

## 把概念放进 Starway

两个浏览器页面或两个同时登录的账号，会形成多个请求，**不等于**启动两个 Go 后端进程。一个 Go 服务进程就能够同时处理多个请求。

若未来部署两个 Go 后端实例，可把它们理解为两个独立进程：各有一份内存，通常监听不同端口，由入口代理决定请求交给哪个实例；它们却能连接同一个 PostgreSQL 数据库。现有本地服务监听端口的代码见 [`cmd/server/main.go`](../cmd/server/main.go)，数据库连接池见 [`internal/database/postgres.go`](../internal/database/postgres.go)。

```text
浏览器的请求甲 ──> Go A 进程 ──┐
                              ├──> 同一个 PostgreSQL
浏览器的请求乙 ──> Go B 进程 ──┘

Go A 的普通内存及内存锁  ≠  Go B 的普通内存及内存锁
```

## 本节推演：最后一个选课名额

题目：课程只剩一个名额。请求甲落在 Go A，请求乙落在 Go B。两边各有一个 `remainingSeats = 1` 的内存变量，并各自给变量加了互斥锁。能保证只有一人选上吗？

你的回答是正确的：**不能**。A 读取自己内存里的 1，B 也读取自己内存里的 1；A 将自己的一份改成 0，不会使 B 的那份自动变成 0。两个进程各自持有的锁也互不相识。若业务仅凭这两份内存变量放行，两个请求就都可能被判定为“有名额”。

还需要补上一层：**把数据放在数据库里，不等于自动获得并发安全**。如果 A、B 只是分别查询数据库当前人数，都看见尚有一个名额，然后各自插入选课记录，“先查再写”仍会有竞态窗口。必须让检查容量与写入处于可靠的数据库并发控制之下。

Starway 当前的处理方式是：在事务中先对对应课程行执行 `FOR UPDATE`（锁定该行），然后检查有效选课人数与容量，再写入选课关系。另一个事务会在同一课程行上等待，直到前一个事务结束后才能继续检查。这把锁由 PostgreSQL 管理，跨 Go 进程生效。代码见 [`internal/repository/enrollment_repository.go`](../internal/repository/enrollment_repository.go)，对应并发测试见 [`internal/repository/enrollment_repository_test.go`](../internal/repository/enrollment_repository_test.go)。行锁的基本行为可参见 [PostgreSQL 官方文档](https://www.postgresql.org/docs/current/explicit-locking.html)。

### 对照真实代码看锁的生命周期

以下是 `EnrollmentRepository.Enroll` 中与锁直接相关的原代码片段；中间的重复选课检查、插入结果扫描和错误映射没有在笔记中重复，完整代码仍以仓储文件为准。

**1. 开始事务，并安排错误路径回滚。**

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

后面的锁定、人数检查和插入都使用同一个 `tx`（数据库事务）。如果中途返回错误，延迟执行的回滚会结束事务并释放它持有的行锁。成功提交后，这个延迟回滚仍会调用，但已提交的事务不能再回滚；因此不会撤销成功结果。

**2. 锁定指定课程行。**

```go
const lockCourseQuery = `
	SELECT
		status,
		capacity
	FROM courses
	WHERE id = $1
	FOR UPDATE
`

var courseStatus string
var capacity *int

err = tx.QueryRow(
	ctx,
	lockCourseQuery,
	courseID,
).Scan(
	&courseStatus,
	&capacity,
)
```

`$1` 是当前 `courseID`。`FOR UPDATE` 要求 PostgreSQL 锁住查到的那条课程记录；它不是 Go 内存里的锁，也不是锁住所有课程。另一个事务若也要以 `FOR UPDATE` 锁定这门课程，需等第一个事务结束。这里的 `QueryRow(...).Scan(...)` 成功返回时，查询已执行，后续检查仍处于持锁事务中。

**3. 持锁检查剩余容量。**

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

容量为空表示不设人数上限，所以跳过计数。有限额时，在持有课程行锁的同一个事务内统计有效选课人数；若已满，返回错误并由前面的延迟回滚释放锁。未满时，原方法继续在同一个 `tx` 中执行以下插入语句，直到下一步提交前都不释放课程行锁：

```sql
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
```

这段 SQL 由 `tx.QueryRow(...)` 执行，而不是通过事务外的 `r.db.QueryRow(...)` 执行；这一点保证了“查容量”和“写选课”处于同一事务。

**4. 提交事务，释放锁。**

```go
if err := tx.Commit(
	ctx,
); err != nil {

	return nil, err
}

return &enrollment, nil
```

提交完成后，数据库结束这次事务并释放课程行锁，等待中的另一个选课事务才可继续锁定同一课程并重新检查人数。因此，关键不是“查询时加一下锁”，而是**锁定课程 → 检查容量 → 插入选课 → 提交**始终属于同一个事务。这个结论针对遵守这套数据库写入路径的选课操作；其他写入路径若绕过相同规则，也需要单独审查。

## 容易混淆的四句话

1. **“多个网页”不等于“多个后端实例”**：网页数量说明客户端请求可能并发，不说明服务器启动了几份。
2. **“有两个进程”不等于“真的同时占用两个处理器核心”**：这是并发与并行的区别。
3. **“加了锁”不等于“所有实例都被锁住”**：先看锁属于谁、保护哪份状态。
4. **“数据在数据库”不等于“读后再写自然安全”**：要检查完整事务、行锁或其他数据库约束是否守住业务不变量。

## 复习自测

**问：同一 Go 进程的两个并发请求，和两个 Go 进程各处理一个请求，最大区别是什么？**  答：前者可以访问同一份进程内状态；后者的普通内存彼此隔离，但仍可共同访问数据库等外部服务。

**问：本节最后一个名额的正确性由哪里保证？**  答：不是由 Go A 或 Go B 各自的内存锁保证，而是由 PostgreSQL 事务中对课程行的锁定、容量检查和选课写入共同保证。

**问：Go 协程、Python 异步能直接解决超额选课吗？**  答：不能。它们帮助任务并发推进；业务正确性需要适当的共享状态和同步机制。

**下一节衔接**：在“一个 Go 进程能够同时处理多个请求”的基础上，学习 Go 协程如何运行、通道如何传递结果，以及请求取消和服务退出如何停止后台工作。
