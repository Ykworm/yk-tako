package runengine_test

import (
	"context"
	"errors"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/tenant"
)

func init() {
	runengine.OpenProductDevHandlers = openProductDev
	runengine.OpenProductRoutes = openProductRoutes
}

func openProductAPI(store *runengine.Store, srv *runengine.Server) *tenant.API {
	if store == nil || srv == nil {
		return nil
	}
	return tenant.NewAPI(
		tenant.NewStore(store.Postgres()),
		func() *modelconfig.Resolver { return store.ModelConfig() },
		nil, nil,
		productHost{store: store, srv: srv},
	)
}

func openProductDev(store *runengine.Store, srv *runengine.Server) (func(*gin.Context), func(*gin.Context)) {
	api := openProductAPI(store, srv)
	if api == nil {
		return nil, nil
	}
	return api.PostDevMemory, api.GetDevMemoryFile
}

func openProductRoutes(store *runengine.Store, srv *runengine.Server) runengine.TenantRouteRegistrar {
	return openProductAPI(store, srv)
}

// productHost 把 *Store / *Server 适配成租户控制面要的 ProductHost。
type productHost struct {
	store *runengine.Store
	srv   *runengine.Server
}

func (h productHost) MediaRoot() string { return h.srv.MediaRoot() }

func (h productHost) PublishEvent(ctx context.Context, tenantID, typ, id string) {
	h.srv.PublishEventOn(ctx, tenantID, typ, id)
}

func (h productHost) DeleteEvents(ctx context.Context, tenantID string) {
	h.store.DeleteEvents(ctx, tenantID)
}

func (h productHost) MemoryPorts() runengine.MemoryPorts { return h.store.MemoryPortsOf() }

func (h productHost) ModelConfig() *modelconfig.Resolver { return h.store.ModelConfig() }

func (h productHost) HasModels() bool {
	return h.srv != nil && h.srv.WorkerModels() != nil
}

func (h productHost) ResolveAgent(ctx context.Context, tenantID, userID, explicitRef, tenantRef, configRaw string, secrets map[string]string) (runengine.TenantBuilt, string, error) {
	m := h.srv.WorkerModels()
	if m == nil {
		return runengine.TenantBuilt{}, "", errors.New("models not wired")
	}
	return m.ResolveAgent(ctx, tenantID, userID, explicitRef, tenantRef, configRaw, secrets)
}

func (h productHost) TmPushOrgSlotsFromTruth(orgID string) {
	runengine.TmPushOrgSlotsFromTruthAt(h.store, orgID)
}

func (h productHost) CreateTeamTenant(ctx context.Context, ownerID, name string) (runengine.Tenant, runengine.TenantMember, error) {
	return h.store.CreateTeamTenant(ctx, ownerID, name)
}
func (h productHost) CreateWorkspace(ctx context.Context, tenantID, userID, name string) (runengine.Workspace, error) {
	return h.store.CreateWorkspace(ctx, tenantID, userID, name)
}
func (h productHost) ListWorkspaces(ctx context.Context, tenantID, userID, scope string) ([]runengine.Workspace, error) {
	return h.store.ListWorkspaces(ctx, tenantID, userID, scope)
}
func (h productHost) VisibleWorkspace(ctx context.Context, id, tenantID, userID string) (runengine.Workspace, error) {
	return h.store.VisibleWorkspace(ctx, id, tenantID, userID)
}
func (h productHost) RenameWorkspace(ctx context.Context, tenantID, userID, id, name string) (runengine.Workspace, error) {
	return h.store.RenameWorkspace(ctx, tenantID, userID, id, name)
}
func (h productHost) SetWorkspaceIcon(ctx context.Context, tenantID, userID, id, icon string) (runengine.Workspace, error) {
	return h.store.SetWorkspaceIcon(ctx, tenantID, userID, id, icon)
}
func (h productHost) DeleteWorkspaceCascade(ctx context.Context, tenantID, userID, id string) error {
	return h.store.DeleteWorkspaceCascade(ctx, tenantID, userID, id)
}
func (h productHost) CleanupProjectStorage(ctx context.Context, tenantID, workspaceID string) error {
	return h.store.CleanupProjectStorage(ctx, tenantID, workspaceID)
}
func (h productHost) DeleteSession(ctx context.Context, tenantID, userID string, id runengine.SessionID) error {
	return h.store.DeleteSession(ctx, tenantID, userID, id)
}
func (h productHost) ListUserTenants(ctx context.Context, userID string) ([]runengine.TenantListRow, error) {
	return h.store.ListUserTenants(ctx, userID)
}
func (h productHost) GetTenant(ctx context.Context, id string) (runengine.Tenant, error) {
	return h.store.GetTenant(ctx, id)
}
func (h productHost) RenameTenant(ctx context.Context, id, name string) error {
	return h.store.RenameTenant(ctx, id, name)
}
func (h productHost) ArchiveTenant(ctx context.Context, id string) error {
	return h.store.ArchiveTenant(ctx, id)
}
func (h productHost) EnsureDevSession(ctx context.Context, p runengine.Principal) (runengine.SessionID, error) {
	return h.store.EnsureDevSession(ctx, p)
}
func (h productHost) ListEffectiveAgents(ctx context.Context, tenantID, userID, kind string) ([]runengine.EffectiveAgent, error) {
	return h.store.ListEffectiveAgents(ctx, tenantID, userID, kind)
}
func (h productHost) AgentDefaultByID(ctx context.Context, id string) (runengine.AgentDefault, error) {
	return h.store.AgentDefaultByID(ctx, id)
}
func (h productHost) AgentDefaultByName(ctx context.Context, name string) (runengine.AgentDefault, error) {
	return h.store.AgentDefaultByName(ctx, name)
}
func (h productHost) TenantAgentByName(ctx context.Context, tenantID, name string) (runengine.TenantAgent, error) {
	return h.store.TenantAgentByName(ctx, tenantID, name)
}
func (h productHost) CreateAgent(ctx context.Context, row runengine.TenantAgent) (runengine.TenantAgent, error) {
	return h.store.CreateAgent(ctx, row)
}
func (h productHost) VisibleAgent(ctx context.Context, tenantID, userID, id string) (runengine.TenantAgent, error) {
	return h.store.VisibleAgent(ctx, tenantID, userID, id)
}
func (h productHost) UpdateAgent(ctx context.Context, row runengine.TenantAgent) error {
	return h.store.UpdateAgent(ctx, row)
}
func (h productHost) DeleteAgent(ctx context.Context, tenantID, id string) error {
	return h.store.DeleteAgent(ctx, tenantID, id)
}
func (h productHost) InsertAgents(ctx context.Context, rows []runengine.TenantAgent) ([]runengine.TenantAgent, error) {
	return h.store.InsertAgents(ctx, rows)
}
func (h productHost) TenantUsage(ctx context.Context, tenantID string) (int64, int, int, int, int64, int64, error) {
	return h.store.TenantUsage(ctx, tenantID)
}
func (h productHost) GetRuntimeConfig(ctx context.Context, tenantID string) (runengine.RuntimeConfig, error) {
	return h.store.GetRuntimeConfig(ctx, tenantID)
}
func (h productHost) PutRuntimeConfigWithOrgSlots(ctx context.Context, tenantID, userID string, cfg runengine.RuntimeConfig, writes []runengine.OrgSlotWrite) error {
	return h.store.PutRuntimeConfigWithOrgSlots(ctx, tenantID, userID, cfg, writes)
}
func (h productHost) RuntimeConfigRecord(ctx context.Context, tenantID string) (runengine.RuntimeConfig, string, error) {
	return h.store.RuntimeConfigRecord(ctx, tenantID)
}
func (h productHost) CreateInvitation(ctx context.Context, tenantID, inviterID, email, role string) (runengine.TenantInvitation, string, error) {
	return h.store.CreateInvitation(ctx, tenantID, inviterID, email, role)
}
func (h productHost) ListTenantInvitations(ctx context.Context, tenantID string) ([]runengine.TenantInvitation, error) {
	return h.store.ListTenantInvitations(ctx, tenantID)
}
func (h productHost) RevokeInvitation(ctx context.Context, tenantID, id string) error {
	return h.store.RevokeInvitation(ctx, tenantID, id)
}
func (h productHost) ListMyInvitations(ctx context.Context, email string) ([]runengine.TenantInvitation, error) {
	return h.store.ListMyInvitations(ctx, email)
}
func (h productHost) AcceptInvitation(ctx context.Context, userID, email, id string) error {
	return h.store.AcceptInvitation(ctx, userID, email, id)
}
func (h productHost) DeclineInvitation(ctx context.Context, email, id string) error {
	return h.store.DeclineInvitation(ctx, email, id)
}
func (h productHost) LookupInvitation(ctx context.Context, token string) (runengine.TenantInvitation, runengine.Tenant, error) {
	return h.store.LookupInvitation(ctx, token)
}
func (h productHost) RegisterByInvite(ctx context.Context, email, hash, inviteID string) (runengine.User, error) {
	return h.store.RegisterByInvite(ctx, email, hash, inviteID)
}

var _ tenant.ProductHost = productHost{}
