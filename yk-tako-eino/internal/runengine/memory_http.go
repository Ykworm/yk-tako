package runengine

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// 评测三 POST 的 *Server 薄封装：真身在记忆宿主域。内核测试（memory_evidence_test）
// 仍按旧名调；生产路由走 MemoryRoutes.RegisterMemory。

func (s *Server) postMemoryRemember(c *gin.Context) {
	if MemoryRoutes == nil {
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "记忆宿主域未装配", nil)
		return
	}
	MemoryRoutes.PostRemember(c)
}

func (s *Server) postMemoryBatch(c *gin.Context) {
	if MemoryRoutes == nil {
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "记忆宿主域未装配", nil)
		return
	}
	MemoryRoutes.PostBatch(c)
}

func (s *Server) postMemoryClear(c *gin.Context) {
	if MemoryRoutes == nil {
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "记忆宿主域未装配", nil)
		return
	}
	MemoryRoutes.PostClear(c)
}
