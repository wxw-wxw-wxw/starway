# Starway 并发学习复习笔记：第二节·Go 协程、通道与取消

> 学习状态：已完成第二节推演与概念纠偏。下一节见 [Python 异步与事件循环](Starway_并发学习_第三节_Python异步与事件循环.md)。
>
> 本文解读现有代码，不修改后台任务的运行方式。

## 一分钟回顾

- `goroutine`（Go 协程）是与其他协程并发执行的函数。它运行在 Go 进程内，由 Go 运行时调度到操作系统线程上；启动一个协程不等于启动一个进程或固定创建一个操作系统线程。
- `channel`（通道）既可以传数据，也可以只传信号。本项目的 `contextSummaryWorkerDone` 是**工作者 → 主流程**的“已经结束”信号。
- `Context`（上下文）的 `Done()` 是**主流程 → 工作者**的取消信号。取消表示“请停止”，不会强行终止正在执行的任意函数。
- `s.notify` 是**业务代码 → 摘要工作者**的“尽快再扫描”通知；`ticker.C` 是定时扫描信号。这四种信号不能混为一谈。

Go 官方对协程和通道的介绍见 [Effective Go](https://go.dev/doc/effective_go#goroutines)；取消语义见 [`context` 标准库文档](https://pkg.go.dev/context)。

## 先把“协程”讲清楚

普通函数调用会等待函数返回，才继续执行下一行；给函数调用前加 `go`，调用方启动一个新的协程后便可以继续往下走。协程和调用方属于**同一个 Go 进程**，所以可以访问同一份进程内数据，但同时访问可变数据时仍须考虑同步。

Go 运行时将多个协程安排到操作系统线程上执行。一个协程等待网络或数据库时，其他协程仍可推进；有多个可用处理器核心时，也可能真正并行执行。因此，“启动协程”主要表示允许并发，不承诺某项计算会自动变快，也不自动保证业务数据正确。

### 原理：协程与操作系统线程究竟是什么关系

操作系统线程是操作系统调度的执行单位；Go 协程是 Go 运行时管理的执行单位。两者不是一一绑定：很多协程可以复用少量线程，同一个协程在不同时间也不必固定在同一线程。协程有自己的执行状态和可增长的栈，但与同进程协程共享堆内存。它比“每项任务独占一个线程”更适合大量等待网络或数据库的工作；**轻量不等于免费**，大量协程仍会消耗内存和调度资源。[Effective Go：Goroutines](https://go.dev/doc/effective_go#goroutines)

Go 运行时调度器常用 `G-M-P` 三个概念解释：

| 记号 | 是什么 | 不是什么 |
| --- | --- | --- |
| `G` | 一个待执行或正在执行的 Go 协程及其状态 | 一个独立进程 |
| `M` | 一条操作系统线程 | 一个业务请求 |
| `P` | 运行 Go 代码所需的调度资源和执行许可；其数量由 `GOMAXPROCS` 控制 | 物理 CPU 核心本身 |

执行 Go 代码时，调度器把 `G`、`M`、`P` 配合起来。协程等通道、计时器或网络时，运行时可以让它暂时等待，让别的可运行协程接着执行；某条线程陷入系统调用时，运行时也可把 `P` 交给其他线程。这里讲的是调度模型，不要求业务代码手动分配 `M` 或 `P`。[Go 运行时调度器说明](https://go.dev/src/runtime/HACKING)

可以把一次等待想成三种状态的变化：**正在运行 → 等待事件 → 可运行 → 再次运行**。`<-contextSummaryWorkerDone` 让主协程等待工作者完成，通常不是让整条操作系统线程无事可做；工作者仍可能在另一条线程上执行。若 `GOMAXPROCS` 允许，两个协程也可能在不同线程上同时运行。这里的“并发”表示时间上交错推进，“并行”才表示同一时刻在多个执行资源上运行。

Go 对通道等待、计时器和大多数网络等待有运行时级别的调度支持，等待中的 `G` 可以让出执行机会；长时间执行计算的 `G` 也可能由运行时抢占，使其他 `G` 有机会运行。因此，Go 协程一般不要求业务代码每隔几行手动写一次“让出”。这不意味着任意阻塞的第三方调用都能被安全中断，更不意味着 `Context` 能强制结束正在执行的业务代码。调度器提供运行机会，业务逻辑仍要正确处理取消、超时和资源释放。

### 调度解决运行顺序，同步解决数据正确性

Go 调度器决定**谁有机会运行**，但不替业务决定**谁先修改共享数据**。两个协程同时读写同一个进程内变量，可能出现数据竞争；应当根据目标选用互斥锁、通道、原子操作，或把需要跨进程一致的数据交给数据库事务等机制。通道可以传递数据和完成信号，却不会自动保护所有通过其他路径访问的共享变量。更重要的是，Go A 和 Go B 两个后端进程各有自己的协程和内存：A 的内存锁无法锁住 B，必须使用共同的数据库或其他跨进程协调机制。

无缓冲通道的发送通常需要与接收方配对；有缓冲通道可先容纳限定数量的消息。本项目的 `contextSummaryWorkerDone` 通过**关闭通道广播“已完成”**，而容量为 1 的 `s.notify` 只保留一个待处理通知。通道在这里的不同用法，体现的是不同的同步协议，不是 Go 调度器自动推断出的业务语义。

本项目如果直接同步调用 `contextSummaryService.Run(...)`，它是长期循环，主流程会一直停在那里。改为 `go func() { ... }()` 后，摘要扫描在后台运行，主流程还能继续启动其他工作者和 HTTP 服务。[`cmd/server/main.go`](../cmd/server/main.go)

## 现有代码：谁通知谁

服务创建可取消的上下文和一个完成通道，启动摘要协程：

```go
storageBackgroundContext, stopStorageBackgroundTasks := context.WithCancel(
	context.Background(),
)
var contextSummaryWorkerDone chan struct{}
if contextSummaryService != nil {
	contextSummaryWorkerDone = make(chan struct{})
	go func() {
		defer close(contextSummaryWorkerDone)
		contextSummaryService.Run(storageBackgroundContext)
	}()
}
```

`chan struct{}` 表示通道只承担信号作用，不需要传业务数据。这里创建的是无缓冲通道；工作者不是往里面发送一个“停止”值，而是**从 `Run` 返回后关闭通道**。主流程接收关闭后的通道，就知道工作者已经结束。`defer close(...)` 在 `Run` 返回之后、这个匿名函数结束之前执行。

退出时，主流程先发取消通知，再等摘要、学习事件等工作者结束：

```go
defer func() {
	stopStorageBackgroundTasks()
	if contextSummaryWorkerDone != nil {
		<-contextSummaryWorkerDone
	}
	if learningEventWorkerDone != nil {
		<-learningEventWorkerDone
	}
	if learningEventEmbeddingWorkerDone != nil {
		<-learningEventEmbeddingWorkerDone
	}
}()
```

这三位工作者之前已经并发运行；这里逐个**等待完成**，不代表它们直到这时才开始依次执行。代码对这三位工作者有完成通道；其他健康监测协程虽然也收到取消上下文，并未在这一段逐一等待。`stopStorageBackgroundTasks()` 是调用取消函数，不是直接关闭 `contextSummaryWorkerDone`。

## `Run` 的循环到底做了什么

[`ContextSummaryService.Run`](../internal/service/context_summary_service.go) 的关键代码：

```go
for {
	if _, err := s.ProcessBatch(ctx); err != nil && ctx.Err() == nil {
		s.logger.Warn("上下文摘要扫描失败，等待后续恢复", zap.Error(err))
	}
	select {
	case <-ctx.Done():
		return
	case <-s.notify:
	case <-ticker.C:
	}
}
```

按执行顺序理解：**先扫描一批**，再进入 `select`（等待多个通道）；收到取消则 `return`；收到通知或定时信号则开始下一轮扫描。`select` 不是从上到下执行所有分支，每次只选择一个当前可进行的分支。如果取消、通知和定时信号同时就绪，不能依赖源码的排列让取消分支永远优先；Go 规范规定从可进行的分支中选择一个。[Go 语言规范](https://go.dev/ref/spec#Select_statements)

如果取消发生在 `ProcessBatch(ctx)` 正在执行时，`Run` 暂时还没有走到 `select`。它将同一个 `ctx` 传入 `ProcessBatch` 及后续调用，依赖这些操作检查或响应取消并返回，然后循环才能走到取消分支。**取消是协作式的，不是强杀协程。**

## `Notify` 为什么只保留一个通知

构造摘要服务时，`notify: make(chan struct{}, 1)` 创建容量为 1 的通知通道。通知函数是：

```go
select {
case s.notify <- struct{}{}:
default:
}
```

通道空着时，放入一个“需要扫描”信号；已经装着一个信号时，发送会阻塞，于是执行 `default`（默认分支）直接返回。连续调用一百次 `Notify`，**不意味着排队执行一百次扫描**，而是合并成“至少需要再检查一次”。后台的定时扫描还能补查未处理完或遗漏的数据库任务。这里的通道不是保存一百件业务任务的队列。

## 本节两道题的答案

1. **工作者停在 `select` 时取消**：`ctx.Done()` 变为可接收；选中取消分支后 `Run` 返回，匿名函数延迟关闭 `contextSummaryWorkerDone`，主流程的 `<-contextSummaryWorkerDone` 才结束等待。你的方向正确；更精确地说，`select` 不会依次执行每个分支，若多个分支同时就绪，也不保证立刻选中取消分支。
2. **`ProcessBatch` 永远不返回且不响应取消**：工作者无法执行到后面的 `select`，`Run` 不返回，完成通道也不会关闭，主流程会一直等待。你的判断正确。这就是为什么需要向下传递上下文、给外部调用设定超时，并测试服务退出路径。

## 自测与下一节衔接

**问：`contextSummaryWorkerDone` 是“请停止”还是“已停止”？** 答：已停止；请停止由取消函数和 `ctx.Done()` 传达。

**问：`close(contextSummaryWorkerDone)` 会停止协程吗？** 答：不会。它是在 `Run` 已返回时报告完成。

**问：为什么取消后主流程还要等完成通道？** 答：取消只提出停止请求，等待完成通道才能确认该工作者实际退出。

下一节比较 Python 的 `async/await`（异步函数与等待）和 Go 协程：两者都支持并发，但调度方式、处理同步阻塞调用的方式和取消边界不同。

## 补充：Go `Context`（上下文）怎么用

`Context` 可以理解为**沿着一项工作的调用链传递的控制信息**：取消信号、截止时间，以及少量确实属于请求范围的数据。它不是工作线程，也不是数据库事务；把它传进函数，不会自动启动或杀死任何协程。[Go `context` 标准库文档](https://pkg.go.dev/context)

| 常见用法 | 含义 | 本项目中的位置 |
| --- | --- | --- |
| `context.Background()` | 创建不自行取消的根上下文 | 服务启动时作为后台任务的起点 |
| `context.WithCancel(parent)` | 从父上下文派生子上下文和取消函数 | 服务关闭时通知后台工作者停止 |
| `context.WithTimeout(parent, duration)` | 派生带超时的子上下文 | 为单次摘要模型调用设置上限 |
| `<-ctx.Done()` | 等待取消或超时信号 | 摘要工作者在 `select` 中决定退出 |
| `ctx.Err()` | 查询取消原因：主动取消或截止时间已过 | 处理流程决定是否继续扫描或记录错误 |

在 [`cmd/server/main.go`](../cmd/server/main.go) 中，`context.WithCancel(context.Background())` 为后台任务建立共同的取消入口。`stopStorageBackgroundTasks()` 被调用时，子上下文的 `Done()` 通道会关闭；它的各级派生子上下文也会收到取消。注意：**调用取消函数只发信号，不等待工作者完成**，所以主流程还要通过 `contextSummaryWorkerDone` 等完成通道确认退出。

在 [`internal/service/context_summary_service.go`](../internal/service/context_summary_service.go) 中，单次生成调用又在传入的 `ctx` 上派生更短的超时：

```go
callContext, cancel := context.WithTimeout(ctx, contextSummaryRequestTimeout)
defer cancel()
candidate, err := s.generator.Generate(callContext, request)
```

这里形成一棵取消关系：`Background` → 后台任务上下文 → 单次模型调用上下文。服务关闭时，父上下文取消，子调用也应停止；即使服务不关闭，单次调用达到自己的超时也会取消，但**子调用超时不会反向取消整个后台服务**。`defer cancel()` 在函数结束时释放该子上下文关联的资源，不需要等超时自然发生。

`ctx.Done()` 返回的是一个供代码接收的通道，关闭后接收会立即继续；`ctx.Err()` 可区分 `context.Canceled`（主动取消）和 `context.DeadlineExceeded`（超过期限）。函数必须主动检查 `Done()`，或者调用会响应上下文的数据库、HTTP 等接口。若底层同步调用完全忽略取消，`Context` 也不能把它强制杀掉。

传递原则：在需要取消或超时的调用链里把 `ctx` 显式传给下层，通常作为第一个参数；不要用 `context.Background()` 在中途无故重新起一棵树，否则会切断上层的取消信号。`Context.Value` 只适合传少量请求范围的数据，不要把它当成存放业务参数的万能字典。Go 进程把 HTTP 请求取消后，远端 Python 是否停止模型工作还取决于网络断开传播及 Python 侧的取消处理，不能把两个进程想象成共享同一个 Go `Context`。

**快速自测**：只调用 `stopStorageBackgroundTasks()` 而不等 `contextSummaryWorkerDone`，能否证明摘要工作者已经结束？不能；前者只是提出停止请求，后者才是完成确认。
