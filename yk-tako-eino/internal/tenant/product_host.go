package tenant

import (
	"context"

	"github.com/Ykworm/yk-tako-mem/modelconfig"

	"yk-tako-eino/internal/runengine"
)

// ProductHost 是控制面 HTTP（原 product_api.go）要内核做的事。
//
// 组合根用 *runengine.Store / *runengine.Server 适配；域不碰这两个类型。
type ProductHost interface {
	MediaRoot() string
	PublishEvent(ctx context.Context, tenantID, typ, id string)
	DeleteEvents(ctx context.Context, tenantID string)
	MemoryPorts() runengine.MemoryPorts
	ModelConfig() *modelconfig.Resolver
	HasModels() bool
	ResolveAgent(ctx context.Context, tenantID, userID, explicitRef, tenantRef, configRaw string, secrets map[string]string) (runengine.TenantBuilt, string, error)
	TmPushOrgSlotsFromTruth(orgID string)

	CreateTeamTenant(ctx context.Context, ownerID, name string) (runengine.Tenant, runengine.TenantMember, error)
	CreateWorkspace(ctx context.Context, tenantID, userID, name string) (runengine.Workspace, error)
	ListWorkspaces(ctx context.Context, tenantID, userID, scope string) ([]runengine.Workspace, error)
	VisibleWorkspace(ctx context.Context, id, tenantID, userID string) (runengine.Workspace, error)
	RenameWorkspace(ctx context.Context, tenantID, userID, id, name string) (runengine.Workspace, error)
	SetWorkspaceIcon(ctx context.Context, tenantID, userID, id, icon string) (runengine.Workspace, error)
	DeleteWorkspaceCascade(ctx context.Context, tenantID, userID, id string) error
	CleanupProjectStorage(ctx context.Context, tenantID, workspaceID string) error
	DeleteSession(ctx context.Context, tenantID, userID string, id runengine.SessionID) error
	ListUserTenants(ctx context.Context, userID string) ([]runengine.TenantListRow, error)
	GetTenant(ctx context.Context, id string) (runengine.Tenant, error)
	RenameTenant(ctx context.Context, id, name string) error
	ArchiveTenant(ctx context.Context, id string) error
	EnsureDevSession(ctx context.Context, p runengine.Principal) (runengine.SessionID, error)
	ListEffectiveAgents(ctx context.Context, tenantID, userID, kind string) ([]runengine.EffectiveAgent, error)
	AgentDefaultByID(ctx context.Context, id string) (runengine.AgentDefault, error)
	AgentDefaultByName(ctx context.Context, name string) (runengine.AgentDefault, error)
	TenantAgentByName(ctx context.Context, tenantID, name string) (runengine.TenantAgent, error)
	CreateAgent(ctx context.Context, row runengine.TenantAgent) (runengine.TenantAgent, error)
	VisibleAgent(ctx context.Context, tenantID, userID, id string) (runengine.TenantAgent, error)
	UpdateAgent(ctx context.Context, row runengine.TenantAgent) error
	DeleteAgent(ctx context.Context, tenantID, id string) error
	InsertAgents(ctx context.Context, rows []runengine.TenantAgent) ([]runengine.TenantAgent, error)
	TenantUsage(ctx context.Context, tenantID string) (tokens int64, live, maxRuns, maxSub int, daily, storage int64, err error)
	GetRuntimeConfig(ctx context.Context, tenantID string) (runengine.RuntimeConfig, error)
	PutRuntimeConfigWithOrgSlots(ctx context.Context, tenantID, userID string, cfg runengine.RuntimeConfig, writes []runengine.OrgSlotWrite) error
	RuntimeConfigRecord(ctx context.Context, tenantID string) (runengine.RuntimeConfig, string, error)
	CreateInvitation(ctx context.Context, tenantID, inviterID, email, role string) (runengine.TenantInvitation, string, error)
	ListTenantInvitations(ctx context.Context, tenantID string) ([]runengine.TenantInvitation, error)
	RevokeInvitation(ctx context.Context, tenantID, id string) error
	ListMyInvitations(ctx context.Context, email string) ([]runengine.TenantInvitation, error)
	AcceptInvitation(ctx context.Context, userID, email, id string) error
	DeclineInvitation(ctx context.Context, email, id string) error
	LookupInvitation(ctx context.Context, token string) (runengine.TenantInvitation, runengine.Tenant, error)
	RegisterByInvite(ctx context.Context, email, hash, inviteID string) (runengine.User, error)
}
