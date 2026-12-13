package runengine

// 身份面的行模型与共用词汇留在内核。
//
// pgstore / durable 的建表清单直接列出这些类型；auth.go 与 product_store 也在读写。
// 身份面的行为（注册、成员、会话、审计写入）在 internal/tenant，经 AuthIdentity 接回来。

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
)

var (
	ErrEmailTaken     = errors.New("email taken")
	ErrRefreshInvalid = errors.New("refresh invalid")
	ErrNotMember      = errors.New("not a member")
	ErrLastOwner      = errors.New("last owner")
	ErrLastAdmin      = errors.New("last admin")
	ErrBadRole        = errors.New("bad role")
	ErrAlreadyMember  = errors.New("already member")
)

type User struct {
	ID string `gorm:"primaryKey"`
	// Username 可选：空串表示没设。登录名全局唯一，所以只能用部分唯一索引——
	// 普通唯一索引会把所有未设用户名的空串也当成重复。
	Username        string `gorm:"not null;default:'';uniqueIndex:users_username,where:username <> ''"`
	Email           string `gorm:"not null;uniqueIndex"`
	PasswordHash    string `gorm:"not null"`
	IsSystemAdmin   bool   `gorm:"not null"`
	Disabled        bool   `gorm:"not null"`
	TokenVersion    int    `gorm:"not null"`
	DefaultTenantID *string
	CreatedAt       time.Time `gorm:"not null"`
}

func (User) TableName() string { return "users" }

type Tenant struct {
	ID                string    `gorm:"primaryKey"`
	Kind              string    `gorm:"not null"`
	Name              string    `gorm:"not null"`
	Status            string    `gorm:"not null"`
	Plan              string    `gorm:"not null"`
	CreatedBy         string    `gorm:"not null"`
	CreatedAt         time.Time `gorm:"not null"`
	MaxConcurrentRuns int       `gorm:"not null;default:8"`
	MaxSubagents      int       `gorm:"not null;default:8"`
	DailyTokens       int64     `gorm:"not null;default:0"`
	MaxStorageBytes   int64     `gorm:"not null;default:0"`
}

func (Tenant) TableName() string { return "tenants" }

// TenantUsageDaily 按租户按天累计 token。0 额度表示不限制。
type TenantUsageDaily struct {
	TenantID string `gorm:"primaryKey"`
	Day      string `gorm:"primaryKey"`
	Tokens   int64  `gorm:"not null;default:0"`
}

func (TenantUsageDaily) TableName() string { return "tenant_usage_daily" }

type TenantMember struct {
	TenantID  string    `gorm:"primaryKey"`
	UserID    string    `gorm:"primaryKey"`
	Role      string    `gorm:"not null"`
	Status    string    `gorm:"not null"`
	InvitedBy string    `gorm:"not null;default:''"`
	JoinedAt  time.Time `gorm:"not null"`
}

func (TenantMember) TableName() string { return "tenant_members" }

type RefreshToken struct {
	ID         string    `gorm:"primaryKey"`
	UserID     string    `gorm:"not null;index"`
	TokenHash  string    `gorm:"not null;uniqueIndex"`
	FamilyID   string    `gorm:"not null;index"`
	TenantID   string    `gorm:"not null;default:'';index"`
	ExpiresAt  time.Time `gorm:"not null"`
	RevokedAt  *time.Time
	ReplacedBy string    `gorm:"not null;default:''"`
	CreatedAt  time.Time `gorm:"not null"`
}

func (RefreshToken) TableName() string { return "refresh_tokens" }

// MemberListing 是某个用户仍有效的成员身份，带上工作区名字供登录和 /me 列出。
type MemberListing struct {
	TenantID   string
	TenantName string
	Role       string
	Kind       string
}

// WebSession 一行一个浏览器会话。id 即 cookie tako_session 的值。
type WebSession struct {
	ID         string    `gorm:"primaryKey"`
	UserID     string    `gorm:"not null;index"`
	TenantID   string    `gorm:"not null;index"` // active workspace
	CreatedAt  time.Time `gorm:"not null"`
	LastSeenAt time.Time `gorm:"not null"`
	ExpiresAt  time.Time `gorm:"not null"`
	RevokedAt  *time.Time
}

func (WebSession) TableName() string { return "web_sessions" }

// AuditLog 记下成员、角色和平台管理员的变更。tenant_id 空 = 平台事件，租户审计看不到。
type AuditLog struct {
	ID          string    `gorm:"primaryKey"`
	TenantID    string    `gorm:"not null;default:'';index:audit_log_tenant_created,priority:1"`
	ActorUserID string    `gorm:"not null"`
	ActorRole   string    `gorm:"not null;default:''"`
	Action      string    `gorm:"not null"`
	TargetType  string    `gorm:"not null"`
	TargetID    string    `gorm:"not null"`
	Outcome     string    `gorm:"not null"`
	Details     string    `gorm:"not null;default:''"`
	CreatedAt   time.Time `gorm:"not null;index:audit_log_tenant_created,priority:2"`
}

func (AuditLog) TableName() string { return "audit_log" }

type MemberRow struct {
	UserID   string
	Email    string
	Role     string
	Status   string
	JoinedAt time.Time
}

func roleRank(role string) int {
	switch role {
	case "owner":
		return 40
	case "admin":
		return 30
	case "member":
		return 20
	case "viewer":
		return 10
	default:
		return 0
	}
}

func assignableRole(role string) bool {
	return role == "admin" || role == "member" || role == "viewer"
}

// AssignableRole 是给身份面用的薄封装：能被邀请 / 改成的角色只有这一份词表。
func AssignableRole(role string) bool { return assignableRole(role) }

// RoleRank 是角色高低（owner > admin > member > viewer）。模型宿主代配一格时用同一份。
func RoleRank(role string) int { return roleRank(role) }

func hashRefresh(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// HashRefresh 是给身份面用的薄封装：refresh 摘要算法只有这一份。
func HashRefresh(raw string) string { return hashRefresh(raw) }
