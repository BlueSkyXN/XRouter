package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func businessSnapshot(t *testing.T, s *Server) map[string]any {
	t.Helper()
	out := map[string]any{}
	for _, table := range []string{"users", "sessions", "teams", "projects", "apps", "services", "memberships", "team_services", "app_services", "api_keys", "drafts", "draft_versions"} {
		rows, err := queryMaps(s.db, "SELECT * FROM "+table+" ORDER BY rowid")
		if err != nil {
			t.Fatal(err)
		}
		out[table] = rows
	}
	return out
}

func TestLocalMutationsRollBackWhenAuditFails(t *testing.T) {
	f := newPermissionFixture(t)
	var keyID string
	if err := f.s.db.QueryRow("SELECT id FROM api_keys WHERE app_id='app_a'").Scan(&keyID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec("CREATE TRIGGER fail_committed_audit BEFORE INSERT ON audit WHEN NEW.outcome='committed' BEGIN SELECT RAISE(ABORT,'injected audit failure'); END"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path string
		body               any
	}{
		{"create user", "POST", "/api/users", map[string]any{"id": "never-user", "username": "never", "password": "audit-test-password", "role": "member"}},
		{"create team", "POST", "/api/teams", map[string]any{"name": "never"}},
		{"create project", "POST", "/api/projects", map[string]any{"name": "never", "team_id": "team_a"}},
		{"create app", "POST", "/api/apps", map[string]any{"name": "never", "project_id": "project_a", "owner_id": "member_a"}},
		{"create service", "POST", "/api/services", map[string]any{"id": "never", "name": "never", "route_id": "route", "targets": []string{"t"}}},
		{"update role", "PATCH", "/api/users/member_a", map[string]any{"role": "team_admin"}},
		{"update team", "PATCH", "/api/teams/team_a", map[string]any{"quota": 0}},
		{"update project", "PATCH", "/api/projects/project_a", map[string]any{"enabled": false}},
		{"update app", "PATCH", "/api/apps/app_a", map[string]any{"owner_id": "peer_a"}},
		{"update service", "PATCH", "/api/services/service_a", map[string]any{"enabled": false}},
		{"membership", "POST", "/api/memberships", map[string]any{"user_id": "member_b", "team_id": "team_a"}},
		{"grant", "POST", "/api/grants", map[string]any{"team_id": "team_a", "service_id": "service_b"}},
		{"create key", "POST", "/api/keys", map[string]any{"app_id": "app_a", "name": "never"}},
		{"update key", "PATCH", "/api/keys/" + keyID, map[string]any{"enabled": false}},
		{"delete key", "DELETE", "/api/keys/" + keyID, nil},
		{"logout", "POST", "/api/logout", map[string]any{}},
		{"draft", "POST", "/api/drafts", map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "base_revision": "rev_test", "expected_version": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := businessSnapshot(t, f.s)
			w := request(t, f.s, tc.method, tc.path, tc.body, f.admin)
			if w.Code != 500 {
				t.Fatal("audit failure not returned", w.Code, w.Body.String())
			}
			after := businessSnapshot(t, f.s)
			for table, rows := range before {
				if !reflect.DeepEqual(rows, after[table]) {
					t.Fatalf("audit failure left partial mutation in %s", table)
				}
			}
		})
	}
	if f.calls.Load() != 0 {
		t.Fatal("local management called Core")
	}
}

func TestMutationRechecksSessionRatherThanCachedUser(t *testing.T) {
	f := newPermissionFixture(t)
	b, _ := json.Marshal(map[string]any{"username": "not-created", "password": "audit-test-password", "role": "admin"})
	r := httptest.NewRequest("POST", "/api/users", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(f.member)
	r = r.WithContext(context.WithValue(r.Context(), userKey{}, User{ID: "member_a", Role: "admin"}))
	w := httptest.NewRecorder()
	f.s.createResource(w, r, "users")
	if w.Code != 403 {
		t.Fatal("cached admin identity bypassed transaction authorization", w.Code)
	}
	if _, err := f.s.db.Exec("DELETE FROM sessions WHERE digest=?", digest(f.member.Value)); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string]any{"app_id": "app_a", "name": "not-created"})
	r = httptest.NewRequest("POST", "/api/keys", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(f.member)
	r = r.WithContext(context.WithValue(r.Context(), userKey{}, User{ID: "member_a", Role: "member"}))
	w = httptest.NewRecorder()
	f.s.createKey(w, r)
	if w.Code != 401 {
		t.Fatal("logged out session bypassed transaction authorization", w.Code)
	}
}

func TestExternalAuditIntentAndUncertainResultAreDurable(t *testing.T) {
	var calls atomic.Int32
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeJSON(w, 201, map[string]string{"id": "sec_test_reference"})
	}))
	cookie := adminLogin(t, s)
	if _, err := s.db.Exec("CREATE TRIGGER fail_intent BEFORE INSERT ON audit WHEN NEW.outcome='intent' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	input := map[string]string{"value": "private-test-upstream-value"}
	w := request(t, s, "POST", "/api/secrets", input, cookie)
	if w.Code != 500 || calls.Load() != 0 {
		t.Fatal("Core action escaped failed intent", w.Code, calls.Load())
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM admin_operations").Scan(&n); err != nil || n != 0 {
		t.Fatal("partial intent", n, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_intent"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("CREATE TRIGGER fail_result BEFORE INSERT ON audit WHEN NEW.outcome='completed' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	w = request(t, s, "POST", "/api/secrets", input, cookie)
	if w.Code != 502 || calls.Load() != 1 {
		t.Fatal(w.Code, calls.Load())
	}
	var result map[string]any
	json.Unmarshal(w.Body.Bytes(), &result)
	id, _ := result["audit_operation_id"].(string)
	var state string
	if err := s.db.QueryRow("SELECT status FROM admin_operations WHERE id=?", id).Scan(&state); err != nil || state != "unconfirmed" {
		t.Fatal("lost uncertainty", state, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewServer(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	cookie = adminLogin(t, restarted)
	w = request(t, restarted, "GET", "/api/audit?operation_id="+id, nil, cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "unconfirmed") || strings.Contains(w.Body.String(), input["value"]) {
		t.Fatal("audit result missing or leaked plaintext", w.Code)
	}
	if calls.Load() != 1 {
		t.Fatal("uncertain action retried on restart")
	}
}

func TestAuditPaginationFilteringAndNoSecrets(t *testing.T) {
	s := testPlatform(t, nil)
	seedApplication(t, s)
	cookie := adminLogin(t, s)
	w := request(t, s, "POST", "/api/keys", map[string]any{"name": "test", "app_id": "app"}, cookie)
	var key map[string]string
	json.Unmarshal(w.Body.Bytes(), &key)
	if w.Code != 201 {
		t.Fatal(w.Code)
	}
	for i := 0; i < 4; i++ {
		if err := recordAudit(s.db, User{ID: "system"}, "test_audit", "object", "committed", "", AuditDetails{}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[float64]bool{}
	path := "/api/audit?limit=2"
	for {
		w = request(t, s, "GET", path, nil, cookie)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		if strings.Contains(w.Body.String(), key["key"]) || strings.Contains(w.Body.String(), digest(key["key"])) || strings.Contains(w.Body.String(), "password_hash") {
			t.Fatal("secret leaked in audit")
		}
		var page struct {
			Data []map[string]any `json:"data"`
			Next *int64           `json:"next_cursor"`
		}
		if json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatal("invalid page")
		}
		for _, row := range page.Data {
			id := row["id"].(float64)
			if seen[id] {
				t.Fatal("duplicate audit page")
			}
			seen[id] = true
		}
		if page.Next == nil {
			break
		}
		path = fmt.Sprintf("/api/audit?limit=2&before=%d", *page.Next)
	}
	var total int
	s.db.QueryRow("SELECT count(*) FROM audit").Scan(&total)
	if len(seen) != total {
		t.Fatal("audit pagination omitted rows", len(seen), total)
	}
	w = request(t, s, "GET", "/api/audit?action=create_key&object_id="+key["id"], nil, cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "create_key") || strings.Contains(w.Body.String(), "test_audit") {
		t.Fatal("audit filter failed")
	}
	for _, path := range []string{"/api/audit?limit=0", "/api/audit?limit=201", "/api/audit?before=bad"} {
		if w = request(t, s, "GET", path, nil, cookie); w.Code != 400 {
			t.Fatal(path, w.Code)
		}
	}
}

func TestAuditMigrationPreservesUnclassifiedHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, migrationSQL := range []string{migration, migration2, migration3} {
		if _, err = db.Exec(migrationSQL); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("INSERT INTO audit(user_id,action,object_id,created_at) VALUES('old-user','create_key','old-key','2026-09-01T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var user, action, id, created, outcome, details string
	if err = db.QueryRow("SELECT user_id,action,object_id,created_at,outcome,details FROM audit").Scan(&user, &action, &id, &created, &outcome, &details); err != nil {
		t.Fatal(err)
	}
	if user != "old-user" || action != "create_key" || id != "old-key" || created != "2026-09-01T00:00:00Z" || outcome != "legacy" || details != "{}" {
		t.Fatal("migration rewrote or fabricated historical audit outcome")
	}
}
