package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testPlatform(t *testing.T, core http.Handler) *Server {
	t.Helper()
	if core == nil {
		core = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	}
	up := httptest.NewServer(core)
	t.Cleanup(up.Close)
	s, err := NewServer(Settings{DBPath: filepath.Join(t.TempDir(), "test.db"), CoreURL: up.URL, AdminURL: up.URL, PublicURL: "http://platform.test", AdminKey: "test-admin-key", DataKey: "test-data-key", SigningKey: strings.Repeat("s", 32), AdminUser: "admin", AdminPassword: "test-password-long"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func request(t *testing.T, s *Server, method, path string, in any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(in)
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, r)
	return w
}
func adminLogin(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	w := request(t, s, "POST", "/api/login", map[string]string{"username": "admin", "password": "test-password-long"}, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	return w.Result().Cookies()[0]
}
func seedApplication(t *testing.T, s *Server) {
	t.Helper()
	var admin string
	if err := s.db.QueryRow("SELECT id FROM users WHERE username='admin'").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"INSERT INTO teams(id,name) VALUES('team','Team')", "INSERT INTO projects(id,team_id,name) VALUES('project','team','Project')", "INSERT INTO services(id,name,route_id,targets,max_calls) VALUES('service','Service','route','[\"target\"]',1)", "INSERT INTO team_services VALUES('team','service')"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("INSERT INTO apps(id,project_id,owner_id,name) VALUES('app','project',?,'App')", admin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO app_services VALUES('app','service')"); err != nil {
		t.Fatal(err)
	}
}
func TestLoginSessionAndDefaultDeny(t *testing.T) {
	s := testPlatform(t, nil)
	if w := request(t, s, "GET", "/api/users", nil, nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	c := adminLogin(t, s)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatal("insecure session cookie")
	}
	if w := request(t, s, "GET", "/api/users", nil, c); w.Code != 200 || strings.Contains(w.Body.String(), "password_hash") {
		t.Fatal(w.Code, w.Body.String())
	}
	r := httptest.NewRequest("POST", "/api/teams", strings.NewReader(`{"name":"evil"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://untrusted.invalid")
	r.AddCookie(c)
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("CSRF was accepted")
	}
	if w = request(t, s, "POST", "/api/logout", map[string]any{}, c); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w = request(t, s, "GET", "/api/users", nil, c); w.Code != 401 {
		t.Fatal("logged out session accepted")
	}
}
func TestKeyScopeAndDisable(t *testing.T) {
	s := testPlatform(t, nil)
	seedApplication(t, s)
	cookie := adminLogin(t, s)
	w := request(t, s, "POST", "/api/keys", map[string]any{"app_id": "app", "name": "test", "services": []string{"other"}}, cookie)
	if w.Code != 403 {
		t.Fatal("expanded service scope accepted", w.Code)
	}
	w = request(t, s, "POST", "/api/keys", map[string]any{"app_id": "app", "name": "test"}, cookie)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var value map[string]string
	json.Unmarshal(w.Body.Bytes(), &value)
	w = request(t, s, "GET", "/api/keys?app_id=app", nil, cookie)
	if strings.Contains(w.Body.String(), value["key"]) {
		t.Fatal("full API key leaked")
	}
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+value["key"])
	w = httptest.NewRecorder()
	s.Routes().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "service") {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := s.db.Exec("UPDATE teams SET enabled=0 WHERE id='team'"); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	s.Routes().ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("disabled team key accepted")
	}
}
func TestCollectorTransactionAndReplay(t *testing.T) {
	records := []map[string]any{collectorRecord(1, "attempt", "started"), collectorRecord(2, "attempt", "completed")}
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/v1/runtime/status":
			writeJSON(w, 200, map[string]any{"revision_id": "rev_test", "journal": map[string]any{"producer_id": "producer", "last_sequence": 2, "acknowledged": 0}})
		case "/admin/v1/events":
			if r.Method == "POST" {
				w.WriteHeader(204)
				return
			}
			data := records
			if r.URL.Query().Get("after") == "2" {
				data = []map[string]any{}
			}
			writeJSON(w, 200, map[string]any{"producer_id": "producer", "records": data, "next_cursor": 2, "acknowledged": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	seedApplication(t, s)
	if err := s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count, total int
	if err := s.db.QueryRow("SELECT count(*),sum(total_tokens) FROM attempts").Scan(&count, &total); err != nil {
		t.Fatal(err)
	}
	if count != 1 || total != 8 {
		t.Fatal(count, total)
	}
	// 人为回退游标单独验证相同记录重读去重；实际确认丢失不会回退持久游标。
	s.db.Exec("UPDATE cursors SET sequence=0")
	if err := s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow("SELECT count(*),sum(total_tokens) FROM attempts").Scan(&count, &total)
	if count != 1 || total != 8 {
		t.Fatal("replay duplicated usage")
	}
}
func TestSoftQuotaAndConcurrency(t *testing.T) {
	s := testPlatform(t, nil)
	seedApplication(t, s)
	s.db.Exec("UPDATE apps SET quota=5,max_inflight=1 WHERE id='app'")
	k := applicationKey{AppID: "app", ProjectID: "project", TeamID: "team", MaxInflight: 1}
	k.AppQuota.Valid = true
	k.AppQuota.Int64 = 5
	if err := s.acquire(context.Background(), k); err != nil {
		t.Fatal(err)
	}
	if err := s.acquire(context.Background(), k); err == nil {
		t.Fatal("concurrency cap bypassed")
	}
	s.release(k)
	_, err := s.db.Exec("INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES('p','a','app','service','r','completed',6,'known',?,?, '{}')", now(), time.Now().In(s.location).Format("2006-01"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.acquire(context.Background(), k); err == nil {
		t.Fatal("known-token quota bypassed")
	}
}
