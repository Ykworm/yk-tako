package flow

// flow 测试二进制不包含 runengine 的 product_link_test init。
// 本文件把控制面 OpenProductRoutes / OpenProductDevHandlers 接到同一份域实现上。

import (
	"context"
	"errors"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/tenant"
)

func init() {
	runengine.OpenProductDevHandlers = flowOpenProductDev
	runengine.OpenProductRoutes = flowOpenProductRoutes
}

func flowOpenProductAPI(store *runengine.Store, srv *runengine.Server) *tenant.API {
	if store == nil || srv == nil {
		return nil
	}
	return tenant.NewAPI(
		tenant.NewStore(store.Postgres()),
		func() *modelconfig.Resolver { return store.ModelConfig() },
		nil, nil,
		flowProductHost{store: store, srv: srv},
	)
}

func flowOpenProductDev(store *runengine.Store, srv *runengine.Server) (func(*gin.Context), func(*gin.Context)) {
	api := flowOpenProductAPI(store, srv)
	if api == nil {
		return nil, nil
	}
	return api.PostDevMemory, api.GetDevMemoryFile
}

func flowOpenProductRoutes(store *runengine.Store, srv *runengine.Server) runengine.TenantRouteRegistrar {
	return flowOpenProductAPI(store, srv)
}

type flowProductHost struct {
	store *runengine.Store
	srv   *runengine.Server
}

func (h flowProductHost) MediaRoot() string { return h.srv.MediaRoot() }
func (h flowProductHost) PublishEvent(ctx context.Context, tenantID, typ, id string) {
	h.srv.PublishEventOn(ctx, tenantID, typ, id)
}
func (h flowProductHost) DeleteEvents(ctx context.Context, tenantID string) {
	h.store.DeleteEvents(ctx, tenantID)
}
func (h flowProductHost) MemoryPorts() runengine.MemoryPorts { return h.store.MemoryPortsOf() }
func (h flowProductHost) ModelConfig() *modelconfig.Resolver { return h.store.ModelConfig() }
func (h flowProductHost) HasModels() bool {
	return h.srv != nil && h.srv.WorkerModels() != nil
}
func (h flowProductHost) ResolveAgent(ctx context.Context, tenantID, userID, explicitRef, tenantRef, configRaw string, secrets map[string]string) (runengine.TenantBuilt, string, error) {
	m := h.srv.WorkerModels()
	if m == nil {
		return runengine.TenantBuilt{}, "", errors.New("models not wired")
	}
	return m.ResolveAgent(ctx, tenantID, userID, explicitRef, tenantRef, configRaw, secrets)
}
func (h flowProductHost) TmPushOrgSlotsFromTruth(orgID string) {
	runengine.TmPushOrgSlotsFromTruthAt(h.store, orgID)
}
func (h flowProductHost) CreateTeamTenant(ctx context.Context, ownerID, name string) (runengine.Tenant, runengine.TenantMember, error) {
	return h.store.CreateTeamTenant(ctx, ownerID, name)
}
func (h flowProductHost) CreateWorkspace(ctx context.Context, tenantID, userID, name string) (runengine.Workspace, error) {
	return h.store.CreateWorkspace(ctx, tenantID, userID, name)
}
func (h flowProductHost) ListWorkspaces(ctx context.Context, tenantID, userID, scope string) ([]runengine.Workspace, error) {
	return h.store.ListWorkspaces(ctx, tenantID, userID, scope)
}
func (h flowProductHost) VisibleWorkspace(ctx context.Context, id, tenantID, userID string) (runengine.Workspace, error) {
	return h.store.VisibleWorkspace(ctx, id, tenantID, userID)
}
func (h flowProductHost) RenameWorkspace(ctx context.Context, tenantID, userID, id, name string) (runengine.Workspace, error) {
	return h.store.RenameWorkspace(ctx, tenantID, userID, id, name)
}
func (h flowProductHost) SetWorkspaceIcon(ctx context.Context, tenantID, userID, id, icon string) (runengine.Workspace, error) {
	return h.store.SetWorkspaceIcon(ctx, tenantID, userID, id, icon)
}
func (h flowProductHost) DeleteWorkspaceCascade(ctx context.Context, tenantID, userID, id string) error {
	return h.store.DeleteWorkspaceCascade(ctx, tenantID, userID, id)
}
func (h flowProductHost) CleanupProjectStorage(ctx context.Context, tenantID, workspaceID string) error {
	return h.store.CleanupProjectStorage(ctx, tenantID, workspaceID)
}
func (h flowProductHost) DeleteSession(ctx context.Context, tenantID, userID string, id runengine.SessionID) error {
	return h.store.DeleteSession(ctx, tenantID, userID, id)
}
func (h flowProductHost) ListUserTenants(ctx context.Context, userID string) ([]runengine.TenantListRow, error) {
	return h.store.ListUserTenants(ctx, userID)
}
func (h flowProductHost) GetTenant(ctx context.Context, id string) (runengine.Tenant, error) {
	return h.store.GetTenant(ctx, id)
}
func (h flowProductHost) RenameTenant(ctx context.Context, id, name string) error {
	return h.store.RenameTenant(ctx, id, name)
}
func (h flowProductHost) ArchiveTenant(ctx context.Context, id string) error {
	return h.store.ArchiveTenant(ctx, id)
}
func (h flowProductHost) EnsureDevSession(ctx context.Context, p runengine.Principal) (runengine.SessionID, error) {
	return h.store.EnsureDevSession(ctx, p)
}
func (h flowProductHost) ListEffectiveAgents(ctx context.Context, tenantID, userID, kind string) ([]runengine.EffectiveAgent, error) {
	return h.store.ListEffectiveAgents(ctx, tenantID, userID, kind)
}
func (h flowProductHost) AgentDefaultByID(ctx context.Context, id string) (runengine.AgentDefault, error) {
	return h.store.AgentDefaultByID(ctx, id)
}
func (h flowProductHost) AgentDefaultByName(ctx context.Context, name string) (runengine.AgentDefault, error) {
	return h.store.AgentDefaultByName(ctx, name)
}
func (h flowProductHost) TenantAgentByName(ctx context.Context, tenantID, name string) (runengine.TenantAgent, error) {
	return h.store.TenantAgentByName(ctx, tenantID, name)
}
func (h flowProductHost) CreateAgent(ctx context.Context, row runengine.TenantAgent) (runengine.TenantAgent, error) {
	return h.store.CreateAgent(ctx, row)
}
func (h flowProductHost) VisibleAgent(ctx context.Context, tenantID, userID, id string) (runengine.TenantAgent, error) {
	return h.store.VisibleAgent(ctx, tenantID, userID, id)
}
func (h flowProductHost) UpdateAgent(ctx context.Context, row runengine.TenantAgent) error {
	return h.store.UpdateAgent(ctx, row)
}
func (h flowProductHost) DeleteAgent(ctx context.Context, tenantID, id string) error {
	return h.store.DeleteAgent(ctx, tenantID, id)
}
func (h flowProductHost) InsertAgents(ctx context.Context, rows []runengine.TenantAgent) ([]runengine.TenantAgent, error) {
	return h.store.InsertAgents(ctx, rows)
}
func (h flowProductHost) TenantUsage(ctx context.Context, tenantID string) (int64, int, int, int, int64, int64, error) {
	return h.store.TenantUsage(ctx, tenantID)
}
func (h flowProductHost) GetRuntimeConfig(ctx context.Context, tenantID string) (runengine.RuntimeConfig, error) {
	return h.store.GetRuntimeConfig(ctx, tenantID)
}
func (h flowProductHost) PutRuntimeConfigWithOrgSlots(ctx context.Context, tenantID, userID string, cfg runengine.RuntimeConfig, writes []runengine.OrgSlotWrite) error {
	return h.store.PutRuntimeConfigWithOrgSlots(ctx, tenantID, userID, cfg, writes)
}
func (h flowProductHost) RuntimeConfigRecord(ctx context.Context, tenantID string) (runengine.RuntimeConfig, string, error) {
	return h.store.RuntimeConfigRecord(ctx, tenantID)
}
func (h flowProductHost) CreateInvitation(ctx context.Context, tenantID, inviterID, email, role string) (runengine.TenantInvitation, string, error) {
	return h.store.CreateInvitation(ctx, tenantID, inviterID, email, role)
}
func (h flowProductHost) ListTenantInvitations(ctx context.Context, tenantID string) ([]runengine.TenantInvitation, error) {
	return h.store.ListTenantInvitations(ctx, tenantID)
}
func (h flowProductHost) RevokeInvitation(ctx context.Context, tenantID, id string) error {
	return h.store.RevokeInvitation(ctx, tenantID, id)
}
func (h flowProductHost) ListMyInvitations(ctx context.Context, email string) ([]runengine.TenantInvitation, error) {
	return h.store.ListMyInvitations(ctx, email)
}
func (h flowProductHost) AcceptInvitation(ctx context.Context, userID, email, id string) error {
	return h.store.AcceptInvitation(ctx, userID, email, id)
}
func (h flowProductHost) DeclineInvitation(ctx context.Context, email, id string) error {
	return h.store.DeclineInvitation(ctx, email, id)
}
func (h flowProductHost) LookupInvitation(ctx context.Context, token string) (runengine.TenantInvitation, runengine.Tenant, error) {
	return h.store.LookupInvitation(ctx, token)
}
func (h flowProductHost) RegisterByInvite(ctx context.Context, email, hash, inviteID string) (runengine.User, error) {
	return h.store.RegisterByInvite(ctx, email, hash, inviteID)
}

var _ tenant.ProductHost = flowProductHost{}
