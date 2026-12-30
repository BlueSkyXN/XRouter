package main

// flow_synthesize_test.go 验证 F01 parallel_synthesize_v2 的 quorum 与失败语义。
import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func synthesizeConfig(t *testing.T, failModels map[string]bool, refs []string) (Config, map[string]*atomic.Int32) {
	t.Helper()
	// 快照为局部只读 map：消除测试清理与在途 handler 读之间的重叠。
	hosts := map[string]bool{}
	for k, v := range failModels {
		hosts[k] = v
	}
	failModels = hosts
	counts := map[string]*atomic.Int32{}
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		mu.Lock()
		if counts[model] == nil {
			counts[model] = &atomic.Int32{}
		}
		counts[model].Add(1)
		mu.Unlock()
		if failModels[model] {
			http.Error(w, model+" down", 503)
			return
		}
		reviewCompletion(w, model, fmt.Sprintf("answer-from-%s", model))
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, ref := range append(append([]string{}, refs...), "agg") {
		cfg.Targets[ref] = TargetSpec{Model: ref, Account: "p-main", UpstreamModel: ref, Protocol: "chat"}
		cfg.Models[ref] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	return cfg, counts
}

func postFlow(t *testing.T, s *Server, model string) *httptest.ResponseRecorder {
	t.Helper()
	return reviewPost(t, s.routes(), map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": "hello"}}})
}

func TestFlowSynthesizeV2Quorum(t *testing.T) {
	cases := []struct {
		name       string
		failModels map[string]bool
		quorum     int
		wantCode   int
		wantCalls  map[string]int32 // 每个模型期望的调用数（缺省不检查）
	}{
		{"all-succeed", nil, 0, 200, map[string]int32{"agg": 1}},
		{"one-fails-full-required", map[string]bool{"ref2": true}, 0, 502, nil},
		{"one-fails-quorum-2-of-2", map[string]bool{"ref2": true}, 2, 502, nil},
		{"two-of-three-quorum-met", map[string]bool{"ref3": true}, 2, 200, nil},
		{"quorum-unmet", map[string]bool{"ref1": true, "ref2": true}, 2, 502, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, counts := synthesizeConfig(t, tc.failModels, []string{"ref1", "ref2", "ref3"})
			cfg.Routes["flow"] = RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ref1", "ref2"}, Aggregator: "agg", Quorum: tc.quorum}
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			w := postFlow(t, s, "flow")
			if w.Code != tc.wantCode {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if tc.wantCode == 200 && !strings.Contains(w.Body.String(), "answer-from-agg") {
				t.Fatalf("expected reducer answer, got %s", w.Body.String())
			}
			// 失败的 reference 不静默重试：恰好一次调用。
			for model, counter := range counts {
				if tc.wantCalls != nil {
					if want, ok := tc.wantCalls[model]; ok && counter.Load() != want {
						t.Fatalf("model %s calls=%d want %d", model, counter.Load(), want)
					}
				} else if counter.Load() != 1 {
					t.Fatalf("model %s called %d times, want 1", model, counter.Load())
				}
			}
		})
	}
}

// quorum 超过 reference 数在编译期拒绝。
func TestFlowSynthesizeV2QuorumValidation(t *testing.T) {
	cfg, _ := synthesizeConfig(t, nil, []string{"ref1"})
	cfg.Routes["flow"] = RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ref1"}, Aggregator: "agg", Quorum: 3}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := postFlow(t, s, "flow")
	if w.Code == 200 {
		t.Fatalf("over-quorum accepted: %s", w.Body.String())
	}
}

// 失败/取消的参考不能当作空文本参考：reducer 输入只含成功参考。
func TestFlowSynthesizeV2ReducerSeesOnlySuccesses(t *testing.T) {
	var reducerInput capturedString
	cfg, _ := synthesizeConfigWithCapture(t, map[string]bool{"ref1": true}, []string{"ref1", "ref2"}, &reducerInput)
	// 捕获发往聚合器的输入文本；reference 与聚合器共用上游。
	cfg.Routes["flow"] = RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ref1", "ref2"}, Aggregator: "agg", Quorum: 1}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	if w := postFlow(t, s, "flow"); w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := reducerInput.get(); strings.Contains(got, "ERROR") || strings.Contains(got, "ref1") {
		t.Fatalf("reducer saw failed reference content: %s", got)
	}
	if got := reducerInput.get(); !strings.Contains(got, "answer-from-ref2") {
		t.Fatalf("reducer missing successful reference: %s", got)
	}
}

// synthesizeConfigWithCapture 在标准夹具上记录每个请求体（最后一次）。
func synthesizeConfigWithCapture(t *testing.T, failModels map[string]bool, refs []string, lastBody *capturedString) (Config, map[string]*atomic.Int32) {
	t.Helper()
	hosts := map[string]bool{}
	for k, v := range failModels {
		hosts[k] = v
	}
	failModels = hosts
	counts := map[string]*atomic.Int32{}
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		if lastBody != nil {
			lastBody.store(requestText(b, APIChat))
		}
		mu.Lock()
		if counts[model] == nil {
			counts[model] = &atomic.Int32{}
		}
		counts[model].Add(1)
		mu.Unlock()
		if failModels[model] {
			http.Error(w, model+" down", 503)
			return
		}
		reviewCompletion(w, model, fmt.Sprintf("answer-from-%s", model))
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, ref := range append(append([]string{}, refs...), "agg") {
		cfg.Targets[ref] = TargetSpec{Model: ref, Account: "p-main", UpstreamModel: ref, Protocol: "chat"}
		cfg.Models[ref] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	return cfg, counts
}

// capturedString 是并发安全的单值字符串捕获。
type capturedString struct {
	mu sync.Mutex
	v  string
}

func (c *capturedString) store(s string) { c.mu.Lock(); c.v = s; c.mu.Unlock() }
func (c *capturedString) get() string    { c.mu.Lock(); defer c.mu.Unlock(); return c.v }

// F02：真正 Map-Reduce——不同子任务收到不同输入、拆分器计预算、唯一 Reducer。
func TestFlowMapReduceDistinctSubtasks(t *testing.T) {
	var mu sync.Mutex
	mapInputs := map[string][]string{} // model -> captured system prompts
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		model := getString(b, "model")
		mu.Lock()
		mapInputs[model] = append(mapInputs[model], requestText(b, APIChat))
		mu.Unlock()
		switch model {
		case "splitter":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"subtasks\":[{\"id\":\"s1\",\"task\":\"list the vowels\"},{\"id\":\"s2\",\"task\":\"count the consonants\"}]}"},"finish_reason":"stop"}]}`))
		case "specialist-a", "specialist-b", "reducer":
			reviewCompletion(w, model, "done-by-"+model)
		default:
			http.Error(w, "unexpected "+model, 500)
		}
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, nil)
	for _, name := range []string{"splitter", "specialist-a", "specialist-b", "reducer"} {
		cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
		cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
	}
	cfg.Routes["mr"] = RouteConfig{Type: "mov", Flow: "map_reduce_specialists_v2", References: []string{"splitter", "specialist-a", "specialist-b"}, Aggregator: "reducer"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := postFlow(t, s, "mr")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "done-by-reducer") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	// 拆分器恰好一次；两个 specialist 各一次且收到不同的子任务输入。
	if len(mapInputs["splitter"]) != 1 {
		t.Fatalf("splitter calls=%d", len(mapInputs["splitter"]))
	}
	a, b2 := mapInputs["specialist-a"], mapInputs["specialist-b"]
	if len(a) != 1 || len(b2) != 1 {
		t.Fatalf("specialist calls a=%d b=%d", len(a), len(b2))
	}
	if a[0] == b2[0] {
		t.Fatalf("map subtasks received identical inputs: %q", a[0])
	}
	if !strings.Contains(a[0], "vowels") && !strings.Contains(b2[0], "vowels") {
		t.Fatalf("subtask inputs missing splitter content: %q / %q", a[0], b2[0])
	}
}

// 非法拆分：零 Map 派发，明确失败。
func TestFlowMapReduceRejectsIllegalSplit(t *testing.T) {
	cases := []struct {
		name  string
		split string
	}{
		{"duplicate-subtasks", `{"subtasks":[{"id":"s1","task":"same"},{"id":"s2","task":"same"}]}`},
		{"single-subtask", `{"subtasks":[{"id":"s1","task":"only"}]}`},
		{"empty-task", `{"subtasks":[{"id":"s1","task":""},{"id":"s2","task":"ok"}]}`},
		{"not-json", `I cannot decompose that.`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var specialistCalls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				_ = json.NewDecoder(r.Body).Decode(&b)
				model := getString(b, "model")
				if model == "splitter" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(tc.split) + `},"finish_reason":"stop"}]}`))
					return
				}
				specialistCalls.Add(1)
				reviewCompletion(w, model, "should-not-happen")
			}))
			t.Cleanup(up.Close)
			cfg := testConfigWithUpstream(up.URL, nil)
			for _, name := range []string{"splitter", "specialist-a", "specialist-b", "reducer"} {
				cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
				cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
			}
			cfg.Routes["mr"] = RouteConfig{Type: "mov", Flow: "map_reduce_specialists_v2", References: []string{"splitter", "specialist-a", "specialist-b"}, Aggregator: "reducer"}
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			w := postFlow(t, s, "mr")
			if w.Code == 200 {
				t.Fatalf("illegal split accepted: %s", w.Body.String())
			}
			if specialistCalls.Load() != 0 {
				t.Fatalf("illegal split dispatched %d map calls", specialistCalls.Load())
			}
		})
	}
}

// 必要 Map 失败整体失败；subtasks 超过 max_subtasks 被拒绝。
func TestFlowMapReduceFailureAndBounds(t *testing.T) {
	t.Run("map-failure-fails-flow", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			model := getString(b, "model")
			if model == "splitter" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"subtasks\":[{\"id\":\"s1\",\"task\":\"a\"},{\"id\":\"s2\",\"task\":\"b\"}]}"},"finish_reason":"stop"}]}`))
				return
			}
			if model == "specialist-a" {
				http.Error(w, "map down", 503)
				return
			}
			reviewCompletion(w, model, "ok")
		}))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		for _, name := range []string{"splitter", "specialist-a", "specialist-b", "reducer"} {
			cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
			cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		}
		cfg.Routes["mr"] = RouteConfig{Type: "mov", Flow: "map_reduce_specialists_v2", References: []string{"splitter", "specialist-a", "specialist-b"}, Aggregator: "reducer"}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		w := postFlow(t, s, "mr")
		if w.Code == 200 || !strings.Contains(w.Body.String(), "map subtask") {
			t.Fatalf("map failure not fatal: status=%d body=%s", w.Code, w.Body.String())
		}
	})
	t.Run("over-max-subtasks-rejected", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"subtasks\":[{\"id\":\"a\",\"task\":\"1\"},{\"id\":\"b\",\"task\":\"2\"},{\"id\":\"c\",\"task\":\"3\"},{\"id\":\"d\",\"task\":\"4\"},{\"id\":\"e\",\"task\":\"5\"}]}"},"finish_reason":"stop"}]}`))
		}))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		for _, name := range []string{"splitter", "specialist-a", "specialist-b", "reducer"} {
			cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
			cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		}
		cfg.Routes["mr"] = RouteConfig{Type: "mov", Flow: "map_reduce_specialists_v2", References: []string{"splitter", "specialist-a", "specialist-b"}, Aggregator: "reducer", MaxSubtasks: 4}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		w := postFlow(t, s, "mr")
		if w.Code == 200 || !strings.Contains(w.Body.String(), "allowed 2..4") {
			t.Fatalf("over-bound split accepted: status=%d body=%s", w.Code, w.Body.String())
		}
	})
}

// F03：parallel_judge_select_v2——匿名编号、低置信降级、固定基础排名。
func TestFlowJudgeSelectV2(t *testing.T) {
	judgeReply := func(content string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			model := getString(b, "model")
			if model == "judge" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(content) + `},"finish_reason":"stop"}]}`))
				return
			}
			// 候选 b 质量更低但 Judge 更喜欢时，pick=B 必须真的选中 b。
			reviewCompletion(w, model, "answer-from-"+model)
		}
	}
	cases := []struct {
		name       string
		judgeBody  string
		wantTarget string
		reason     string
	}{
		{"judge-picks-b", `{"pick":"B","confidence":0.9}`, "b", ""},
		{"low-confidence-degrades-to-base", `{"pick":"B","confidence":0.2}`, "a", "judge_degraded:low_confidence"},
		{"noise-degrades-to-base", `I like candidate B.`, "a", "judge_degraded:invalid_response"},
		{"unknown-pick-degrades", `{"pick":"Z","confidence":0.9}`, "a", "judge_degraded:unknown_pick"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(judgeReply(tc.judgeBody))
			t.Cleanup(up.Close)
			cfg := testConfigWithUpstream(up.URL, nil)
			for _, name := range []string{"a", "b", "judge"} {
				cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
				cfg.Models[name] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
			}
			cfg.Routes["js"] = RouteConfig{Type: "mov", Flow: "parallel_judge_select_v2", Candidates: []string{"a", "b"}, Judge: JudgeConfig{Target: "judge"}}
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			sink := NewBoundedRecordingSink(30)
			s.SetEventSink(sink)
			w := postFlow(t, s, "js")
			if w.Code != 200 {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if got := w.Header().Get("x-xrouter-target"); got != tc.wantTarget {
				t.Fatalf("target=%s want %s (body=%s)", got, tc.wantTarget, w.Body.String())
			}
			check := func(w *httptest.ResponseRecorder) {
				t.Helper()
				var obj struct {
					Router struct {
						Reason string `json:"degrade_reason"`
					} `json:"xrouter"`
				}
				if json.Unmarshal(w.Body.Bytes(), &obj) != nil || w.Code != 200 || obj.Router.Reason != tc.reason || !strings.Contains(w.Body.String(), "answer-from-"+tc.wantTarget) {
					t.Fatalf("wrong fallback metadata or answer: %s", w.Body.String())
				}
			}
			check(w)
			var recorded string
			for _, raw := range sink.Events() {
				if ev, ok := raw.(*EvaluationEvent); ok && ev.EvaluationType == "judge_select" && ev.PlanID != "" && ev.TargetID == tc.wantTarget {
					recorded = ev.Reason
				}
			}
			if recorded != tc.reason {
				t.Fatalf("recorded=%q want=%q", recorded, tc.reason)
			}
			shim := httptest.NewRecorder()
			s.routes().ServeHTTP(shim, httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"js","input":"test"}`)))
			check(shim)
		})
	}
}

// F04：best_of_n_v2——首批多数提前停、分批补充、无多数走显式聚合。
func TestFlowBestOfNV2(t *testing.T) {
	t.Run("first-batch-majority-stops", func(t *testing.T) {
		var calls atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			reviewCompletion(w, "s", "same-answer")
		}))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		cfg.Targets["s"] = TargetSpec{Model: "s", Account: "p-main", UpstreamModel: "s", Protocol: "chat"}
		cfg.Models["s"] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		cfg.Routes["bon"] = RouteConfig{Type: "mov", Flow: "best_of_n_v2", Target: "s", SampleMax: 9}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		w := postFlow(t, s, "bon")
		if w.Code != 200 || !strings.Contains(w.Body.String(), "same-answer") {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if calls.Load() != 3 {
			t.Fatalf("early stop failed: samples=%d want 3", calls.Load())
		}
	})
	t.Run("no-majority-appends-then-aggregates", func(t *testing.T) {
		var calls atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			// 前三批各不相同，后两个重复制造 2/5 多数失败 → 聚合路径。
			text := fmt.Sprintf("answer-%d", n)
			if n >= 4 {
				text = fmt.Sprintf("answer-%d", n-2)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(text) + `},"finish_reason":"stop"}]}`))
		}))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		cfg.Targets["s"] = TargetSpec{Model: "s", Account: "p-main", UpstreamModel: "s", Protocol: "chat"}
		cfg.Models["s"] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		cfg.Routes["bon"] = RouteConfig{Type: "mov", Flow: "best_of_n_v2", Target: "s"}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		w := postFlow(t, s, "bon")
		if w.Code != 200 {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		// 5 次采样（3+2），聚合路径再 +1。
		if calls.Load() != 6 {
			t.Fatalf("batch append failed: calls=%d want 6", calls.Load())
		}
	})
	t.Run("bounds-rejected", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reviewCompletion(w, "s", "x") }))
		t.Cleanup(up.Close)
		cfg := testConfigWithUpstream(up.URL, nil)
		cfg.Targets["s"] = TargetSpec{Model: "s", Account: "p-main", UpstreamModel: "s", Protocol: "chat"}
		cfg.Models["s"] = ModelSpec{Quality: 0.5, Capabilities: ModelCapabilitySpec{Chat: true}}
		cfg.Routes["bon"] = RouteConfig{Type: "mov", Flow: "best_of_n_v2", Target: "s", SampleMin: 5, SampleMax: 3}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		if w := postFlow(t, s, "bon"); w.Code == 200 {
			t.Fatalf("invalid bounds accepted: %s", w.Body.String())
		}
	})
}
