package runengine

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

func (s *Server) requirePrincipal(c *gin.Context) (principal, bool) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return principal{}, false
	}
	return p, true
}

// overQuota 是抢闸**之前**的两道预检：日 token 配额（真闸，读-判-写，本批不动）
// ＋ 租户并发满的**快速失败提示**。
//
// 并发那段的地位要说准（2026-10-23，doc/43）：**它不是闸**。闸在 Store.AcquireRun 里——
// 数活 run 与插 run 行在同一笔 PG 事务里，中间持一把所有副本共享的 DB 锁
// （lockTenantGate）。这里保留一次读，只为**早点拒**：满租户的请求不该走到 media 落盘、
// MCP 连接之后。它**只能拒、不能放**（数到 ≥ 上限就 429），所以它不构成超发路径。
func (s *Server) overQuota(c *gin.Context, p principal) bool {
	if p.TenantID == "" {
		return false
	}
	ctx := c.Request.Context()
	maxRuns, _, daily, _, err := s.store.TenantQuota(ctx, p.TenantID)
	if err != nil {
		InternalError(c, err)
		return true
	}
	// 提示用的读（不是闸的判定）：闸在 AcquireRun 的事务里，见上面的说明。
	live, err := s.store.CountLiveRuns(ctx, p.TenantID)
	if err != nil {
		InternalError(c, err)
		return true
	}
	if daily > 0 {
		used, uerr := s.store.DailyTokenUsage(ctx, p.TenantID, time.Now())
		if uerr != nil {
			InternalError(c, uerr)
			return true
		}
		if used >= daily {
			WriteEnvelope(c, http.StatusTooManyRequests, codeQuota, "这个工作区的额度用完了", nil)
			return true
		}
	}
	// 提示：并发看起来满了 → 早退。**权威判定在 AcquireRun**（DB 锁下），这里只抢先拒。
	if live >= maxRuns {
		WriteEnvelope(c, http.StatusTooManyRequests, codeQuota, "这个工作区的额度用完了", nil)
		return true
	}
	return false
}

// DevMemoryFileData 是 GET /api/dev/memory-file 的响应体。
// 格式读不懂时 usageKnown=false：usedRunes/entryCount 不报 0 冒充「文件是空的」。
type DevMemoryFileData struct {
	Target     string `json:"target"`
	FileName   string `json:"fileName"`
	Content    string `json:"content"`
	UsedRunes  int    `json:"usedRunes"`
	Cap        int    `json:"cap"`
	EntryCount int    `json:"entryCount"`
	UsageKnown bool   `json:"usageKnown"`
	ParseError string `json:"parseError"`
}

func (s *Server) memoryContext(c *gin.Context) (bool, bool) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return false, true
	}
	sc := dataScope{TenantID: p.TenantID, UserID: p.UserID, Scope: "user"}
	if c.Query("scope") == "tenant" {
		if p.Role != "owner" && p.Role != "admin" && !p.SystemAdmin {
			WriteEnvelope(c, http.StatusForbidden, codeForbidden, "没有权限做这件事", nil)
			return false, true
		}
		sc.Scope = "tenant"
	}
	if tid := strings.TrimSpace(c.Query("tenantId")); tid != "" {
		if !p.SystemAdmin {
			WriteEnvelope(c, http.StatusForbidden, codeForbidden, "没有权限做这件事", nil)
			return false, true
		}
		sc.TenantID = tid
		sc.Scope = "tenant"
	}
	c.Request = c.Request.WithContext(withScope(c.Request.Context(), sc))
	return true, false
}
