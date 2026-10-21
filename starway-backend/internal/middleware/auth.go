package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/wxw-wxw-wxw/starway/internal/token"
)

const (
	ContextUserID = "user_id"
	ContextRole   = "role"
)

// TokenParser 定义认证中间件需要的 JWT 验证能力。
type TokenParser interface {
	Parse(
		tokenString string,
	) (*token.Claims, error)
}

// Auth 创建 JWT 认证 Middleware。
func Auth(
	tokenParser TokenParser,
) gin.HandlerFunc {

	return func(c *gin.Context) {

		authHeader := c.GetHeader(
			"Authorization",
		)

		if authHeader == "" {

			c.AbortWithStatusJSON(
				http.StatusUnauthorized,
				gin.H{
					"code":    "missing_token",
					"message": "缺少认证信息",
				},
			)

			return
		}

		parts := strings.SplitN(
			authHeader,
			" ",
			2,
		)

		if len(parts) != 2 ||
			parts[0] != "Bearer" {

			c.AbortWithStatusJSON(
				http.StatusUnauthorized,
				gin.H{
					"code":    "invalid_token",
					"message": "认证格式错误",
				},
			)

			return
		}

		claims, err := tokenParser.Parse(
			parts[1],
		)

		if err != nil {

			c.AbortWithStatusJSON(
				http.StatusUnauthorized,
				gin.H{
					"code":    "invalid_token",
					"message": "认证失败",
				},
			)

			return
		}

		c.Set(
			ContextUserID,
			claims.Subject,
		)

		c.Set(
			ContextRole,
			claims.Role,
		)

		c.Next()
	}
}
