package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func correctnessConfig(upstream string) Config {
	c := testConfigWithUpstream(upstream, map[string]string{"cheap": "cheap", "strong": "strong"})
	c.RequestOverrides.Enabled = true
	for id, quality := range map[string]float64{"cheap": 0.4, "strong": 0.9} {
		m := c.Models[id]
		m.Quality = quality
		c.Models[id] = m
	}
	// two_stage_v1 的 cost_fit=exp(-expected_cost/cost_scale) 以设计手册 §5.2 的
	// 每 1K token 价率量级标定（默认 cost_scale=0.02）；测试价率保持同一量级。
	for id, price := range map[string]float64{"cheap": 0.1, "strong": 0.3} {
		target := c.Targets[id]
		target.Pricing = PricingSpec{CostIn: price, Currency: "USD"}
		c.Targets[id] = target
	}
	c.Routes["auto"] = RouteConfig{Kind: "smart_router", Candidates: []string{"cheap", "strong"}}
	return c
}

func TestCorrectnessObjectiveOverride(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		named, disabled   bool
	}{
		{"body", "body", "cheap", false, false},
		{"header", "header", "cheap", false, false},
		{"named-body", "body", "cheap", true, false},
		{"named-header", "header", "cheap", true, false},
		{"named-no-override", "", "strong", true, false},
		{"named-disabled", "body", "strong", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				reviewCompletion(w, getString(body, "model"), "ok")
			}))
			defer up.Close()
			c := correctnessConfig(up.URL)
			c.RequestOverrides.Enabled = !tc.disabled
			if tc.named {
				c.RoutingProfiles = map[string]RoutingProfile{
					"expert": {Version: twoStageVersion, Weights: SmartWeights{Quality: 1}},
				}
				route := c.Routes["auto"]
				route.Profile = "expert"
				c.Routes["auto"] = route
			}
			s := NewServer(c)
			body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
			if tc.input == "body" {
				body["xrouter"] = map[string]any{"objective": "cost"}
			}
			raw, _ := json.Marshal(body)
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(raw)))
			if tc.input == "header" {
				r.Header.Set("x-xrouter-objective", "cost")
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != 200 || w.Header().Get("x-xrouter-target") != tc.want {
				t.Fatalf("selected %q, want %q, status=%d: %s", w.Header().Get("x-xrouter-target"), tc.want, w.Code, w.Body.String())
			}
			if tc.input != "header" {
				p, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "auto", Body: body, APIKind: APIChat})
				if p.Err != nil || p.Decision.SelectedTarget != tc.want {
					t.Fatalf("static cost override differs: %+v", p)
				}
			}
		})
	}
	custom := RouteConfig{Objective: "balanced", Weights: SmartWeights{Quality: 1}}
	if got := applyControlsToRoute(custom, XRouterControls{}); got.Weights != custom.Weights {
		t.Fatal("no override changed explicit weights")
	}
}

func TestCorrectnessAutoProtocolFeasibility(t *testing.T) {
	for _, tc := range []struct {
		name, path, policy string
		body               map[string]any
		wantStatus         int
	}{
		{"chat-stream-auto", "/v1/chat/completions", "auto", map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "prove derive architecture debug refactor security benchmark math sql rust golang"}}}, 200},
		{"chat-stream-always", "/v1/chat/completions", "always", map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "hello"}}}, 400},
		{"responses-state-auto", "/v1/responses", "auto", map[string]any{"input": "prove derive architecture debug refactor security benchmark math sql rust golang", "previous_response_id": "resp_test"}, 200},
		{"responses-stream-auto", "/v1/responses", "auto", map[string]any{"input": "prove derive architecture debug refactor security benchmark math sql rust golang", "stream": true}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if strings.Contains(tc.name, "stream") {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("data: {\"test\":true}\n\ndata: [DONE]\n\n"))
				} else {
					writeJSON(w, 200, map[string]any{"id": "resp_test_next", "object": "response", "status": "completed", "output": []any{}})
				}
			}))
			defer up.Close()
			c := correctnessConfig(up.URL)
			route := c.Routes["auto"]
			route.MultiModel, route.References, route.Aggregator = tc.policy, []string{"cheap"}, "strong"
			c.Routes["auto"] = route
			if tc.path == "/v1/responses" {
				for id, target := range c.Targets {
					target.Protocol = "responses"
					c.Targets[id] = target
				}
			}
			s := NewServer(c)
			body := cloneJSONMap(tc.body)
			body["model"] = "auto"
			raw, _ := json.Marshal(body)
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, httptest.NewRequest("POST", tc.path, strings.NewReader(string(raw))))
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			wantCalls := int32(0)
			if tc.wantStatus == 200 {
				wantCalls = 1
				kind := APIChat
				if tc.path == "/v1/responses" {
					kind = APIResponses
				}
				p, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "auto", Body: body, APIKind: kind})
				if p.Err != nil || p.Plan.PlanType != "auto" {
					t.Fatalf("static plan did not retain compatible single-model path: %+v", p)
				}
			}
			if calls.Load() != wantCalls {
				t.Fatalf("calls=%d want=%d", calls.Load(), wantCalls)
			}
		})
	}
}

func TestCorrectnessAutoModelLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind APIKind
		body map[string]any
	}{
		{"chat-context", APIChat, map[string]any{"messages": []any{map[string]any{"role": "user", "content": strings.Repeat("hello ", 1000)}}}},
		{"chat-output", APIChat, map[string]any{"messages": []any{}, "max_completion_tokens": json.Number("128")}},
		{"chat-legacy-output", APIChat, map[string]any{"messages": []any{}, "max_tokens": 128}},
		{"responses-output", APIResponses, map[string]any{"input": "hello", "max_output_tokens": json.Number("128")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := correctnessConfig("http://127.0.0.1:1")
			for id, m := range c.Models {
				m.Quality, m.ContextWindow, m.MaxOutputTokens = 0.7, 32768, 4096
				if id == "cheap" {
					m.ContextWindow, m.MaxOutputTokens = 32, 8
				}
				c.Models[id] = m
			}
			s := NewServer(c)
			before, _ := json.Marshal(tc.body)
			d, err := s.resolve("auto", tc.body, tc.kind, httptest.NewRequest("POST", "/", nil))
			if err != nil || len(d.TargetNames) != 1 || d.TargetNames[0] != "strong" {
				t.Fatalf("infeasible target survived: targets=%v err=%v", d.TargetNames, err)
			}
			p, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "auto", Body: tc.body, APIKind: tc.kind})
			if p.Err != nil || !reflect.DeepEqual(p.Eligibility.Eligible, []string{"strong"}) || len(p.Eligibility.Filtered) != 1 {
				t.Fatalf("static feasibility differs: %+v", p)
			}
			after, _ := json.Marshal(tc.body)
			if string(before) != string(after) {
				t.Fatal("feasibility rewrote client input or generation caps")
			}
		})
	}
}

func TestCorrectnessCanceledRaceDoesNotDamageHealth(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		reviewCompletion(w, "cheap", "ok")
	}))
	defer up.Close()
	s := NewServer(correctnessConfig(up.URL))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 3; i++ {
		a := s.runOneRaceAttempt(ctx, nil, map[string]any{}, RouteConfig{}, "test", i, racePlan{Target: "cheap"})
		if !errors.Is(a.Result.Err, context.Canceled) {
			t.Fatalf("wanted cancellation, got %v", a.Result.Err)
		}
	}
	st := s.metrics.TargetStats("cheap")
	if calls.Load() != 0 || st.Samples != 0 || s.metrics.TargetScoreAdjustment("cheap", 1000) != 0 {
		t.Fatalf("local cancellation polluted health: calls=%d stats=%+v", calls.Load(), st)
	}
	if got := s.scheduler.Stats()["active_leases"]; got != 0 {
		t.Fatalf("cancellation leaked %d leases", got)
	}
}

func TestCorrectnessJudgeAbstainsAtZeroConfidence(t *testing.T) {
	for _, tc := range []struct {
		text string
		want float64
	}{
		{`{"target":"cheap","confidence":0}`, 0},
		{`{"target":"cheap","confidence":0,"scores":{"cheap":1}}`, 0},
		{`{"target":"cheap","confidence":-1}`, 0},
		{`{"target":"cheap","confidence":null}`, 0},
		{`{"target":"cheap","confidence":0.8}`, 0.8},
		{`{"target":"cheap"}`, 0.75},
		{`{"target":"cheap", malformed}`, 0},
	} {
		t.Run(tc.text, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reviewCompletion(w, "strong", tc.text) }))
			defer up.Close()
			s := NewServer(correctnessConfig(up.URL))
			scores := s.judgeRouterScores(nil, map[string]any{}, RouteConfig{Judge: JudgeConfig{Target: "strong"}}, []string{"cheap", "strong"})
			if scores["cheap"] != tc.want {
				t.Fatalf("score=%v want=%g", scores, tc.want)
			}
		})
	}
}

func TestCorrectnessRaceRejectsMalformedSuccess(t *testing.T) {
	for _, raw := range []string{strings.Repeat("not-json ", 100), `{}`, `{"choices":[]}`, `{"choices":[{"message":{}}]}`} {
		t.Run(raw[:min(len(raw), 32)], func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if getString(body, "model") == "cheap" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(raw))
					return
				}
				reviewCompletion(w, "strong", "ok")
			}))
			defer up.Close()
			for _, targets := range [][]string{{"cheap", "strong"}, {"cheap"}} {
				c := correctnessConfig(up.URL)
				c.Routes["race"] = RouteConfig{Kind: "mov", Flow: "parallel_race_max_output_v1", Candidates: targets, Race: RaceConfig{Selection: "max_output", Replicas: 1}}
				s := NewServer(c)
				w := reviewPost(t, s.routes(), map[string]any{"model": "race", "messages": []any{}})
				if len(targets) == 1 {
					if w.Code != 502 {
						t.Fatalf("all invalid responses returned HTTP %d: %s", w.Code, w.Body.String())
					}
				} else if w.Code != 200 || w.Header().Get("x-xrouter-target") != "strong" {
					t.Fatalf("invalid response won: status=%d target=%q", w.Code, w.Header().Get("x-xrouter-target"))
				}
			}
		})
	}
	tool := UpstreamResult{Status: 200, Body: []byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_test","type":"function","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`), Duration: time.Millisecond}
	if !raceSucceeded(tool) {
		t.Fatal("valid tool-only completion rejected")
	}
}

func TestCorrectnessStableScoreIgnoresDominatedCandidate(t *testing.T) {
	c := correctnessConfig("http://127.0.0.1:1")
	m := c.Models["cheap"]
	m.Quality = 0.7
	c.Models["cheap"] = m
	z := c.Targets["strong"]
	z.Model, z.UpstreamModel = "dominated", "dominated"
	z.Pricing.CostIn = 100
	c.Targets["dominated"] = z
	m = c.Models["strong"]
	m.Quality, m.LatencyMS = 0.1, 100000
	c.Models["dominated"] = m
	c.Routes["ab"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"cheap", "strong"}}
	c.Routes["abz"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"cheap", "strong", "dominated"}}
	s := NewServer(c)
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hello"}}}
	for _, observed := range []bool{false, true} {
		if observed {
			s.metrics.Record("test", "cheap", 200, 700*time.Millisecond)
			s.metrics.Record("test", "strong", 200, 1100*time.Millisecond)
		}
		a, err := s.resolve("ab", body, APIChat, httptest.NewRequest("POST", "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.resolve("abz", body, APIChat, httptest.NewRequest("POST", "/", nil))
		if err != nil || len(b.TargetNames) < 2 || !reflect.DeepEqual(a.TargetNames, b.TargetNames[:2]) {
			t.Fatalf("dominated candidate changed order: %v / %v (observed=%v), err=%v", a.TargetNames, b.TargetNames, observed, err)
		}
	}
	a, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "ab", Body: body, APIKind: APIChat})
	b, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "abz", Body: body, APIKind: APIChat})
	if a.Err != nil || b.Err != nil {
		t.Fatalf("static plans failed: %v / %v", a.Err, b.Err)
	}
	for _, id := range []string{"cheap", "strong"} {
		if a.ModelRouting.Scores[id] != b.ModelRouting.Scores[id] {
			t.Fatalf("candidate %s changed score: %g / %g", id, a.ModelRouting.Scores[id], b.ModelRouting.Scores[id])
		}
	}
}

func TestCorrectnessHealthAttribution(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result UpstreamResult
		want   int
	}{
		{"unstarted-capacity", UpstreamResult{Err: ErrUpstreamCapacity}, 0},
		{"unstarted-deadline", UpstreamResult{Err: context.DeadlineExceeded}, 0},
		{"canceled-inflight", UpstreamResult{UpstreamAttempted: true, Err: context.Canceled}, 0},
		{"client-error", UpstreamResult{UpstreamAttempted: true, Status: 400}, 0},
		{"upstream-error", UpstreamResult{UpstreamAttempted: true, Status: 503}, 1},
		{"upstream-rate-limit", UpstreamResult{UpstreamAttempted: true, Status: 429}, 1},
		{"upstream-timeout", UpstreamResult{UpstreamAttempted: true, Err: context.DeadlineExceeded}, 1},
		{"success", UpstreamResult{UpstreamAttempted: true, Status: 200}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMetrics()
			m.RecordResult(context.Background(), "test", "a", tc.result)
			if got := m.TargetStats("a").Samples; got != tc.want {
				t.Fatalf("health samples=%d want=%d", got, tc.want)
			}
		})
	}
}

// 旧评分归一化输入必须被拒绝；新版固定尺度来自 routing_profiles，而不是 route 级 score_normalization。
func TestCorrectnessScoreNormalizationValidation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		profile   *ScoreNormalizationConfig
		wantError bool
	}{
		{"legacy-default", nil, false},
		{"legacy-explicit", &ScoreNormalizationConfig{Version: "candidate_max_v3"}, true},
		{"fixed-valid", &ScoreNormalizationConfig{Version: "fixed_scale_v1", CostScale: 3, LatencyScaleMS: 2000}, true},
		{"unknown", &ScoreNormalizationConfig{Version: "unknown"}, true},
		{"fixed-missing-scales", &ScoreNormalizationConfig{Version: "fixed_scale_v1"}, true},
		{"fixed-negative", &ScoreNormalizationConfig{Version: "fixed_scale_v1", CostScale: -1, LatencyScaleMS: 2000}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := correctnessConfig("http://127.0.0.1:1")
			route := c.Routes["auto"]
			route.ScoreNormalization = tc.profile
			c.Routes["auto"] = route
			raw, _ := json.Marshal(c)
			result := NewManifestCompiler().Compile(raw, "test")
			if (result.Err != nil) != tc.wantError {
				t.Fatalf("error=%v wantError=%v", result.Err, tc.wantError)
			}
		})
	}
}

func TestCorrectnessRoutingProfileAccepted(t *testing.T) {
	c := correctnessConfig("http://127.0.0.1:1")
	c.RoutingProfiles = map[string]RoutingProfile{"balanced-v1": {Version: twoStageVersion, CostScale: 0.02, LatencyScaleMS: 2000}}
	route := c.Routes["auto"]
	route.Profile = "balanced-v1"
	c.Routes["auto"] = route
	raw, _ := json.Marshal(c)
	result := NewManifestCompiler().Compile(raw, "test")
	if result.Err != nil {
		t.Fatalf("named routing profile rejected: %v", result.Err)
	}
	// 无效命名 Profile 仍必须拒绝。
	c.RoutingProfiles["bad-v1"] = RoutingProfile{Version: "wrong"}
	raw, _ = json.Marshal(c)
	if result := NewManifestCompiler().Compile(raw, "test"); result.Err == nil {
		t.Fatal("invalid routing profile version accepted")
	}
}

func TestCorrectnessNativeAndFallbackEligibility(t *testing.T) {
	c := correctnessConfig("http://127.0.0.1:1")
	target := c.Targets["strong"]
	target.Protocol = "responses"
	c.Targets["strong"] = target
	s := NewServer(c)
	for _, body := range []map[string]any{{"input": "hello", "previous_response_id": "resp_test"}, {"input": "hello", "stream": true}} {
		d, err := s.resolve("auto", body, APIResponses, httptest.NewRequest("POST", "/", nil))
		if err != nil || !reflect.DeepEqual(d.TargetNames, []string{"strong"}) {
			t.Fatalf("native-required selected %v, err=%v", d.TargetNames, err)
		}
	}
	c = correctnessConfig("http://127.0.0.1:1")
	m := c.Models["cheap"]
	m.ContextWindow = 32
	c.Models["cheap"] = m
	c.Routes["auto"] = RouteConfig{Kind: "smart_router", Candidates: []string{"cheap"}, Fallbacks: []string{"strong"}}
	s = NewServer(c)
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": strings.Repeat("hello ", 100)}}}
	d, err := s.resolve("auto", body, APIChat, httptest.NewRequest("POST", "/", nil))
	if err != nil || !reflect.DeepEqual(d.TargetNames, []string{"strong"}) {
		t.Fatalf("eligible fallback lost: %v, err=%v", d.TargetNames, err)
	}
}
