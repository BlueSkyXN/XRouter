package main

// 验证 SQLite 正常关闭后冷备到新目录，账号、团队、用量与归集游标可继续使用。
// Core 与 Platform 使用同一备份集的演练见 scripts/smoke-restore.py。
import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlatformBackupRestoreFreshDirectory(t *testing.T) {
	core := &collectorCore{records: []map[string]any{
		collectorRecord(1, "one", "started"), collectorRecord(2, "one", "completed"),
		collectorRecord(3, "two", "started"), collectorRecord(4, "two", "completed"),
		collectorRecord(5, "three", "started"), collectorRecord(6, "three", "interrupted"),
	}}
	core.records[1]["total_tokens"], core.records[3]["total_tokens"] = 10, 11
	s1 := testPlatform(t, core)
	admin := adminLogin(t, s1)
	if w := request(t, s1, "POST", "/api/teams", map[string]any{"name": "backup-team"}, admin); w.Code >= 300 {
		t.Fatalf("team: %d %s", w.Code, w.Body.String())
	}
	if err := s1.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertIngestion(t, s1, 6, 3, 6, 21)
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	// 只在确认没有未合并的 WAL 后才复制主库。
	info, err := os.Stat(s1.cfg.DBPath + "-wal")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err == nil && info.Size() != 0 {
		t.Fatal("unexpected WAL after clean shutdown")
	}
	restored := filepath.Join(t.TempDir(), "restore", "platform.db")
	mustCopyFile(t, s1.cfg.DBPath, restored)

	cfg := s1.cfg
	cfg.DBPath, cfg.AdminPassword, cfg.Timezone = restored, "", ""
	s2, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("restore open: %v", err)
	}
	t.Cleanup(func() { s2.Close() })
	// 账号数据完整。
	admin2 := adminLogin(t, s2)
	w := request(t, s2, "GET", "/api/teams", nil, admin2)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "backup-team") {
		t.Fatalf("team lost after restore: %d %s", w.Code, w.Body.String())
	}
	assertIngestion(t, s2, 6, 3, 6, 21)
	// 真实补拉接受已恢复的游标；再轮询一次仍只有三次尝试。
	for i := 0; i < 2; i++ {
		if err := s2.collect(context.Background()); err != nil {
			t.Fatal(err)
		}
		assertIngestion(t, s2, 6, 3, 6, 21)
	}
	w = request(t, s2, "GET", "/api/usage?month=2026-09", nil, admin2)
	var usage struct {
		Summary  []map[string]int `json:"summary"`
		Timezone string           `json:"timezone"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &usage) != nil || len(usage.Summary) != 1 ||
		usage.Summary[0]["attempts"] != 3 || usage.Summary[0]["known_tokens"] != 21 ||
		usage.Summary[0]["unknown_attempts"] != 1 || usage.Timezone != s1.cfg.Timezone {
		t.Fatalf("usage mismatched after restore: %d %s", w.Code, w.Body.String())
	}
}

func mustCopyFile(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
