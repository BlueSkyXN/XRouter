package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func secretAdminRequest(s *Server, method, path string, input any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(input)
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer fixture-admin")
	w := httptest.NewRecorder()
	s.adminRoutes().ServeHTTP(w, r)
	return w
}

func createTestSecret(t *testing.T, s *Server, value string) SecretMetadata {
	t.Helper()
	w := secretAdminRequest(s, "POST", "/admin/v1/secrets", map[string]string{"value": value})
	var m SecretMetadata
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &m) != nil || !secretIDPattern.MatchString(m.ID) || bytes.Contains(w.Body.Bytes(), []byte(value)) {
		t.Fatal("secret creation failed or exposed plaintext", w.Code)
	}
	return m
}

func applyTestSecret(t *testing.T, s *Server, cfg Config, id string) string {
	t.Helper()
	account := cfg.Accounts["p-main"]
	account.Credential = CredentialRef{Secret: id}
	cfg.Accounts["p-main"] = account
	raw, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(raw, "secret-test"); err != nil {
		t.Fatal(err)
	}
	return s.runtime().RevisionID
}

func TestSecretHotPublishFailureInflightRollbackAndRecovery(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finishCall := func() { once.Do(func() { close(finish) }) }
	seen := make(chan string, 8)
	s, cfg, _, calls := consoleFixture(t, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["user"] == "inflight" {
			close(started)
			<-finish
		}
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`))
	}))
	t.Cleanup(finishCall)
	a := createTestSecret(t, s, "first-fixture-secret")
	b := createTestSecret(t, s, "second-fixture-secret")
	oldRevision := applyTestSecret(t, s, cfg, a.ID)
	request := func(server *Server, id string) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{"model": "direct", "messages": []any{}, "user": id})
		r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(payload))
		r.Header.Set("Authorization", "Bearer fixture-data")
		r.Header.Set("X-Request-ID", id)
		w := httptest.NewRecorder()
		server.routes().ServeHTTP(w, r)
		return w
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request(s, "inflight") }()
	select {
	case <-started:
	case w := <-done:
		t.Fatal("old request never reached provider", w.Code)
	case <-time.After(3 * time.Second):
		t.Fatal("old request did not start")
	}
	if <-seen != "Bearer first-fixture-secret" {
		t.Fatal("old request used the wrong credential")
	}
	stateFile := filepath.Join(cfg.Server.StateDir, "state.json")
	before, _ := os.ReadFile(stateFile)
	account := cfg.Accounts["p-main"]
	account.Credential = CredentialRef{Secret: "sec_" + strings.Repeat("0", 32)}
	cfg.Accounts["p-main"] = account
	raw, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(raw, "missing-secret"); err == nil {
		t.Fatal("missing secret published")
	}
	after, _ := os.ReadFile(stateFile)
	if !bytes.Equal(before, after) || s.runtime().RevisionID != oldRevision {
		t.Fatal("failed credential compile changed runtime or commit record")
	}
	if w := request(s, "after-failure"); w.Code != 200 || <-seen != "Bearer first-fixture-secret" {
		t.Fatal("old runtime stopped working after failed publish", w.Code)
	}
	account.Credential.Secret = b.ID
	cfg.Accounts["p-main"] = account
	raw, _ = json.Marshal(cfg)
	candidate := NewManifestCompiler().Compile(raw, "secret-test")
	if candidate.Err != nil {
		t.Fatal(candidate.Err)
	}
	blocked := filepath.Join(cfg.Server.StateDir, "revisions", candidate.Snapshot.RevisionID+".json")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyManifest(raw, "secret-write-failure"); err == nil {
		t.Fatal("failed revision write published new credential")
	}
	after, _ = os.ReadFile(stateFile)
	if !bytes.Equal(before, after) || s.runtime().Catalog.Endpoints["p-main"].APIKey != "first-fixture-secret" {
		t.Fatal("failed commit replaced active credential")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	newRevision := applyTestSecret(t, s, cfg, b.ID)
	if newRevision == oldRevision {
		t.Fatal("credential reference did not change revision")
	}
	if w := request(s, "new-view"); w.Code != 200 || <-seen != "Bearer second-fixture-secret" {
		t.Fatal("new request did not use newly published credential", w.Code)
	}
	finishCall()
	select {
	case w := <-done:
		if w.Code != 200 {
			t.Fatal("inflight request failed across publication", w.Code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("inflight request did not finish")
	}
	page, err := s.journal.Read(0, 20)
	if err != nil || len(page.Records) != 6 {
		t.Fatal("attempt records incomplete", err)
	}
	for _, record := range page.Records {
		want := oldRevision
		if record.RequestID == "new-view" {
			want = newRevision
		}
		if record.RuntimeRevision != want {
			t.Fatal("attempt attributed to current instead of pinned revision")
		}
	}
	if err := s.RollbackToLastKnownGood(); err != nil || s.runtime().RevisionID != oldRevision {
		t.Fatal("credential rollback failed", err)
	}
	restarted, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if w := request(restarted, "restart"); w.Code != 200 || <-seen != "Bearer first-fixture-secret" {
		t.Fatal("rollback credential not restored", w.Code)
	}
	if calls.Load() != 4 {
		t.Fatal("unexpected upstream replay", calls.Load())
	}
	before, _ = os.ReadFile(stateFile)
	t.Setenv("CONSOLE_TEST_MASTER", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
	if _, err := NewServerChecked(cfg); err == nil {
		t.Fatal("restart accepted wrong master key")
	}
	after, _ = os.ReadFile(stateFile)
	if !bytes.Equal(before, after) {
		t.Fatal("failed restart overwrote saved runtime")
	}
	t.Setenv("CONSOLE_TEST_MASTER", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)))
	for _, path := range []string{"/admin/v1/secrets", "/admin/v1/runtime/export", "/admin/v1/calls", "/admin/v1/events"} {
		w := secretAdminRequest(restarted, "GET", path, nil)
		for _, secret := range []string{"first-fixture-secret", "second-fixture-secret"} {
			if bytes.Contains(w.Body.Bytes(), []byte(secret)) {
				t.Fatal("admin endpoint exposed secret", path)
			}
		}
	}
	if err := filepath.WalkDir(cfg.Server.StateDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if bytes.Contains(b, []byte("first-fixture-secret")) || bytes.Contains(b, []byte("second-fixture-secret")) {
			t.Error("plaintext in state file", filepath.Base(path))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSecretDeletionProtectsEveryRetainedRevision(t *testing.T) {
	s, cfg, _, _ := consoleFixture(t, false, nil)
	secrets := []SecretMetadata{}
	for _, value := range []string{"first-retained", "second-retained", "active-retained"} {
		m := createTestSecret(t, s, value)
		applyTestSecret(t, s, cfg, m.ID)
		secrets = append(secrets, m)
	}
	for _, m := range secrets {
		w := secretAdminRequest(s, "DELETE", "/admin/v1/secrets/"+m.ID, nil)
		if w.Code != 409 {
			t.Fatal("retained reference was deletable", w.Code)
		}
	}
	orphan := createTestSecret(t, s, "unreferenced-fixture")
	if w := secretAdminRequest(s, "DELETE", "/admin/v1/secrets/"+orphan.ID, nil); w.Code != 204 {
		t.Fatal("unreferenced credential deletion failed", w.Code)
	}
	ss, _ := openSecretStore(cfg)
	if _, err := ss.Resolve(orphan.ID); err == nil {
		t.Fatal("deleted credential still readable")
	}
}

func TestSecretDeletionRejectsCorruptRetainedRevision(t *testing.T) {
	for _, corruption := range []string{"{}", `{"schema_version":"xrouter/v1"}`, "changed-reference"} {
		t.Run(corruption, func(t *testing.T) {
			s, cfg, _, _ := consoleFixture(t, false, nil)
			a := createTestSecret(t, s, "retained-fixture")
			old := applyTestSecret(t, s, cfg, a.ID)
			b := createTestSecret(t, s, "new-fixture")
			applyTestSecret(t, s, cfg, b.ID)
			path := filepath.Join(cfg.Server.StateDir, "revisions", old+".json")
			bad := []byte(corruption)
			if corruption == "changed-reference" {
				original, _ := os.ReadFile(path)
				bad = bytes.ReplaceAll(original, []byte(a.ID), []byte(b.ID))
			}
			if err := os.WriteFile(path, bad, 0600); err != nil {
				t.Fatal(err)
			}
			if w := secretAdminRequest(s, "DELETE", "/admin/v1/secrets/"+a.ID, nil); w.Code != 500 {
				t.Fatal("corrupt revision permitted secret deletion", w.Code)
			}
			ss, _ := openSecretStore(cfg)
			if _, err := ss.Resolve(a.ID); err != nil {
				t.Fatal("retained secret lost", err)
			}
		})
	}
}

func TestSecretStoreRejectsCorruptionAndWriteFailure(t *testing.T) {
	t.Setenv("SECRET_FAULT_MASTER", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	cfg := Config{Server: ServerConfig{StateDir: t.TempDir(), SecretKeyEnv: "SECRET_FAULT_MASTER"}}
	ss, err := openSecretStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ss.Create("secret-fault-fixture")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ss.dir, m.ID+".json")
	original, _ := os.ReadFile(path)
	for _, field := range []string{"id", "nonce", "ciphertext", "created_at", "json", "oversize"} {
		t.Run(field, func(t *testing.T) {
			var v encryptedSecret
			json.Unmarshal(original, &v)
			switch field {
			case "id":
				v.ID = "sec_" + strings.Repeat("0", 32)
			case "nonce":
				v.Nonce = []byte{1}
			case "ciphertext":
				v.Ciphertext[0] ^= 1
			case "created_at":
				v.CreatedAt = time.Time{}
			}
			bad, _ := json.Marshal(v)
			if field == "json" {
				bad = []byte("{")
			} else if field == "oversize" {
				bad = append(original, bytes.Repeat([]byte{' '}, 65537)...)
			}
			if err := os.WriteFile(path, bad, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := ss.Resolve(m.ID); err == nil || strings.Contains(err.Error(), "secret-fault-fixture") {
				t.Fatal("corruption accepted or error exposed plaintext")
			}
		})
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../escape", m.ID + "/..", "", "sec_bad"} {
		if _, err := ss.Resolve(id); err == nil {
			t.Fatal("invalid ID accepted")
		}
	}
	for _, value := range []string{"", " \t", strings.Repeat("x", 16385)} {
		if _, err := ss.Create(value); err == nil {
			t.Fatal("invalid secret accepted")
		}
	}
	t.Setenv("SECRET_FAULT_MASTER", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
	wrong, _ := openSecretStore(cfg)
	if _, err := wrong.Resolve(m.ID); err == nil {
		t.Fatal("wrong master key decrypted credential")
	}
	broken := *ss
	broken.dir = filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(broken.dir, []byte("block writes"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := broken.Create("must-not-save"); err == nil {
		t.Fatal("failed write returned success")
	}
	if value, err := ss.Resolve(m.ID); err != nil || value != "secret-fault-fixture" {
		t.Fatal("failed write affected old credential")
	}
}

type slowSecretBody struct {
	reader io.Reader
	start  chan struct{}
	resume chan struct{}
	once   sync.Once
}

func (b *slowSecretBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.start) })
	<-b.resume
	return b.reader.Read(p)
}
func (b *slowSecretBody) Close() error { return nil }

func TestSecretUploadDoesNotBlockRuntimeReads(t *testing.T) {
	s, _, _, _ := consoleFixture(t, false, nil)
	body := &slowSecretBody{reader: strings.NewReader(`{"value":"slow-test"}`), start: make(chan struct{}), resume: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(body.resume) }) }
	t.Cleanup(unblock)
	r := httptest.NewRequest("POST", "/admin/v1/secrets", body)
	r.Header.Set("Authorization", "Bearer fixture-admin")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		s.adminRoutes().ServeHTTP(w, r)
		done <- w
	}()
	select {
	case <-body.start:
	case <-time.After(3 * time.Second):
		t.Fatal("upload never started")
	}
	status := make(chan *httptest.ResponseRecorder, 1)
	go func() { status <- secretAdminRequest(s, "GET", "/admin/v1/runtime/status", nil) }()
	select {
	case w := <-status:
		if w.Code != 200 {
			t.Error("runtime status failed", w.Code)
		}
	case <-time.After(time.Second):
		t.Error("slow credential upload blocked runtime reads")
	}
	unblock()
	if w := <-done; w.Code != 201 {
		t.Fatal("upload failed", w.Code)
	}
}
