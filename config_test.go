package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestLoadConfigAcceptsExample(t *testing.T) {
	if _, err := LoadConfig("config.example.json"); err != nil {
		t.Fatal(err)
	}
}

func TestExampleConfigKeepsSensitiveSurfacesClosed(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Debug {
		t.Fatal("expected config.example.json to keep server.debug=false")
	}
	if cfg.RequestOverrides.AllowProviderKeyOverride {
		t.Fatal("expected config.example.json to keep allow_provider_key_override=false")
	}
}

func TestExamplesResolveAgainstExampleConfig(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)
	files, err := filepath.Glob("examples/*.json")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	for _, path := range files {
		path := path
		base := filepath.Base(path)
		t.Run(base, func(t *testing.T) {
			if base == "opencode.xrouter.json" {
				assertOpenCodeModelsResolve(t, s, path)
				return
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			var body map[string]any
			if err := json.Unmarshal(data, &body); err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			model := stringFromAny(body["model"])
			if model == "" {
				return
			}
			kind := APIChat
			if strings.HasPrefix(base, "responses.") {
				kind = APIResponses
			}
			req := httptest.NewRequest("POST", "/", nil)
			if _, err := s.resolve(model, body, kind, req); err != nil {
				t.Fatalf("%s model %q does not resolve against config.example.json: %v", path, model, err)
			}
		})
	}
}

func assertOpenCodeModelsResolve(t *testing.T, s *Server, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	provider, _ := cfg["provider"].(map[string]any)
	xrouter, _ := provider["xrouter"].(map[string]any)
	models, _ := xrouter["models"].(map[string]any)
	if len(models) == 0 {
		t.Fatalf("%s has no provider.xrouter.models entries", path)
	}
	for model := range models {
		body := map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
		req := httptest.NewRequest("POST", "/", nil)
		if _, err := s.resolve(model, body, APIChat, req); err != nil {
			t.Fatalf("%s OpenCode model %q does not resolve against config.example.json: %v", path, model, err)
		}
	}
}

// testConfigBuilder 构建六层模型测试配置的辅助函数
func testConfigBuilder() Config {
	return Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Env: "TEST_KEY"}, Priority: 100, Weight: 100},
		},
		Models: map[string]ModelSpec{
			"m": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}, Quality: 0.5, Reliability: 0.95, LatencyMS: 1000},
		},
		Targets: make(map[string]TargetSpec),
		Pools:   make(map[string]PoolSpec),
		Routes:  make(map[string]RouteConfig),
	}
}

func testConfigWithTarget(targetName string) Config {
	cfg := testConfigBuilder()
	cfg.Targets[targetName] = TargetSpec{Model: "m", Account: "p-main", UpstreamModel: "m", Protocol: "chat"}
	return cfg
}

func TestConfigValidationRejectsMissingRouteTarget(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Routes = map[string]RouteConfig{
		"xrouter/missing": {Type: "direct", Target: "does-not-exist"},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected missing route target to fail validation")
	}
}

func TestConfigValidationAllowsExplicitPassthroughTargetRefs(t *testing.T) {
	cfg := Config{
		Routing: RoutingConfig{UnknownModelPolicy: "passthrough_openrouter"},
		Providers: map[string]ProviderSpec{
			"openrouter": {Kind: "openrouter", Adapter: "openai_compatible_http_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"openrouter-main": {Provider: "openrouter", BaseURL: "http://example.invalid/api/v1", Credential: CredentialRef{Env: "OPENROUTER_API_KEY"}, Priority: 100},
		},
		Models:  make(map[string]ModelSpec),
		Targets: make(map[string]TargetSpec),
		Pools:   make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"anthropic/claude": {Type: "direct", Target: "anthropic/claude"},
		},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConfigValidationRejectsImplicitPassthroughTypos(t *testing.T) {
	cfg := Config{
		Routing: RoutingConfig{UnknownModelPolicy: "passthrough_openrouter"},
		Providers: map[string]ProviderSpec{
			"openrouter": {Kind: "openrouter", Adapter: "openai_compatible_http_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"openrouter-main": {Provider: "openrouter", BaseURL: "http://example.invalid/api/v1", Credential: CredentialRef{Env: "OPENROUTER_API_KEY"}, Priority: 100},
		},
		Models:  make(map[string]ModelSpec),
		Targets: make(map[string]TargetSpec),
		Pools:   make(map[string]PoolSpec),
		Routes: map[string]RouteConfig{
			"xrouter/typo": {Type: "direct", Target: "opnai-smart"},
		},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected non provider/model missing target to fail even with passthrough policy")
	}
}

func TestConfigValidationRejectsUnknownListenerMode(t *testing.T) {
	cfg := testConfigWithTarget("t")
	cfg.Routes = map[string]RouteConfig{
		"xrouter/listener": {Type: "direct", Target: "t", SerialListeners: []ListenerConfig{{Target: "t", Mode: "async"}}},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected unsupported listener mode to fail validation")
	}
}

func TestConfigValidationRejectsPassthroughRouteWithoutProviderPolicy(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Routes = map[string]RouteConfig{
		"provider/model": {Type: "passthrough"},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected passthrough route without target or passthrough provider policy to fail validation")
	}
}

func TestConfigValidationRejectsReservedMoVStages(t *testing.T) {
	cfg := testConfigWithTarget("t")
	cfg.Routes = map[string]RouteConfig{
		"xrouter/mov/staged": {
			Type:   "mov",
			Flow:   "parallel_synthesize_v1",
			Stages: []MoVStage{{Name: "draft", Targets: []string{"t"}}},
		},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected reserved mov stages to fail validation")
	}
}

func TestConfigValidationRejectsRequiredKeywordRuleWithoutSelector(t *testing.T) {
	cfg := testConfigWithTarget("t")
	cfg.Routes = map[string]RouteConfig{
		"xrouter/auto": {
			Type:         "auto",
			Candidates:   []string{"t"},
			KeywordRules: []KeywordRule{{Any: []string{"debug"}, Require: true}},
		},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected require=true keyword rule without targets or tags to fail validation")
	}
}

// Phase 0 新增：六层模型校验测试

func TestConfigValidationRejectsAccountMissingProvider(t *testing.T) {
	cfg := Config{
		Providers: make(map[string]ProviderSpec),
		Accounts: map[string]UpstreamAccountSpec{
			"orphan": {Provider: "missing-provider", BaseURL: "http://example.invalid/v1", Credential: CredentialRef{Env: "TEST_KEY"}},
		},
		Models:  make(map[string]ModelSpec),
		Targets: make(map[string]TargetSpec),
		Pools:   make(map[string]PoolSpec),
		Routes:  make(map[string]RouteConfig),
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected account referencing missing provider to fail validation")
	}
}

func TestConfigValidationRejectsTargetMissingModel(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Targets["orphan"] = TargetSpec{Model: "missing-model", Account: "p-main", Protocol: "chat"}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected target referencing missing model to fail validation")
	}
}

func TestConfigValidationRejectsTargetMissingAccount(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Targets["orphan"] = TargetSpec{Model: "m", Account: "missing-account", Protocol: "chat"}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected target referencing missing account to fail validation")
	}
}

func TestConfigValidationRejectsPoolMissingMember(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Pools["bad-pool"] = PoolSpec{Kind: "model_pool", Models: []string{"missing-model"}}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected pool referencing missing model to fail validation")
	}
}

// ========== TASK-002 Regression Tests (FIND-006, FIND-007) ==========

// VAL-006: StrictDecodeConfig rejects unknown fields across all entry points.
func TestStrictDecodeRejectsUnknownField(t *testing.T) {
	data := []byte(`{"server":{"listen":":8080"},"providers":{"p":{"kind":"test","adapter":"a","protocols":["chat"]}},"accounts":{"a":{"provider":"p","base_url":"http://x/v1","credential_ref":{"env":"K"}}},"models":{},"targets":{},"pools":{},"routes":{},"unknown_field":true}`)
	_, err := StrictDecodeConfig(data)
	if err == nil {
		t.Fatal("expected strict decode to reject unknown field")
	}
	if !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("expected unknown field error, got: %v", err)
	}
}

// VAL-007: StrictDecodeConfig rejects multiple JSON documents.
func TestStrictDecodeRejectsMultipleDocuments(t *testing.T) {
	data := []byte(`{"server":{},"providers":{"p":{"kind":"t","adapter":"a","protocols":["chat"]}},"accounts":{"a":{"provider":"p","base_url":"http://x/v1","credential_ref":{"env":"K"}}},"models":{},"targets":{},"pools":{},"routes":{}}` + `{}`)
	_, err := StrictDecodeConfig(data)
	if err == nil {
		t.Fatal("expected strict decode to reject multiple JSON documents")
	}
}

// VAL-007: StrictDecodeConfig rejects trailing non-whitespace.
func TestStrictDecodeRejectsTrailingGarbage(t *testing.T) {
	data := []byte(`{"server":{},"providers":{"p":{"kind":"t","adapter":"a","protocols":["chat"]}},"accounts":{"a":{"provider":"p","base_url":"http://x/v1","credential_ref":{"env":"K"}}},"models":{},"targets":{},"pools":{},"routes":{}}garbage`)
	_, err := StrictDecodeConfig(data)
	if err == nil {
		t.Fatal("expected strict decode to reject trailing garbage")
	}
}

// VAL-006: StrictDecodeConfig rejects empty input.
func TestStrictDecodeRejectsEmpty(t *testing.T) {
	_, err := StrictDecodeConfig([]byte(`   `))
	if err == nil {
		t.Fatal("expected strict decode to reject empty input")
	}
}

// Credential: env+value combo must be rejected.
func TestCredentialRejectsEnvPlusValue(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Accounts["bad-cred"] = UpstreamAccountSpec{
		Provider:   "p",
		BaseURL:    "http://example.invalid/v1",
		Credential: CredentialRef{Env: "SOME_KEY", Value: "inline-secret"},
		Priority:   100,
		Weight:     100,
	}
	cfg.applyDefaults()
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected credential with both env and value to fail validation")
	}
	if !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("expected exactly-one error, got: %v", err)
	}
}

// Credential: file-only must be rejected as unsupported.
func TestCredentialRejectsFileOnly(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Accounts["file-cred"] = UpstreamAccountSpec{
		Provider:   "p",
		BaseURL:    "http://example.invalid/v1",
		Credential: CredentialRef{File: "/tmp/secret"},
		Priority:   100,
		Weight:     100,
	}
	cfg.applyDefaults()
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected file-only credential to fail validation")
	}
	if !strings.Contains(err.Error(), "credential_ref.file is unsupported") || !strings.Contains(err.Error(), "env or secret") {
		t.Fatalf("expected file error with supported references, got: %v", err)
	}
}

func TestMissingCredentialListsSupportedSources(t *testing.T) {
	cfg := testConfigBuilder()
	cfg.Accounts["no-source"] = UpstreamAccountSpec{Provider: "p", BaseURL: "http://example.invalid/v1"}
	cfg.applyDefaults()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "exactly one of env, secret or value") {
		t.Fatalf("expected supported credential sources, got: %v", err)
	}
}

// VAL-009: Disabled account must be excluded from all executable indices.
func TestDisabledAccountExcludedFromResolve(t *testing.T) {
	enabled := true
	disabled := false
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"enabled-acc":  {Provider: "p", BaseURL: "http://enabled/v1", Credential: CredentialRef{Value: "k"}, Priority: 100, Weight: 100, Enabled: &enabled},
			"disabled-acc": {Provider: "p", BaseURL: "http://disabled/v1", Credential: CredentialRef{Value: "k"}, Priority: 200, Weight: 200, Enabled: &disabled},
		},
		Models: map[string]ModelSpec{
			"m": {Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}, Quality: 0.5, Reliability: 0.95, LatencyMS: 1000},
		},
		Targets: map[string]TargetSpec{
			"t-enabled":  {Model: "m", Account: "enabled-acc", UpstreamModel: "m", Protocol: "chat"},
			"t-disabled": {Model: "m", Account: "disabled-acc", UpstreamModel: "m", Protocol: "chat"},
		},
		Pools:  make(map[string]PoolSpec),
		Routes: make(map[string]RouteConfig),
	}
	cfg.applyDefaults()
	catalog := cfg.Resolve()

	if _, ok := catalog.Endpoints["disabled-acc"]; ok {
		t.Fatal("disabled account must not appear in Endpoints")
	}
	if _, ok := catalog.Targets["t-disabled"]; ok {
		t.Fatal("target backed by disabled account must not appear in Targets")
	}
	for _, accs := range catalog.ByProvider {
		for _, acc := range accs {
			if acc == "disabled-acc" {
				t.Fatal("disabled account must not appear in ByProvider")
			}
		}
	}
	if _, ok := catalog.Endpoints["enabled-acc"]; !ok {
		t.Fatal("enabled account must appear in Endpoints")
	}
	if _, ok := catalog.Targets["t-enabled"]; !ok {
		t.Fatal("enabled target must appear in Targets")
	}
}

// VAL-010: Capability partial overlay preserves unspecified fields.
func TestCapabilityOverlayPreservesUnspecified(t *testing.T) {
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat", "responses"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"a": {Provider: "p", BaseURL: "http://example/v1", Credential: CredentialRef{Value: "k"}, Priority: 100, Weight: 100},
		},
		Models: map[string]ModelSpec{
			"m": {
				Family: "test",
				Capabilities: ModelCapabilitySpec{
					Chat: true, Responses: true, Tools: true, Vision: true, JSON: true, Reasoning: true,
				},
				Quality: 0.5, Reliability: 0.95, LatencyMS: 1000,
			},
		},
		Targets: map[string]TargetSpec{
			"t": {
				Model: "m", Account: "a", UpstreamModel: "m", Protocol: "chat",
				// Override only Tools=false; all others should inherit from Model
				CapabilityOverrides: &CapabilityOverrides{
					Tools: boolPtr(false),
				},
			},
		},
		Pools:  make(map[string]PoolSpec),
		Routes: make(map[string]RouteConfig),
	}
	cfg.applyDefaults()
	catalog := cfg.Resolve()

	target, ok := catalog.Targets["t"]
	if !ok {
		t.Fatal("target should exist in catalog")
	}

	// Tools should be overridden to false
	if target.Capabilities.Tools != false {
		t.Error("Tools should be overridden to false")
	}
	// All other capabilities should be inherited from Model (true)
	if target.Capabilities.Chat != true {
		t.Error("Chat should be inherited as true")
	}
	if target.Capabilities.Responses != true {
		t.Error("Responses should be inherited as true")
	}
	if target.Capabilities.Vision != true {
		t.Error("Vision should be inherited as true")
	}
	if target.Capabilities.JSON != true {
		t.Error("JSON should be inherited as true")
	}
	if target.Capabilities.Reasoning != true {
		t.Error("Reasoning should be inherited as true")
	}
}

// VAL-010: Explicit false in capability overlay disables the capability.
func TestCapabilityOverlayExplicitFalse(t *testing.T) {
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"a": {Provider: "p", BaseURL: "http://example/v1", Credential: CredentialRef{Value: "k"}, Priority: 100, Weight: 100},
		},
		Models: map[string]ModelSpec{
			"m": {
				Family:       "test",
				Capabilities: ModelCapabilitySpec{Chat: true, Reasoning: true},
				Quality:      0.5, Reliability: 0.95, LatencyMS: 1000,
			},
		},
		Targets: map[string]TargetSpec{
			"t": {
				Model: "m", Account: "a", UpstreamModel: "m", Protocol: "chat",
				CapabilityOverrides: &CapabilityOverrides{
					Reasoning: boolPtr(false),
				},
			},
		},
		Pools:  make(map[string]PoolSpec),
		Routes: make(map[string]RouteConfig),
	}
	cfg.applyDefaults()
	catalog := cfg.Resolve()

	target := catalog.Targets["t"]
	if target.Capabilities.Reasoning != false {
		t.Error("Reasoning should be explicitly disabled")
	}
	if target.Capabilities.Chat != true {
		t.Error("Chat should be inherited as true")
	}
}

func boolPtr(v bool) *bool { return &v }
