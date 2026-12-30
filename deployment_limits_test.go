package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestAutoPreparedOutputLimit(t *testing.T) {
	for _, tc := range []struct {
		name              string
		request, upstream APIKind
		stream            bool
		key               string
		value             any
		client, window    int
		reason            string
	}{
		{"chat output", APIChat, APIChat, false, "max_completion_tokens", 100, 0, 0, "max_output_tokens.insufficient"},
		{"chat stream", APIChat, APIChat, true, "max_tokens", 100, 0, 0, "max_output_tokens.insufficient"},
		{"invalid default", APIChat, APIChat, false, "max_tokens", 1.5, 0, 0, "max_output_tokens.invalid"},
		{"same key override", APIChat, APIChat, false, "max_tokens", 100, 2, 0, ""},
		{"both chat caps", APIChat, APIChat, false, "max_completion_tokens", 100, 2, 0, "max_output_tokens.insufficient"},
		{"client over", APIChat, APIChat, false, "max_tokens", 4, 100, 0, "max_output_tokens.insufficient"},
		{"irrelevant response field", APIChat, APIChat, false, "max_output_tokens", 100, 0, 0, ""},
		{"native responses", APIResponses, APIResponses, false, "max_output_tokens", 100, 0, 0, "max_output_tokens.insufficient"},
		{"native stream", APIResponses, APIResponses, true, "max_output_tokens", 100, 0, 0, "max_output_tokens.insufficient"},
		{"native override", APIResponses, APIResponses, true, "max_output_tokens", 100, 4, 0, ""},
		{"shim default", APIResponses, APIChat, false, "max_tokens", 100, 0, 0, "max_output_tokens.insufficient"},
		{"shim override", APIResponses, APIChat, false, "max_tokens", 100, 4, 0, ""},
		{"default makes context fit", APIChat, APIChat, false, "max_tokens", 4, 0, 4, ""},
		{"default exceeds context", APIChat, APIChat, false, "max_tokens", 6, 0, 4, "context_window.insufficient"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := twoStageBody()
			key := "max_tokens"
			if tc.request == APIResponses {
				body = map[string]any{"model": "auto", "input": "question"}
				key = "max_output_tokens"
			}
			body["stream"] = tc.stream
			if tc.client > 0 {
				body[key] = tc.client
			}
			cfg, fast, deep := twoStageCluster(t, autoSuccess, autoSuccess)
			model := cfg.Models["deep-model"]
			model.MaxOutputTokens = 8
			if tc.window > 0 {
				model.ContextWindow = estimateRequestInputTokens(body) + tc.window
			}
			cfg.Models["deep-model"] = model
			for _, id := range []string{"fast", "fast-replica", "deep"} {
				target := cfg.Targets[id]
				target.Protocol = string(tc.upstream)
				if id == "deep" {
					target.ExtraBody = map[string]any{tc.key: tc.value}
				}
				cfg.Targets[id] = target
			}
			compiled := NewManifestCompiler().Compile(reviewJSON(t, cfg), "prepared-limit")
			if compiled.Err != nil {
				t.Fatal(compiled.Err)
			}
			cfg = compiled.Snapshot.Config
			plan, _ := StaticPlan(cfg, PlanRequest{ModelID: "auto", APIKind: tc.request, Body: body})
			want := "deep"
			if tc.reason != "" {
				want = "fast"
			}
			if plan.Err != nil || plan.Decision.SelectedTarget != want {
				t.Fatalf("plan=%+v err=%v want=%s", plan.Decision, plan.Err, want)
			}
			if plan.Features.MaxOutputTokens != tc.client {
				t.Fatalf("target default changed the request cap: %d", plan.Features.MaxOutputTokens)
			}
			var reason string
			for _, entry := range plan.Eligibility.Filtered {
				if entry.Target == "deep" {
					reason = entry.Reason
				}
			}
			if reason != tc.reason {
				t.Fatalf("filter=%q want=%q", reason, tc.reason)
			}
			w := postAutoRequest(t, NewServer(cfg), tc.request, body)
			if w.Code != 200 || w.Header().Get("x-xrouter-target") != want || fast.Load()+deep.Load() != 1 || (deep.Load() == 1) != (want == "deep") {
				t.Fatalf("HTTP=%d got=%q want=%s calls=%d/%d body=%s", w.Code, w.Header().Get("x-xrouter-target"), want, fast.Load(), deep.Load(), w.Body.String())
			}
		})
	}
}

func TestAutoDefaultLimitOnlyRemovesIneligibleReplica(t *testing.T) {
	for _, allInvalid := range []bool{false, true} {
		t.Run(fmt.Sprintf("all-invalid=%t", allInvalid), func(t *testing.T) {
			cfg, fast, deep := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				if numberFromAny(b["max_tokens"]) != 4 {
					t.Errorf("wrong cap sent: %v", b)
				}
				reviewCompletion(w, "fast-up", "ok")
			})
			route := cfg.Routes["auto"]
			route.Candidates = []string{"fast", "fast-replica"}
			cfg.Routes["auto"] = route
			m := cfg.Models["fast-model"]
			m.MaxOutputTokens = 8
			cfg.Models["fast-model"] = m
			for _, id := range route.Candidates {
				x := cfg.Targets[id]
				x.ExtraBody = map[string]any{"max_tokens": 100}
				if id == "fast-replica" && !allInvalid {
					x.ExtraBody["max_tokens"] = 4
				}
				cfg.Targets[id] = x
			}
			cfg.Runtime = cfg.Resolve()
			body := twoStageBody()
			plan, _ := StaticPlan(cfg, PlanRequest{ModelID: "auto", APIKind: APIChat, Body: body})
			w := postAutoRequest(t, NewServer(cfg), APIChat, body)
			if allInvalid {
				if plan.Err == nil || w.Code != 400 || fast.Load()+deep.Load() != 0 {
					t.Fatalf("infeasible model selected, HTTP=%d calls=%d/%d", w.Code, fast.Load(), deep.Load())
				}
			} else if plan.Err != nil || plan.Plan.MaxCalls != 1 || plan.Decision.SelectedTarget != "fast-replica" || w.Code != 200 || fast.Load() != 0 || deep.Load() != 1 {
				t.Fatalf("wrong replica: plan=%v status=%d fast=%d alternate=%d", plan.Decision, w.Code, fast.Load(), deep.Load())
			}
		})
	}
}
