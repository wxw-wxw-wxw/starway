package middleware

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/token"
)

// ContextSessionID 保存本次请求通过认证的会话编号。
const ContextSessionID = "session_id"

// SessionLookup 定义严格会话认证需要的查询能力。
//
// 只要一个方法：中间件不需要知道仓储的其余职责，测试也只需实现这一条。
type SessionLookup interface {
	GetSessionForAuth(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*repository.AuthSessionPrincipal, error)
}

// SessionAuth 创建数据库会话认证 Middleware。
//
// 与 Auth 的差别：令牌只用来定位会话，放行与否由数据库中的会话与用户状态决定。
// 令牌里的角色不参与授权，写入上下文的角色一律取自本次查询。任何失败都终止请求
// 且不写入身份；数据库不可用时返回 503，绝不止步于“签名验过就放行”。
//
// 令牌自身的期限由解析器负责；会话是否到期只看查询返回的数据库观察时间，不受
// 各实例本机时钟差异影响。撤销提交后开始的新请求会被拒绝，已经开始处理的请求
// 不承诺中途撤销。
func SessionAuth(
	tokenParser TokenParser,
	sessionLookup SessionLookup,
) gin.HandlerFunc {

	return func(c *gin.Context) {

		claims, ok := sessionAuthClaims(
			c,
			tokenParser,
		)

		if !ok {
			return
		}

		principal, err := sessionLookup.GetSessionForAuth(
			c.Request.Context(),
			claims.Subject,
			claims.SessionID,
		)

		if errors.Is(
			err,
			repository.ErrAuthSessionNotFound,
		) {

			// 不存在、属于别人、已撤销、已过期都返回同一种拒绝，不泄露会话归属。
			sessionAuthReject(
				c,
				http.StatusUnauthorized,
				"session_invalid",
				"会话无效或已过期",
			)

			return
		}

		if err != nil {

			// 查询失败必须失败关闭：连接抖动不能让请求仅凭签名通过。
			sessionAuthReject(
				c,
				http.StatusServiceUnavailable,
				"auth_unavailable",
				"认证服务暂不可用",
			)

			return
		}

		if !sessionAuthMatchesClaims(
			principal,
			claims,
		) {

			sessionAuthReject(
				c,
				http.StatusUnauthorized,
				"session_invalid",
				"会话无效或已过期",
			)

			return
		}

		if principal.Session.RevokedAt != nil ||
			!principal.Session.ExpiresAt.After(
				principal.ObservedAt,
			) {

			sessionAuthReject(
				c,
				http.StatusUnauthorized,
				"session_invalid",
				"会话无效或已过期",
			)

			return
		}

		if principal.Status != model.UserStatusActive {

			sessionAuthReject(
				c,
				http.StatusForbidden,
				"user_disabled",
				"账号已被禁用",
			)

			return
		}

		// 编号取查询结果而不是令牌原文：数据库返回的是 uuid 的规范小写形式，
		// 下游拿到的身份与库里的值逐字符一致。
		c.Set(
			ContextUserID,
			principal.Session.UserID,
		)

		c.Set(
			ContextRole,
			principal.Role,
		)

		c.Set(
			ContextSessionID,
			principal.Session.ID,
		)

		c.Next()
	}
}

// sessionAuthClaims 校验 Bearer 请求头并解析令牌，返回可用于查库的声明。
//
// 编号格式在这里拦下：无 sid 的旧令牌与编号不是 uuid 的令牌都不必查库。
// 返回 false 时响应已经写好、请求已经终止，调用方必须立即返回。
func sessionAuthClaims(
	c *gin.Context,
	tokenParser TokenParser,
) (*token.Claims, bool) {

	authHeader := c.GetHeader(
		"Authorization",
	)

	if authHeader == "" {

		sessionAuthReject(
			c,
			http.StatusUnauthorized,
			"missing_token",
			"缺少认证信息",
		)

		return nil, false
	}

	parts := strings.SplitN(
		authHeader,
		" ",
		2,
	)

	if len(parts) != 2 ||
		parts[0] != "Bearer" ||
		parts[1] == "" {

		sessionAuthReject(
			c,
			http.StatusUnauthorized,
			"invalid_token",
			"认证格式错误",
		)

		return nil, false
	}

	claims, err := tokenParser.Parse(
		parts[1],
	)

	if err != nil ||
		claims == nil {

		sessionAuthReject(
			c,
			http.StatusUnauthorized,
			"invalid_token",
			"认证失败",
		)

		return nil, false
	}

	// 用户编号与会话编号都必须是 uuid：前者要和数据库主键比对，后者要定位会话。
	// 无 sid 的旧令牌在这里被拒绝，与无效令牌同一种错误码，前端只需处理一种含义。
	if !isUUID(claims.Subject) ||
		!isUUID(claims.SessionID) {

		sessionAuthReject(
			c,
			http.StatusUnauthorized,
			"invalid_token",
			"认证失败",
		)

		return nil, false
	}

	return claims, true
}

// sessionAuthMatchesClaims 确认查询结果就是本次令牌指向的会话。
//
// 认证查询本身已按“用户 ID＋会话 ID”限定；这里再核对一次，避免将来替换查询实现
// 时把别人的会话当成有效会话放行。
//
// 比对不区分大小写：uuid 的文本形式大小写都合法，数据库查回的是小写形式。
// 签发端已把编号统一成小写，这里再宽松一次，别的签发来源写出大写编号也能认证，
// 不会出现“数据库认得出、中间件认不出”的落差。
func sessionAuthMatchesClaims(
	principal *repository.AuthSessionPrincipal,
	claims *token.Claims,
) bool {

	if principal == nil {
		return false
	}

	return strings.EqualFold(principal.Session.ID, claims.SessionID) &&
		strings.EqualFold(principal.Session.UserID, claims.Subject)
}

// sessionAuthReject 写出拒绝响应并终止请求。
func sessionAuthReject(
	c *gin.Context,
	statusCode int,
	code string,
	message string,
) {

	c.AbortWithStatusJSON(
		statusCode,
		gin.H{
			"code":    code,
			"message": message,
		},
	)
}

// isUUID 判断编号是否为 8-4-4-4-12 的 uuid 文本形式。
//
// 与 internal/token 签发时的校验保持同一口径。两处各留一份实现，是为了不给
// token 包增加仅仅用于复用的公开接口；规则本身由两侧的测试共同固定。
func isUUID(
	value string,
) bool {
	if len(value) != 36 {
		return false
	}

	for _, position := range []int{8, 13, 18, 23} {
		if value[position] != '-' {
			return false
		}
	}

	compact := value[:8] +
		value[9:13] +
		value[14:18] +
		value[19:23] +
		value[24:]

	_, err := hex.DecodeString(compact)
	return err == nil
}
