package main

import (
	"bufio"
	"context"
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

const (
	streamChatStart     = "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n"
	streamChatEnd       = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n"
	streamResponseStart = "event: response.created\r\ndata: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}\r\n\r\n"
	streamResponseEnd   = "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"usage\":{\"input_tokens\":6,\"output_tokens\":3}}}\n\n"
)

func flowStreamConfig(url string, route RouteConfig, protocols map[string]APIKind) Config {
	models := map[string]string{}
	for name := range protocols {
		models[name] = name
	}
	cfg := testConfigWithUpstream(url, models)
	for name, kind := range protocols {
		target := cfg.Targets[name]
		target.Protocol = string(kind)
		cfg.Targets[name] = target
	}
	cfg.Routes["flow"] = route
	return cfg
}

func flowStreamRequest(t *testing.T, server *Server, kind APIKind, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/chat/completions"
	body := map[string]any{"model": "flow", "stream": true}
	if kind == APIResponses {
		path = "/v1/responses"
		body["input"] = "question"
	} else {
		body["messages"] = []any{map[string]any{"role": "user", "content": "question"}}
	}
	for k, v := range fields {
		body[k] = v
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	server.routes().ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(string(data))))
	return w
}

func TestStreamSynthesizeForwardsOnlyLiveReducer(t *testing.T) {
	for _, kind := range []APIKind{APIChat, APIResponses} {
		t.Run(string(kind), func(t *testing.T) {
			start, end, path, raw := streamChatStart, streamChatEnd, "/v1/chat/completions", `{"model":"flow","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"question"}],"tools":[{"type":"function","function":{"name":"lookup"}}]}`
			if kind == APIResponses {
				start, end, path, raw = streamResponseStart, streamResponseEnd, "/v1/responses", `{"model":"flow","stream":true,"input":"question","instructions":"be brief","max_output_tokens":30,"tools":[{"type":"function","name":"lookup"}]}`
			}
			release := make(chan struct{})
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					t.Error(err)
					return
				}
				hits.Add(1)
				switch model := getString(b, "model"); model {
				case "ref", "bad":
					if r.URL.Path != "/chat/completions" || getBool(b, "stream") || b["stream_options"] != nil || b["tools"] != nil || !strings.Contains(compactJSON(b["messages"]), "question") {
						t.Errorf("reference request: %s %#v", r.URL.Path, b)
					}
					if model == "bad" {
						http.Error(w, "do not synthesize this", 503)
						return
					}
					reviewCompletion(w, "ref", "reference-only")
				case "writer":
					encoded := compactJSON(b)
					if !getBool(b, "stream") || b["tools"] == nil || !strings.Contains(encoded, "reference-only") || !strings.Contains(encoded, "question") || strings.Contains(encoded, "do not synthesize this") {
						t.Errorf("writer request: %s", encoded)
					}
					if kind == APIResponses {
						if r.URL.Path != "/responses" || b["messages"] != nil || b["instructions"] != "be brief" || numberFromAny(b["max_output_tokens"]) != 30 {
							t.Errorf("native request: %s %s", r.URL.Path, encoded)
						}
					} else if b["stream_options"] == nil || r.URL.Path != "/chat/completions" {
						t.Errorf("chat request: %s %s", r.URL.Path, encoded)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, start)
					w.(http.Flusher).Flush()
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					fmt.Fprint(w, end)
				default:
					t.Error("unknown target", model)
				}
			}))
			defer upstream.Close()
			cfg := flowStreamConfig(upstream.URL, RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ref", "bad"}, Aggregator: "writer", Quorum: 1}, map[string]APIKind{"ref": APIChat, "bad": APIChat, "writer": kind})
			ref := cfg.Targets["ref"]
			ref.ExtraBody = map[string]any{"tools": []any{"do-not-reintroduce"}, "stream_options": map[string]any{"include_usage": true}}
			cfg.Targets["ref"] = ref
			s := NewServer(cfg)
			attachFlowJournal(t, s)
			gw := httptest.NewServer(s.routes())
			defer gw.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+path, strings.NewReader(raw))
			res, err := gw.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != 200 || res.Header.Get("x-xrouter-target") != "writer" || res.Header.Get("x-xrouter-responses-shim") != "" {
				t.Fatal(res.StatusCode, res.Header)
			}
			reader := bufio.NewReader(res.Body)
			prefix := make([]byte, len(start))
			if _, err = io.ReadFull(reader, prefix); err != nil || string(prefix) != start {
				t.Fatalf("first event blocked or rewritten: %q %v", prefix, err)
			}
			close(release)
			tail, err := io.ReadAll(reader)
			if err != nil || string(tail) != end || hits.Load() != 3 {
				t.Fatalf("tail=%q calls=%d err=%v", tail, hits.Load(), err)
			}
			page, err := s.journal.Read(0, 20)
			if err != nil || len(page.Records) != 6 {
				t.Fatalf("journal records=%d %v", len(page.Records), err)
			}
			final := page.Records[5]
			if final.TargetID != "writer" || final.Phase != "completed" || final.TotalTokens == nil || (kind == APIChat && *final.TotalTokens != 7) || (kind == APIResponses && (*final.TotalTokens != 9 || final.ResponseStatus != "failed")) {
				t.Fatalf("final record %+v", final)
			}
		})
	}
}

func attachFlowJournal(t *testing.T, s *Server) {
	t.Helper()
	journal, err := OpenCallJournal(t.TempDir(), 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	s.journal = journal
}

func TestStreamSynthesizePreflightQuorumAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   APIKind
		fails  bool
		first  string
		status int
		calls  int32
	}{
		{"chat only writer cannot stream Responses", APIResponses, false, "", 400, 0},
		{"reference failed", APIChat, true, "", 502, 1},
		{"malformed event", APIChat, false, "data: {}\n\n", 200, 3},
		{"no event", APIChat, false, ": ping\n\n", 200, 3},
		{"chat error", APIChat, false, "data: {\"error\":{\"message\":\"broken\"}}\n\n", 200, 3},
		{"response cannot win chat", APIChat, false, streamResponseStart, 200, 3},
		{"oversize event", APIChat, false, ":" + strings.Repeat("x", 65536) + "\n\n" + streamChatStart, 200, 3},
		{"no replay after first", APIChat, false, streamChatStart + "data: {\"error\":{\"message\":\"late\"}}\n\n", 200, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				switch getString(b, "model") {
				case "ref":
					if tc.fails {
						http.Error(w, "no reference", 502)
						return
					}
					reviewCompletion(w, "ref", "useful")
				case "writer":
					w.Header().Set("Content-Type", "text/event-stream")
					w.Header().Set("X-First-Only", "yes")
					fmt.Fprint(w, tc.first)
				case "backup":
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, streamChatStart+streamChatEnd)
				}
			}))
			defer up.Close()
			cfg := flowStreamConfig(up.URL, RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ref"}, Aggregator: "writer", Fallbacks: []string{"backup"}}, map[string]APIKind{"ref": APIChat, "writer": APIChat, "backup": APIChat})
			w := flowStreamRequest(t, NewServer(cfg), tc.kind, nil)
			if w.Code != tc.status || calls.Load() != tc.calls {
				t.Fatalf("status=%d calls=%d", w.Code, calls.Load())
			}
			if tc.calls == 3 && (w.Header().Get("X-First-Only") != "" || w.Header().Get("x-xrouter-target") != "backup" || w.Body.String() != streamChatStart+streamChatEnd) {
				t.Fatal("unselected bytes or headers escaped")
			}
			if tc.calls == 2 && w.Body.String() != tc.first {
				t.Fatal("post-commit response changed")
			}
		})
	}
}

func managedStreamFixture(t *testing.T, route RouteConfig, protocols map[string]APIKind, service ServiceSpec, provider http.Handler) (*Server, *atomic.Int32) {
	t.Helper()
	s, cfg, _, calls := consoleFixture(t, true, provider)
	for id, kind := range protocols {
		target := cfg.Targets["t"]
		target.Protocol, target.UpstreamModel = string(kind), id
		cfg.Targets[id] = target
		service.Targets = append(service.Targets, id)
	}
	cfg.Routes["flow"] = route
	service.Route = "flow"
	cfg.Services = map[string]ServiceSpec{"public": service}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyManifest(data, "stream-test"); err != nil {
		t.Fatal(err)
	}
	return s, calls
}

func TestStreamSynthesizeNativeReferencesAndManagedBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		maxCalls   int
		stateful   bool
		wantStatus int
		wantCalls  int32
	}{
		{"native", 3, false, 200, 3}, {"reserve writer", 2, false, 502, 0}, {"stateful", 3, true, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"one", "two"}, Aggregator: "writer", Quorum: 1}
			s, calls := managedStreamFixture(t, route, map[string]APIKind{"one": APIResponses, "two": APIResponses, "writer": APIResponses}, ServiceSpec{MaxCalls: tc.maxCalls, MaxParallel: 1}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				if r.URL.Path != "/responses" {
					t.Error("non-native path", r.URL.Path)
				}
				if getString(b, "model") != "writer" {
					if getBool(b, "stream") || b["tools"] != nil {
						t.Error("reference carries writer fields")
					}
					if getString(b, "model") == "one" {
						io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"use this"}]}],"usage":{"total_tokens":3}}`)
					} else {
						io.WriteString(w, `{"status":"incomplete","output_text":"ignore me"}`)
					}
					return
				}
				input := compactJSON(b["input"])
				if !getBool(b, "stream") || !strings.Contains(input, "use this") || strings.Contains(input, "ignore me") || !strings.Contains(input, "question") {
					t.Errorf("wrong writer input %s", input)
				}
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				fmt.Fprint(w, streamResponseStart, streamResponseEnd)
			}))
			sink := NewBoundedRecordingSink(25)
			s.SetEventSink(sink)
			body := map[string]any{"model": "flow", "input": []any{map[string]any{"role": "user", "content": "question"}}, "stream": true}
			if tc.stateful {
				body["previous_response_id"] = "prior"
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/responses", body, nil))
			if w.Code != tc.wantStatus || calls.Load() != tc.wantCalls {
				t.Fatalf("code=%d calls=%d body=%q", w.Code, calls.Load(), w.Body.String())
			}
			if tc.wantCalls == 0 {
				return
			}
			if w.Body.String() != streamResponseStart+streamResponseEnd {
				t.Fatal("native failure was rewritten")
			}
			page, err := s.journal.Read(0, 20)
			if err != nil || len(page.Records) != 6 {
				t.Fatal(err, len(page.Records))
			}
			planID := ""
			attempts := map[string]bool{}
			for _, evt := range sink.Events() {
				switch e := evt.(type) {
				case *PlanEvent:
					planID = e.PlanID
				case *AttemptEvent:
					if e.PlanID == "" || e.PlanID != planID || e.NodeID == "" || e.RuntimeRevision != s.runtime().RevisionID || e.AttemptType == "upstream" {
						t.Errorf("unlinked attempt %+v", e)
					}
					attempts[e.AttemptID] = true
				}
			}
			for _, record := range page.Records {
				if !attempts[record.AttemptID] || record.RequestID != "internal-request" || record.AppID != "app" || record.ServiceID != "public" || record.PlanID != planID || record.NodeID == "" {
					t.Errorf("unlinked journal entry %+v", record)
				}
			}
		})
	}
}

func TestStreamSynthesizeKeepsProviderFailure(t *testing.T) {
	for _, code := range []int{400, 429, 503} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var writers atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				if getString(body, "model") == "ref" {
					reviewCompletion(w, "ref", "answer")
					return
				}
				writers.Add(1)
				w.Header().Set("X-Test-Status", "as-received")
				http.Error(w, "provider failed", code)
			}))
			defer up.Close()
			cfg := flowStreamConfig(up.URL, RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ref"}, Aggregator: "writer", Fallbacks: []string{"backup"}}, map[string]APIKind{"ref": APIChat, "writer": APIChat, "backup": APIChat})
			w := flowStreamRequest(t, NewServer(cfg), APIChat, nil)
			if w.Code != code || w.Body.String() != "provider failed\n" || w.Header().Get("X-Test-Status") != "as-received" || (code == 400 && writers.Load() != 1) || (code != 400 && writers.Load() != 2) {
				t.Errorf("status=%d writers=%d body=%s", w.Code, writers.Load(), w.Body.String())
			}
		})
	}
}
