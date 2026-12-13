package skills

import (
	"context"

	"github.com/cloudwego/eino/components/tool"

	"yk-tako-eino/internal/runengine"
)

// 导出给注入点用的薄封装（内核 skills_ports 指过来；实现仍是包内未导出名）。

func ExportNewSkillBox() runengine.SkillBox { return newSkillBox() }

func ExportWithSkillBox(ctx context.Context, b runengine.SkillBox) context.Context {
	sb, ok := b.(*skillBox)
	if !ok || sb == nil {
		return ctx
	}
	return withSkillBox(ctx, sb)
}

func ExportSkillBoxFrom(ctx context.Context) runengine.SkillBox {
	b := skillBoxFrom(ctx)
	if b == nil {
		return nil
	}
	return b
}

func ExportSkillReadRoots(ctx context.Context) []string { return skillReadRoots(ctx) }
func ExportUsedSkillName(ctx context.Context) string    { return usedSkillName(ctx) }

func ExportWithSkillScope(ctx context.Context, p runengine.SkillPolicy) context.Context {
	return withSkillScope(ctx, p)
}

func ExportNormalizeSkillPolicy(p runengine.SkillPolicy) runengine.SkillPolicy {
	return normalizeSkillPolicy(p)
}

func ExportDropSkillTools(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool {
	return dropSkillTools(ctx, tools)
}

const (
	ExportSkillInstallCanceledText = skillInstallCanceledText
	ExportSkillInstallUnknownText  = skillInstallUnknownText
)
