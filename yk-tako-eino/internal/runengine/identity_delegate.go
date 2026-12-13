package runengine

// 身份面迁到 internal/tenant 之后，product_api / durable_store / 测试 / main 仍调 s.Xxx。
// 这些方法改成委托：优先用打开这套库时绑上的实现，否则用包级 AuthIdentity。
// 两边都没有就回明确错误，不静默打到另一套库。

import (
	"context"
	"errors"
	"log"
	"time"
)

var errAuthIdentityUnwired = errors.New("租户身份面未装配")

// UseAuthIdentity 把这套库的身份面实现记在 Store 上。
func (s *Store) UseAuthIdentity(id AuthStore) {
	if s != nil {
		s.authIdentity = id
	}
}

func (s *Store) identity() (AuthStore, error) {
	var id AuthStore
	if s != nil {
		id = s.authIdentity
	}
	if id == nil {
		id = AuthIdentity
	}
	if id == nil {
		return nil, errAuthIdentityUnwired
	}
	return id, nil
}

// identitySurface 是成员面、会话撤销与环境密钥同步。AuthStore 只有 auth.go 的 18 个方法，
// 这几项在具体实现上，薄封装断言出来。
type identitySurface interface {
	AuthStore
	RevokeUserTenantRefresh(ctx context.Context, userID, tenantID string) error
	RevokeUserWebSessions(ctx context.Context, userID string) error
	ListMembers(ctx context.Context, tenantID string) ([]MemberRow, error)
	AddMemberByEmail(ctx context.Context, tenantID, email, role string, actor principal) (MemberRow, error)
	UpdateMemberRole(ctx context.Context, tenantID, userID, role string, actor principal) (MemberRow, error)
	RemoveMember(ctx context.Context, tenantID, userID string, actor principal) error
	LeaveTenant(ctx context.Context, tenantID, userID string, actor principal) error
	TransferOwner(ctx context.Context, tenantID, targetUserID string, actor principal) error
	ListAllTenants(ctx context.Context) ([]Tenant, error)
	ListUsers(ctx context.Context) ([]User, error)
	BootstrapSystemAdmin(ctx context.Context, email string) (bool, error)
	SetSystemAdmin(ctx context.Context, userID string, on bool, actor principal) error
	ListAudit(ctx context.Context, tenantID string, platform bool, limit int) ([]AuditLog, error)
	SyncEnvRuntimeForEmail(ctx context.Context, email, modelRef string, environ []string) (int, error)
	SyncEnvRuntimeFromDevEnv(ctx context.Context, modelRef string) (int, error)
	SyncEnvAPIKeysForEmail(ctx context.Context, email string, environ []string) (int, error)
}

func (s *Store) identitySurface() (identitySurface, error) {
	id, err := s.identity()
	if err != nil {
		return nil, err
	}
	surface, ok := id.(identitySurface)
	if !ok {
		return nil, errAuthIdentityUnwired
	}
	return surface, nil
}

func (s *Store) Signup(ctx context.Context, email, hash string) (User, Tenant, TenantMember, error) {
	id, err := s.identity()
	if err != nil {
		return User{}, Tenant{}, TenantMember{}, err
	}
	return id.Signup(ctx, email, hash)
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (User, error) {
	id, err := s.identity()
	if err != nil {
		return User{}, err
	}
	return id.GetUserByEmail(ctx, email)
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (User, error) {
	id, err := s.identity()
	if err != nil {
		return User{}, err
	}
	return id.GetUserByUsername(ctx, username)
}

func (s *Store) GetUserByID(ctx context.Context, id string) (User, error) {
	idStore, err := s.identity()
	if err != nil {
		return User{}, err
	}
	return idStore.GetUserByID(ctx, id)
}

func (s *Store) GetTenant(ctx context.Context, id string) (Tenant, error) {
	idStore, err := s.identity()
	if err != nil {
		return Tenant{}, err
	}
	return idStore.GetTenant(ctx, id)
}

func (s *Store) ListMemberships(ctx context.Context, userID string) ([]MemberListing, error) {
	id, err := s.identity()
	if err != nil {
		return nil, err
	}
	return id.ListMemberships(ctx, userID)
}

func (s *Store) ActiveTenantFor(ctx context.Context, user User) (Tenant, MemberListing, []MemberListing, error) {
	id, err := s.identity()
	if err != nil {
		return Tenant{}, MemberListing{}, nil, err
	}
	return id.ActiveTenantFor(ctx, user)
}

func (s *Store) HasActiveMembership(ctx context.Context, userID, tenantID string) (bool, error) {
	id, err := s.identity()
	if err != nil {
		return false, err
	}
	return id.HasActiveMembership(ctx, userID, tenantID)
}

func (s *Store) IssueRefreshToken(ctx context.Context, userID, tenantID string, ttl time.Duration) (string, error) {
	id, err := s.identity()
	if err != nil {
		return "", err
	}
	return id.IssueRefreshToken(ctx, userID, tenantID, ttl)
}

func (s *Store) RotateRefreshToken(ctx context.Context, presentedHash string, ttl time.Duration) (string, string, error) {
	id, err := s.identity()
	if err != nil {
		return "", "", err
	}
	return id.RotateRefreshToken(ctx, presentedHash, ttl)
}

func (s *Store) SwitchDefaultTenant(ctx context.Context, userID, tenantID, presentedHash string) error {
	id, err := s.identity()
	if err != nil {
		return err
	}
	return id.SwitchDefaultTenant(ctx, userID, tenantID, presentedHash)
}

func (s *Store) RevokeUserRefreshTokens(ctx context.Context, userID string) error {
	id, err := s.identity()
	if err != nil {
		return err
	}
	return id.RevokeUserRefreshTokens(ctx, userID)
}

func (s *Store) CreateWebSession(ctx context.Context, userID, tenantID string, ttl time.Duration) (string, error) {
	id, err := s.identity()
	if err != nil {
		return "", err
	}
	return id.CreateWebSession(ctx, userID, tenantID, ttl)
}

func (s *Store) GetActiveWebSession(ctx context.Context, id string) (WebSession, error) {
	idStore, err := s.identity()
	if err != nil {
		return WebSession{}, err
	}
	return idStore.GetActiveWebSession(ctx, id)
}

func (s *Store) TouchWebSession(ctx context.Context, id string, ttl time.Duration) {
	idStore, err := s.identity()
	if err != nil {
		log.Printf("web session touch skipped: %v", err)
		return
	}
	idStore.TouchWebSession(ctx, id, ttl)
}

func (s *Store) RevokeWebSession(ctx context.Context, id string) error {
	idStore, err := s.identity()
	if err != nil {
		return err
	}
	return idStore.RevokeWebSession(ctx, id)
}

func (s *Store) SwitchWebSessionTenant(ctx context.Context, userID, oldSID, tenantID string, ttl time.Duration) (string, error) {
	id, err := s.identity()
	if err != nil {
		return "", err
	}
	return id.SwitchWebSessionTenant(ctx, userID, oldSID, tenantID, ttl)
}

func (s *Store) CreateTeamTenant(ctx context.Context, ownerID, name string) (Tenant, TenantMember, error) {
	id, err := s.identity()
	if err != nil {
		return Tenant{}, TenantMember{}, err
	}
	return id.CreateTeamTenant(ctx, ownerID, name)
}

func (s *Store) RevokeUserTenantRefresh(ctx context.Context, userID, tenantID string) error {
	id, err := s.identitySurface()
	if err != nil {
		return err
	}
	return id.RevokeUserTenantRefresh(ctx, userID, tenantID)
}

func (s *Store) RevokeUserWebSessions(ctx context.Context, userID string) error {
	id, err := s.identitySurface()
	if err != nil {
		return err
	}
	return id.RevokeUserWebSessions(ctx, userID)
}

func (s *Store) ListMembers(ctx context.Context, tenantID string) ([]MemberRow, error) {
	id, err := s.identitySurface()
	if err != nil {
		return nil, err
	}
	return id.ListMembers(ctx, tenantID)
}

func (s *Store) AddMemberByEmail(ctx context.Context, tenantID, email, role string, actor principal) (MemberRow, error) {
	id, err := s.identitySurface()
	if err != nil {
		return MemberRow{}, err
	}
	return id.AddMemberByEmail(ctx, tenantID, email, role, actor)
}

func (s *Store) UpdateMemberRole(ctx context.Context, tenantID, userID, role string, actor principal) (MemberRow, error) {
	id, err := s.identitySurface()
	if err != nil {
		return MemberRow{}, err
	}
	return id.UpdateMemberRole(ctx, tenantID, userID, role, actor)
}

func (s *Store) RemoveMember(ctx context.Context, tenantID, userID string, actor principal) error {
	id, err := s.identitySurface()
	if err != nil {
		return err
	}
	return id.RemoveMember(ctx, tenantID, userID, actor)
}

func (s *Store) LeaveTenant(ctx context.Context, tenantID, userID string, actor principal) error {
	id, err := s.identitySurface()
	if err != nil {
		return err
	}
	return id.LeaveTenant(ctx, tenantID, userID, actor)
}

func (s *Store) TransferOwner(ctx context.Context, tenantID, targetUserID string, actor principal) error {
	id, err := s.identitySurface()
	if err != nil {
		return err
	}
	return id.TransferOwner(ctx, tenantID, targetUserID, actor)
}

func (s *Store) ListAllTenants(ctx context.Context) ([]Tenant, error) {
	id, err := s.identitySurface()
	if err != nil {
		return nil, err
	}
	return id.ListAllTenants(ctx)
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	id, err := s.identitySurface()
	if err != nil {
		return nil, err
	}
	return id.ListUsers(ctx)
}

func (s *Store) BootstrapSystemAdmin(ctx context.Context, email string) (bool, error) {
	id, err := s.identitySurface()
	if err != nil {
		return false, err
	}
	return id.BootstrapSystemAdmin(ctx, email)
}

func (s *Store) SetSystemAdmin(ctx context.Context, userID string, on bool, actor principal) error {
	id, err := s.identitySurface()
	if err != nil {
		return err
	}
	return id.SetSystemAdmin(ctx, userID, on, actor)
}

func (s *Store) ListAudit(ctx context.Context, tenantID string, platform bool, limit int) ([]AuditLog, error) {
	id, err := s.identitySurface()
	if err != nil {
		return nil, err
	}
	return id.ListAudit(ctx, tenantID, platform, limit)
}

func (s *Store) SyncEnvRuntimeForEmail(ctx context.Context, email, modelRef string, environ []string) (int, error) {
	if s == nil {
		return 0, nil
	}
	id, err := s.identitySurface()
	if err != nil {
		return 0, err
	}
	return id.SyncEnvRuntimeForEmail(ctx, email, modelRef, environ)
}

func (s *Store) SyncEnvRuntimeFromDevEnv(ctx context.Context, modelRef string) (int, error) {
	id, err := s.identitySurface()
	if err != nil {
		return 0, err
	}
	return id.SyncEnvRuntimeFromDevEnv(ctx, modelRef)
}

func (s *Store) SyncEnvAPIKeysForEmail(ctx context.Context, email string, environ []string) (int, error) {
	id, err := s.identitySurface()
	if err != nil {
		return 0, err
	}
	return id.SyncEnvAPIKeysForEmail(ctx, email, environ)
}
