package orchestration

import (
	"strings"
	"testing"

	"yk-tako-eino/internal/runengine"
)

// TestRevisionCommandNormalize 钉住修订命令的纯校验与哈希：空命令拒绝、顺序不影响哈希、
// 取消与新增互斥、key 词法。
func TestRevisionCommandNormalize(t *testing.T) {
	base := runengine.RevisionCommand{
		IdempotencyKey: "rev-1", BaseRevision: 0, Reason: "补充 D",
		AddTasks: []runengine.PlanTask{
			{Key: "D", Content: "补充调研 D", Agent: "researcher"},
			{Key: "E", Content: "补充调研 E", Agent: "researcher"},
		},
		AddLinks: []runengine.PlanLink{{Parent: "D", Child: "C"}, {Parent: "E", Child: "C"}},
	}
	n1, err := normalizeRevisionCommand(base)
	if err != nil {
		t.Fatalf("合法修订被拒：%v", err)
	}
	h1, err := n1.hash()
	if err != nil {
		t.Fatal(err)
	}
	reversed := runengine.RevisionCommand{
		IdempotencyKey: base.IdempotencyKey, BaseRevision: base.BaseRevision, Reason: base.Reason,
		AddTasks: []runengine.PlanTask{base.AddTasks[1], base.AddTasks[0]},
		AddLinks: []runengine.PlanLink{base.AddLinks[1], base.AddLinks[0]},
	}
	n2, err := normalizeRevisionCommand(reversed)
	if err != nil {
		t.Fatal(err)
	}
	if h2, _ := n2.hash(); h2 != h1 {
		t.Fatalf("输入顺序改变后哈希变了")
	}

	cases := []struct {
		name string
		mut  func(*runengine.RevisionCommand)
		want string
	}{
		{"空修订", func(c *runengine.RevisionCommand) { c.AddTasks, c.AddLinks = nil, nil }, "修订命令为空"},
		{"缺原因", func(c *runengine.RevisionCommand) { c.Reason = " " }, "修订原因必填"},
		{"新增与取消同 key", func(c *runengine.RevisionCommand) { c.CancelTasks = []string{"D"} }, "既新增又取消"},
		{"key 词法", func(c *runengine.RevisionCommand) { c.AddTasks[0].Key = "1 D" }, "key 只允许"},
		{"重复 key", func(c *runengine.RevisionCommand) { c.AddTasks[1].Key = "D" }, "新增 Task key 重复"},
		{"自依赖", func(c *runengine.RevisionCommand) { c.AddLinks = []runengine.PlanLink{{Parent: "D", Child: "D"}} }, "自依赖"},
		{"空执行者", func(c *runengine.RevisionCommand) { c.AddTasks[0].Agent = "" }, "执行者必填"},
	}
	for _, tc := range cases {
		c := base
		c.AddTasks = append([]runengine.PlanTask(nil), base.AddTasks...)
		c.AddLinks = append([]runengine.PlanLink(nil), base.AddLinks...)
		tc.mut(&c)
		if _, err := normalizeRevisionCommand(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want 含 %q", tc.name, err, tc.want)
		}
	}
}
