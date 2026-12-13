package runengine_test

// 内核包内测试不能 import 租户域（域 import 内核 → 导入环）。
// 身份面接线放在外部测试包的 init：go test 会先跑完它，包内测试看到的工厂与生产同一份。

import (
	"context"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/tenant"
)

func init() {
	runengine.OpenAuthIdentity = func(db *gorm.DB) runengine.AuthStore {
		return tenant.NewStore(db)
	}
}

// identitySurfaceCheck 与内核薄封装断言的方法集同一份。少一个方法，这里编不过。
type identitySurfaceCheck interface {
	runengine.AuthStore
	RevokeUserTenantRefresh(ctx context.Context, userID, tenantID string) error
	RevokeUserWebSessions(ctx context.Context, userID string) error
	ListMembers(ctx context.Context, tenantID string) ([]runengine.MemberRow, error)
	AddMemberByEmail(ctx context.Context, tenantID, email, role string, actor runengine.Principal) (runengine.MemberRow, error)
	UpdateMemberRole(ctx context.Context, tenantID, userID, role string, actor runengine.Principal) (runengine.MemberRow, error)
	RemoveMember(ctx context.Context, tenantID, userID string, actor runengine.Principal) error
	LeaveTenant(ctx context.Context, tenantID, userID string, actor runengine.Principal) error
	TransferOwner(ctx context.Context, tenantID, targetUserID string, actor runengine.Principal) error
	ListAllTenants(ctx context.Context) ([]runengine.Tenant, error)
	ListUsers(ctx context.Context) ([]runengine.User, error)
	BootstrapSystemAdmin(ctx context.Context, email string) (bool, error)
	SetSystemAdmin(ctx context.Context, userID string, on bool, actor runengine.Principal) error
	ListAudit(ctx context.Context, tenantID string, platform bool, limit int) ([]runengine.AuditLog, error)
	SyncEnvRuntimeForEmail(ctx context.Context, email, modelRef string, environ []string) (int, error)
	SyncEnvRuntimeFromDevEnv(ctx context.Context, modelRef string) (int, error)
	SyncEnvAPIKeysForEmail(ctx context.Context, email string, environ []string) (int, error)
}

var _ identitySurfaceCheck = (*tenant.Store)(nil)
