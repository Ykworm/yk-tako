package dialogue

// dev 诊断端点测试的 Handlers 装配：身份与项目可见性回调用 *gorm.DB 实现
// （批次 1 §4.9：不持有 *runengine.Store）。回调的语义与 app 注入的 runengine 适配一致——
// 真链（handler → app 适配 → runengine.VisibleWorkspace/ChatSessionInWorkspace）
// 由 internal/app 的 app_test 覆盖。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

func newDevDialogueHandlers(t *testing.T, db *gorm.DB, ds *DialogueStore, root string) *Handlers {
	t.Helper()
	return &Handlers{
		DS: ds,
		BindRecall: func(c *gin.Context) (bool, runengine.DialogueScope) {
			return true, runengine.DialogueScope{
				Active: true, TenantID: testTenantID, UserID: testUserID,
			}
		},
		RequireUser: func(c *gin.Context) bool { return true },
		VisibleWorkspace: func(ctx context.Context, workspaceID string, sc runengine.DialogueScope) (runengine.Workspace, error) {
			var ws runengine.Workspace
			err := db.WithContext(ctx).
				Where("id = ? AND tenant_id = ?", workspaceID, sc.TenantID).
				Take(&ws).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return runengine.Workspace{}, runengine.ErrWorkspaceNotFound
			}
			if err != nil {
				return runengine.Workspace{}, err
			}
			return ws, nil
		},
		SessionInProject: func(ctx context.Context, sessionID runengine.SessionID, tenantID, workspaceID string) (bool, error) {
			var n int64
			err := db.WithContext(ctx).Model(&runengine.Session{}).
				Where("id = ? AND tenant_id = ? AND workspace_id = ? AND deleted_at IS NULL",
					sessionID, tenantID, workspaceID).
				Count(&n).Error
			return n > 0, err
		},
		ProjectDirs: func(tenantID, workspaceID string) (container, content, runtime string, ready bool, version int, needsMigration bool, err error) {
			return runengine.ProjectLayoutDirs(root, tenantID, workspaceID)
		},
	}
}

func dialogueAPICall(t *testing.T, h *Handlers, method, url, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if body != "" {
		c.Request = httptest.NewRequest(method, url, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
	} else {
		c.Request = httptest.NewRequest(method, url, nil)
	}
	switch {
	case method == http.MethodPost && strings.HasPrefix(url, "/api/dev/dialogue-retrieval/query"):
		h.DevDialogueRetrievalQuery(c)
	case method == http.MethodGet && strings.HasPrefix(url, "/api/dev/dialogue-retrieval/status"):
		h.DevDialogueRetrievalStatus(c)
	case method == http.MethodGet && strings.HasPrefix(url, "/api/dev/dialogue-retrieval/project"):
		h.DevDialogueRetrievalProject(c)
	case method == http.MethodGet && strings.HasPrefix(url, "/api/dev/dialogue-retrieval/chunks"):
		h.DevDialogueRetrievalChunks(c)
	default:
		t.Fatalf("未登记的测试路由: %s %s", method, url)
	}
	return w
}