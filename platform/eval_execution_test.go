package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 只有回环 Core 会看到签名请求。测试从实际签名提取 request_id，再分批归集事件。
type evalCore struct {
	t                *testing.T
	journal          collectorCore
	mu               sync.Mutex
	inputs, requests []string
	revision         string
	reply            func(http.ResponseWriter, *http.Request, int)
}

func (c *evalCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/admin/v1/routes":
		writeJSON(w, 200, map[string]any{"routes": []any{map[string]any{"id": "route", "algorithm": "two_stage_v1"}}})
	case "/admin/v1/services":
		writeJSON(w, 200, map[string]any{"services": []any{
			map[string]any{"id": "service", "route": "route", "max_calls": 4, "capability": "auto_v1", "publishable": true, "targets": []string{"private-target"}},
			map[string]any{"id": "foreign", "route": "route", "max_calls": 4, "capability": "direct_v1", "publishable": true},
		}})
	case "/admin/v1/runtime/status":
		c.mu.Lock()
		revision := c.revision
		c.mu.Unlock()
		if revision != "" {
			writeJSON(w, 200, map[string]any{"revision_id": revision})
			return
		}
		c.journal.ServeHTTP(w, r)
	case "/v1/chat/completions":
		body, _ := io.ReadAll(r.Body)
		parts := strings.Split(r.Header.Get("X-XRouter-Context"), ".")
		if len(parts) != 2 || r.Header.Get("Authorization") != "Bearer test-data-key" || r.Header.Get("Cookie") != "" {
			c.t.Error("missing managed service identity or forwarded cookie")
			w.WriteHeader(400)
			return
		}
		signed, _ := base64.RawURLEncoding.DecodeString(parts[0])
		signature, _ := base64.RawURLEncoding.DecodeString(parts[1])
		mac := hmac.New(sha256.New, []byte(strings.Repeat("s", 32)))
		mac.Write([]byte(parts[0]))
		sum := sha256.Sum256(body)
		var claims map[string]any
		var chat struct {
			Model    string
			Stream   bool
			Messages []struct{ Role, Content string }
		}
		if !hmac.Equal(signature, mac.Sum(nil)) || json.Unmarshal(signed, &claims) != nil ||
			claims["body_sha256"] != hex.EncodeToString(sum[:]) || claims["service_id"] != "service" || claims["app_id"] != "app" ||
			claims["revision"] != "rev_test" || claims["path"] != r.URL.Path || json.Unmarshal(body, &chat) != nil ||
			chat.Stream || chat.Model != "route" || len(chat.Messages) != 1 || chat.Messages[0].Role != "user" || bytes.Contains(body, []byte("hidden-expected")) {
			c.t.Error("unexpected signed identity, request content or scope")
			w.WriteHeader(400)
			return
		}
		c.mu.Lock()
		c.inputs = append(c.inputs, chat.Messages[0].Content)
		c.requests = append(c.requests, claims["request_id"].(string))
		n := len(c.inputs)
		c.mu.Unlock()
		if c.reply != nil {
			c.reply(w, r, n)
			return
		}
		// 响应 usage 与调用记录故意不同，隐含字段不应进入评测表。
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"answer-%d","reasoning_content":"not-for-storage"},"finish_reason":"stop"}],"usage":{"total_tokens":999}}`, n)
	default:
		c.journal.ServeHTTP(w, r)
	}
}

func (c *evalCore) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

func (c *evalCore) events(index int, id, class, phase, state string, tokens int) {
	c.mu.Lock()
	requestID := c.requests[index]
	c.mu.Unlock()
	c.journal.mu.Lock()
	defer c.journal.mu.Unlock()
	record := collectorRecord(len(c.journal.records)+1, id, phase)
	record["request_id"], record["work_class"], record["usage_state"] = requestID, class, state
	delete(record, "total_tokens")
	if state != "unknown" {
		record["total_tokens"] = tokens
	}
	c.journal.records = append(c.journal.records, record)
}

type evalFixture struct {
	s      *Server
	core   *evalCore
	key    string
	cookie *http.Cookie
	path   string
}

func newEvalFixture(t *testing.T) *evalFixture {
	t.Helper()
	c := &evalCore{t: t}
	s := testPlatform(t, c)
	key := protocolApplication(t, s)
	cookie := adminLogin(t, s)
	if _, err := s.db.Exec(`INSERT INTO releases(id,status,expected_revision,revision,created_at) VALUES('rel','active','','rev_test',?)`, now()); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"id": "set", "team_id": "team", "name": "Trial", "samples": []map[string]string{{"input": "first", "expected": "answer-1"}, {"input": "second", "expected": "hidden-expected"}}}
	if w := request(t, s, "POST", "/api/evaluations", input, cookie); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	return &evalFixture{s, c, key, cookie, "/api/evaluations/set"}
}

func (f *evalFixture) post(ctx context.Context, suffix string, data any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(data)
	r := httptest.NewRequestWithContext(ctx, "POST", f.path+suffix, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+f.key)
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	w := httptest.NewRecorder()
	f.s.Routes().ServeHTTP(w, r)
	return w
}

func (f *evalFixture) plan(t *testing.T) evalConfirmation {
	t.Helper()
	w := f.post(context.Background(), "/preview", map[string]any{})
	var plan evalPlan
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &plan) != nil || len(plan.Services) != 1 || plan.Services[0].ID != "service" ||
		plan.Services[0].Algorithm != "auto_v1 / two_stage_v1" || plan.Services[0].MaxCalls != 4 || plan.SampleCount != 2 || strings.Contains(w.Body.String(), "private-target") || strings.Contains(w.Body.String(), f.key) {
		t.Fatal("invalid evaluation preview", w.Code)
	}
	return evalConfirmation{plan.ID, plan.App, "service", plan.Revision, plan.Snapshot, true}
}

func TestEvalExecutionLinksLateAttemptsAndKeepsArchivedEvidence(t *testing.T) {
	f := newEvalFixture(t)
	in := f.plan(t)
	if f.core.count() != 0 {
		t.Fatal("preview dispatched")
	}
	w := f.post(context.Background(), "/execute", in)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"status":"completed"`) || f.core.count() != 2 {
		t.Fatal(w.Code, w.Body.String(), f.core.count())
	}
	if f.core.inputs[0] != "first" || f.core.inputs[1] != "second" || f.core.requests[0] == f.core.requests[1] {
		t.Fatal("sample order or request isolation")
	}
	url := "/api/eval_runs/" + in.ID
	read := func() string {
		t.Helper()
		w := request(t, f.s, "GET", url, nil, f.cookie)
		if w.Code != 200 || strings.Contains(w.Body.String(), f.key) || strings.Contains(w.Body.String(), "not-for-storage") {
			t.Fatal("evaluation record unreadable or leaked sensitive data", w.Code)
		}
		return w.Body.String()
	}
	first := read()
	for _, v := range []string{`"outcome":"answered"`, `"verdict":"pending"`, `"source":"platform"`, `"algorithm":"auto_v1 / two_stage_v1"`, `"evidence":"unavailable"`, "answer-1", "answer-2", f.core.requests[0], f.core.requests[1]} {
		if !strings.Contains(first, v) {
			t.Fatal(first, v)
		}
	}
	if strings.Contains(first, `"usage"`) || strings.Contains(first, `"verdict":"pass"`) {
		t.Fatal("invented usage or grading")
	}
	if w = f.post(context.Background(), "/execute", in); w.Code != 409 || f.core.count() != 2 {
		t.Fatal("duplicate execution", w.Code)
	}
	if w = request(t, f.s, "POST", url, map[string]any{"verdict": "pass"}, f.cookie); w.Code != 409 {
		t.Fatal("manual overwrite", w.Code)
	}
	f.core.events(0, "judge", "probe", "started", "unknown", 0)
	if err := f.s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if current := read(); !strings.Contains(current, `"pending_attempts":1`) || !strings.Contains(current, `"total_tokens":null`) {
		t.Fatal(current)
	}
	f.core.events(0, "judge", "probe", "completed", "known", 7)
	f.core.events(0, "winner", "essential", "started", "unknown", 0)
	f.core.events(0, "winner", "essential", "completed", "estimated", 5)
	f.core.events(1, "shadow", "background", "started", "unknown", 0)
	f.core.events(1, "shadow", "background", "interrupted", "unknown", 0)
	for range 2 {
		if err := f.s.collect(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	assertIngestion(t, f.s, 6, 3, 6, 7)
	for i := range 2 {
		if i == 1 {
			if n, err := f.s.archiveAttemptsBefore(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)); err != nil || n != 3 {
				t.Fatal(n, err)
			}
		}
		out := read()
		for _, v := range []string{`"known_tokens":7`, `"estimated_tokens":5`, `"unknown_attempts":1`, `"pending_attempts":0`, `"attempts":3`, `"work_class":"probe"`, `"attempt_id":"shadow"`} {
			if !strings.Contains(out, v) {
				t.Fatal(v, out)
			}
		}
	}
	if _, err := f.s.db.Exec("UPDATE releases SET status='superseded'"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(), "answer-1") || f.core.count() != 2 {
		t.Fatal("history requires active revision or replayed")
	}
}

func TestEvalRequiresConfirmationScopeAndActiveRevision(t *testing.T) {
	f := newEvalFixture(t)
	in := f.plan(t)
	for name, mutate := range map[string]func(*evalConfirmation){
		"confirmation":  func(c *evalConfirmation) { c.Confirm = false },
		"old revision":  func(c *evalConfirmation) { c.Revision = "retired" },
		"other app":     func(c *evalConfirmation) { c.App = "other" },
		"other service": func(c *evalConfirmation) { c.Service = "foreign" },
		"stale set":     func(c *evalConfirmation) { c.Snapshot = "old" },
		"bad operation": func(c *evalConfirmation) { c.ID = "other" },
	} {
		bad := in
		mutate(&bad)
		w := f.post(context.Background(), "/execute", bad)
		if w.Code != 400 && w.Code != 409 {
			t.Fatal(name, w.Code)
		}
	}
	none := *f
	none.cookie = nil
	if w := none.post(context.Background(), "/execute", in); w.Code != 401 {
		t.Fatal("no session", w.Code)
	}
	none = *f
	none.key = ""
	if w := none.post(context.Background(), "/execute", in); w.Code != 403 {
		t.Fatal("no app key", w.Code)
	}
	for _, change := range [][2]string{
		{"UPDATE teams SET enabled=0", "UPDATE teams SET enabled=1"},
		{"UPDATE projects SET enabled=0", "UPDATE projects SET enabled=1"},
		{"UPDATE apps SET enabled=0", "UPDATE apps SET enabled=1"},
		{"UPDATE api_keys SET enabled=0", "UPDATE api_keys SET enabled=1"},
		{`UPDATE api_keys SET services='["foreign"]'`, "UPDATE api_keys SET services='[]'"},
		{"DELETE FROM app_services", "INSERT INTO app_services VALUES('app','service')"},
		{"DELETE FROM team_services", "INSERT INTO team_services VALUES('team','service')"},
		{"UPDATE services SET enabled=0", "UPDATE services SET enabled=1"},
		{"UPDATE releases SET status='superseded'", "UPDATE releases SET status='active'"},
		{"UPDATE services SET route_id='unpublished'", "UPDATE services SET route_id='route'"},
		{"UPDATE users SET role='member'", "UPDATE users SET role='admin'"},
		{"UPDATE users SET role='team_admin'", "UPDATE users SET role='admin'"},
		{"UPDATE eval_datasets SET team_id='other'", "UPDATE eval_datasets SET team_id='team'"},
	} {
		if _, err := f.s.db.Exec(change[0]); err != nil {
			t.Fatal(err)
		}
		w := f.post(context.Background(), "/execute", in)
		if w.Code != 403 && w.Code != 409 {
			t.Fatal(change[0], w.Code, w.Body.String())
		}
		if _, err := f.s.db.Exec(change[1]); err != nil {
			t.Fatal(err)
		}
	}
	if f.core.count() != 0 {
		t.Fatal("invalid request dispatched")
	}
}

func TestEvalFailureAndMidRunChangesStopDispatch(t *testing.T) {
	for name, change := range map[string]string{
		"revoke grant": "DELETE FROM team_services", "disable key": "UPDATE api_keys SET enabled=0",
		"revoke manager": "UPDATE users SET role='member'", "quota": "UPDATE apps SET quota=0",
		"revision": "revision", "http failure": "503", "truncated": "bad", "tool only": "tools", "redirect": "307",
	} {
		t.Run(name, func(t *testing.T) {
			f := newEvalFixture(t)
			in := f.plan(t)
			f.core.reply = func(w http.ResponseWriter, r *http.Request, _ int) {
				switch change {
				case "revision":
					f.core.mu.Lock()
					f.core.revision = "rev_new"
					f.core.mu.Unlock()
				case "503":
					http.Error(w, "private-upstream-failure", 503)
					return
				case "bad":
					io.WriteString(w, `{"choices": [`)
					return
				case "tools":
					io.WriteString(w, `{"choices":[{"message":{"tool_calls":[{"id":"private-tool"}]}}]}`)
					return
				case "307":
					http.Redirect(w, r, r.URL.Path, 307)
					return
				default:
					if _, err := f.s.db.Exec(change); err != nil {
						t.Error(err)
					}
				}
				io.WriteString(w, `{"choices":[{"message":{"content":"first"}}]}`)
			}
			w := f.post(context.Background(), "/execute", in)
			if w.Code != 201 || !strings.Contains(w.Body.String(), `"status":"failed"`) || f.core.count() != 1 || len(f.s.inflight) != 0 {
				t.Fatal(w.Code, w.Body.String(), f.core.count())
			}
			var output string
			if err := f.s.db.QueryRow("SELECT group_concat(output||error) FROM eval_results").Scan(&output); err != nil || strings.Contains(output, "private-") {
				t.Fatal("unexpected raw response saved", err)
			}
		})
	}
}

func TestEvalOnlyAcceptsCompleteTextReplies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		choice string
		valid  bool
	}{
		{"assistant", `{"message":{"role":"assistant","content":"visible"},"finish_reason":"stop"}`, true},
		{"optional metadata omitted", `{"message":{"content":"visible"}}`, true},
		{"unused tools", `{"message":{"role":"assistant","content":"visible","tool_calls":[],"function_call":null,"refusal":null},"finish_reason":"stop"}`, true},
		{"non assistant", `{"message":{"role":"user","content":"visible"},"finish_reason":"stop"}`, false},
		{"null role", `{"message":{"role":null,"content":"visible"},"finish_reason":"stop"}`, false},
		{"legacy call", `{"message":{"role":"assistant","content":"visible","function_call":{"name":"f","arguments":"{}"}},"finish_reason":"stop"}`, false},
		{"unfinished legacy call", `{"message":{"role":"assistant","content":"visible","function_call":{"name":"f","arguments":"{}"}},"finish_reason":null}`, false},
		{"null finish", `{"message":{"role":"assistant","content":"visible"},"finish_reason":null}`, false},
		{"empty finish", `{"message":{"role":"assistant","content":"visible"},"finish_reason":""}`, false},
		{"truncated", `{"message":{"role":"assistant","content":"visible"},"finish_reason":"length"}`, false},
		{"tools with text", `{"message":{"role":"assistant","content":"visible","tool_calls":[{"id":"t"}]},"finish_reason":"stop"}`, false},
		{"refused", `{"message":{"role":"assistant","content":"visible","refusal":"declined"},"finish_reason":"stop"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEvalFixture(t)
			f.core.reply = func(w http.ResponseWriter, _ *http.Request, _ int) {
				fmt.Fprintf(w, `{"choices":[%s]}`, tc.choice)
			}
			in := f.plan(t)
			w := f.post(context.Background(), "/execute", in)
			wantStatus, wantOutcome, wantOutput, n := "failed", "failed", "", 1
			if tc.valid {
				wantStatus, wantOutcome, wantOutput, n = "completed", "answered", "visible", 2
			}
			if w.Code != 201 || !strings.Contains(w.Body.String(), `"status":"`+wantStatus+`"`) || f.core.count() != n {
				t.Fatalf("expected %s with %d dispatches, got %d and %s", wantStatus, n, f.core.count(), w.Body.String())
			}
			var got int
			if err := f.s.db.QueryRow("SELECT count(*) FROM eval_results WHERE run_id=? AND outcome=? AND output=?", in.ID, wantOutcome, wantOutput).Scan(&got); err != nil || got != n {
				t.Fatal("wrong recorded outcome or output", got, err)
			}
		})
	}
}

func TestEvalCancellationAndDuplicateWhileInFlight(t *testing.T) {
	for _, mode := range []string{"cancel", "disconnect", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			f := newEvalFixture(t)
			in := f.plan(t)
			started, canceled := make(chan struct{}), make(chan struct{})
			f.core.reply = func(w http.ResponseWriter, r *http.Request, n int) {
				if n != 1 {
					http.Error(w, "unexpected replay", 500)
					return
				}
				close(started)
				<-r.Context().Done()
				close(canceled)
			}
			if mode == "deadline" {
				f.s.cfg.RequestTimeout = 500 * time.Millisecond
			}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- f.post(ctx, "/execute", in) }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("no dispatch")
			}
			url := "/api/eval_runs/" + in.ID
			if mode == "cancel" {
				if w := f.post(context.Background(), "/execute", in); w.Code != 409 {
					t.Fatal("concurrent duplicate accepted", w.Code)
				}
				if w := request(t, f.s, "DELETE", f.path, nil, f.cookie); w.Code != 409 {
					t.Fatal("deleted while running", w.Code)
				}
				if w := request(t, f.s, "POST", url, map[string]string{"verdict": "pass"}, f.cookie); w.Code != 409 {
					t.Fatal("manual write accepted", w.Code)
				}
				if w := request(t, f.s, "POST", url+"/cancel", map[string]any{}, f.cookie); w.Code != 204 {
					t.Fatal("cancel failed", w.Code)
				}
			} else if mode == "disconnect" {
				stop()
			}
			select {
			case <-canceled:
			case <-time.After(3 * time.Second):
				t.Fatal("Core was not canceled")
			}
			select {
			case w := <-done:
				want := "canceled"
				if mode == "deadline" {
					want = "failed"
				}
				if w.Code != 201 || !strings.Contains(w.Body.String(), want) || len(f.s.inflight) != 0 || f.core.count() != 1 {
					t.Fatal(w.Code, w.Body.String(), f.core.count())
				}
				if w := request(t, f.s, "POST", url+"/cancel", map[string]any{}, f.cookie); w.Code != 409 {
					t.Fatal("terminal state changed")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not return")
			}
		})
	}
}

func TestEvalV8UpgradeAndInterruptedRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previous.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{migration, migration2, migration3, migration4, migration5, migration6, migration7, migration8,
		`INSERT INTO eval_datasets VALUES('dataset','team','name','owner','old')`,
		`INSERT INTO eval_samples VALUES('sample','dataset','input','expected')`,
		`INSERT INTO eval_runs VALUES('import','dataset','team','service','v1','v2','manual','running','owner','old','')`,
		`INSERT INTO eval_results VALUES('old','import','sample','[]','legacy answer','pass','')`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	f := newEvalFixture(t)
	cfg := f.s.cfg
	cfg.DBPath = path
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT INTO eval_runs(id,dataset_id,team_id,service_id,base_revision,target_revision,algorithm,status,created_by,created_at,app_id)
		VALUES('running','dataset','team','service','v2','v2','direct_v1','running','owner','then','app');
		INSERT INTO eval_results(id,run_id,sample_id,request_id,outcome,verdict) VALUES('lost','running','sample','request','running','pending')`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err = NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		cookie := adminLogin(t, s)
		old := request(t, s, "GET", "/api/eval_runs/import", nil, cookie)
		lost := request(t, s, "GET", "/api/eval_runs/running", nil, cookie)
		if old.Code != 200 || !strings.Contains(old.Body.String(), "legacy answer") || !strings.Contains(old.Body.String(), `"source":"external"`) || !strings.Contains(old.Body.String(), `"status":"running"`) ||
			lost.Code != 200 || !strings.Contains(lost.Body.String(), `"status":"failed"`) || !strings.Contains(lost.Body.String(), `"outcome":"interrupted"`) || f.core.count() != 0 {
			t.Fatal("recovery changed legacy records, lost evidence or replayed")
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEvalV8ReusedDatasetIDDoesNotRelinkHistoricalRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reused.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{migration, migration2, migration3, migration4, migration5, migration6, migration7, migration8,
		`INSERT INTO eval_datasets VALUES('set','team','replacement','owner','2026-01-01T00:00:01Z')`,
		`INSERT INTO eval_samples VALUES('new1','set','new one',''),('new2','set','new two','')`,
		`INSERT INTO eval_runs VALUES
			('detached','set','team','svc','v1','v2','prior','running','owner','2026-01-01T00:00:01Z',''),
			('mixed','set','team','svc','v1','v2','prior','running','owner','2026-01-01T00:00:01Z',''),
			('normal','set','team','svc','v1','v2','prior','running','owner','2026-01-01T00:00:01Z',''),
			('earlier','set','team','svc','v1','v2','prior','running','owner','2026-01-01T00:00:00Z',''),
			('uncertain','set','team','svc','v1','v2','prior','running','owner','2026-01-01T00:00:01Z',''),
			('later','set','team','svc','v1','v2','prior','running','owner','2026-01-01T00:00:02Z',''),
			('other','set','another','svc','v1','v2','prior','running','owner','2026-01-01T00:00:02Z','')`,
		`INSERT INTO eval_results VALUES
			('a','detached','deleted','[]','old output','pass',''),
			('b','mixed','deleted','[]','old output','pass',''),
			('c','mixed','new1','[]','mixed output','pass',''),
			('d','normal','new1','[]','valid output','pass','')`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	f := newEvalFixture(t)
	cfg := f.s.cfg
	cfg.DBPath = path
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cookie := adminLogin(t, s)
	w := request(t, s, "GET", "/api/evaluations/set", nil, cookie)
	var detail struct {
		Runs       []struct{ ID string }
		Historical []struct{ ID string } `json:"historical_runs"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &detail) != nil {
		t.Fatal(w.Code)
	}
	bindings := map[string]string{}
	for _, run := range detail.Runs {
		bindings[run.ID] = "current"
	}
	for _, run := range detail.Historical {
		bindings[run.ID] = "historical"
	}
	if len(detail.Runs) != 2 || len(detail.Historical) != 4 || bindings["normal"] != "current" || bindings["later"] != "current" || bindings["other"] != "" {
		t.Error("incorrect dataset binding", bindings)
	}
	for _, id := range []string{"detached", "mixed", "earlier", "uncertain", "other", "normal", "later"} {
		path := "/api/eval_runs/" + id
		want := 409
		if id == "normal" || id == "later" {
			want = 201
		}
		w = request(t, s, "POST", path, map[string]any{"sample_id": "new2", "output": "appended", "verdict": "pending"}, cookie)
		if w.Code != want {
			t.Error(id, w.Code, w.Body.String())
		}
		w = request(t, s, "GET", path, nil, cookie)
		if w.Code != 200 || (want == 409 && strings.Contains(w.Body.String(), "appended")) ||
			(id == "detached" && !strings.Contains(w.Body.String(), "old output")) ||
			(id == "uncertain" && !strings.Contains(w.Body.String(), `"dataset_binding":"unverified"`)) {
			t.Error("historical run lost or incorrectly attributed", id, w.Code)
		}
	}
}

func TestEvalFaultsAndEvidenceIsolation(t *testing.T) {
	f := newEvalFixture(t)
	in := f.plan(t)
	sqlMust := func(q string) {
		t.Helper()
		if _, err := f.s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	sqlMust(`CREATE TRIGGER fail_audit BEFORE INSERT ON audit WHEN NEW.action='execute_evaluation' BEGIN SELECT RAISE(ABORT,'failed'); END`)
	if w := f.post(context.Background(), "/execute", in); w.Code != 500 || f.core.count() != 0 {
		t.Fatal("unaudited dispatch", w.Code)
	}
	sqlMust("DROP TRIGGER fail_audit")
	// 若派发意图写入失败，Core 不得收到请求，已登记的运行也不允许重放。
	sqlMust(`CREATE TRIGGER fail_intent BEFORE INSERT ON eval_results BEGIN SELECT RAISE(ABORT,'failed'); END`)
	w := f.post(context.Background(), "/execute", in)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"status":"failed"`) || f.core.count() != 0 {
		t.Fatal("unrecorded dispatch", w.Code)
	}
	sqlMust("DROP TRIGGER fail_intent")
	if w = f.post(context.Background(), "/execute", in); w.Code != 409 {
		t.Fatal("blind replay after failure", w.Code)
	}
	in = f.plan(t)
	if w = f.post(context.Background(), "/execute", in); w.Code != 201 || f.core.count() != 2 {
		t.Fatal(w.Code)
	}
	f.core.events(0, "one", "essential", "started", "unknown", 0)
	f.core.events(0, "one", "essential", "completed", "known", 9)
	sqlMust(`CREATE TRIGGER fail_link BEFORE INSERT ON eval_attempts BEGIN SELECT RAISE(ABORT,'failed'); END`)
	if err := f.s.collect(context.Background()); err == nil || f.core.journal.ackCalls != 0 {
		t.Fatal("evidence failure advanced cursor or ack")
	}
	assertIngestion(t, f.s, 0, 0, 0, 0)
	sqlMust("DROP TRIGGER fail_link")
	if err := f.s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertIngestion(t, f.s, 2, 1, 2, 9)
	// 相同的 request_id 单独出现不能授权跨应用、跨服务或跨版本归因。
	for i, field := range []string{"app_id", "service_id", "runtime_revision"} {
		f.core.events(0, fmt.Sprintf("other-%d", i), "essential", "started", "unknown", 0)
		f.core.journal.mu.Lock()
		f.core.journal.records[2+i][field] = "foreign"
		f.core.journal.mu.Unlock()
	}
	if err := f.s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.s.db.QueryRow("SELECT count(*) FROM eval_attempts").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	api := "/api/eval_runs/" + in.ID
	if w = request(t, f.s, "GET", api, nil, f.cookie); w.Code != 200 || strings.Contains(w.Body.String(), "other-") {
		t.Fatal("cross-scope evidence")
	}
	sqlMust("INSERT INTO memberships SELECT id,'team' FROM users")
	sqlMust("UPDATE users SET role='member'")
	if w = request(t, f.s, "GET", api, nil, f.cookie); w.Code != 200 || !strings.Contains(w.Body.String(), `"known_tokens":9`) {
		t.Fatal("owner denied")
	}
	sqlMust("INSERT INTO users(id,username,password_hash,role) VALUES('other','other','-','member')")
	sqlMust("UPDATE apps SET owner_id='other'")
	w = request(t, f.s, "GET", api, nil, f.cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "answer-1") || !strings.Contains(w.Body.String(), `"evidence":"restricted"`) ||
		strings.Contains(w.Body.String(), `"request_id"`) || strings.Contains(w.Body.String(), `"usage"`) || strings.Contains(w.Body.String(), `"app_id"`) {
		t.Fatal("member result did not respect usage scope")
	}
	if w = request(t, f.s, "POST", api+"/cancel", map[string]any{}, f.cookie); w.Code != 403 {
		t.Fatal("member cancel", w.Code)
	}
	sqlMust("DELETE FROM memberships")
	if w = request(t, f.s, "GET", api, nil, f.cookie); w.Code != 403 {
		t.Fatal("removed member read", w.Code)
	}
}

func TestEvalTeamManagerAndNoImplicitCapture(t *testing.T) {
	f := newEvalFixture(t)
	if _, err := f.s.db.Exec("INSERT INTO memberships SELECT id,'team' FROM users; UPDATE users SET role='team_admin'"); err != nil {
		t.Fatal(err)
	}
	in := f.plan(t)
	if w := f.post(context.Background(), "/execute", in); w.Code != 201 || f.core.count() != 2 {
		t.Fatal(w.Code)
	}
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"service","messages":[{"role":"user","content":"ordinary"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.key)
	w := httptest.NewRecorder()
	f.s.Routes().ServeHTTP(w, req)
	if w.Code != 200 || f.core.count() != 3 {
		t.Fatal("ordinary request", w.Code)
	}
	f.core.events(2, "unrelated", "essential", "started", "unknown", 0)
	f.core.events(2, "unrelated", "essential", "completed", "known", 27)
	if err := f.s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	var samples, results, links int
	if err := f.s.db.QueryRow("SELECT (SELECT count(*) FROM eval_samples),(SELECT count(*) FROM eval_results),(SELECT count(*) FROM eval_attempts)").Scan(&samples, &results, &links); err != nil || samples != 2 || results != 2 || links != 0 {
		t.Fatal(samples, results, links, err)
	}
	rows, err := queryMaps(f.s.db, "SELECT * FROM audit")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(rows)
	for _, unknown := range []string{"hidden-expected", "answer-1", "ordinary", f.key} {
		if bytes.Contains(data, []byte(unknown)) {
			t.Fatal("audit captured key or content")
		}
	}
	if w := request(t, f.s, "DELETE", f.path, nil, f.cookie); w.Code != 204 {
		t.Fatal("delete", w.Code)
	}
	if w := request(t, f.s, "POST", "/api/evaluations", map[string]any{"id": "set", "team_id": "team", "name": "replacement", "samples": []map[string]string{{"input": "item"}}}, f.cookie); w.Code != 409 {
		t.Fatal("history attached to new dataset", w.Code)
	}
}

func TestExternalEvaluationCannotBorrowOtherEvidence(t *testing.T) {
	f := newEvalFixture(t)
	w := request(t, f.s, "POST", f.path+"/runs", map[string]any{"service_id": "service", "target_revision": "rev_test"}, f.cookie)
	var run struct{ ID string }
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &run) != nil {
		t.Fatal(w.Code)
	}
	var sample string
	if err := f.s.db.QueryRow("SELECT id FROM eval_samples WHERE dataset_id='set' LIMIT 1").Scan(&sample); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO teams(id,name) VALUES('other','other');
		INSERT INTO projects(id,team_id,name) VALUES('foreign','other','foreign');
		INSERT INTO apps(id,project_id,owner_id,name) SELECT 'outside','foreign',id,'outside' FROM users`); err != nil {
		t.Fatal(err)
	}
	for _, row := range [][5]string{
		{"ok", "app", "service", "rev_test", "one"}, {"team", "outside", "service", "rev_test", "one"},
		{"service", "app", "other", "rev_test", "one"}, {"version", "app", "service", "old", "one"},
		{"different", "app", "service", "rev_test", "two"},
	} {
		if _, err := f.s.db.Exec(`INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record)
			VALUES('p',?,?,?,?,'completed',7,'known','t','2026-09',json_object('runtime_revision',?))`, row[0], row[1], row[2], row[4], row[3]); err != nil {
			t.Fatal(err)
		}
	}
	for _, ids := range [][]string{{"team"}, {"service"}, {"version"}, {"ok", "different"}, {"ok", "ok"}, {"ok", "not-found"}} {
		w = request(t, f.s, "POST", "/api/eval_runs/"+run.ID, map[string]any{"sample_id": sample, "verdict": "pass", "attempt_ids": ids}, f.cookie)
		if w.Code != 400 {
			t.Fatal("accepted unrelated evidence", ids, w.Code)
		}
	}
	// 旧登记允许同一条尝试挂在多个样本上，汇总不能重复计数。
	if _, err := f.s.db.Exec(`INSERT INTO eval_results(id,run_id,sample_id,attempt_ids,verdict)
		SELECT id,?,id,'["ok"]','pending' FROM eval_samples WHERE dataset_id='set'`, run.ID); err != nil {
		t.Fatal(err)
	}
	w = request(t, f.s, "GET", "/api/eval_runs/"+run.ID, nil, f.cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"known_tokens":7`) || !strings.Contains(w.Body.String(), `"attempts":1`) {
		t.Fatal("duplicate external references inflated usage", w.Code)
	}
}
