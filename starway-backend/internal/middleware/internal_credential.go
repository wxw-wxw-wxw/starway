package middleware

import (
	"crypto/subtle"
	"net/http"

	"github.com/gin-gonic/gin"
)

// InternalCredentialHeader 是内部端点唯一接受的凭据头。
//
// 与 Go 调 Python 方向复用同一个头名：两端用同一份共享密钥互相证明身份。
const InternalCredentialHeader = "X-Starway-Internal-Token"

// InternalCredential 校验服务端组件之间的共享凭据。
//
// 取值比较使用常量时间实现；未配置密钥、头部缺失、取值长度或内容不同
// 一律 401 并终止请求。重复头部只检查第一个取值——这头由受控调用方
// 逐请求构造，出现多值本身就是异常输入，保守地按首个取值判定。
func InternalCredential(
	sharedSecret string,
) gin.HandlerFunc {
	expected := []byte(sharedSecret)

	return func(c *gin.Context) {
		presented := c.GetHeader(InternalCredentialHeader)

		if len(expected) == 0 ||
			subtle.ConstantTimeCompare([]byte(presented), expected) != 1 {
			c.AbortWithStatusJSON(
				http.StatusUnauthorized,
				gin.H{
					"code": "invalid_internal_credential",

					"message": "内部凭据无效",
				},
			)

			return
		}

		c.Next()
	}
}
