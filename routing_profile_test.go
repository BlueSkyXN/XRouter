package main

// routing_profile_test.go 验证 two_stage_v1 Profile 的数值边界、冲突规则、
// round-trip 一致性以及 UnknownHistory 的显式语义。
import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func profileTestConfig(t *testing.T) Config {
	t.Helper()
	cfg, _, _ := twoStageCluster(t, nil, nil)
	return cfg
}

func TestRoutingProfileBoundaries(t *testing.T) {
	base := func() RoutingProfile {
		return RoutingProfile{Version: twoStageVersion, CostScale: 0.02, LatencyScaleMS: 2000}
	}
	cases := []struct {
		name    string
		mutate  func(p *RoutingProfile)
		wantErr bool
	}{
		{"valid-default", func(p *RoutingProfile) {}, false},
		{"negative-cost-scale", func(p *RoutingProfile) { p.CostScale = -1 }, true},
		{"nan-weight", func(p *RoutingProfile) { p.Weights.Quality = math.NaN() }, true},
		{"inf-prior", func(p *RoutingProfile) { p.PriorStrength = math.Inf(1) }, true},
		{"negative-prior", func(p *RoutingProfile) { p.PriorStrength = -1 }, true},
		{"negative-output-tokens", func(p *RoutingProfile) { p.Features.OutputTokens = -1 }, true},
		{"negative-image-tokens", func(p *RoutingProfile) { p.Features.ImageTokens = -2000 }, true},
		{"negative-capacity", func(p *RoutingProfile) { p.UnboundedLoadCapacity = -1 }, true},
		{"negative-affinity-limit", func(p *RoutingProfile) { p.SoftAffinityLoadLimit = -0.1 }, true},
		{"negative-rule-adjustment", func(p *RoutingProfile) { p.RuleMaxAdjustment = -0.25 }, true},
		{"valid-upper-bounds", func(p *RoutingProfile) {
			p.Features.OutputTokens, p.Features.ImageTokens = 1000000, 100000000
			p.UnboundedLoadCapacity, p.SoftAffinityLoadLimit, p.RuleMaxAdjustment = 1000000, 1, 1
		}, false},
		{"weight-over-bound", func(p *RoutingProfile) { p.Weights.Quality = 1001 }, true},
		{"cost-scale-over-bound", func(p *RoutingProfile) { p.CostScale = 1000001 }, true},
		{"latency-scale-over-bound", func(p *RoutingProfile) { p.LatencyScaleMS = 86400001 }, true},
		{"prior-over-bound", func(p *RoutingProfile) { p.PriorStrength = 1000001 }, true},
		{"output-tokens-over-bound", func(p *RoutingProfile) { p.Features.OutputTokens = 1000001 }, true},
		{"image-tokens-over-bound", func(p *RoutingProfile) { p.Features.ImageTokens = 100000001 }, true},
		{"capacity-over-bound", func(p *RoutingProfile) { p.UnboundedLoadCapacity = 1000001 }, true},
		{"affinity-over-one", func(p *RoutingProfile) { p.SoftAffinityLoadLimit = 1.5 }, true},
		{"rule-over-one", func(p *RoutingProfile) { p.RuleMaxAdjustment = 2 }, true},
		{"feature-over-one", func(p *RoutingProfile) { p.Features.Length = 1.5 }, true},
		{"weights-sum-stays-finite", func(p *RoutingProfile) { p.Weights.Quality, p.Weights.Cost = 1e308, 1e308 }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := profileTestConfig(t)
			p := base()
			tc.mutate(&p)
			cfg.RoutingProfiles = map[string]RoutingProfile{"p1": p}
			route := cfg.Routes["auto"]
			route.Profile = "p1"
			route.Weights = SmartWeights{} // Profile 提供权重；清掉首次 applyDefaults 物化的预设
			cfg.Routes["auto"] = route
			raw, _ := json.Marshal(cfg)
			result := NewManifestCompiler().Compile(raw, "test")
			if (result.Err != nil) != tc.wantErr {
				t.Fatalf("error=%v wantErr=%v", result.Err, tc.wantErr)
			}
		})
	}
}

func TestRoutingProfileWeightsConflict(t *testing.T) {
	cfg := profileTestConfig(t)
	cfg.RoutingProfiles = map[string]RoutingProfile{"p1": {Version: twoStageVersion, CostScale: 0.02, LatencyScaleMS: 2000}}
	route := cfg.Routes["auto"]
	route.Profile = "p1"
	route.Weights = SmartWeights{Quality: 1} // 与 Profile 并存必须被拒绝
	cfg.Routes["auto"] = route
	raw, _ := json.Marshal(cfg)
	if result := NewManifestCompiler().Compile(raw, "test"); result.Err == nil || !strings.Contains(result.Err.Error(), "cannot combine routing profile with explicit weights") {
		t.Fatalf("profile+weights conflict not rejected: %v", result.Err)
	}
	// 只用 profile、只用 weights 都合法（profile-only 需清掉物化权重）。
	route.Weights = SmartWeights{}
	cfg.Routes["auto"] = route
	raw, _ = json.Marshal(cfg)
	if result := NewManifestCompiler().Compile(raw, "test"); result.Err != nil {
		t.Fatalf("profile-only rejected: %v", result.Err)
	}
	route.Profile = ""
	route.Weights = SmartWeights{Quality: 1}
	cfg.Routes["auto"] = route
	raw, _ = json.Marshal(cfg)
	if result := NewManifestCompiler().Compile(raw, "test"); result.Err != nil {
		t.Fatalf("weights-only rejected: %v", result.Err)
	}
}

func TestRoutingProfilePricingFiniteness(t *testing.T) {
	for _, tc := range []struct {
		name            string
		costIn, costOut float64
		wantErr         bool
	}{
		{"finite", 0.1, 0.3, false},
		{"nan", math.NaN(), 0.3, true},
		{"inf", 0.1, math.Inf(1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := profileTestConfig(t)
			target := cfg.Targets["fast"]
			target.Pricing = PricingSpec{CostIn: tc.costIn, CostOut: tc.costOut, Currency: "USD"}
			cfg.Targets["fast"] = target
			raw, _ := json.Marshal(cfg)
			result := NewManifestCompiler().Compile(raw, "test")
			if (result.Err != nil) != tc.wantErr {
				t.Fatalf("error=%v wantErr=%v", result.Err, tc.wantErr)
			}
		})
	}
}

// 配置 → JSON → 编译 → 归一化 Profile，与直接 Resolve 的视图一致；重复 Resolve 不漂移。
func TestRoutingProfileRoundTrip(t *testing.T) {
	cfg := profileTestConfig(t)
	cfg.RoutingProfiles = map[string]RoutingProfile{"balanced-v1": {Version: twoStageVersion, CostScale: 0.02, LatencyScaleMS: 2000, TaskMatchWeight: 0.1}}
	route := cfg.Routes["auto"]
	route.Profile = "balanced-v1"
	route.Weights = SmartWeights{} // Profile 提供权重；清掉首次 applyDefaults 物化的预设
	cfg.Routes["auto"] = route
	raw, _ := json.Marshal(cfg)
	result := NewManifestCompiler().Compile(raw, "test")
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	compiled := result.Snapshot.Config.Resolve().Routing
	want := normalizeRoutingProfile(cfg.RoutingProfiles["balanced-v1"], "balanced")
	got := compiled.profile(route)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compiled profile diverged from normalization: %+v vs %+v", got, want)
	}
	again := result.Snapshot.Config.Resolve().Routing
	if !reflect.DeepEqual(again.profile(route), got) {
		t.Fatal("second resolve drifted")
	}
}

// native 状态请求无法证明完整 context 可行性：显式标记 unknown_history，
// 不把未知历史当作 0，也不声称严格可行。
func TestTwoStageUnknownHistorySurfaced(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast"}, MultiModel: "never"}
	for id, target := range cfg.Targets {
		target.Protocol = "responses"
		cfg.Targets[id] = target
	}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	body := map[string]any{"model": "auto", "input": "hello", "previous_response_id": "resp_old"}
	d, err := s.resolve("auto", body, APIResponses, httptest.NewRequest("POST", "/v1/responses", nil))
	if err != nil {
		t.Fatal(err)
	}
	if d.Smart == nil || !d.Smart.Features.UnknownHistory {
		t.Fatalf("unknown_history not surfaced: %+v", d.Smart)
	}
	if !d.Smart.Features.NativeRequired {
		t.Fatal("native state request must require native responses targets")
	}
	if !strings.Contains(d.Smart.Features.InputBasis, "not exact tokenization") {
		t.Fatalf("input basis overstates feasibility: %s", d.Smart.Features.InputBasis)
	}
}
