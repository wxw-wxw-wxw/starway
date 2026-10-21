package middleware

import (
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// RequestLogger 记录每个 HTTP 请求的关键运行信息。
func RequestLogger(
	appLogger *zap.Logger,
) gin.HandlerFunc {

	return func(c *gin.Context) {

		start := time.Now()

		c.Next()

		latency := time.Since(start)

		appLogger.Info(
			"http request",

			zap.String(
				"request_id",
				c.GetString(requestIDKey),
			),

			zap.String(
				"method",
				c.Request.Method,
			),

			zap.String(
				"path",
				c.Request.URL.Path,
			),

			zap.Int(
				"status",
				c.Writer.Status(),
			),

			zap.Int64(
				"latency_ms",
				latency.Milliseconds(),
			),
		)
	}
}
