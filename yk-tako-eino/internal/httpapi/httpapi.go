package httpapi

import (
	"github.com/gin-gonic/gin"
)

// Envelope 是 v6 HTTP 响应信封（AGENTS.md §HTTP 响应信封）：
// 字段顺序固定为 code → message → data；Data 不加 omitempty，失败时显式输出 null。
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

// WriteEnvelope 写出 {code,message,data} 信封。
func WriteEnvelope(c *gin.Context, status, code int, message string, data any) {
	c.JSON(status, Envelope{Code: code, Message: message, Data: data})
}
