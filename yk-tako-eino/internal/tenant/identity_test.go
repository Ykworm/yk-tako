package tenant

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"yk-tako-eino/internal/runengine"
)

func TestSignupPersonalTenantAndDuplicate(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	alice, ten, member, err := s.Signup(ctx, "alice@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	if ten.Kind != "personal" || ten.Name != "alice" || member.Role != "owner" {
		t.Fatalf("tenant=%+v member=%+v", ten, member)
	}
	if alice.DefaultTenantID == nil || *alice.DefaultTenantID != ten.ID {
		t.Fatalf("default=%v tenant=%s", alice.DefaultTenantID, ten.ID)
	}
	if _, _, _, err := s.Signup(ctx, "alice@example.com", string(hash)); !errors.Is(err, runengine.ErrEmailTaken) {
		t.Fatalf("duplicate err=%v", err)
	}
	var tenants, users int64
	if err := s.db.Model(&runengine.Tenant{}).Count(&tenants).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&runengine.User{}).Count(&users).Error; err != nil {
		t.Fatal(err)
	}
	if tenants != 1 || users != 1 {
		t.Fatalf("tenants=%d users=%d", tenants, users)
	}
	bob, bobTenant, _, err := s.Signup(ctx, "bob@example.com", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	if bobTenant.ID == ten.ID {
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
	if err := s.SwitchDefaultTenant(ctx, bob.ID, team.ID, runengine.HashRefresh(raw)); !errors.Is(err, runengine.ErrNotMember) {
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
	s, _ := newTestStore(t)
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
	if _, _, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw), time.Hour); !errors.Is(err, runengine.ErrRefreshInvalid) {
		t.Fatalf("reuse err=%v", err)
	}
	var row runengine.RefreshToken
	if err := s.db.Where("token_hash = ?", runengine.HashRefresh(raw)).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RevokedAt == nil || row.ReplacedBy == "" || row.TokenHash == raw {
		t.Fatalf("row=%+v", row)
	}
}

func TestRefreshRotationReplayKeepsFamily(t *testing.T) {
	s, _ := newTestStore(t)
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
	_, raw2, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw1), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw1), time.Hour); !errors.Is(err, runengine.ErrRefreshInvalid) {
		t.Fatalf("replay err=%v", err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw2), time.Hour); err != nil {
		t.Fatalf("family 被误撤: %v", err)
	}
	var row runengine.RefreshToken
	if err := s.db.Where("token_hash = ?", runengine.HashRefresh(raw1)).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RevokedAt == nil || row.ReplacedBy == "" {
		t.Fatalf("回放票应保持 replaced_by 记录: %+v", row)
	}
}

func TestRefreshRevokeWithoutSuccessorKillsFamily(t *testing.T) {
	s, _ := newTestStore(t)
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
	_, raw2, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw1), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var family runengine.RefreshToken
	if err := s.db.Where("token_hash = ?", runengine.HashRefresh(raw2)).Take(&family).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeUserRefreshTokens(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw2), time.Hour); !errors.Is(err, runengine.ErrRefreshInvalid) {
		t.Fatalf("replay-after-revoke err=%v", err)
	}
	var alive int64
	if err := s.db.Model(&runengine.RefreshToken{}).
		Where("family_id = ? AND revoked_at IS NULL", family.FamilyID).Count(&alive).Error; err != nil {
		t.Fatal(err)
	}
	if alive != 0 {
		t.Fatalf("无后继撤销应撤全家，family 还有 %d 行活着", alive)
	}
}

func TestRefreshExpiredRowNotRevokingFamily(t *testing.T) {
	s, _ := newTestStore(t)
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
	_, raw2, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw1), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&runengine.RefreshToken{}).Where("token_hash = ?", runengine.HashRefresh(raw2)).
		Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RotateRefreshToken(ctx, runengine.HashRefresh(raw2), time.Hour); !errors.Is(err, runengine.ErrRefreshInvalid) {
		t.Fatalf("expired err=%v", err)
	}
	var row runengine.RefreshToken
	if err := s.db.Where("token_hash = ?", runengine.HashRefresh(raw2)).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RevokedAt != nil {
		t.Fatalf("过期未撤销的行不该被标撤销: %+v", row)
	}
}
