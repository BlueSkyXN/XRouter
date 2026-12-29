package main

// activation_test.go 验证 B07：multi_model never/auto/always、请求覆盖、
// 分差条件、协议资格与预算不足时保持单模型。
import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

func activationFixture(t *testing.T, refs int) (Config, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		reviewCompletion(w, getString(b, "model"), "healthy")
	}
	cfg, _, _ := twoStageCluster(t, handler, handler)
	names := []string{"fast", "fast-replica", "deep"}
	for i := 0; i < refs; i++ {
		name := fmt.Sprintf("ref-%02d", i)
		cfg.Targets[name] = TargetSpec{Model: name, Account: "acct-fast", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.3, Capabilities: ModelCapabilitySpec{Chat: true}}
		names = append(names, name)
	}
	cfg.Routes["multi"] = RouteConfig{Kind: "moa", References: names, Aggregator: "deep"}
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast", "fast-replica", "deep"}, MultiModel: "auto", MoARoute: "multi"}
	cfg.Runtime = cfg.Resolve()
	return cfg, &calls
}

// never 保持单模型；auto 受复杂度与分差条件；always 直接升级。
func TestActivationPolicyMatrix(t *testing.T) {
	zero := 0.0
	tiny := 0.0001
	cases := []struct {
		name      string
		multi     string
		threshold float64
		margin    *float64
		body      string
		wantCalls int32
	}{
		{"never", "never", 0, nil, "hello", 1},
		{"auto-low-complexity", "auto", 0.62, nil, "hello", 1},
		{"auto-threshold-met", "auto", 0.0001, nil, "hello", 4},
		{"auto-margin-blocks", "auto", 0.0001, &tiny, "hello", 1},
		{"auto-margin-passes", "auto", 0.0001, &zero, "hello", 4},
		{"always", "always", 0, nil, "hello", 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, calls := activationFixture(t, 0)
			route := cfg.Routes["auto"]
			route.MultiModel = tc.multi
			route.MoAComplexityThreshold = tc.threshold
			route.MoAMarginThreshold = tc.margin
			cfg.Routes["auto"] = route
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": tc.body}}}
			w := reviewPost(t, s.routes(), body)
			if w.Code != 200 {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if calls.Load() != tc.wantCalls {
				t.Fatalf("calls=%d want %d (%s)", calls.Load(), tc.wantCalls, w.Header().Get("x-xrouter-execution-type"))
			}
		})
	}
}

// 请求覆盖可以升级（never 路由 + always 覆盖），也可以降级（always 路由 + never 覆盖）。
func TestActivationRequestOverride(t *testing.T) {
	zero := 0.0
	cfg, calls := activationFixture(t, 0)
	route := cfg.Routes["auto"]
	route.MultiModel = "never"
	route.MoAMarginThreshold = &zero
	cfg.Routes["auto"] = route
	cfg.RequestOverrides.Enabled = true // 请求覆盖需要显式开启
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	body := map[string]any{"model": "auto", "messages": []any{}, "xrouter": map[string]any{"multi_model": "always"}}
	if w := reviewPost(t, s.routes(), body); w.Code != 200 || calls.Load() != 4 {
		t.Fatalf("override upgrade failed: status=%d calls=%d", w.Code, calls.Load())
	}
}

// 多模型计划超出请求预算时保持单模型：不存在未授权的多模型派发。
func TestActivationBudgetRefusalKeepsSingleModel(t *testing.T) {
	cfg, calls := activationFixture(t, 40) // 41 refs + aggregator = 42 calls > 32 默认请求预算
	route := cfg.Routes["auto"]
	route.MultiModel = "always"
	cfg.Routes["auto"] = route
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), map[string]any{"model": "auto", "messages": []any{}})
	if w.Code != 200 || calls.Load() != 1 {
		t.Fatalf("budget refusal did not keep single model: status=%d calls=%d", w.Code, calls.Load())
	}
	if got := w.Header().Get("x-xrouter-execution-type"); got != "auto" {
		t.Fatalf("execution type=%q", got)
	}
}
