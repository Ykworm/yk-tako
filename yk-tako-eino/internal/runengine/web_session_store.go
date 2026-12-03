package runengine

// web 会话（身份层 Cookie 化，施工包 auth-cookie-session §5）。没有外键：多副本下
// 状态在库不在进程（doc/03:42），任何副本读同一张表即可校验。
//
// 与 refresh_tokens 的根本区别：这里的 id 是**稳定随机值**（crypto/rand 32 字节 hex），
// 不做 JWT、不做轮换——「旧票重现」这个事件类在稳定 id + 服务端计时下不存在，
// 双 tab 各持同一 cookie 值也天然合法（cookie 罐全浏览器一份）。过期由服务端计时
// （滑动），登出由服务端销行。cookie 值本身即行主键，服务端只存这一份，没有摘要
// 也没关系：它不出现在任何 URL/日志/前端代码里（施工包 §6 禁止项）。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"time"

	"gorm.io/gorm"
)

// WebSession 一行一个浏览器会话。id 即 cookie tako_session 的值。
type WebSession struct {
	ID         string `gorm:"primaryKey"`
	UserID     string `gorm:"not null;index"`
	TenantID   string `gorm:"not null;index"` // active workspace
	CreatedAt  time.Time `gorm:"not null"`
	LastSeenAt time.Time `gorm:"not null"`
	ExpiresAt  time.Time `gorm:"not null"`
	RevokedAt  *time.Time
}

func (WebSession) TableName() string { return "web_sessions" }

// newWebSessionID 生成 cookie 值：32 字节 crypto/rand 的 hex（64 字符，无业务前缀——
// 它是凭证本体，不是行号）。
func newWebSessionID() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// CreateWebSession 建一个新会话行，返回 cookie 值。
func (s *Store) CreateWebSession(ctx context.Context, userID, tenantID string, ttl time.Duration) (string, error) {
	id, err := newWebSessionID()
	if err != nil {
		return "", err
	}
	now := time.Now()
	row := WebSession{
		ID: id, UserID: userID, TenantID: tenantID,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(ttl),
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return "", err
	}
	return id, nil
}

// GetActiveWebSession 读一行还活着的会话：已撤销或已过期的行按不存在处理，
// 调用方（RequireAuth cookie 路径）据此统一回 401。
func (s *Store) GetActiveWebSession(ctx context.Context, id string) (WebSession, error) {
	var row WebSession
	err := s.db.WithContext(ctx).
		Where("id = ? AND revoked_at IS NULL AND expires_at > ?", id, time.Now()).
		Take(&row).Error
	return row, err
}

// TouchWebSession 滑动续期：last_seen_at 与 expires_at 一起顺延。幂等 UPDATE；
// 条件带 revoked_at IS NULL AND expires_at > now，输给并发撤销时 0 行即无效，无害。
// 写失败不阻塞本次请求（施工包 §5 第 6 条），只记一行日志——不打 sid。
func (s *Store) TouchWebSession(ctx context.Context, id string, ttl time.Duration) {
	now := time.Now()
	err := s.db.WithContext(ctx).Model(&WebSession{}).
		Where("id = ? AND revoked_at IS NULL AND expires_at > ?", id, now).
		Updates(map[string]any{"last_seen_at": now, "expires_at": now.Add(ttl)}).Error
	if err != nil {
		log.Printf("web session touch failed: %v", err)
	}
}

// RevokeWebSession 销掉一行会话（Logout 单会话）。幂等。
func (s *Store) RevokeWebSession(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Model(&WebSession{}).
		Where("id = ? AND revoked_at IS NULL", id).
		Update("revoked_at", time.Now()).Error
}

// RevokeUserWebSessions 撤销该用户全部活会话。给 token_version 类的全局失效用：
// 现行代码没有任何 token_version 写点（全仓 grep 只见字段定义与读取），但规则要在
// 写点出现时被一并调用——与 RevokeUserRefreshTokens 并列（施工包 §5）。
func (s *Store) RevokeUserWebSessions(ctx context.Context, userID string) error {
	return s.db.WithContext(ctx).Model(&WebSession{}).
		Where("user_id = ? AND revoked_at IS NULL", userID).
		Update("revoked_at", time.Now()).Error
}

// SwitchWebSessionTenant cookie 路径的换工作区：成员资格校验通过后，旧行 revoked +
// 新行（sid 轮换）+ default_tenant_id 改指，三者一个事务——旧 sid 立即失效是预期行为，
// 浏览器在响应里已拿到新 cookie。sid 与 user 绑定校验防跨用户复用。
func (s *Store) SwitchWebSessionTenant(ctx context.Context, userID, oldSID, tenantID string, ttl time.Duration) (string, error) {
	newID, err := newWebSessionID()
	if err != nil {
		return "", err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ok, err := membershipInTx(tx, userID, tenantID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotMember
		}
		now := time.Now()
		res := tx.Model(&WebSession{}).
			Where("id = ? AND user_id = ? AND revoked_at IS NULL", oldSID, userID).
			Update("revoked_at", now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrRefreshInvalid // 会话已失效/不属于该用户：复用「登录已失效」语义
		}
		row := WebSession{
			ID: newID, UserID: userID, TenantID: tenantID,
			CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(ttl),
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return tx.Model(&User{}).Where("id = ?", userID).Update("default_tenant_id", tenantID).Error
	})
	if err != nil {
		return "", err
	}
	return newID, nil
}
