package project

import (
	"os"
	"path/filepath"
	"testing"
)

func writeMigFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProjectLayoutMigrationReconcile(t *testing.T) {
	root := t.TempDir()
	wsID, tenantID := "ws_reconcile", "t_reconcile"
	container := filepath.Join(root, "tenants", tenantID, "workspaces", wsID)
	if err := os.MkdirAll(container, 0o755); err != nil {
		t.Fatal(err)
	}
	containerRel, err := relToRoot(root, container)
	if err != nil {
		t.Fatal(err)
	}
	staging, backup := container+projectStagingSuffix, container+projectBackupSuffix
	runner := &projectMigrationRunner{root: root}
	row := projectMigrationRow{ID: wsID, TenantID: tenantID}
	ownMarker := projectMigrationMarker{
		FormatVersion: projectMigrationFormat,
		Kind:          projectMigrationMarkerKind,
		WorkspaceID:   wsID,
		TenantID:      tenantID,
		Container:     containerRel,
	}

	t.Run("半截 staging（无清单）清掉重来", func(t *testing.T) {
		writeMigFile(t, filepath.Join(container, "old.md"), "旧")
		if err := os.MkdirAll(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeMigrationMarker(staging, ownMarker); err != nil {
			t.Fatal(err)
		}
		recovered, err := runner.reconcile(row, container, staging, backup)
		if err != nil || recovered {
			t.Fatalf("reconcile = %v, %v", recovered, err)
		}
		if _, err := os.Stat(staging); !os.IsNotExist(err) {
			t.Fatal("半截 staging 应被清掉")
		}
	})

	t.Run("陌生 staging 不删只报错", func(t *testing.T) {
		foreign := ownMarker
		foreign.WorkspaceID = "ws_other"
		if err := os.MkdirAll(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeMigrationMarker(staging, foreign); err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(staging)
		if _, err := runner.reconcile(row, container, staging, backup); err == nil {
			t.Fatal("陌生 staging 应报错")
		}
		if _, err := os.Stat(staging); err != nil {
			t.Fatal("陌生 staging 不该被删")
		}
	})

	t.Run("清单就绪但正式容器与 backup 都不在", func(t *testing.T) {
		if err := os.MkdirAll(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeMigrationMarker(staging, ownMarker); err != nil {
			t.Fatal(err)
		}
		if err := writeProjectMigrationManifest(staging, &projectMigrationManifest{
			FormatVersion: projectMigrationFormat, Phase: "copied",
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(container); err != nil {
			t.Fatal(err)
		}
		defer func() {
			os.RemoveAll(staging)
			os.MkdirAll(container, 0o755)
		}()
		if _, err := runner.reconcile(row, container, staging, backup); err == nil {
			t.Fatal("状态无法解释时应报错")
		}
	})

	t.Run("backup 已改名但正式容器不在：恢复旧容器", func(t *testing.T) {
		writeMigFile(t, filepath.Join(backup, "old.md"), "旧")
		if err := writeMigrationMarker(backup, ownMarker); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(container); err != nil {
			t.Fatal(err)
		}
		recovered, err := runner.reconcile(row, container, staging, backup)
		if err != nil || recovered {
			t.Fatalf("reconcile = %v, %v", recovered, err)
		}
		if _, err := os.Stat(filepath.Join(container, "old.md")); err != nil {
			t.Fatal("旧容器未恢复")
		}
		if _, err := os.Stat(backup); !os.IsNotExist(err) {
			t.Fatal("backup 未清掉")
		}
	})

	t.Run("切换完成后的 backup 按身份清掉", func(t *testing.T) {
		writeMigFile(t, filepath.Join(container, "new.md"), "新")
		writeMigFile(t, filepath.Join(backup, "old.md"), "旧")
		if err := writeMigrationMarker(backup, ownMarker); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.reconcile(row, container, staging, backup); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(backup); !os.IsNotExist(err) {
			t.Fatal("backup 应被清掉")
		}
		if _, err := os.Stat(filepath.Join(container, "new.md")); err != nil {
			t.Fatal("正式容器被动过")
		}
	})
}
