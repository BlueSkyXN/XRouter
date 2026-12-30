package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func streamingHedge(delay int) RouteConfig {
	return RouteConfig{Type: "mov", Flow: "hedged_race_v1", Candidates: []string{"main", "backup"}, HedgeThresholdMS: delay}
}

func TestStreamRaceHedgeTimingAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name         string
		first        string
		status, code int
		winner       string
		hits         int32
	}{
		{"immediate winner", streamChatStart + streamChatEnd, 200, 200, "main", 1},
		{"malformed first", "data: {broken}\n\n", 200, 200, "backup", 2},
		{"empty terminal", "data: [DONE]\n\n", 200, 200, "backup", 2},
		{"retryable HTTP", "try later", 429, 200, "backup", 2},
		{"client error", "bad parameters", 400, 400, "main", 1},
		{"committed failure", streamChatStart + "data: {\"error\":{\"message\":\"late\"}}\n\n", 200, 200, "main", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			const delay = 60
			var started time.Time
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if getString(b, "model") == "main" {
					w.Header().Set("X-From-Primary", "yes")
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.first)
					return
				}
				if time.Since(started) < delay*time.Millisecond {
					t.Error("backup dispatched before threshold")
				}
				fmt.Fprint(w, streamChatStart, streamChatEnd)
			}))
			defer up.Close()
			cfg := flowStreamConfig(up.URL, streamingHedge(delay), map[string]APIKind{"main": APIChat, "backup": APIChat})
			s := NewServer(cfg)
			started = time.Now()
			w := flowStreamRequest(t, s, APIChat, nil)
			expected := tc.first
			if tc.winner == "backup" {
				expected = streamChatStart + streamChatEnd
			}
			if calls.Load() != tc.hits || w.Code != tc.code || w.Header().Get("x-xrouter-target") != tc.winner || w.Body.String() != expected || (tc.winner == "backup" && w.Header().Get("X-From-Primary") != "") {
				t.Fatalf("status=%d calls=%d headers=%v body=%q", w.Code, calls.Load(), w.Header(), w.Body.String())
			}
		})
	}
}

func TestStreamRaceReleasesLosersBeforeWinnerFinishes(t *testing.T) {
	for _, kind := range []APIKind{APIChat, APIResponses} {
		for _, n := range []int{2, 4, 8} {
			t.Run(fmt.Sprintf("%s/%d", kind, n), func(t *testing.T) {
				start, end := streamChatStart, streamChatEnd
				if kind == APIResponses {
					start, end = streamResponseStart, streamResponseEnd
				}
				var entered, cancelled atomic.Int32
				allStarted := make(chan struct{})
				allCancelled := make(chan struct{})
				ups := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var b map[string]any
					json.NewDecoder(r.Body).Decode(&b)
					if !getBool(b, "stream") {
						t.Error("non-streaming race dispatch")
					}
					if kind == APIResponses && r.URL.Path != "/responses" {
						t.Error("shim writer")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					name := getString(b, "model")
					if name != "a" {
						w.Header().Set("X-Loser", "loser")
						fmt.Fprint(w, ": losing heartbeat\n\n")
						w.(http.Flusher).Flush()
					}
					if entered.Add(1) == int32(n) {
						close(allStarted)
					}
					if name != "a" {
						select {
						case <-r.Context().Done():
							if cancelled.Add(1) == int32(n-1) {
								close(allCancelled)
							}
						case <-time.After(3 * time.Second):
							t.Error("loser remained open")
						}
						return
					}
					select {
					case <-allStarted:
					case <-time.After(2 * time.Second):
						t.Error("incomplete fanout")
						return
					}
					fmt.Fprint(w, ": selected\r\n\r\n", start)
					w.(http.Flusher).Flush()
					select {
					case <-allCancelled:
					case <-time.After(2 * time.Second):
						t.Error("winner stalled on losers")
						return
					}
					fmt.Fprint(w, end)
				}))
				defer ups.Close()
				protocols := map[string]APIKind{}
				route := RouteConfig{Type: "mov", Flow: "parallel_race_max_output_v1", Race: RaceConfig{Selection: "fastest_acceptable", Replicas: 1}}
				for i := 0; i < n; i++ {
					name := string(rune('a' + i))
					protocols[name] = kind
					route.Candidates = append(route.Candidates, name)
				}
				s := NewServer(flowStreamConfig(ups.URL, route, protocols))
				attachFlowJournal(t, s)
				before := time.Now()
				w := flowStreamRequest(t, s, kind, nil)
				if w.Code != 200 || w.Header().Get("x-xrouter-target") != "a" || w.Header().Get("X-Loser") != "" || w.Body.String() != ": selected\r\n\r\n"+start+end {
					t.Fatalf("wire=%q headers=%v", w.Body.String(), w.Header())
				}
				stats := s.scheduler.Stats()
				if stats["active_leases"] != 0 || stats["acquired"] != int64(n) || cancelled.Load() != int32(n-1) {
					t.Fatalf("stats=%v cancelled=%d", stats, cancelled.Load())
				}
				page, err := s.journal.Read(0, 100)
				if err != nil || len(page.Records) != 2*n {
					t.Fatalf("records=%d err=%v", len(page.Records), err)
				}
				terminal := 0
				for _, rec := range page.Records {
					if rec.Phase == "started" {
						continue
					}
					terminal++
					if rec.TargetID != "a" && (rec.Phase != "failed" || rec.UsageState != "unknown" || rec.TotalTokens != nil) {
						t.Errorf("cancelled record %+v", rec)
					}
					if rec.TargetID == "a" && (rec.Phase != "completed" || rec.TotalTokens == nil || (kind == APIResponses && rec.ResponseStatus != "failed")) {
						t.Errorf("winner record %+v", rec)
					}
				}
				if terminal != n {
					t.Fatal("unpaired journal")
				}
				t.Logf("fanout=%d cancelled=%d active_leases=%d elapsed_with_mock_and_journal=%s", n, cancelled.Load(), stats["active_leases"], time.Since(before))
			})
		}
	}
}

func TestStreamRaceCancellationAndSingleWriter(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("after_commit=%t", after), func(t *testing.T) {
			mainStarted := make(chan struct{})
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if calls.Add(1) > 1 {
					t.Error("backup after cancellation or commitment")
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if after {
					fmt.Fprint(w, streamChatStart)
				}
				w.(http.Flusher).Flush()
				close(mainStarted)
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("upstream still held")
				}
			}))
			defer up.Close()
			s := NewServer(flowStreamConfig(up.URL, streamingHedge(300), map[string]APIKind{"main": APIChat, "backup": APIChat}))
			attachFlowJournal(t, s)
			gw := httptest.NewServer(s.routes())
			defer gw.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+"/v1/chat/completions", strings.NewReader(`{"model":"flow","stream":true,"messages":[]}`))
			done := make(chan error, 1)
			go func() {
				res, err := gw.Client().Do(req)
				if err == nil {
					defer res.Body.Close()
					if after {
						b := make([]byte, len(streamChatStart))
						if _, err = io.ReadFull(res.Body, b); err == nil && string(b) != streamChatStart {
							err = fmt.Errorf("bad first event %q", b)
						}
					}
				}
				done <- err
			}()
			select {
			case <-mainStarted:
			case <-time.After(time.Second):
				t.Fatal("primary not dispatched")
			}
			if after {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			if !after {
				<-done
			}
			reviewWait(t, func() bool {
				p, _ := s.journal.Read(0, 8)
				return len(p.Records) == 2 && p.Records[1].Phase == "failed" && p.Records[1].UsageState == "unknown" && s.scheduler.Stats()["active_leases"] == 0
			})
			if calls.Load() != 1 {
				t.Fatal("unexpected dispatch count", calls.Load())
			}
		})
	}
}

func TestStreamRaceGuardIncompatibleZeroDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, flow, selection string
		minimum               int
		fields                map[string]any
	}{
		{"length comparison", "parallel_race_max_output_v1", "max_output", 0, nil},
		{"judge after", "judge_after_race_v1", "fastest_acceptable", 0, nil},
		{"reasoning boundary", "boundary_guard_race_v1", "fastest_acceptable", 0, nil},
		{"effort ladder", "effort_ladder_race_v1", "fastest_acceptable", 0, nil},
		{"serial boundary", "serial_boundary_escalate_v1", "fastest_acceptable", 0, nil},
		{"minimum length", "hedged_race_v1", "", 1, nil},
		{"usage", "hedged_race_v1", "usage_total", 0, nil},
		{"JSON", "hedged_race_v1", "", 0, map[string]any{"response_format": map[string]any{"type": "json_object"}}},
		{"tools", "hedged_race_v1", "", 0, map[string]any{"tools": []any{map[string]any{"type": "function"}}}},
		{"verify", "verify_then_escalate_v2", "", 0, nil},
		{"best of", "best_of_n_v2", "", 0, nil},
		{"judge select", "parallel_judge_select_v2", "", 0, nil},
		{"serial listener", "hedged_race_v1", "", 0, nil},
		{"explicit boundary", "hedged_race_v1", "", 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
			defer up.Close()
			route := streamingHedge(10)
			route.Flow = tc.flow
			route.Race.Selection, route.Race.MinVisibleTokens = tc.selection, tc.minimum
			if tc.name == "serial listener" {
				route.SerialListeners = []ListenerConfig{{Target: "backup"}}
			}
			if tc.name == "explicit boundary" {
				route.Race.BoundaryStart = 100
			}
			cfg := flowStreamConfig(up.URL, route, map[string]APIKind{"main": APIChat, "backup": APIChat})
			s := NewServer(cfg)
			req := map[string]any{"stream": true}
			for k, v := range tc.fields {
				req[k] = v
			}
			plan, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "flow", Body: req, APIKind: APIChat})
			w := flowStreamRequest(t, s, APIChat, tc.fields)
			if plan.Err == nil || w.Code != 400 || !strings.Contains(w.Body.String(), "unsupported_streaming") || calls.Load() != 0 {
				t.Fatalf("static=%v status=%d calls=%d", plan.Err, w.Code, calls.Load())
			}
		})
	}
}

func TestStreamRaceSimultaneousReady(t *testing.T) {
	// 两个完整、合法且不同的首事件同时可读，只允许一条连续原始流及其响应头。
	var ready atomic.Int32
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		id := getString(b, "model")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Origin", id)
		if ready.Add(1) == 2 {
			close(release)
		}
		select {
		case <-release:
		case <-time.After(2 * time.Second):
			t.Error("race never started both attempts")
			return
		}
		fmt.Fprint(w, strings.ReplaceAll(streamChatStart, "first", id), streamChatEnd)
	}))
	defer up.Close()
	route := streamingHedge(5)
	route.Flow = "parallel_race_max_output_v1"
	route.Race = RaceConfig{Selection: "fastest_acceptable", Replicas: 1}
	s := NewServer(flowStreamConfig(up.URL, route, map[string]APIKind{"main": APIChat, "backup": APIChat}))
	w := flowStreamRequest(t, s, APIChat, nil)
	id := w.Header().Get("X-Origin")
	if w.Code != 200 || (id != "main" && id != "backup") || w.Header().Get("x-xrouter-target") != id || w.Body.String() != strings.ReplaceAll(streamChatStart, "first", id)+streamChatEnd {
		t.Fatalf("mixed output %v %q", w.Header(), w.Body.String())
	}
	if stats := s.scheduler.Stats(); stats["active_requests"] != 0 || stats["released"] != 2 {
		t.Fatal(stats)
	}
}

func TestStreamRaceManagedCapsAndDeadlines(t *testing.T) {
	for _, tc := range []struct {
		name        string
		service     ServiceSpec
		delay, code int
		hits        int32
	}{
		{"one call only", ServiceSpec{MaxCalls: 1}, 10, 503, 1},
		{"expired before hedge", ServiceSpec{MaxCalls: 2, DeadlineMS: 100}, 500, 504, 1},
		{"expired during hedge", ServiceSpec{MaxCalls: 2, DeadlineMS: 200}, 20, 504, 2},
		{"request parallel cap", ServiceSpec{MaxCalls: 2, MaxParallel: 1, DeadlineMS: 150}, 20, 504, 1},
		{"unknown output bound under cost cap", ServiceSpec{MaxCalls: 2, MaxRequestCostMilli: 1}, 5, 502, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, calls := managedStreamFixture(t, streamingHedge(tc.delay), map[string]APIKind{"main": APIChat, "backup": APIChat}, tc.service, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if tc.code == 503 {
					http.Error(w, "retry later", 503)
					return
				}
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
					t.Error("deadline not propagated")
				}
			}))
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "flow", "messages": []any{}, "stream": true}, nil))
			stats := s.scheduler.Stats()
			page, err := s.journal.Read(0, 10)
			if err != nil || w.Code != tc.code || calls.Load() != tc.hits || len(page.Records) != int(tc.hits)*2 || stats["active_leases"] != 0 || stats["active_requests"] != 0 {
				t.Fatalf("code=%d hits=%d records=%d err=%v stats=%v body=%q", w.Code, calls.Load(), len(page.Records), err, stats, w.Body.String())
			}
		})
	}
}

// 不连接网络。同步放行 N 个内存上游，观察完整入口、首事件检查、选胜和释放的开销。
func BenchmarkStreamRaceFanout(b *testing.B) {
	for _, n := range []int{2, 4, 8} {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			route := RouteConfig{Type: "mov", Flow: "parallel_race_max_output_v1", Candidates: []string{"one"}, Race: RaceConfig{Selection: "fastest_acceptable", Replicas: n}}
			s := NewServer(flowStreamConfig("http://127.0.0.1:1", route, map[string]APIKind{"one": APIChat}))
			s.SetEventSink(&NoopSink{})
			h := s.routes()
			var barrier sync.WaitGroup
			s.streamClient.Transport = cleanupTransport(func(r *http.Request) (*http.Response, error) {
				barrier.Done()
				barrier.Wait()
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(streamChatStart + streamChatEnd))}, nil
			})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				barrier.Add(n)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"flow","messages":[],"stream":true}`)))
				if w.Code != 200 || w.Body.String() != streamChatStart+streamChatEnd {
					b.Fatal("writer failed")
				}
			}
			b.StopTimer()
			stats := s.scheduler.Stats()
			if stats["active_leases"] != 0 || stats["active_requests"] != 0 || stats["acquired"] != stats["released"] || stats["released"] != int64(n*b.N) {
				b.Fatal(stats)
			}
		})
	}
}
