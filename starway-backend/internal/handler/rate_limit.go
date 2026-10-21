package handler

import (
	"context"  // 传入准入判定的请求上下文。
	"errors"   // 区分额度耗尽与依赖不可用。
	"net/http" // 解析请求与写出状态码。
	"strconv"  // 把等待秒数写成 Retry-After 头。

	"github.com/gin-gonic/gin" // 写出统一错误响应。

	"github.com/wxw-wxw-wxw/starway/internal/ratelimit" // 准入结果与超额错误类型。
)

// 受限入口统一使用的错误码与文案。
//
// 三类失败共用一份定义：客户端按错误码分支，文案改动只改一处，也不会出现某个
// 入口把 503 写成 429 的漂移。
const (
	rateLimitedCode    = "rate_limited"
	rateLimitedMessage = "请求过于频繁，请稍后重试"

	rateLimitUnavailableCode    = "rate_limit_unavailable"
	rateLimitUnavailableMessage = "请求保护服务暂时不可用，请稍后重试"

	invalidClientAddressCode    = "invalid_client_address"
	invalidClientAddressMessage = "客户端地址格式无效"
)

// ClientAddressResolver 解析限流使用的客户端地址。
//
// 接口定义在消费方：处理器只要求"把请求换成规范地址"，解析规则由中间件实现，
// 处理器不关心反向代理配置。
type ClientAddressResolver interface {
	Resolve(request *http.Request) (string, error)
}

// resolveClientAddress 解析可信客户端地址；失败时写出响应并返回 false。
func resolveClientAddress(
	c *gin.Context,
	resolver ClientAddressResolver,
) (string, bool) {

	address, err := resolver.Resolve(c.Request)
	if err != nil {
		// 地址无法可信解析时不进入任何业务：既不能拿一个猜测的地址去限流，也
		// 不能因为解析失败就放行。
		writeInvalidClientAddress(c)

		return "", false
	}

	return address, true
}

// admit 完成一次准入判定；被拒绝时写出响应并返回 false。
//
// 不接收准入组件本身：各处理器的构造函数已经强制要求它非空，这里只负责把一次
// 判定翻译成 HTTP 响应。
func admit(
	c *gin.Context,
	allow func(ctx context.Context) error,
) bool {

	err := allow(c.Request.Context())
	if err == nil {
		return true
	}

	writeAdmissionError(c, err)

	return false
}

// isAdmissionError 判断错误是否由准入判定产生。
//
// 刷新入口的准入在业务层内部完成，处理器拿到的是一个混合了业务错误与准入错误的
// 返回值，必须先按这个判定分流，不能把凭据错误映射成 503。
func isAdmissionError(
	err error,
) bool {

	return errors.Is(err, ratelimit.ErrRateLimited) ||
		errors.Is(err, ratelimit.ErrRateLimitUnavailable) ||
		errors.Is(err, ratelimit.ErrInvalidBucket)
}

// writeAdmissionError 把准入失败映射成统一响应。
func writeAdmissionError(
	c *gin.Context,
	err error,
) {

	switch {
	case errors.Is(err, ratelimit.ErrRateLimited):

		writeRateLimited(c, err)

	default:

		// 其余失败（含 ErrRateLimitUnavailable 与任何未预期的准入错误）按
		// "无法安全判定"处理：宁可按依赖不可用拒绝，也不放行。
		//
		// 这里不记日志：额度耗尽与依赖不可用都是可能每请求发生的正常分支，
		// 逐请求打印会淹没日志；依赖状态变化由健康监控统一记录。
		writeRateLimitUnavailable(c)
	}
}

// writeRateLimited 写出 429 与 Retry-After。
func writeRateLimited(
	c *gin.Context,
	err error,
) {

	retryAfterSeconds := int64(1)

	var rateLimited *ratelimit.RateLimitedError
	if errors.As(err, &rateLimited) {
		retryAfterSeconds = rateLimited.RetryAfterSeconds()
	}

	// Retry-After 只接受正整数秒：取不到具体秒数时用 1，也绝不写出 0。
	if retryAfterSeconds < 1 {
		retryAfterSeconds = 1
	}

	c.Header("Retry-After", strconv.FormatInt(retryAfterSeconds, 10))

	c.JSON(
		http.StatusTooManyRequests,
		errorResponse{
			Code:    rateLimitedCode,
			Message: rateLimitedMessage,
		},
	)
}

// writeRateLimitUnavailable 写出 503。
func writeRateLimitUnavailable(
	c *gin.Context,
) {

	c.JSON(
		http.StatusServiceUnavailable,
		errorResponse{
			Code:    rateLimitUnavailableCode,
			Message: rateLimitUnavailableMessage,
		},
	)
}

// writeInvalidClientAddress 写出 400。
func writeInvalidClientAddress(
	c *gin.Context,
) {

	c.JSON(
		http.StatusBadRequest,
		errorResponse{
			Code:    invalidClientAddressCode,
			Message: invalidClientAddressMessage,
		},
	)
}
