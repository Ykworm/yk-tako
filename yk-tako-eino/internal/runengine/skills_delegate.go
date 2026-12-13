// skills_delegate.go 是技能目录在 *Store 上的薄封装（结构重组第 5 步）。
// 真身在 internal/skills；这里保持旧方法签名，供契约测试与 getRunSkills 用。
package runengine

import "context"

func (s *Store) ListSkills(ctx context.Context, tenantID string) ([]SkillRow, []SkillRow, error) {
	if SkillsCatalog == nil {
		return nil, nil, errSkillsNotWired
	}
	return SkillsCatalog.ListSkills(ctx, tenantID)
}

func (s *Store) ListSkillDisables(ctx context.Context, tenantID string) (map[string]bool, error) {
	if SkillsCatalog == nil {
		return nil, errSkillsNotWired
	}
	return SkillsCatalog.ListSkillDisables(ctx, tenantID)
}

func (s *Store) SetSkillDisabled(ctx context.Context, tenantID, name string, enabled bool) error {
	if SkillsCatalog == nil {
		return errSkillsNotWired
	}
	return SkillsCatalog.SetSkillDisabled(ctx, tenantID, name, enabled)
}

func (s *Store) GetSkill(ctx context.Context, tenantID, name string) (SkillRow, bool, error) {
	if SkillsCatalog == nil {
		return SkillRow{}, false, errSkillsNotWired
	}
	return SkillsCatalog.GetSkill(ctx, tenantID, name)
}

func (s *Store) SkillLoads(ctx context.Context, runID RunID) ([]RunSkillLoad, error) {
	if SkillsCatalog == nil {
		return nil, errSkillsNotWired
	}
	return SkillsCatalog.SkillLoads(ctx, runID)
}

func (s *Store) withSkillLock(ctx context.Context, tenantID string, globalExclusive bool, fn func() error) error {
	if SkillsCatalog == nil {
		return errSkillsNotWired
	}
	return SkillsCatalog.WithSkillLock(ctx, tenantID, globalExclusive, fn)
}
