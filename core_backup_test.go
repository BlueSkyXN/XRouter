package main

// core_backup_test.go 验证 D02 Core 侧：整个 state_dir 拷贝到全新路径后，
// 新实例恢复 active revision、凭据引用可解密（同主密钥）且回滚链完整。
import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoreStateDirRelocatesToFreshDirectory(t *testing.T) {
	s, bootstrap, _, _ := consoleFixture(t, false, nil)
	cfg := bootstrap
	cfg.Accounts, cfg.Routes = maps.Clone(bootstrap.Accounts), maps.Clone(bootstrap.Routes)
	oldValue, newValue := randomID("old-"), randomID("new-")
	oldID := createTestSecret(t, s, oldValue).ID
	previous := applyTestSecret(t, s, cfg, oldID)
	cfg.Routes["relocated-route"] = cfg.Routes["direct"]
	newID := createTestSecret(t, s, newValue).ID
	want := applyTestSecret(t, s, cfg, newID)

	// 启动配置只含初始环境变量引用，恢复必须从新目录解析两份持久凭据。
	relocated := filepath.Join(t.TempDir(), "relocated-state")
	if err := copyDir(bootstrap.Server.StateDir, relocated); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bootstrap.Server.StateDir, filepath.Join(t.TempDir(), "offline")); err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(relocated, "revisions", want+".json")
	original, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap.Server.StateDir = relocated
	moved, err := NewServerChecked(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	if moved.CurrentRevision().RevisionID != want {
		t.Fatalf("relocated state lost revision: want %s got %s", want, moved.CurrentRevision().RevisionID)
	}
	if _, ok := moved.cfg.Routes["relocated-route"]; !ok {
		t.Fatal("relocated state lost applied route")
	}
	if moved.cfg.Accounts["p-main"].Credential.Secret != newID || moved.runtime().Catalog.Endpoints["p-main"].APIKey != newValue {
		t.Fatal("relocated active revision lost its credential")
	}
	// 回滚链完整。
	if err := moved.RollbackToLastKnownGood(); err != nil {
		t.Fatal(err)
	}
	if _, ok := moved.cfg.Routes["relocated-route"]; ok {
		t.Fatal("relocated rollback kept new route")
	}
	if moved.CurrentRevision().RevisionID != previous || moved.cfg.Accounts["p-main"].Credential.Secret != oldID || moved.runtime().Catalog.Endpoints["p-main"].APIKey != oldValue {
		t.Fatal("relocated rollback lost its revision or credential")
	}
	// 新发布和重启必须能读写迁移后的版本链，保留历史文件及其身份。
	cfg.Server.StateDir = relocated
	cfg.Routes["after-restore"] = cfg.Routes["direct"]
	applied := applyTestSecret(t, moved, cfg, newID)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bootstrap.Server.StateDir, err = filepath.Rel(wd, relocated)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewServerChecked(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	if prev := restarted.snapshots.Previous(); prev == nil || prev.RevisionID != previous || restarted.CurrentRevision().RevisionID != applied {
		t.Fatal("lost first publication after relocation")
	}
	if b, err := os.ReadFile(saved); err != nil || !bytes.Equal(b, original) {
		t.Fatal("relocation rewrote a historical revision")
	}
	cfg.Server.StateDir = t.TempDir()
	cfg.Accounts = bootstrap.Accounts
	if err := restarted.ApplyManifest(reviewJSON(t, cfg), "different-directory"); err == nil {
		t.Fatal("ordinary apply changed the bootstrap directory")
	}
}

func TestCoreRelocationRequiresDestinationSecrets(t *testing.T) {
	s, bootstrap, _, _ := consoleFixture(t, false, nil)
	cfg := bootstrap
	cfg.Accounts, cfg.Routes = maps.Clone(bootstrap.Accounts), maps.Clone(bootstrap.Routes)
	active := applyTestSecret(t, s, cfg, createTestSecret(t, s, randomID("value-")).ID)
	target := filepath.Join(t.TempDir(), "incomplete")
	if err := copyDir(bootstrap.Server.StateDir, target); err != nil {
		t.Fatal(err)
	}
	secrets, omitted := filepath.Join(target, "secrets"), filepath.Join(t.TempDir(), "omitted")
	if err := os.Rename(secrets, omitted); err != nil {
		t.Fatal(err)
	}
	// 原目录仍然可用，缺失的目标凭据不能从原目录补读。
	bootstrap.Server.StateDir = target
	if _, err := NewServerChecked(bootstrap); err == nil || !strings.Contains(err.Error(), "is unavailable") {
		t.Fatal("relocated runtime used credentials outside its restored state directory")
	}
	// 目录可变，版本摘要仍必须和文件名匹配。
	if err := os.Rename(omitted, secrets); err != nil {
		t.Fatal(err)
	}
	cfg.Routes["changed"] = cfg.Routes["direct"]
	if err := os.WriteFile(filepath.Join(target, "revisions", active+".json"), reviewJSON(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewServerChecked(bootstrap); err == nil || !strings.Contains(err.Error(), "revision digest mismatch") {
		t.Fatal("relocated runtime did not reject a mismatched revision")
	}
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.Mkdir(target, 0700)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}
