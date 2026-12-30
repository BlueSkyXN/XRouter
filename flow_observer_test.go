package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamActorOwnsToolsAndObserverIsPosthoc(t *testing.T) {
	for _, kind := range []APIKind{APIChat, APIResponses} {
		t.Run(string(kind), func(t *testing.T) {
			var actorHits, observerHits atomic.Int32
			actorStream := "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"private-answer\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"id\":\"private-call\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"private-args\"}}]}}]}\n\n" + streamChatEnd
			if kind == APIResponses {
				actorStream = streamResponseStart + "data: {\"type\":\"response.output_text.delta\",\"delta\":\"private-answer\"}\n\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"call_id\":\"private-call\",\"arguments\":\"private-args\"}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
			}
			release := make(chan struct{})
			observerStarted := make(chan struct{}, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				if getString(b, "model") == "actor" {
					actorHits.Add(1)
					if b["tools"] == nil || !getBool(b, "stream") || (kind == APIResponses && (b["previous_response_id"] != "prior" || r.URL.Path != "/responses")) {
						t.Error("actor lost native request")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, actorStream)
					return
				}
				observerHits.Add(1)
				if actorHits.Load() != 1 || r.URL.Path != "/chat/completions" || getBool(b, "stream") || b["stream_options"] != nil || b["tools"] != nil || b["tool_choice"] != nil || b["parallel_tool_calls"] != nil || b["functions"] != nil || b["function_call"] != nil || b["plugins"] != nil || b["previous_response_id"] != nil || b["conversation"] != nil {
					t.Error("observer has actor powers or wrong protocol", b)
				}
				raw := compactJSON(b)
				if !strings.Contains(raw, "private-answer") || !strings.Contains(raw, "private-question") || strings.Contains(raw, "private-args") || strings.Contains(raw, "private-call") || strings.Contains(raw, "extra-tool") {
					t.Error("wrong observer context", raw)
				}
				select {
				case observerStarted <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-time.After(2 * time.Second):
					t.Error("main response waited for observer")
				}
				reviewCompletion(w, "observer", "private-observer")
			}))
			defer upstream.Close()
			cfg := flowStreamConfig(upstream.URL, RouteConfig{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "actor", Fallbacks: []string{"observer"}, ShadowTargets: []string{"actor", "observer", "observer"}}, map[string]APIKind{"actor": kind, "observer": APIChat})
			observer := cfg.Targets["observer"]
			observer.ExtraBody = map[string]any{"tools": []any{"extra-tool"}, "functions": []any{"extra-tool"}, "tool_choice": "required", "plugins": []any{"extra-tool"}, "extra_body": map[string]any{"tools": []any{"extra-tool"}}}
			cfg.Targets["observer"] = observer
			s := NewServer(cfg)
			attachFlowJournal(t, s)
			sink := NewBoundedRecordingSink(30)
			s.SetEventSink(sink)
			fields := map[string]any{"tools": []any{map[string]any{"type": "function", "name": "lookup"}}, "tool_choice": "required", "parallel_tool_calls": true, "stream_options": map[string]any{"include_usage": true}}
			if kind == APIResponses {
				fields["input"] = "private-question"
				fields["previous_response_id"] = "prior"
			} else {
				fields["messages"] = []any{map[string]any{"role": "user", "content": "private-question"}}
				fields["functions"] = []any{map[string]any{"name": "legacy"}}
			}
			w := flowStreamRequest(t, s, kind, fields)
			close(release)
			if w.Code != 200 || w.Header().Get("x-xrouter-target") != "actor" || w.Body.String() != actorStream || actorHits.Load() != 1 {
				t.Fatalf("actor response changed: status=%d hits=%d body=%s", w.Code, actorHits.Load(), w.Body.String())
			}
			select {
			case <-observerStarted:
			case <-time.After(time.Second):
				t.Fatal("observer did not run")
			}
			reviewWait(t, func() bool { return s.scheduler.Stats()["active_requests"] == 0 })
			if observerHits.Load() != 1 {
				t.Fatal("observer ran more than once")
			}
			page, err := s.journal.Read(0, 20)
			if err != nil || len(page.Records) != 4 {
				t.Fatalf("journal=%v err=%v", page, err)
			}
			primary, shadow := page.Records[1], page.Records[3]
			if primary.NodeID != "primary" || shadow.WorkClass != WorkClassBackground || shadow.NodeID != "shadow_0" || shadow.PlanID != primary.PlanID || shadow.TotalTokens == nil || *shadow.TotalTokens != 5 {
				t.Fatal(primary, shadow)
			}
			events := sink.Events()
			evaluations := 0
			for _, event := range events {
				if e, ok := event.(*EvaluationEvent); ok {
					evaluations++
					if e.EvaluationType != "observer" || e.Reason != "completed" || e.Passed != nil || e.PlanID != primary.PlanID || e.Metadata["primary_result_id"] != primary.AttemptID || e.Metadata["result_id"] != shadow.AttemptID || e.Metadata["usage_state"] != "known" || e.Metadata["total_tokens"] != int64(5) {
						t.Errorf("incorrect evaluation %+v", e)
					}
				}
			}
			if evaluations != 1 {
				t.Fatalf("evaluations=%d", evaluations)
			}
			for _, v := range []any{page, events} {
				raw, _ := json.Marshal(v)
				if strings.Contains(string(raw), "private-") {
					t.Fatal("content leaked into telemetry")
				}
			}
		})
	}
}

func TestStreamShadowManagedBudgetAndFailure(t *testing.T) {
	route := RouteConfig{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "primary", ShadowTargets: []string{"one", "two", "one", "primary"}}
	for _, total := range []int{1, 3} {
		t.Run(fmt.Sprintf("total=%d", total), func(t *testing.T) {
			s, calls := managedStreamFixture(t, route, map[string]APIKind{"primary": APIChat, "one": APIChat, "two": APIChat}, ServiceSpec{MaxCalls: total, MaxBackgroundCalls: 1}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				if getString(b, "model") == "primary" {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, streamChatStart+streamChatEnd)
				} else {
					http.Error(w, "private-observer-failure", 503)
				}
			}))
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "flow", "messages": []any{}, "stream": true}, nil))
			reviewWait(t, func() bool { return s.scheduler.Stats()["active_requests"] == 0 })
			if w.Code != 200 || w.Body.String() != streamChatStart+streamChatEnd || calls.Load() != int32(min(total, 2)) {
				t.Fatalf("main result or cap changed %d %d %s", w.Code, calls.Load(), w.Body.String())
			}
			page, _ := s.journal.Read(0, 20)
			if len(page.Records) != 2*min(total, 2) {
				t.Fatal("wrong journal count")
			}
			if total == 3 && (page.Records[3].Phase != "failed" || page.Records[3].UsageState != "unknown") {
				t.Fatal("failed observer incorrectly accounted")
			}
		})
	}
}

func TestStreamActorMultilineFailureStopsObserver(t *testing.T) {
	for _, tc := range []struct {
		kind         APIKind
		wire, status string
	}{
		{APIChat, streamChatStart + "data: {\r\n: keepalive\r\ndata: \"error\":{\"message\":\"late\"},\r\ndata: \"usage\":{\"prompt_tokens\":2,\"completion_tokens\":3}}\r\n\r\n", ""},
		{APIResponses, streamResponseStart + "event: response.failed\ndata: {\"type\":\"response.failed\",\ndata: \"response\":{\"status\":\"failed\",\ndata: \"usage\":{\"input_tokens\":2,\"output_tokens\":3}}}\n\n", "failed"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			route := RouteConfig{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "actor", ShadowTargets: []string{"observer"}}
			s, calls := managedStreamFixture(t, route, map[string]APIKind{"actor": tc.kind, "observer": tc.kind}, ServiceSpec{MaxCalls: 2}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.wire)
			}))
			path := "/v1/chat/completions"
			body := map[string]any{"model": "flow", "stream": true, "messages": []any{}}
			if tc.kind == APIResponses {
				path = "/v1/responses"
				delete(body, "messages")
				body["input"] = "question"
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, signedManagedRequest(t, s, path, body, nil))
			reviewWait(t, func() bool { return s.scheduler.Stats()["active_requests"] == 0 })
			page, err := s.journal.Read(0, 20)
			if w.Code != 200 || w.Body.String() != tc.wire || calls.Load() != 1 || err != nil || len(page.Records) != 2 {
				t.Fatalf("status=%d calls=%d records=%d err=%v wire=%q", w.Code, calls.Load(), len(page.Records), err, w.Body.String())
			}
			final := page.Records[1]
			if final.Phase != "completed" || final.ResponseStatus != tc.status || final.TotalTokens == nil || *final.TotalTokens != 5 {
				t.Fatalf("lost generation outcome or usage: %+v", final)
			}
		})
	}
}

func TestActorResponsesSingleOwnerAcrossTurns(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("native=%t", native), func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				n := calls.Add(1)
				if getString(b, "model") != "actor" || getBool(b, "stream") {
					t.Error("unexpected owner", b)
				}
				if native {
					if r.URL.Path != "/responses" || (n == 2 && getString(b, "previous_response_id") != "resp-1") {
						t.Error("native state was lost")
					}
					io.WriteString(w, `{"id":"resp-1","status":"completed","output":[{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}]}`)
				} else {
					if r.URL.Path != "/chat/completions" || (n == 2 && !strings.Contains(compactJSON(b["messages"]), "call-1")) {
						t.Error("shim lost tool history")
					}
					io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"call-1","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
				}
			}))
			defer up.Close()
			protocol := APIChat
			if native {
				protocol = APIResponses
			}
			s := NewServer(flowStreamConfig(up.URL, RouteConfig{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "actor", Fallbacks: []string{"other"}}, map[string]APIKind{"actor": protocol, "other": APIResponses}))
			for i := 0; i < 2; i++ {
				fields := map[string]any{"stream": false, "tools": []any{map[string]any{"type": "function", "name": "lookup"}}}
				if i == 1 {
					fields["input"] = []any{map[string]any{"type": "function_call", "name": "lookup", "call_id": "call-1", "arguments": "{}"}, map[string]any{"type": "function_call_output", "call_id": "call-1", "output": "found"}}
					if native {
						fields["previous_response_id"] = "resp-1"
					}
				}
				w := flowStreamRequest(t, s, APIResponses, fields)
				if w.Code != 200 || w.Header().Get("x-xrouter-target") != "actor" || !strings.Contains(w.Body.String(), `"call_id":"call-1"`) || (w.Header().Get("x-xrouter-responses-shim") == "true") == native {
					t.Fatalf("turn=%d status=%d body=%q", i, w.Code, w.Body.String())
				}
			}
			if !native {
				w := flowStreamRequest(t, s, APIResponses, nil)
				if w.Code != 400 {
					t.Fatal("shim streamed a fake response")
				}
			}
			if calls.Load() != 2 {
				t.Fatal("actor ran more than once per turn")
			}
		})
	}
}

func TestStreamingShadowOnceAndNoSampleOnFailure(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed=%t", failed), func(t *testing.T) {
			var calls atomic.Int32
			wire := streamChatStart + streamChatEnd
			if failed {
				wire = streamChatStart + "data: {\"error\":{\"message\":\"late failure\"}}\n\n"
			}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				calls.Add(1)
				if getString(b, "model") == "primary" {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, wire)
					return
				}
				if getBool(b, "stream") || b["tools"] != nil || b["stream_options"] != nil || b["functions"] != nil || strings.Contains(compactJSON(b), "first") {
					t.Error("shadow has primary output, tools or stream flags")
				}
				io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ignored"}}]}`)
			}))
			defer up.Close()
			route := RouteConfig{Type: "mov", Flow: "shadow_evaluation_v1", Target: "primary", ShadowTargets: []string{"primary", "candidate", "candidate"}}
			s := NewServer(flowStreamConfig(up.URL, route, map[string]APIKind{"primary": APIChat, "candidate": APIChat}))
			sink := NewBoundedRecordingSink(15)
			s.SetEventSink(sink)
			w := flowStreamRequest(t, s, APIChat, map[string]any{"tools": []any{"tool"}, "functions": []any{"legacy"}, "stream_options": map[string]any{"include_usage": true}})
			reviewWait(t, func() bool { return s.scheduler.Stats()["active_requests"] == 0 })
			evaluations := 0
			for _, e := range sink.Events() {
				if ev, ok := e.(*EvaluationEvent); ok {
					evaluations++
					if ev.EvaluationType != "shadow" || ev.Metadata["usage_state"] != "unknown" || ev.Metadata["total_tokens"] != nil || ev.Passed != nil || ev.Reason != "completed" {
						t.Error("misleading shadow measurement", ev)
					}
				}
			}
			expected := 1
			if failed {
				expected = 0
			}
			if w.Body.String() != wire || evaluations != expected || calls.Load() != int32(1+expected) {
				t.Fatalf("wire=%q evaluation count=%d calls=%d", w.Body.String(), evaluations, calls.Load())
			}
		})
	}
}

func TestObserverExcerptBound(t *testing.T) {
	a := &actorExcerpt{}
	a.addText(strings.Repeat("中", 2000))
	a.addText("should not fit")
	if !a.truncated || a.text.Len() > maxObserverTextBytes || a.text.String() != strings.Repeat("中", maxObserverTextBytes/3) {
		t.Fatalf("bad observer excerpt length=%d", a.text.Len())
	}
}
