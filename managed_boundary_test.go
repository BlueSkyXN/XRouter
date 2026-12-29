package main

import (
	"bytes"
	"context"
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

func signedManagedRequest(t *testing.T, s *Server, path string, body map[string]any, change func(*ManagedContext)) *http.Request {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	c := ManagedContext{Version: "xrouter.context.v1", RequestID: "internal-request", AppID: "app", ServiceID: "public", Revision: s.runtime().RevisionID, ExpiresAt: time.Now().Add(time.Minute).Unix(), Path: path, BodySHA256: hex.EncodeToString(sum[:])}
	if change != nil {
		change(&c)
	}
	encoded, _ := json.Marshal(c)
	value := base64.RawURLEncoding.EncodeToString(encoded)
	mac := hmac.New(sha256.New, s.runtime().ManagedKey)
	mac.Write([]byte(value))
	r := httptest.NewRequest("POST", path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer fixture-data")
	r.Header.Set("X-XRouter-Context", value+"."+base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	return r
}

func managedBoundaryFixture(t *testing.T) (*Server, func() int32) {
	t.Helper()
	s, cfg, _, calls := consoleFixture(t, true, nil)
	cfg.Services = map[string]ServiceSpec{"public": {Route: "direct", Targets: []string{"t"}, MaxCalls: 1}}
	cfg.Targets["outside"] = cfg.Targets["t"]
	cfg.Routes["private"] = RouteConfig{Type: "direct", Target: "outside"}
	cfg.RequestOverrides.Enabled, cfg.RequestOverrides.AllowProviderKeyOverride = true, true
	b, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(b, "managed-boundary"); err != nil {
		t.Fatal(err)
	}
	return s, calls.Load
}

func TestManagedSignedContextAndOverrideMatrix(t *testing.T) {
	s, calls := managedBoundaryFixture(t)
	cases := []struct {
		name          string
		change        func(*ManagedContext)
		header, value string
		body          map[string]any
		want          int
	}{
		{name: "expired", change: func(c *ManagedContext) { c.ExpiresAt = time.Now().Add(-time.Second).Unix() }, want: 401},
		{name: "too long validity", change: func(c *ManagedContext) { c.ExpiresAt = time.Now().Add(10 * time.Minute).Unix() }, want: 401},
		{name: "wrong path", change: func(c *ManagedContext) { c.Path = "/v1/responses" }, want: 401},
		{name: "empty request", change: func(c *ManagedContext) { c.RequestID = "" }, want: 401},
		{name: "empty app", change: func(c *ManagedContext) { c.AppID = "" }, want: 401},
		{name: "unknown version", change: func(c *ManagedContext) { c.Version = "future" }, want: 401},
		{name: "body digest", change: func(c *ManagedContext) { c.BodySHA256 = strings.Repeat("0", 64) }, want: 401},
		{name: "stale revision", change: func(c *ManagedContext) { c.Revision = "stale" }, want: 409},
		{name: "unknown service", change: func(c *ManagedContext) { c.ServiceID = "private" }, want: 403},
		{name: "bare data key", header: "X-XRouter-Context", value: "", want: 401},
		{name: "forged signature", header: "X-XRouter-Context", value: "fake.fake", want: 401},
		{name: "admin is not data", header: "Authorization", value: "Bearer fixture-admin", want: 401},
		{name: "target header", header: "X-XRouter-Target", value: "outside", want: 403},
		{name: "key header", header: "X-XRouter-Provider-Key-p", value: "not-used", want: 403},
		{name: "route header", header: "X-XRouter-Route", value: "private", want: 403},
		{name: "shadow header", header: "X-XRouter-Shadow-Targets", value: "outside", want: 403},
		{name: "listener header", header: "X-XRouter-Listener-Targets", value: "outside", want: 403},
		{name: "private route", body: map[string]any{"model": "private"}, want: 403},
		{name: "direct target", body: map[string]any{"model": "outside"}, want: 403},
		{name: "target body", body: map[string]any{"xrouter": map[string]any{"target": "outside"}}, want: 403},
		{name: "key body", body: map[string]any{"xrouter": map[string]any{"provider_api_keys": map[string]any{"p": "not-used"}}}, want: 403},
		{name: "shadow body", body: map[string]any{"extra_body": map[string]any{"xrouter": map[string]any{"shadow_targets": []any{"outside"}}}}, want: 403},
		{name: "nested internal body", body: map[string]any{"extra_body": map[string]any{internalProviderAPIKeysKey: map[string]any{"p": "not-used"}}}, want: 403},
		{name: "internal body", body: map[string]any{internalProviderAPIKeysKey: map[string]any{"p": "not-used"}}, want: 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"model": "direct", "messages": []any{}}
			for key, value := range tc.body {
				body[key] = value
			}
			r := signedManagedRequest(t, s, "/v1/chat/completions", body, tc.change)
			if tc.header != "" {
				r.Header.Set(tc.header, tc.value)
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
		})
	}
	if calls() != 0 || s.journal.last != 0 {
		t.Fatal("denied request dispatched or entered journal")
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		body := map[string]any{"model": "direct", "user": "client-identity-not-owner"}
		if path == "/v1/responses" {
			body["input"] = "hello"
		} else {
			body["messages"] = []any{}
		}
		r := signedManagedRequest(t, s, path, body, nil)
		r.Header.Set("X-Request-ID", "client-request-not-owner")
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("X-Request-ID") != "internal-request" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	page, err := s.journal.Read(0, 20)
	if err != nil || len(page.Records) != 4 || calls() != 2 {
		t.Fatal(page, err, calls())
	}
	for _, record := range page.Records {
		if record.AppID != "app" || record.RequestID != "internal-request" || record.ServiceID != "public" {
			t.Fatal("untrusted attribution", record)
		}
	}
}

func TestManagedNamespaceAndInternalScope(t *testing.T) {
	s, calls := managedBoundaryFixture(t)
	body := map[string]any{"model": "direct", "messages": []any{map[string]any{"role": "user", "content": "identical prompt prefix"}}}
	controls := []XRouterControls{}
	for _, identity := range []struct{ app, session string }{{"team:app", "session"}, {"team", "app:session"}, {"team:app", "session"}} {
		r := signedManagedRequest(t, s, "/v1/chat/completions", body, func(c *ManagedContext) { c.AppID = identity.app })
		r.Header.Set("X-Session-ID", identity.session)
		view := s.requestView()
		incoming, ok := view.authenticateManaged(httptest.NewRecorder(), r, body)
		if !ok {
			t.Fatal("fixture context rejected")
		}
		c, err := view.controlsFromRequest(incoming, body)
		if err != nil {
			t.Fatal(err)
		}
		controls = append(controls, c)
		id := randomID("scope_")
		view.scheduler.AcquireRequest(id, 1)
		defer view.scheduler.ReleaseRequest(id)
		ctx := context.WithValue(incoming.Context(), scheduleCtxKey{}, id)
		for _, class := range []WorkClass{WorkClassEssential, WorkClassEnhancement, WorkClassBackground} {
			if result := view.callTargetWithLease(ctx, "outside", APIChat, body, incoming, class); result.Err == nil || !strings.Contains(result.Err.Error(), "unknown or disabled target") || result.UpstreamAttempted {
				t.Fatal("internal work escaped service scope", class)
			}
		}
		if result := view.streamTarget(ctx, httptest.NewRecorder(), "outside", APIChat, body, incoming); result.Err == nil || !strings.Contains(result.Err.Error(), "unknown or disabled target") || result.UpstreamAttempted {
			t.Fatal("stream escaped service scope")
		}
		// 正例确认同一上下文有可用预算，反例不是被空预算或调度器故障挡住。
		lease, _, err := view.acquireTargetLease(ctx, "t", APIChat, body, WorkClassEssential)
		if err != nil {
			t.Fatal("authorized scope lease rejected", err)
		}
		view.scheduler.ReleaseLease(lease)
	}
	if controls[0].SessionID == controls[1].SessionID || controls[0].SessionID != controls[2].SessionID {
		t.Fatal("application/session tuple collision or instability")
	}
	s.sticky.Set(controls[0].SessionID, "t", time.Minute)
	if _, ok := s.sticky.Get(controls[1].SessionID); ok {
		t.Fatal("cross-app sticky hit")
	}
	cache := NewPrefixCacheStore(PrefixCacheConfig{Enabled: true, HashSalt: "fixture-salt", PrefixChars: 256, MinPrefixChars: 1})
	a, _ := cache.PrefixKey(body, APIChat, RouteConfig{}, controls[0])
	b, _ := cache.PrefixKey(body, APIChat, RouteConfig{}, controls[1])
	if a == b || a == "" || calls() != 0 || s.journal.last != 0 {
		t.Fatal("scope/namespace isolation failed")
	}
}

func TestManagedIdentityKeyValuesMustNotOverlap(t *testing.T) {
	_, cfg, _, _ := consoleFixture(t, true, nil)
	for _, pair := range []struct{ env, value string }{{"CONSOLE_TEST_PLATFORM", "fixture-data"}, {"CONSOLE_TEST_PLATFORM", "fixture-admin"}, {"CONSOLE_TEST_DATA", "fixture-admin"}} {
		t.Run(pair.env+pair.value, func(t *testing.T) {
			t.Setenv(pair.env, pair.value)
			candidate := cfg
			candidate.Server.StateDir = t.TempDir()
			if _, err := NewServerChecked(candidate); err == nil || strings.Contains(err.Error(), pair.value) {
				t.Fatal("overlap accepted or key leaked", err)
			}
			if _, err := os.Stat(filepath.Join(candidate.Server.StateDir, "state.json")); !os.IsNotExist(err) {
				t.Fatal("invalid identities mutated runtime state")
			}
			b, _ := json.Marshal(candidate)
			if result := NewManifestCompiler().Compile(b, "fixture"); result.Err == nil {
				t.Fatal("compiler accepted overlapping identities")
			}
		})
	}
}

// B08：auto_v1 服务的托管作用域——签名请求按服务定义执行两阶段选择，
// primary/fallback 全部落在服务 targets 内；越权配置在发布期被拒绝。
func TestManagedAutoServiceScope(t *testing.T) {
	var inScope, outOfScope atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		if getString(b, "model") == "outside-model" {
			outOfScope.Add(1)
		} else {
			inScope.Add(1)
		}
		reviewCompletion(w, getString(b, "model"), "healthy")
	})
	s, cfg, _, _ := consoleFixture(t, true, up)
	t2 := cfg.Targets["t"]
	t2.UpstreamModel = "t2"
	cfg.Targets["t2"] = t2
	cfg.Models["t2"] = ModelSpec{Quality: 0.3, Capabilities: ModelCapabilitySpec{Chat: true}}
	outside := cfg.Targets["t"]
	outside.UpstreamModel = "outside-model"
	cfg.Targets["outside"] = outside
	cfg.Models["outside"] = cfg.Models["t2"]
	cfg.Routes["auto-svc"] = RouteConfig{Type: "auto", Candidates: []string{"t", "t2"}, MultiModel: "never"}
	cfg.Services = map[string]ServiceSpec{"auto-public": {Route: "auto-svc", Targets: []string{"t", "t2"}, MaxCalls: 4}}
	b, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(b, "auto-service"); err != nil {
		t.Fatalf("auto_v1 service rejected: %v", err)
	}
	// 正例：签名请求在服务范围内完成两阶段执行。
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "auto-svc", "messages": []any{}}, func(c *ManagedContext) {
		c.Path = "/v1/chat/completions"
		c.ServiceID = "auto-public"
	}))
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("x-xrouter-target"); got != "t" && got != "t2" {
		t.Fatalf("dispatch escaped service scope: %q", got)
	}
	if inScope.Load() == 0 || outOfScope.Load() != 0 {
		t.Fatalf("scope enforcement broken: in=%d out=%d", inScope.Load(), outOfScope.Load())
	}
	// 负例：服务 targets 缺少候选 → 发布拒绝（零派发）。
	before := inScope.Load()
	cfg.Services["auto-public"] = ServiceSpec{Route: "auto-svc", Targets: []string{"t"}, MaxCalls: 4}
	b, _ = json.Marshal(cfg)
	if err := s.ApplyManifest(b, "auto-service-escape"); err == nil {
		t.Fatal("closure escape accepted")
	}
	// 负例：judge 角色指向服务外 → 发布拒绝。
	cfg.Services["auto-public"] = ServiceSpec{Route: "auto-svc", Targets: []string{"t", "t2"}, MaxCalls: 4}
	cfg.Routes["auto-svc"] = RouteConfig{Type: "auto", Candidates: []string{"t", "t2"}, MultiModel: "never", Judge: JudgeConfig{Enabled: true, Target: "outside"}}
	b, _ = json.Marshal(cfg)
	if err := s.ApplyManifest(b, "auto-service-judge"); err == nil {
		t.Fatal("judge role outside service scope accepted")
	}
	if inScope.Load() != before || outOfScope.Load() != 0 {
		t.Fatalf("rejected publications dispatched upstream: in=%d out=%d", inScope.Load(), outOfScope.Load())
	}
}

// F12：mov_v2 服务发布与托管执行——v2 flow 可发布，旧 v1 flow 仍拒发。
func TestManagedMovV2ServiceGate(t *testing.T) {
	s, cfg, _, calls := consoleFixture(t, true, nil)
	for _, name := range []string{"ref1", "ref2", "agg"} {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["flow-v2"] = RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ref1", "ref2"}, Aggregator: "agg"}
	cfg.Services = map[string]ServiceSpec{"flow-svc": {Route: "flow-v2", Targets: []string{"ref1", "ref2", "agg"}, MaxCalls: 4}}
	b, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(b, "mov-v2"); err != nil {
		t.Fatalf("mov_v2 service rejected: %v", err)
	}
	// 旧 v1 flow 不能发布为新服务。
	cfg.Routes["flow-v1"] = RouteConfig{Type: "mov", Flow: "parallel_synthesize_v1", References: []string{"ref1", "ref2"}, Aggregator: "agg"}
	cfg.Services["flow-v1-svc"] = ServiceSpec{Route: "flow-v1", Targets: []string{"ref1", "ref2", "agg"}, MaxCalls: 4}
	b, _ = json.Marshal(cfg)
	if err := s.ApplyManifest(b, "mov-v1"); err == nil {
		t.Fatal("legacy v1 flow published as service")
	}
	// 托管签名请求执行 v2 flow。
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "flow-v2", "messages": []any{}}, func(c *ManagedContext) { c.ServiceID = "flow-svc" }))
	if w.Code != 200 {
		t.Fatalf("managed v2 flow status=%d body=%s", w.Code, w.Body.String())
	}
	if calls.Load() < 3 {
		t.Fatalf("flow calls=%d want >=3 (2 refs + aggregator)", calls.Load())
	}
}
