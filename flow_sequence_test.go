package main

// flow_sequence_test.go 验证 F05–F08：PCR 结构化批评、Serial stage 记账、
// Verify 三态裁决、Cascade fresh retry 与失败语义。
import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// seqUpstream 按 model => 回复序列 依次出队；空队列默认 200 "done"。
func seqUpstream(t *testing.T, replies map[string][]string) (*httptest.Server, *sync.Map) {
	t.Helper()
	var calls sync.Map // model -> *atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		n, _ := calls.LoadOrStore(model, &atomic.Int32{})
		idx := int(n.(*atomic.Int32).Add(1)) - 1
		queue := replies[model]
		if idx >= len(queue) {
			reviewCompletion(w, model, "done-by-"+model)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(queue[idx]) + `},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(up.Close)
	return up, &calls
}

func seqCfg(t *testing.T, upURL string, targets []string, route RouteConfig) (*Server, *sync.Map) {
	t.Helper()
	up, calls := seqUpstream(t, map[string][]string{})
	_ = up
	cfg := testConfigWithUpstream(upURL, nil)
	for _, name := range targets {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["seq"] = route
	cfg.Runtime = cfg.Resolve()
	return NewServer(cfg), calls
}

// F05：critic 网络失败必须整体失败；正常路径合并 issues 并保留唯一 reviser。
func TestFlowPCRV2(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		switch model {
		case "critic-a", "critic-b":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"issues\":[\"z-issue\",\"a-issue\",\"a-issue\"]}"},"finish_reason":"stop"}]}`))
		default:
			reviewCompletion(w, model, "done-by-"+model)
		}
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, name := range []string{"draft", "critic-a", "critic-b", "reviser"} {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["pcr"] = RouteConfig{Type: "mov", Flow: "propose_critique_revise_v2", Target: "draft", Candidates: []string{"critic-a", "critic-b"}, Aggregator: "reviser"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := postFlow(t, s, "pcr")
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "reviser" {
		t.Fatalf("status=%d target=%s body=%s", w.Code, w.Header().Get("x-xrouter-target"), w.Body.String())
	}

	// critic 网络失败 → flow 失败，而不是"没有意见"。
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		if getString(b, "model") == "critic-a" {
			http.Error(w, "critic down", 503)
			return
		}
		reviewCompletion(w, getString(b, "model"), "ok")
	}))
	t.Cleanup(up2.Close)
	cfg2 := testConfigWithUpstream(up2.URL, nil)
	for _, name := range []string{"draft", "critic-a", "critic-b", "reviser"} {
		cfg2.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg2.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg2.Routes["pcr"] = cfg.Routes["pcr"]
	cfg2.Runtime = cfg2.Resolve()
	s2 := NewServer(cfg2)
	if w := postFlow(t, s2, "pcr"); w.Code == 200 || !strings.Contains(w.Body.String(), "critic") {
		t.Fatalf("critic failure tolerated: status=%d body=%s", w.Code, w.Body.String())
	}
}

// F06：同 Target 在两个 stage 各自记账（两次调用），中间失败无后续 stage。
func TestFlowSerialV2StageAccounting(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			http.Error(w, "stage-2 down", 503)
			return
		}
		reviewCompletion(w, "same", "stage-output")
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	cfg.Targets["same"] = TargetSpec{Model: "same", Account: "p-main", UpstreamModel: "same", Protocol: "chat"}
	cfg.Models["same"] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	cfg.Routes["serial"] = RouteConfig{Type: "mov", Flow: "serial_chain_relay_v2", Target: "same", Candidates: []string{"same"}, Aggregator: "same"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := postFlow(t, s, "serial")
	if w.Code == 200 {
		t.Fatalf("middle failure tolerated: %s", w.Body.String())
	}
	// 同一 Target 三个 stage：stage1 成功 → stage2 失败 → stage3 不派发。
	if calls.Load() != 2 {
		t.Fatalf("stage calls=%d want 2 (dedup or continued dispatch bug)", calls.Load())
	}
	if st := s.metrics.TargetStats("same"); st.Samples < 2 {
		t.Fatalf("stage accounting missing: samples=%d", st.Samples)
	}
}

// F07：三态验证——pass 保留原答案；fail/abstain/verifier 崩溃默认升级。
func TestFlowVerifyV2ThreeState(t *testing.T) {
	cases := []struct {
		name       string
		verdict    string
		wantTarget string
		wantCode   int
	}{
		{"pass", `{"verdict":"pass"}`, "primary", 200},
		{"fail", `{"verdict":"fail"}`, "escalate", 200},
		{"abstain", `{"verdict":"abstain"}`, "escalate", 200},
		{"garbage", `not json`, "escalate", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				_ = json.NewDecoder(r.Body).Decode(&b)
				model := getString(b, "model")
				if model == "verifier" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(tc.verdict) + `},"finish_reason":"stop"}]}`))
					return
				}
				reviewCompletion(w, model, "from-"+model)
			}))
			t.Cleanup(up.Close)
			cfg := testConfigWithUpstream(up.URL, nil)
			for _, name := range []string{"primary", "verifier", "escalate"} {
				cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
				cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
			}
			cfg.Routes["vf"] = RouteConfig{Type: "mov", Flow: "verify_then_escalate_v2", Target: "primary", Candidates: []string{"verifier", "escalate"}, Aggregator: "escalate"}
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			w := postFlow(t, s, "vf")
			if w.Code != tc.wantCode || w.Header().Get("x-xrouter-target") != tc.wantTarget {
				t.Fatalf("verdict=%s status=%d target=%s", tc.verdict, w.Code, w.Header().Get("x-xrouter-target"))
			}
		})
	}
	// verifier 网络失败 = abstain → 升级。
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		if getString(b, "model") == "verifier" {
			http.Error(w, "verifier down", 503)
			return
		}
		reviewCompletion(w, getString(b, "model"), "from-x")
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, name := range []string{"primary", "verifier", "escalate"} {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["vf"] = RouteConfig{Type: "mov", Flow: "verify_then_escalate_v2", Target: "primary", Candidates: []string{"verifier", "escalate"}, Aggregator: "escalate"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	if w := postFlow(t, s, "vf"); w.Code != 200 || w.Header().Get("x-xrouter-target") != "escalate" {
		t.Fatalf("verifier crash not escalated: status=%d target=%s", w.Code, w.Header().Get("x-xrouter-target"))
	}
}

// F08：fresh retry（失败阶段答案不进入下一阶段输入）；全部未接受时失败。
func TestFlowCascadeV2FreshRetry(t *testing.T) {
	var bodies sync.Map
	var seq atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		n, _ := bodies.LoadOrStore(model, &atomic.Int32{})
		n.(*atomic.Int32).Add(1)
		switch model {
		case "stage-1":
			// 不可接受：finish_reason=length。
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"truncated"},"finish_reason":"length"}]}`))
		default:
			seq.Add(1)
			reviewCompletion(w, model, fmt.Sprintf("final-%s", model))
		}
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, name := range []string{"stage-1", "stage-2"} {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["cascade"] = RouteConfig{Type: "mov", Flow: "cascade_budget_v2", Target: "stage-1", Candidates: []string{"stage-2"}}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := postFlow(t, s, "cascade")
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "stage-2" {
		t.Fatalf("cascade acceptance broken: status=%d target=%s body=%s", w.Code, w.Header().Get("x-xrouter-target"), w.Body.String())
	}

	// 全部阶段不可接受 → 明确失败（不是退化 200）。
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"bad"},"finish_reason":"length"}]}`))
	}))
	t.Cleanup(up2.Close)
	cfg2 := testConfigWithUpstream(up2.URL, nil)
	for _, name := range []string{"stage-1", "stage-2"} {
		cfg2.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg2.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg2.Routes["cascade"] = RouteConfig{Type: "mov", Flow: "cascade_budget_v2", Target: "stage-1", Candidates: []string{"stage-2"}}
	cfg2.Runtime = cfg2.Resolve()
	s2 := NewServer(cfg2)
	if w := postFlow(t, s2, "cascade"); w.Code == 200 || !strings.Contains(w.Body.String(), "without an acceptable result") {
		t.Fatalf("unacceptable cascade returned success: status=%d body=%s", w.Code, w.Body.String())
	}
}

// F09：三态 Guard——pass/unknown/fail 判定与 race 元数据；unknown 不默认通过。
func TestFlowRaceGuardVerdicts(t *testing.T) {
	cfg := RaceConfig{Selection: "max_output"}
	cases := []struct {
		name string
		m    raceMetrics
		want string
	}{
		{"clean", raceMetrics{VisibleTokens: 100, OutputTokens: 120, TotalTokens: 200}, "pass"},
		{"truncated", raceMetrics{VisibleTokens: 100, OutputTokens: 120, TotalTokens: 200, Incomplete: true}, "fail"},
		{"boundary-hit", raceMetrics{VisibleTokens: 100, OutputTokens: 120, TotalTokens: 200, BoundaryHit: true}, "fail"},
		{"no-usage-evidence", raceMetrics{VisibleTokens: 100}, "unknown"},
		{"call-failure", raceMetrics{Status: "upstream failed", Incomplete: true}, "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := raceGuardVerdict(tc.m, cfg); got != tc.want {
				t.Fatalf("verdict=%s want %s", got, tc.want)
			}
		})
	}
	// 优先序：有 pass 候选时不选 unknown。
	complete := `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`
	passAtt := raceAttempt{Index: 0, Succeeded: true, Score: 10,
		Result:  UpstreamResult{Status: 200, Body: []byte(complete)},
		Metrics: raceMetrics{VisibleTokens: 50, OutputTokens: 60, TotalTokens: 100}}
	unknownAtt := raceAttempt{Index: 1, Succeeded: true, Score: 99999,
		Result:  UpstreamResult{Status: 200, Body: []byte(complete)},
		Metrics: raceMetrics{VisibleTokens: 500}}
	route := RouteConfig{Race: cfg}
	res, err := selectRaceResult([]raceAttempt{unknownAtt, passAtt}, route, "t")
	if err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{}
	if err := json.Unmarshal(res.Body, &meta); err != nil {
		t.Fatalf("winner body not JSON: %v / %s", err, string(res.Body))
	}
	xr, _ := meta["xrouter"].(map[string]any)
	if xr == nil {
		t.Fatalf("missing xrouter metadata: %s", string(res.Body))
	}
	raceMeta, _ := xr["race"].(map[string]any)
	guard, _ := raceMeta["guard"].(string)
	if guard != "pass" {
		t.Fatalf("guard=%q want pass (winner must prefer known-good over higher-score unknown); race=%v", guard, raceMeta)
	}
}

// F10：hedged race——阈值前零备用；阈值/失败后才补备用；先完成者胜。
func TestFlowHedgedRace(t *testing.T) {
	t.Run("fast-primary-no-hedge", func(t *testing.T) {
		var slowHits, fastHits atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if getString(b, "model") == "slow" {
				slowHits.Add(1)
				time.Sleep(300 * time.Millisecond)
			} else {
				fastHits.Add(1)
			}
			reviewCompletion(w, getString(b, "model"), "from-"+getString(b, "model"))
		}))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		for _, name := range []string{"fast", "slow"} {
			cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
			cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		}
		cfg.Routes["hedge"] = RouteConfig{Type: "mov", Flow: "hedged_race_v1", Race: RaceConfig{Targets: []string{"fast", "slow"}}, HedgeThresholdMS: 100}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		w := postFlow(t, s, "hedge")
		if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast" {
			t.Fatalf("status=%d target=%s body=%s", w.Code, w.Header().Get("x-xrouter-target"), w.Body.String())
		}
		if slowHits.Load() != 0 {
			t.Fatalf("backup started before threshold: slow=%d", slowHits.Load())
		}
	})
	t.Run("threshold-fires-backup", func(t *testing.T) {
		var calls atomic.Int32
		block := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			n := calls.Add(1)
			if n == 1 { // 主尝试挂起
				<-block
			}
			reviewCompletion(w, getString(b, "model"), "from-"+getString(b, "model"))
		}))
		t.Cleanup(up.Close)
		t.Cleanup(func() { close(block) })
		cfg := testConfigWithUpstream(up.URL, nil)
		for _, name := range []string{"primary", "backup"} {
			cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
			cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		}
		cfg.Routes["hedge"] = RouteConfig{Type: "mov", Flow: "hedged_race_v1", Race: RaceConfig{Targets: []string{"primary", "backup"}}, HedgeThresholdMS: 50}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		w := postFlow(t, s, "hedge")
		if w.Code != 200 || w.Header().Get("x-xrouter-target") != "backup" {
			t.Fatalf("hedge backup lost: status=%d target=%s", w.Code, w.Header().Get("x-xrouter-target"))
		}
	})
}

// F10：judge_after_race——Judge 对成功候选复评计 probe；低置信回退 race 排名。
func TestFlowJudgeAfterRace(t *testing.T) {
	judgeSay := `{"pick":"B","confidence":0.9}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		if model == "judge" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(judgeSay) + `},"finish_reason":"stop"}]}`))
			return
		}
		// b 更长，race max_output 会选 b；Judge 也选 B——验证一致路径。
		w.Header().Set("Content-Type", "application/json")
		content := strings.Repeat("x", 100)
		if model == "a" {
			content = "short"
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(content) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":9,"total_tokens":11}}`))
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, name := range []string{"a", "b", "judge"} {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["jar"] = RouteConfig{Type: "mov", Flow: "judge_after_race_v1", Candidates: []string{"a", "b"}, Race: RaceConfig{Selection: "max_output", Replicas: 1}, Judge: JudgeConfig{Target: "judge"}}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := postFlow(t, s, "jar")
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "b" {
		t.Fatalf("status=%d target=%s body=%s", w.Code, w.Header().Get("x-xrouter-target"), w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"guard"`) {
		t.Fatalf("race metadata missing: %s", w.Body.String())
	}

	// 低置信 Judge：回退 race 排名（仍是 b，因为 max_output 也选 b）。
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		if model == "judge" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(`{"pick":"A","confidence":0.1}`) + `},"finish_reason":"stop"}]}`))
			return
		}
		content := strings.Repeat("x", 100)
		if model == "a" {
			content = "short"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(content) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":9,"total_tokens":11}}`))
	}))
	t.Cleanup(up2.Close)
	cfg2 := testConfigWithUpstream(up2.URL, nil)
	for _, name := range []string{"a", "b", "judge"} {
		cfg2.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg2.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg2.Routes["jar"] = cfg.Routes["jar"]
	cfg2.Runtime = cfg2.Resolve()
	s2 := NewServer(cfg2)
	if w := postFlow(t, s2, "jar"); w.Code != 200 || w.Header().Get("x-xrouter-target") != "b" || !strings.Contains(w.Body.String(), "judge_degraded:low_confidence") {
		t.Fatalf("low-confidence fallback broken: status=%d target=%s", w.Code, w.Header().Get("x-xrouter-target"))
	}
}

// F11：Actor 唯一工具所有者 + Observer posthoc 无工具。
func TestFlowActorObserverSplit(t *testing.T) {
	t.Run("actor-carries-tools-observer-stripped", func(t *testing.T) {
		var mu sync.Mutex
		actorBodies, shadowBodies := []map[string]any{}, []map[string]any{}
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			mu.Lock()
			if _, ok := b["tools"]; ok {
				actorBodies = append(actorBodies, b)
			} else {
				shadowBodies = append(shadowBodies, b)
			}
			mu.Unlock()
			reviewCompletion(w, getString(b, "model"), "ok")
		}))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		for _, name := range []string{"actor", "observer"} {
			cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
			cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		}
		cfg.RequestOverrides.Enabled = true
		cfg.Routes["dual"] = RouteConfig{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "actor", ShadowTargets: []string{"observer"}}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		body := map[string]any{"model": "dual", "messages": []any{}, "tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}}}}
		w := reviewPost(t, s.routes(), body)
		if w.Code != 200 {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		reviewWait(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(shadowBodies) > 0 })
		mu.Lock()
		defer mu.Unlock()
		if len(actorBodies) == 0 {
			t.Fatal("actor request missing tools")
		}
		for _, sb := range shadowBodies {
			if _, ok := sb["tools"]; ok {
				t.Fatalf("observer carried tools: %v", sb)
			}
		}
	})
	t.Run("background-budget-caps-shadows", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			reviewCompletion(w, getString(b, "model"), "ok")
		}))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		for _, name := range []string{"actor", "obs1", "obs2", "obs3"} {
			cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
			cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		}
		cfg.RequestOverrides.Enabled = true
		cfg.RequestOverrides.MaxShadowTargets = 2
		cfg.Routes["dual"] = RouteConfig{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "actor", ShadowTargets: []string{"obs1", "obs2", "obs3"}}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		w := reviewPost(t, s.routes(), map[string]any{"model": "dual", "messages": []any{}})
		if w.Code != 200 {
			t.Fatalf("status=%d", w.Code)
		}
		// 等 shadow 全部入库（主请求 1 + 上限 2 个 shadow）。
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && s.scheduler.Stats()["acquired"] < 3 {
			time.Sleep(10 * time.Millisecond)
		}
		reviewWait(t, func() bool { return s.scheduler.Stats()["active_leases"] == 0 })
		// 主请求 + 最多 2 个 shadow（MaxShadowTargets 上限），obs3 被上限裁掉。
		if got := s.scheduler.Stats()["acquired"]; got != 3 {
			t.Fatalf("shadow cap broken: acquired=%d want 3", got)
		}
	})
}

// 回归：abstain 在没有升级目标时必须明确失败，不得把未经验证的原答案当 200 返回。
func TestFlowVerifyV2AbstainWithoutEscalationFails(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		if model == "verifier" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":{"verdict":"abstain"}},"finish_reason":"stop"}]}`))
			return
		}
		reviewCompletion(w, model, "from-"+model)
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, name := range []string{"primary", "verifier"} {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["vf"] = RouteConfig{Type: "mov", Flow: "verify_then_escalate_v2", Target: "primary", Candidates: []string{"verifier"}}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := postFlow(t, s, "vf")
	if w.Code == 200 {
		t.Fatalf("abstain without escalation returned unverified primary answer: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "escalation") {
		t.Fatalf("expected explicit escalation failure: %d %s", w.Code, w.Body.String())
	}
}
