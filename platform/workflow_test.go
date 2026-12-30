package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchemaMigrationPreservesExistingData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(migration); err != nil {
		t.Fatal(err)
	}
	db.Exec("INSERT INTO teams(id,name,quota) VALUES('old','Old',123)")
	db.Close()
	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	var quota, capacity, version int
	if err = db.QueryRow("SELECT name,quota,max_inflight FROM teams WHERE id='old'").Scan(&name, &quota, &capacity); err != nil {
		t.Fatal(err)
	}
	db.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&version)
	if name != "Old" || quota != 123 || capacity != 100 || version != 10 {
		t.Fatal(name, quota, capacity, version)
	}
	db.Close()
	db, err = openDB(path)
	if err != nil {
		t.Fatal("migration not idempotent", err)
	}
	db.Close()
}

func TestDraftPublicationUsesSavedServiceSnapshot(t *testing.T) {
	var applied map[string]any
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/v1/validate":
			writeJSON(w, 200, map[string]any{"valid": true, "revision_digest": strings.Repeat("a", 64)})
		case "/admin/v1/runtime/apply":
			if err := json.NewDecoder(r.Body).Decode(&applied); err != nil {
				t.Error(err)
			}
			writeJSON(w, 200, map[string]any{})
		case "/admin/v1/runtime/status":
			writeJSON(w, 200, map[string]any{"revision_id": "rev_aaaaaaaaaaaa"})
		default:
			if strings.HasPrefix(r.URL.Path, "/admin/v1/runtime/operations/") {
				writeJSON(w, 200, map[string]any{"schema": "xrouter.operation.v1", "operation_id": strings.TrimPrefix(r.URL.Path, "/admin/v1/runtime/operations/"), "kind": "apply", "expected_active_revision": "rev_old", "status": "committed", "revision_id": "rev_aaaaaaaaaaaa"})
			}
		}
	}))
	seedApplication(t, s)
	cookie := adminLogin(t, s)
	w := request(t, s, "POST", "/api/drafts", map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "base_revision": "rev_old", "expected_version": 0}, cookie)
	var draft struct {
		ID string `json:"id"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &draft) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := s.db.Exec("UPDATE services SET route_id='edited',targets='[\"edited\"]',max_calls=5"); err != nil {
		t.Fatal(err)
	}
	w = request(t, s, "POST", "/api/publish", map[string]any{"draft_id": draft.ID, "draft_version": 1, "expected_revision": "rev_old"}, cookie)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	service := applied["manifest"].(map[string]any)["services"].(map[string]any)["service"].(map[string]any)
	if service["route"] != "route" || service["max_calls"] != float64(1) || service["targets"].([]any)[0] != "target" {
		t.Fatal("publication substituted edited service definition", service)
	}
}

func TestConfigValidationDoesNotPublishOrSave(t *testing.T) {
	var validates atomic.Int32
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/v1/validate" {
			t.Errorf("unexpected Core operation %s", r.URL.Path)
			w.WriteHeader(500)
			return
		}
		validates.Add(1)
		writeJSON(w, 200, map[string]bool{"valid": true})
	}))
	w := request(t, s, "POST", "/api/validate", map[string]any{"schema_version": "xrouter/v1"}, adminLogin(t, s))
	if w.Code != 200 || validates.Load() != 1 {
		t.Fatal(w.Code, validates.Load())
	}
	var count int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM releases)+(SELECT count(*) FROM drafts)").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestPublicationTimeoutAndRestartNeverReapply(t *testing.T) {
	var calls atomic.Int32
	var visible atomic.Bool
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/v1/validate":
			writeJSON(w, 200, map[string]any{"valid": true, "revision_digest": strings.Repeat("b", 64)})
		case "/admin/v1/runtime/apply":
			calls.Add(1)
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		case "/admin/v1/runtime/status":
			rev := "rev_old"
			if visible.Load() {
				rev = "rev_bbbbbbbbbbbb"
			}
			writeJSON(w, 200, map[string]any{"revision_id": rev})
		default:
			if visible.Load() && strings.HasPrefix(r.URL.Path, "/admin/v1/runtime/operations/") {
				writeJSON(w, 200, map[string]any{"schema": "xrouter.operation.v1", "operation_id": strings.TrimPrefix(r.URL.Path, "/admin/v1/runtime/operations/"), "kind": "apply", "expected_active_revision": "rev_old", "status": "committed", "revision_id": "rev_bbbbbbbbbbbb"})
			} else {
				http.NotFound(w, r)
			}
		}
	}))
	s.client.Timeout = 100 * time.Millisecond
	cookie := adminLogin(t, s)
	w := request(t, s, "POST", "/api/publish", map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "expected_revision": "rev_old"}, cookie)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request(t, s, "POST", "/api/publish", map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "expected_revision": "rev_old"}, cookie)
	if w.Code != 409 || calls.Load() != 1 {
		t.Fatal("uncertain mutation replayed", w.Code, calls.Load())
	}
	// 模拟收到上游结果前退出：重启后的 publishing 只能转为待核实。
	if _, err := s.db.Exec("UPDATE releases SET status='publishing'"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewServer(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	var state string
	if err = restarted.db.QueryRow("SELECT status FROM releases").Scan(&state); err != nil || state != "unconfirmed" {
		t.Fatal(state, err)
	}
	visible.Store(true)
	if _, err = restarted.readAndReconcileRuntime(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = restarted.db.QueryRow("SELECT status FROM releases").Scan(&state); err != nil || state != "active" || calls.Load() != 1 {
		t.Fatal(state, err, calls.Load())
	}
}

func TestInferenceCancelReleasesAllCapacityWithoutReplay(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: {}\n\n"))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	seedApplication(t, s)
	w := request(t, s, "POST", "/api/keys", map[string]any{"app_id": "app", "name": "cancel"}, adminLogin(t, s))
	var key map[string]string
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &key) != nil {
		t.Fatal(w.Code)
	}
	s.activeRevision = "rev_test"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewBufferString(`{"model":"service","stream":true,"messages":[]}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+key["key"])
	r.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() { defer close(done); s.Routes().ServeHTTP(httptest.NewRecorder(), r) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no upstream dispatch")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not stop")
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("Core cancellation not propagated")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if calls.Load() != 1 || len(s.inflight) != 0 {
		t.Fatal("replay or leaked capacity", calls.Load(), s.inflight)
	}
}

func TestDraftVersionsAndCredentialBoundary(t *testing.T) {
	s := testPlatform(t, nil)
	seedApplication(t, s)
	cookie := adminLogin(t, s)
	manifest := map[string]any{"schema_version": "xrouter/v1", "accounts": map[string]any{"a": map[string]any{"credential_ref": map[string]any{"secret": "sec_ref"}}}}
	input := map[string]any{"manifest": manifest, "base_revision": "rev_base", "expected_version": 0}
	w := request(t, s, "POST", "/api/drafts", input, cookie)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var saved struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	}
	json.Unmarshal(w.Body.Bytes(), &saved)
	if saved.Version != 1 {
		t.Fatal(saved)
	}
	input["id"] = saved.ID
	input["expected_version"] = 1
	w = request(t, s, "POST", "/api/drafts", input, cookie)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request(t, s, "POST", "/api/drafts", input, cookie)
	if w.Code != 409 {
		t.Fatal("stale draft overwritten", w.Code)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM draft_versions WHERE draft_id=?", saved.ID).Scan(&n)
	if n != 2 {
		t.Fatal("history not preserved", n)
	}
	manifest["accounts"] = map[string]any{"a": map[string]any{"credential_ref": map[string]any{"value": "never-persist-this"}}}
	input["expected_version"] = 2
	w = request(t, s, "POST", "/api/drafts", input, cookie)
	if w.Code != 400 {
		t.Fatal("raw secret accepted", w.Code)
	}
	var raw string
	s.db.QueryRow("SELECT manifest FROM drafts WHERE id=?", saved.ID).Scan(&raw)
	if strings.Contains(raw, "never-persist") {
		t.Fatal("plaintext stored")
	}
}

func TestPublicationReconcileAndNoReplay(t *testing.T) {
	s := testPlatform(t, nil)
	_, err := s.db.Exec("INSERT INTO releases(id,status,expected_revision,revision,created_at) VALUES('pending','unconfirmed','rev_old','rev_new',?)", now())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if s.allowPublication(w) || w.Code != 409 {
		t.Fatal("uncertain publication did not block new mutation")
	}
	if err = s.reconcileReleases(map[string]any{"revision_id": "rev_old"}); err != nil {
		t.Fatal(err)
	}
	var state string
	s.db.QueryRow("SELECT status FROM releases WHERE id='pending'").Scan(&state)
	if state != "unconfirmed" {
		t.Fatal("uncertainty was guessed", state)
	}
	if err = s.reconcileReleases(map[string]any{"revision_id": "rev_new", "previous_revision": "rev_old"}); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow("SELECT status FROM releases WHERE id='pending'").Scan(&state)
	if state != "active" {
		t.Fatal(state)
	}
	if err = s.reconcileReleases(map[string]any{"revision_id": "rev_later", "previous_revision": "rev_new"}); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow("SELECT status FROM releases WHERE id='pending'").Scan(&state)
	if state != "superseded" {
		t.Fatal(state)
	}
}

func TestKeyRecoveryAndLayeredConcurrency(t *testing.T) {
	s := testPlatform(t, nil)
	seedApplication(t, s)
	cookie := adminLogin(t, s)
	w := request(t, s, "POST", "/api/keys", map[string]any{"app_id": "app", "name": "temporary"}, cookie)
	var key map[string]string
	json.Unmarshal(w.Body.Bytes(), &key)
	w = request(t, s, "DELETE", "/api/keys/"+key["id"], nil, cookie)
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+key["key"])
	if _, err := s.authenticateKey(r); err == nil {
		t.Fatal("deleted key accepted")
	}
	k := applicationKey{ID: "one", AppID: "a", ProjectID: "p", TeamID: "t", MaxInflight: 10, TeamInflight: 1, ProjectInflight: 10, KeyInflight: 10}
	if err := s.acquire(context.Background(), k); err != nil {
		t.Fatal(err)
	}
	other := k
	other.ID = "two"
	other.AppID = "b"
	if err := s.acquire(context.Background(), other); err == nil {
		t.Fatal("team limit bypassed across apps")
	}
	s.release(k)
	if err := s.acquire(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	s.release(other)
	if len(s.inflight) != 0 {
		t.Fatal("capacity not released", s.inflight)
	}
}

func TestMemberCannotMutatePlatform(t *testing.T) {
	s := testPlatform(t, nil)
	cookie := adminLogin(t, s)
	w := request(t, s, "POST", "/api/users", map[string]any{"username": "member", "password": "test-member-password", "role": "member"}, cookie)
	if w.Code != 201 {
		t.Fatal(w.Code)
	}
	w = request(t, s, "POST", "/api/login", map[string]string{"username": "member", "password": "test-member-password"}, nil)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	member := w.Result().Cookies()[0]
	for _, path := range []string{"/api/drafts", "/api/users", "/api/runtime", "/api/releases", "/api/capabilities"} {
		w = request(t, s, http.MethodGet, path, nil, member)
		if w.Code != 403 {
			t.Fatal(path, w.Code)
		}
	}
	w = request(t, s, "POST", "/api/keys", map[string]any{"app_id": "unowned", "name": "escape"}, member)
	if w.Code != 403 {
		t.Fatal("unowned app allowed", w.Code)
	}
	w = request(t, s, "POST", "/api/releases/other/resolve", map[string]any{"confirm": true, "expected_revision": "rev_old"}, member)
	if w.Code != 403 {
		t.Fatal("member resolved administrative release", w.Code)
	}
}
