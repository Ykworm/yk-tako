package tenant

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"yk-tako-eino/internal/runengine"
)

func (s *Store) Signup(ctx context.Context, email, hash string) (runengine.User, runengine.Tenant, runengine.TenantMember, error) {
	uid, err := runengine.NewRowID("u_")
	if err != nil {
		return runengine.User{}, runengine.Tenant{}, runengine.TenantMember{}, err
	}
	tid, err := runengine.NewRowID("t_")
	if err != nil {
		return runengine.User{}, runengine.Tenant{}, runengine.TenantMember{}, err
	}
	now := time.Now()
	local := email
	if i := strings.IndexByte(email, '@'); i > 0 {
		local = email[:i]
	}
	user := runengine.User{ID: uid, Email: email, PasswordHash: hash, CreatedAt: now}
	tenant := runengine.Tenant{ID: tid, Kind: "personal", Name: local, Status: "active", Plan: "free", CreatedBy: uid, CreatedAt: now}
	member := runengine.TenantMember{TenantID: tid, UserID: uid, Role: "owner", Status: "active", JoinedAt: now}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&user).Error; err != nil {
			if runengine.IsUniqueViolation(err) {
				return runengine.ErrEmailTaken
			}
			return err
		}
		if err := tx.Create(&tenant).Error; err != nil {
			return err
		}
		if err := tx.Create(&member).Error; err != nil {
			return err
		}
		return tx.Model(&runengine.User{}).Where("id = ?", uid).Update("default_tenant_id", tid).Error
	})
	if err != nil {
		return runengine.User{}, runengine.Tenant{}, runengine.TenantMember{}, err
	}
	user.DefaultTenantID = &tid
	return user, tenant, member, nil
}

func (s *Store) CreateTeamTenant(ctx context.Context, ownerID, name string) (runengine.Tenant, runengine.TenantMember, error) {
	tid, err := runengine.NewRowID("t_")
	if err != nil {
		return runengine.Tenant{}, runengine.TenantMember{}, err
	}
	now := time.Now()
	tenant := runengine.Tenant{ID: tid, Kind: "team", Name: name, Status: "active", Plan: "free", CreatedBy: ownerID, CreatedAt: now}
	member := runengine.TenantMember{TenantID: tid, UserID: ownerID, Role: "owner", Status: "active", JoinedAt: now}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&tenant).Error; err != nil {
			return err
		}
		if err := tx.Create(&member).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return runengine.Tenant{}, runengine.TenantMember{}, err
	}
	return tenant, member, nil
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (runengine.User, error) {
	var u runengine.User
	err := s.db.WithContext(ctx).Where("email = ?", email).Take(&u).Error
	return u, err
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (runengine.User, error) {
	var u runengine.User
	err := s.db.WithContext(ctx).Where("username = ?", username).Take(&u).Error
	return u, err
}

func (s *Store) GetUserByID(ctx context.Context, id string) (runengine.User, error) {
	var u runengine.User
	err := s.db.WithContext(ctx).Where("id = ?", id).Take(&u).Error
	return u, err
}

func (s *Store) GetTenant(ctx context.Context, id string) (runengine.Tenant, error) {
	var t runengine.Tenant
	err := s.db.WithContext(ctx).Where("id = ? AND status = ?", id, "active").Take(&t).Error
	return t, err
}

func (s *Store) ListMemberships(ctx context.Context, userID string) ([]runengine.MemberListing, error) {
	var rows []runengine.MemberListing
	err := s.db.WithContext(ctx).
		Table("tenant_members").
		Select("tenant_members.tenant_id, tenants.name as tenant_name, tenant_members.role, tenants.kind").
		Joins("JOIN tenants ON tenants.id = tenant_members.tenant_id").
		Where("tenant_members.user_id = ? AND tenant_members.status = ? AND tenants.status = ?", userID, "active", "active").
		Order("tenant_members.joined_at, tenant_members.tenant_id").
		Scan(&rows).Error
	return rows, err
}

// ActiveTenantFor 取这个用户当前要进的工作区：default 仍有效就用它，否则用最早加入的那个。
func (s *Store) ActiveTenantFor(ctx context.Context, user runengine.User) (runengine.Tenant, runengine.MemberListing, []runengine.MemberListing, error) {
	rows, err := s.ListMemberships(ctx, user.ID)
	if err != nil {
		return runengine.Tenant{}, runengine.MemberListing{}, nil, err
	}
	if len(rows) == 0 {
		return runengine.Tenant{}, runengine.MemberListing{}, nil, runengine.ErrNotMember
	}
	pick := rows[0]
	if user.DefaultTenantID != nil {
		for _, row := range rows {
			if row.TenantID == *user.DefaultTenantID {
				pick = row
				break
			}
		}
	}
	tenant, err := s.GetTenant(ctx, pick.TenantID)
	if err != nil {
		return runengine.Tenant{}, runengine.MemberListing{}, nil, err
	}
	return tenant, pick, rows, nil
}

func (s *Store) HasActiveMembership(ctx context.Context, userID, tenantID string) (bool, error) {
	var n int64
	err := s.db.WithContext(ctx).
		Table("tenant_members").
		Joins("JOIN tenants ON tenants.id = tenant_members.tenant_id").
		Where("tenant_members.user_id = ? AND tenant_members.tenant_id = ? AND tenant_members.status = ? AND tenants.status = ?",
			userID, tenantID, "active", "active").
		Count(&n).Error
	return n > 0, err
}

func (s *Store) IssueRefreshToken(ctx context.Context, userID, tenantID string, ttl time.Duration) (string, error) {
	raw, hash, id, family, err := newRefreshMaterial()
	if err != nil {
		return "", err
	}
	now := time.Now()
	row := runengine.RefreshToken{
		ID: id, UserID: userID, TenantID: tenantID, TokenHash: hash, FamilyID: family,
		ExpiresAt: now.Add(ttl), CreatedAt: now,
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return "", err
	}
	return raw, nil
}

// RotateRefreshToken 把一张还活着的 refresh 换成同 family 的新行。旧行记下 replaced_by。
// 已撤销的票再被拿来用，判罚分两态（施工包 auth-cookie-session 第 5 节软化）：
//   - replaced_by 有值 = 正常轮换的回放（多客户端/响应丢失重试）：只拒这一次，不撤 family
//     ——双 tab 各持同一张旧票副本先后去刷，输家不该炸掉赢家的活票；
//   - 无后继的撤销（Logout 整批撤、管理员吊销）= 盗窃信号：维持撤全家。
//
// expires_at 过期但未撤销的行维持现状：只回 ErrRefreshInvalid，不撤 family。
func (s *Store) RotateRefreshToken(ctx context.Context, presentedHash string, ttl time.Duration) (string, string, error) {
	raw, hash, id, _, err := newRefreshMaterial()
	if err != nil {
		return "", "", err
	}
	var userID string
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row runengine.RefreshToken
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("token_hash = ?", presentedHash).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return runengine.ErrRefreshInvalid
		}
		if err != nil {
			return err
		}
		now := time.Now()
		if row.RevokedAt != nil || !row.ExpiresAt.After(now) {
			if row.RevokedAt != nil && row.ReplacedBy == "" {
				if err := tx.Model(&runengine.RefreshToken{}).
					Where("family_id = ? AND revoked_at IS NULL", row.FamilyID).
					Update("revoked_at", now).Error; err != nil {
					return err
				}
			}
			return runengine.ErrRefreshInvalid
		}
		fresh := runengine.RefreshToken{
			ID: id, UserID: row.UserID, TenantID: row.TenantID, TokenHash: hash, FamilyID: row.FamilyID,
			ExpiresAt: now.Add(ttl), CreatedAt: now,
		}
		if err := tx.Create(&fresh).Error; err != nil {
			return err
		}
		if err := tx.Model(&runengine.RefreshToken{}).Where("id = ?", row.ID).Updates(map[string]any{
			"revoked_at":  now,
			"replaced_by": id,
		}).Error; err != nil {
			return err
		}
		userID = row.UserID
		return nil
	})
	if err != nil {
		return "", "", err
	}
	return userID, raw, nil
}

// SwitchDefaultTenant 确认成员身份后，撤销这张 refresh，并把 default 指到目标工作区。
// 非成员时 refresh 和 default 都不改。
func (s *Store) SwitchDefaultTenant(ctx context.Context, userID, tenantID, presentedHash string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ok, err := membershipInTx(tx, userID, tenantID)
		if err != nil {
			return err
		}
		if !ok {
			return runengine.ErrNotMember
		}
		var row runengine.RefreshToken
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("token_hash = ?", presentedHash).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return runengine.ErrRefreshInvalid
		}
		if err != nil {
			return err
		}
		now := time.Now()
		if row.UserID != userID || row.RevokedAt != nil || !row.ExpiresAt.After(now) {
			return runengine.ErrRefreshInvalid
		}
		if err := tx.Model(&runengine.RefreshToken{}).Where("id = ?", row.ID).Update("revoked_at", now).Error; err != nil {
			return err
		}
		return tx.Model(&runengine.User{}).Where("id = ?", userID).Update("default_tenant_id", tenantID).Error
	})
}

func (s *Store) RevokeUserTenantRefresh(ctx context.Context, userID, tenantID string) error {
	return s.db.WithContext(ctx).Model(&runengine.RefreshToken{}).
		Where("user_id = ? AND tenant_id = ? AND revoked_at IS NULL", userID, tenantID).
		Update("revoked_at", time.Now()).Error
}

func (s *Store) RevokeUserRefreshTokens(ctx context.Context, userID string) error {
	return s.db.WithContext(ctx).Model(&runengine.RefreshToken{}).
		Where("user_id = ? AND revoked_at IS NULL", userID).
		Update("revoked_at", time.Now()).Error
}

func membershipInTx(tx *gorm.DB, userID, tenantID string) (bool, error) {
	var n int64
	err := tx.Table("tenant_members").
		Joins("JOIN tenants ON tenants.id = tenant_members.tenant_id").
		Where("tenant_members.user_id = ? AND tenant_members.tenant_id = ? AND tenant_members.status = ? AND tenants.status = ?",
			userID, tenantID, "active", "active").
		Count(&n).Error
	return n > 0, err
}

func newRefreshMaterial() (raw, hash, id, family string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(buf)
	hash = runengine.HashRefresh(raw)
	id, err = runengine.NewRowID("rt_")
	if err != nil {
		return "", "", "", "", err
	}
	family, err = runengine.NewRowID("f_")
	if err != nil {
		return "", "", "", "", err
	}
	return raw, hash, id, family, nil
}
