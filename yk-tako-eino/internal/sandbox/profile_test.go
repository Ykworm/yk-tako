package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 出站开、入站不开（D37）；extra 根按真实路径写进 profile，且只挂 file-read*。
func TestSandboxProfileNetworkAndExtraRoots(t *testing.T) {
	skillDir, err := os.MkdirTemp("/tmp", "tako-prof-")
	if err != nil {
		t.Skipf("造不出 /tmp 下的技能目录：%v", err)
	}
	defer os.RemoveAll(skillDir)
	realSkill, err := filepath.EvalSymlinks(skillDir)
	if err != nil {
		t.Fatal(err)
	}

	profile := SandboxProfile("/tmp/tako-root", []string{skillDir}, nil)
	if !strings.Contains(profile, "(allow network-outbound)\n") {
		t.Error("profile 缺 network-outbound")
	}
	if strings.Contains(profile, "network-inbound") {
		t.Error("profile 不该开 network-inbound")
	}
	if !strings.Contains(profile, `(allow file-read* (subpath "/private/etc/ssl"))`) {
		t.Error("profile 缺 /private/etc/ssl（curl 起手要读 openssl.cnf 与 CA 包）")
	}
	if !strings.Contains(profile, `(allow file-read* (subpath "`+realSkill+`"))`) {
		t.Errorf("技能根没按真实路径写进 profile:\n%s", profile)
	}
	if strings.Contains(profile, `file-write* (subpath "`+realSkill+`")`) {
		t.Error("技能根不该带写权限")
	}
}
