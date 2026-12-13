package agents

import (
	"context"
	"sync"
	"testing"

	"yk-tako-eino/internal/runengine"
)

type memBoxKey struct{}

type memBox struct {
	mu   sync.Mutex
	list []runengine.SkillRoot
}

func (b *memBox) Add(name, root string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.list = append(b.list, runengine.SkillRoot{Name: name, Root: root})
}

func (b *memBox) List() []runengine.SkillRoot {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]runengine.SkillRoot, len(b.list))
	copy(out, b.list)
	return out
}

func init() {
	// agents 测试二进制不经 app/skills init：自装盒子三口，才能钉「委派换空盒」。
	runengine.NewSkillBoxAt = func() runengine.SkillBox { return &memBox{} }
	runengine.WithSkillBoxAt = func(ctx context.Context, b runengine.SkillBox) context.Context {
		return context.WithValue(ctx, memBoxKey{}, b)
	}
	runengine.SkillBoxFromAt = func(ctx context.Context) runengine.SkillBox {
		b, _ := ctx.Value(memBoxKey{}).(runengine.SkillBox)
		return b
	}
}

// 子代理在共用闸后换空盒：爹的根不进子代理，爹的盒子也不被子代理写。
func TestRunSubagentGuardedEmptySkillBox(t *testing.T) {
	parent := runengine.NewSkillBox()
	parent.Add("demo", "/ws/skills/demo")
	ctx := runengine.WithSkillBox(context.Background(), parent)

	var seen []runengine.SkillRoot
	_, err := runSubagentGuarded(ctx, nil, make(chan struct{}, 1), 0, "coder", "",
		func(ctx context.Context) (string, error) {
			if b := runengine.SkillBoxFrom(ctx); b != nil {
				seen = b.List()
				b.Add("inner", "/ws/skills/inner")
			}
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("runSubagentGuarded: %v", err)
	}
	if len(seen) != 0 {
		t.Errorf("子代理看到 %v，期望空盒", seen)
	}
	if got := parent.List(); len(got) != 1 || got[0].Root != "/ws/skills/demo" {
		t.Errorf("子代理写回了爹的盒子: %v", got)
	}
}
