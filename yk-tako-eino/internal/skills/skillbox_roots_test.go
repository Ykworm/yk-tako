package skills

import (
	"context"
	"testing"
)

// skillReadRoots：没盒子 = 空；有盒子 = 逐条根。
func TestSkillReadRoots(t *testing.T) {
	if got := skillReadRoots(context.Background()); got != nil {
		t.Errorf("无盒 ctx 得到 %v", got)
	}
	ctx := withSkillBox(context.Background(), newSkillBox())
	skillBoxFrom(ctx).Add("demo", "/ws/skills/demo")
	got := skillReadRoots(ctx)
	if len(got) != 1 || got[0] != "/ws/skills/demo" {
		t.Errorf("got %v", got)
	}
}
