package tenant

import (
	"context"
	"errors"
	"log"
	"os"
	"sort"
	"strings"

	"yk-tako-eino/internal/runengine"
)

// RuntimeConfigAccess 是运行时配置的读写口。身份面把进程环境里的 *_API_KEY
// 与主模型 ref 写进个人租户时用它。组合根用内核 Store 适配；nil = 还没装上。
type RuntimeConfigAccess interface {
	GetRuntimeConfig(ctx context.Context, tenantID string) (runengine.RuntimeConfig, error)
	PutRuntimeConfig(ctx context.Context, tenantID, userID string, cfg runengine.RuntimeConfig) error
}

// SyncEnvRuntimeForEmail 把进程环境（含 .env）同步进该邮箱用户的个人租户：
//   - 所有非空 *_API_KEY → secrets（有差异才写）
//   - modelRef（主模型生效 ref，通常来自 TAKO_MODEL）有差异才写
//
// 配置页不好用时，改 .env 再启动即可换 Key／模型。不删租户里多出来的密钥。
func (s *Store) SyncEnvRuntimeForEmail(ctx context.Context, email, modelRef string, environ []string) (updated int, err error) {
	email = strings.TrimSpace(strings.ToLower(email))
	modelRef = strings.TrimSpace(modelRef)
	if s == nil || email == "" {
		return 0, nil
	}
	envKeys := apiKeysFromEnviron(environ)
	if len(envKeys) == 0 && modelRef == "" {
		return 0, nil
	}
	user, err := s.GetUserByEmail(ctx, email)
	if err != nil {
		return 0, err
	}
	rows, err := s.ListMemberships(ctx, user.ID)
	if err != nil {
		return 0, err
	}
	tenantID := ""
	for _, row := range rows {
		if row.Kind == "personal" {
			tenantID = row.TenantID
			break
		}
	}
	if tenantID == "" && len(rows) > 0 {
		tenantID = rows[0].TenantID
	}
	if tenantID == "" {
		return 0, nil
	}
	if s.runtime == nil {
		return 0, errors.New("运行时配置未装配")
	}
	cfg, err := s.runtime.GetRuntimeConfig(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	current, err := runengine.UnsealSecretMap(cfg.Secrets)
	if err != nil {
		return 0, err
	}
	next := make(map[string]string, len(current)+len(envKeys))
	for k, v := range current {
		next[k] = v
	}
	var names []string
	for k, v := range envKeys {
		if current[k] == v {
			continue
		}
		next[k] = v
		names = append(names, k)
	}
	cfg.Secrets = next
	if modelRef != "" && strings.TrimSpace(cfg.ModelRef) != modelRef {
		cfg.ModelRef = modelRef
		names = append(names, "modelRef="+modelRef)
	}
	if len(names) == 0 {
		return 0, nil
	}
	sort.Strings(names)
	if err := s.runtime.PutRuntimeConfig(ctx, tenantID, user.ID, cfg); err != nil {
		return 0, err
	}
	log.Printf("env runtime sync: tenant=%s email=%s updated=%s", tenantID, email, strings.Join(names, ","))
	return len(names), nil
}

// SyncEnvRuntimeFromDevEnv 读 TAKO_DEV_TEST_EMAIL，把当前环境的 *_API_KEY 与主模型 ref 同步进其个人租户。
func (s *Store) SyncEnvRuntimeFromDevEnv(ctx context.Context, modelRef string) (int, error) {
	return s.SyncEnvRuntimeForEmail(ctx, os.Getenv("TAKO_DEV_TEST_EMAIL"), modelRef, os.Environ())
}

// SyncEnvAPIKeysForEmail 保留旧名给测试／调用方；等价于不同步 modelRef。
func (s *Store) SyncEnvAPIKeysForEmail(ctx context.Context, email string, environ []string) (int, error) {
	return s.SyncEnvRuntimeForEmail(ctx, email, "", environ)
}

func apiKeysFromEnviron(environ []string) map[string]string {
	out := map[string]string{}
	for _, pair := range environ {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || !runengine.IsAPIKeyEnv(k) {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		out[k] = v
	}
	return out
}
