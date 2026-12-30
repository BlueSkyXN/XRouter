package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func consoleFixture(t *testing.T, managed bool, up http.Handler) (*Server, Config, http.Handler, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if up != nil {
			up.ServeHTTP(w, r)
			return
		}
		w.Write([]byte(`{"id":"mock","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`))
	}))
	t.Cleanup(provider.Close)
	t.Setenv("CONSOLE_TEST_ADMIN", "fixture-admin")
	t.Setenv("CONSOLE_TEST_DATA", "fixture-data")
	t.Setenv("CONSOLE_TEST_PASSWORD", "fixture-console-password")
	t.Setenv("CONSOLE_TEST_MASTER", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)))
	t.Setenv("CONSOLE_TEST_SIGNING", strings.Repeat("s", 32))
	t.Setenv("CONSOLE_TEST_PLATFORM", "fixture-platform")
	t.Setenv("CONSOLE_TEST_UPSTREAM", "fixture-upstream")
	cfg := testConfigWithUpstream(provider.URL, map[string]string{"t": "model"})
	for id, account := range cfg.Accounts {
		account.Credential = CredentialRef{Env: "CONSOLE_TEST_UPSTREAM"}
		cfg.Accounts[id] = account
	}
	cfg.Routes = map[string]RouteConfig{"direct": {Type: "direct", Target: "t"}}
	cfg.Server.StateDir, cfg.Server.SecretKeyEnv = t.TempDir(), "CONSOLE_TEST_MASTER"
	cfg.Admin.Enabled, cfg.Admin.APIKeysEnv = true, "CONSOLE_TEST_ADMIN"
	cfg.Auth.APIKeysEnv = "CONSOLE_TEST_DATA"
	cfg.Console = ConsoleConfig{Enabled: true, PasswordEnv: "CONSOLE_TEST_PASSWORD"}
	cfg.Journal.Enabled = true
	if managed {
		cfg.Mode = "managed"
		cfg.Managed.SigningKeyEnv = "CONSOLE_TEST_SIGNING"
		cfg.Admin.PlatformKeysEnv = "CONSOLE_TEST_PLATFORM"
	}
	s, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, cfg, s.adminRoutes(), calls
}

func consoleRequest(h http.Handler, method, path string, input any, cookie *http.Cookie) *httptest.ResponseRecorder {
	b, _ := json.Marshal(input)
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func consoleLogin(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	w := consoleRequest(h, "POST", "/console/api/login", map[string]string{"password": "fixture-console-password"}, nil)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("insecure Console cookie")
	}
	return cookie
}

func TestConsoleReadOnlyAndCallAPIAuth(t *testing.T) {
	for _, managed := range []bool{false, true} {
		t.Run(map[bool]string{false: "standalone", true: "managed"}[managed], func(t *testing.T) {
			s, _, h, calls := consoleFixture(t, managed, nil)
			if err := s.journal.Begin(queryAttempt("a", "request")); err != nil {
				t.Fatal(err)
			}
			if err := s.journal.Finish("a", UpstreamResult{Status: 200}); err != nil {
				t.Fatal(err)
			}
			for _, auth := range []struct {
				token string
				want  int
			}{{"", 401}, {"fixture-data", 403}, {"fixture-admin", 200}} {
				r := httptest.NewRequest("GET", "/admin/v1/calls", nil)
				if auth.token != "" {
					r.Header.Set("Authorization", "Bearer "+auth.token)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != auth.want {
					t.Fatal(w.Code, auth.want)
				}
			}
			if w := consoleRequest(h, "GET", "/console/api/calls", nil, nil); w.Code != 401 {
				t.Fatal(w.Code)
			}
			if w := consoleRequest(h, "POST", "/console/api/login", map[string]string{"password": "wrong"}, nil); w.Code != 401 {
				t.Fatal(w.Code)
			}
			cookie := consoleLogin(t, h)
			for _, path := range []string{"calls", "runtime/status", "providers", "accounts", "models", "targets", "pools", "routes", "health", "scheduler/stats", "admission/stats"} {
				w := consoleRequest(h, "GET", "/console/api/"+path, nil, cookie)
				if w.Code != 200 || strings.Contains(w.Body.String(), "fixture-admin") || strings.Contains(w.Body.String(), "fixture-data") {
					t.Fatal(path, w.Code, w.Body.String())
				}
			}
			if w := consoleRequest(h, "POST", "/console/api/plan", map[string]any{"model": "direct", "body": map[string]any{"messages": []any{}}}, cookie); w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			if managed {
				for _, path := range []string{"runtime/apply", "runtime/rollback", "runtime/operations/op_12345678901234567890/cancel", "secrets", "events", "targets/t/test", "accounts/p-main/discover-models", "preview"} {
					w := consoleRequest(h, "POST", "/console/api/"+path, map[string]any{"confirm": true}, cookie)
					if w.Code != 403 {
						t.Fatal("managed Console mutation accepted", path, w.Code)
					}
				}
				// 即使部署错误地给两个环境变量相同值，Console 会话也不能变为 Platform writer。
				t.Setenv("CONSOLE_TEST_PLATFORM", "fixture-admin")
				h = s.adminRoutes()
				cookie = consoleLogin(t, h)
				if w := consoleRequest(h, "POST", "/console/api/secrets", map[string]string{"value": "not-saved"}, cookie); w.Code != 403 {
					t.Fatal("Console escalated to Platform identity", w.Code)
				}
			}
			if calls.Load() != 0 || s.journal.state.Ack != 0 {
				t.Fatal("read/Plan called provider or ACKed journal")
			}
			if w := consoleRequest(h, "GET", "/console/api/logout", nil, cookie); w.Code != 405 {
				t.Fatal("GET logout mutated session")
			}
			if w := consoleRequest(h, "POST", "/console/api/logout", nil, cookie); w.Code != 204 {
				t.Fatal(w.Code)
			}
			if w := consoleRequest(h, "GET", "/console/api/calls", nil, cookie); w.Code != 401 {
				t.Fatal("logged out session accepted")
			}
		})
	}
}

func TestConsoleCallQueryValidationAndDisabledJournal(t *testing.T) {
	s, _, h, _ := consoleFixture(t, false, nil)
	cookie := consoleLogin(t, h)
	longID := strings.Repeat("trace", 400)
	if err := s.journal.Begin(queryAttempt("long-id", longID)); err != nil {
		t.Fatal(err)
	}
	if w := consoleRequest(h, "GET", "/console/api/calls?request_id="+url.QueryEscape(longID), nil, cookie); w.Code != 200 || !strings.Contains(w.Body.String(), `"attempt_id":"long-id"`) {
		t.Fatal("valid journal identity cannot be queried", w.Code)
	}
	for _, query := range []string{"?limit=0", "?limit=201", "?cursor=bad", "?limit=1&limit=2", "?request_id=", "?phase=completed"} {
		if w := consoleRequest(h, "GET", "/console/api/calls"+query, nil, cookie); w.Code != 400 {
			t.Fatal(query, w.Code)
		}
	}
	s.journal = nil
	if w := consoleRequest(h, "GET", "/console/api/calls", nil, cookie); w.Code != 409 || !strings.Contains(w.Body.String(), "journal_disabled") {
		t.Fatal("disabled journal pretended empty", w.Code, w.Body.String())
	}
}

func TestConsolePreviousRevisionReadOnly(t *testing.T) {
	s, cfg, h, calls := consoleFixture(t, false, nil)
	cookie := consoleLogin(t, h)
	read := func() *httptest.ResponseRecorder {
		return consoleRequest(h, "GET", "/console/api/runtime/previous", nil, cookie)
	}
	if w := read(); w.Code != http.StatusNotFound {
		t.Fatalf("unexpected predecessor: %d", w.Code)
	}
	oldID := s.CurrentRevision().RevisionID
	cfg.Routes["later"] = RouteConfig{Type: "direct", Target: "t"}
	raw, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(raw, "compare"); err != nil {
		t.Fatal(err)
	}
	w := read()
	var previous struct {
		Revision string `json:"revision_id"`
		Manifest Config `json:"manifest"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &previous) != nil ||
		previous.Revision != oldID || previous.Manifest.Routes["direct"].Target != "t" ||
		previous.Manifest.Routes["later"].Target != "" || strings.Contains(w.Body.String(), "fixture-upstream") {
		t.Fatalf("wrong comparison snapshot: %d %s", w.Code, previous.Revision)
	}
	if calls.Load() != 0 || s.CurrentRevision().RevisionID == oldID {
		t.Fatal("comparing versions must not call an upstream or roll back")
	}
}

func TestConsoleCallDetailsPinActualRuntimeAcrossApply(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finishCall := func() { once.Do(func() { close(finish) }) }
	s, cfg, h, calls := consoleFixture(t, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-finish
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"content-not-recorded"}}],"usage":{"total_tokens":6}}`))
	}))
	t.Cleanup(finishCall)
	cookie := consoleLogin(t, h)
	oldRevision := s.runtime().RevisionID
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"direct","messages":[{"role":"user","content":"prompt-not-recorded"}]}`))
		r.Header.Set("Authorization", "Bearer fixture-data")
		r.Header.Set("X-Request-ID", "request/one?x=1&y=2")
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		done <- w
	}()
	select {
	case <-started:
	case w := <-done:
		t.Fatalf("request ended without dispatch: %d %s", w.Code, w.Body.String())
	case <-time.After(3 * time.Second):
		t.Fatal("upstream was not dispatched")
	}
	cfg.Routes["alias"] = RouteConfig{Type: "direct", Target: "t"}
	raw, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(raw, "console-test"); err != nil {
		finishCall()
		t.Fatal(err)
	}
	finishCall()
	if w := <-done; w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w := consoleRequest(h, "GET", "/console/api/calls?request_id="+url.QueryEscape("request/one?x=1&y=2"), nil, cookie)
	var page CallQueryPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(page.Data) != 1 || page.Data[0].Record.RuntimeRevision != oldRevision || oldRevision == s.runtime().RevisionID || page.Summary.KnownTokens != 6 || calls.Load() != 1 {
		t.Fatal("query returned current config instead of actual attempt", page)
	}
	if strings.Contains(w.Body.String(), "prompt-not-recorded") || strings.Contains(w.Body.String(), "content-not-recorded") {
		t.Fatal("call query persisted model content")
	}
}
