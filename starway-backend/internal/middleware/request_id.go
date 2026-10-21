package middleware

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/gin-gonic/gin"
)

const (
	requestIDHeader = "X-Request-ID"
	requestIDKey    = "request_id"
)

// RequestID 为每个 HTTP 请求提供唯一的请求标识。
func RequestID() gin.HandlerFunc {

	return func(c *gin.Context) {

		requestID := c.GetHeader(requestIDHeader)

		if requestID == "" {
			requestID = newRequestID()
		}

		c.Set(
			requestIDKey,
			requestID,
		)

		c.Header(
			requestIDHeader,
			requestID,
		)

		c.Next()
	}
}

// newRequestID 生成随机请求标识。
func newRequestID() string {

	randomBytes := make(
		[]byte,
		16,
	)

	if _, err := rand.Read(randomBytes); err != nil {
		panic(err)
	}

	return hex.EncodeToString(randomBytes)
}
