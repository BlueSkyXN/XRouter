package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testStrategyServer() *Server {
	cfg := Config{
		RequestOverrides: RequestOverrideConfig{Enabled: true},
		PrefixCache:      PrefixCacheConfig{Enabled: true, MaxEntries: 64, TTLSeconds: 3600, PrefixChars: 512, MinPrefixChars: 1, RecencyHalfLifeSec: 600},
		Providers:        map[string]ProviderSpec{"openai": {Kind: "openai", Adapter: "openai_http_v1", Protocols: []string{"chat", "responses"}}},
		Accounts:         map[string]UpstreamAccountSpec{"openai-main": {Provider: "openai", BaseURL: "http://127.0.0.1", Credential: CredentialRef{Value: "test-key"}, Priority: 100}},
		Models: map[string]ModelSpec{
			"cheap-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, JSON: true}, Quality: 0.35, Reliability: 0.98, LatencyMS: 200, CacheSupportScore: 1},
			"smart-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, JSON: true}, Quality: 0.95, Reliability: 0.96, LatencyMS: 1500, CacheSupportScore: 0.6},
		},
		Targets: map[string]TargetSpec{
			"cheap": {Model: "cheap-model", Account: "openai-main", UpstreamModel: "cheap-model", Protocol: "chat", Pricing: PricingSpec{CostIn: 0.1, CostOut: 0.1}, Tags: []string{"cheap"}},
			"smart": {Model: "smart-model", Account: "openai-main", UpstreamModel: "smart-model", Protocol: "chat", Pricing: PricingSpec{CostIn: 2, CostOut: 4}, Tags: []string{"code", "reasoning"}},
		},
		Pools: make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/auto":       {Kind: "smart_router", Candidates: []string{"cheap", "smart"}, Objective: "quality", PrefixCache: PrefixCacheRouteConfig{Weight: 1.5}, Weights: SmartWeights{Quality: 0.25, Cost: 0.05, Latency: 0.05, Reliability: 0.05, Capability: 0.05, Cache: 1.5}},
			"xrouter/code/*":     {Kind: "smart_router", MatchPrefixes: []string{"xrouter/code/"}, Candidates: []string{"smart", "cheap"}, KeywordRules: []KeywordRule{{Any: []string{"rust", "debug"}, Tags: []string{"code"}, Boost: 0.5}}},
			"xrouter/code/exact": {Kind: "direct_alias", Target: "cheap"},
			"xrouter/mov/synth":  {Kind: "mov", Flow: "parallel_synthesize_v1", References: []string{"cheap"}, Aggregator: "smart"},
		},
	}
	cfg.applyDefaults()
	return NewServer(cfg)
}

func TestModelIDDispatchExactBeatsPrefix(t *testing.T) {
	s := testStrategyServer()
	body := map[string]any{"model": "xrouter/code/exact", "messages": []any{map[string]any{"role": "user", "content": "debug rust"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/code/exact", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Route.Type != "direct" || len(decision.TargetNames) == 0 || decision.TargetNames[0] != "cheap" {
		t.Fatalf("expected exact direct target cheap, got type=%s targets=%v", decision.Route.Type, decision.TargetNames)
	}
}

func TestPrefixRouteDispatch(t *testing.T) {
	s := testStrategyServer()
	body := map[string]any{"model": "xrouter/code/rust", "messages": []any{map[string]any{"role": "user", "content": "debug rust lifetime"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/code/rust", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	if decision.RouteName != "xrouter/code/*" || decision.Route.Type != "auto" {
		t.Fatalf("expected prefix smart route, got route=%s type=%s", decision.RouteName, decision.Route.Type)
	}
}

func TestPrefixCacheBookkeepingCanChangeSmartOrder(t *testing.T) {
	s := testStrategyServer()
	body := map[string]any{"model": "xrouter/auto", "messages": []any{map[string]any{"role": "user", "content": "same long prefix for cache affinity"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	route := s.cfg.Routes["xrouter/auto"]
	controls, err := s.controlsFromRequest(r, body)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := s.prefixBK.PrefixKey(body, APIChat, route, controls)
	if !ok {
		t.Fatal("expected prefix key")
	}
	s.prefixBK.Touch(key, "cheap", s.cfg.Runtime.Targets["cheap"], 4096)
	ordered := s.routeCandidates(route, body, APIChat, "", r, controls)
	if len(ordered) == 0 || ordered[0] != "cheap" {
		t.Fatalf("expected cache-affine cheap first, got %v", ordered)
	}
}

func TestRuntimeFailuresDemoteCircuitOpenTarget(t *testing.T) {
	s := testStrategyServer()
	body := map[string]any{"model": "xrouter/auto", "messages": []any{map[string]any{"role": "user", "content": "solve a hard architecture problem"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	route := s.cfg.Routes["xrouter/auto"]
	controls, err := s.controlsFromRequest(r, body)
	if err != nil {
		t.Fatal(err)
	}
	before := s.routeCandidates(route, body, APIChat, "", r, controls)
	if len(before) == 0 || before[0] != "smart" {
		t.Fatalf("test setup expected smart first before failures, got %v", before)
	}
	for i := 0; i < circuitFailureThreshold; i++ {
		s.metrics.Record("xrouter/auto", "smart", http.StatusBadGateway, 100*time.Millisecond)
	}
	after := s.routeCandidates(route, body, APIChat, "", r, controls)
	if len(after) == 0 || after[0] != "cheap" {
		t.Fatalf("expected circuit-open smart target to be demoted behind cheap, got %v", after)
	}
}

func TestVisionDetectionUsesStructuredContentOnly(t *testing.T) {
	textOnly := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "please explain the image_url field"}}}
	if requestNeedsVision(textOnly) {
		t.Fatal("plain text mentioning image_url should not require vision")
	}
	vision := map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.invalid/a.png"}}}}}}
	if !requestNeedsVision(vision) {
		t.Fatal("structured image_url content part should require vision")
	}
}

func TestToolChoiceNoneDoesNotRequireToolCapability(t *testing.T) {
	if requestNeedsTools(map[string]any{"tool_choice": "none"}) {
		t.Fatal("tool_choice none should not require tool-capable targets")
	}
	if !requestNeedsTools(map[string]any{"tool_choice": "required"}) {
		t.Fatal("tool_choice required should require tool-capable targets")
	}
	if !requestNeedsTools(map[string]any{"tools": []any{map[string]any{"type": "function"}}}) {
		t.Fatal("tools list should require tool-capable targets")
	}
}

func TestSmartRouterRejectsWhenHardFiltersRemoveAllCandidates(t *testing.T) {
	s := testStrategyServer()
	// Phase 0: 修改 Runtime.Targets 中的 Capabilities（而不是 spec 类型）
	cheap := s.cfg.Runtime.Targets["cheap"]
	cheap.Capabilities.Tools = false
	s.cfg.Runtime.Targets["cheap"] = cheap
	s.cfg.Routes["xrouter/tools"] = RouteConfig{Type: "auto", Kind: "auto", Candidates: []string{"cheap"}}
	body := map[string]any{
		"model":    "xrouter/tools",
		"messages": []any{map[string]any{"role": "user", "content": "call a tool"}},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}},
		},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if _, err := s.resolve("xrouter/tools", body, APIChat, r); err == nil {
		t.Fatal("expected smart router to fail when no candidate satisfies hard filters")
	}
}

func TestRequiredKeywordRulesHardFilterCandidates(t *testing.T) {
	s := testStrategyServer()
	route := RouteConfig{
		Type:       "auto",
		Kind:       "auto",
		Candidates: []string{"cheap", "smart"},
		KeywordRules: []KeywordRule{
			{Any: []string{"debug"}, Tags: []string{"code"}, Require: true},
		},
	}
	body := map[string]any{"model": "xrouter/code-required", "messages": []any{map[string]any{"role": "user", "content": "debug this golang panic"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	controls, err := s.controlsFromRequest(r, body)
	if err != nil {
		t.Fatal(err)
	}
	got := s.routeCandidates(route, body, APIChat, "", r, controls)
	if len(got) != 1 || got[0] != "smart" {
		t.Fatalf("expected required code keyword rule to leave only smart target, got %v", got)
	}
}

func TestJudgeCandidatesLimitJudgeScoringScope(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": `{"target":"cheap","scores":{"cheap":1,"smart":0.25}}`}}},
		})
	}))
	defer upstream.Close()
	cfg := Config{
		Providers: map[string]ProviderSpec{"openai": {Kind: "openai", Adapter: "openai_http_v1", Protocols: []string{"chat"}}},
		Accounts:  map[string]UpstreamAccountSpec{"openai-main": {Provider: "openai", BaseURL: upstream.URL, Credential: CredentialRef{Value: "test-key"}, Priority: 100}},
		Models: map[string]ModelSpec{
			"cheap-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
			"smart-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
			"judge-model": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}},
		},
		Targets: map[string]TargetSpec{
			"cheap": {Model: "cheap-model", Account: "openai-main", UpstreamModel: "cheap-model", Protocol: "chat"},
			"smart": {Model: "smart-model", Account: "openai-main", UpstreamModel: "smart-model", Protocol: "chat"},
			"judge": {Model: "judge-model", Account: "openai-main", UpstreamModel: "judge-model", Protocol: "chat"},
		},
		Pools:  make(map[string]PoolSpec),
		Routes: make(map[string]RouteConfig),
	}
	cfg.applyDefaults()
	s := NewServer(cfg)
	route := RouteConfig{Judge: JudgeConfig{Enabled: true, Target: "judge", Candidates: []string{"smart"}, TimeoutMS: 1000}}
	scores := s.judgeRouterScores(httptest.NewRequest("POST", "/", nil), map[string]any{"messages": []any{map[string]any{"role": "user", "content": "debug"}}}, route, []string{"cheap", "smart"})
	if _, ok := scores["cheap"]; ok {
		t.Fatalf("judge.candidates should keep cheap out of judge scores, got %v", scores)
	}
	if scores["smart"] != 0.25 {
		t.Fatalf("expected smart score from scoped judge result, got %v", scores)
	}
}

func TestDirectAliasDoesNotRewritePrompt(t *testing.T) {
	endpoint := ResolvedEndpoint{Supports: []string{"chat"}}
	target := ResolvedTarget{Provider: "openai", Model: "upstream-model"}
	body := map[string]any{"model": "public-model", "messages": []any{map[string]any{"role": "user", "content": "hello"}}, "xrouter": map[string]any{"dry_run": true}}
	up := prepareBodyForTarget(body, target, endpoint, APIChat)
	if up["model"] != "upstream-model" {
		t.Fatalf("model not mapped: %v", up["model"])
	}
	if _, ok := up["xrouter"]; ok {
		t.Fatalf("xrouter extension leaked upstream")
	}
	msgs := up["messages"].([]any)
	if msgs[0].(map[string]any)["content"] != "hello" {
		t.Fatalf("messages were rewritten: %#v", msgs)
	}
}

func TestMoVRouteMaterializes(t *testing.T) {
	s := testStrategyServer()
	body := map[string]any{"model": "xrouter/mov/synth", "messages": []any{map[string]any{"role": "user", "content": "explain"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("xrouter/mov/synth", body, APIChat, r)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Route.Type != "mov" || decision.Route.Flow != "parallel_synthesize_v1" {
		t.Fatalf("expected mov synth, got type=%s flow=%s", decision.Route.Type, decision.Route.Flow)
	}
}
