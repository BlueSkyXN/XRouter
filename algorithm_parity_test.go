package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAlgorithmRequestFeatureParity(t *testing.T) {
	cases := []struct {
		name string
		kind APIKind
		raw  string
	}{
		{"chat-image", APIChat, `{"messages":[{"role":"user","content":[{"type":"text","text":"分析架构"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"}}]}]}`},
		{"responses-image", APIResponses, `{"instructions":"用中文回答","input":[{"role":"user","content":[{"type":"input_text","text":"解释图"},{"type":"input_image","image_url":"https://example.invalid/a.png"}]}]}`},
		{"responses-json", APIResponses, `{"input":"debug 并发代码","text":{"format":{"type":"json_schema","schema":{"type":"object"}}}}`},
		{"required-tool-no-list", APIChat, `{"messages":[{"role":"user","content":"hello"}],"tool_choice":"required"}`},
		{"unicode-complex", APIChat, `{"messages":[{"role":"user","content":"证明并发架构：\u0060\u0060\u0060rust 代码推理"}],"response_format":{"type":"json_object"}}`},
	}
	p := NewPurePlanner(&RuntimeCatalog{}, nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			if err := json.Unmarshal([]byte(tc.raw), &body); err != nil {
				t.Fatal(err)
			}
			f := analyzeRequest(body, tc.kind)
			cr := p.BuildCanonicalRequest("r", "m", body, tc.kind, "route")
			got := p.ExtractFeatures(cr)
			if got.Text != f.Text || got.NeedsTools != f.NeedsTools || got.NeedsJSON != f.NeedsJSON || got.NeedsVision != f.NeedsVision || got.Complexity != f.Complexity {
				t.Fatalf("static %#v != live %#v", got, f)
			}
			if f.NeedsVision {
				found := false
				for _, m := range cr.Messages {
					found = found || m.HasImages
				}
				if !found {
					t.Fatal("canonical image lost")
				}
			}
		})
	}
}

func TestAlgorithmCanonicalGenerationCaps(t *testing.T) {
	p := NewPurePlanner(&RuntimeCatalog{}, nil)
	cases := []struct {
		kind APIKind
		body map[string]any
		want int
	}{
		{APIChat, map[string]any{"max_tokens": json.Number("128")}, 128},
		{APIChat, map[string]any{"max_tokens": 64, "max_completion_tokens": 256}, 256},
		{APIResponses, map[string]any{"max_output_tokens": json.Number("512")}, 512},
	}
	for _, tc := range cases {
		cr := p.BuildCanonicalRequest("r", "m", tc.body, tc.kind, "route")
		if cr.MaxTokens == nil || *cr.MaxTokens != tc.want {
			t.Fatalf("cap lost: %#v", cr.MaxTokens)
		}
	}
}

// 旧 Target-relative 公式的数值保真基线：两侧都调用 legacy helper，
// 只证明历史公式内部一致，不再描述当前生产评分。
func TestLegacyStaticScoreFormulaParity(t *testing.T) {
	a := simpleTestTarget("a", "p", "a", 0.7)
	a.CacheSupportScore = 1
	a.Tags = []string{"code"}
	b := simpleTestTarget("b", "p", "b", 0.8)
	b.CostIn = 3
	b.CostOut = 5
	b.LatencyMS = 3000
	c := RuntimeCatalog{Targets: map[string]ResolvedTarget{"a": a, "b": b}}
	p := NewPurePlanner(&c, nil)
	f := &RequestFeatures{Text: "debug sql", Complexity: 0.7, NeedsTools: true}
	for _, objective := range []string{"balanced", "quality", "cost", "latency"} {
		route := RouteConfig{Objective: objective, KeywordRules: []KeywordRule{{Any: []string{"debug"}, All: []string{"sql"}, Targets: []string{"a"}, Boost: 0.2, Penalty: 0.07}}}
		r := p.legacyModelRouting([]string{"a", "b"}, route, f, "b")
		mc, ml := p.legacyMaxCostLatency([]string{"a", "b"})
		for _, id := range []string{"a", "b"} {
			target := c.Targets[id]
			liveFeatures := requestFeatures{Text: f.Text, Complexity: f.Complexity, NeedsTools: f.NeedsTools}
			want := scoreTargetV3WithFeatures(target, route, objective, f.Complexity, mc, ml, 0, 0, id == "b", liveFeatures) + keywordRuleScore(route.KeywordRules, target, id, f.Text)
			got := r.ScoreBreakdown[id]
			if math.Abs(got.Total-want) > 1e-14 || got.Cache != 0 {
				t.Fatalf("%s/%s: got %+v want %.16g", objective, id, got, want)
			}
			sum := 0.0
			for _, v := range got.Components {
				sum += v
			}
			if math.Abs(sum-got.Total) > 1e-12 {
				t.Fatal("components do not add up")
			}
		}
	}
}

func TestAlgorithmRequiredRuleAndFallbackExplanation(t *testing.T) {
	cfg := testConfigWithUpstream("http://127.0.0.1:1", map[string]string{"a": "a", "b": "b", "fallback": "f"})
	cfg.Routes["auto"] = RouteConfig{Type: "auto", Kind: "auto", Candidates: []string{"a", "b"}, Fallbacks: []string{"fallback"}, KeywordRules: []KeywordRule{{Any: []string{"code"}, Targets: []string{"b", "fallback"}, Require: true}}}
	body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "code"}}}
	result, _ := StaticPlan(cfg, PlanRequest{RequestID: "r", ModelID: "auto", Body: body, APIKind: APIChat, Mode: ModePlan})
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	if result.Eligibility == nil || !reflect.DeepEqual(result.Eligibility.Eligible, []string{"b"}) {
		t.Fatalf("missing eligibility: %#v", result.Eligibility)
	}
	if !reflect.DeepEqual(result.ModelRouting.SelectedModels, []string{"b"}) {
		t.Fatal("fallback was scored as a candidate")
	}
	if len(result.Plan.Nodes) != 2 || result.Plan.Nodes[0].TargetID != "b" || result.Plan.Nodes[1].TargetID != "fallback" {
		t.Fatalf("wrong plan %+v", result.Plan)
	}
	if result.Decision == nil || result.Decision.RouteID != "auto" {
		t.Fatal("missing route decision")
	}
	// The legacy planner baseline must honor the same required rule.
	p := NewPurePlanner(&cfg.Runtime, cfg.Routes)
	direct := p.legacyPlan(PlanRequest{RequestID: "r", ModelID: "auto", Body: body, APIKind: APIChat, Mode: ModePlan}, cfg.Routes["auto"], "")
	if direct.Err != nil || !reflect.DeepEqual(direct.ModelRouting.SelectedModels, []string{"b"}) {
		t.Fatalf("pure required rule mismatch %+v", direct)
	}
}

func TestAlgorithmStaticOrderMatchesColdExecution(t *testing.T) {
	cfg := testConfigWithUpstream("http://127.0.0.1:1", map[string]string{"a": "a", "b": "b"})
	m := cfg.Models["a"]
	m.Quality = 0.9
	m.CacheSupportScore = 0.1
	cfg.Models["a"] = m
	m = cfg.Models["b"]
	m.Quality = 0.8
	m.CacheSupportScore = 1
	cfg.Models["b"] = m
	cfg.Runtime = cfg.Resolve()
	cfg.Routes["auto"] = RouteConfig{Type: "auto", Kind: "auto", Candidates: []string{"b", "a"}, MultiModel: "never"}
	body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "推理架构代码"}}}
	before := compactJSON(body)
	s := NewServer(cfg)
	live, err := s.resolve("auto", body, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil {
		t.Fatal(err)
	}
	result, _ := StaticPlan(cfg, PlanRequest{ModelID: "auto", Body: body, APIKind: APIChat, Mode: ModePlan})
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	if !reflect.DeepEqual(live.TargetNames, result.ModelRouting.SelectedModels) {
		t.Fatalf("live %v != static %v", live.TargetNames, result.ModelRouting.SelectedModels)
	}
	if result.Plan.Nodes[0].TargetID != live.TargetNames[0] {
		t.Fatal("plan order changed")
	}
	if compactJSON(body) != before {
		t.Fatal("planning mutated request")
	}
}

func TestAlgorithmResponsesJudgeSeesInput(t *testing.T) {
	body := map[string]any{"instructions": "精确回答", "input": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "DEBUG_ROUTING_123"}}}}}
	got := buildJudgeRouterBody(body, RouteConfig{}, []string{"a", "b"})
	text := requestText(got, APIChat)
	if !strings.Contains(text, "DEBUG_ROUTING_123") || !strings.Contains(text, "精确回答") {
		t.Fatalf("judge request lost text: %s", text)
	}
}

func TestAlgorithmStaticPlanDoesNotCallConfiguredJudge(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); http.Error(w, "must not call", 500) }))
	defer upstream.Close()
	cfg := testConfigWithUpstream(upstream.URL, map[string]string{"a": "a", "b": "b", "judge": "judge"})
	cfg.Routes["auto"] = RouteConfig{Type: "auto", Kind: "auto", Candidates: []string{"a", "b"}, Judge: JudgeConfig{Enabled: true, Target: "judge"}}
	result, _ := StaticPlan(cfg, PlanRequest{ModelID: "auto", Body: map[string]any{"messages": []any{map[string]any{"role": "user", "content": "test"}}}, APIKind: APIChat, Mode: ModePlan})
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	if calls.Load() != 0 {
		t.Fatal("static plan invoked judge")
	}
	if result.ModelRouting == nil || len(result.ModelRouting.ScoreBreakdown) != 2 {
		t.Fatal("static explanation is empty")
	}
	if result.Plan.BoundScope != "core_strategy_only" || !strings.Contains(result.Plan.EstimateBasis, "neither_is_a_request_budget") {
		t.Fatal("misleading bound/price labels")
	}
}

// Repeating an explicit cascade primary in candidates is not an intentional
// sampling replica. A rejected first result must proceed to the next stage.
func TestAlgorithmCascadePrimaryOnlyOnce(t *testing.T) {
	var fast, deep atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		text, finish := "complete answer", "stop"
		if b["model"] == "fast" {
			fast.Add(1)
			text, finish = "short", "length"
		} else {
			deep.Add(1)
		}
		writeJSON(w, 200, map[string]any{"choices": []any{map[string]any{"finish_reason": finish, "message": map[string]any{"role": "assistant", "content": text}}}})
	}))
	defer upstream.Close()
	cfg := testConfigWithUpstream(upstream.URL, map[string]string{"fast": "fast", "deep": "deep"})
	cfg.Routes["cascade"] = RouteConfig{Type: "mov", Kind: "mov", Flow: "cascade_budget_v1", Target: "fast", Candidates: []string{"fast", "deep"}, Fallbacks: []string{"deep"}}
	s := NewServer(cfg)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"cascade","messages":[{"role":"user","content":"hello"}]}`))
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	if w.Code != 200 || fast.Load() != 1 || deep.Load() != 1 {
		t.Fatalf("status=%d fast=%d deep=%d body=%s", w.Code, fast.Load(), deep.Load(), w.Body.String())
	}
}
