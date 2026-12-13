// 本文件：技能域（internal/skills）在组合根这一侧的装配。
package app

import (
	"context"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/skills"
)

func init() {
	wireSkillFuncs()
}

func wireSkillFuncs() {
	runengine.NewSkillBoxAt = skills.ExportNewSkillBox
	runengine.WithSkillBoxAt = skills.ExportWithSkillBox
	runengine.SkillBoxFromAt = skills.ExportSkillBoxFrom
	runengine.SkillReadRootsAt = skills.ExportSkillReadRoots
	runengine.UsedSkillNameAt = skills.ExportUsedSkillName
	runengine.WithSkillScopeAt = skills.ExportWithSkillScope
	runengine.NormalizeSkillPolicyAt = skills.ExportNormalizeSkillPolicy
	runengine.DropSkillToolsAt = skills.ExportDropSkillTools
	runengine.DiscardInstallProposalAt = skills.DiscardInstallProposal
	runengine.SetSkillInstallTexts(skills.ExportSkillInstallCanceledText, skills.ExportSkillInstallUnknownText)
	runengine.OpenSkillsCatalog = func(db *gorm.DB) runengine.SkillCatalog {
		return skills.NewStore(db)
	}
	runengine.AttachSkillsToServer = WireSkills
}

// skillHost 把 *Store 与两处目录摊成 skills.Host（*Server 只是这两处目录的来源，
// 所以 *Server 还没造出来时也能用 wsAbs / sysSkillsAbs 直接摊）。
type skillHost struct {
	store        *runengine.Store
	mediaRoot    string
	systemSkills string
}

func (h skillHost) MediaRoot() string       { return h.mediaRoot }
func (h skillHost) SystemSkillsDir() string { return h.systemSkills }

func (h skillHost) PublishSkillsChanged(ctx context.Context, tenantID, name string) {
	h.store.PublishEvent(ctx, tenantID, runengine.EventSkillsChanged, name)
}

func (h skillHost) TaskSkillNames(ctx context.Context, tenantID string, runID runengine.RunID) ([]string, error) {
	return h.store.TaskSkillNames(ctx, tenantID, runID)
}

func (h skillHost) PreviousBoardRun(ctx context.Context, tenantID string, sessionID runengine.SessionID, runID runengine.RunID) (runengine.RunID, error) {
	return h.store.PreviousBoardRun(ctx, tenantID, sessionID, runID)
}

func (h skillHost) OpenInstallWait(ctx context.Context, payload any, text string) (runengine.RunQuestion, error) {
	return runengine.OpenInstallWait(ctx, h.store, payload, text)
}

func (h skillHost) WaitForAnswer(ctx context.Context, id string) (runengine.RunQuestion, error) {
	return runengine.WaitInstallAnswer(ctx, h.store, id)
}

// wireSkillTools 装目录口与工具工厂——下面两处装配共用的核心，谁先谁后都走这一条。
func wireSkillTools(store *runengine.Store, host skillHost) *skills.Store {
	cat := skills.NewStore(store.Postgres())
	runengine.SkillsCatalog = cat
	runengine.NewSkillToolsAt = func(c runengine.SkillCatalog, mediaRoot string) ([]tool.BaseTool, error) {
		st, ok := c.(*skills.Store)
		if !ok {
			st = cat
		}
		return skills.NewSkillTools(st, host, mediaRoot)
	}
	return cat
}

// WireSkillsTools 只装目录口与工具工厂：NewWorker 装配期（agent 装配）就要技能工具，
// 那时 *Server 还没造出来；路由 / 恢复 / 目录块 / 安装收尾要 *Server，仍归 WireSkills。
func WireSkillsTools(store *runengine.Store, mediaRoot, systemSkills string) {
	if store == nil {
		return
	}
	wireSkillTools(store, skillHost{store: store, mediaRoot: mediaRoot, systemSkills: systemSkills})
}

// WireSkills 装配技能目录口、工具工厂、恢复、目录块、安装收尾与 9 条路由。
func WireSkills(store *runengine.Store, srv *runengine.Server) {
	if store == nil || srv == nil {
		return
	}
	host := skillHost{store: store, mediaRoot: srv.MediaRoot(), systemSkills: srv.SystemSkillsDir()}
	cat := wireSkillTools(store, host)
	api := skills.NewAPI(cat, host)
	runengine.SkillRoutes = api
	runengine.RestoreSkillRootsAt = func(ctx context.Context, sessionID runengine.SessionID, runID runengine.RunID, resumed bool) {
		skills.RestoreSkillRoots(ctx, host, cat, sessionID, runID, resumed)
	}
	runengine.SkillCatalogBlockAt = api.SkillCatalogBlock
	runengine.InstallApprovedProposalAt = api.InstallApprovedProposal
}

var (
	_ func(context.Context, []tool.BaseTool) []tool.BaseTool = skills.ExportDropSkillTools
	_ func(string, string, string)                           = skills.DiscardInstallProposal
)
