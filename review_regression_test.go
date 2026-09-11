package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func regressionUpstream(t *testing.T, count *atomic.Int32) *httptest.Server {
	t.Helper()
	u := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		reviewCompletion(w, getString(body, "model"), "a valid independent answer")
	}))
	t.Cleanup(u.Close)
	return u
}

func regressionServer(t *testing.T, c Config) *Server {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	compiled := NewManifestCompiler().Compile(raw, "audit")
	if compiled.Err != nil {
		t.Fatal(compiled.Err)
	}
	s, err := NewServerChecked(compiled.Snapshot.Config)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReviewFixDisabledOptionalTarget(t *testing.T) {
	for _, routeKind := range []string{"direct", "auto"} {
		t.Run(routeKind, func(t *testing.T) {
			var calls atomic.Int32
			up := regressionUpstream(t, &calls)
			c := testConfigWithUpstream(up.URL, map[string]string{"live": "live", "off": "off"})
			a := c.Accounts["p-main"]
			c.Accounts["optional"] = a
			target := c.Targets["off"]
			target.Account = "optional"
			c.Targets["off"] = target
			route := RouteConfig{Kind: routeKind, Target: "live", Fallbacks: []string{"off"}}
			if routeKind == "auto" {
				route.Target = ""
				route.Candidates = []string{"live", "off"}
			}
			c.Routes["route"] = route
			c.Routes["fallback"] = RouteConfig{Kind: "direct", Target: "off", Fallbacks: []string{"live"}}
			c.Routes["candidate-fallback"] = RouteConfig{Kind: "direct", Candidates: []string{"off"}, Fallbacks: []string{"live"}}
			c.RequestOverrides.Enabled = true
			s := regressionServer(t, c)
			body := map[string]any{"model": "route", "messages": []any{}}
			if w := reviewPost(t, s.routes(), body); w.Code != 200 {
				t.Fatalf("control: %d %s", w.Code, w.Body.String())
			}
			disabled := false
			a.Enabled = &disabled
			c.Accounts["optional"] = a
			if err := s.ApplyManifest(reviewJSON(t, c), "audit"); err != nil {
				t.Fatal(err)
			}
			calls.Store(0)
			w := reviewPost(t, s.routes(), body)
			if w.Code != 200 || calls.Load() != 1 {
				t.Errorf("healthy primary after disabling optional account: status=%d upstream_calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
			}
			for _, model := range []string{"route", "fallback", "candidate-fallback"} {
				for _, kind := range []APIKind{APIChat, APIResponses} {
					input := map[string]any{"model": model, "messages": []any{}, "input": "hello"}
					plan, _ := StaticPlan(s.cfg, PlanRequest{ModelID: model, APIKind: kind, Body: input})
					if plan.Err != nil || plan.Decision.SelectedTarget != "live" {
						t.Fatalf("disabled target reached plan: model=%s kind=%s err=%v", model, kind, plan.Err)
					}
					calls.Store(0)
					var result *httptest.ResponseRecorder
					if kind == APIResponses {
						result = boundaryPostResponses(t, s, input)
					} else {
						result = reviewPost(t, s.routes(), input)
					}
					if result.Code != 200 || result.Header().Get("x-xrouter-target") != "live" || calls.Load() != 1 {
						t.Errorf("disabled target disrupted remaining choice: model=%s kind=%s status=%d calls=%d", model, kind, result.Code, calls.Load())
					}
				}
			}
			for _, override := range []map[string]any{
				{"target": "off"}, {"mode": "auto", "candidates": []any{"off", "live"}}, {"target": "missing"},
			} {
				calls.Store(0)
				override["dry_run"] = true
				result := reviewPost(t, s.routes(), map[string]any{"model": "route", "messages": []any{}, "xrouter": override})
				if result.Code != 400 || calls.Load() != 0 {
					t.Errorf("explicit unavailable override was accepted: %v status=%d", override, result.Code)
				}
			}
			a = c.Accounts["p-main"]
			a.Enabled = &disabled
			c.Accounts["p-main"] = a
			if err := s.ApplyManifest(reviewJSON(t, c), "audit"); err != nil {
				t.Fatal(err)
			}
			calls.Store(0)
			if result := reviewPost(t, s.routes(), body); result.Code != 400 || calls.Load() != 0 {
				t.Errorf("all-disabled route must fail closed: status=%d calls=%d", result.Code, calls.Load())
			}
		})
	}
}

func TestReviewFixAutoModeMultiAlways(t *testing.T) {
	for _, linked := range []bool{false, true} {
		for _, source := range []string{"no-mode", "body", "header", "never", "disabled"} {
			t.Run(fmt.Sprintf("linked=%t/source=%s", linked, source), func(t *testing.T) {
				var calls atomic.Int32
				up := regressionUpstream(t, &calls)
				c := testConfigWithUpstream(up.URL, map[string]string{"a": "a", "b": "b", "agg": "agg"})
				c.RequestOverrides.Enabled = source != "disabled"
				autoRoute := RouteConfig{Kind: "auto", Candidates: []string{"a"}, References: []string{"a", "b"}, Aggregator: "agg"}
				if linked {
					c.Routes["multi"] = RouteConfig{Kind: "moa", References: []string{"a", "b"}, Aggregator: "agg"}
					autoRoute.References, autoRoute.Aggregator, autoRoute.MoARoute = nil, "", "multi"
				}
				c.Routes["route"] = autoRoute
				s := regressionServer(t, c)
				x := map[string]any{"multi_model": "always"}
				if source != "no-mode" {
					x["mode"] = "auto"
				}
				wantTarget, wantCalls := "agg", int32(3)
				if source == "never" {
					x["multi_model"] = "never"
				}
				if source == "never" || source == "disabled" {
					wantTarget, wantCalls = "a", 1
				}
				body := map[string]any{"model": "route", "messages": []any{}, "xrouter": x}
				r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(reviewJSON(t, body)))
				if source == "header" {
					delete(body, "xrouter")
					r = httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(reviewJSON(t, body)))
					r.Header.Set("x-xrouter-mode", "auto")
					r.Header.Set("x-xrouter-multi-model", "always")
				}
				w := httptest.NewRecorder()
				s.routes().ServeHTTP(w, r)
				if w.Code != 200 || w.Header().Get("x-xrouter-target") != wantTarget || calls.Load() != wantCalls {
					t.Errorf("multi_model=always: status=%d target=%s upstream_calls=%d", w.Code, w.Header().Get("x-xrouter-target"), calls.Load())
				}
			})
		}
	}
}

func TestReviewFixIntermediateMetrics(t *testing.T) {
	for _, tc := range []struct {
		flow, failing string
		calls, status int
	}{
		{"propose_critique_revise_v1", "", 3, 200},
		{"propose_critique_revise_v1", "a", 1, 503},
		{"propose_critique_revise_v1", "b", 3, 200},
		{"verify_then_escalate_v1", "", 2, 200},
		{"verify_then_escalate_v1", "b", 3, 200},
		{"parallel_judge_select_v1", "", 3, 200},
		{"parallel_judge_select_v1", "c", 3, 200},
	} {
		t.Run(tc.flow+"/failure="+tc.failing, func(t *testing.T) {
			var mu sync.Mutex
			calls := map[string]int{}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				model := getString(body, "model")
				mu.Lock()
				calls[model]++
				mu.Unlock()
				if model == tc.failing {
					writeError(w, 503, "test_failure", "unavailable")
					return
				}
				text := "independent answer"
				if tc.flow == "verify_then_escalate_v1" && model == "b" {
					text = `{"pass":true}`
				}
				if tc.flow == "parallel_judge_select_v1" && model == "c" {
					text = `{"target":"b"}`
				}
				reviewCompletion(w, model, text)
			}))
			defer up.Close()
			c := testConfigWithUpstream(up.URL, map[string]string{"a": "a", "b": "b", "c": "c"})
			c.Routes["route"] = RouteConfig{Kind: "mov", Flow: tc.flow, Candidates: []string{"a", "b"}, Aggregator: "c"}
			s := regressionServer(t, c)
			w := reviewPost(t, s.routes(), map[string]any{"model": "route", "messages": []any{}})
			var total int
			mu.Lock()
			for target, count := range calls {
				total += count
				stats := s.metrics.TargetStats(target)
				if stats.Samples != count {
					t.Errorf("%s samples=%d calls=%d", target, stats.Samples, count)
				}
				if target == tc.failing && stats.ConsecutiveFailures != 1 {
					t.Errorf("%s failure observation lost: %+v", target, stats)
				}
			}
			mu.Unlock()
			var metricCalls int64
			s.metrics.mu.Lock()
			for _, count := range s.metrics.counts {
				metricCalls += count
			}
			s.metrics.mu.Unlock()
			if w.Code != tc.status || total != tc.calls || metricCalls != int64(tc.calls) || s.scheduler.Stats()["acquired"] != int64(tc.calls) {
				t.Errorf("status=%d actual_calls=%d metric_calls=%d scheduler=%v", w.Code, total, metricCalls, s.scheduler.Stats())
			}
		})
	}
}

func TestReviewFixRequestBodyDeadline(t *testing.T) {
	for _, framing := range []string{"Content-Length: 100\r\n\r\n{", "Transfer-Encoding: chunked\r\n\r\n1\r\n{\r\n"} {
		t.Run(strings.Split(framing, ":")[0], func(t *testing.T) {
			var calls atomic.Int32
			up := regressionUpstream(t, &calls)
			c := testConfigWithUpstream(up.URL, map[string]string{"a": "a"})
			c.Server.RequestTimeoutMS = 50
			s := regressionServer(t, c)
			done := make(chan struct{}, 1)
			h := s.routes()
			gw := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r)
				if r.Header.Get("X-Audit-Slow") == "true" {
					done <- struct{}{}
				}
			}))
			gw.Config.ReadHeaderTimeout = time.Second
			gw.Config.IdleTimeout = 90 * time.Second
			gw.Start()
			defer gw.Close()
			response, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"a","messages":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 200 {
				t.Fatal(response.StatusCode)
			}
			calls.Store(0)
			conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_, err = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: audit\r\nX-Audit-Slow: true\r\nContent-Type: application/json\r\n%s", framing)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
				if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				response, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(response.Body)
				response.Body.Close()
				if err != nil || response.StatusCode != 408 || !bytes.Contains(raw, []byte(`"request_timeout"`)) || calls.Load() != 0 {
					t.Errorf("slow upload response: status=%d body=%s calls=%d err=%v", response.StatusCode, raw, calls.Load(), err)
				}
			case <-time.After(300 * time.Millisecond):
				t.Error("handler still blocked on request body after 300ms with request_timeout_ms=50; admission is not reached")
				conn.Close()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("handler did not stop after socket close")
				}
			}
		})
	}
}

func TestReviewFixMoAShimClientError(t *testing.T) {
	for _, kind := range []string{"direct", "moa", "mov"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			var fail atomic.Bool
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if fail.Load() {
					writeError(w, 503, "test_failure", "unavailable")
					return
				}
				reviewCompletion(w, "model", "answer")
			}))
			defer up.Close()
			c := testConfigWithUpstream(up.URL, map[string]string{"a": "a", "b": "b"})
			c.Routes["route"] = RouteConfig{Kind: kind, Target: "a", References: []string{"a"}, Aggregator: "b", Flow: "parallel_synthesize_v1"}
			s := regressionServer(t, c)
			for _, raw := range []string{
				`{"model":"route","input":"hello","tools":[{"type":"web_search"}]}`,
				`{"model":"route","input":[{"role":"user","content":[{"type":"input_file","file_id":"test-file"}]}]}`,
				`{"model":"route"}`,
			} {
				w := httptest.NewRecorder()
				s.routes().ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", bytes.NewBufferString(raw)))
				if w.Code != 400 || calls.Load() != 0 {
					t.Errorf("nonrepresentable shim request: status=%d upstream_calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
				}
			}
			body := map[string]any{"model": "route", "input": "hello"}
			if w := boundaryPostResponses(t, s, body); w.Code != 200 {
				t.Fatalf("valid shim request: %d %s", w.Code, w.Body.String())
			}
			fail.Store(true)
			calls.Store(0)
			wantStatus := 502
			if kind == "direct" {
				wantStatus = 503
			}
			if w := boundaryPostResponses(t, s, body); w.Code != wantStatus || calls.Load() != 1 {
				t.Errorf("upstream failure was reclassified: status=%d calls=%d", w.Code, calls.Load())
			}
		})
	}
}

func TestReviewFixBodyDeadlineClearedForKeepAlive(t *testing.T) {
	var calls atomic.Int32
	up := regressionUpstream(t, &calls)
	c := testConfigWithUpstream(up.URL, map[string]string{"a": "a"})
	c.Server.RequestTimeoutMS = 50
	s := regressionServer(t, c)
	gw := httptest.NewServer(s.routes())
	defer gw.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	body := `{"model":"a","messages":[]}`
	for i := 0; i < 2; i++ {
		if _, err := fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: audit\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("request %d status=%d err=%v", i, response.StatusCode, err)
		}
		if i == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}
