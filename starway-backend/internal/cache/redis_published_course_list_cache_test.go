package cache

import (
	"context"       // 传递缓存调用与替身命令的取消信号。
	"encoding/json" // 拼装结构完整信封并逐项破坏以验证严格校验。
	"errors"        // 构造 Redis 命令错误并断言稳定错误。
	"fmt"           // 拼接替身记录的命令参数。
	"strings"       // 断言键的组成与禁止出现的命令。
	"sync"          // 保护替身与健康状态替身的共享状态。
	"testing"       // 编写模拟 Redis 行为的组件测试。
	"time"          // 构造受控 TTL 与固定信封时间。

	"github.com/redis/go-redis/v9" // 复用真实命令类型构造替身返回值。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 构造公开课程列表夹具。
)

const (
	publishedCourseListTestNamespace = "starway:g8:test:courses:v1"

	// publishedCourseListTestGeneration 是长度与字符集都合法的固定代号。
	publishedCourseListTestGeneration = "AAAAAAAAAAAAAAAAAAAAAA"

	publishedCourseListTestOtherGeneration = "BBBBBBBBBBBBBBBBBBBBBB"
)

// publishedCourseListRedisFake 是只实现被测命令的 Redis 替身。
//
// 嵌入 redis.Cmdable 用来省略未覆盖的方法：一旦被测代码调用到未实现的命令，
// 会因为嵌入接口为 nil 而立刻 panic，测试不会静默通过。
type publishedCourseListRedisFake struct {
	redis.Cmdable

	mutex sync.Mutex

	values map[string]string

	expiresAt map[string]time.Time

	calls publishedCourseListRedisFakeCalls

	getErrors map[string]error

	setErr error

	setNXErr error

	// setNXHook 允许用例改写 SET NX 的结果，用来模拟多实例竞争。
	setNXHook func(key string, candidate string) (bool, error)
}

type publishedCourseListRedisFakeCalls struct {
	get int

	set int

	setNX int

	getKeys []string

	setKeys []string

	forbidden []string
}

func newPublishedCourseListRedisFake() *publishedCourseListRedisFake {
	return &publishedCourseListRedisFake{
		values:    make(map[string]string),
		expiresAt: make(map[string]time.Time),
		getErrors: make(map[string]error),
	}
}

func (f *publishedCourseListRedisFake) Get(
	_ context.Context,
	key string,
) *redis.StringCmd {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.calls.get++
	f.calls.getKeys = append(f.calls.getKeys, key)

	if err := f.getErrors[key]; err != nil {
		return redisStringResult("", err)
	}
	value, exists := f.values[key]
	if !exists {
		return redisStringResult("", redis.Nil)
	}
	if expiresAt := f.expiresAt[key]; !expiresAt.IsZero() &&
		!time.Now().Before(expiresAt) {
		// 模拟 TTL 到期：键已不存在。
		delete(f.values, key)
		delete(f.expiresAt, key)
		return redisStringResult("", redis.Nil)
	}
	return redisStringResult(value, nil)
}

func (f *publishedCourseListRedisFake) Set(
	_ context.Context,
	key string,
	value interface{},
	expiration time.Duration,
) *redis.StatusCmd {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.calls.set++
	f.calls.setKeys = append(f.calls.setKeys, key)

	if f.setErr != nil {
		return redisStatusResult(f.setErr)
	}
	f.values[key] = publishedCourseListRedisValue(value)
	f.expiresAt[key] = expirationOf(expiration)
	return redisStatusResult(nil)
}

// publishedCourseListRedisValue 复刻真实 Redis 的取值语义。
//
// []byte 必须按原始字节保存：若退化成 fmt.Sprint，会存成十进制字节列表，
// 替身就再也读不出可解析的信封，命中路径会被永久掩盖。
func publishedCourseListRedisValue(value interface{}) string {
	switch typed := value.(type) {
	case []byte:
		return string(typed)
	case string:
		return typed
	default:
		return fmt.Sprint(value)
	}
}

func (f *publishedCourseListRedisFake) SetNX(
	_ context.Context,
	key string,
	value interface{},
	expiration time.Duration,
) *redis.BoolCmd {
	f.mutex.Lock()
	f.calls.setNX++
	candidate := publishedCourseListRedisValue(value)
	hook := f.setNXHook
	setNXErr := f.setNXErr
	f.mutex.Unlock()

	if setNXErr != nil {
		return redisBoolResult(false, setNXErr)
	}
	if hook != nil {
		// 钩子必须在不持锁时调用：它需要回写替身状态来模拟另一实例获胜。
		won, err := hook(key, candidate)
		return redisBoolResult(won, err)
	}

	f.mutex.Lock()
	defer f.mutex.Unlock()

	if _, exists := f.values[key]; exists {
		return redisBoolResult(false, nil)
	}
	f.values[key] = candidate
	f.expiresAt[key] = expirationOf(expiration)
	return redisBoolResult(true, nil)
}

// Scan 与 Unlink 只用于证明失效过程从不枚举或批量删除键。
func (f *publishedCourseListRedisFake) Scan(
	_ context.Context,
	_ uint64,
	match string,
	_ int64,
) *redis.ScanCmd {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.calls.forbidden = append(f.calls.forbidden, "scan "+match)
	return redisScanResult()
}

func (f *publishedCourseListRedisFake) Unlink(
	_ context.Context,
	keys ...string,
) *redis.IntCmd {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.calls.forbidden = append(f.calls.forbidden, "unlink "+strings.Join(keys, ","))
	return redisIntResult(0, nil)
}

func (f *publishedCourseListRedisFake) snapshot() publishedCourseListRedisFakeCalls {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	copied := f.calls
	copied.getKeys = append([]string(nil), f.calls.getKeys...)
	copied.setKeys = append([]string(nil), f.calls.setKeys...)
	copied.forbidden = append([]string(nil), f.calls.forbidden...)
	return copied
}

func (f *publishedCourseListRedisFake) storedValue(key string) (string, bool) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	value, exists := f.values[key]
	return value, exists
}

func (f *publishedCourseListRedisFake) storedExpiration(
	key string,
) (time.Duration, bool) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	expiresAt, exists := f.expiresAt[key]
	if !exists || expiresAt.IsZero() {
		return 0, exists
	}
	return time.Until(expiresAt), true
}

func (f *publishedCourseListRedisFake) put(key string, value string) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.values[key] = value
}

// putIfAbsent 复刻真实 SET NX 语义：仅当键不存在时写入。
func (f *publishedCourseListRedisFake) putIfAbsent(key string, value string) bool {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	if _, exists := f.values[key]; exists {
		return false
	}
	f.values[key] = value
	return true
}

// countGetKey 精确统计某个键被读取的次数。
//
// 不能用子串计数：页面键以命名空间开头，会把代号键当成子串算进去。
func (f *publishedCourseListRedisFake) countGetKey(key string) int {
	count := 0
	for _, getKey := range f.snapshot().getKeys {
		if getKey == key {
			count++
		}
	}
	return count
}

// expirationOf 把 Redis 的过期时长换算成替身使用的绝对时间。
func expirationOf(expiration time.Duration) time.Time {
	if expiration <= 0 {
		return time.Time{}
	}
	return time.Now().Add(expiration)
}

// publishedCourseListStatusFake 记录健康状态变化次数。
type publishedCourseListStatusFake struct {
	mutex sync.Mutex

	available int

	unavailable int
}

func (f *publishedCourseListStatusFake) MarkAvailable() {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.available++
}

func (f *publishedCourseListStatusFake) MarkUnavailable() {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	f.unavailable++
}

func (f *publishedCourseListStatusFake) snapshot() (int, int) {
	f.mutex.Lock()
	defer f.mutex.Unlock()

	return f.available, f.unavailable
}

func redisStringResult(value string, err error) *redis.StringCmd {
	command := redis.NewStringCmd(context.Background())
	command.SetVal(value)
	command.SetErr(err)
	return command
}

func redisStatusResult(err error) *redis.StatusCmd {
	command := redis.NewStatusCmd(context.Background())
	if err != nil {
		command.SetErr(err)
		return command
	}
	command.SetVal("OK")
	return command
}

func redisBoolResult(value bool, err error) *redis.BoolCmd {
	command := redis.NewBoolCmd(context.Background())
	command.SetVal(value)
	command.SetErr(err)
	return command
}

func redisIntResult(value int64, err error) *redis.IntCmd {
	command := redis.NewIntCmd(context.Background())
	command.SetVal(value)
	command.SetErr(err)
	return command
}

func redisScanResult() *redis.ScanCmd {
	command := redis.NewScanCmd(context.Background(), nil)
	command.SetVal([]string{}, 0)
	return command
}

// publishedCourseListTestCourses 返回两门已发布课程，覆盖可空字段的两种取值。
func publishedCourseListTestCourses() []model.Course {
	description := "课程简介"
	capacity := 30
	createdAt := time.Date(2026, time.September, 20, 8, 0, 0, 0, time.UTC)

	return []model.Course{
		{
			ID:          "course-1",
			TeacherID:   "teacher-1",
			Title:       "高等数学",
			Description: &description,
			Status:      model.CourseStatusPublished,
			Capacity:    &capacity,
			CreatedAt:   createdAt,
			UpdatedAt:   createdAt.Add(time.Hour),
		},
		{
			ID:          "course-2",
			TeacherID:   "teacher-2",
			Title:       "线性代数",
			Description: nil,
			Status:      model.CourseStatusPublished,
			Capacity:    nil,
			CreatedAt:   createdAt,
			UpdatedAt:   createdAt.Add(time.Hour),
		},
	}
}

// newPublishedCourseListTestCache 构造带独立命名空间、替身与健康记录的缓存。
func newPublishedCourseListTestCache(
	t *testing.T,
	client redis.Cmdable,
	status RedisStatusReporter,
) *RedisPublishedCourseListCache {
	t.Helper()

	publishedCourseListCache, err := NewRedisPublishedCourseListCache(
		client,
		publishedCourseListTestNamespace,
		status,
	)
	if err != nil {
		t.Fatalf("构造已发布课程缓存失败：%v", err)
	}
	return publishedCourseListCache
}

func publishedCourseListTestPage() PublishedCourseListPage {
	return PublishedCourseListPage{Limit: 20, Offset: 0}
}

// publishedCourseListTestEntryJSON 返回字段齐全的课程对象，可空字段显式为 null。
func publishedCourseListTestEntryJSON() string {
	return `{"id":"course-1","teacher_id":"teacher-1","title":"高等数学",` +
		`"description":null,"status":"published","capacity":30,` +
		`"created_at":"2026-09-20T08:00:00Z","updated_at":"2026-09-20T09:00:00Z"}`
}

// publishedCourseListTestEnvelopeFields 返回顶层字段齐全的信封字段表。
func publishedCourseListTestEnvelopeFields(
	coursesJSON string,
) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"schema_version": json.RawMessage(`1`),
		"generation": json.RawMessage(
			`"` + publishedCourseListTestGeneration + `"`,
		),
		"limit":     json.RawMessage(`20`),
		"offset":    json.RawMessage(`0`),
		"cached_at": json.RawMessage(`"2026-09-22T00:00:00Z"`),
		"courses":   json.RawMessage(coursesJSON),
	}
}

// publishedCourseListTestEnvelope 返回结构完整的信封 JSON，课程部分由调用方给出。
func publishedCourseListTestEnvelope(coursesJSON string) string {
	return marshalPublishedCourseListTestEnvelope(
		publishedCourseListTestEnvelopeFields(coursesJSON),
	)
}

func marshalPublishedCourseListTestEnvelope(
	fields map[string]json.RawMessage,
) string {
	encoded, err := json.Marshal(fields)
	if err != nil {
		// 固定字段的序列化不会失败，失败说明测试自身写错了。
		panic(fmt.Sprintf("序列化测试信封失败：%v", err))
	}
	return string(encoded)
}

// corruptPublishedCourseListTestEnvelope 在结构完整的信封上破坏顶层字段。
func corruptPublishedCourseListTestEnvelope(
	mutate func(fields map[string]json.RawMessage),
) string {
	fields := publishedCourseListTestEnvelopeFields(
		`[` + publishedCourseListTestEntryJSON() + `]`,
	)
	mutate(fields)
	return marshalPublishedCourseListTestEnvelope(fields)
}

// corruptPublishedCourseListTestEntry 在结构完整的课程对象上破坏字段。
func corruptPublishedCourseListTestEntry(
	mutate func(entry map[string]json.RawMessage),
) string {
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(
		[]byte(publishedCourseListTestEntryJSON()),
		&entry,
	); err != nil {
		panic(fmt.Sprintf("解析测试课程对象失败：%v", err))
	}
	mutate(entry)

	encoded, err := json.Marshal([]map[string]json.RawMessage{entry})
	if err != nil {
		panic(fmt.Sprintf("序列化测试课程对象失败：%v", err))
	}
	return marshalPublishedCourseListTestEnvelope(
		publishedCourseListTestEnvelopeFields(string(encoded)),
	)
}

// seedPublishedCourseListGeneration 预置协调状态，让读取落在确定的代号上。
//
// 组件本身只写页面键，代号由首次读取选举产生，因此“命中”类用例必须先预置。
func seedPublishedCourseListGeneration(
	client *publishedCourseListRedisFake,
	generation string,
) {
	client.put(
		publishedCourseListGenerationKey(publishedCourseListTestNamespace),
		generation,
	)
}

func TestRedisPublishedCourseListCache_GenerationInitialization(t *testing.T) {
	t.Run("代号缺失时用一次 SET NX 初始化", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		lookup, err := cache.Lookup(
			context.Background(),
			publishedCourseListTestPage(),
		)
		if err != nil || lookup.Hit {
			t.Fatalf("首次读取应为未命中：hit=%t err=%v", lookup.Hit, err)
		}
		if !isPublishedCourseListTestGeneration(lookup.Generation) {
			t.Fatalf("未命中也要返回合法共享代号：%q", lookup.Generation)
		}

		calls := client.snapshot()
		if calls.setNX != 1 {
			t.Fatalf("单实例首次读取应只调用一次 SET NX，实际 %d 次", calls.setNX)
		}
		stored, exists := client.storedValue(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
		)
		if !exists || stored != lookup.Generation {
			t.Fatalf("Redis 中的胜者应与返回值一致：%q / %q", stored, lookup.Generation)
		}
	})

	t.Run("已存在合法代号时不写 SET NX", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.put(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
			publishedCourseListTestGeneration,
		)
		cache := newPublishedCourseListTestCache(t, client, nil)

		lookup, err := cache.Lookup(
			context.Background(),
			publishedCourseListTestPage(),
		)
		if err != nil || lookup.Generation != publishedCourseListTestGeneration {
			t.Fatalf("应沿用已有代号：generation=%q err=%v", lookup.Generation, err)
		}
		if calls := client.snapshot(); calls.setNX != 0 || calls.set != 0 {
			t.Fatalf("已有合法代号时不应写入：%+v", calls)
		}
	})

	t.Run("已存在非法代号时不可信且不覆盖", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.put(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
			// 长度正确但含分隔符冒号：代号不得带冒号，否则会伪造出新的键层级。
			strings.Repeat("A", publishedCourseListGenerationLength-1)+":",
		)
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		_, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("非法协调状态应返回稳定不可用：%v", err)
		}
		if calls := client.snapshot(); calls.setNX != 0 || calls.set != 0 {
			t.Fatalf("不得盲目覆盖非法协调状态：%+v", calls)
		}
		if available, unavailable := status.snapshot(); available != 0 || unavailable != 0 {
			t.Fatalf("Redis 命令本身成功，不应改变健康状态：%d/%d", available, unavailable)
		}
	})

	t.Run("多实例并发初始化选出唯一胜者", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()

		// 各实例都会提交自己的候选值，因此不能断言全局只发出一次 SET NX；
		// 只能断言胜者唯一，且所有实例最终都使用同一个 Redis 胜者。
		var mutex sync.Mutex
		var winners []string
		var losers []string
		client.setNXHook = func(key string, candidate string) (bool, error) {
			// 钩子不持锁调用，因此这里必须用原子的 putIfAbsent。
			if client.putIfAbsent(key, candidate) {
				mutex.Lock()
				winners = append(winners, candidate)
				mutex.Unlock()
				return true, nil
			}
			mutex.Lock()
			losers = append(losers, candidate)
			mutex.Unlock()
			return false, nil
		}

		const instances = 6
		generations := make([]string, instances)
		failures := make([]error, instances)
		start := make(chan struct{})
		var waitGroup sync.WaitGroup
		for index := 0; index < instances; index++ {
			waitGroup.Add(1)
			go func(index int) {
				defer waitGroup.Done()

				cache, err := NewRedisPublishedCourseListCache(
					client,
					publishedCourseListTestNamespace,
				)
				if err != nil {
					failures[index] = err
					return
				}
				<-start
				lookup, err := cache.Lookup(
					context.Background(),
					publishedCourseListTestPage(),
				)
				generations[index] = lookup.Generation
				failures[index] = err
			}(index)
		}
		close(start)
		waitGroup.Wait()

		mutex.Lock()
		won := append([]string(nil), winners...)
		lost := append([]string(nil), losers...)
		mutex.Unlock()

		if len(won) != 1 {
			t.Fatalf("只允许一个候选值的 SET NX 成功：%v", won)
		}
		winner, exists := client.storedValue(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
		)
		if !exists || winner != won[0] {
			t.Fatalf("Redis 中必须保存胜者：%q / %q", winner, won[0])
		}

		for index := 0; index < instances; index++ {
			if failures[index] != nil {
				t.Fatalf("实例 %d 应读到胜者而不是失败：%v", index, failures[index])
			}
			if generations[index] != winner {
				t.Fatalf(
					"实例 %d 必须返回同一个 Redis 胜者：%q / %q",
					index,
					generations[index],
					winner,
				)
			}
			for _, loser := range lost {
				if generations[index] == loser {
					t.Fatalf("实例 %d 仍在使用自己失败的候选值：%q", index, loser)
				}
			}
		}

		calls := client.snapshot()
		if calls.setNX > instances*publishedCourseListGenerationRounds {
			t.Fatalf("总尝试次数必须有界：%d 次", calls.setNX)
		}
		// 每实例每轮只读一次代号，外加一次页面读取：不存在忙等或额外探测。
		if calls.get > instances*(publishedCourseListGenerationRounds+1) {
			t.Fatalf("代号读取次数超出有界重试：%d 次", calls.get)
		}
		t.Logf(
			"胜者 %d 个、失败候选 %d 个、SET NX 共 %d 次",
			len(won),
			len(lost),
			calls.setNX,
		)
	})

	t.Run("竞争失败的实例改用胜者", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		winner := publishedCourseListTestOtherGeneration

		// 确定性构造竞争失败：另一实例先写入胜者，本实例的候选值必然落选。
		var mutex sync.Mutex
		var candidates []string
		client.setNXHook = func(key string, candidate string) (bool, error) {
			mutex.Lock()
			candidates = append(candidates, candidate)
			mutex.Unlock()

			client.put(key, winner)
			return false, nil
		}
		cache := newPublishedCourseListTestCache(t, client, nil)

		lookup, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if err != nil {
			t.Fatalf("竞争失败后应读到胜者：%v", err)
		}
		if lookup.Generation != winner {
			t.Fatalf("必须改用 Redis 胜者：%q / %q", lookup.Generation, winner)
		}

		mutex.Lock()
		submitted := append([]string(nil), candidates...)
		mutex.Unlock()
		if len(submitted) == 0 {
			t.Fatal("应提交过自己的候选值")
		}
		for _, candidate := range submitted {
			if candidate == winner {
				t.Fatalf("候选值不得与胜者相同：%q", candidate)
			}
			if lookup.Generation == candidate {
				t.Fatalf("实例不得继续使用自己失败的候选值：%q", candidate)
			}
		}
		if calls := client.snapshot(); calls.setNX != 1 {
			t.Fatalf("读到胜者后不应再次竞争：%d 次", calls.setNX)
		}
	})

	t.Run("竞争持续失败时有界退出", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		// SET NX 永远失败且没人写入胜者：模拟代号被反复删除。
		client.setNXHook = func(_ string, _ string) (bool, error) {
			return false, nil
		}
		cache := newPublishedCourseListTestCache(t, client, nil)

		_, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("持续竞争应返回稳定不可用：%v", err)
		}
		calls := client.snapshot()
		if calls.setNX != publishedCourseListGenerationRounds {
			t.Fatalf(
				"应恰好尝试 %d 轮，实际 %d 轮",
				publishedCourseListGenerationRounds,
				calls.setNX,
			)
		}
		if calls.get != publishedCourseListGenerationRounds {
			t.Fatalf("每轮只应读取一次代号，实际 %d 次", calls.get)
		}
	})

	t.Run("随机源失败不写空代号也不标记 Redis 不可用", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		cache.random = failingPublishedCourseListRandom{}

		_, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("随机源失败应返回稳定不可用：%v", err)
		}
		if calls := client.snapshot(); calls.setNX != 0 || calls.set != 0 {
			t.Fatalf("随机源失败时不得写入任何键：%+v", calls)
		}
		if available, unavailable := status.snapshot(); available != 0 || unavailable != 0 {
			t.Fatalf("随机源失败不是 Redis 故障：%d/%d", available, unavailable)
		}
	})

	t.Run("失效时随机源失败同样不写空代号", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.put(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
			publishedCourseListTestGeneration,
		)
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		cache.random = failingPublishedCourseListRandom{}

		err := cache.Invalidate(context.Background())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("随机源失败应返回稳定不可用：%v", err)
		}
		stored, _ := client.storedValue(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
		)
		if stored != publishedCourseListTestGeneration {
			t.Fatalf("不得写入空代号覆盖合法协调状态：%q", stored)
		}
		if available, unavailable := status.snapshot(); available != 0 || unavailable != 0 {
			t.Fatalf("随机源失败不应改变健康状态：%d/%d", available, unavailable)
		}
	})
}

// failingPublishedCourseListRandom 模拟随机源读取失败。
type failingPublishedCourseListRandom struct{}

func (failingPublishedCourseListRandom) Read(_ []byte) (int, error) {
	return 0, errors.New("随机源不可用")
}

// isPublishedCourseListTestGeneration 判断代号是否满足对外约定。
func isPublishedCourseListTestGeneration(generation string) bool {
	return validatePublishedCourseListGeneration(generation) == nil
}

func TestRedisPublishedCourseListCache_Lookup(t *testing.T) {
	t.Run("页面不存在时返回带代号的未命中", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.put(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
			publishedCourseListTestGeneration,
		)
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		lookup, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if err != nil || lookup.Hit {
			t.Fatalf("页面不存在应视为未命中：hit=%t err=%v", lookup.Hit, err)
		}
		if lookup.Generation != publishedCourseListTestGeneration {
			t.Fatalf("未命中必须返回当时的代号：%q", lookup.Generation)
		}
		if len(lookup.Courses) != 0 {
			t.Fatalf("未命中不应带课程：%v", lookup.Courses)
		}
		if available, _ := status.snapshot(); available == 0 {
			t.Fatal("redis.Nil 是正常未命中，应标记可用")
		}
	})

	t.Run("命中非空页", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		// Store 只写页面键，读取必须落在预置的同一代上才算真命中。
		seedPublishedCourseListGeneration(client, publishedCourseListTestGeneration)
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		courses := publishedCourseListTestCourses()

		if err := cache.Store(
			context.Background(),
			publishedCourseListTestPage(),
			publishedCourseListTestGeneration,
			courses,
		); err != nil {
			t.Fatalf("写入页面失败：%v", err)
		}
		lookup, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if err != nil || !lookup.Hit {
			t.Fatalf("应命中已写入页面：hit=%t err=%v", lookup.Hit, err)
		}
		requirePublishedCourseListCourses(t, lookup.Courses, courses)
	})

	t.Run("命中的空页与未命中不同", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		seedPublishedCourseListGeneration(client, publishedCourseListTestGeneration)
		cache := newPublishedCourseListTestCache(t, client, nil)

		if err := cache.Store(
			context.Background(),
			publishedCourseListTestPage(),
			publishedCourseListTestGeneration,
			nil,
		); err != nil {
			t.Fatalf("写入空页失败：%v", err)
		}
		lookup, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if err != nil || !lookup.Hit {
			t.Fatalf("空页必须可命中：hit=%t err=%v", lookup.Hit, err)
		}
		if lookup.Courses == nil || len(lookup.Courses) != 0 {
			t.Fatalf("空页应是长度 0 的非 nil 列表：%#v", lookup.Courses)
		}
	})

	t.Run("不同分页互不命中", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		seedPublishedCourseListGeneration(client, publishedCourseListTestGeneration)
		cache := newPublishedCourseListTestCache(t, client, nil)
		firstPage := PublishedCourseListPage{Limit: 20, Offset: 0}
		secondPage := PublishedCourseListPage{Limit: 20, Offset: 20}
		thirdPage := PublishedCourseListPage{Limit: 50, Offset: 0}

		if err := cache.Store(
			context.Background(),
			firstPage,
			publishedCourseListTestGeneration,
			publishedCourseListTestCourses(),
		); err != nil {
			t.Fatalf("写入第一页失败：%v", err)
		}
		// 先证明第一页确实命中，否则“其余分页不命中”是空证明。
		hit, err := cache.Lookup(context.Background(), firstPage)
		if err != nil || !hit.Hit {
			t.Fatalf("第一页应命中：hit=%t err=%v", hit.Hit, err)
		}

		for _, page := range []PublishedCourseListPage{secondPage, thirdPage} {
			lookup, err := cache.Lookup(context.Background(), page)
			if err != nil || lookup.Hit {
				t.Fatalf("分页 %+v 不应命中第一页：hit=%t err=%v", page, lookup.Hit, err)
			}
		}
	})

	t.Run("损坏值与元数据不匹配按未命中处理", func(t *testing.T) {
		page := publishedCourseListTestPage()
		cases := []struct {
			name string

			value string
		}{
			{name: "JSON 损坏", value: "{不是合法 JSON"},
			{name: "JSON 是数组而不是对象", value: `["published"]`},
			{name: "courses 为 null", value: publishedCourseListTestEnvelope("null")},
			{name: "courses 为对象而不是数组", value: publishedCourseListTestEnvelope(`{}`)},
			{name: "courses 为字符串", value: publishedCourseListTestEnvelope(`"[]"`)},
			{name: "courses 元素不是对象", value: publishedCourseListTestEnvelope(`["course-1"]`)},
			{
				name: "schema 版本不匹配",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						fields["schema_version"] = json.RawMessage(`2`)
					},
				),
			},
			{
				name: "代号不匹配",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						fields["generation"] = json.RawMessage(
							`"` + publishedCourseListTestOtherGeneration + `"`,
						)
					},
				),
			},
			{
				name: "分页不匹配",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						fields["limit"] = json.RawMessage(`50`)
					},
				),
			},
			{
				name: "首页缺少 offset",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						delete(fields, "offset")
					},
				),
			},
			{
				name: "缺少 courses 字段",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						delete(fields, "courses")
					},
				),
			},
			{
				name: "缺少 cached_at",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						delete(fields, "cached_at")
					},
				),
			},
			{
				name: "cached_at 为零值",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						fields["cached_at"] = json.RawMessage(`"0001-01-01T00:00:00Z"`)
					},
				),
			},
			{
				name: "缺少 schema_version",
				value: corruptPublishedCourseListTestEnvelope(
					func(fields map[string]json.RawMessage) {
						delete(fields, "schema_version")
					},
				),
			},
			{
				name: "课程对象缺少 id",
				value: corruptPublishedCourseListTestEntry(
					func(entry map[string]json.RawMessage) {
						delete(entry, "id")
					},
				),
			},
			{
				name: "课程对象缺少可空字段 description",
				value: corruptPublishedCourseListTestEntry(
					func(entry map[string]json.RawMessage) {
						delete(entry, "description")
					},
				),
			},
			{
				name: "课程对象缺少可空字段 capacity",
				value: corruptPublishedCourseListTestEntry(
					func(entry map[string]json.RawMessage) {
						delete(entry, "capacity")
					},
				),
			},
			{
				name: "课程对象缺少 status",
				value: corruptPublishedCourseListTestEntry(
					func(entry map[string]json.RawMessage) {
						delete(entry, "status")
					},
				),
			},
			{
				name: "含非已发布课程",
				value: corruptPublishedCourseListTestEntry(
					func(entry map[string]json.RawMessage) {
						entry["status"] = json.RawMessage(`"draft"`)
					},
				),
			},
		}

		for _, test := range cases {
			test := test
			t.Run(test.name, func(t *testing.T) {
				client := newPublishedCourseListRedisFake()
				seedPublishedCourseListGeneration(
					client,
					publishedCourseListTestGeneration,
				)
				status := &publishedCourseListStatusFake{}
				cache := newPublishedCourseListTestCache(t, client, status)
				client.put(
					publishedCourseListPageKey(
						publishedCourseListTestNamespace,
						publishedCourseListTestGeneration,
						page,
					),
					test.value,
				)

				lookup, err := cache.Lookup(context.Background(), page)
				if err != nil {
					t.Fatalf("损坏值必须是未命中而不是 Redis 故障：%v", err)
				}
				if lookup.Hit {
					t.Fatal("损坏值不得命中")
				}
				if lookup.Generation != publishedCourseListTestGeneration {
					t.Fatalf("未命中仍要返回代号：%q", lookup.Generation)
				}
				if _, unavailable := status.snapshot(); unavailable != 0 {
					t.Fatal("损坏值不代表 Redis 不可用")
				}

				// 回源后直接覆盖即可修复该页。
				if err := cache.Store(
					context.Background(),
					page,
					lookup.Generation,
					publishedCourseListTestCourses(),
				); err != nil {
					t.Fatalf("覆盖损坏值失败：%v", err)
				}
				repaired, err := cache.Lookup(context.Background(), page)
				if err != nil || !repaired.Hit {
					t.Fatalf("覆盖后应能命中：hit=%t err=%v", repaired.Hit, err)
				}
			})
		}
	})

	t.Run("Redis 命令失败返回稳定错误", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.put(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
			publishedCourseListTestGeneration,
		)
		client.getErrors[publishedCourseListPageKey(
			publishedCourseListTestNamespace,
			publishedCourseListTestGeneration,
			publishedCourseListTestPage(),
		)] = errors.New("dial tcp 127.0.0.1:6379: connection refused")
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		lookup, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("Redis 命令失败应返回稳定错误：%v", err)
		}
		if strings.Contains(err.Error(), "127.0.0.1") ||
			strings.Contains(err.Error(), "6379") {
			t.Fatalf("稳定错误不得带底层连接文本：%v", err)
		}
		if lookup.Generation != "" || lookup.Hit || lookup.Courses != nil {
			t.Fatalf("Redis 不可用时应是零值结果：%+v", lookup)
		}
		if _, unavailable := status.snapshot(); unavailable == 0 {
			t.Fatal("Redis 命令失败应标记不可用")
		}
	})

	t.Run("代号读取失败同样返回稳定错误", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.getErrors[publishedCourseListGenerationKey(
			publishedCourseListTestNamespace,
		)] = errors.New("redis: connection pool timeout")
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		_, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("代号读取失败应返回稳定错误：%v", err)
		}
		if _, unavailable := status.snapshot(); unavailable == 0 {
			t.Fatal("Redis 命令失败应标记不可用")
		}
	})

	t.Run("上下文取消返回原错误且不改变健康状态", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		lookup, err := cache.Lookup(ctx, publishedCourseListTestPage())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("应返回调用方上下文错误：%v", err)
		}
		if lookup.Generation != "" || lookup.Hit || lookup.Courses != nil {
			t.Fatalf("取消时应是零值结果：%+v", lookup)
		}
		if available, unavailable := status.snapshot(); available != 0 || unavailable != 0 {
			t.Fatalf("上下文取消不应改变健康状态：%d/%d", available, unavailable)
		}
	})
}

func TestRedisPublishedCourseListCache_Store(t *testing.T) {
	t.Run("只写入传入代号且不重读当前代号", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.put(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
			publishedCourseListTestOtherGeneration,
		)
		cache := newPublishedCourseListTestCache(t, client, nil)

		if err := cache.Store(
			context.Background(),
			publishedCourseListTestPage(),
			publishedCourseListTestGeneration,
			publishedCourseListTestCourses(),
		); err != nil {
			t.Fatalf("写入失败：%v", err)
		}

		wantKey := publishedCourseListPageKey(
			publishedCourseListTestNamespace,
			publishedCourseListTestGeneration,
			publishedCourseListTestPage(),
		)
		if _, exists := client.storedValue(wantKey); !exists {
			t.Fatalf("应写入传入代号对应的页面键：%s", wantKey)
		}
		if client.countGetKey(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
		) != 0 {
			t.Fatal("Store 不得在写入前重新读取当前代号")
		}
	})

	t.Run("同批回填的页面在 25 到 30 秒内分散过期", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		cache := newPublishedCourseListTestCache(t, client, nil)

		expirations := make(map[time.Duration]bool)
		for offset := range 32 {
			page := PublishedCourseListPage{Limit: 20, Offset: offset * 20}
			if err := cache.Store(t.Context(), page, publishedCourseListTestGeneration, publishedCourseListTestCourses()); err != nil {
				t.Fatalf("写入失败：%v", err)
			}
			expiration, exists := client.storedExpiration(publishedCourseListPageKey(
				publishedCourseListTestNamespace, publishedCourseListTestGeneration, page,
			))
			if !exists || expiration < 25*time.Second || expiration > 30*time.Second {
				t.Fatalf("分页 %d 的 TTL 不在 25 至 30 秒之间：%s", offset, expiration)
			}
			expirations[expiration] = true
		}

		if len(expirations) < 2 {
			t.Fatal("同批页面应使用不同的过期时间")
		}
		t.Logf("32 个分页获得了 %d 个不同的 TTL", len(expirations))
	})

	t.Run("受控短 TTL 到期后重新未命中", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		seedPublishedCourseListGeneration(client, publishedCourseListTestGeneration)
		cache := newPublishedCourseListTestCache(t, client, nil)
		// 受控构造：只替换 TTL，避免测试等待 30 秒。
		cache.ttl = 20 * time.Millisecond

		if err := cache.Store(
			context.Background(),
			publishedCourseListTestPage(),
			publishedCourseListTestGeneration,
			publishedCourseListTestCourses(),
		); err != nil {
			t.Fatalf("写入失败：%v", err)
		}
		if lookup, err := cache.Lookup(
			context.Background(),
			publishedCourseListTestPage(),
		); err != nil || !lookup.Hit {
			t.Fatalf("未过期前应命中：hit=%t err=%v", lookup.Hit, err)
		}

		time.Sleep(60 * time.Millisecond)
		lookup, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if err != nil || lookup.Hit {
			t.Fatalf("过期后应重新未命中：hit=%t err=%v", lookup.Hit, err)
		}
	})

	t.Run("非已发布课程被拒绝且零写入", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		cache := newPublishedCourseListTestCache(t, client, nil)
		courses := publishedCourseListTestCourses()
		courses[1].Status = "draft"

		err := cache.Store(
			context.Background(),
			publishedCourseListTestPage(),
			publishedCourseListTestGeneration,
			courses,
		)
		if !errors.Is(err, ErrPublishedCourseListCacheValueInvalid) {
			t.Fatalf("非已发布课程应被拒绝：%v", err)
		}
		if calls := client.snapshot(); calls.set != 0 || calls.get != 0 {
			t.Fatalf("值校验失败时不得访问 Redis：%+v", calls)
		}
	})

	t.Run("写入失败返回稳定错误", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.setErr = errors.New("redis: write timeout")
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		err := cache.Store(
			context.Background(),
			publishedCourseListTestPage(),
			publishedCourseListTestGeneration,
			publishedCourseListTestCourses(),
		)
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("写入失败应返回稳定错误：%v", err)
		}
		if _, unavailable := status.snapshot(); unavailable == 0 {
			t.Fatal("写入失败应标记不可用")
		}
	})
}

func TestRedisPublishedCourseListCache_Invalidate(t *testing.T) {
	t.Run("只切换代号且不枚举删除", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.put(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
			publishedCourseListTestGeneration,
		)
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		if err := cache.Invalidate(context.Background()); err != nil {
			t.Fatalf("失效失败：%v", err)
		}

		generation, exists := client.storedValue(
			publishedCourseListGenerationKey(publishedCourseListTestNamespace),
		)
		if !exists || generation == publishedCourseListTestGeneration {
			t.Fatalf("失效必须切换到新的随机代号：%q", generation)
		}
		if !isPublishedCourseListTestGeneration(generation) {
			t.Fatalf("新代号格式不合法：%q", generation)
		}
		if calls := client.snapshot(); len(calls.forbidden) != 0 {
			t.Fatalf("失效不得枚举或批量删除：%v", calls.forbidden)
		}
		if available, _ := status.snapshot(); available == 0 {
			t.Fatal("失效成功应标记可用")
		}
	})

	t.Run("失效后旧页仍存在但不被读到", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		page := publishedCourseListTestPage()
		cache := newPublishedCourseListTestCache(t, client, nil)

		if err := cache.Store(
			context.Background(),
			page,
			publishedCourseListTestGeneration,
			publishedCourseListTestCourses(),
		); err != nil {
			t.Fatalf("写入旧页失败：%v", err)
		}
		if err := cache.Invalidate(context.Background()); err != nil {
			t.Fatalf("失效失败：%v", err)
		}

		lookup, err := cache.Lookup(context.Background(), page)
		if err != nil || lookup.Hit {
			t.Fatalf("失效后不得命中旧代页面：hit=%t err=%v", lookup.Hit, err)
		}
		if lookup.Generation == publishedCourseListTestGeneration {
			t.Fatal("失效后必须读到新代号")
		}
		if _, exists := client.storedValue(
			publishedCourseListPageKey(
				publishedCourseListTestNamespace,
				publishedCourseListTestGeneration,
				page,
			),
		); !exists {
			t.Fatal("旧页应仍在 Redis 中，等待 TTL 自然回收")
		}
	})

	t.Run("失效失败返回稳定错误", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		client.setErr = errors.New("redis: command timeout")
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)

		err := cache.Invalidate(context.Background())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("失效失败应返回稳定错误：%v", err)
		}
		if _, unavailable := status.snapshot(); unavailable == 0 {
			t.Fatal("失效失败应标记不可用")
		}
	})
}

func TestRedisPublishedCourseListCache_StaleWriterIsolation(t *testing.T) {
	client := newPublishedCourseListRedisFake()
	page := publishedCourseListTestPage()
	cache := newPublishedCourseListTestCache(t, client, nil)

	// 读方先拿到旧代号并开始回源查询。
	stale, err := cache.Lookup(context.Background(), page)
	if err != nil || stale.Hit {
		t.Fatalf("初始应为未命中：hit=%t err=%v", stale.Hit, err)
	}

	// 写方完成数据库更新后切换代号。
	if err := cache.Invalidate(context.Background()); err != nil {
		t.Fatalf("失效失败：%v", err)
	}

	// 读方的旧快照晚到：只能写回旧代键。
	if err := cache.Store(
		context.Background(),
		page,
		stale.Generation,
		publishedCourseListTestCourses(),
	); err != nil {
		t.Fatalf("旧代回填失败：%v", err)
	}

	fresh, err := cache.Lookup(context.Background(), page)
	if err != nil {
		t.Fatalf("新一代读取失败：%v", err)
	}
	if fresh.Generation == stale.Generation {
		t.Fatal("失效后应读取新代号")
	}
	if fresh.Hit {
		t.Fatal("新一代缓存不得命中旧代回填的数据")
	}
	if _, exists := client.storedValue(
		publishedCourseListPageKey(
			publishedCourseListTestNamespace,
			stale.Generation,
			page,
		),
	); !exists {
		t.Fatal("旧快照应落在旧代号键上")
	}
}

func TestRedisPublishedCourseListCache_HealthRecovery(t *testing.T) {
	client := newPublishedCourseListRedisFake()
	client.put(
		publishedCourseListGenerationKey(publishedCourseListTestNamespace),
		publishedCourseListTestGeneration,
	)
	status := &publishedCourseListStatusFake{}
	cache := newPublishedCourseListTestCache(t, client, status)

	client.getErrors[publishedCourseListPageKey(
		publishedCourseListTestNamespace,
		publishedCourseListTestGeneration,
		publishedCourseListTestPage(),
	)] = errors.New("redis: connection reset by peer")

	if _, err := cache.Lookup(
		context.Background(),
		publishedCourseListTestPage(),
	); !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
		t.Fatalf("首次失败应返回稳定错误：%v", err)
	}
	if _, unavailable := status.snapshot(); unavailable == 0 {
		t.Fatal("首次失败应标记不可用")
	}

	delete(
		client.getErrors,
		publishedCourseListPageKey(
			publishedCourseListTestNamespace,
			publishedCourseListTestGeneration,
			publishedCourseListTestPage(),
		),
	)
	before, _ := status.snapshot()
	if _, err := cache.Lookup(
		context.Background(),
		publishedCourseListTestPage(),
	); err != nil {
		t.Fatalf("恢复后不应再报错：%v", err)
	}
	after, _ := status.snapshot()
	if after <= before {
		t.Fatal("后续成功应恢复可用状态")
	}
}

func TestRedisPublishedCourseListCache_ContextErrorClassification(t *testing.T) {
	t.Run("调用方上下文已取消返回原错误且不访问 Redis", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		lookup, err := cache.Lookup(ctx, publishedCourseListTestPage())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("应返回调用方上下文错误：%v", err)
		}
		if lookup.Generation != "" || lookup.Hit || lookup.Courses != nil {
			t.Fatalf("取消时应是零值结果：%+v", lookup)
		}
		if calls := client.snapshot(); calls.get+calls.set+calls.setNX != 0 {
			t.Fatalf("调用方上下文已结束时不得访问 Redis：%+v", calls)
		}
		if available, unavailable := status.snapshot(); available != 0 || unavailable != 0 {
			t.Fatalf("调用方取消不应改变健康状态：%d/%d", available, unavailable)
		}
	})

	t.Run("调用方上下文已过期返回原错误且不访问 Redis", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		ctx, cancel := context.WithDeadline(
			context.Background(),
			time.Now().Add(-time.Second),
		)
		defer cancel()

		lookup, err := cache.Lookup(ctx, publishedCourseListTestPage())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("应返回调用方超时错误：%v", err)
		}
		if lookup.Generation != "" || lookup.Hit || lookup.Courses != nil {
			t.Fatalf("超时时应是零值结果：%+v", lookup)
		}
		if calls := client.snapshot(); calls.get+calls.set+calls.setNX != 0 {
			t.Fatalf("调用方上下文已结束时不得访问 Redis：%+v", calls)
		}
		if available, unavailable := status.snapshot(); available != 0 || unavailable != 0 {
			t.Fatalf("调用方超时不应改变健康状态：%d/%d", available, unavailable)
		}
	})

	t.Run("调用方有效时代理取消属于依赖故障", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		seedPublishedCourseListGeneration(client, publishedCourseListTestGeneration)
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		// 调用方上下文仍然有效，取消只可能来自 Redis 客户端内部。
		client.getErrors[publishedCourseListPageKey(
			publishedCourseListTestNamespace,
			publishedCourseListTestGeneration,
			publishedCourseListTestPage(),
		)] = context.Canceled

		_, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("代理取消应折叠成稳定不可用：%v", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Fatalf("不得把依赖取消当成调用方取消：%v", err)
		}
		if _, unavailable := status.snapshot(); unavailable == 0 {
			t.Fatal("依赖取消应标记 Redis 不可用")
		}
	})

	t.Run("调用方有效时代理超时属于依赖故障", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		seedPublishedCourseListGeneration(client, publishedCourseListTestGeneration)
		status := &publishedCourseListStatusFake{}
		cache := newPublishedCourseListTestCache(t, client, status)
		// 包装后的超时同样只能归因于依赖：判定只允许看 ctx.Err()。
		client.getErrors[publishedCourseListPageKey(
			publishedCourseListTestNamespace,
			publishedCourseListTestGeneration,
			publishedCourseListTestPage(),
		)] = fmt.Errorf(
			"redis: 命令超时（10.0.0.5:6379）：%w",
			context.DeadlineExceeded,
		)

		_, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("代理超时应折叠成稳定不可用：%v", err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("不得把依赖超时当成调用方超时：%v", err)
		}
		if strings.Contains(err.Error(), "10.0.0.5") ||
			strings.Contains(err.Error(), "6379") {
			t.Fatalf("稳定错误不得带底层连接文本：%v", err)
		}
		if _, unavailable := status.snapshot(); unavailable == 0 {
			t.Fatal("依赖超时应标记 Redis 不可用")
		}
	})
}

func TestRedisPublishedCourseListCache_ConcurrentAccess(t *testing.T) {
	client := newPublishedCourseListRedisFake()
	status := &publishedCourseListStatusFake{}
	cache := newPublishedCourseListTestCache(t, client, status)
	page := publishedCourseListTestPage()

	var waitGroup sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		waitGroup.Add(1)
		go func(worker int) {
			defer waitGroup.Done()
			for round := 0; round < 12; round++ {
				switch round % 3 {
				case 0:
					_, _ = cache.Lookup(context.Background(), page)
				case 1:
					_ = cache.Store(
						context.Background(),
						page,
						publishedCourseListTestGeneration,
						publishedCourseListTestCourses(),
					)
				case 2:
					_ = cache.Invalidate(context.Background())
				}
			}
		}(worker)
	}
	waitGroup.Wait()

	// 并发结束后仍要能用：代号必须是合法值。
	generation, exists := client.storedValue(
		publishedCourseListGenerationKey(publishedCourseListTestNamespace),
	)
	if !exists || !isPublishedCourseListTestGeneration(generation) {
		t.Fatalf("并发后协调状态必须合法：%q", generation)
	}
}

// requirePublishedCourseListCourses 逐字段比对课程列表。
func requirePublishedCourseListCourses(
	t *testing.T,
	got []model.Course,
	want []model.Course,
) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("课程数量不一致：%d / %d", len(got), len(want))
	}
	for index := range want {
		if got[index].ID != want[index].ID ||
			got[index].TeacherID != want[index].TeacherID ||
			got[index].Title != want[index].Title ||
			got[index].Status != want[index].Status {
			t.Fatalf("课程 %d 基本字段不一致：%+v", index, got[index])
		}
		if !equalPublishedCourseListString(got[index].Description, want[index].Description) {
			t.Fatalf("课程 %d 描述不一致：%+v", index, got[index].Description)
		}
		if !equalPublishedCourseListInt(got[index].Capacity, want[index].Capacity) {
			t.Fatalf("课程 %d 容量不一致：%+v", index, got[index].Capacity)
		}
		if !got[index].CreatedAt.Equal(want[index].CreatedAt) ||
			!got[index].UpdatedAt.Equal(want[index].UpdatedAt) {
			t.Fatalf("课程 %d 时间不一致：%+v", index, got[index])
		}
	}
}

func equalPublishedCourseListString(left *string, right *string) bool {
	switch {
	case left == nil && right == nil:
		return true
	case left == nil || right == nil:
		return false
	default:
		return *left == *right
	}
}

func equalPublishedCourseListInt(left *int, right *int) bool {
	switch {
	case left == nil && right == nil:
		return true
	case left == nil || right == nil:
		return false
	default:
		return *left == *right
	}
}
