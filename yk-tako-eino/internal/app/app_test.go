package app

// 施工包 10.2：四入口在拨号/开库前应拒绝空 hooks（app 层可单测）。

import (
	"context"
	"strings"
	"testing"
	"time"

	"yk-tako-eino/internal/runengine"
)

func TestValidateHooksRejectsMissingEachHook(t *testing.T) {
	full := MigrationHooks()
	cases := []struct {
		name string
		h    runengine.MigrationHooks
		want string
	}{
		{"DialogueModels", runengine.MigrationHooks{DialogueConstraints: full.DialogueConstraints, DialogueScopeIndex: full.DialogueScopeIndex}, "DialogueModels"},
		{"DialogueConstraints", runengine.MigrationHooks{DialogueModels: full.DialogueModels, DialogueScopeIndex: full.DialogueScopeIndex}, "DialogueConstraints"},
		{"DialogueScopeIndex", runengine.MigrationHooks{DialogueModels: full.DialogueModels, DialogueConstraints: full.DialogueConstraints}, "DialogueScopeIndex"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateHooks(tc.h)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateHooks() = %v, want 含 %q", err, tc.want)
			}
		})
	}
}

func TestValidateHooksAcceptsMigrationHooks(t *testing.T) {
	if err := ValidateHooks(MigrationHooks()); err != nil {
		t.Fatal(err)
	}
}

func TestOpenStoreRejectsHooksBeforeDial(t *testing.T) {
	ctx := context.Background()
	_, err := OpenStore(ctx, "127.0.0.1:1", "postgres://nope", time.Minute, time.Minute, runengine.MigrationHooks{})
	if err == nil || !strings.Contains(err.Error(), "hook") {
		t.Fatalf("OpenStore 空 hooks = %v, want hook 错误", err)
	}
}