package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimeBoundaryResponsesRefusalHistory(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			writeJSON(w, 200, map[string]any{"model": "answer", "choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": nil, "refusal": "refusal text"}, "finish_reason": "stop"}}})
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		messages := body["messages"].([]any)
		assistant := messages[1].(map[string]any)
		if assistant["role"] != "assistant" || assistant["refusal"] != "refusal text" || assistant["content"] != nil {
			t.Errorf("refusal was not restored as assistant history: %v", assistant)
		}
		reviewCompletion(w, "answer", "next answer")
	}))
	defer up.Close()
	s := NewServer(testConfigWithUpstream(up.URL, map[string]string{"answer": "answer"}))
	firstInput := map[string]any{"role": "user", "content": "first question"}
	first := boundaryPostResponses(t, s, map[string]any{"model": "answer", "input": []any{firstInput}})
	if first.Code != 200 {
		t.Fatalf("first turn failed: %d", first.Code)
	}
	var response map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	input := append([]any{firstInput}, response["output"].([]any)...)
	input = append(input, map[string]any{"role": "user", "content": "next ordinary question"})
	next := boundaryPostResponses(t, s, map[string]any{"model": "answer", "input": input})
	if next.Code != 200 || calls.Load() != 2 {
		t.Fatalf("own output cannot be replayed: first_status=%d next_status=%d upstream_calls=%d error=%s", first.Code, next.Code, calls.Load(), next.Body.String())
	}
}

func TestRuntimeBoundaryRefusalConversion(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		parts      []any
		want       map[string]any
	}{
		{"text-and-refusal", "assistant", []any{map[string]any{"type": "output_text", "text": "partial"}, map[string]any{"type": "refusal", "refusal": "declined"}}, map[string]any{"role": "assistant", "content": "partial", "refusal": "declined"}},
		{"multiple-refusals", "assistant", []any{map[string]any{"type": "refusal", "refusal": "one"}, map[string]any{"type": "refusal", "refusal": "two"}}, map[string]any{"role": "assistant", "content": nil, "refusal": "one\ntwo"}},
		{"wrong-role", "user", []any{map[string]any{"type": "refusal", "refusal": "declined"}}, nil},
		{"wrong-type", "assistant", []any{map[string]any{"type": "refusal", "refusal": 123}}, nil},
		{"missing-refusal", "assistant", []any{map[string]any{"type": "refusal"}}, nil},
		{"file-still-unsupported", "assistant", []any{map[string]any{"type": "refusal", "refusal": "declined"}, map[string]any{"type": "input_file", "file_id": "file_test"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"input": []any{map[string]any{"role": tc.role, "content": tc.parts}}}
			before := reviewJSON(t, body)
			chat, err := responsesToChatBody(body)
			if tc.want == nil {
				if err == nil {
					t.Fatal("invalid history was accepted")
				}
			} else if err != nil || !reflect.DeepEqual(chat["messages"], []any{tc.want}) {
				t.Fatalf("history=%v err=%v want=%v", chat, err, tc.want)
			}
			if string(reviewJSON(t, body)) != string(before) {
				t.Fatal("conversion mutated request history")
			}
		})
	}
	chat, err := responsesToChatBody(map[string]any{"input": []any{
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "refusal", "refusal": "declined"}}},
		map[string]any{"type": "function_call", "call_id": "call_test", "name": "lookup", "arguments": "{}"},
		map[string]any{"type": "function_call_output", "call_id": "call_test", "output": "result"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	messages := chat["messages"].([]any)
	if len(messages) != 3 || messages[0].(map[string]any)["refusal"] != "declined" || messages[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["id"] != "call_test" || messages[2].(map[string]any)["tool_call_id"] != "call_test" {
		t.Fatalf("refusal or tool history lost: %v", messages)
	}
}

func TestRuntimeBoundaryHealthIdentity(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 503, map[string]any{"error": "test failure"})
	}))
	defer up.Close()
	for _, change := range []string{"same", "priors", "endpoint", "credential", "headers", "account", "model", "protocol", "extra-body"} {
		t.Run(change, func(t *testing.T) {
			c := testConfigWithUpstream(up.URL, map[string]string{"strong": "strong", "weak": "weak"})
			t.Setenv("XROUTER_BOUNDARY_KEY", "before-test-key")
			a := c.Accounts["p-main"]
			a.Credential = CredentialRef{Env: "XROUTER_BOUNDARY_KEY"}
			c.Accounts["p-main"] = a
			s := NewServer(c)
			for _, target := range []string{"strong", "strong", "strong", "weak"} {
				if w := reviewPost(t, s.routes(), map[string]any{"model": target, "messages": []any{}}); w.Code != 503 {
					t.Fatalf("missing fixture failure: %d", w.Code)
				}
			}
			before := httptest.NewRecorder()
			s.metrics.Handler(before, nil)
			target := c.Targets["strong"]
			switch change {
			case "priors":
				m := c.Models["strong"]
				m.Quality = 0.9
				c.Models["strong"] = m
				target.Pricing.CostIn = 10
			case "endpoint":
				a.BaseURL += "/new"
			case "credential":
				t.Setenv("XROUTER_BOUNDARY_KEY", "after-test-key")
			case "headers":
				a.Headers = map[string]string{"X-Test-Account": "new"}
			case "account":
				c.Accounts["replacement"] = a
				target.Account = "replacement"
			case "model":
				target.UpstreamModel = "strong-v2"
			case "protocol":
				target.Protocol = "responses"
			case "extra-body":
				target.ExtraBody = map[string]any{"max_tokens": 128}
			}
			c.Accounts["p-main"], c.Targets["strong"] = a, target
			if err := s.ApplyManifest(reviewJSON(t, c), "change"); err != nil {
				t.Fatal(err)
			}
			wantStrong, wantWeak := 0, 1
			if change == "same" || change == "priors" {
				wantStrong = 3
			}
			if change == "endpoint" || change == "credential" || change == "headers" {
				wantWeak = 0
			}
			if strong, weak := s.metrics.TargetStats("strong").Samples, s.metrics.TargetStats("weak").Samples; strong != wantStrong || weak != wantWeak {
				t.Fatalf("samples strong=%d weak=%d want=%d,%d", strong, weak, wantStrong, wantWeak)
			}
			after := httptest.NewRecorder()
			s.metrics.Handler(after, nil)
			if before.Body.String() != after.Body.String() {
				t.Fatal("runtime replacement reset cumulative metrics")
			}
		})
	}
}

func TestRuntimeBoundaryLateHealthResults(t *testing.T) {
	for _, change := range []string{"same", "endpoint", "other-target"} {
		t.Run(change, func(t *testing.T) {
			started, release := make(chan struct{}, 3), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				started <- struct{}{}
				<-release
				writeJSON(w, 503, map[string]any{"error": "old endpoint failure"})
			}))
			defer old.Close()
			defer unblock()
			fresh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reviewCompletion(w, "new", "ok") }))
			defer fresh.Close()
			c := testConfigWithUpstream(old.URL, map[string]string{"a": "a", "b": "b"})
			s := NewServer(c)
			oldMetrics := s.metrics
			results := make(chan int, 3)
			for i := 0; i < 3; i++ {
				go func() { results <- reviewPost(t, s.routes(), map[string]any{"model": "a", "messages": []any{}}).Code }()
			}
			for i := 0; i < 3; i++ {
				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("old requests did not start")
				}
			}
			if change == "endpoint" {
				a := c.Accounts["p-main"]
				a.BaseURL = fresh.URL
				c.Accounts["p-main"] = a
			} else if change == "other-target" {
				b := c.Targets["b"]
				b.UpstreamModel = "b-new"
				c.Targets["b"] = b
			}
			applied := make(chan error, 1)
			go func() { applied <- s.ApplyManifest(reviewJSON(t, c), "change") }()
			select {
			case err := <-applied:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("apply waited for old network calls")
			}
			unblock()
			for i := 0; i < 3; i++ {
				select {
				case status := <-results:
					if status != 503 {
						t.Fatalf("old response changed: %d", status)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("old request failed to finish")
				}
			}
			want := 3
			if change == "endpoint" {
				want = 0
			}
			if oldMetrics.TargetStats("a").Samples != 3 || s.metrics.TargetStats("a").Samples != want {
				t.Fatalf("late results crossed identities: old=%d current=%d want=%d", oldMetrics.TargetStats("a").Samples, s.metrics.TargetStats("a").Samples, want)
			}
			w := httptest.NewRecorder()
			s.metrics.Handler(w, nil)
			if w.Body.Len() == 0 || s.scheduler.Stats()["acquired"] != 3 || s.scheduler.Stats()["active_leases"] != 0 {
				t.Fatal("late work lost metrics or leaked leases")
			}
		})
	}
}

func TestRuntimeBoundaryHealthRollbackAndFailedApply(t *testing.T) {
	c := testConfigWithUpstream("http://127.0.0.1:1", map[string]string{"a": "a"})
	s := NewServer(c)
	oldMetrics := s.metrics
	oldMetrics.Record("route", "a", 503, time.Millisecond)
	a := c.Accounts["p-main"]
	a.BaseURL = "http://127.0.0.1:2"
	c.Accounts["p-main"] = a
	if err := s.ApplyManifest(reviewJSON(t, c), "replacement"); err != nil {
		t.Fatal(err)
	}
	newMetrics := s.metrics
	newMetrics.Record("route", "a", 200, time.Millisecond)
	if err := s.RollbackToLastKnownGood(); err != nil {
		t.Fatal(err)
	}
	oldMetrics.Record("route", "a", 503, time.Millisecond)
	newMetrics.Record("route", "a", 503, time.Millisecond)
	if s.metrics.TargetStats("a").Samples != 0 {
		t.Fatal("rollback inherited superseded views' observations")
	}
	current := s.metrics
	current.Record("route", "a", 200, time.Millisecond)
	block := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(block, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	s.snapshots.stateDir = block
	if err := s.ApplyManifest(reviewJSON(t, c), "failed"); err == nil {
		t.Fatal("expected persistence failure")
	}
	if s.metrics != current || s.metrics.TargetStats("a").Samples != 1 {
		t.Fatal("failed apply changed active observations")
	}
}

func TestRuntimeBoundaryMetricViewRemainsBounded(t *testing.T) {
	c := testConfigWithUpstream("http://127.0.0.1:1", map[string]string{"a": "a"})
	before := c.Resolve()
	for i := 0; i < maxRuntimeTargetStats+10; i++ {
		before.Targets[fmt.Sprint(i)] = before.Targets["a"]
	}
	after := c.Resolve()
	for id, target := range before.Targets {
		after.Targets[id] = target
	}
	target := after.Targets["a"]
	target.Model = "changed"
	after.Targets["a"] = target
	m := NewMetrics()
	n := m.forRuntime(Config{Runtime: before}, Config{Runtime: after})
	n.Record("route", "a", 200, time.Millisecond)
	if n.TargetStats("a").Samples != 1 {
		t.Fatal("empty bindings crowded out the first observed target")
	}
	for i := 0; i < maxRuntimeTargetStats+10; i++ {
		m.Record("route", fmt.Sprint(i), 503, time.Millisecond)
		n.Record("route", fmt.Sprint(i), 200, time.Millisecond)
	}
	if len(m.targetStats) > maxRuntimeTargetStats+1 || len(n.targetStats) > maxRuntimeTargetStats+1 {
		t.Fatal("runtime views exceeded bounded observation storage")
	}
}

func TestRuntimeBoundaryTargetHealthAfterEndpointReplacement(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 503, map[string]any{"error": "old endpoint failure"})
	}))
	defer old.Close()
	fresh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		reviewCompletion(w, getString(body, "model"), "healthy answer")
	}))
	defer fresh.Close()
	c := testConfigWithUpstream(old.URL, map[string]string{"strong": "strong", "weak": "weak"})
	for name, quality := range map[string]float64{"strong": 0.9, "weak": 0.1} {
		model := c.Models[name]
		model.Quality = quality
		c.Models[name] = model
	}
	c.Routes["auto"] = RouteConfig{Kind: "smart_router", Candidates: []string{"strong", "weak"}, Weights: SmartWeights{Quality: 1}, MultiModel: "never"}
	s := NewServer(c)
	for i := 0; i < 3; i++ {
		w := reviewPost(t, s.routes(), map[string]any{"model": "strong", "messages": []any{}})
		if w.Code != 503 {
			t.Fatalf("fixture failure missing: %d", w.Code)
		}
	}
	account := c.Accounts["p-main"]
	account.BaseURL = fresh.URL
	c.Accounts["p-main"] = account
	if err := s.ApplyManifest(reviewJSON(t, c), "test-replacement"); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"model": "auto", "messages": []any{}}
	plan, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "auto", APIKind: APIChat, Body: body})
	if plan.Err != nil || plan.Decision.SelectedTarget != "strong" {
		t.Fatal("fixture must prefer strong without stale observations")
	}
	accountState := s.deployment.health["p-main"].Snapshot()
	adjustment := s.metrics.TargetScoreAdjustment("strong", 1000)
	w := reviewPost(t, s.routes(), body)
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "strong" {
		t.Fatalf("replacement retained old target penalty: account_failures=%v old_target_adjustment=%g static_target=strong actual_target=%s status=%d", accountState["total_failures"], adjustment, w.Header().Get("x-xrouter-target"), w.Code)
	}
}

func runtimePassthroughConfig(url string) Config {
	return Config{
		Routing: RoutingConfig{UnknownModelPolicy: "passthrough_openai"},
		Providers: map[string]ProviderSpec{
			"openai":     {Kind: "openai", Adapter: "openai_http_v1", Protocols: []string{"chat", "responses"}},
			"openrouter": {Kind: "openrouter", Adapter: "openai_compatible_http_v1", Protocols: []string{"chat"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"first":  {Provider: "openai", BaseURL: url, Credential: CredentialRef{Value: "old-mock-key"}, Priority: 100, Weight: 100},
			"second": {Provider: "openai", BaseURL: url, Credential: CredentialRef{Value: "new-mock-key"}, Priority: 50, Weight: 100},
			"router": {Provider: "openrouter", BaseURL: url, Credential: CredentialRef{Value: "router-mock-key"}, Priority: 100, Weight: 100},
		},
		Models:  map[string]ModelSpec{"fallback": {Quality: 0.1, Capabilities: ModelCapabilitySpec{Chat: true}}},
		Targets: map[string]TargetSpec{"fallback": {Model: "fallback", Account: "second", UpstreamModel: "fallback", Protocol: "chat"}},
		Routes:  map[string]RouteConfig{"auto": {Kind: "smart_router", Candidates: []string{"vendor/model", "fallback"}, Weights: SmartWeights{Quality: 1}, MultiModel: "never"}},
	}
}

func TestRuntimeBoundaryPassthroughHealthIdentity(t *testing.T) {
	for _, change := range []string{"provider-policy", "account-priority", "account-weight", "same-owner", "unrelated-endpoint"} {
		t.Run(change, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if r.Header.Get("Authorization") == "Bearer old-mock-key" {
					writeJSON(w, 503, map[string]any{"error": "old account failure"})
					return
				}
				reviewCompletion(w, getString(body, "model"), "healthy")
			}))
			defer up.Close()
			c := runtimePassthroughConfig(up.URL)
			if change == "account-weight" {
				second := c.Accounts["second"]
				second.Priority, second.Weight = 100, 50
				c.Accounts["second"] = second
			}
			s := NewServer(c)
			for i := 0; i < 3; i++ {
				if w := reviewPost(t, s.routes(), map[string]any{"model": "vendor/model", "messages": []any{}}); w.Code != 503 {
					t.Fatalf("missing fixture failure: %d", w.Code)
				}
			}
			switch change {
			case "provider-policy":
				c.Routing.UnknownModelPolicy = "passthrough_openrouter"
			case "account-priority", "account-weight":
				second := c.Accounts["second"]
				if change == "account-priority" {
					second.Priority = 200
				} else {
					second.Weight = 200
				}
				c.Accounts["second"] = second
			case "same-owner":
				first := c.Accounts["first"]
				first.Priority = 300
				c.Accounts["first"] = first
			case "unrelated-endpoint":
				router := c.Accounts["router"]
				router.BaseURL += "/unrelated"
				c.Accounts["router"] = router
			}
			if err := s.ApplyManifest(reviewJSON(t, c), "passthrough-change"); err != nil {
				t.Fatal(err)
			}
			wantSamples, wantTarget := 0, "vendor/model"
			if change == "same-owner" || change == "unrelated-endpoint" {
				wantSamples, wantTarget = 3, "fallback"
			}
			if got := s.metrics.TargetStats("vendor/model").Samples; got != wantSamples {
				t.Errorf("passthrough health samples=%d want=%d", got, wantSamples)
			}
			w := reviewPost(t, s.routes(), map[string]any{"model": "auto", "messages": []any{}})
			if w.Code != 200 || w.Header().Get("x-xrouter-target") != wantTarget {
				t.Fatalf("actual target=%s status=%d want=%s", w.Header().Get("x-xrouter-target"), w.Code, wantTarget)
			}
		})
	}
}

func TestRuntimeBoundaryLatePassthroughHealth(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, changeOwner := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/change-owner=%t", stream, changeOwner), func(t *testing.T) {
				started, release := make(chan struct{}, 3), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					started <- struct{}{}
					<-release
					writeJSON(w, 503, map[string]any{"error": "old account failure"})
				}))
				defer up.Close()
				defer unblock()
				c := runtimePassthroughConfig(up.URL)
				s := NewServer(c)
				oldMetrics := s.metrics
				results := make(chan int, 3)
				for i := 0; i < 3; i++ {
					go func() {
						results <- reviewPost(t, s.routes(), map[string]any{"model": "vendor/model", "messages": []any{}, "stream": stream}).Code
					}()
				}
				for i := 0; i < 3; i++ {
					select {
					case <-started:
					case <-time.After(2 * time.Second):
						t.Fatal("passthrough attempts did not start")
					}
				}
				if changeOwner {
					c.Routing.UnknownModelPolicy = "passthrough_openrouter"
				} else {
					a := c.Accounts["router"]
					a.BaseURL += "/unrelated"
					c.Accounts["router"] = a
				}
				if err := s.ApplyManifest(reviewJSON(t, c), "change"); err != nil {
					t.Fatal(err)
				}
				unblock()
				for i := 0; i < 3; i++ {
					select {
					case status := <-results:
						if status != 503 {
							t.Fatalf("old request status changed: %d", status)
						}
					case <-time.After(2 * time.Second):
						t.Fatal("passthrough attempt did not finish")
					}
				}
				want := 3
				if changeOwner {
					want = 0
				}
				if oldMetrics.TargetStats("vendor/model").Samples != 3 || s.metrics.TargetStats("vendor/model").Samples != want {
					t.Fatalf("late passthrough health mixed or lost: old=%d new=%d want=%d", oldMetrics.TargetStats("vendor/model").Samples, s.metrics.TargetStats("vendor/model").Samples, want)
				}
				if stats := s.scheduler.Stats(); stats["active_leases"] != 0 || stats["active_requests"] != 0 || stats["acquired"] != 3 {
					t.Fatalf("late passthrough accounting mismatch: %v", stats)
				}
			})
		}
	}
}
