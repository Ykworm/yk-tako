// 本文件：技能域（internal/skills）的注入点。
//
// 内核不 import 域：盒子 / 工具 / 作用域 / 路由 / 恢复 / 安装收尾经这里的包级变量接进来
// （nil = 未装配）。组合根 internal/app/skills.go 装配。
//
// skillops.go / skillslim.go 有意留内核：与 compact / midfold / *foldBox 紧耦合
// （同沙箱域有意留下 bash.go）。
package runengine

import (
	"context"
	"errors"

	"github.com/cloudwego/eino/components/tool"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

var errSkillsNotWired = errors.New("技能域未装配")

// SkillRoot 是盒子里一条技能根。
type SkillRoot struct {
	Name string
	Root string
}

// SkillBox 是本场 run「用过哪些技能」的登记簿（域实现）。
type SkillBox interface {
	Add(name, root string)
	List() []SkillRoot
}

// SkillRouteRegistrar 是 /api/skills* 九条的注册口。
type SkillRouteRegistrar interface {
	RegisterSkills(r gin.IRouter, authn, admin gin.HandlerFunc)
}

// SkillRoutes 是技能 HTTP 的注册口。nil = 未装配：这些路由不注册。
var SkillRoutes SkillRouteRegistrar

// SkillCatalog 是技能工具与 *Store 薄封装要的目录读写。
type SkillCatalog interface {
	GetSkill(ctx context.Context, tenantID, name string) (SkillRow, bool, error)
	ListSkillDisables(ctx context.Context, tenantID string) (map[string]bool, error)
	ListSkills(ctx context.Context, tenantID string) (valid, invalid []SkillRow, err error)
	SetSkillDisabled(ctx context.Context, tenantID, name string, enabled bool) error
	SkillLoads(ctx context.Context, runID RunID) ([]RunSkillLoad, error)
	WithSkillLock(ctx context.Context, tenantID string, globalExclusive bool, fn func() error) error
}

// RunSkillLoad 是 GET /api/runs/:id/skills 的一行（doc/52 §8.2-3）。
// 键序是契约：toolCallId → name → tool → path → agent → seq → ok → code。
type RunSkillLoad struct {
	ToolCallID string `json:"toolCallId"`
	Name       string `json:"name"`
	Tool       string `json:"tool"`
	Path       string `json:"path,omitempty"`
	Agent      string `json:"agent"`
	Seq        int64  `json:"seq"`
	OK         bool   `json:"ok"`
	Code       int    `json:"code,omitempty"`
}

// runSkillsData 是 GET /api/runs/:id/skills 的 data（留内核：server.getRunSkills 用）。
type runSkillsData struct {
	RunID RunID          `json:"runId"`
	Loads []RunSkillLoad `json:"loads"`
}

// SkillsCatalog 是进程级技能目录口（WireSkills / 测试助手装上）。*Store 薄封装委托它。
var SkillsCatalog SkillCatalog

// BindSkillsCatalog 把目录口绑到当前库（多套测试库互不盖掉靠调用方每次重绑）。
func BindSkillsCatalog(cat SkillCatalog) { SkillsCatalog = cat }

// OpenSkillsCatalog 由组合根赋成「从 *gorm.DB 造域 Store」。测试助手也会调。
var OpenSkillsCatalog func(db *gorm.DB) SkillCatalog

var (
	NewSkillBoxAt             func() SkillBox
	WithSkillBoxAt            func(ctx context.Context, b SkillBox) context.Context
	SkillBoxFromAt            func(ctx context.Context) SkillBox
	SkillReadRootsAt          func(ctx context.Context) []string
	UsedSkillNameAt           func(ctx context.Context) string
	WithSkillScopeAt          func(ctx context.Context, p SkillPolicy) context.Context
	NormalizeSkillPolicyAt    func(p SkillPolicy) SkillPolicy
	DropSkillToolsAt          func(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool
	NewSkillToolsAt           func(cat SkillCatalog, mediaRoot string) ([]tool.BaseTool, error)
	RestoreSkillRootsAt       func(ctx context.Context, sessionID SessionID, runID RunID, resumed bool)
	SkillCatalogBlockAt       func(ctx context.Context, tenantID string, policy SkillPolicy) string
	InstallApprovedProposalAt func(ctx context.Context, row RunQuestion) string
	DiscardInstallProposalAt  func(mediaRoot, tenantID, args string)
)

// 安装文案：waittools / questions 直接引用；WireSkills / init 用域常量覆盖。
var (
	skillInstallCanceledText = "用户取消了安装。"
	skillInstallUnknownText  = "安装结果未知（执行者中途退出），请查看技能列表；没出现就重新发起安装。"
)

// SetSkillInstallTexts 由组合根在 init 里覆盖成域常量（同字节）。
func SetSkillInstallTexts(canceled, unknown string) {
	if canceled != "" {
		skillInstallCanceledText = canceled
	}
	if unknown != "" {
		skillInstallUnknownText = unknown
	}
}

type noopSkillBox struct{}

func (noopSkillBox) Add(string, string) {}
func (noopSkillBox) List() []SkillRoot  { return nil }

// 下面一组薄封装保持旧名。

func newSkillBox() SkillBox {
	if NewSkillBoxAt == nil {
		return noopSkillBox{}
	}
	return NewSkillBoxAt()
}

func withSkillBox(ctx context.Context, b SkillBox) context.Context {
	if WithSkillBoxAt == nil || b == nil {
		return ctx
	}
	return WithSkillBoxAt(ctx, b)
}

func skillBoxFrom(ctx context.Context) SkillBox {
	if SkillBoxFromAt == nil {
		return nil
	}
	return SkillBoxFromAt(ctx)
}

func skillReadRoots(ctx context.Context) []string {
	if SkillReadRootsAt == nil {
		return nil
	}
	return SkillReadRootsAt(ctx)
}

func usedSkillName(ctx context.Context) string {
	if UsedSkillNameAt == nil {
		return ""
	}
	return UsedSkillNameAt(ctx)
}

func withSkillScope(ctx context.Context, p SkillPolicy) context.Context {
	if WithSkillScopeAt == nil {
		return ctx
	}
	return WithSkillScopeAt(ctx, p)
}

func normalizeSkillPolicy(p SkillPolicy) SkillPolicy {
	if NormalizeSkillPolicyAt == nil {
		if p.Mode != "allow" && p.Mode != "exclude" {
			return SkillPolicy{Mode: "inherit", Names: []string{}}
		}
		if p.Names == nil {
			p.Names = []string{}
		}
		return p
	}
	return NormalizeSkillPolicyAt(p)
}

func dropSkillTools(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool {
	if DropSkillToolsAt == nil {
		return tools
	}
	return DropSkillToolsAt(ctx, tools)
}

func newSkillTools(store *Store, mediaRoot string) ([]tool.BaseTool, error) {
	if NewSkillToolsAt == nil {
		return nil, errSkillsNotWired
	}
	cat := SkillsCatalog
	if cat == nil {
		return nil, errSkillsNotWired
	}
	_ = store
	return NewSkillToolsAt(cat, mediaRoot)
}

func (w *Worker) restoreSkillRoots(ctx context.Context, sessionID SessionID, runID RunID, resumed bool) {
	if RestoreSkillRootsAt != nil {
		RestoreSkillRootsAt(ctx, sessionID, runID, resumed)
	}
}

func (s *Server) skillCatalogBlock(ctx context.Context, tenantID string, policy SkillPolicy) string {
	if SkillCatalogBlockAt == nil {
		return ""
	}
	return SkillCatalogBlockAt(ctx, tenantID, policy)
}

func (s *Server) installApprovedProposal(ctx context.Context, row RunQuestion) string {
	if InstallApprovedProposalAt == nil {
		return "安装失败：技能域未装配"
	}
	return InstallApprovedProposalAt(ctx, row)
}

func discardInstallProposal(store *Store, mediaRoot, tenantID, args string) {
	_ = store
	if DiscardInstallProposalAt != nil {
		DiscardInstallProposalAt(mediaRoot, tenantID, args)
	}
}

// WireSkillsAPIForTest 是内核包内测试用的装配口（避免 import 域）。
// 组合根 WireSkills 走同一套注入点。
var WireSkillsAPIForTest func(store *Store, mediaRoot, systemSkillsDir string)

// AttachSkillsToServer 由组合根赋成 WireSkills；内核包内测试在造完 *Server 后调一次。
var AttachSkillsToServer func(store *Store, srv *Server)
