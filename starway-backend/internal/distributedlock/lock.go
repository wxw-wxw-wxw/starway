// Package distributedlock 提供基于 Redis 的租约锁原语。
//
// 它只为同一资源提供跨 Go 实例的互斥租约，并保证只有当前持有者才能续租或释放。
// 本包不启动任何定时器、不维护进程内锁表、不负责创建或关闭 Redis 客户端，也不把
// Redis 锁当成业务正确性的唯一保证：调用方仍必须让数据库约束与锁共同成立。
package distributedlock

import (
	"errors"  // 定义稳定错误。
	"fmt"     // 实现安全的格式化行为。
	"io"      // 输出固定占位文本。
	"strings" // 校验命名空间与资源名。
	"time"    // 定义租期常量与上下界。
)

const (
	// DefaultNamespace 是分布式锁的默认键前缀，与 G8 冻结设计一致。
	DefaultNamespace = "starway:g8:locks:v1"

	// DefaultLeaseTTL 是默认租期：覆盖孤儿清理单轮的预期耗时，同时让崩溃实例
	// 的锁最迟在两分钟后自动失效。
	DefaultLeaseTTL = 2 * time.Minute

	// DefaultRenewInterval 是默认续租间隔，只供上层调度使用：
	// 本包不启动定时器，不按任何周期调用续租。
	DefaultRenewInterval = 30 * time.Second

	// lockOwnerBytes 是每次获取从随机源读取的字节数。
	lockOwnerBytes = 32

	// maxLockNameBytes 是命名空间与资源名各自允许的最大字节数。
	maxLockNameBytes = 128

	// maxLockKeyBytes 是完整锁键允许的最大字节数。
	maxLockKeyBytes = 257

	// minLockTTL 与 maxLockTTL 是租期的闭区间下界与上界。
	minLockTTL = time.Millisecond

	maxLockTTL = 24 * time.Hour
)

// ErrInvalidLockConfig 表示锁的配置或调用参数非法：接收者、上下文、命名空间、
// 资源名或租期不满足契约。参数错误一定发生在访问随机源与 Redis 之前。
var ErrInvalidLockConfig = errors.New("invalid distributed lock configuration")

// ErrLockUnavailable 表示结果不确定：Redis 命令失败、脚本协议非法或随机源故障。
// 它绝不代表“已经拿到锁”，也绝不携带底层错误内容。
var ErrLockUnavailable = errors.New("distributed lock unavailable")

// AcquireResult 是一次获取尝试的结果。
//
// 不变量：成功时 Acquired=true、Lease 非空、error=nil；正常竞争失败时
// Acquired=false、Lease 为空、error=nil；任何不确定或失败结果都不携带可用租约。
type AcquireResult struct {
	Acquired bool

	Lease *Lease
}

// Format 实现格式化接口：结果只输出是否持有，租约内容一律不输出。
func (r AcquireResult) Format(state fmt.State, verb rune) {

	if r.Acquired {
		io.WriteString(state, "distributedlock.AcquireResult{Acquired:true, Lease:hidden}")

		return
	}

	io.WriteString(state, "distributedlock.AcquireResult{Acquired:false}")
}

// RedisLeaseLock 是租约锁组件：字段全部不导出，命名空间与执行器都不参与对外文本。
type RedisLeaseLock struct {
	executor RedisLockExecutor

	namespace string

	status RedisStatusReporter

	// random 是持有者标识的随机源：生产固定为 crypto/rand.Reader，
	// 只在构造时赋值，运行期只读。
	random io.Reader
}

// Lease 是一次成功获取产生的租约。续租、释放和受保护的写入都校验持有者。
// 字段不导出：锁键、持有者标识与执行器都不随格式化或序列化输出。
type Lease struct {
	executor RedisLockExecutor

	status RedisStatusReporter

	lockKey string

	owner string
}

// Format 实现格式化接口：不区分动词，一律输出固定占位文本。
//
// 接收者必须是值类型。反射打印结构体值时会逐字段输出，且不会调用不导出字段自身的
// 格式化方法（fmt 对这类字段取不到接口），所以只给字段套一层安全类型拦不住
// “按值打印整个租约”。值接收者的方法同时属于指针方法集，因此租约值与租约指针
// 都被覆盖；若改成指针接收者，值形态会退回逐字段打印，直接泄露锁键与持有者标识。
func (l Lease) Format(state fmt.State, verb rune) {

	io.WriteString(state, "distributedlock.Lease{hidden}")
}

// NewRedisLeaseLock 构造租约锁组件。
//
// 构造函数不连接 Redis、不执行 PING、不影响健康状态，也不读取随机源：
// 命名空间非法或执行器为空时返回 ErrInvalidLockConfig。
// 健康上报可选，*health.RedisHealth 可直接传入；为 nil 时组件不做任何上报。
func NewRedisLeaseLock(
	executor RedisLockExecutor,
	namespace string,
	status ...RedisStatusReporter,
) (*RedisLeaseLock, error) {

	if executor == nil {
		return nil, ErrInvalidLockConfig
	}

	if err := validateLockName(namespace); err != nil {
		return nil, err
	}

	var reporter RedisStatusReporter

	if len(status) > 0 {
		reporter = status[0]
	}

	return &RedisLeaseLock{
		executor:  executor,
		namespace: namespace,
		status:    reporter,
		random:    defaultLockRandom,
	}, nil
}

// usable 判断组件是否可用：nil 接收者与零值接收者都必须安全拒绝，而不是 panic。
func (l *RedisLeaseLock) usable() bool {

	return l != nil && l.executor != nil
}

// usable 判断租约是否可用：nil 租约与零值租约都必须安全拒绝，而不是 panic。
func (l *Lease) usable() bool {

	return l != nil && l.executor != nil
}

// validateLockName 校验命名空间或资源名。
//
// 校验不做静默改写：去空白后与原值不一致即视为非法，避免同一个逻辑资源因为
// 首尾空白被折叠成同一把锁。只接受 ASCII 字母、数字、冒号、下划线和连字符，
// 因此空格、控制字符、斜杠、反斜杠、通配符与非 ASCII 字符都会被拒绝。
func validateLockName(name string) error {

	if name == "" {
		return ErrInvalidLockConfig
	}

	if strings.TrimSpace(name) != name {
		return ErrInvalidLockConfig
	}

	if len(name) > maxLockNameBytes {
		return ErrInvalidLockConfig
	}

	for index := 0; index < len(name); index++ {
		if !isLockNameByte(name[index]) {
			return ErrInvalidLockConfig
		}
	}

	return nil
}

// isLockNameByte 判断单个字节是否属于允许的字符集。
func isLockNameByte(char byte) bool {

	switch {
	case char >= 'a' && char <= 'z':
		return true
	case char >= 'A' && char <= 'Z':
		return true
	case char >= '0' && char <= '9':
		return true
	case char == ':' || char == '_' || char == '-':
		return true
	default:
		return false
	}
}

// validateLockTTL 校验租期闭区间：至少 1 毫秒，不超过 24 小时。
func validateLockTTL(ttl time.Duration) error {

	if ttl < minLockTTL || ttl > maxLockTTL {
		return ErrInvalidLockConfig
	}

	return nil
}

// validateLockKey 校验完整锁键长度：命名空间与资源名各自受限时通常不会触发，
// 这里作为防御性检查保留，避免将来放宽单段上限后出现超长键。
func validateLockKey(key string) error {

	if len(key) > maxLockKeyBytes {
		return ErrInvalidLockConfig
	}

	return nil
}
