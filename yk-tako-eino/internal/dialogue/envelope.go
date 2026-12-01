package dialogue

import (
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/httpapi"
	"yk-tako-eino/internal/runengine"
)

func writeEnvelope(c *gin.Context, status, code int, message string, data any) {
	httpapi.WriteEnvelope(c, status, code, message, data)
}

func writeInternal(c *gin.Context, err error) {
	runengine.WriteInternal(c, err)
}