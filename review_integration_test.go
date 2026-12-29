package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func reviewCompletion(w http.ResponseWriter, model, text string) {
	writeJSON(w, 200, map[string]any{"id": "review-completion", "model": model, "choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}})
}
func reviewPost(t *testing.T, handler http.Handler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(reviewJSON(t, body))))
	return w
}
func reviewWait(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition did not become true")
}

func TestReviewHTTPConcurrencyLimits(t *testing.T) {
	for _, scope := range []string{"account", "target"} {
		t.Run(scope, func(t *testing.T) {
			var active, peak, calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := active.Add(1)
				for old := peak.Load(); n > old; old = peak.Load() {
					if peak.CompareAndSwap(old, n) {
						break
					}
				}
				calls.Add(1)
				time.Sleep(10 * time.Millisecond)
				active.Add(-1)
				reviewCompletion(w, "m", "ok")
			}))
			defer upstream.Close()
			cfg := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m"})
			if scope == "account" {
				a := cfg.Accounts["p-main"]
				a.MaxInflight = 1
				cfg.Accounts["p-main"] = a
			} else {
				a := cfg.Targets["a"]
				a.MaxInflight = 1
				cfg.Targets["a"] = a
			}
			s := NewServer(cfg)
			handler := s.routes()
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					w := reviewPost(t, handler, map[string]any{"model": "a", "messages": []any{}})
					if w.Code != 200 {
						t.Errorf("status %d: %s", w.Code, w.Body.String())
					}
				}()
			}
			wg.Wait()
			if peak.Load() != 1 || calls.Load() != 8 {
				t.Fatalf("peak=%d calls=%d", peak.Load(), calls.Load())
			}
			if got := s.scheduler.Stats(); got["active_leases"] != 0 || got["active_requests"] != 0 {
				t.Fatalf("scheduler leaked: %v", got)
			}
		})
	}
}

func TestReviewStreamCancellationHoldsAndReleasesLease(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"ok\":true}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	cfg := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m"})
	account := cfg.Accounts["p-main"]
	account.MaxInflight = 1
	cfg.Accounts["p-main"] = account
	s := NewServer(cfg)
	gateway := httptest.NewServer(s.routes())
	defer gateway.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, "POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"a","stream":true,"messages":[]}`))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("stream status %d", response.StatusCode)
	}
	if got := s.scheduler.Stats()["active_leases"]; got != 1 {
		t.Fatalf("stream lease not held: %d", got)
	}
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer secondCancel()
	second, _ := http.NewRequestWithContext(secondCtx, "POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"a","messages":[]}`))
	res, err := http.DefaultClient.Do(second)
	if res != nil {
		res.Body.Close()
	}
	if err == nil {
		t.Fatal("second request bypassed held stream lease")
	}
	if calls.Load() != 1 {
		t.Fatalf("concurrent stream bypass: %d calls", calls.Load())
	}
	cancel()
	response.Body.Close()
	reviewWait(t, func() bool {
		return s.scheduler.Stats()["active_leases"] == 0 && s.scheduler.Stats()["active_requests"] == 0
	})
}

func TestReviewApplyDoesNotBlockOrMixInflightRequest(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model := stringFromAny(body["model"])
		if model == "old" {
			once.Do(func() { close(started) })
			<-release
		}
		reviewCompletion(w, model, model)
	}))
	defer upstream.Close()
	cfg := testConfigWithUpstream(upstream.URL, map[string]string{"a": "old", "b": "new"})
	cfg.Routes["route"] = RouteConfig{Type: "direct", Target: "a"}
	s := NewServer(cfg)
	h := s.routes()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- reviewPost(t, h, map[string]any{"model": "route"}) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("old request never reached upstream")
	}
	cfg.Routes["route"] = RouteConfig{Type: "direct", Target: "b"}
	apply := make(chan error, 1)
	go func() { apply <- s.ApplyManifest(reviewJSON(t, cfg), "changed") }()
	select {
	case err := <-apply:
		if err != nil {
			close(release)
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("apply blocked behind network I/O")
	}
	close(release)
	old := <-result
	if !strings.Contains(old.Body.String(), `"content":"old"`) {
		t.Fatalf("mixed old request: %s", old.Body.String())
	}
	next := reviewPost(t, h, map[string]any{"model": "route"})
	if !strings.Contains(next.Body.String(), `"content":"new"`) {
		t.Fatalf("new request did not use new snapshot: %s", next.Body.String())
	}
}

func TestReviewJudgeSelectionSurvivesExecution(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m := stringFromAny(body["model"])
		mu.Lock()
		calls = append(calls, m)
		mu.Unlock()
		if m == "judge" {
			reviewCompletion(w, m, `{"target":"b","confidence":1,"scores":{"a":0,"b":1}}`)
		} else {
			reviewCompletion(w, m, m)
		}
	}))
	defer upstream.Close()
	cfg := testConfigWithUpstream(upstream.URL, map[string]string{"a": "a", "b": "b", "judge": "judge"})
	cfg.RequestOverrides.Enabled = true
	always := 0.0
	zero := 0.0
	cfg.Routes["auto"] = RouteConfig{Type: "auto", Candidates: []string{"a", "b"}, Weights: SmartWeights{Judge: 1}, Judge: JudgeConfig{Target: "judge", MarginThreshold: &always, ComplexityThreshold: &zero}}
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), map[string]any{"model": "auto", "xrouter": map[string]any{"judge_enabled": true}})
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "b" {
		t.Fatalf("judge overridden: %d %s", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, ",") != "judge,b" {
		t.Fatalf("calls %v", calls)
	}
}

func TestReviewHTTPRewrittenBodyLength(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		io.WriteString(w, body)
	}))
	defer upstream.Close()
	cfg := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m"})
	cfg.RequestOverrides.Enabled = true
	s := NewServer(cfg)
	gateway := httptest.NewServer(s.routes())
	defer gateway.Close()
	response, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"a","xrouter":{"explain":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || !json.Valid(body) || !strings.Contains(string(body), `"xrouter"`) {
		t.Fatalf("broken body: %d %s", response.StatusCode, body)
	}
	if response.ContentLength != int64(len(body)) {
		t.Fatalf("length=%d actual=%d", response.ContentLength, len(body))
	}
}

func TestReviewActualEventsCorrelateAndOmitContent(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reviewCompletion(w, "m", "REVIEW_PRIVATE_RESPONSE") }))
	defer upstream.Close()
	s := NewServer(testConfigWithUpstream(upstream.URL, map[string]string{"a": "m"}))
	sink := NewBoundedRecordingSink(100)
	s.SetEventSink(sink)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"a","messages":[{"role":"user","content":"REVIEW_PRIVATE_PROMPT"}]}`))
	r.Header.Set("x-request-id", "review-correlation")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	seen := map[string]bool{}
	for _, e := range sink.Events() {
		raw, _ := json.Marshal(e)
		if bytes.Contains(raw, []byte("REVIEW_PRIVATE")) {
			t.Fatalf("event includes content: %s", raw)
		}
		var v map[string]any
		_ = json.Unmarshal(raw, &v)
		if v["request_id"] != "review-correlation" || v["runtime_revision"] != s.CurrentRevision().RevisionID {
			t.Fatalf("uncorrelated event: %s", raw)
		}
		seen[stringFromAny(v["event_type"])] = true
		if a, ok := e.(*AttemptEvent); ok {
			if a.AttemptID == "" || a.AccountID == "" || a.Protocol != "chat" || a.WorkClass != "essential" {
				t.Fatalf("incomplete attempt: %+v", a)
			}
		}
	}
	for _, kind := range []string{"request", "decision", "plan", "attempt"} {
		if !seen[kind] {
			t.Fatalf("missing %s event", kind)
		}
	}
}

func TestReviewSequentialCallBudgetAndRelease(t *testing.T) {
	s := NewUpstreamScheduler(SchedulerConfig{})
	s.AcquireRequest("r", 2)
	for i := 0; i < 2; i++ {
		l, err := s.AcquireLease(context.Background(), "r", fmt.Sprint(i), "t", "a", "p", WorkClassEssential)
		if err != nil {
			t.Fatal(err)
		}
		s.ReleaseLease(l)
		s.ReleaseLease(l)
	}
	if _, err := s.AcquireLease(context.Background(), "r", "3", "t", "a", "p", WorkClassEssential); !errors.Is(err, ErrRequestBudget) {
		t.Fatalf("third sequential call accepted: %v", err)
	}
	s.ReleaseRequest("r")
	if stats := s.Stats(); stats["global_inflight"] != 0 || stats["active_requests"] != 0 {
		t.Fatalf("leak %v", stats)
	}
}
func TestReviewRequestRetentionAndDoubleLeaseRelease(t *testing.T) {
	s := NewUpstreamScheduler(SchedulerConfig{})
	s.AcquireRequest("r", 3)
	if !s.RetainRequest("r") {
		t.Fatal("retain failed")
	}
	s.ReleaseRequest("r")
	l, err := s.AcquireLease(context.Background(), "r", "attempt", "t", "a", "p", WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	s.ReleaseRequest("r")
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.ReleaseLease(l) }()
	}
	wg.Wait()
	if stats := s.Stats(); stats["released"] != 1 || stats["global_inflight"] != 0 || stats["active_requests"] != 0 {
		t.Fatalf("bad release %v", stats)
	}
}
func TestReviewAdmissionQueueBound(t *testing.T) {
	a := NewRequestAdmission(AdmissionConfig{GlobalConcurrency: 1, QueueSize: 1, QueueTimeoutMS: 1000})
	if _, err := a.Acquire(context.Background(), "1", "", ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := a.Acquire(ctx, "2", "", ""); done <- err }()
	reviewWait(t, func() bool { return a.Stats()["queued"] == 1 })
	if _, err := a.Acquire(context.Background(), "3", "", ""); err == nil {
		t.Fatal("unbounded queue")
	}
	cancel()
	<-done
	a.Release("", "")
	if a.Stats()["queued"] != 0 {
		t.Fatal("queue slot leaked")
	}
}
func TestReviewRateBudgetsSurviveReload(t *testing.T) {
	cfg := testConfigWithUpstream("http://127.0.0.1:1", map[string]string{"a": "m"})
	account := cfg.Accounts["p-main"]
	account.RPM = 1
	account.TPM = 100
	cfg.Accounts["p-main"] = account
	s := NewUpstreamScheduler(SchedulerConfig{})
	s.Configure(cfg)
	l, err := s.AcquireLeaseWithTokens(context.Background(), "", "1", "a", "p-main", "p", WorkClassEssential, 60)
	if err != nil {
		t.Fatal(err)
	}
	s.SettleTokens(l, 5)
	s.ReleaseLease(l)
	s.Configure(cfg)
	if _, err := s.AcquireLeaseWithTokens(context.Background(), "", "2", "a", "p-main", "p", WorkClassEssential, 60); !errors.Is(err, ErrRateLimit) {
		t.Fatalf("reload reset RPM: %v", err)
	}
	account.RPM = 0
	cfg.Accounts["p-main"] = account
	s.Configure(cfg)
	l, err = s.AcquireLeaseWithTokens(context.Background(), "", "3", "a", "p-main", "p", WorkClassEssential, 60)
	if err != nil {
		t.Fatalf("usage settlement did not return reservation: %v", err)
	}
	s.ReleaseLease(l)
	if _, err := s.AcquireLeaseWithTokens(context.Background(), "", "4", "a", "p-main", "p", WorkClassEssential, 60); !errors.Is(err, ErrRateLimit) {
		t.Fatalf("TPM bypass: %v", err)
	}
}

func TestReviewRuntimeCLIUsesRunningServer(t *testing.T) {
	t.Setenv("REVIEW_CLI_TOKEN", "admin")
	cfg := reviewConfig(t)
	cfg.Admin.APIKeysEnv = "REVIEW_CLI_TOKEN"
	s := NewServer(cfg)
	server := httptest.NewServer(s.adminRoutes())
	defer server.Close()
	common := []string{"-admin-url", server.URL, "-admin-key-env", "REVIEW_CLI_TOKEN"}
	var out bytes.Buffer
	if err := executeRuntimeCommand("status", common, &out); err != nil || !strings.Contains(out.String(), s.CurrentRevision().RevisionID) {
		t.Fatalf("status: %v %s", err, out.String())
	}
	initial := s.CurrentRevision().RevisionID
	cfg.Routes["cli-new"] = RouteConfig{Type: "direct", Target: "openai-fast"}
	file := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(file, reviewJSON(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if err := executeRuntimeCommand("apply", append(append([]string{}, common...), "-config", file, "-expected-revision", initial), &out); err != nil {
		t.Fatal(err)
	}
	if s.CurrentRevision().RevisionID == initial {
		t.Fatal("CLI only validated, did not apply")
	}
	if err := executeRuntimeCommand("apply", append(append([]string{}, common...), "-config", file, "-expected-revision", initial), &out); err == nil {
		t.Fatal("CLI ignored conflict")
	}
	if err := executeRuntimeCommand("export", common, &out); err != nil {
		t.Fatal(err)
	}
	if err := executeRuntimeCommand("rollback", common, &out); err != nil {
		t.Fatal(err)
	}
	if s.CurrentRevision().RevisionID != initial {
		t.Fatal("CLI rollback did not reach server")
	}
}

func TestReviewStaticPlanSupportsDirectTargetsAndNoJudge(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); reviewCompletion(w, "m", "ok") }))
	defer upstream.Close()
	cfg := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m", "judge": "j"})
	cfg.Routes["auto"] = RouteConfig{Type: "auto", Candidates: []string{"a"}, Judge: JudgeConfig{Enabled: true, Target: "judge", MarginThreshold: judgeAlwaysFire()}}
	cfg.Server.StateDir = filepath.Join(t.TempDir(), "must-not-be-created")
	for _, model := range []string{"a", "auto"} {
		res, name := StaticPlan(cfg, PlanRequest{ModelID: model, APIKind: APIChat, Mode: ModePreview})
		if res.Err != nil || name != model || res.Plan.Nodes[0].TargetID != "a" {
			t.Fatalf("static plan %s: %+v %s", model, res, name)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("static plan called upstream")
	}
	if _, err := os.Stat(cfg.Server.StateDir); !os.IsNotExist(err) {
		t.Fatal("plan wrote runtime state")
	}
}
