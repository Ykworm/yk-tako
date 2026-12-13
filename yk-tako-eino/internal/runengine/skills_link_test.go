package runengine_test

// 内核包内测试不能 import app（app/memory init 会把记忆 schema 改成 tm，
// 而内核测试的 ApplyMemorySchema 仍建在 public——会整包记忆测红）。
// 接线与 media_link_test / sandbox_link_test 同款：外部测试包直接装域注入点。

import (
	"context"
	"errors"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/skills"
)

var errSkillCatalogWrongType = errors.New("技能目录口类型不对")

func init() {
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
	// NewWorker 只装工具池：目录口已由 newTestStore 绑定；host 用 mediaRoot 轻量壳即可。
	runengine.NewSkillToolsAt = func(c runengine.SkillCatalog, mediaRoot string) ([]tool.BaseTool, error) {
		st, ok := c.(*skills.Store)
		if !ok || st == nil {
			return nil, errSkillCatalogWrongType
		}
		return skills.NewSkillTools(st, linkSkillHost{mediaRoot: mediaRoot}, mediaRoot)
	}
	runengine.AttachSkillsToServer = attachSkillsForTest
}

// linkSkillHost 是测试侧 Host：装工具与纯目录够用；安装 wait 走内核 OpenInstallWait 需要 *Store，
// 完整装路由时由 attachSkillsForTest 换成带 store 的壳。
type linkSkillHost struct {
	store         *runengine.Store
	mediaRoot     string
	systemSkills  string
	publish       func(ctx context.Context, tenantID, name string)
	taskSkills    func(ctx context.Context, tenantID string, runID runengine.RunID) ([]string, error)
	previousBoard func(ctx context.Context, tenantID string, sessionID runengine.SessionID, runID runengine.RunID) (runengine.RunID, error)
}

func (h linkSkillHost) MediaRoot() string       { return h.mediaRoot }
func (h linkSkillHost) SystemSkillsDir() string { return h.systemSkills }

func (h linkSkillHost) PublishSkillsChanged(ctx context.Context, tenantID, name string) {
	if h.publish != nil {
		h.publish(ctx, tenantID, name)
		return
	}
	if h.store != nil {
		h.store.PublishEvent(ctx, tenantID, runengine.EventSkillsChanged, name)
	}
}

func (h linkSkillHost) TaskSkillNames(ctx context.Context, tenantID string, runID runengine.RunID) ([]string, error) {
	if h.taskSkills != nil {
		return h.taskSkills(ctx, tenantID, runID)
	}
	if h.store != nil {
		return h.store.TaskSkillNames(ctx, tenantID, runID)
	}
	return nil, nil
}

func (h linkSkillHost) PreviousBoardRun(ctx context.Context, tenantID string, sessionID runengine.SessionID, runID runengine.RunID) (runengine.RunID, error) {
	if h.previousBoard != nil {
		return h.previousBoard(ctx, tenantID, sessionID, runID)
	}
	if h.store != nil {
		return h.store.PreviousBoardRun(ctx, tenantID, sessionID, runID)
	}
	return "", nil
}

var errSkillHostStoreMissing = errors.New("技能 Host 未绑 Store")

func (h linkSkillHost) OpenInstallWait(ctx context.Context, payload any, text string) (runengine.RunQuestion, error) {
	if h.store == nil {
		return runengine.RunQuestion{}, errSkillHostStoreMissing
	}
	return runengine.OpenInstallWait(ctx, h.store, payload, text)
}

func (h linkSkillHost) WaitForAnswer(ctx context.Context, id string) (runengine.RunQuestion, error) {
	if h.store == nil {
		return runengine.RunQuestion{}, errSkillHostStoreMissing
	}
	return runengine.WaitInstallAnswer(ctx, h.store, id)
}

func attachSkillsForTest(store *runengine.Store, srv *runengine.Server) {
	if store == nil || srv == nil {
		return
	}
	host := linkSkillHost{
		store:        store,
		mediaRoot:    srv.MediaRoot(),
		systemSkills: srv.SystemSkillsDir(),
	}
	cat := skills.NewStore(store.Postgres())
	api := skills.NewAPI(cat, host)
	runengine.SkillsCatalog = cat
	runengine.SkillRoutes = api
	runengine.NewSkillToolsAt = func(c runengine.SkillCatalog, mediaRoot string) ([]tool.BaseTool, error) {
		st, ok := c.(*skills.Store)
		if !ok || st == nil {
			st = cat
		}
		h := host
		if mediaRoot != "" {
			h.mediaRoot = mediaRoot
		}
		return skills.NewSkillTools(st, h, h.mediaRoot)
	}
	runengine.RestoreSkillRootsAt = func(ctx context.Context, sessionID runengine.SessionID, runID runengine.RunID, resumed bool) {
		skills.RestoreSkillRoots(ctx, host, cat, sessionID, runID, resumed)
	}
	runengine.SkillCatalogBlockAt = api.SkillCatalogBlock
	runengine.InstallApprovedProposalAt = api.InstallApprovedProposal
}
