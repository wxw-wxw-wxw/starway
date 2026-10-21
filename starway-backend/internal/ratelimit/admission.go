package ratelimit

import (
	"context"       // 传递请求取消与超时。
	"crypto/hmac"   // 计算主体摘要，桶键里不出现用户名、IP 与会话编号原文。
	"crypto/sha256" // 摘要使用的哈希算法。
	"encoding/hex"  // 摘要以固定长度小写十六进制进入桶键。
	"errors"        // 定义超额哨兵并保持不可用语义。
	"fmt"           // 拼装不含敏感值的错误文本。
	"io"            // 长度前缀字段的写入目标。
	"strconv"       // 把字段长度写成十进制前缀。
	"strings"       // 按登录语义去掉用户名首尾空白。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 直接消费配置层校验过的限流配置。
)

// 桶键前缀与固定键。
//
// 作用域写进键名而不是靠调用参数区分：登录 IP 与刷新 IP 共用同一个键会让两个
// 入口互相消耗对方的额度，这是最难在评审里看出来的额度泄漏。
const (
	bucketKeyLoginPrincipal = "login:principal:"
	bucketKeyLoginIP        = "login:ip:"
	bucketKeyRegisterIP     = "register:ip:"
	bucketKeyRefreshSession = "refresh:session:"
	bucketKeyRefreshIP      = "refresh:ip:"
	bucketKeyAIUser         = "ai:user:"
	bucketKeyAIGlobal       = "ai:global"
)

const (
	// subjectDomainSeparator 是摘要载荷的固定域分隔。
	//
	// 同一个密钥（生产环境是 JWT_SECRET）还可能用于别的用途；带域分隔的载荷让
	// 限流主体摘要不会与任何其他用途的摘要相同，两者不能互相替换。
	subjectDomainSeparator = "starway-ratelimit-subject:v1"

	// subjectKeyMinLength 是准入密钥的长度下限，与令牌管理器的密钥要求一致：
	// 更短的密钥可以被离线枚举，摘要一旦被还原，桶键就等于直接暴露主体。
	subjectKeyMinLength = 32

	// admissionCost 是每个受限入口的固定代价：一次请求恰好消耗一个额度。
	admissionCost = int64(1)
)

// ErrRateLimited 表示额度耗尽。
//
// 调用方必须用 errors.Is 判断它，并映射成 HTTP 429 与正整数 Retry-After；
// 不得与 ErrRateLimitUnavailable 混用：后者是依赖不可用（503）。
var ErrRateLimited = errors.New("ratelimit: request quota exceeded")

// RateLimitedError 携带拒绝时建议的等待秒数。
//
// 秒数只读：HTTP 层只能通过 RetryAfterSeconds() 取值，没法在传递过程中改小
// 等待时间，避免某个中间层"顺手放宽"重试节奏。
type RateLimitedError struct {
	retryAfterSeconds int64
}

// NewRateLimitedError 创建超额错误；秒数不足 1 时按 1 处理。
//
// HTTP 的 Retry-After 只接受正整数秒，0 或负数会让客户端立刻重试，把限流变成
// 放大器。
func NewRateLimitedError(retryAfterSeconds int64) *RateLimitedError {
	if retryAfterSeconds < 1 {
		retryAfterSeconds = 1
	}

	return &RateLimitedError{
		retryAfterSeconds: retryAfterSeconds,
	}
}

// Error 实现 error；文本不含桶键、主体原文或凭据。
func (e *RateLimitedError) Error() string {
	return fmt.Sprintf(
		"%s: retry after %ds",
		ErrRateLimited.Error(),
		e.retryAfterSeconds,
	)
}

// Is 让 errors.Is(err, ErrRateLimited) 成立。
func (e *RateLimitedError) Is(target error) bool {
	return target == ErrRateLimited
}

// RetryAfterSeconds 返回正整数等待秒数。
func (e *RateLimitedError) RetryAfterSeconds() int64 {
	return e.retryAfterSeconds
}

// Admission 是受限入口的集中准入组件。
//
// 每个入口自己决定作用域，调用方不再各自拼桶：漏一个桶或多一个桶都只能在
// 这里改一次。实现必须把同一次入口的全部桶放进一次 Limiter.Allow：拆成多次
// 判定会让额度扣减彼此不原子，出现"主体桶扣了、IP 桶没扣"的中间状态。
type Admission interface {
	AllowLogin(ctx context.Context, clientAddress, username string) error

	AllowRegister(ctx context.Context, clientAddress string) error

	AllowRefreshIP(ctx context.Context, clientAddress string) error

	AllowRefreshSession(
		ctx context.Context,
		clientAddress string,
		sessionID string,
	) error

	AllowAI(ctx context.Context, userID string) error
}

// policyPair 是同一作用域的正常策略与降级策略。
type policyPair struct {
	primary BucketPolicy

	// degraded 为 nil 表示降级时不参与判定。
	degraded *BucketPolicy
}

// AdmissionService 把限流配置转成桶并完成一次原子判定。
type AdmissionService struct {
	limiter Limiter

	// subjectKey 只用于计算摘要，不进入任何返回值、日志或错误文本。
	subjectKey []byte

	loginPrincipal policyPair
	loginIP        policyPair
	registerIP     policyPair
	refreshSession policyPair
	refreshIP      policyPair
	aiUser         policyPair
	aiGlobal       policyPair
}

// 编译期断言：具体实现必须满足接口。
var _ Admission = (*AdmissionService)(nil)

// NewAdmissionService 创建准入组件。
//
// subjectKey 是至少 subjectKeyMinLength 字节的密钥（生产环境使用 JWT_SECRET）：
// 摘要一旦可被离线枚举，桶键就等于直接暴露用户名、IP、会话编号与用户编号。
//
// 构造期完成全部策略校验，装配缺陷在这里失败，而不是等第一次请求返回
// ErrInvalidBucket。
func NewAdmissionService(
	cfg config.RateLimitConfig,
	subjectKey []byte,
	limiter Limiter,
) (*AdmissionService, error) {

	if limiter == nil {
		return nil, errors.New("ratelimit: admission limiter is required")
	}

	if len(subjectKey) < subjectKeyMinLength {
		return nil, fmt.Errorf(
			"ratelimit: admission subject key must be at least %d bytes",
			subjectKeyMinLength,
		)
	}

	strictLoginPrincipal := bucketPolicy(cfg.DegradedLoginPrincipal)
	strictRegisterIP := bucketPolicy(cfg.DegradedRegisterIP)
	strictRefreshSession := bucketPolicy(cfg.DegradedRefreshSession)
	strictAIUser := bucketPolicy(cfg.DegradedAIUser)

	service := &AdmissionService{
		limiter: limiter,

		subjectKey: append([]byte(nil), subjectKey...),

		loginPrincipal: policyPair{
			primary:  bucketPolicy(cfg.LoginPrincipal),
			degraded: &strictLoginPrincipal,
		},

		// 登录 IP 总量是跨实例总量：本地额度不是总量，降级时不参与判定。
		loginIP: policyPair{
			primary: bucketPolicy(cfg.LoginIP),
		},

		registerIP: policyPair{
			primary:  bucketPolicy(cfg.RegisterIP),
			degraded: &strictRegisterIP,
		},

		refreshSession: policyPair{
			primary:  bucketPolicy(cfg.RefreshSession),
			degraded: &strictRefreshSession,
		},

		// 刷新 IP 总量同样是跨实例总量。
		refreshIP: policyPair{
			primary: bucketPolicy(cfg.RefreshIP),
		},

		aiUser: policyPair{
			primary:  bucketPolicy(cfg.AIUser),
			degraded: &strictAIUser,
		},

		// AI 平台总量同样是跨实例总量。
		aiGlobal: policyPair{
			primary: bucketPolicy(cfg.AIGlobal),
		},
	}

	if err := service.validatePolicies(); err != nil {
		return nil, err
	}

	return service, nil
}

// unavailable 判断组件是否缺少完成判定的装配。
//
// 装配缺陷（空组件、判定器为 nil）按"无法判定"处理：绝不静默放行。每个入口都
// 在构造桶之前先问一次，因为桶构造器本身就要读组件字段。
func (s *AdmissionService) unavailable() bool {
	return s == nil || s.limiter == nil
}

// AllowLogin 判定一次登录：主体桶与来源 IP 总桶在同一次判定中完成。
func (s *AdmissionService) AllowLogin(
	ctx context.Context,
	clientAddress string,
	username string,
) error {

	if s.unavailable() {
		return ErrRateLimitUnavailable
	}

	return s.evaluate(
		ctx,
		s.loginPrincipalBucket(clientAddress, username),
		s.loginIPBucket(clientAddress),
	)
}

// AllowRegister 判定一次注册：只使用来源 IP。
func (s *AdmissionService) AllowRegister(
	ctx context.Context,
	clientAddress string,
) error {

	if s.unavailable() {
		return ErrRateLimitUnavailable
	}

	return s.evaluate(
		ctx,
		s.registerIPBucket(clientAddress),
	)
}

// AllowRefreshIP 判定刷新入口中"还没确认会话"的分支：只使用来源 IP。
//
// 该作用域没有降级策略：跨实例总量在本地无法诚实保证，Redis 不可用时本次判定
// 会得到 ErrRateLimitUnavailable（503），既不默认放行，也不伪造本地总量。
func (s *AdmissionService) AllowRefreshIP(
	ctx context.Context,
	clientAddress string,
) error {

	if s.unavailable() {
		return ErrRateLimitUnavailable
	}

	return s.evaluate(
		ctx,
		s.refreshIPBucket(clientAddress),
	)
}

// AllowRefreshSession 判定一次已确认会话的刷新：会话桶与来源 IP 总桶一次完成。
func (s *AdmissionService) AllowRefreshSession(
	ctx context.Context,
	clientAddress string,
	sessionID string,
) error {

	if s.unavailable() {
		return ErrRateLimitUnavailable
	}

	return s.evaluate(
		ctx,
		s.refreshSessionBucket(sessionID),
		s.refreshIPBucket(clientAddress),
	)
}

// AllowAI 判定一次 AI 新工作：用户桶与平台总桶一次完成。
//
// 同一用户的全部 AI 入口共用这一个用户桶：主线、旁路、复习不各自计数，否则
// 一个用户可以通过切换入口成倍放大额度。
func (s *AdmissionService) AllowAI(
	ctx context.Context,
	userID string,
) error {

	if s.unavailable() {
		return ErrRateLimitUnavailable
	}

	return s.evaluate(
		ctx,
		s.aiUserBucket(userID),
		s.aiGlobalBucket(),
	)
}

// loginPrincipalBucket 返回登录主体桶。
//
// 用户名只按现有登录语义去掉首尾空白，不转小写：当前用户名比较区分大小写，
// 擅自归一化会让 Alice 与 alice 共用额度。
func (s *AdmissionService) loginPrincipalBucket(
	clientAddress string,
	username string,
) Bucket {

	return s.subjectBucket(
		bucketKeyLoginPrincipal,
		s.loginPrincipal,
		clientAddress,
		strings.TrimSpace(username),
	)
}

// loginIPBucket 返回登录来源 IP 总桶。
func (s *AdmissionService) loginIPBucket(
	clientAddress string,
) Bucket {

	return s.subjectBucket(
		bucketKeyLoginIP,
		s.loginIP,
		clientAddress,
	)
}

// registerIPBucket 返回注册来源 IP 桶。
func (s *AdmissionService) registerIPBucket(
	clientAddress string,
) Bucket {

	return s.subjectBucket(
		bucketKeyRegisterIP,
		s.registerIP,
		clientAddress,
	)
}

// refreshSessionBucket 返回刷新会话桶。
//
// 主体只有设备会话编号：同一会话换网络或换 IP 之后仍然落在同一个桶里，不能借
// 换网重新拿到一套会话额度。来源 IP 由独立的 refreshIPBucket 承担总量限制。
func (s *AdmissionService) refreshSessionBucket(
	sessionID string,
) Bucket {

	return s.subjectBucket(
		bucketKeyRefreshSession,
		s.refreshSession,
		sessionID,
	)
}

// refreshIPBucket 返回刷新来源 IP 总桶。
func (s *AdmissionService) refreshIPBucket(
	clientAddress string,
) Bucket {

	return s.subjectBucket(
		bucketKeyRefreshIP,
		s.refreshIP,
		clientAddress,
	)
}

// aiUserBucket 返回 AI 用户桶。
func (s *AdmissionService) aiUserBucket(
	userID string,
) Bucket {

	return s.subjectBucket(bucketKeyAIUser, s.aiUser, userID)
}

// aiGlobalBucket 返回 AI 平台总桶：没有主体，桶键固定。
func (s *AdmissionService) aiGlobalBucket() Bucket {
	return Bucket{
		Key:     bucketKeyAIGlobal,
		Primary: s.aiGlobal.primary,
	}
}

// evaluate 完成一次判定并把结果翻译成准入结论。
//
// 只由各入口调用，因此可以假定组件已装配完毕。
func (s *AdmissionService) evaluate(
	ctx context.Context,
	buckets ...Bucket,
) error {

	decision, err := s.limiter.Allow(ctx, buckets...)
	if err != nil {
		// 依赖不可用与参数缺陷都按原样上抛：调用方需要区分 503 与程序缺陷。
		return err
	}

	if !decision.Allowed {
		return NewRateLimitedError(decision.RetryAfterSeconds())
	}

	if decision.Degraded && !hasLocalPolicy(buckets) {
		// 降级判定里没有任何桶真的参与本地计数（例如只含刷新 IP 总量桶）：
		// 这次"放行"没有安全依据。既不放行，也不伪造本地总量桶。
		return ErrRateLimitUnavailable
	}

	return nil
}

// subjectBucket 组装一个键里带主体摘要的桶。
func (s *AdmissionService) subjectBucket(
	prefix string,
	pair policyPair,
	fields ...string,
) Bucket {

	return Bucket{
		Key:      prefix + s.subjectDigest(prefix, fields...),
		Primary:  pair.primary,
		Degraded: pair.degraded,
	}
}

// subjectDigest 计算主体摘要：域分隔 + 作用域 + 长度前缀字段。
//
// 作用域直接使用桶键前缀：键名与摘要载荷里的作用域来自同一份常量，不会出现
// "键名换了、域没换"导致两个入口共用同一个摘要。
//
// 字段带长度前缀，边界因此不可歧义：("a","bc") 与 ("ab","c") 必须得到不同
// 摘要，否则两个不同的主体可能落到同一个桶里，额度就被混在一起。
func (s *AdmissionService) subjectDigest(
	scope string,
	fields ...string,
) string {

	mac := hmac.New(sha256.New, s.subjectKey)

	writeSubjectField(mac, subjectDomainSeparator)

	writeSubjectField(mac, scope)

	for _, field := range fields {
		writeSubjectField(mac, field)
	}

	return hex.EncodeToString(mac.Sum(nil))
}

// writeSubjectField 写入一个长度前缀字段。
func writeSubjectField(writer io.Writer, field string) {
	_, _ = io.WriteString(writer, strconv.Itoa(len(field)))
	_, _ = io.WriteString(writer, ":")
	_, _ = io.WriteString(writer, field)
}

// hasLocalPolicy 判断这次判定里是否有桶真的参与了本地计数。
func hasLocalPolicy(buckets []Bucket) bool {
	for _, bucket := range buckets {
		if bucket.Degraded != nil {
			return true
		}
	}

	return false
}

// validatePolicies 在启动期校验全部策略。
//
// 策略越界会让每次判定都返回 ErrInvalidBucket：与请求无关的配置缺陷应该让服务
// 起不来，而不是让第一个用户碰上。
func (s *AdmissionService) validatePolicies() error {
	scopes := []struct {
		name string
		pair policyPair
	}{
		{bucketKeyLoginPrincipal, s.loginPrincipal},
		{bucketKeyLoginIP, s.loginIP},
		{bucketKeyRegisterIP, s.registerIP},
		{bucketKeyRefreshSession, s.refreshSession},
		{bucketKeyRefreshIP, s.refreshIP},
		{bucketKeyAIUser, s.aiUser},
		{bucketKeyAIGlobal, s.aiGlobal},
	}

	for _, scope := range scopes {
		if err := validatePolicy(scope.pair.primary); err != nil {
			return invalidBucket(
				"admission %s primary policy: %s",
				scope.name,
				err.Error(),
			)
		}

		if scope.pair.degraded == nil {
			continue
		}

		if err := validatePolicy(*scope.pair.degraded); err != nil {
			return invalidBucket(
				"admission %s degraded policy: %s",
				scope.name,
				err.Error(),
			)
		}
	}

	return nil
}

// bucketPolicy 把配置层策略换成桶策略，代价固定。
func bucketPolicy(policy config.RateLimitPolicy) BucketPolicy {
	return BucketPolicy{
		Capacity:    policy.Capacity,
		RefillEvery: policy.RefillEvery,
		Cost:        admissionCost,
	}
}
