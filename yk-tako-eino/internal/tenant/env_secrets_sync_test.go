package tenant

import (
	"context"
	"testing"

	"yk-tako-eino/internal/runengine"
)

func TestSyncEnvAPIKeysForEmailUpdatesWhenChanged(t *testing.T) {
	s, db := newTestStore(t)
	ctx := context.Background()
	t.Setenv("TAKO_DATA_KEY", "0123456789abcdef0123456789abcdef")
	rt := runengine.RuntimeConfigOnDB{DB: db}
	s.SetRuntimeConfig(rt)
	user, ten, _, err := s.Signup(ctx, "env-sync@example.com", "hash")
	if err != nil {
		t.Fatal(err)
	}

	if err := rt.PutRuntimeConfig(ctx, ten.ID, user.ID, runengine.RuntimeConfig{
		ModelRef: "deepseek/deepseek-flash",
		Secrets:  map[string]string{"DEEPSEEK_API_KEY": "sk-old-key-xxxx"},
	}); err != nil {
		t.Fatal(err)
	}

	n, err := s.SyncEnvAPIKeysForEmail(ctx, "env-sync@example.com", []string{
		"DEEPSEEK_API_KEY=sk-new-key-yyyy",
		"OTHER=ignore",
		"OPENAI_API_KEY=sk-openai",
	})
	if err != nil || n != 2 {
		t.Fatalf("updated=%d err=%v", n, err)
	}

	cfg, err := rt.GetRuntimeConfig(ctx, ten.ID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := runengine.UnsealSecretMap(cfg.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	if plain["DEEPSEEK_API_KEY"] != "sk-new-key-yyyy" || plain["OPENAI_API_KEY"] != "sk-openai" {
		t.Fatalf("secrets=%v", plain)
	}

	n, err = s.SyncEnvAPIKeysForEmail(ctx, "env-sync@example.com", []string{
		"DEEPSEEK_API_KEY=sk-new-key-yyyy",
		"OPENAI_API_KEY=sk-openai",
	})
	if err != nil || n != 0 {
		t.Fatalf("idempotent updated=%d err=%v", n, err)
	}
}

func TestSyncEnvRuntimeForEmailUpdatesModelRef(t *testing.T) {
	s, db := newTestStore(t)
	ctx := context.Background()
	t.Setenv("TAKO_DATA_KEY", "0123456789abcdef0123456789abcdef")
	rt := runengine.RuntimeConfigOnDB{DB: db}
	s.SetRuntimeConfig(rt)
	user, ten, _, err := s.Signup(ctx, "env-model@example.com", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.PutRuntimeConfig(ctx, ten.ID, user.ID, runengine.RuntimeConfig{
		ModelRef: "deepseek/deepseek-v4-1-flash-economy-261017",
		Secrets:  map[string]string{"DEEPSEEK_API_KEY": "sk-a"},
	}); err != nil {
		t.Fatal(err)
	}
	n, err := s.SyncEnvRuntimeForEmail(ctx, "env-model@example.com", "deepseek/deepseek-flash", []string{
		"DEEPSEEK_API_KEY=sk-a",
	})
	if err != nil || n != 1 {
		t.Fatalf("updated=%d err=%v", n, err)
	}
	cfg, err := rt.GetRuntimeConfig(ctx, ten.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ModelRef != "deepseek/deepseek-flash" {
		t.Fatalf("modelRef=%q", cfg.ModelRef)
	}
}

func TestSyncEnvAPIKeysForEmailKeepsExtraTenantSecrets(t *testing.T) {
	s, db := newTestStore(t)
	ctx := context.Background()
	t.Setenv("TAKO_DATA_KEY", "0123456789abcdef0123456789abcdef")
	rt := runengine.RuntimeConfigOnDB{DB: db}
	s.SetRuntimeConfig(rt)
	user, ten, _, err := s.Signup(ctx, "env-keep@example.com", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.PutRuntimeConfig(ctx, ten.ID, user.ID, runengine.RuntimeConfig{
		Secrets: map[string]string{
			"DEEPSEEK_API_KEY": "sk-a",
			"CUSTOM_TOKEN":     "keep-me",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SyncEnvAPIKeysForEmail(ctx, "env-keep@example.com", []string{"DEEPSEEK_API_KEY=sk-b"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := rt.GetRuntimeConfig(ctx, ten.ID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := runengine.UnsealSecretMap(cfg.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	if plain["CUSTOM_TOKEN"] != "keep-me" || plain["DEEPSEEK_API_KEY"] != "sk-b" {
		t.Fatalf("secrets=%v", plain)
	}
}
