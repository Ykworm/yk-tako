// skillscope.go 是技能作用域（doc/52 E1）：manager 规格里的 `skills:`／`exclude_skills:`。
package skills

import (
	"context"

	"yk-tako-eino/internal/runengine"
)

type skillScopeKey struct{}

func normalizeSkillPolicy(p runengine.SkillPolicy) runengine.SkillPolicy {
	if p.Mode != "allow" && p.Mode != "exclude" {
		return runengine.SkillPolicy{Mode: "inherit", Names: []string{}}
	}
	if p.Names == nil {
		p.Names = []string{}
	}
	return p
}

func withSkillScope(ctx context.Context, p runengine.SkillPolicy) context.Context {
	return context.WithValue(ctx, skillScopeKey{}, normalizeSkillPolicy(p))
}

func skillScopeFrom(ctx context.Context) runengine.SkillPolicy {
	p, _ := ctx.Value(skillScopeKey{}).(runengine.SkillPolicy)
	return normalizeSkillPolicy(p)
}

// skillAllows 判定一个名字是否在这条作用域里（SkillPolicy 在内核，不能在本包挂方法）。
func skillAllows(p runengine.SkillPolicy, name string) bool {
	p = normalizeSkillPolicy(p)
	switch p.Mode {
	case "allow":
		for _, n := range p.Names {
			if n == name {
				return true
			}
		}
		return false
	case "exclude":
		for _, n := range p.Names {
			if n == name {
				return false
			}
		}
	}
	return true
}

func scopeSkillRows(rows []runengine.SkillRow, p runengine.SkillPolicy) []runengine.SkillRow {
	if normalizeSkillPolicy(p).Mode == "inherit" {
		return rows
	}
	out := make([]runengine.SkillRow, 0, len(rows))
	for _, row := range rows {
		if skillAllows(p, row.Name) {
			out = append(out, row)
		}
	}
	return out
}
