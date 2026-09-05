package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServerForRouting() *Server {
	cfg := Config{
		RequestOverrides: RequestOverrideConfig{Enabled: true, MaxShadowTargets: 4, MaxListenerTargets: 4},
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat", "responses"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"cheap": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, JSON: true, Vision: true}, Quality: 0.4, LatencyMS: 100, Reliability: 0.9},
			"smart": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, JSON: true, Vision: true}, Quality: 0.9, LatencyMS: 200, Reliability: 0.9},
		},
		Targets: map[string]TargetSpec{
			"cheap": {Model: "cheap", Account: "p-main", UpstreamModel: "cheap", Protocol: "chat"},
			"smart": {Model: "smart", Account: "p-main", UpstreamModel: "smart", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/auto-single": {Type: "auto", Objective: "cost", MultiModel: "never", Candidates: []string{"cheap", "smart"}},
			"xrouter/auto":        {Type: "auto", Objective: "balanced", MultiModel: "auto", MoARoute: "xrouter/moa", MoAComplexityThreshold: 0.1, Candidates: []string{"cheap", "smart"}},
			"xrouter/moa":         {Type: "moa", References: []string{"cheap"}, Aggregator: "smart", AllowPartial: true},
		},
	}
	cfg.applyDefaults()
	return NewServer(cfg)
}

func TestAutoSingleDoesNotUseMoA(t *testing.T) {
	s := testServerForRouting()
	body := map[string]any{"model": "xrouter/auto-single", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/auto-single", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Route.Type != "auto" {
		t.Fatalf("expected auto single route, got %q", decision.Route.Type)
	}
	if len(decision.TargetNames) == 0 || decision.TargetNames[0] == "smart" && decision.RouteName == "xrouter/moa" {
		t.Fatalf("unexpected target decision: %+v", decision)
	}
}

func TestAutoEscalatesToMoAWhenComplex(t *testing.T) {
	s := testServerForRouting()
	body := map[string]any{"model": "xrouter/auto", "messages": []any{map[string]any{"role": "user", "content": "```go\nfunc main(){}\n``` debug architecture distributed concurrency"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/auto", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Route.Type != "moa" || decision.RouteName != "xrouter/moa" {
		t.Fatalf("expected MoA escalation, got type=%q route=%q", decision.Route.Type, decision.RouteName)
	}
}

func TestRequestBypassTargetOverride(t *testing.T) {
	s := testServerForRouting()
	body := map[string]any{
		"model":    "xrouter/auto",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
		"xrouter":  map[string]any{"mode": "bypass", "target": "cheap"},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/auto", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Route.Type != "direct" || len(decision.TargetNames) != 1 || decision.TargetNames[0] != "cheap" {
		t.Fatalf("expected direct cheap bypass, got %+v", decision)
	}
}

func TestRequestOverrideTargetMustResolveBeforeDryRun(t *testing.T) {
	s := testServerForRouting()
	body := map[string]any{
		"model":    "xrouter/auto",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
		"xrouter":  map[string]any{"mode": "bypass", "target": "missing-target", "dry_run": true},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if _, err := s.resolve("xrouter/auto", body, APIChat, r); err == nil || !strings.Contains(err.Error(), "missing-target") {
		t.Fatalf("expected missing target override to fail before dry-run, got %v", err)
	}
}

func TestRequestOverridePassthroughHonorsUnknownModelPolicy(t *testing.T) {
	cfg := Config{
		RequestOverrides: RequestOverrideConfig{Enabled: true},
		Providers: map[string]ProviderSpec{
			"openrouter": {Kind: "openrouter", Adapter: "openai_compatible_http_v1", Protocols: []string{"chat"}},
			"p":          {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"openrouter-main": {Provider: "openrouter", BaseURL: "http://example.invalid/api/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
			"p-main":          {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"cheap": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"cheap": {Model: "cheap", Account: "p-main", UpstreamModel: "cheap", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/auto": {Type: "direct", Target: "cheap"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	body := map[string]any{
		"model":    "anthropic/not-configured",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
		"xrouter":  map[string]any{"route": "xrouter/auto", "mode": "passthrough"},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if _, err := s.resolve("anthropic/not-configured", body, APIChat, r); err == nil || !strings.Contains(err.Error(), "unknown_model_policy=\"reject\"") {
		t.Fatalf("expected passthrough override to respect reject policy, got %v", err)
	}

	cfg.Routing.UnknownModelPolicy = "passthrough_openrouter"
	cfg.applyDefaults()
	s = NewServer(cfg)
	decision, err := s.resolve("anthropic/not-configured", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Route.Type != "direct" || len(decision.TargetNames) != 1 || decision.TargetNames[0] != "anthropic/not-configured" {
		t.Fatalf("expected explicit passthrough target, got %+v", decision)
	}
	target, ok := s.targetByName(decision.TargetNames[0])
	if !ok || target.Provider != "openrouter" {
		t.Fatalf("expected passthrough through openrouter, got target=%+v ok=%v", target, ok)
	}
}

func TestRequestOverrideFinalEscalatedRouteTargetsMustResolve(t *testing.T) {
	s := testServerForRouting()
	body := map[string]any{
		"model":    "xrouter/auto",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
		"xrouter":  map[string]any{"multi_model": "always", "aggregator": "missing-aggregator", "references": []any{"cheap"}},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if _, err := s.resolve("xrouter/auto", body, APIChat, r); err == nil || !strings.Contains(err.Error(), "missing-aggregator") {
		t.Fatalf("expected escalated MoA override target validation error, got %v", err)
	}
}

func TestRequestOverrideSideChannelTargetsMustResolve(t *testing.T) {
	s := testServerForRouting()
	body := map[string]any{
		"model":    "xrouter/auto-single",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
		"xrouter":  map[string]any{"shadow_targets": []any{"missing-shadow"}},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if _, err := s.resolve("xrouter/auto-single", body, APIChat, r); err == nil || !strings.Contains(err.Error(), "missing-shadow") {
		t.Fatalf("expected shadow target validation error, got %v", err)
	}

	body["xrouter"] = map[string]any{"listener_targets": []any{"missing-listener"}}
	if _, err := s.resolve("xrouter/auto-single", body, APIChat, r); err == nil || !strings.Contains(err.Error(), "missing-listener") {
		t.Fatalf("expected listener target validation error, got %v", err)
	}
}

func TestRequestOverrideRoutingTargetsLimitRejectsLargeLists(t *testing.T) {
	cfg := Config{
		RequestOverrides: RequestOverrideConfig{Enabled: true, MaxRoutingTargets: 2},
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"a": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
			"b": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
			"c": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"a": {Model: "a", Account: "p-main", UpstreamModel: "a", Protocol: "chat"},
			"b": {Model: "b", Account: "p-main", UpstreamModel: "b", Protocol: "chat"},
			"c": {Model: "c", Account: "p-main", UpstreamModel: "c", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/auto": {Type: "auto", Candidates: []string{"a", "b", "c"}},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	body := map[string]any{
		"model":    "xrouter/auto",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"xrouter":  map[string]any{"candidates": []any{"a", "b", "c"}},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if _, err := s.resolve("xrouter/auto", body, APIChat, r); err == nil || !strings.Contains(err.Error(), "max 2") {
		t.Fatalf("expected max_routing_targets error, got %v", err)
	}
}

func TestUnknownModelPolicyRejectDoesNotPassthrough(t *testing.T) {
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"openai":     {Kind: "openai", Adapter: "openai_http_v1", Protocols: []string{"chat", "responses"}},
			"openrouter": {Kind: "openrouter", Adapter: "openai_compatible_http_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"openai-main":     {Provider: "openai", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
			"openrouter-main": {Provider: "openrouter", BaseURL: "http://example.invalid/api/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models:  make(map[string]ModelSpec),
		Targets: make(map[string]TargetSpec),
		Pools:   make(map[string]PoolSpec),
		Routes:  make(map[string]RouteConfig),
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	body := map[string]any{"model": "definitely-unknown-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if _, err := s.resolve("definitely-unknown-model", body, APIChat, r); err == nil {
		t.Fatal("expected reject policy to reject unknown model")
	}
	if _, err := s.resolve("anthropic/not-configured", body, APIChat, r); err == nil {
		t.Fatal("expected reject policy to reject slash model without explicit passthrough")
	}
}

func TestUnknownModelPolicyPassthroughUsesExplicitProvider(t *testing.T) {
	base := Config{
		Providers: map[string]ProviderSpec{
			"openai":     {Kind: "openai", Adapter: "openai_http_v1", Protocols: []string{"chat", "responses"}},
			"openrouter": {Kind: "openrouter", Adapter: "openai_compatible_http_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"openai-main":     {Provider: "openai", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
			"openrouter-main": {Provider: "openrouter", BaseURL: "http://example.invalid/api/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models:  make(map[string]ModelSpec),
		Targets: make(map[string]TargetSpec),
		Pools:   make(map[string]PoolSpec),
		Routes:  make(map[string]RouteConfig),
	}
	body := map[string]any{"model": "anthropic/claude-3-haiku", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)

	openaiCfg := base
	openaiCfg.Routing.UnknownModelPolicy = "passthrough_openai"
	openaiCfg.applyDefaults()
	openaiServer := NewServer(openaiCfg)
	openaiDecision, err := openaiServer.resolve("anthropic/claude-3-haiku", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	openaiTarget, ok := openaiServer.targetByName(openaiDecision.TargetNames[0])
	if !ok || openaiTarget.Provider != "openai" {
		t.Fatalf("expected explicit OpenAI passthrough, got target=%+v ok=%v", openaiTarget, ok)
	}

	openrouterCfg := base
	openrouterCfg.Routing.UnknownModelPolicy = "passthrough_openrouter"
	openrouterCfg.applyDefaults()
	openrouterServer := NewServer(openrouterCfg)
	openrouterDecision, err := openrouterServer.resolve("plain-model-name", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	openrouterTarget, ok := openrouterServer.targetByName(openrouterDecision.TargetNames[0])
	if !ok || openrouterTarget.Provider != "openrouter" {
		t.Fatalf("expected explicit OpenRouter passthrough, got target=%+v ok=%v", openrouterTarget, ok)
	}
}

func TestConfiguredTargetBeatsDefaultRoute(t *testing.T) {
	cfg := Config{
		Routing: RoutingConfig{DefaultRoute: "xrouter/default"},
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"target-model":  {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
			"default-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"target-id":      {Model: "target-model", Account: "p-main", UpstreamModel: "target-model", Protocol: "chat"},
			"default-target": {Model: "default-model", Account: "p-main", UpstreamModel: "default-model", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/default": {Type: "direct", Target: "default-target"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	body := map[string]any{"model": "target-id", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	decision, err := s.resolve("target-id", body, APIChat, httptest.NewRequest("POST", "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if decision.RouteName != "target-id" || len(decision.TargetNames) != 1 || decision.TargetNames[0] != "target-id" {
		t.Fatalf("expected exact configured target, got %+v", decision)
	}
}

func TestPrefixTieBreaksDeterministicallyByRouteName(t *testing.T) {
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"a": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
			"b": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"a": {Model: "a", Account: "p-main", UpstreamModel: "a", Protocol: "chat"},
			"b": {Model: "b", Account: "p-main", UpstreamModel: "b", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/z/*": {Type: "direct", MatchPrefixes: []string{"same/"}, Target: "b"},
			"xrouter/a/*": {Type: "direct", MatchPrefixes: []string{"same/"}, Target: "a"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	_, name, ok := s.resolveRouteByModelID("same/model")
	if !ok || name != "xrouter/a/*" {
		t.Fatalf("expected lexicographically first equal-prefix route, got name=%q ok=%v", name, ok)
	}
}

func TestHandleModelsDeduplicatesRouteAndTargetIDs(t *testing.T) {
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"upstream": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"same-id": {Model: "upstream", Account: "p-main", UpstreamModel: "upstream", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"same-id": {Type: "direct", Target: "same-id"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	rec := httptest.NewRecorder()
	s.handleModels(rec, httptest.NewRequest("GET", "/v1/models", nil))
	var obj struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
		t.Fatal(err)
	}
	if len(obj.Data) != 1 || obj.Data[0].ID != "same-id" {
		t.Fatalf("expected one same-id model, got %+v", obj.Data)
	}
}

func TestReadJSONBodyRejectsTrailingGarbage(t *testing.T) {
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"m": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"t": {Model: "m", Account: "p-main", UpstreamModel: "m", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/t": {Type: "direct", Target: "t"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"xrouter/t","messages":[]} trailing`))
	rec := httptest.NewRecorder()
	s.handleChat(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected trailing garbage to be rejected, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestExplainAttachesDecisionMetadata(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}}})
	}))
	defer upstream.Close()
	cfg := Config{
		RequestOverrides: RequestOverrideConfig{Enabled: true},
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: upstream.URL, Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"m": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"t": {Model: "m", Account: "p-main", UpstreamModel: "m", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/t": {Type: "direct", Target: "t"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"xrouter/t","messages":[],"xrouter":{"explain":true}}`))
	rec := httptest.NewRecorder()
	s.handleChat(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var obj map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
		t.Fatal(err)
	}
	xr := obj["xrouter"].(map[string]any)
	if xr["route"] != "xrouter/t" || xr["target"] != "t" || xr["execution_type"] != "direct" {
		t.Fatalf("missing explain metadata: %+v", xr)
	}
}

func TestWriteUpstreamResultFiltersHopByHopHeaders(t *testing.T) {
	s := testServerForRouting()
	rec := httptest.NewRecorder()
	s.writeUpstreamResult(rec, RouteDecision{RouteName: "r", Route: RouteConfig{Type: "direct"}}, UpstreamResult{
		TargetName: "t",
		Target:     ResolvedTarget{Model: "m"},
		Status:     http.StatusOK,
		Headers:    map[string]string{"Keep-Alive": "timeout=5", "Upgrade": "websocket", "X-Test": "ok"},
		Body:       []byte(`{"ok":true}`),
	})
	if rec.Header().Get("Keep-Alive") != "" || rec.Header().Get("Upgrade") != "" {
		t.Fatalf("hop-by-hop headers leaked: %+v", rec.Header())
	}
	if rec.Header().Get("X-Test") != "ok" {
		t.Fatalf("expected end-to-end header to remain, got %+v", rec.Header())
	}
}

func TestStreamingNonRetryableUpstreamErrorIsNotAppended(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad key"}`))
	}))
	defer upstream.Close()

	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: upstream.URL, Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"bad-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true, Tools: true, JSON: true}},
		},
		Targets: map[string]TargetSpec{
			"bad": {Model: "bad-model", Account: "p-main", UpstreamModel: "bad-model", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/bad": {Type: "direct", Target: "bad"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	body := map[string]any{"model": "xrouter/bad", "stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/bad", body, APIChat, req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.handleStreamWithFallback(rec, req, body, decision, APIChat, "")

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected upstream status 401, got %d with body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != `{"error":"bad key"}` {
		t.Fatalf("expected only upstream body, got %q", got)
	}
	if strings.Contains(rec.Body.String(), "upstream_error") {
		t.Fatalf("xrouter error was appended to stream response: %s", rec.Body.String())
	}
}

func TestStreamingNetworkErrorFallsBackToNextTarget(t *testing.T) {
	badUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	badURL := badUpstream.URL
	badUpstream.Close()

	goodCalls := 0
	goodUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodCalls++
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: ok\n\n"))
	}))
	defer goodUpstream.Close()

	cfg := Config{
		Providers: map[string]ProviderSpec{
			"bad":  {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
			"good": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"bad-main":  {Provider: "bad", BaseURL: badURL, Credential: CredentialRef{Value: "test-key"}, Priority: 100},
			"good-main": {Provider: "good", BaseURL: goodUpstream.URL, Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"bad-model":  {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
			"good-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"bad-target":  {Model: "bad-model", Account: "bad-main", UpstreamModel: "bad-model", Protocol: "chat"},
			"good-target": {Model: "good-model", Account: "good-main", UpstreamModel: "good-model", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/fallback-stream": {Type: "direct", Target: "bad-target", Fallbacks: []string{"good-target"}},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	body := map[string]any{"model": "xrouter/fallback-stream", "stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/fallback-stream", body, APIChat, req)
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.handleStreamWithFallback(rec, req, body, decision, APIChat, "")

	if rec.Code != http.StatusOK {
		t.Fatalf("expected fallback stream to succeed, got %d with body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("x-xrouter-target"); got != "good-target" {
		t.Fatalf("expected fallback target good-target, got %q", got)
	}
	if got := rec.Body.String(); got != "data: ok\n\n" {
		t.Fatalf("expected successful stream body, got %q", got)
	}
	if goodCalls != 1 {
		t.Fatalf("expected one fallback upstream call, got %d", goodCalls)
	}
}

func TestStreamingClientDoesNotTimeoutAfterHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(75 * time.Millisecond)
		_, _ = w.Write([]byte("data: slow\n\n"))
	}))
	defer upstream.Close()

	cfg := Config{
		Server: ServerConfig{RequestTimeoutMS: 25},
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: upstream.URL, Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"slow-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"slow": {Model: "slow-model", Account: "p-main", UpstreamModel: "slow-model", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/slow-stream": {Type: "direct", Target: "slow"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	body := map[string]any{"model": "xrouter/slow-stream", "stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/slow-stream", body, APIChat, req)
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.handleStreamWithFallback(rec, req, body, decision, APIChat, "")

	if rec.Code != http.StatusOK {
		t.Fatalf("expected slow stream to keep running after headers, got %d with body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "data: slow\n\n" {
		t.Fatalf("expected delayed stream body, got %q", got)
	}
}

func TestRequestBodyLimitRejectsOversizedJSON(t *testing.T) {
	cfg := Config{
		Server: ServerConfig{MaxRequestBodyBytes: 16},
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Value: "test-key"}, Priority: 100},
		},
		Models: map[string]ModelSpec{
			"m": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"t": {Model: "m", Account: "p-main", UpstreamModel: "m", Protocol: "chat"},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/t": {Type: "direct", Target: "t"},
		},
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"xrouter/t","messages":[{"role":"user","content":"this is too large"}]}`))
	rec := httptest.NewRecorder()
	s.handleChat(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected oversized body to be rejected as bad request, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "request body too large") {
		t.Fatalf("expected body size error, got %s", rec.Body.String())
	}
}

func TestMetricsUsesConfiguredAPIKeys(t *testing.T) {
	cfg := Config{Auth: AuthConfig{APIKeys: []string{"secret"}}}
	cfg.applyDefaults()
	s := NewServer(cfg)
	handler := s.routes()

	unauthorizedReq := httptest.NewRequest("GET", "/metrics", nil)
	unauthorizedRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedRec, unauthorizedReq)
	if unauthorizedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected unauthenticated metrics to return 401, got %d", unauthorizedRec.Code)
	}

	authorizedReq := httptest.NewRequest("GET", "/metrics", nil)
	authorizedReq.Header.Set("Authorization", "Bearer secret")
	authorizedRec := httptest.NewRecorder()
	handler.ServeHTTP(authorizedRec, authorizedReq)
	if authorizedRec.Code != http.StatusOK {
		t.Fatalf("expected authenticated metrics to return 200, got %d: %s", authorizedRec.Code, authorizedRec.Body.String())
	}
}

func TestDebugPrefixCacheDisabledUnlessConfigured(t *testing.T) {
	cfg := Config{}
	cfg.applyDefaults()
	s := NewServer(cfg)
	handler := s.routes()

	disabledReq := httptest.NewRequest("GET", "/debug/prefix-cache", nil)
	disabledRec := httptest.NewRecorder()
	handler.ServeHTTP(disabledRec, disabledReq)
	if disabledRec.Code != http.StatusNotFound {
		t.Fatalf("expected debug prefix-cache endpoint to be hidden by default, got %d", disabledRec.Code)
	}

	cfg.Server.Debug = true
	s = NewServer(cfg)
	handler = s.routes()

	enabledReq := httptest.NewRequest("GET", "/debug/prefix-cache", nil)
	enabledRec := httptest.NewRecorder()
	handler.ServeHTTP(enabledRec, enabledReq)
	if enabledRec.Code != http.StatusOK {
		t.Fatalf("expected debug prefix-cache endpoint when server.debug=true, got %d: %s", enabledRec.Code, enabledRec.Body.String())
	}
}

func TestDebugPrefixCacheUsesConfiguredAPIKeys(t *testing.T) {
	cfg := Config{Server: ServerConfig{Debug: true}, Auth: AuthConfig{APIKeys: []string{"secret"}}}
	cfg.applyDefaults()
	s := NewServer(cfg)
	handler := s.routes()

	unauthorizedReq := httptest.NewRequest("GET", "/debug/prefix-cache", nil)
	unauthorizedRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthorizedRec, unauthorizedReq)
	if unauthorizedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected unauthenticated debug prefix-cache to return 401, got %d", unauthorizedRec.Code)
	}

	authorizedReq := httptest.NewRequest("GET", "/debug/prefix-cache", nil)
	authorizedReq.Header.Set("Authorization", "Bearer secret")
	authorizedRec := httptest.NewRecorder()
	handler.ServeHTTP(authorizedRec, authorizedReq)
	if authorizedRec.Code != http.StatusOK {
		t.Fatalf("expected authenticated debug prefix-cache to return 200, got %d: %s", authorizedRec.Code, authorizedRec.Body.String())
	}
}

// ========== TASK-005 Regression Tests (FIND-009, VAL-008) ==========

// VAL-008: Overlapping prefix routes always select the longest match.
func TestOverlappingPrefixLongestMatch(t *testing.T) {
	routes := map[string]RouteConfig{
		"demo": {
			Type:          "direct",
			Kind:          "direct",
			MatchPrefixes: []string{"demo/"},
			Target:        "short",
		},
		"demo-long": {
			Type:          "direct",
			Kind:          "direct",
			MatchPrefixes: []string{"demo/long/"},
			Target:        "long",
		},
	}

	// Run 100 iterations to check determinism across map ordering.
	for i := 0; i < 100; i++ {
		route, name, ok := ResolveRouteFromConfig(routes, "demo/long/test")
		if !ok {
			t.Fatalf("iteration %d: route not found", i)
		}
		if name != "demo-long" {
			t.Fatalf("iteration %d: expected demo-long (longest prefix), got %s", i, name)
		}
		if route.Target != "long" {
			t.Fatalf("iteration %d: expected target 'long', got %s", i, route.Target)
		}
	}
}

// VAL-008: Exact match takes precedence over prefix.
func TestExactMatchOverPrefix(t *testing.T) {
	routes := map[string]RouteConfig{
		"exact-model": {
			Type:   "direct",
			Kind:   "direct",
			Target: "exact-target",
		},
		"prefix-route": {
			Type:          "direct",
			Kind:          "direct",
			MatchPrefixes: []string{"exact"},
			Target:        "prefix-target",
		},
	}

	route, name, ok := ResolveRouteFromConfig(routes, "exact-model")
	if !ok {
		t.Fatal("route not found")
	}
	if name != "exact-model" {
		t.Fatalf("expected exact-model, got %s", name)
	}
	if route.Target != "exact-target" {
		t.Fatalf("expected exact-target, got %s", route.Target)
	}
}

// VAL-008: Equal-length prefix resolved by stable name tie-break.
func TestEqualPrefixStableTieBreak(t *testing.T) {
	routes := map[string]RouteConfig{
		"beta": {
			Type:          "direct",
			Kind:          "direct",
			MatchPrefixes: []string{"test/"},
			Target:        "beta-target",
		},
		"alpha": {
			Type:          "direct",
			Kind:          "direct",
			MatchPrefixes: []string{"test/"},
			Target:        "alpha-target",
		},
	}

	// Run 100 times: same result every time.
	var firstName string
	for i := 0; i < 100; i++ {
		_, name, ok := ResolveRouteFromConfig(routes, "test/something")
		if !ok {
			t.Fatalf("iteration %d: route not found", i)
		}
		if firstName == "" {
			firstName = name
		}
		if name != firstName {
			t.Fatalf("iteration %d: inconsistent result %s vs %s", i, name, firstName)
		}
	}
	// "alpha" < "beta" alphabetically, so alpha should win.
	if firstName != "alpha" {
		t.Fatalf("expected alpha (alphabetical tie-break), got %s", firstName)
	}
}
