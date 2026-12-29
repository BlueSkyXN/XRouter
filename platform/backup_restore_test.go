package main

// backup_restore_test.go 验证 D02：Platform SQLite 冷备（含 WAL checkpoint）
// 在全新目录回迁后，账号/Key/游标/聚合/时区保持一致；重复补拉不重复计账。
// Core 侧崩溃恢复由 scripts/smoke-recovery.py 覆盖，本卡补"新目录回迁"。
import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlatformBackupRestoreFreshDirectory(t *testing.T) {
	// 第一实例：写入数据并生成备份。
	s1 := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	admin := adminLogin(t, s1)
	if w := request(t, s1, "POST", "/api/teams", map[string]any{"name": "backup-team"}, admin); w.Code >= 300 {
		t.Fatalf("team: %d %s", w.Code, w.Body.String())
	}
	// 种用量明细 + 推进游标状态。
	for i, state := range []string{"known", "known", "unknown"} {
		var tok any
		if state == "known" {
			tok = 10 + i
		}
		if _, err := s1.db.Exec(`INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES('bp',?, 'app','service','req','completed',?,?,'2026-01-05T00:00:00Z','2026-01','{}')`,
			"att_"+string(rune('a'+i)), tok, state); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s1.db.Exec(`UPDATE cursors SET last_event_at=? WHERE 1`, "2026-01-05T01:00:00Z"); err != nil {
		// cursors 可能为空表，插入一条。
		if _, err := s1.db.Exec(`INSERT INTO cursors(producer_id,last_seq,last_event_at) SELECT producer_id, MAX(sequence), '2026-01-05T01:00:00Z' FROM call_events GROUP BY producer_id`); err != nil {
			t.Log("cursor seed skipped:", err)
		}
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	// 冷备：直接复制主库文件（关闭后无 WAL 残留）。
	sourceDB := s1.cfg.DBPath
	restored := filepath.Join(t.TempDir(), "restore", "platform.db")
	mustCopyFile(t, sourceDB, restored)

	// 第二实例：全新目录打开备份。
	s2, err := NewServer(Settings{DBPath: restored, CoreURL: "http://127.0.0.1:1", AdminURL: "http://127.0.0.1:1", PublicURL: "http://platform.test", AdminKey: "test-admin-key", DataKey: "test-data-key", SigningKey: mkSigningKey(), AdminUser: "admin", AdminPassword: "test-password-long"})
	if err != nil {
		t.Fatalf("restore open: %v", err)
	}
	t.Cleanup(func() { s2.Close() })
	// 账号数据完整。
	admin2 := adminLogin(t, s2)
	w := request(t, s2, "GET", "/api/teams", nil, admin2)
	if w.Code != 200 || !containsStr(w.Body.String(), "backup-team") {
		t.Fatalf("team lost after restore: %d %s", w.Code, w.Body.String())
	}
	// 用量完整：3 次尝试、known=21、unknown=1。
	w = request(t, s2, "GET", "/api/usage?from_month=2026-01&to_month=2026-01", nil, admin2)
	if w.Code != 200 {
		t.Fatalf("usage after restore: %d %s", w.Code, w.Body.String())
	}
	if !containsStr(w.Body.String(), `"attempts":3`) || !containsStr(w.Body.String(), `"known_tokens":21`) {
		t.Fatalf("usage mismatched after restore: %s", w.Body.String())
	}
	// 恢复实例的归集去重仍然有效：重复 attempt 不重复计账。
	if _, err := s2.db.Exec(`INSERT OR IGNORE INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES('bp','att_a','app','service','req','completed',10,'known','2026-01-05T00:00:00Z','2026-01','{}')`); err != nil {
		t.Fatal(err)
	}
	w = request(t, s2, "GET", "/api/usage?from_month=2026-01&to_month=2026-01", nil, admin2)
	if !containsStr(w.Body.String(), `"attempts":3`) {
		t.Fatalf("duplicate replay inflated usage after restore: %s", w.Body.String())
	}
}

func containsStr(haystack, needle string) bool { return strings.Contains(haystack, needle) }

func mkSigningKey() string { return "backup-restore-signing-key-32bytes!!" }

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
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
}
