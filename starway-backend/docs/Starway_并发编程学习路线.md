# Starway 并发编程学习路线

> 状态：学习路线，不是实现方案；不表示 G8 能力已经上线。
>
> 目标：从进程、线程开始，逐步看懂 Starway 已有的并发控制，再把这些知识用于 G8 的多实例设计。一次只学一节，能解释项目中的真实代码和反例后再进入下一节。

## 0. 学习方法与边界

每节按同一节奏进行：**概念与问题 → 画执行时间线 → 阅读项目代码 → 找一个去掉保护后的反例 → 阅读对应测试 → 用自己的话复述**。讲解和小实验可以分开进行；不因为学习路线而直接修改业务代码。

“吃透”的标准不是记住术语，而是能够回答四个问题：哪些执行者在同时工作？它们共享什么？最坏交错顺序是什么？当前保护手段的作用范围到哪里为止？

本路线分清三种状态：**现有实现**、**G8 已冻结但尚未实现的设计**、**仅作知识扩展**。尤其不要把 Redis 分布式锁或 G8 限流说成现有功能。建议每节用约 45～90 分钟；这是学习节奏，不是交付期限。

## 第一节：进程、线程与并发的地图

**要弄懂**：进程和线程各自是什么、内存是否共享；操作系统如何调度；并发与并行的差别；I/O（输入输出）等待与 CPU（处理器）计算的差别；为什么两个 Go 后端进程可以共同访问数据库，却不能共享一个普通内存锁。

**联系项目**：浏览器里登录三个账号或打开三个页面，不等于启动三个后端实例。一个 Go 服务进程可以处理多个请求；多个 Go 服务进程通常监听不同端口，由入口代理分配请求，但共同访问 PostgreSQL、Redis 和对象存储。Go、Python Runtime、PostgreSQL 和 Redis 本身也是不同进程。

**动手推演**：分别画出“一个 Go 进程内两个并发请求”和“两个 Go 进程各处理一个请求”的结构，标出哪些内存不共享、哪些外部数据共享。

**过关问题**：为什么给 Go 进程 A 的内存变量加锁，不能阻止进程 B 同时选走最后一个课程名额？

## 第二节：Go 协程、通道与任务生命周期

**要弄懂**：`goroutine`（Go 协程）与操作系统线程的关系；`channel`（通道）用于传递结果或完成信号；`Context`（取消与超时信号）如何沿调用链传播；后台任务为何需要明确的退出路径。

**联系项目**：[`cmd/server/main.go`](../cmd/server/main.go) 启动学习事件、向量任务及健康探测等后台协程，并通过取消信号和完成通道等待部分工作者退出；[`internal/agentruntime/client.go`](../internal/agentruntime/client.go) 用协程读取 Python Runtime 的流，并在主流程中处理超时或取消。

**动手推演**：让一个请求等待 Python 流数据、另一个请求查询课程、后台健康探测同时运行。说明谁在等待、谁还能继续执行；再推演服务退出时未停止的协程可能造成什么问题。

**过关问题**：协程提高了并发处理能力，为什么它并没有自动保证“同一课程不能超额选课”？

## 第三节：Python 异步、任务与阻塞调用

**要弄懂**：`async/await`（异步函数与等待点）、事件循环、异步任务；等待网络响应时为何可以处理别的任务；同步耗时调用为何会卡住事件循环；`asyncio.to_thread`（把同步调用交给线程）解决什么、不解决什么。

**联系项目**：[`services/runtime_stream_service.py`](../../starway-agent/services/runtime_stream_service.py) 用 `asyncio.create_task`（创建异步任务）运行工作流，借助有界 `asyncio.Queue`（异步队列）把模型输出交给流式响应；[`services/memory_embedding_service.py`](../../starway-agent/services/memory_embedding_service.py) 将同步向量客户端调用放入线程。工作流中的规划、上下文加载、生成等步骤大多仍按依赖关系先后执行，并不是写了 `async` 就全部并行。

**动手推演**：模型 20 秒后才返回、客户端每秒只能接收少量输出时，事件循环和有界队列各负责什么？若队列没有上限会发生什么？

**过关问题**：异步等待、操作系统线程、Go 协程分别是什么？给 `to_thread` 外面加超时，为什么不等于一定强制停止底层同步调用？

## 第四节：进程内共享状态与锁

**要弄懂**：数据竞争、临界区、`sync.Mutex`（Go 互斥锁）、`atomic.Bool`（原子布尔值）、`asyncio.Lock`（Python 异步互斥锁）；锁的作用范围、锁粒度、持锁过久与死锁。通道和原子变量也只是各自适用于特定场景，并非通用业务锁。

**联系项目**：[`internal/health/redis_health.go`](../internal/health/redis_health.go) 用原子布尔值发布健康状态；[`services/runtime_dependencies.py`](../../starway-agent/services/runtime_dependencies.py) 用异步锁保护 Python Runtime 的健康快照。现有 Go 生产代码很少使用 `sync.Mutex`，测试替身中更常见。

**动手推演**：两个健康探测同时读写一份快照；再换成两个独立的 Python 进程。解释同一把 `asyncio.Lock` 能保护哪一种、不能保护哪一种。

**过关问题**：为什么 `go test -race`（Go 内存竞态检测）不报错，也不能证明选课、作业提交没有业务并发错误？

## 第五节：数据库事务、行锁与乐观并发控制

**要弄懂**：事务的原子性、隔离性；`FOR UPDATE`（锁定数据库行）的悲观控制；版本号条件更新的乐观控制；等待、冲突、回滚与死锁。重点区分“锁住一行”与“锁住整个数据库”。

**联系项目**：[`internal/repository/enrollment_repository.go`](../internal/repository/enrollment_repository.go) 先锁课程行，再检查人数和容量；[`internal/repository/submission_repository.go`](../internal/repository/submission_repository.go) 保护一条逻辑提交及提交次数；[`internal/repository/agent_run_repository.go`](../internal/repository/agent_run_repository.go) 用预期版本和状态限定运行状态转换。

**动手推演**：两位学生抢最后一个名额，分别写出“无锁”和“持有课程行锁”时两个事务的交错顺序。再推演两个请求读取相同版本后，谁能成功把版本从 3 改成 4。

**对应测试**：[`internal/repository/enrollment_repository_test.go`](../internal/repository/enrollment_repository_test.go) 的 `TestEnrollmentRepository_Enroll_ConcurrentLastSeat`；[`internal/repository/submission_repository_test.go`](../internal/repository/submission_repository_test.go) 的并发首次提交、并发重新提交测试。

**过关问题**：什么时候适合先加行锁，什么时候适合提交时比较版本？版本冲突后为什么不能盲目重放整个写操作？

## 第六节：唯一约束、幂等与状态机

**要弄懂**：唯一约束守住什么不变量；“先查询再插入”为何有竞态窗口；请求重试与业务重复的区别；请求编号、内容指纹和状态条件更新如何共同实现幂等。唯一约束不等于完整的幂等响应语义。

**联系项目**：[`migrations/20260910000000_enforce_agent_run_concurrency.sql`](../migrations/20260910000000_enforce_agent_run_concurrency.sql) 限制同一会话、同一模式只有一个待运行或运行中的 AI 任务；现有作业提交用数据库事务和约束保护逻辑提交，但 G8 才计划补“同一请求编号返回原提交结果”的请求级幂等。[`G8 设计冻结文档`](G8_多实例安全与Redis治理_设计冻结与面试知识.md) 明确了这部分边界。

**动手推演**：两个请求几乎同时查询“尚无提交记录”，都准备插入。说明应用层检查为什么不足，以及数据库约束失败后如何区分“同内容重放”和“不同内容冲突”。

**过关问题**：唯一索引、事务、请求编号分别解决哪个问题？为什么不能把 Redis 缓存当成提交是否成功的唯一依据？

## 第七节：多工作者领取任务与租约

**要弄懂**：`SKIP LOCKED`（跳过已锁定行）适合任务队列的原因；租约到期后的接管；持有者令牌、重复执行与重试；“至少可能执行一次”和“业务效果只出现一次”的区别。

**联系项目**：[`internal/repository/learning_event_embedding_repository.go`](../internal/repository/learning_event_embedding_repository.go) 用数据库行锁、跳过已锁行和租约领取学习事件向量任务；[`internal/repository/learning_event_embedding_repository_test.go`](../internal/repository/learning_event_embedding_repository_test.go) 包含租约接管、旧持有者失效等测试。

**动手推演**：工作者 A 领取任务后崩溃，工作者 B 在租约到期后接管；随后 A 因网络恢复而试图提交结果。解释为什么完成操作还需要核对持有者。

**过关问题**：为什么 `SKIP LOCKED` 适合“领取下一项任务”，却不能直接拿来实现“两个学生按顺序竞争最后一个名额”？

## 第八节：跨实例 Redis 协调与降级（G8 计划）

**要弄懂**：进程内锁与分布式锁的边界；原子限流计数；锁租期、续期、持有者校验；Redis 不可用时怎样保留数据库业务正确性。只讨论已冻结的 G8 方案，不把计划视为实现。

**联系项目**：[`G8 设计冻结文档`](G8_多实例安全与Redis治理_设计冻结与面试知识.md) 计划用 Redis 做跨实例限流和孤儿附件清理的互斥。清理锁只减少重复工作；宽限期、数据库引用检查和对象存储错误处理仍是删除安全的基础。课程热点缓存是性能方案，不是锁。

**动手推演**：两个 Go 实例同时开始清理；实例 A 持锁后卡住，租约过期；实例 B 接管。找出“A 恢复后继续删除”的风险，以及为何必须校验持有者、停止后续动作，但仍不能承诺撤回已发出的删除请求。

**过关问题**：为什么 Redis 锁不能替代数据库事务或唯一约束？Redis 宕机时，哪些功能可以降级，哪些权限或业务判断必须继续依赖数据库？

## 第九节：取消、超时与并发测试

**要弄懂**：超时、取消、失败、重试的区别；请求断开后的资源释放；死锁、数据竞争、业务竞态如何分别测试。竞态检测只覆盖实际跑到的 Go 内存访问路径。

**联系项目**：[`internal/agentruntime/client.go`](../internal/agentruntime/client.go) 处理无事件超时和上游取消；[`tests/test_runtime_stream_service.py`](../../starway-agent/tests/test_runtime_stream_service.py) 有工作流截止时间、消费者关闭后取消等测试；选课和提交仓储的并发测试验证数据库不变量。

**动手推演**：用户断开流式连接时，沿“浏览器 → Go → Python → 模型调用”逐段列出谁收到取消、谁还可能继续工作、最终运行状态由谁保存。

**过关问题**：为什么一次 `go test -race ./...` 全绿，仍需要双请求并发测试、超时测试和多实例测试？

## 学习顺序与实施衔接

按第一至第九节顺序学习，不跳过进程/线程基础。每完成一节，记录一页学习笔记：**一句话定义、项目实例、最坏交错、保护范围、失效后的行为、一个常见误区**。由我先讲解并提出推演题，你尝试回答，再一起核对代码和测试；确认掌握后才进入下一节。

学习期间不直接推进 G8 业务修改。学完第五、六、八节时，分别回看 G8 的作业幂等、设备会话并发轮换、跨实例限流/清理锁设计；这样进入任务卡片时，我们讨论的是具体权衡，而不是只记术语。

暂不扩展到操作系统调度器实现细节、无锁数据结构、多节点 Redis 锁算法或完整分布式事务。这些内容有价值，但不是当前项目进入 G8 的前置条件。

## 官方参考资料

- [Go 协程与通道](https://go.dev/doc/effective_go#goroutines)；[Go 竞态检测器](https://go.dev/doc/articles/race_detector)。
- [Python 异步任务与取消](https://docs.python.org/3/library/asyncio-task.html)；[异步同步原语](https://docs.python.org/3/library/asyncio-sync.html)；[异步队列](https://docs.python.org/3/library/asyncio-queue.html)。
- [PostgreSQL 显式锁](https://www.postgresql.org/docs/current/explicit-locking.html)；[`SELECT` 行锁与 `SKIP LOCKED`](https://www.postgresql.org/docs/current/sql-select.html)。
- [Redis 分布式锁](https://redis.io/docs/latest/develop/clients/patterns/distributed-locks/)。
