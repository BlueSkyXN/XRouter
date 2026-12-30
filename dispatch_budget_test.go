package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func runBudgetRequest(t *testing.T, s *Server, kind APIKind, stream bool) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, budgetRequest(t, s, kind, stream))
	return w
}

func budgetRequest(t *testing.T, s *Server, kind APIKind, stream bool) *http.Request {
	t.Helper()
	path := "/v1/chat/completions"
	body := map[string]any{"model": "flow", "stream": stream}
	if kind == APIResponses {
		path = "/v1/responses"
		body["input"] = "question"
	} else {
		body["messages"] = []any{map[string]any{"role": "user", "content": "question"}}
	}
	return signedManagedRequest(t, s, path, body, nil)
}

func checkServiceDeadline(t *testing.T, r *http.Request, start time.Time, timeout time.Duration, sink *BoundedRecordingSink) {
	t.Helper()
	// 服务时限在进入处理器之后、请求 started 事件创建之前建立。
	// 事件投递、路由和落盘的耗时不能计入允许的时限偏差。
	events := sink.Events()
	if len(events) == 0 {
		t.Error("missing request start before transport")
		return
	}
	started, ok := events[0].(*RequestEvent)
	if !ok || started.Phase != "started" {
		t.Error("expected request start before transport")
		return
	}
	earliest, latest := start.Add(timeout), started.Timestamp.Add(timeout)
	if d, ok := r.Context().Deadline(); !ok || d.Before(earliest) || d.After(latest) {
		t.Errorf("missing or unexpected service deadline: %v, want [%v, %v] for budget %v", d, earliest, latest, timeout)
	}
}

// 服务计时从准入前开始，起始记录落盘和建立连接都可能耗尽时限。
// 在传输边界等待真实的服务时限，确认超时不会转成一次新的上游请求。
func TestServiceDeadlineBeforeUpstream(t *testing.T) {
	route := RouteConfig{Type: "auto", Algorithm: twoStageVersion, Candidates: []string{"one", "two"}, MultiModel: "never"}
	// 此例需要实际进入传输层，再等待服务时限到期。给准入和起始记录留出调度余量。
	const timeout = 1250 * time.Millisecond
	s, calls := managedStreamFixture(t, route, map[string]APIKind{"one": APIChat, "two": APIChat}, ServiceSpec{MaxCalls: 2, DeadlineMS: int(timeout.Milliseconds())}, nil)
	sink := NewBoundedRecordingSink(20)
	s.SetEventSink(sink)
	request := budgetRequest(t, s, APIChat, true)
	w := httptest.NewRecorder()
	handler := s.routes()
	var roundTrips atomic.Int32
	start := time.Now()
	s.streamClient.Transport = cleanupTransport(func(r *http.Request) (*http.Response, error) {
		roundTrips.Add(1)
		defer r.Body.Close()
		checkServiceDeadline(t, r, start, timeout, sink)
		select {
		case <-r.Context().Done():
			if r.Context().Err() != context.DeadlineExceeded {
				t.Errorf("expected expiry, got %v", r.Context().Err())
			}
			return nil, r.Context().Err()
		case <-time.After(3 * time.Second):
			t.Error("service deadline did not reach the transport")
			return nil, context.Canceled
		}
	})
	handler.ServeHTTP(w, request)
	page, err := s.journal.Read(0, 10)
	if w.Code != 504 || !strings.Contains(w.Body.String(), "request_deadline_exceeded") || roundTrips.Load() != 1 || calls.Load() != 0 ||
		err != nil || len(page.Records) != 2 || page.Records[0].Phase != "started" || page.Records[1].Phase != "failed" ||
		page.Records[0].AttemptID != page.Records[1].AttemptID || page.Records[1].Status != 0 || page.Records[1].UsageState != "unknown" {
		t.Fatalf("HTTP %d roundTrips=%d calls=%d records=%+v err=%v", w.Code, roundTrips.Load(), calls.Load(), page.Records, err)
	}
}

// 只在选定的 I/O 阶段触发父请求到期，避免把落盘、调度和建连时间当成上游等待。
type stagedDeadline struct {
	context.Context
	done chan struct{}
}

func (d stagedDeadline) Done() <-chan struct{} { return d.done }
func (d stagedDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	firstBytes int
	expire     func()
}

func (w deadlineRecorder) Flush() {
	w.ResponseRecorder.Flush()
	if w.Body.Len() >= w.firstBytes {
		w.expire()
	}
}

func TestServiceDeadlineBeforeAndAfterCommit(t *testing.T) {
	for _, route := range []RouteConfig{
		{Type: "direct", Target: "one"},
		{Type: "auto", Algorithm: twoStageVersion, Candidates: []string{"one", "two"}, MultiModel: "never"},
		{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "one"},
	} {
		for _, kind := range []APIKind{APIChat, APIResponses} {
			for _, state := range []string{"buffered", "before-stream", "committed"} {
				t.Run(fmt.Sprintf("%s/%s/%s", route.Type, kind, state), func(t *testing.T) {
					first := streamChatStart
					if kind == APIResponses {
						first = streamResponseStart
					}
					done := make(chan struct{})
					expire := sync.OnceFunc(func() { close(done) })
					defer expire()
					budget := ServiceSpec{MaxCalls: 2, DeadlineMS: 5000}
					s, calls := managedStreamFixture(t, route, map[string]APIKind{"one": kind, "two": kind}, budget, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.Copy(io.Discard, r.Body)
						if state == "committed" {
							w.Header().Set("Content-Type", "text/event-stream")
							io.WriteString(w, first)
							w.(http.Flusher).Flush()
						} else {
							expire()
						}
						select {
						case <-r.Context().Done():
						case <-time.After(3 * time.Second):
							t.Error("deadline did not cancel upstream")
						}
					}))
					sink := NewBoundedRecordingSink(20)
					s.SetEventSink(sink)
					stream := state != "buffered"
					request := budgetRequest(t, s, kind, stream)
					request = request.WithContext(stagedDeadline{request.Context(), done})
					w := deadlineRecorder{httptest.NewRecorder(), len(first), expire}
					// 即使父请求先到期，每条路径仍必须将配置的服务时限传到 HTTP 客户端。
					client := s.client
					if stream {
						client = s.streamClient
					}
					base := client.Transport
					var roundTrips atomic.Int32
					start := time.Now()
					client.Transport = cleanupTransport(func(req *http.Request) (*http.Response, error) {
						roundTrips.Add(1)
						checkServiceDeadline(t, req, start, time.Duration(budget.DeadlineMS)*time.Millisecond, sink)
						return base.RoundTrip(req)
					})
					s.routes().ServeHTTP(w, request)
					select {
					case <-done:
					default:
						t.Error("request finished before the selected deadline stage")
					}
					if state == "committed" {
						if w.Code != 200 || !w.Flushed || w.Body.String() != first {
							t.Errorf("committed stream changed: HTTP %d %q", w.Code, w.Body.String())
						}
					} else if w.Code != 504 || !strings.Contains(w.Body.String(), "request_deadline_exceeded") {
						t.Errorf("uncommitted response: HTTP %d %q", w.Code, w.Body.String())
					}
					events := sink.Events()
					if len(events) == 0 {
						t.Fatal("missing request events")
					}
					final, ok := events[len(events)-1].(*RequestEvent)
					if !ok || final.FinalStatus != w.Code {
						t.Errorf("request status mismatch: %+v", final)
					}
					page, err := s.journal.Read(0, 10)
					if err != nil || roundTrips.Load() != 1 || calls.Load() != 1 || len(page.Records) != 2 ||
						page.Records[0].Phase != "started" || page.Records[1].Phase != "failed" || page.Records[0].AttemptID != page.Records[1].AttemptID {
						t.Errorf("roundTrips=%d calls=%d records=%+v err=%v", roundTrips.Load(), calls.Load(), page.Records, err)
					}
				})
			}
		}
	}
}

func TestSynthesisChecksCallBudgetBeforeReferences(t *testing.T) {
	for _, kind := range []APIKind{APIChat, APIResponses} {
		for _, tc := range []struct {
			name       string
			quorum     int
			maxCalls   int
			wantStatus int
			wantCalls  int32
		}{
			{"missing reducer", 0, 2, 502, 0},
			{"quorum still calls both references", 1, 2, 502, 0},
			{"enough without optional fallback", 0, 3, 200, 3},
		} {
			t.Run(string(kind)+"/"+tc.name, func(t *testing.T) {
				route := RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"a", "b"}, Aggregator: "writer", Fallbacks: []string{"backup"}, Quorum: tc.quorum}
				targets := map[string]APIKind{"a": APIChat, "b": APIChat, "writer": APIChat, "backup": APIChat}
				s, calls := managedStreamFixture(t, route, targets, ServiceSpec{MaxCalls: tc.maxCalls}, nil)
				w := runBudgetRequest(t, s, kind, false)
				page, err := s.journal.Read(0, 12)
				if err != nil || w.Code != tc.wantStatus || calls.Load() != tc.wantCalls || len(page.Records) != 2*int(tc.wantCalls) {
					t.Fatalf("HTTP %d calls=%d records=%d err=%v body=%s", w.Code, calls.Load(), len(page.Records), err, w.Body.String())
				}
				if tc.wantCalls == 0 && !strings.Contains(w.Body.String(), ErrRequestBudget.Error()) {
					t.Fatal("missing budget error", w.Body.String())
				}
				if tc.wantCalls > 0 && page.Records[len(page.Records)-1].TargetID != "writer" {
					t.Fatal("missing final writer", page.Records)
				}
			})
		}
	}
}

func TestAutoDispatchCallBudget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		limit          int
		localRejection bool
		rateLimited    bool
		judge          bool
		wantTargets    []string
		wantStatus     int
		wantVariant    string
	}{
		{"priority", 1, false, false, false, []string{"preferred"}, 200, "single_strong"},
		{"local rejection", 1, true, false, false, []string{"alternate"}, 200, "single_strong"},
		{"last upstream error", 1, false, true, false, []string{"preferred"}, 429, "single_strong"},
		{"retry allowed", 2, false, true, false, []string{"preferred", "alternate"}, 200, "full"},
		{"reserve answer", 1, false, false, true, []string{"preferred"}, 200, "single_strong"},
		{"probe then answer", 2, false, false, true, []string{"judge", "alternate"}, 200, "single_strong"},
		{"probe then full plan", 3, false, false, true, []string{"judge", "alternate"}, 200, "full"},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				s, cfg, _, calls := consoleFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var b map[string]any
					if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
						t.Error(err)
						return
					}
					model := getString(b, "model")
					switch {
					case model == "judge":
						reviewCompletion(w, model, `{"target":"other","confidence":1}`)
					case model == "preferred" && tc.rateLimited:
						http.Error(w, "try later", 429)
					case getBool(b, "stream"):
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(w, streamChatStart, streamChatEnd)
					default:
						reviewCompletion(w, model, "answer")
					}
				}))
				// 低优先级部署排在列表首位，裁减时仍需按运行时状态选择部署。
				route := RouteConfig{Type: "auto", Algorithm: twoStageVersion, Candidates: []string{"alternate", "preferred"}, MultiModel: "never"}
				account := cfg.Accounts["p-main"]
				account.Priority = 50
				cfg.Accounts["second"] = account
				if tc.localRejection {
					primary := cfg.Accounts["p-main"]
					primary.TPM = 1
					cfg.Accounts["p-main"] = primary
				}
				for _, name := range []string{"preferred", "alternate", "judge"} {
					target := cfg.Targets["t"]
					target.UpstreamModel = name
					if name == "alternate" {
						target.Account = "second"
						if tc.judge {
							cfg.Models["other"] = cfg.Models["model"]
							target.Model = "other"
						}
					}
					cfg.Targets[name] = target
				}
				if tc.judge {
					one, zero := 1.0, 0.0
					route.Judge = JudgeConfig{Enabled: true, Target: "judge", MarginThreshold: &one, ComplexityThreshold: &zero}
				}
				cfg.Routes["flow"] = route
				cfg.Services = map[string]ServiceSpec{"public": {Route: "flow", Targets: []string{"alternate", "preferred", "judge"}, MaxCalls: tc.limit, MaxProbeCalls: 1}}
				data, err := json.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.ApplyManifest(data, "budget"); err != nil {
					t.Fatal(err)
				}
				sink := NewBoundedRecordingSink(20)
				s.SetEventSink(sink)
				w := runBudgetRequest(t, s, APIChat, stream)
				page, err := s.journal.Read(0, 12)
				if err != nil {
					t.Fatal(err)
				}
				var targets []string
				var plan *PlanEvent
				for _, event := range sink.Events() {
					if p, ok := event.(*PlanEvent); ok {
						if plan != nil {
							t.Fatal("duplicate plan event")
						}
						plan = p
					}
				}
				for _, row := range page.Records {
					if plan == nil || row.PlanID != plan.PlanID {
						t.Fatalf("unlinked attempt %+v plan=%+v", row, plan)
					}
					if row.Phase == "started" {
						targets = append(targets, row.TargetID)
					}
				}
				if w.Code != tc.wantStatus || int(calls.Load()) != len(tc.wantTargets) || !slices.Equal(targets, tc.wantTargets) {
					t.Errorf("HTTP %d calls=%d targets=%v want %v body=%s", w.Code, calls.Load(), targets, tc.wantTargets, w.Body.String())
				}
				trimmed := tc.wantVariant == "single_strong"
				if plan == nil || plan.PlanVariant != tc.wantVariant || plan.Degraded != trimmed {
					t.Fatalf("wrong executed plan %+v, want %s", plan, tc.wantVariant)
				}
				if trimmed {
					if plan.DegradeReason == "" || plan.MaxCalls != 1 || !slices.Equal(plan.Nodes, []string{"primary"}) {
						t.Errorf("inconsistent trimmed plan %+v", plan)
					}
				} else if plan.MaxCalls != 2 {
					t.Errorf("unexpected full plan bound %+v", plan)
				}
			})
		}
	}
}

func TestAutoPlanCallBoundKeepsEligibleDeployments(t *testing.T) {
	targets := []string{"one", "two", "three"}
	plan := compileTwoStagePlan(RouteDecision{Smart: &TwoStageResult{
		Models: []ModelChoice{{ModelID: "model", PlannedTarget: "two", Targets: targets}},
	}})
	if _, ok := trimPlanToBudget(plan, 0); ok || plan.Variant != "full" || plan.MaxCalls != 3 {
		t.Fatalf("zero budget modified the plan: %+v", plan)
	}
	for _, limit := range []int{2, 1} {
		if _, ok := trimPlanToBudget(plan, limit); !ok || plan.MaxCalls != limit || planWorstCalls(plan) != limit {
			t.Fatalf("wrong dispatch bound for budget %d: %+v", limit, plan)
		}
		if !slices.Equal(plan.Nodes[0].CandidateTargets, targets) || plan.Nodes[0].TargetID != "two" {
			t.Fatalf("budget changed deployment selection: %+v", plan.Nodes[0])
		}
	}
}
