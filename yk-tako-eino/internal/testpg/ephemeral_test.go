package testpg

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNewNameShapeAndCreatedAt(t *testing.T) {
	before := time.Now().Add(-time.Second)
	name, err := NewName()
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now().Add(time.Second)
	if !ValidName(name) {
		t.Fatalf("NewName not valid: %q", name)
	}
	created, ok := CreatedAt(name)
	if !ok {
		t.Fatalf("CreatedAt failed for %q", name)
	}
	if created.Before(before) || created.After(after) {
		t.Fatalf("created %v outside [%v, %v]", created, before, after)
	}
	if !strings.HasPrefix(name, Prefix) {
		t.Fatalf("prefix: %q", name)
	}
}

func TestValidNameRejectsRealAndLegacy(t *testing.T) {
	for _, name := range []string{
		"tako",
		"tako_acc",
		"tako_acc_live",
		"tako_flow92_debug",
		"tako_upgrade_probe",
		"tako_test_app_01hxyz",   // 旧 ULID 形态
		"tako_flow_v2_test_abcd", // 旧 flow v2 前缀
		"tako_test_",             // 残缺
		"tako_test_abc_def",      // 非数字时间戳
		"tako_test_123_XYZ",      // 大写 hex
		"postgres",
		"",
	} {
		if ValidName(name) {
			t.Errorf("ValidName(%q) = true, want false", name)
		}
		if _, ok := CreatedAt(name); ok {
			t.Errorf("CreatedAt(%q) ok, want false", name)
		}
	}
}

func TestCreatedAtAgeWindow(t *testing.T) {
	old := time.Now().Add(-2 * time.Hour).UnixNano()
	name := Prefix + strconv.FormatInt(old, 10) + "_deadbeef"
	created, ok := CreatedAt(name)
	if !ok {
		t.Fatalf("parse %q", name)
	}
	if time.Since(created) < time.Hour {
		t.Fatalf("expected age >1h, got %v", time.Since(created))
	}
}
