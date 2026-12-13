package agents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"yk-tako-eino/internal/runengine"
)

func TestTruncateDelegationReturn(t *testing.T) {
	notice := func(n int) string { return fmt.Sprintf(delegationTruncationNotice, n) }

	short := "短"
	if got := truncateDelegationReturn(short, 100); got != short {
		t.Fatalf("未过上限应原样: %q", got)
	}
	if got := truncateDelegationReturn(strings.Repeat("结", 20), 0); got != strings.Repeat("结", 20) {
		t.Fatalf("cap 0 应为不裁剪: %q", got)
	}

	ascii := strings.Repeat("a", 50)
	if got, want := truncateDelegationReturn(ascii, 10), "aaaaaaaaaa"+notice(40); got != want {
		t.Fatalf("ASCII 截断 = %q, want %q", got, want)
	}

	zh := strings.Repeat("结", 20)
	got := truncateDelegationReturn(zh, 10)
	if want := strings.Repeat("结", 3) + notice(51); got != want {
		t.Fatalf("UTF-8 截断 = %q, want %q", got, want)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("截断结果必须仍是合法 UTF-8: %q", got)
	}
}

type markerOpt struct{ v string }

func TestDelegationToolForwardsOptsAndGates(t *testing.T) {
	inner := &fakeInvokableTool{info: &schema.ToolInfo{Name: "researcher"}, out: "报告"}
	d := &delegationTool{inner: inner, sem: make(chan struct{}, 1), capBytes: 0, name: "researcher"}

	info, err := d.Info(context.Background())
	if err != nil || info.Name != "researcher" {
		t.Fatalf("Info 应透传: %v %v", info, err)
	}

	opt := tool.WrapImplSpecificOptFn(func(o *markerOpt) { o.v = "x" })
	if out, err := d.InvokableRun(context.Background(), `{"request":"q"}`, opt); err != nil || out != "报告" {
		t.Fatalf("InvokableRun = (%q, %v), want (报告, nil)", out, err)
	}
	if len(inner.opts) != 1 {
		t.Fatalf("opts 必须原样递内层，实得 %d 个", len(inner.opts))
	}
	if seen := tool.GetImplSpecificOptions[markerOpt](nil, inner.opts...); seen.v != "x" {
		t.Fatalf("内层应能从 opts 读到 markerOpt: %+v", seen)
	}

	d.sem <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.InvokableRun(ctx, "{}"); !errors.Is(err, context.Canceled) {
		t.Fatalf("满闸 + ctx 取消应回 context.Canceled，实得 %v", err)
	}
	if inner.calls != 1 {
		t.Fatalf("等闸中被取消，内层不得被调: calls=%d", inner.calls)
	}
	<-d.sem

	if _, err := d.InvokableRun(context.Background(), "{}"); err != nil {
		t.Fatalf("放闸后应可再调: %v", err)
	}
}

func newStubDelegation(name string, err error) *delegationTool {
	return &delegationTool{inner: &stubInvokeTool{err: err}, sem: make(chan struct{}, 1),
		capBytes: 0, name: name}
}

func TestDelegationToolConvertsFoldFailures(t *testing.T) {
	t.Run("折叠链错误 → 错误文本，err 为 nil", func(t *testing.T) {
		d := newStubDelegation("researcher", fmt.Errorf("%s 摘要失败: boom", runengine.FoldChainErrorMark))
		out, err := d.InvokableRun(context.Background(), "{}")
		if err != nil {
			t.Fatalf("不该上抛：%v", err)
		}
		if !strings.HasPrefix(out, "错误：子代理 researcher 上下文折叠失败：") || !strings.Contains(out, "boom") {
			t.Fatalf("文本形状违例：%q", out)
		}
	})
	t.Run("graph 层 [NodeRunError] 壳不影响判定", func(t *testing.T) {
		wrapped := fmt.Errorf("[NodeRunError] %s 摘要失败（验货拒收）: x", runengine.FoldChainErrorMark)
		d := newStubDelegation("researcher", wrapped)
		out, err := d.InvokableRun(context.Background(), "{}")
		if err != nil || !strings.HasPrefix(out, "错误：子代理 researcher 上下文折叠失败：") {
			t.Fatalf("应转文本：out=%q err=%v", out, err)
		}
	})
	t.Run("厂商溢出拒收 → 窗口溢出文本", func(t *testing.T) {
		d := newStubDelegation("researcher", errors.New(
			"This model's maximum context length is 4096 tokens. However, you requested 9000 tokens"))
		out, err := d.InvokableRun(context.Background(), "{}")
		if err != nil || !strings.HasPrefix(out, "错误：子代理 researcher 上下文窗口溢出：") {
			t.Fatalf("应转溢出文本：out=%q err=%v", out, err)
		}
	})
	t.Run("其他错误维持裸上抛", func(t *testing.T) {
		d := newStubDelegation("researcher", errors.New("网络炸了"))
		if out, err := d.InvokableRun(context.Background(), "{}"); err == nil || out != "" {
			t.Fatalf("应裸上抛：out=%q err=%v", out, err)
		}
	})
}
