package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestVersionedConfigurationRequired(t *testing.T) {
	b, _ := os.ReadFile("config.example.json")
	var v map[string]any
	json.Unmarshal(b, &v)
	delete(v, "schema_version")
	b, _ = json.Marshal(v)
	if _, err := StrictDecodeConfig(b); err == nil {
		t.Fatal("unversioned JSON accepted")
	}
}
func TestSecretStoreEncryptionAndRuntimeRollback(t *testing.T) {
	t.Setenv("TEST_MASTER", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	cfg := testConfigWithTarget("t")
	cfg.Server.StateDir = t.TempDir()
	cfg.Server.SecretKeyEnv = "TEST_MASTER"
	cfg.Routes = map[string]RouteConfig{"svc": {Type: "direct", Target: "t"}}
	cfg.applyDefaults()
	store, err := openSecretStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.Create("first-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.Create("second-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(store.dir, a.ID+".json"))
	if bytes.Contains(raw, []byte("first-test-secret")) {
		t.Fatal("plaintext persisted")
	}
	account := cfg.Accounts["p-main"]
	account.Credential = CredentialRef{Secret: a.ID}
	cfg.Accounts["p-main"] = account
	s, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	old := s.requestView()
	account.Credential.Secret = b.ID
	cfg.Accounts["p-main"] = account
	raw, _ = json.Marshal(cfg)
	if err = s.ApplyManifest(raw, "test"); err != nil {
		t.Fatal(err)
	}
	if old.cfg.Runtime.Endpoints["p-main"].APIKey != "first-test-secret" || s.runtime().Catalog.Endpoints["p-main"].APIKey != "second-test-secret" {
		t.Fatal("credential view not pinned")
	}
	if err = s.RollbackToLastKnownGood(); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.runtime().Catalog.Endpoints["p-main"].APIKey != "first-test-secret" {
		t.Fatal("rollback did not survive restart")
	}
	t.Setenv("TEST_MASTER", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
	wrong, _ := openSecretStore(cfg)
	if _, err = wrong.Resolve(a.ID); err == nil {
		t.Fatal("wrong encryption key accepted")
	}
}
func TestKnownUsageNormalization(t *testing.T) {
	for _, tc := range []struct {
		body  string
		known bool
		total int64
	}{
		{`{"usage":{"prompt_tokens":5,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":3}}}`, true, 7},
		{`{"usage":{"input_tokens":5,"output_tokens":2,"input_tokens_details":{"cached_tokens":3}}}`, true, 7},
		{`{"usage":{"total_tokens":0}}`, true, 0},
		{`{"usage":{"input_tokens":5}}`, false, 0},
		{`{"usage":{"total_tokens":-1,"input_tokens":5,"output_tokens":2}}`, false, 0},
		{`{"usage":{"input_tokens":9223372036854775807,"output_tokens":1}}`, false, 0},
		{`{}`, false, 0},
	} {
		got := knownTotalTokens([]byte(tc.body))
		if (got != nil) != tc.known || (got != nil && *got != tc.total) {
			t.Fatalf("usage normalization failed: %s => %v", tc.body, got)
		}
	}
}

func TestCallJournalRecoveryAckAndBounds(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenCallJournal(dir, 4*journalRecordLimit)
	if err != nil {
		t.Fatal(err)
	}
	if err = j.Begin(CallRecord{AttemptID: "a", RequestID: "r"}); err != nil {
		t.Fatal(err)
	}
	page, _ := j.Read(0, 100)
	if len(page.Records) != 1 {
		t.Fatal(page)
	}
	if err = j.Ack(page.ProducerID, 1); err != nil {
		t.Fatal(err)
	}
	recovered, err := OpenCallJournal(dir, 4*journalRecordLimit)
	if err != nil {
		t.Fatal(err)
	}
	page, err = recovered.Read(1, 100)
	if err != nil || len(page.Records) != 1 || page.Records[0].Phase != "interrupted" || page.Records[0].TotalTokens != nil {
		t.Fatalf("recovery: %#v %v", page, err)
	}
	if err = recovered.Ack(page.ProducerID, page.Next); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		id := randomID("a_")
		if err = recovered.Begin(CallRecord{AttemptID: id}); err != nil {
			t.Fatal(err)
		}
		if err = recovered.Finish(id, UpstreamResult{Status: 200, Body: []byte(`{"usage":{"total_tokens":7}}`)}); err != nil {
			t.Fatal(err)
		}
		if err = recovered.Ack(page.ProducerID, recovered.last); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = recovered.Read(0, 1); err == nil {
		t.Fatal("lost cursor not detected")
	}
	if err = recovered.Ack("another-producer", recovered.last); err == nil {
		t.Fatal("foreign ack accepted")
	}
	bounded, err := OpenCallJournal(t.TempDir(), 2*journalRecordLimit)
	if err != nil {
		t.Fatal(err)
	}
	if err = bounded.Begin(CallRecord{AttemptID: "a"}); err != nil {
		t.Fatal(err)
	}
	if err = bounded.Begin(CallRecord{AttemptID: "b"}); err == nil {
		t.Fatal("terminal reservation not enforced")
	}
	if err = bounded.Finish("a", UpstreamResult{Status: 200}); err != nil {
		t.Fatal("terminal did not fit", err)
	}
}
func TestStreamUsageCaptureBounded(t *testing.T) {
	c := &streamUsageCapture{}
	c.Write([]byte("data: " + strings.Repeat("x", 100000) + "\n"))
	c.Write([]byte("data: {\"usage\":{\"total_tokens\":99}}\n\n"))
	if c.body() != nil {
		t.Fatal("treated the suffix of an oversized event as a standalone usage report")
	}
	c.Write([]byte(strings.Repeat("data:       \n", 12000) + "data: {\"usage\":{\"total_tokens\":99}}\n\n"))
	if c.body() != nil {
		t.Fatal("multiline data escaped the event bound")
	}
	c.Write([]byte("data: {\"usage\":{\"total_tokens\":9}}\n\n"))
	if n := knownTotalTokens(c.body()); n == nil || *n != 9 {
		t.Fatalf("usage=%s", c.body())
	}
	if cap(c.line) > 128<<10 {
		t.Fatal("unbounded stream buffer")
	}
}

func TestStreamUsageCaptureWaitsForWholeEvent(t *testing.T) {
	c := &streamUsageCapture{observer: &actorExcerpt{}}
	for _, b := range []byte("data: {\"choices\":[\r\ndata: {\"delta\":{\"content\":\"one\"}}]}\r\n\r\ndata: {\"usage\":\r\ndata:{\"total_tokens\":3}}\r\n") {
		c.Write([]byte{b})
	}
	if c.body() != nil || c.observer.text.String() != "one" || c.streamError {
		t.Fatal("wrong event boundary or actor observation")
	}
	c.Write([]byte("\r\n"))
	if total := knownTotalTokens(c.body()); total == nil || *total != 3 || c.streamError {
		t.Fatalf("usage=%s", c.body())
	}
}

func TestManagedRequestScopeSignatureAndJournal(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chat-test","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`))
	}))
	defer up.Close()
	t.Setenv("PLATFORM_DATA_TEST", "data-test")
	t.Setenv("PLATFORM_ADMIN_TEST", "platform-admin-test")
	t.Setenv("CONSOLE_ADMIN_TEST", "console-admin-test")
	t.Setenv("SIGNING_TEST", strings.Repeat("s", 32))
	cfg := testConfigWithTarget("t")
	account := cfg.Accounts["p-main"]
	account.BaseURL = up.URL
	cfg.Accounts["p-main"] = account
	cfg.Mode = "managed"
	cfg.Server.StateDir = t.TempDir()
	cfg.Managed.SigningKeyEnv = "SIGNING_TEST"
	cfg.Auth.APIKeysEnv = "PLATFORM_DATA_TEST"
	cfg.Admin.APIKeysEnv = "CONSOLE_ADMIN_TEST"
	cfg.Admin.PlatformKeysEnv = "PLATFORM_ADMIN_TEST"
	cfg.Routes = map[string]RouteConfig{"svc": {Type: "direct", Target: "t"}}
	cfg.Services = map[string]ServiceSpec{"public": {Route: "svc", Targets: []string{"t"}, MaxCalls: 1}}
	s, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	makeRequest := func(body map[string]any, revision string, badSignature bool) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		hash := sha256.Sum256(raw)
		ctx := ManagedContext{Version: "xrouter.context.v1", RequestID: randomID("req_"), AppID: "app", ServiceID: "public", Revision: revision, ExpiresAt: time.Now().Add(time.Minute).Unix(), Path: "/v1/chat/completions", BodySHA256: hex.EncodeToString(hash[:])}
		b, _ := json.Marshal(ctx)
		encoded := base64.RawURLEncoding.EncodeToString(b)
		mac := hmac.New(sha256.New, []byte(strings.Repeat("s", 32)))
		mac.Write([]byte(encoded))
		sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		if badSignature {
			sig = "bad"
		}
		r := httptest.NewRequest("POST", ctx.Path, bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer data-test")
		r.Header.Set("X-XRouter-Context", encoded+"."+sig)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		return w
	}
	body := map[string]any{"model": "svc", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
	if w := makeRequest(body, s.CurrentRevision().RevisionID, true); w.Code != 401 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := makeRequest(body, "stale", false); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	body["xrouter"] = map[string]any{"target": "t"}
	if w := makeRequest(body, s.CurrentRevision().RevisionID, false); w.Code != 403 {
		t.Fatal(w.Code, w.Body.String())
	}
	delete(body, "xrouter")
	if calls.Load() != 0 {
		t.Fatal("rejected requests reached upstream")
	}
	if w := makeRequest(body, s.CurrentRevision().RevisionID, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	page, err := s.journal.Read(0, 20)
	if err != nil || len(page.Records) != 2 || page.Records[1].AppID != "app" || page.Records[1].TotalTokens == nil || *page.Records[1].TotalTokens != 3 {
		t.Fatalf("journal %#v %v", page, err)
	}
	r := httptest.NewRequest("POST", "/admin/v1/runtime/rollback", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer console-admin-test")
	w := httptest.NewRecorder()
	s.adminRoutes().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("console mutation allowed", w.Code)
	}
	r = httptest.NewRequest("POST", "/admin/v1/runtime/rollback", strings.NewReader(`{"expected_active_revision":"`+s.CurrentRevision().RevisionID+`"}`))
	r.Header.Set("Authorization", "Bearer platform-admin-test")
	w = httptest.NewRecorder()
	s.adminRoutes().ServeHTTP(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "operation_id_required") {
		t.Fatal("managed mutation accepted without operation ID", w.Code, w.Body.String())
	}
	r = httptest.NewRequest("POST", "/admin/v1/runtime/operations/op_"+strings.Repeat("x", 32)+"/cancel", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer console-admin-test")
	w = httptest.NewRecorder()
	s.adminRoutes().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("ordinary admin canceled managed operation", w.Code)
	}
}
