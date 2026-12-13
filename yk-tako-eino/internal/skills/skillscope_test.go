// skillscope_test.go 钉住 E1（doc/52 §2.7）的两层：策略本身的判据，以及「解析时按作用域拒绝」
// 的那一段。作用域错了不会崩——多放一个技能进目录是省 token 的闸漏了，模型会多读一篇正文；
// 少放一个则是用户点名要用的技能静默消失。两个方向都要有机器可读的期望。
package skills

import (
	"context"
	"testing"

	"yk-tako-eino/internal/runengine"
)

// 三种模式的名字判据：inherit 全放、allow 只看名单、exclude 看名单外。
func TestSkillPolicyAllows(t *testing.T) {
	cases := []struct {
		name   string
		policy runengine.SkillPolicy
		want   map[string]bool
	}{
		{"inherit 全放", runengine.SkillPolicy{Mode: "inherit"}, map[string]bool{"demo": true, "x": true}},
		{"allow 只看名单", runengine.SkillPolicy{Mode: "allow", Names: []string{"demo"}}, map[string]bool{"demo": true, "x": false}},
		{"allow 空名单一个都不要", runengine.SkillPolicy{Mode: "allow", Names: []string{}}, map[string]bool{"demo": false}},
		{"exclude 看名单外", runengine.SkillPolicy{Mode: "exclude", Names: []string{"demo"}}, map[string]bool{"demo": false, "x": true}},
		{"坏模式按 inherit", runengine.SkillPolicy{Mode: "bogus", Names: []string{"demo"}}, map[string]bool{"demo": true}},
		{"零值按 inherit", runengine.SkillPolicy{}, map[string]bool{"demo": true}},
	}
	for _, tc := range cases {
		for name, want := range tc.want {
			if got := skillAllows(tc.policy, name); got != want {
				t.Errorf("%s: allows(%q) = %v, want %v", tc.name, name, got, want)
			}
		}
	}
}

// 目录过滤：inherit 原样（同一份切片），allow/exclude 回新切片且只留名单内的行。
func TestScopeSkillRows(t *testing.T) {
	rows := []runengine.SkillRow{{Name: "demo"}, {Name: "other"}}
	if got := scopeSkillRows(rows, runengine.SkillPolicy{Mode: "inherit"}); len(got) != 2 {
		t.Fatalf("inherit 应原样返回，实得 %d 行", len(got))
	}
	got := scopeSkillRows(rows, runengine.SkillPolicy{Mode: "allow", Names: []string{"demo"}})
	if len(got) != 1 || got[0].Name != "demo" {
		t.Fatalf("allow[demo] 只该留 demo，实得 %+v", got)
	}
	got = scopeSkillRows(rows, runengine.SkillPolicy{Mode: "exclude", Names: []string{"demo"}})
	if len(got) != 1 || got[0].Name != "other" {
		t.Fatalf("exclude[demo] 只该留 other，实得 %+v", got)
	}
	// 过滤不改原切片：目录是派生视图，别把行集合改坏。
	if rows[0].Name != "demo" || rows[1].Name != "other" {
		t.Fatalf("过滤不应改原切片: %+v", rows)
	}
}

// ctx 里的作用域：没写过 = inherit；写了坏值 = inherit（不把 run 卡在配置错误上）。
func TestSkillScopeCtx(t *testing.T) {
	ctx := context.Background()
	if got := skillScopeFrom(ctx).Mode; got != "inherit" {
		t.Fatalf("没写过应为 inherit，实得 %q", got)
	}
	ctx = withSkillScope(ctx, runengine.SkillPolicy{Mode: "allow", Names: []string{"demo"}})
	p := skillScopeFrom(ctx)
	if p.Mode != "allow" || !skillAllows(p, "demo") || skillAllows(p, "other") {
		t.Fatalf("作用域没落到 ctx: %+v", p)
	}
	ctx = withSkillScope(context.Background(), runengine.SkillPolicy{Mode: "nonsense"})
	if got := skillScopeFrom(ctx).Mode; got != "inherit" {
		t.Fatalf("坏模式应归一成 inherit，实得 %q", got)
	}
}
