package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func reviewConfig(t *testing.T) Config {
	t.Helper()
	c, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func reviewJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func reviewManifest(t *testing.T, c Config) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(reviewJSON(t, c), &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "admin")
	delete(m, "server")
	return reviewJSON(t, m)
}
func TestReviewSameConfigKeepsRevision(t *testing.T) {
	c := reviewConfig(t)
	s := NewServer(c)
	before := s.CurrentRevision().RevisionID
	if err := s.ApplyManifest(reviewJSON(t, c), "same"); err != nil {
		t.Fatal(err)
	}
	if after := s.CurrentRevision().RevisionID; after != before {
		t.Fatalf("same config changed revision: %s -> %s", before, after)
	}
	if s.snapshots.Previous() != nil {
		t.Fatal("same config created a false rollback revision")
	}
}
func TestReviewCompilerReturnsExecutableConfig(t *testing.T) {
	c := reviewConfig(t)
	r := NewManifestCompiler().Compile(reviewJSON(t, c), "test")
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if len(r.Snapshot.Config.Runtime.Targets) == 0 {
		t.Fatal("compiler returned Config.Runtime with no targets")
	}
}
func TestReviewExpectedRevisionConflict(t *testing.T) {
	c := reviewConfig(t)
	t.Setenv("REVIEW_ADMIN_KEY", "review-admin")
	c.Admin.APIKeysEnv = "REVIEW_ADMIN_KEY"
	s := NewServer(c)
	body := map[string]any{"manifest": json.RawMessage(reviewManifest(t, c)), "expected_active_revision": "rev_stale"}
	r := httptest.NewRequest(http.MethodPost, "/admin/v1/runtime/apply", bytes.NewReader(reviewJSON(t, body)))
	r.Header.Set("Authorization", "Bearer review-admin")
	w := httptest.NewRecorder()
	s.adminRoutes().ServeHTTP(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("stale write: got %d, want 409; %s", w.Code, w.Body.String())
	}
}
func TestReviewRestartRestoresAppliedRevision(t *testing.T) {
	c := reviewConfig(t)
	c.Server.StateDir = t.TempDir()
	s := NewServer(c)
	b := reviewConfig(t)
	b.Server = c.Server
	b.Routes["review-added"] = RouteConfig{Type: "direct", Target: "openai-fast"}
	if err := s.ApplyManifest(reviewJSON(t, b), "b"); err != nil {
		t.Fatal(err)
	}
	want := s.CurrentRevision().RevisionID
	restarted := NewServer(c)
	if restarted.CurrentRevision().RevisionID != want {
		t.Fatalf("restart lost active revision: want %s got %s", want, restarted.CurrentRevision().RevisionID)
	}
	if _, ok := restarted.cfg.Routes["review-added"]; !ok {
		t.Fatal("restart lost applied route")
	}
	if err := restarted.RollbackToLastKnownGood(); err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted.cfg.Routes["review-added"]; ok {
		t.Fatal("rollback after restart kept B")
	}
	if _, ok := NewServer(c).cfg.Routes["review-added"]; ok {
		t.Fatal("restart lost rollback")
	}
}
func TestReviewPersistenceFailureDoesNotApply(t *testing.T) {
	c := reviewConfig(t)
	s := NewServer(c)
	before := s.CurrentRevision().RevisionID
	block := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(block, []byte("block"), 0600); err != nil {
		t.Fatal(err)
	}
	s.snapshots.stateDir = block
	c.Routes["review-added"] = RouteConfig{Type: "direct", Target: "openai-fast"}
	if err := s.ApplyManifest(reviewJSON(t, c), "b"); err == nil {
		t.Fatal("failed persistence was reported as successful apply")
	}
	if s.CurrentRevision().RevisionID != before {
		t.Fatal("failed persistence changed active revision")
	}
}
func TestReviewPersistenceRejectsInlineSecret(t *testing.T) {
	c := reviewConfig(t)
	a := c.Accounts["openai-main"]
	a.Credential = CredentialRef{Value: "REVIEW_SECRET_MUST_NOT_BE_PERSISTED"}
	c.Accounts["openai-main"] = a
	sh := NewSnapshotHolder(t.TempDir())
	r := NewManifestCompiler().Compile(reviewJSON(t, c), "test")
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if err := sh.Apply(r.Snapshot); err == nil {
		t.Fatal("persistent snapshot accepted inline secret")
	}
}
func TestReviewConcurrentHTTPAuthAndApply(t *testing.T) {
	c := reviewConfig(t)
	c.Auth.APIKeys = []string{"review-data"}
	s := NewServer(c)
	handler := s.routes()
	b := reviewJSON(t, c)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				r := httptest.NewRequest("GET", "/v1/models", nil)
				r.Header.Set("Authorization", "Bearer review-data")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != 200 {
					t.Errorf("models status %d", w.Code)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			if err := s.ApplyManifest(b, "test"); err != nil {
				t.Errorf("apply: %v", err)
			}
		}
	}()
	wg.Wait()
}
func TestReviewConfigNullAndDuplicatesRejected(t *testing.T) {
	for _, b := range []string{"null", `{"providers":{},"providers":{}}`} {
		if _, err := StrictDecodeConfig([]byte(b)); err == nil {
			t.Errorf("accepted invalid root/duplicate: %s", b)
		}
	}
	c := reviewConfig(t)
	c.Server.RequestTimeoutMS = -1
	if result := NewManifestCompiler().Compile(reviewJSON(t, c), "negative-timeout"); result.Err == nil {
		t.Fatal("negative timeout was silently defaulted")
	}
}
