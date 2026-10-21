package router

import "github.com/gin-gonic/gin"

func (f *fakeConversationHandler) Rename(c *gin.Context) {
	f.captureRequest(c, "rename")
	c.Status(200)
}
