# Starway 并发学习复习笔记：第四节·进程内共享状态与锁

> 学习状态：已完成第四节推演。本文是学习笔记，不修改业务实现，也不表示已有锁能够跨进程保护数据库业务。
>
> 前一节：[Python 异步与事件循环](Starway_并发学习_第三节_Python异步与事件循环.md)；下一节：[学习路线中的数据库事务、行锁与乐观并发控制](Starway_并发编程学习路线.md#第五节数据库事务行锁与乐观并发控制)。

## 一句话定义

**进程内锁**让共享同一把锁的执行者按约定轮流进入一段代码；**原子操作**保证指定的单次读写不可拆分。它们保护的是本进程里的状态与访问顺序，不自动保护另一进程，也不自动保证数据库业务规则。

本节涉及三个不同层次的问题：

| 问题 | 例子 | 这一节的工具能否解决 |
| --- | --- | --- |
| 数据竞争 | 两个 Go 协程无同步地读写同一变量 | 正确使用互斥锁或原子操作可以解决 |
| 业务竞态 | 两个请求分别查到最后一个名额，然后都报名 | 仅锁住进程内变量不够；下一节看数据库事务等手段 |
| 跨进程协调 | Go A 与 Go B 同时修改同一数据库记录 | A 的内存锁管不到 B；要依赖共同的数据层或协调层 |

在 Go 的内存模型中，数据竞争不只是“看起来同时执行”：两个内存访问没有建立适当的先后关系，访问同一位置，且至少一个是写，就可能构成竞争。[Go 内存模型](https://go.dev/ref/mem)

## 先理解临界区、锁和可见性

假设共享计数器初始为 0，“加一”看似一行，概念上却包含“读取 0 → 算出 1 → 写回 1”。两个协程可能都读取 0，最终都写回 1，结果丢失一次加法。

`sync.Mutex`（Go 互斥锁）让同一时刻只有一个协程持有锁。所有访问这份共享状态的路径都遵守同一把锁时，`Lock`（获取锁）到 `Unlock`（释放锁）之间就是**临界区**。后来获取锁的协程，能够观察到先前持锁者释放锁前完成的修改；锁不只是“让其他人排队”，还建立了内存可见性的先后关系。[Go `sync.Mutex` 文档](https://pkg.go.dev/sync#Mutex)

设计临界区的关键是找出**必须一起成立的不变量**。只锁住“写回”而在锁外“读取并决定要写什么”，仍会出现两人都依据过期值做决定。反过来，临界区包住很慢的网络调用会让后来者长时间排队。锁保护得太窄可能不正确，保护得过宽会降低并发能力。

两种容易混淆的等待：Go 协程等待互斥锁时，等待的是**该协程获得进入临界区的资格**，不是暂停整个 Go 进程；Python 异步任务等待异步锁时，任务会让出事件循环，其他不需要这把锁的任务仍可运行。

### 锁的边界与死锁

- 所有相关读取和写入都必须遵守同一把锁；绕过锁读取仍会破坏约定。
- 锁属于创建它的对象或进程；另建一个对象即使字段名字相同，也通常是另一把锁。
- 多把锁若按不同顺序获取，可能形成“A 持锁 1 等锁 2；B 持锁 2 等锁 1”的死锁。尽量固定获取顺序，并避免无必要地持锁调用外部服务。
- 释放锁必须有可靠路径；Go 通常在成功加锁后安排释放，Python 通常用 `async with` 自动退出。这里讲的是使用原则，不表示当前项目每个业务路径都有锁。

## 项目实例一：Go Redis 健康状态为什么只用原子布尔值

[`RedisHealth`](../internal/health/redis_health.go) 的 `available` 是 `atomic.Bool`（原子布尔值）。`MarkAvailable`、`MarkUnavailable` 分别执行一次 `Store(true/false)`，`Available` 用 `Load()` 读取。它们并发访问的核心是一位健康标志，不需要为这一位的单次读写再引入互斥锁。[Go 原子操作文档](https://pkg.go.dev/sync/atomic#Bool)

下面直接摘录 [`redis_health.go`](../internal/health/redis_health.go) 中负责保存和读取状态的代码：

```go
type RedisHealth struct {
	pinger  RedisPinger
	enabled bool

	available atomic.Bool
}

func (r *RedisHealth) Available() bool {
	return r != nil && r.enabled && r.available.Load()
}

func (r *RedisHealth) MarkAvailable() {
	if r != nil && r.enabled {
		r.available.Store(true)
	}
}

func (r *RedisHealth) MarkUnavailable() {
	if r != nil && r.enabled {
		r.available.Store(false)
	}
}
```

源文件导入的 `sync/atomic` 包用于提供 `atomic.Bool`，让这一个状态位的 `Load`（原子读取）和 `Store`（原子写入）能够被不同协程安全调用。`Available()` 还检查对象是否存在、Redis 是否启用；这两个检查并不意味着 `pinger` 和 `enabled` 也受原子值保护。`enabled` 在构造后按配置使用，`pinger` 的设置按启动期装配使用。

状态从哪里更新？同一文件中的健康探测代码是：

```go
func (r *RedisHealth) CheckHealth(ctx context.Context) error {
	if r == nil || !r.enabled {
		return nil
	}
	if ctx == nil || r.pinger == nil {
		r.MarkUnavailable()
		return ErrRedisUnavailable
	}
	if err := r.pinger.Ping(ctx); err != nil {
		r.MarkUnavailable()
		return ErrRedisUnavailable
	}
	r.MarkAvailable()
	return nil
}
```

探测失败或缺少探测器时写入 `false`，成功时写入 `true`。`ctx` 是控制本次探测取消与超时的上下文；它不承担保护 `available` 的职责。这里保证的是单次状态发布安全，**没有把“Ping + 更新状态”整体变成不可被其他探测交错的事务**。

原子操作的保护范围很窄：它保证这次 `Load` 或 `Store` 的原子性，但不能把“先 `Load` 判断、再执行其他业务、最后 `Store`”三步合成一次不可分割的业务操作。`RedisHealth` 里的 `pinger` 也没有因为 `available` 使用原子值就自动变成可以并发改写；[`SetPinger`](../internal/health/redis_health.go) 按启动期装配来使用。**一个字段并发安全，不等于整个对象任意操作并发安全。**

还有一个语义边界：多个探测若并发完成，布尔值反映最后执行的状态写入；它不自带“较晚发起的探测一定获胜”的业务规则。该健康值适合表示最近观察到的可用性，不适合当作数据库业务真相。

现有 [`redis_health_test.go`](../internal/health/redis_health_test.go) 验证失败、恢复、禁用和缓存操作改变健康值后的结果；它没有宣称覆盖所有探测同时结束的交错顺序。

## 项目实例二：Python Runtime 为什么给快照加异步锁

[`RuntimeDependencyLifecycle`](../../starway-agent/services/runtime_dependencies.py) 为每个生命周期对象创建一把 `asyncio.Lock`（Python 异步互斥锁）。`snapshot()` 用 `async with self._snapshot_lock` 进入保护区，然后等待数据库、Redis 的健康探测，并更新该对象的健康快照。两个调用若使用**同一个生命周期对象、同一把锁**，第二个必须等第一个退出保护区。[Python 异步锁文档](https://docs.python.org/3/library/asyncio-sync.html#lock)

[`runtime_dependencies.py`](../../starway-agent/services/runtime_dependencies.py) 在初始化生命周期对象时创建锁：

```python
self._snapshot_lock = asyncio.Lock()
```

实际使用锁的是下面这段 `snapshot()`：

```python
async def snapshot(self) -> RuntimeHealthSnapshot:
    """探测数据库和 Redis，并返回当前 Runtime 健康快照。"""
    async with self._snapshot_lock:
        database_status = self.health.database
        if self._database_pool is not None:
            try:
                result = await asyncio.wait_for(
                    self._database_pool.fetchrow(
                        RUNTIME_DATABASE_HEALTH_QUERY
                    ),
                    timeout=self._database_health_timeout_seconds,
                )
                if result is None:
                    raise RuntimeError(
                        "database health query returned no row"
                    )
            except Exception:
                database_status = "unavailable"
            else:
                database_status = "available"

        self.health = replace(
            self.health,
            database=database_status,
        )
        redis_status = self.health.redis
        if self._redis_client is not None:
            try:
                await asyncio.wait_for(
                    self._redis_client.ping(),
                    timeout=self._redis_health_timeout_seconds,
                )
            except Exception:
                redis_status = "unavailable"
            else:
                redis_status = "available"
        self.health = replace(
            self.health,
            redis=redis_status,
        )
        return self.health
```

源文件导入的 `asyncio` 包提供异步锁和 `wait_for`（带超时的异步等待）；`dataclasses.replace` 则按新探测结果生成更新后的健康快照。`async with` 从进入到返回一直持有锁，**在两个 `await` 期间也不会释放**；但等待数据库或 Redis 时，该任务会把执行机会交还事件循环。因而同一对象的第二次 `snapshot()` 要等锁，而不需要这把锁的任务仍可推进。锁串行化的是遵守它的 `snapshot()` 调用，不代表所有直接读取 `self.health` 的其他代码都会自动等待它。

这里锁会跨越数据库、Redis 请求中的 `await`。持锁时间可能较长，所以第二个健康探测会排队；但第一个任务在等待异步 I/O 时会让出事件循环，不需要这把锁的流式回答仍有机会运行。**“任务在等锁”和“事件循环被同步代码卡住”是两件事。**

保护范围同样有限：另一个 `RuntimeDependencyLifecycle` 对象会有自己的锁；另一个 Python 进程更不会共享这把内存锁。Python 文档也明确指出 `asyncio` 的同步原语并非操作系统线程安全工具；若要同步线程，须选择适合线程的机制。[Python 异步同步原语文档](https://docs.python.org/3/library/asyncio-sync.html)

现有 [`test_runtime_dependencies.py`](../../starway-agent/tests/test_runtime_dependencies.py) 验证了数据库与 Redis 探测失败、超时、恢复后的健康状态；这些测试说明相应状态路径符合预期，不等于已经穷举所有并发交错。

## 本节推演：A、B 和流式回答

条件：健康请求 A 取得某个生命周期对象的异步锁，随后等待一次耗时两秒的**异步**数据库探测；健康请求 B 调用同一个对象的 `snapshot()`；流式回答不使用这把锁。

| 执行者 | 会发生什么 | 原因 |
| --- | --- | --- |
| 健康请求 A | 等数据库，同时继续持有快照锁 | `await` 让出事件循环，不自动释放锁 |
| 健康请求 B | 等待 A 释放锁后才进入 `snapshot()` | B 要获取的是同一把锁 |
| 流式回答 | 仍有机会继续运行 | 它不需要快照锁，事件循环也未被异步等待卡住 |
| 另一 Python 进程的健康请求 | 不受 A 的这把内存锁约束 | 两个进程的对象和内存互不共享 |

你的回答“B 会卡住、流式回答继续、另一个进程的 B 不会被这把锁卡住”方向完全正确。精确说法是：**B 的任务挂起等待锁，而不是整个事件循环卡住**；另一个进程虽然不受 A 的锁约束，仍可能因共用数据库连接数、数据库变慢等外部资源而等待。如果 A 调用的是直接阻塞事件循环的同步数据库函数，流式回答的结论才会改变。

## 为什么竞态检测全绿还不够

`go test -race`（Go 内存竞态检测）只能检测测试实际执行到的 Go 代码中未同步的冲突内存访问，不能证明所有时间顺序都已测试，也不能检查跨进程共享数据库是否违反业务约束。[Go 竞态检测器文档](https://go.dev/doc/articles/race_detector)

例如两个报名请求都通过各自的数据库查询，分别尝试占用最后一个课程名额：它们可以完全没有 Go 内存数据竞争，却仍需要数据库事务、行锁或约束来守住容量不变量。这也是下一节学习数据库事务与行锁的原因。

## 三个自测答案

1. **原子布尔值能代替一把保护多个字段的锁吗？** 不能；单次读写的原子性不等于一组字段的一致快照。
2. **等待 `asyncio.Lock` 会阻止同一事件循环上所有任务运行吗？** 不会；只会让需要这把锁的任务等待。若持锁者直接做同步阻塞调用，才可能把事件循环也拖住。
3. **Go A 和 Go B 两个进程各有一把同名 `sync.Mutex`，能否共同保护数据库最后一个课程名额？** 不能；它们锁的是各自进程里的对象。共同的不变量需要交给共享的数据层保护。
