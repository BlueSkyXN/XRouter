package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func managedProtocolFixture(t *testing.T, native bool, provider http.Handler) (*Server, *atomic.Int32) {
	t.Helper()
	s, cfg, _, calls := consoleFixture(t, true, provider)
	cfg.Services = map[string]ServiceSpec{"public": {Route: "direct", Targets: []string{"t"}, MaxCalls: 1}}
	if native {
		target := cfg.Targets["t"]
		target.Protocol = "responses"
		cfg.Targets["t"] = target
	}
	raw, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(raw, "protocol-test"); err != nil {
		t.Fatal(err)
	}
	return s, calls
}

func TestManagedChatDirectPreservesToolsVisionJSONAndRefusal(t *testing.T) {
	raw := `{"model":"direct","messages":[{"role":"user","content":[{"type":"text","text":"private-prompt"},{"type":"image_url","image_url":{"url":"https://example.invalid/image.png","detail":"low"}}]}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":{"type":"function","function":{"name":"lookup"}},"parallel_tool_calls":false,"response_format":{"type":"json_object"},"temperature":0.1,"max_completion_tokens":12}`
	response := `{"id":"chat-fixture","choices":[{"message":{"role":"assistant","content":null,"refusal":"private-refusal","tool_calls":[{"id":"call-a","type":"function","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":4}}}`
	var body map[string]any
	json.Unmarshal([]byte(raw), &body)
	seen := make(chan map[string]any, 1)
	s, calls := managedProtocolFixture(t, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upstream map[string]any
		json.NewDecoder(r.Body).Decode(&upstream)
		seen <- upstream
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-upstream" {
			t.Error("wrong upstream protocol or credential")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(response))
	}))
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", body, nil))
	if w.Code != 200 || w.Body.String() != response || calls.Load() != 1 {
		t.Fatal("direct response was rewritten or replayed", w.Code)
	}
	want := cloneTopLevelJSONMap(body)
	want["model"] = "model"
	if !reflect.DeepEqual(want, <-seen) {
		t.Fatal("direct request changed fields other than model")
	}
	page, _ := s.journal.Read(0, 10)
	if len(page.Records) != 2 || page.Records[1].TotalTokens == nil || *page.Records[1].TotalTokens != 7 || page.Records[1].ResponseStatus != "" {
		t.Fatal("usage normalization or response attribution failed")
	}
	b, _ := json.Marshal(page)
	if strings.Contains(string(b), "private-prompt") || strings.Contains(string(b), "private-refusal") {
		t.Fatal("content entered persistent records")
	}
}

func TestManagedNativeResponsesStatusAndSSEPassthrough(t *testing.T) {
	for _, tc := range []struct {
		name, responseStatus string
		stream, known        bool
		httpStatus           int
	}{
		{"native complete", "completed", false, true, 200},
		{"native failed", "failed", false, false, 200},
		{"stream complete", "completed", true, true, 200},
		{"stream incomplete", "incomplete", true, true, 200},
		{"stream failed", "failed", true, false, 200},
		{"stream without terminal", "", true, false, 200},
		{"rate limit", "", true, false, 429},
		{"upstream failure", "", false, false, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := map[string]any{"id": "resp_fixture", "object": "response", "status": tc.responseStatus, "output": []any{}}
			if tc.known {
				response["usage"] = map[string]any{"input_tokens": 5, "output_tokens": 2, "input_tokens_details": map[string]any{"cached_tokens": 4}}
			}
			b, _ := json.Marshal(response)
			wire := string(b)
			if tc.stream && tc.httpStatus == 200 {
				wire = "event: response.created\r\ndata: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}\r\n\r\n" +
					"data: {\"type\":\"response.refusal.delta\",\"delta\":\"private-refusal\"}\n\n" +
					"data: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"private-arguments\"}\n\n"
				if tc.responseStatus != "" {
					wire += fmt.Sprintf("event: response.%s\ndata: {\"type\":\"response.%s\",\"response\":%s}\n\n", tc.responseStatus, tc.responseStatus, b)
				}
			} else if tc.httpStatus != 200 {
				wire = `{"error":{"message":"fixture-upstream-error","type":"upstream"}}`
			}
			seen := make(chan map[string]any, 1)
			s, calls := managedProtocolFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				seen <- body
				if r.URL.Path != "/responses" {
					t.Error("native request routed to Chat shim")
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "3")
				if tc.stream && tc.httpStatus == 200 {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.WriteHeader(tc.httpStatus)
				for start := 0; start < len(wire); start += 7 {
					w.Write([]byte(wire[start:min(start+7, len(wire))]))
					w.(http.Flusher).Flush()
				}
			}))
			body := map[string]any{"model": "direct", "input": "private-prompt", "previous_response_id": "resp_prior", "stream": tc.stream}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/responses", body, nil))
			if w.Code != tc.httpStatus || w.Body.String() != wire || calls.Load() != 1 || w.Header().Get("Retry-After") != "3" {
				t.Fatal("native status/bytes changed or response replayed", w.Code, calls.Load())
			}
			want := cloneTopLevelJSONMap(body)
			want["model"] = "model"
			if !reflect.DeepEqual(want, <-seen) {
				t.Fatal("native request state was rewritten")
			}
			page, err := s.journal.Read(0, 10)
			if err != nil || len(page.Records) != 2 {
				t.Fatal("actual native attempt not recorded", err)
			}
			record := page.Records[1]
			if record.Status != tc.httpStatus || record.ResponseStatus != tc.responseStatus || (record.TotalTokens != nil) != tc.known {
				t.Fatal("response terminal or unknown usage misreported", record)
			}
			if record.TotalTokens != nil && *record.TotalTokens != 7 {
				t.Fatal("cached tokens counted twice")
			}
			data, _ := json.Marshal(page)
			if strings.Contains(string(data), "private-") {
				t.Fatal("stream content entered journal")
			}
		})
	}
}

func TestManagedResponsesShimRejectsUnsupportedWithoutDispatch(t *testing.T) {
	s, calls := managedProtocolFixture(t, false, nil)
	for _, extra := range []map[string]any{
		{"stream": true}, {"previous_response_id": "resp_prior"}, {"conversation": "conv_fixture"},
		{"background": true}, {"store": true}, {"tools": []any{map[string]any{"type": "web_search"}}},
		{"input": []any{map[string]any{"type": "item_reference", "id": "item_fixture"}}},
		{"reasoning": map[string]any{"summary": "auto"}},
	} {
		body := map[string]any{"model": "direct", "input": "hello"}
		for k, v := range extra {
			body[k] = v
		}
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/responses", body, nil))
		if w.Code != 400 {
			t.Fatal("unsupported shim combination not rejected", extra, w.Code)
		}
	}
	if calls.Load() != 0 || s.journal.last != 0 {
		t.Fatal("unsupported shim dispatched or fabricated attempt")
	}
}

func TestManagedNativeStreamCancellationRecordsUnknownWithoutReplay(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	s, calls := managedProtocolFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}\n\n"))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := signedManagedRequest(t, s, "/v1/responses", map[string]any{"model": "direct", "input": "hello", "stream": true}, nil).WithContext(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.routes().ServeHTTP(httptest.NewRecorder(), r) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("stream not started")
	}
	cancel()
	for _, ch := range []chan struct{}{done, canceled} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("cancellation did not release stream")
		}
	}
	page, err := s.journal.Read(0, 10)
	if err != nil || calls.Load() != 1 || len(page.Records) != 2 {
		t.Fatal("cancel replayed or lost attempt", err)
	}
	if r := page.Records[1]; r.Phase != "failed" || r.ResponseStatus != "" || r.TotalTokens != nil || r.UsageState != "unknown" {
		t.Fatal("cancelled stream invented terminal result or zero usage", r)
	}
}
