// flow_publish_test.go — Flow 结果发布纯函数的单测（doc/89 施工包 §9.1）。
// 不打模型、不依赖 PG/Redis：标题 sanitize、文件名日期、report_md 三分支、
// Markdown 头部字节与 flowId 正则、候选名冲突递增。
package runengine

import (
	"strings"
	"testing"
	"time"
)

func TestFlowResultTitleSanitize(t *testing.T) {
	cases := []struct {
		name string
		goal string
		want string
	}{
		{"中文标题原样", "智能体基准调研", "智能体基准调研"},
		{"斜杠折空格", "调研 a/b", "调研 a b"},
		{"反斜杠与盘符冒号", `c:\tmp\报告`, "c tmp 报告"},
		{"windows 保留字", "a<b>c|d?e*f", "a b c d e f"},
		{"反引号", "a`b", "a b"},
		{"控制字符", "a\x00b\x1fc\ad", "a b c d"},
		{"连续空白合一", "a  \t b", "a b"},
		{"去点开头", "...abc", "abc"},
		{"全是非法字符", "///", "flow-result"},
		{"空目标", "", "flow-result"},
		{"纯空白", "   ", "flow-result"},
		{"超长截 80 字", strings.Repeat("长", 100), strings.Repeat("长", 80)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := flowResultTitle(tc.goal); got != tc.want {
				t.Fatalf("flowResultTitle(%q) = %q, want %q", tc.goal, got, tc.want)
			}
		})
	}
}

func TestFlowResultFileName(t *testing.T) {
	at := time.Date(2026, 11, 23, 18, 30, 0, 0, time.Local)
	got := flowResultFileName(at, "智能体基准调研")
	want := "2026-11-23-智能体基准调研.md"
	if got != want {
		t.Fatalf("flowResultFileName = %q, want %q", got, want)
	}
}

func TestFlowResultMarkdownReportMdBranches(t *testing.T) {
	finished := time.Date(2026, 11, 23, 18, 30, 0, 0, time.UTC)
	mk := func(final string) FlowRun {
		return FlowRun{
			ID: "fl_01M83HYJHJDHT6R19GMJKD2GMB", TenantID: "t1", WorkspaceID: "ws1",
			SourceRunID: "run_abc", Goal: "调研", Status: flowStatusSucceeded,
			FinalResult: &final, FinishedAt: &finished,
		}
	}
	t.Run("report_md 命中", func(t *testing.T) {
		md, err := flowResultMarkdown(mk(`{"report_md":"# 人话报告","topics":[1,2]}`))
		if err != nil {
			t.Fatal(err)
		}
		body := strings.SplitN(string(md), "---\n\n", 2)
		if len(body) != 2 || body[1] != "# 人话报告\n" {
			t.Fatalf("正文 = %q, want report_md 原文", body)
		}
	})
	t.Run("report_md 为空字符串走 JSON 兜底", func(t *testing.T) {
		md, err := flowResultMarkdown(mk(`{"report_md":"","topics":[1]}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(md), "```json\n") || !strings.Contains(string(md), `"report_md": ""`) {
			t.Fatalf("正文应含 JSON 兜底块：\n%s", md)
		}
	})
	t.Run("report_md 非字符串走 JSON 兜底", func(t *testing.T) {
		md, err := flowResultMarkdown(mk(`{"report_md":42}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(md), "```json\n") {
			t.Fatalf("正文应含 JSON 兜底块：\n%s", md)
		}
	})
	t.Run("非对象终值走 JSON 兜底", func(t *testing.T) {
		final := `[1,2]`
		md, err := flowResultMarkdown(mk(final))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(md), "```json\n[\n  1,\n  2\n]\n```") {
			t.Fatalf("正文应含 pretty JSON：\n%s", md)
		}
	})
}

func TestFlowResultMarkdownHeaderBytes(t *testing.T) {
	finished := time.Date(2026, 11, 23, 18, 30, 0, 0, time.UTC)
	final := `{"ok":true}`
	f := FlowRun{
		ID: "fl_01M83HYJHJDHT6R19GMJKD2GMB", Goal: "多行\n目标\t原文", Status: flowStatusSucceeded,
		SourceRunID: "run_src1", FinalResult: &final, FinishedAt: &finished,
	}
	md, err := flowResultMarkdown(f)
	if err != nil {
		t.Fatal(err)
	}
	wantHeader := "# 多行 目标 原文\n\n" +
		"Flow: `fl_01M83HYJHJDHT6R19GMJKD2GMB`\n" +
		"目标: 多行 目标 原文\n" +
		"终态: succeeded\n" +
		"完成时间: 2026-11-23T18:30:00Z\n" +
		"来源 run: `run_src1`\n\n" +
		"---\n\n"
	if !strings.HasPrefix(string(md), wantHeader) {
		t.Fatalf("头部字节不符：\n--- got ---\n%s\n--- want prefix ---\n%s", md, wantHeader)
	}
	// 幂等判定靠第 3 行的 flowId：从生成字节里必须能正则命中且等于 f.ID。
	m := flowResultHeaderIDRE.FindSubmatch(md)
	if m == nil || string(m[1]) != f.ID {
		t.Fatalf("生成文件的 flowId 正则未命中：%s", md)
	}
}

func TestFlowResultMarkdownNilResult(t *testing.T) {
	f := FlowRun{ID: "fl_x", Status: flowStatusSucceeded}
	if _, err := flowResultMarkdown(f); err == nil {
		t.Fatal("无最终结果应报错")
	}
	bad := "not-json"
	f.FinalResult = &bad
	if _, err := flowResultMarkdown(f); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

func TestFlowResultUniqueName(t *testing.T) {
	const base = "2026-11-23-标题.md"
	t.Run("空位直接用基名", func(t *testing.T) {
		name, already, err := flowResultUniqueName(func(string) (string, bool) { return "", false }, base, "fl_a")
		if err != nil || already || name != base {
			t.Fatalf("got %q %v %v", name, already, err)
		}
	})
	t.Run("同名不同 Flow 递增 -2", func(t *testing.T) {
		taken := func(n string) (string, bool) {
			if n == base {
				return "fl_other", true
			}
			return "", false
		}
		name, already, err := flowResultUniqueName(taken, base, "fl_a")
		if err != nil || already || name != "2026-11-23-标题-2.md" {
			t.Fatalf("got %q %v %v", name, already, err)
		}
	})
	t.Run("同 Flow 已发布 = 幂等命中", func(t *testing.T) {
		taken := func(n string) (string, bool) { return "fl_a", true }
		name, already, err := flowResultUniqueName(taken, base, "fl_a")
		if err != nil || !already || name != base {
			t.Fatalf("got %q %v %v", name, already, err)
		}
	})
	t.Run("无 flowId 头的用户文件占名 → 递增", func(t *testing.T) {
		taken := func(n string) (string, bool) {
			if n == base {
				return "", true
			}
			return "", false
		}
		name, _, err := flowResultUniqueName(taken, base, "fl_a")
		if err != nil || name != "2026-11-23-标题-2.md" {
			t.Fatalf("got %q %v", name, err)
		}
	})
	t.Run("99 个候选耗尽报错", func(t *testing.T) {
		taken := func(string) (string, bool) { return "fl_other", true }
		if _, _, err := flowResultUniqueName(taken, base, "fl_a"); err == nil {
			t.Fatal("候选耗尽应报错")
		}
	})
}

func TestOneLineReason(t *testing.T) {
	in := errorfForTest("第一行\n第二行\t很长很长" + strings.Repeat("x", 300))
	got := oneLineReason(in, 200)
	if strings.ContainsAny(got, "\n\t") {
		t.Fatalf("含换行/制表：%q", got)
	}
	if len([]rune(got)) > 200 {
		t.Fatalf("超 200 rune：%d", len([]rune(got)))
	}
	if !strings.HasPrefix(got, "第一行 第二行 很长很长") {
		t.Fatalf("折叠前缀不符：%q", got)
	}
}

func errorfForTest(s string) error { return &testError{s} }

type testError struct{ s string }

func (e *testError) Error() string { return e.s }
