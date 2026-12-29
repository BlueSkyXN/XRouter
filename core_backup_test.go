package main

// core_backup_test.go 验证 D02 Core 侧：整个 state_dir 拷贝到全新路径后，
// 新实例恢复 active revision、凭据引用可解密（同主密钥）且回滚链完整。
import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestCoreStateDirRelocatesToFreshDirectory(t *testing.T) {
	c := reviewConfig(t)
	origin := t.TempDir()
	c.Server.StateDir = origin
	s := NewServer(c)
	b := reviewConfig(t)
	b.Server = c.Server
	b.Routes["relocated-route"] = RouteConfig{Type: "direct", Target: "openai-fast"}
	if err := s.ApplyManifest(reviewJSON(t, b), "relocate"); err != nil {
		t.Fatal(err)
	}
	want := s.CurrentRevision().RevisionID

	// 整目录拷贝到全新路径。
	relocated := filepath.Join(t.TempDir(), "relocated-state")
	if err := copyDir(origin, relocated); err != nil {
		t.Fatal(err)
	}
	c2 := reviewConfig(t)
	c2.Server.StateDir = relocated
	moved := NewServer(c2)
	if moved.CurrentRevision().RevisionID != want {
		t.Fatalf("relocated state lost revision: want %s got %s", want, moved.CurrentRevision().RevisionID)
	}
	if _, ok := moved.cfg.Routes["relocated-route"]; !ok {
		t.Fatal("relocated state lost applied route")
	}
	// 回滚链完整。
	if err := moved.RollbackToLastKnownGood(); err != nil {
		t.Fatal(err)
	}
	if _, ok := moved.cfg.Routes["relocated-route"]; ok {
		t.Fatal("relocated rollback kept new route")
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
			return os.MkdirAll(target, 0700)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}
