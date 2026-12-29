package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func boundaryPostResponses(t *testing.T, s *Server, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reviewJSON(t, body))))
	return w
}

func TestRequestBoundaryResponsesPreservesPrimary(t *testing.T) {
	for _, routeKind := range []string{"direct_alias", "smart_router"} {
		t.Run(routeKind, func(t *testing.T) {
			var primaryCalls, fallbackCalls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				_ = json.NewDecoder(r.Body).Decode(&b)
				if getString(b, "model") == "primary" {
					primaryCalls.Add(1)
					reviewCompletion(w, "primary", "primary answer")
					return
				}
				fallbackCalls.Add(1)
				writeJSON(w, 200, map[string]any{"id": "resp_audit", "object": "response", "status": "completed", "output": []any{}, "model": "fallback"})
			}))
			defer up.Close()
			c := testConfigWithUpstream(up.URL, map[string]string{"primary": "primary", "fallback": "fallback"})
			fallback := c.Targets["fallback"]
			fallback.Protocol = "responses"
			c.Targets["fallback"] = fallback
			c.Routes["route"] = RouteConfig{Kind: routeKind, Target: "primary", Candidates: []string{"primary"}, Fallbacks: []string{"fallback"}, MultiModel: "never"}
			s := NewServer(c)
			body := map[string]any{"model": "route", "input": "hello"}
			plan, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "route", APIKind: APIResponses, Body: body})
			if plan.Err != nil || plan.Decision.SelectedTarget != "primary" {
				t.Fatalf("fixture not routed to primary: %+v", plan)
			}
			w := boundaryPostResponses(t, s, body)
			if w.Code != 200 || w.Header().Get("x-xrouter-target") != "primary" || primaryCalls.Load() != 1 || fallbackCalls.Load() != 0 {
				t.Fatalf("plan=primary actual=%s status=%d primary_calls=%d fallback_calls=%d", w.Header().Get("x-xrouter-target"), w.Code, primaryCalls.Load(), fallbackCalls.Load())
			}
		})
	}
}

func TestRequestBoundaryBodyKeyOverrideReachesJudge(t *testing.T) {
	for _, source := range []string{"header", "body"} {
		t.Run(source, func(t *testing.T) {
			var judgeCalls, answerCalls atomic.Int32
			var judgeUsedCaller, answerUsedCaller atomic.Bool
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				_ = json.NewDecoder(r.Body).Decode(&b)
				usingCaller := r.Header.Get("Authorization") == "Bearer audit-only-synthetic-key"
				if getString(b, "model") == "judge" {
					judgeCalls.Add(1)
					judgeUsedCaller.Store(usingCaller)
					reviewCompletion(w, "judge", `{"target":"answer","confidence":1}`)
					return
				}
				answerCalls.Add(1)
				answerUsedCaller.Store(usingCaller)
				reviewCompletion(w, "answer", "answer")
			}))
			defer up.Close()
			c := testConfigWithUpstream(up.URL, map[string]string{"answer": "answer", "answer2": "answer2", "judge": "judge"})
			c.RequestOverrides.Enabled = true
			c.RequestOverrides.AllowProviderKeyOverride = true
			c.Routes["auto"] = RouteConfig{Kind: "smart_router", Candidates: []string{"answer", "answer2"}, Judge: JudgeConfig{Enabled: true, Target: "judge", MarginThreshold: judgeAlwaysFire(), ComplexityThreshold: judgeZeroThreshold()}}
			s := NewServer(c)
			body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
			if source == "body" {
				body["xrouter"] = map[string]any{"provider_api_keys": map[string]any{"p": "audit-only-synthetic-key"}}
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reviewJSON(t, body)))
			if source == "header" {
				r.Header.Set("x-xrouter-provider-key-p", "audit-only-synthetic-key")
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != 200 || judgeCalls.Load() != 1 || answerCalls.Load() != 1 || !judgeUsedCaller.Load() || !answerUsedCaller.Load() {
				t.Fatalf("status=%d judge_calls=%d answer_calls=%d judge_used_caller_key=%t answer_used_caller_key=%t", w.Code, judgeCalls.Load(), answerCalls.Load(), judgeUsedCaller.Load(), answerUsedCaller.Load())
			}
		})
	}
}

func TestRequestBoundaryJudgeDisableHeader(t *testing.T) {
	for _, source := range []string{"body", "header"} {
		t.Run(source, func(t *testing.T) {
			var judgeCalls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				_ = json.NewDecoder(r.Body).Decode(&b)
				if getString(b, "model") == "judge" {
					judgeCalls.Add(1)
					reviewCompletion(w, "judge", `{"target":"answer","confidence":1}`)
					return
				}
				reviewCompletion(w, "answer", "answer")
			}))
			defer up.Close()
			c := testConfigWithUpstream(up.URL, map[string]string{"answer": "answer", "answer2": "answer2", "judge": "judge"})
			c.RequestOverrides.Enabled = true
			c.Routes["auto"] = RouteConfig{Kind: "smart_router", Candidates: []string{"answer", "answer2"}, Judge: JudgeConfig{Enabled: true, Target: "judge", MarginThreshold: judgeAlwaysFire(), ComplexityThreshold: judgeZeroThreshold()}}
			s := NewServer(c)
			body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
			if source == "body" {
				body["xrouter"] = map[string]any{"judge_enabled": false}
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reviewJSON(t, body)))
			if source == "header" {
				r.Header.Set("x-xrouter-judge-enabled", "false")
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != 200 || judgeCalls.Load() != 0 {
				t.Fatalf("status=%d judge_calls=%d; disabling probe must produce zero judge calls", w.Code, judgeCalls.Load())
			}
		})
	}
}

func TestRequestBoundaryResponsesRefusalSurvives(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"id": "chatcmpl_audit", "object": "chat.completion", "model": "answer", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": nil, "refusal": "audit refusal text"}, "finish_reason": "stop"}}})
	}))
	defer up.Close()
	s := NewServer(testConfigWithUpstream(up.URL, map[string]string{"answer": "answer"}))
	w := boundaryPostResponses(t, s, map[string]any{"model": "answer", "input": "hello"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "audit refusal text") {
		var obj map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &obj)
		t.Fatalf("refusal dropped: status=%d response_status=%v output_text=%q output=%v", w.Code, obj["status"], obj["output_text"], obj["output"])
	}
	var response struct {
		Output []struct {
			Content []struct {
				Type, Refusal string
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Output) != 1 || len(response.Output[0].Content) != 1 || response.Output[0].Content[0].Type != "refusal" || response.Output[0].Content[0].Refusal != "audit refusal text" {
		t.Fatalf("refusal must be a Responses refusal item: %+v", response)
	}
}

func TestRequestBoundaryMixedProtocolFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name       string
		protocols  []string
		statuses   []int
		extra      map[string]any
		wantStatus int
		wantCalls  []int
	}{
		{"alternating", []string{"chat", "responses", "chat", "responses"}, []int{503, 503, 200, 200}, nil, 200, []int{0, 1, 2}},
		{"shim-400-stops", []string{"chat", "responses"}, []int{400, 200}, nil, 400, []int{0}},
		{"native-400-stops", []string{"responses", "chat"}, []int{400, 200}, nil, 400, []int{0}},
		{"native-429-shim", []string{"responses", "chat"}, []int{429, 200}, nil, 200, []int{0, 1}},
		{"last-failure", []string{"chat", "responses"}, []int{503, 429}, nil, 429, []int{0, 1}},
		{"state-native-only", []string{"chat", "responses", "chat"}, []int{200, 503, 200}, map[string]any{"previous_response_id": "resp_test"}, 503, []int{1}},
		{"hosted-native-only", []string{"chat", "responses"}, []int{200, 200}, map[string]any{"store": true}, 200, []int{1}},
		{"stream-retry", []string{"chat", "responses", "chat", "responses"}, []int{200, 503, 200, 200}, map[string]any{"stream": true}, 200, []int{1, 3}},
		{"stream-committed", []string{"responses", "responses"}, []int{200, 200}, map[string]any{"stream": true}, 200, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan string, len(tc.protocols))
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					t.Error(err)
					return
				}
				model := getString(b, "model")
				calls <- model + ":" + r.URL.Path
				var index int
				if _, err := fmt.Sscanf(model, "target-%d", &index); err != nil || index >= len(tc.statuses) {
					t.Error("unexpected target")
					return
				}
				if tc.statuses[index] != 200 {
					writeJSON(w, tc.statuses[index], map[string]any{"error": "failure-" + model})
					return
				}
				if getBool(b, "stream") {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("data: [DONE]\n\n"))
				} else if r.URL.Path == "/chat/completions" {
					reviewCompletion(w, model, "ok")
				} else {
					writeJSON(w, 200, map[string]any{"object": "response", "output_text": "ok", "model": model})
				}
			}))
			defer up.Close()
			models := map[string]string{}
			names := make([]string, len(tc.protocols))
			for i := range names {
				names[i] = fmt.Sprintf("target-%d", i)
				models[names[i]] = names[i]
			}
			c := testConfigWithUpstream(up.URL, models)
			for i, name := range names {
				target := c.Targets[name]
				target.Protocol = tc.protocols[i]
				c.Targets[name] = target
			}
			c.Routes["route"] = RouteConfig{Kind: "direct_alias", Target: names[0], Fallbacks: names[1:]}
			s := NewServer(c)
			body := cloneTopLevelJSONMap(tc.extra)
			body["model"], body["input"] = "route", "hello"
			w := boundaryPostResponses(t, s, body)
			actual := []string{}
			for len(calls) > 0 {
				actual = append(actual, <-calls)
			}
			want := []string{}
			for _, i := range tc.wantCalls {
				path := "/responses"
				if tc.protocols[i] == "chat" {
					path = "/chat/completions"
				}
				want = append(want, names[i]+":"+path)
			}
			if w.Code != tc.wantStatus || !reflect.DeepEqual(actual, want) {
				t.Fatalf("status=%d want=%d calls=%v want=%v", w.Code, tc.wantStatus, actual, want)
			}
			if tc.wantStatus >= 400 && !strings.Contains(w.Body.String(), "failure-"+names[tc.wantCalls[len(tc.wantCalls)-1]]) {
				t.Fatal("last upstream error body was not preserved")
			}
			stats := s.scheduler.Stats()
			if stats["acquired"] != int64(len(want)) || stats["active_leases"] != 0 || stats["active_requests"] != 0 {
				t.Fatalf("attempt accounting mismatch: %v", stats)
			}
		})
	}
}

func TestRequestBoundaryDerivedKeyScope(t *testing.T) {
	for _, flow := range []string{"router-judge", "mov-judge", "listener"} {
		for _, source := range []string{"header", "body"} {
			for _, scope := range []string{"allowed", "overrides-disabled", "keys-disabled", "other-provider"} {
				t.Run(flow+"/"+source+"/"+scope, func(t *testing.T) {
					allowed := scope != "overrides-disabled" && scope != "keys-disabled"
					calls := make(chan string, 32)
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var b map[string]any
						if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
							t.Error(err)
							return
						}
						model := getString(b, "model")
						calls <- model
						expected := "test-key"
						if allowed {
							expected = "audit-only-synthetic-key"
						}
						if model == "aux" && scope == "other-provider" {
							expected = "other-server-key"
						}
						if r.Header.Get("Authorization") != "Bearer "+expected {
							t.Errorf("%s used the wrong credential source", model)
						}
						payload := compactJSON(b)
						if strings.Contains(payload, "audit-only-synthetic-key") || b[internalProviderAPIKeysKey] != nil || b["xrouter"] != nil {
							t.Error("credential/control data leaked into upstream body")
						}
						text := "answer"
						if model == "aux" {
							text = `{"target":"answer","confidence":1}`
						}
						reviewCompletion(w, model, text)
					}))
					defer up.Close()
					c := testConfigWithUpstream(up.URL, map[string]string{"answer": "answer", "answer2": "answer2", "aux": "aux"})
					c.RequestOverrides.Enabled = scope != "overrides-disabled"
					c.RequestOverrides.AllowProviderKeyOverride = scope != "keys-disabled"
					if scope == "other-provider" {
						c.Providers["q"] = c.Providers["p"]
						a := c.Accounts["p-main"]
						a.Provider, a.Credential.Value = "q", "other-server-key"
						c.Accounts["q-main"] = a
						target := c.Targets["aux"]
						target.Account = "q-main"
						c.Targets["aux"] = target
					}
					switch flow {
					case "router-judge":
						zero := 0.0
						c.Routes["route"] = RouteConfig{Kind: "smart_router", Candidates: []string{"answer", "answer2"}, Judge: JudgeConfig{Enabled: true, Target: "aux", MarginThreshold: judgeAlwaysFire(), ComplexityThreshold: &zero}}
						c.Targets["answer2"] = TargetSpec{Model: "answer2", Account: "p-main", UpstreamModel: "answer2", Protocol: "chat"}
						c.Models["answer2"] = ModelSpec{Quality: 0.4, Capabilities: ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, Vision: true, JSON: true}}
					case "mov-judge":
						c.Routes["route"] = RouteConfig{Kind: "mov", Flow: "parallel_judge_select_v1", References: []string{"answer"}, Judge: JudgeConfig{Target: "aux"}}
					case "listener":
						c.Routes["route"] = RouteConfig{Kind: "direct_alias", Target: "answer", SerialListeners: []ListenerConfig{{Target: "aux", Mode: "serial", SampleRate: 1}}}
					}
					s := NewServer(c)
					body := map[string]any{"model": "route", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
					if source == "body" {
						body["xrouter"] = map[string]any{"provider_api_keys": map[string]any{"p": "audit-only-synthetic-key"}}
					}
					r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reviewJSON(t, body)))
					if source == "header" {
						r.Header.Set("x-xrouter-provider-key-p", "audit-only-synthetic-key")
					}
					w := httptest.NewRecorder()
					s.routes().ServeHTTP(w, r)
					if w.Code != 200 || len(calls) != 2 {
						t.Fatalf("status=%d upstream calls=%d want=2", w.Code, len(calls))
					}
				})
			}
		}
	}
}

func TestRequestBoundaryJudgeControlPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		header  string
		body    any
		want    *bool
	}{
		{"absent", true, "", nil, nil},
		{"header-enables", true, "true", nil, boolPtr(true)},
		{"header-disables", true, "false", nil, boolPtr(false)},
		{"body-false-wins", true, "true", false, boolPtr(false)},
		{"body-true-wins", true, "false", true, boolPtr(true)},
		{"disabled-gate", false, "true", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{cfg: Config{RequestOverrides: RequestOverrideConfig{Enabled: tc.enabled}}}
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			r.Header.Set("x-xrouter-judge-enabled", tc.header)
			body := map[string]any{}
			if tc.body != nil {
				body["xrouter"] = map[string]any{"judge_enabled": tc.body}
			}
			controls, err := s.controlsFromRequest(r, body)
			if err != nil || !reflect.DeepEqual(controls.JudgeEnabled, tc.want) {
				t.Fatalf("judge enabled=%v want=%v err=%v", controls.JudgeEnabled, tc.want, err)
			}
		})
	}
}

func TestRequestBoundaryRefusalPreservesOtherOutput(t *testing.T) {
	raw := []byte(`{"model":"m","choices":[{"message":{"role":"assistant","content":"partial text","refusal":"refusal text","tool_calls":[{"id":"call_test","type":"function","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"content_filter"}]}`)
	wrapped, err := chatCompletionToResponse(raw, map[string]any{"parallel_tool_calls": false}, "m", "route", "target")
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(wrapped, &obj); err != nil {
		t.Fatal(err)
	}
	if obj["status"] != "incomplete" || obj["output_text"] != "partial text" || obj["parallel_tool_calls"] != false {
		t.Fatalf("other response semantics changed: %s", wrapped)
	}
	output, ok := obj["output"].([]any)
	if !ok || len(output) != 2 {
		t.Fatalf("message or tool output lost: %s", wrapped)
	}
	message := output[0].(map[string]any)
	content := message["content"].([]any)
	if len(content) != 2 || content[0].(map[string]any)["type"] != "output_text" || content[1].(map[string]any)["type"] != "refusal" || content[1].(map[string]any)["refusal"] != "refusal text" {
		t.Fatalf("text/refusal content changed: %s", wrapped)
	}
	if call := output[1].(map[string]any); call["type"] != "function_call" || call["call_id"] != "call_test" {
		t.Fatalf("tool call changed: %s", wrapped)
	}
}

// judgeAlwaysFire 返回恒满足的 margin 阈值，供必须触发 Judge 的测试使用。
func judgeAlwaysFire() *float64 {
	v := 1.0
	return &v
}

// judgeZeroThreshold 显式 0 复杂度阈值：任何请求都满足。
func judgeZeroThreshold() *float64 {
	v := 0.0
	return &v
}
