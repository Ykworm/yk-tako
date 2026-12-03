package runengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestSignupPersonalTenantAndDuplicate(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	alice, tenant, member, err := s.Signup(ctx, "alice@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	if tenant.Kind != "personal" || tenant.Name != "alice" || member.Role != "owner" {
		t.Fatalf("tenant=%+v member=%+v", tenant, member)
	}
	if alice.DefaultTenantID == nil || *alice.DefaultTenantID != tenant.ID {
		t.Fatalf("default=%v tenant=%s", alice.DefaultTenantID, tenant.ID)
	}
	if _, _, _, err := s.Signup(ctx, "alice@example.com", string(hash)); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("duplicate err=%v", err)
	}
	var tenants, users int64
	if err := s.db.Model(&Tenant{}).Count(&tenants).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&User{}).Count(&users).Error; err != nil {
		t.Fatal(err)
	}
	if tenants != 1 || users != 1 {
		t.Fatalf("tenants=%d users=%d", tenants, users)
	}
	bob, bobTenant, _, err := s.Signup(ctx, "bob@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	if bobTenant.ID == tenant.ID {
		t.Fatal("bob reused alice tenant")
	}
	team, _, err := s.CreateTeamTenant(ctx, alice.ID, "Acme")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.IssueRefreshToken(ctx, bob.ID, bobTenant.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SwitchDefaultTenant(ctx, bob.ID, team.ID, hashRefresh(raw)); !errors.Is(err, ErrNotMember) {
		t.Fatalf("switch err=%v", err)
	}
	reloaded, err := s.GetUserByID(ctx, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DefaultTenantID == nil || *reloaded.DefaultTenantID != bobTenant.ID {
		t.Fatalf("bob default changed: %v", reloaded.DefaultTenantID)
	}
}

func TestRefreshRotation(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user, _, _, err := s.Signup(ctx, "alice@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.IssueRefreshToken(ctx, user.ID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, hashRefresh(raw), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, hashRefresh(raw), time.Hour); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("reuse err=%v", err)
	}
	var row RefreshToken
	if err := s.db.Where("token_hash = ?", hashRefresh(raw)).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RevokedAt == nil || row.ReplacedBy == "" || row.TokenHash == raw {
		t.Fatalf("row=%+v", row)
	}
}

// —— RotateRefreshToken 判罚软化（施工包 auth-cookie-session §5）——
//
// 软化前的行为：已撤销票重现一律撤全家。软化后分两态：
// replaced_by 有值（正常轮换的回放）只拒这一次；无后继的撤销（Logout 整批撤、
// 管理员吊销）维持撤全家。过期但未撤销的行维持现状：只拒，不撤 family。

func TestRefreshRotationReplayKeepsFamily(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user, _, _, err := s.Signup(ctx, "rotate-replay@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	raw1, err := s.IssueRefreshToken(ctx, user.ID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, raw2, err := s.RotateRefreshToken(ctx, hashRefresh(raw1), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// 双 tab 各持 raw1 副本先后去刷：输家撞上「已轮换票重现」——只拒这一次。
	if _, _, err := s.RotateRefreshToken(ctx, hashRefresh(raw1), time.Hour); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("replay err=%v", err)
	}
	// family 存活 = 赢家的 raw2 仍能继续轮换（软化前这里会被整族撤掉）。
	if _, _, err := s.RotateRefreshToken(ctx, hashRefresh(raw2), time.Hour); err != nil {
		t.Fatalf("family 被误撤: %v", err)
	}
	var row RefreshToken
	if err := s.db.Where("token_hash = ?", hashRefresh(raw1)).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RevokedAt == nil || row.ReplacedBy == "" {
		t.Fatalf("回放票应保持 replaced_by 记录: %+v", row)
	}
}

func TestRefreshRevokeWithoutSuccessorKillsFamily(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user, _, _, err := s.Signup(ctx, "rotate-kill@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	raw1, err := s.IssueRefreshToken(ctx, user.ID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, raw2, err := s.RotateRefreshToken(ctx, hashRefresh(raw1), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var family RefreshToken
	if err := s.db.Where("token_hash = ?", hashRefresh(raw2)).Take(&family).Error; err != nil {
		t.Fatal(err)
	}
	// 无后继的撤销（Logout 整批撤、管理员吊销）= 盗窃信号：重现即撤全家。
	if err := s.RevokeUserRefreshTokens(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, hashRefresh(raw2), time.Hour); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("replay-after-revoke err=%v", err)
	}
	var alive int64
	if err := s.db.Model(&RefreshToken{}).
		Where("family_id = ? AND revoked_at IS NULL", family.FamilyID).Count(&alive).Error; err != nil {
		t.Fatal(err)
	}
	if alive != 0 {
		t.Fatalf("无后继撤销应撤全家，family 还有 %d 行活着", alive)
	}
}

func TestRefreshExpiredRowNotRevokingFamily(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user, _, _, err := s.Signup(ctx, "rotate-expired@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	raw1, err := s.IssueRefreshToken(ctx, user.ID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, raw2, err := s.RotateRefreshToken(ctx, hashRefresh(raw1), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// 过期但未撤销的行：维持现状——只拒这一次，不撤 family（现行代码已是如此，别改坏）。
	if err := s.db.Model(&RefreshToken{}).Where("token_hash = ?", hashRefresh(raw2)).
		Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, hashRefresh(raw2), time.Hour); !errors.Is(err, ErrRefreshInvalid) {
		t.Fatalf("expired err=%v", err)
	}
	var row RefreshToken
	if err := s.db.Where("token_hash = ?", hashRefresh(raw2)).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RevokedAt != nil {
		t.Fatalf("过期未撤销的行不该被标撤销: %+v", row)
	}
}
