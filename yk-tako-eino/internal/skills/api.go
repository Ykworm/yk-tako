package skills

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// Store 是技能两张表的读写口（组合根给 PG 连接）。
type Store struct {
	db *gorm.DB
}

// NewStore 造读写口。
func NewStore(db *gorm.DB) *Store {
	if db == nil {
		return nil
	}
	return &Store{db: db}
}

// DB 给测试与扫盘锁用。
func (s *Store) DB() *gorm.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// Host 是技能 HTTP / 恢复 / 工具装配要的内核能力（组合根从 *Store/*Server 摊平）。
// 字段全是接口 / 函数类型，域测试与生产都不出现 *runengine.Store|Server|Worker。
type Host interface {
	MediaRoot() string
	SystemSkillsDir() string
	PublishSkillsChanged(ctx context.Context, tenantID, name string)
	TaskSkillNames(ctx context.Context, tenantID string, runID runengine.RunID) ([]string, error)
	PreviousBoardRun(ctx context.Context, tenantID string, sessionID runengine.SessionID, runID runengine.RunID) (runengine.RunID, error)
	OpenInstallWait(ctx context.Context, payload any, text string) (runengine.RunQuestion, error)
	WaitForAnswer(ctx context.Context, id string) (runengine.RunQuestion, error)
}

// API 是技能目录 / 安装 / 预览 / 重扫的 HTTP 端点。
type API struct {
	store *Store
	host  Host
}

// NewAPI 造端点。
func NewAPI(store *Store, host Host) *API {
	if store == nil || host == nil {
		return nil
	}
	return &API{store: store, host: host}
}

func (a *API) mediaRoot() string {
	if a == nil || a.host == nil {
		return ""
	}
	return a.host.MediaRoot()
}

func (a *API) systemSkillsDir() string {
	if a == nil || a.host == nil {
		return ""
	}
	return a.host.SystemSkillsDir()
}

func (a *API) requirePrincipal(c *gin.Context) (runengine.Principal, bool) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return runengine.Principal{}, false
	}
	return p, true
}

func (a *API) publishEvent(ctx context.Context, tenantID, name string) {
	if a == nil || a.host == nil {
		return
	}
	a.host.PublishSkillsChanged(ctx, tenantID, name)
}

// RegisterSkills 注册 /api/skills* 九条（原位保序：角色门槛与路径不变）。
func (a *API) RegisterSkills(r gin.IRouter, authn, admin gin.HandlerFunc) {
	if a == nil || r == nil {
		return
	}
	r.GET("/api/skills", authn, a.getSkills)
	r.GET("/api/skills/:name", authn, a.getSkill)
	r.GET("/api/skills/:name/check", authn, a.getSkillCheck)
	r.PATCH("/api/skills/:name", authn, admin, a.patchSkill)
	r.POST("/api/skills/rescan", authn, a.postSkillsRescan)
	r.POST("/api/skills/preview", authn, a.postSkillsPreview)
	r.POST("/api/skills/install", authn, admin, a.postSkillsInstall)
	r.POST("/api/skills/:name/update", authn, admin, a.postSkillUpdate)
	r.DELETE("/api/skills/:name", authn, admin, a.postSkillDelete)
}
