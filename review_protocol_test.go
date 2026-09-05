package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestReviewResponsesFunctionHistoryAndSchema(t *testing.T) {
	raw := `{"model":"r","input":[{"role":"user","content":"weather?"},{"type":"function_call","call_id":"call_1","name":"weather","arguments":"{}"},{"type":"function_call","call_id":"call_2","name":"clock","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"sunny"},{"type":"function_call_output","call_id":"call_2","output":"12:00"}],"tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{}},"strict":true}],"tool_choice":{"type":"function","name":"weather"},"text":{"format":{"type":"json_schema","name":"answer","schema":{"type":"object"},"strict":true}},"parallel_tool_calls":false}`
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	chat, err := responsesToChatBody(body)
	if err != nil {
		t.Fatal(err)
	}
	messages := chat["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("tool history lost: %#v", messages)
	}
	calls := messages[1].(map[string]any)["tool_calls"].([]any)
	if len(calls) != 2 || messages[2].(map[string]any)["tool_call_id"] != "call_1" {
		t.Fatal("parallel tool IDs not preserved")
	}
	function := chat["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if function["name"] != "weather" || function["strict"] != true {
		t.Fatal("function schema lost")
	}
	schema := chat["response_format"].(map[string]any)["json_schema"].(map[string]any)
	if schema["name"] != "answer" || schema["strict"] != true {
		t.Fatal("text.format not translated")
	}
	if chat["parallel_tool_calls"] != false {
		t.Fatal("parallel option lost")
	}
}

func TestReviewResponsesRejectsUnrepresentableRequests(t *testing.T) {
	for _, raw := range []string{
		`{"input":"x","previous_response_id":"resp_old"}`,
		`{"input":"x","store":true}`,
		`{"input":"x","background":true}`,
		`{"input":"x","tools":[{"type":"web_search"}]}`,
		`{"input":"x","reasoning":{"summary":"auto"}}`,
		`{"input":[{"role":"user","content":[{"type":"input_file","file_id":"file_a"}]}]}`,
		`{"input":[{"type":"unknown_item","content":"x"}]}`,
		`{"input":[{"type":"function_call_output","call_id":"a","output":[1]}]}`,
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		if _, err := responsesToChatBody(body); err == nil {
			t.Errorf("silently accepted %s", raw)
		}
	}
}

func TestReviewResponsesIncompleteAndOriginalToolCalls(t *testing.T) {
	raw := []byte(`{"model":"m","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{}"}}]},"finish_reason":"length"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`)
	encoded, err := chatCompletionToResponse(raw, map[string]any{"parallel_tool_calls": false}, "m", "r", "t")
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := json.Unmarshal(encoded, &response); err != nil {
		t.Fatal(err)
	}
	if response["status"] != "incomplete" || response["incomplete_details"].(map[string]any)["reason"] != "max_output_tokens" {
		t.Fatalf("false completion: %s", encoded)
	}
	if response["parallel_tool_calls"] != false {
		t.Fatal("parallel option ignored")
	}
	output := response["output"].([]any)[0].(map[string]any)
	if output["type"] != "function_call" || output["call_id"] != "call_1" {
		t.Fatalf("lost function: %#v", output)
	}
	if _, err := chatCompletionToResponse([]byte(`{}`), nil, "m", "r", "t"); err == nil {
		t.Fatal("empty successful response accepted")
	}
}

func TestReviewBestOfNConsensusAndDisagreement(t *testing.T) {
	for _, consensus := range []bool{true, false} {
		name := "disagreement"
		if consensus {
			name = "consensus"
		}
		t.Run(name, func(t *testing.T) {
			var calls, aggregations atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				model := body["model"].(string)
				calls.Add(1)
				text := model
				if consensus && (model == "a" || model == "b") {
					text = "{\"answer\": 42}"
					if model == "b" {
						text = `{ "answer" : 42 }`
					}
				}
				if model == "agg" {
					aggregations.Add(1)
				}
				reviewCompletion(w, model, text)
			}))
			defer upstream.Close()
			c := testConfigWithUpstream(upstream.URL, map[string]string{"a": "a", "b": "b", "c": "c", "agg": "agg"})
			c.Routes["best"] = RouteConfig{Type: "mov", Flow: "best_of_n_self_consistency_v1", References: []string{"a", "b", "c"}, Aggregator: "agg", Parallelism: 3}
			s := NewServer(c)
			w := reviewPost(t, s.routes(), map[string]any{"model": "best", "messages": []any{map[string]any{"role": "user", "content": "x"}}})
			if w.Code != 200 {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			want := int32(4)
			if consensus {
				want = 3
			}
			if calls.Load() != want || aggregations.Load() != want-3 {
				t.Fatalf("calls=%d aggregations=%d", calls.Load(), aggregations.Load())
			}
			var result map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result["usage"].(map[string]any)["total_tokens"] != float64(5) {
				t.Fatal("original completion usage lost")
			}
			if s.scheduler.Stats()["active_leases"] != 0 || s.scheduler.Stats()["active_requests"] != 0 {
				t.Fatal("leaked budget")
			}
		})
	}
}

func TestReviewMoAPartialPolicy(t *testing.T) {
	for _, allow := range []bool{false, true} {
		var aggregations atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			model := body["model"].(string)
			if model == "bad" {
				writeJSON(w, 500, map[string]any{"error": "failure"})
				return
			}
			if model == "agg" {
				aggregations.Add(1)
			}
			reviewCompletion(w, model, "answer")
		}))
		c := testConfigWithUpstream(upstream.URL, map[string]string{"good": "good", "bad": "bad", "agg": "agg"})
		c.Routes["moa"] = RouteConfig{Type: "moa", References: []string{"good", "bad"}, Aggregator: "agg", AllowPartial: allow, Parallelism: 2}
		s := NewServer(c)
		w := reviewPost(t, s.routes(), map[string]any{"model": "moa", "messages": []any{}})
		if allow && (w.Code != 200 || aggregations.Load() != 1) {
			t.Errorf("partial allowed: %d %s", w.Code, w.Body.String())
		}
		if !allow && (w.Code != 502 || aggregations.Load() != 0) {
			t.Errorf("partial disallowed: %d %s", w.Code, w.Body.String())
		}
		upstream.Close()
	}
}

func TestReviewAutoExplicitFallbackActuallyExecutes(t *testing.T) {
	var mu sync.Mutex
	var models []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		model := body["model"].(string)
		mu.Lock()
		models = append(models, model)
		mu.Unlock()
		if model == "a" {
			writeJSON(w, 503, map[string]any{"error": "retry"})
			return
		}
		reviewCompletion(w, model, "ok")
	}))
	defer upstream.Close()
	c := testConfigWithUpstream(upstream.URL, map[string]string{"a": "a", "b": "b"})
	c.Routes["auto"] = RouteConfig{Type: "auto", Candidates: []string{"a"}, Fallbacks: []string{"b"}}
	s := NewServer(c)
	w := reviewPost(t, s.routes(), map[string]any{"model": "auto", "messages": []any{}})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(models, ",") != "a,b" {
		t.Fatalf("configured fallback ignored: %v", models)
	}
}

func TestReviewCredentialsStayPinnedUntilSameConfigRefresh(t *testing.T) {
	var mu sync.Mutex
	var keys []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("Authorization"))
		mu.Unlock()
		reviewCompletion(w, "m", "ok")
	}))
	defer upstream.Close()
	c := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m"})
	a := c.Accounts["p-main"]
	a.Credential = CredentialRef{Env: "REVIEW_ROTATABLE_KEY"}
	c.Accounts["p-main"] = a
	t.Setenv("REVIEW_ROTATABLE_KEY", "old-key")
	s := NewServer(c)
	revision := s.CurrentRevision().RevisionID
	t.Setenv("REVIEW_ROTATABLE_KEY", "new-key")
	if w := reviewPost(t, s.routes(), map[string]any{"model": "a", "messages": []any{}}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if err := s.ApplyManifest(reviewJSON(t, c), "refresh"); err != nil {
		t.Fatal(err)
	}
	if s.CurrentRevision().RevisionID != revision || s.snapshots.Previous() != nil {
		t.Fatal("credential refresh made fictitious revision")
	}
	if w := reviewPost(t, s.routes(), map[string]any{"model": "a", "messages": []any{}}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(keys, ",") != "Bearer old-key,Bearer new-key" {
		t.Fatalf("unpinned credentials: %v", keys)
	}
}

func TestReviewStrictCaseAndLargeNumbers(t *testing.T) {
	for _, data := range []string{`{"Server":{}}`, `{"server":{"Listen":":8080"}}`, `{"server":{},"server":{}}`, `{"server":{}} {}`} {
		if _, err := StrictDecodeConfig([]byte(data)); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
	c := reviewConfig(t)
	target := c.Targets["openai-fast"]
	target.ExtraBody = map[string]any{"seed": json.Number("9007199254740993")}
	c.Targets["openai-fast"] = target
	first := NewManifestCompiler().Compile(reviewJSON(t, c), "bigint")
	if first.Err != nil {
		t.Fatal(first.Err)
	}
	if got := first.Snapshot.Config.Targets["openai-fast"].ExtraBody["seed"].(json.Number).String(); got != "9007199254740993" {
		t.Fatal(got)
	}
	target.ExtraBody["seed"] = json.Number("9007199254740992")
	c.Targets["openai-fast"] = target
	second := NewManifestCompiler().Compile(reviewJSON(t, c), "bigint2")
	if second.Err != nil {
		t.Fatal(second.Err)
	}
	if first.Snapshot.RevisionID == second.Snapshot.RevisionID {
		t.Fatal("distinct integer manifests received same digest")
	}
}

func TestReviewTPMIncludesTargetDefaultsAndRejectsInvalidBounds(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); reviewCompletion(w, "m", "ok") }))
	defer upstream.Close()
	c := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m"})
	a := c.Accounts["p-main"]
	a.TPM = 100
	c.Accounts["p-main"] = a
	target := c.Targets["a"]
	target.ExtraBody = map[string]any{"max_tokens": 1000}
	c.Targets["a"] = target
	s := NewServer(c)
	for _, body := range []map[string]any{{"model": "a"}, {"model": "a", "max_tokens": 1.5}, {"model": "a", "max_tokens": json.Number("99999999999999999999999999")}} {
		res := s.callTargetWithLease(context.Background(), "a", APIChat, body, nil, WorkClassEssential)
		if res.Err == nil {
			t.Error("invalid TPM reservation accepted")
		}
	}
	if calls.Load() != 0 || s.scheduler.Stats()["active_leases"] != 0 {
		t.Fatal("over-budget work reached upstream")
	}
}

func TestReviewResponsesPreservesFailureWithoutShim(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				writeJSON(w, status, map[string]any{"error": map[string]any{"message": "native-failure-preserved"}})
			}))
			defer upstream.Close()
			c := testConfigWithUpstream(upstream.URL, map[string]string{"native": "m"})
			target := c.Targets["native"]
			target.Protocol = "responses"
			c.Targets["native"] = target
			s := NewServer(c)
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/v1/responses", bytes.NewBufferString(`{"model":"native","input":"hello"}`))
			s.routes().ServeHTTP(w, r)
			if w.Code != status || !strings.Contains(w.Body.String(), "native-failure-preserved") || calls.Load() != 1 {
				t.Fatalf("lost native failure: status=%d calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
			}
		})
	}
}
