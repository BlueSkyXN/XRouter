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

func TestAutoCostRejectionDoesNotSpendCall(t *testing.T) {
	for _, kind := range []APIKind{APIChat, APIResponses} {
		for _, stream := range []bool{false, true} {
			for _, tc := range []struct {
				preferred, alternate float64
				want                 string
			}{
				{1, 1, "preferred"}, {2, 1, "alternate"}, {2, 2, ""},
			} {
				t.Run(fmt.Sprintf("%s/stream=%t/prices=%g+%g", kind, stream, tc.preferred, tc.alternate), func(t *testing.T) {
					s, cfg, _, calls := consoleFixture(t, true, http.HandlerFunc(autoSuccess))
					account := cfg.Accounts["p-main"]
					account.Priority = 50
					cfg.Accounts["secondary"] = account
					for name, price := range map[string]float64{"preferred": tc.preferred, "alternate": tc.alternate} {
						target := cfg.Targets["t"]
						target.UpstreamModel, target.Protocol = name, string(kind)
						target.Pricing = PricingSpec{CostOut: price}
						if name == "alternate" {
							target.Account = "secondary"
						}
						cfg.Targets[name] = target
					}
					cfg.Routes["auto"] = RouteConfig{Type: "auto", Algorithm: twoStageVersion, MultiModel: "never", Candidates: []string{"preferred", "alternate"}}
					cfg.Services = map[string]ServiceSpec{"public": {Route: "auto", Targets: []string{"preferred", "alternate"}, MaxCalls: 1, MaxRequestCostMilli: 10}}
					if err := s.ApplyManifest(reviewJSON(t, cfg), "cost-reselect"); err != nil {
						t.Fatal(err)
					}
					path := "/v1/chat/completions"
					body := twoStageBody()
					body["max_tokens"] = 10
					if kind == APIResponses {
						path = "/v1/responses"
						body = map[string]any{"model": "auto", "input": "hi", "max_output_tokens": 10}
					}
					body["stream"] = stream
					w := httptest.NewRecorder()
					s.routes().ServeHTTP(w, signedManagedRequest(t, s, path, body, nil))
					page, err := s.journal.Read(0, 8)
					stats := s.scheduler.Stats()
					if err != nil || stats["active_requests"] != 0 || stats["active_leases"] != 0 || stats["acquired"] != int64(calls.Load()) || len(page.Records) != int(calls.Load())*2 {
						t.Fatalf("calls=%d stats=%v records=%d err=%v", calls.Load(), stats, len(page.Records), err)
					}
					if tc.want == "" {
						if w.Code != 502 || calls.Load() != 0 || !bytes.Contains(w.Body.Bytes(), []byte("cost")) {
							t.Fatalf("HTTP %d calls=%d error=%s", w.Code, calls.Load(), w.Body.String())
						}
					} else if w.Code != 200 || calls.Load() != 1 || page.Records[0].TargetID != tc.want {
						t.Fatalf("HTTP %d calls=%d want=%q records=%v", w.Code, calls.Load(), tc.want, page.Records)
					}
				})
			}
		}
	}
}
