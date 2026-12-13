package orchestration

import (
	"errors"
	"fmt"
	"testing"

	"yk-tako-eino/internal/runengine"
)


func successorBaseCmd(key string) runengine.SuccessorCommand {
	return runengine.SuccessorCommand{
		IdempotencyKey:  key,
		GoalAssessment:  runengine.GoalAssessment{Outcome: successorOutcomeFeasible, Evidence: "本地数据覆盖最近 30 天"},
		Reason:          "原目标依赖的数据源已下线",
		SuccessorReason: "改用本地数据继续",
		Goal:            "用本地数据重做汇总",
		Tasks:           []runengine.PlanTask{{Key: "D", Content: "整理本地数据", Agent: "researcher"}},
	}
}
func TestNormalizeSuccessorCommand(t *testing.T) {
	base := successorBaseCmd("k")

	for name, mutate := range map[string]func(*SuccessorCommand){
		"目标不可行":          func(c *SuccessorCommand) { c.GoalAssessment.Outcome = "infeasible" },
		"可行性判定留空":        func(c *SuccessorCommand) { c.GoalAssessment.Outcome = "" },
		"缺可行性证据":         func(c *SuccessorCommand) { c.GoalAssessment.Evidence = "  " },
		"缺重规划原因":         func(c *SuccessorCommand) { c.Reason = "" },
		"缺创建继任组原因":       func(c *SuccessorCommand) { c.SuccessorReason = "" },
		"不得重放动作超过上限":     func(c *SuccessorCommand) { c.NoReplay = make([]string, successorNoReplayMax+1) },
		"不得重放动作有空行":      func(c *SuccessorCommand) { c.NoReplay = []string{"a", " "} },
		"复用条目缺 revision": func(c *SuccessorCommand) { c.Reuse = []SuccessorReuseRef{{TaskID: "at_a"}} },
		"复用条目缺 taskId":   func(c *SuccessorCommand) { c.Reuse = []SuccessorReuseRef{{ResultRevision: 1}} },
		"复用超过上限": func(c *SuccessorCommand) {
			for i := 0; i <= successorReuseMax; i++ {
				c.Reuse = append(c.Reuse, SuccessorReuseRef{TaskID: fmt.Sprintf("at_%d", i), ResultRevision: 1})
			}
		},
	} {
		cmd := base
		mutate(&cmd)
		if _, _, _, _, _, err := normalizeSuccessorCommand(cmd); err == nil {
			t.Fatalf("%s：应报错", name)
		} else {
			var se *successorError
			if !errors.As(err, &se) {
				t.Fatalf("%s：错误类型 = %T，want *successorError", name, err)
			}
		}
	}

	// 去重 + 稳定排序：同一命令重打必须得到同一 plan hash。
	cmd := base
	cmd.NoReplay = []string{"b", "a", "a"}
	cmd.Reuse = []SuccessorReuseRef{{TaskID: "at_b", ResultRevision: 2}, {TaskID: "at_a", ResultRevision: 1}, {TaskID: "at_a", ResultRevision: 1}}
	_, reason, succReason, noReplay, reuse, err := normalizeSuccessorCommand(cmd)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if reason != cmd.Reason || succReason != cmd.SuccessorReason {
		t.Fatalf("原因被改写：%q / %q", reason, succReason)
	}
	if len(noReplay) != 2 || noReplay[0] != "a" || noReplay[1] != "b" {
		t.Fatalf("noReplay = %v", noReplay)
	}
	if len(reuse) != 2 || reuse[0].TaskID != "at_a" || reuse[1].TaskID != "at_b" {
		t.Fatalf("reuse = %+v", reuse)
	}
}
