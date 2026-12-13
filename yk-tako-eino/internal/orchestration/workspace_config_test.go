package orchestration

import (
	"strings"
	"testing"
)

// TestNormalizeWorkspaceConfig 钉住组级工作区配置的校验面（doc/74 §4.1）：
// mode 只认 shared/isolated（trim 后），shared 不许带 verifyCommand，
// verifyCommand 按字节限 4000、禁 NUL；拒绝一律 *workspaceConfigError（HTTP 117111）。
func TestNormalizeWorkspaceConfig(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		verify     string
		wantMode   string
		wantVerify string
		wantErr    string // 非空 = 期望拒绝，且 reason 含此片段
	}{
		{"省略即 shared", "", "", "shared", "", ""},
		{"显式 shared", "shared", "", "shared", "", ""},
		{"两侧空白 trim", " shared ", "  ", "shared", "", ""},
		{"isolated 无验证命令", "isolated", "", "isolated", "", ""},
		{"isolated 验证命令 trim", "isolated", " npm test ", "isolated", "npm test", ""},
		{"4000 字节边界收", "isolated", strings.Repeat("a", verifyCommandMaxBytes), "isolated", strings.Repeat("a", verifyCommandMaxBytes), ""},
		{"4001 字节拒", "isolated", strings.Repeat("a", verifyCommandMaxBytes+1), "", "", "4000"},
		{"按字节不按字符", "isolated", strings.Repeat("标", 1334), "", "", "4000"}, // 1334×3=4002 字节
		{"NUL 拒", "isolated", "npm\x00test", "", "", "NUL"},
		{"shared 带验证命令拒", "shared", "npm test", "", "", "verifyCommand"},
		{"省略 mode 带验证命令拒", "", "npm test", "", "", "verifyCommand"},
		{"大写不认", "ISOLATED", "", "", "", "shared 或 isolated"},
		{"Provider 名不是 mode", "git", "", "", "", "shared 或 isolated"},
	}
	for _, tc := range cases {
		mode, verify, err := normalizeWorkspaceConfig(tc.mode, tc.verify)
		if tc.wantErr != "" {
			if err == nil {
				t.Errorf("%s：被放行了，必须拒", tc.name)
				continue
			}
			wce, ok := err.(*workspaceConfigError)
			if !ok {
				t.Errorf("%s：错误类型 = %T，要 *workspaceConfigError", tc.name, err)
				continue
			}
			if !strings.Contains(wce.reason, tc.wantErr) {
				t.Errorf("%s：reason = %q，要含 %q", tc.name, wce.reason, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s：被拒：%v", tc.name, err)
			continue
		}
		if mode != tc.wantMode || verify != tc.wantVerify {
			t.Errorf("%s：得到 (%q,%q)，要 (%q,%q)", tc.name, mode, verify, tc.wantMode, tc.wantVerify)
		}
	}
}
