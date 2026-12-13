package runengine

import (
	"context"
	"testing"
	"time"
)

// TestUpdateAgentPersistsSkillPolicy 跨技能作用域列与产品存储，留内核。
func TestUpdateAgentPersistsSkillPolicy(t *testing.T) {
	store := newTestStore(t, 30*time.Second, 5*time.Minute)
	ctx := context.Background()
	row, err := store.CreateAgent(ctx, TenantAgent{
		TenantID: "t_scope", Name: "scope-run", Kind: "root", Spec: "你是主助手。",
		ToolPolicy: `{"mode":"inherit","names":[]}`, SkillPolicy: `{"mode":"allow","names":["demo"]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	row.SkillPolicy = `{"mode":"exclude","names":["dep-demo"]}`
	if err := store.UpdateAgent(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, err := store.TenantAgentByName(ctx, "t_scope", "scope-run")
	if err != nil {
		t.Fatal(err)
	}
	if got.SkillPolicy != row.SkillPolicy {
		t.Fatalf("UpdateAgent 没把 skill_policy 写回库：库里 %q，内存 %q", got.SkillPolicy, row.SkillPolicy)
	}
}
