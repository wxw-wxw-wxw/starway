package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/wxw-wxw-wxw/starway/internal/middleware"
)

// authenticatedUserID 从认证中间件写入的请求上下文中读取用户 ID。
func authenticatedUserID(
	c *gin.Context,
) (string, bool) {

	userIDValue, exists := c.Get(
		middleware.ContextUserID,
	)

	if !exists {
		return "", false
	}

	userID, valid := userIDValue.(string)

	if !valid ||
		userID == "" {

		return "", false
	}

	return userID, true
}

// authenticatedSessionID 从认证中间件写入的请求上下文中读取会话编号。
//
// 只读取中间件已经写好的值，不重新解析令牌：会话编号代表的正是本次请求通过校验的
// 那一条数据库会话，退出接口只允许撤销它。
func authenticatedSessionID(
	c *gin.Context,
) (string, bool) {

	sessionIDValue, exists := c.Get(
		middleware.ContextSessionID,
	)

	if !exists {
		return "", false
	}

	sessionID, valid := sessionIDValue.(string)

	if !valid ||
		sessionID == "" {

		return "", false
	}

	return sessionID, true
}
