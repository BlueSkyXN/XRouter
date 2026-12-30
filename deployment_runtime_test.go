package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func postAutoRequest(t *testing.T, s *Server, kind APIKind, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/chat/completions"
	if kind == APIResponses {
		path = "/v1/responses"
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest("POST", path, bytes.NewReader(reviewJSON(t, body))))
	return w
}

func autoSuccess(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	if getBool(body, "stream") {
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Path == "/responses" {
			io.WriteString(w, streamResponseStart+"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
		} else {
			io.WriteString(w, streamChatStart+streamChatEnd)
		}
	} else if r.URL.Path == "/responses" {
		io.WriteString(w, `{"status":"completed","output_text":"ok"}`)
	} else {
		reviewCompletion(w, getString(body, "model"), "ok")
	}
}

func TestAutoRetryUsesHighestAvailableTierBeforeFailureDomain(t *testing.T) {
	for _, tc := range []struct {
		name, domain, want string
		priority           int
	}{
		{"equal priority", "B", "cross", 100},
		{"lower priority", "B", "fast-replica", 10},
		{"single domain", "A", "fast-replica", 10},
	} {
		for _, kind := range []APIKind{APIChat, APIResponses} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", tc.name, kind, stream), func(t *testing.T) {
					cfg, hits, same := twoStageCluster(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "retry", 503) }, autoSuccess)
					var other atomic.Int32
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other.Add(1); autoSuccess(w, r) }))
					defer up.Close()
					for id, p := range map[string]int{"acct-fast": 200, "acct-deep": 100, "cross": tc.priority} {
						account := cfg.Accounts[id]
						if id == "cross" {
							account = cfg.Accounts["acct-deep"]
							account.BaseURL = up.URL
						}
						account.Priority, account.FailureDomain = p, "A"
						cfg.Accounts[id] = account
					}
					for _, id := range []string{"fast", "fast-replica", "cross"} {
						x := cfg.Targets[id]
						if id == "cross" {
							x = cfg.Targets["fast-replica"]
							x.Account, x.FailureDomain = "cross", tc.domain
						}
						x.Protocol = string(kind)
						cfg.Targets[id] = x
					}
					route := cfg.Routes["auto"]
					route.Candidates = []string{"fast", "fast-replica", "cross"}
					cfg.Routes["auto"] = route
					cfg.Runtime = cfg.Resolve()
					body := twoStageBody()
					if kind == APIResponses {
						body = map[string]any{"model": "auto", "input": "hello"}
					}
					body["stream"] = stream
					w := postAutoRequest(t, NewServer(cfg), kind, body)
					if w.Code != 200 || w.Header().Get("x-xrouter-target") != tc.want || hits.Load() != 1 || same.Load()+other.Load() != 1 {
						t.Fatalf("status=%d target=%q hits=%d/%d/%d", w.Code, w.Header().Get("x-xrouter-target"), hits.Load(), same.Load(), other.Load())
					}
				})
			}
		}
	}
}
