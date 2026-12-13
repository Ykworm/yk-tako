package orchestration

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"yk-tako-eino/internal/runengine"
)

// legacyOrchPlan 复刻 doc/74 之前的计划字节形状（字段序与 json 标签逐字相同）。
// 它只活在测试里：plan_hash 兼容的判据是「新代码算出的哈希 == 旧形状算出的哈希」，
// 而不是「新代码两种写法互等」——后者字段写错了也照样互等，钉不住兼容。
type legacyOrchPlan struct {
	SourceSessionID string     `json:"sourceSessionId"`
	WorkspaceID     string     `json:"workspaceId"`
	Goal            string     `json:"goal"`
	Tasks           []runengine.PlanTask `json:"tasks"`
	Links           []runengine.PlanLink `json:"links"`
}
func TestPlanWorkspaceHashCompat(t *testing.T) {
	omitted, err := normalizeOrchestrationPlan(goodCmd())
	if err != nil {
		t.Fatalf("省略配置被拒：%v", err)
	}
	explicit := goodCmd()
	explicit.WorkspaceMode = "shared"
	shared, err := normalizeOrchestrationPlan(explicit)
	if err != nil {
		t.Fatalf("显式 shared 被拒：%v", err)
	}
	hOmitted, hShared := mustHash(t, omitted), mustHash(t, shared)
	if hOmitted != hShared {
		t.Fatalf("显式 shared 与省略不同哈希：%s != %s", hShared, hOmitted)
	}
	// 旧形状独立算一遍：新代码 shared 计划必须与它逐字节同哈希。
	legacy := legacyOrchPlan{
		SourceSessionID: omitted.SourceSessionID,
		WorkspaceID:     omitted.WorkspaceID,
		Goal:            omitted.Goal,
		Tasks:           omitted.Tasks,
		Links:           omitted.Links,
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if hLegacy := fmt.Sprintf("%x", sha256.Sum256(b)); hOmitted != hLegacy {
		t.Fatalf("shared 计划哈希偏离旧字节：%s != %s", hOmitted, hLegacy)
	}
	// shared 计划不落新字段（omitempty 生效的直接证据）。
	pb, err := json.Marshal(omitted)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	if strings.Contains(string(pb), "workspaceMode") || strings.Contains(string(pb), "verifyCommand") {
		t.Fatalf("shared 计划带了工作区字段：%s", pb)
	}
	// isolated 是内容变化：哈希必变；verifyCommand 再变再变。
	iso := goodCmd()
	iso.WorkspaceMode = "isolated"
	pIso, err := normalizeOrchestrationPlan(iso)
	if err != nil {
		t.Fatalf("isolated 被拒：%v", err)
	}
	hIso := mustHash(t, pIso)
	if hIso == hOmitted {
		t.Fatalf("isolated 与 shared 同哈希")
	}
	iso.VerifyCommand = "npm test"
	pVerify, err := normalizeOrchestrationPlan(iso)
	if err != nil {
		t.Fatalf("isolated+verify 被拒：%v", err)
	}
	if mustHash(t, pVerify) == hIso {
		t.Fatalf("verifyCommand 变了哈希没变")
	}
	// 存储词表：计划里 shared 不落字段，存储列恒有值。
	if got := omitted.storageMode(); got != workspaceModeShared {
		t.Fatalf("storageMode = %q，要 shared", got)
	}
	if got := pIso.storageMode(); got != workspaceModeIsolated {
		t.Fatalf("storageMode = %q，要 isolated", got)
	}
}

// TestSingleTaskCommandWorkspaceConfig 钉住单件 Task 的配置带过（doc/74 §4.1）：
// isolated+verifyCommand 原样进计划；shared 转换后计划字段仍为空（哈希兼容同上一条）。
func TestSingleTaskCommandWorkspaceConfig(t *testing.T) {
	base := runengine.CreateTaskCommand{
		IdempotencyKey: "idem", WorkspaceID: "ws", SourceSessionID: "s1",
		Content: "单件", Agent: "coder",
	}
	iso := base
	iso.WorkspaceMode = "isolated"
	iso.VerifyCommand = "npm test"
	plan, err := normalizeOrchestrationPlan(singleTaskCommand(iso))
	if err != nil {
		t.Fatalf("isolated 单件被拒：%v", err)
	}
	if plan.WorkspaceMode != workspaceModeIsolated || plan.VerifyCommand != "npm test" {
		t.Fatalf("配置没带过：%+v", plan)
	}
	sharedPlan, err := normalizeOrchestrationPlan(singleTaskCommand(base))
	if err != nil {
		t.Fatalf("shared 单件被拒：%v", err)
	}
	if sharedPlan.WorkspaceMode != "" || sharedPlan.VerifyCommand != "" {
		t.Fatalf("shared 单件落了工作区字段：%+v", sharedPlan)
	}
}

// TestWorkspaceColumnsMigrationBackfill 钉住存量迁移（doc/74 §5.1）：
// 旧库（没有新列）里已有的组与工作区行，补列后必须回填默认值——
// 旧组 = shared、无验证命令、无发布状态；旧项目 = 无发布标记。
// 造法：先全量 migrate，再把新列与新索引删掉模拟旧库，插旧行，重跑 migrate。
