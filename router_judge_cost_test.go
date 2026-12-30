package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestRouterJudgeCostLeavesAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cap        int64
		probeLimit int
		kind       APIKind
		protocol   APIKind
		stream     bool
		wantProbe  bool
	}{
		{"answer only", 10, 1, APIChat, APIChat, false, false},
		{"exact", 11, 1, APIChat, APIChat, false, true},
		{"costlier judge choice", 11, 1, APIChat, APIChat, false, false},
		{"unpriced judge choice", 11, 1, APIChat, APIChat, false, false},
		{"free probe", 10, 1, APIChat, APIChat, false, true},
		{"two answer choices", 20, 1, APIChat, APIChat, false, false},
		{"missing usage keeps full reservation", 11, 10, APIChat, APIChat, false, false},
		{"both reservations fit", 20, 10, APIChat, APIChat, false, true},
		{"stream", 10, 1, APIChat, APIChat, true, false},
		{"native", 10, 1, APIResponses, APIResponses, false, false},
		{"native stream", 11, 1, APIResponses, APIResponses, true, true},
		{"shim", 10, 1, APIResponses, APIChat, false, false},
		{"shim exact", 11, 1, APIResponses, APIChat, false, true},
		{"no cap", 0, 10, APIChat, APIChat, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, cfg, _, calls := consoleFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					t.Error(err)
					return
				}
				switch {
				case getString(b, "model") == "judge":
					fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, `{"target":"other","confidence":1}`)
				case getBool(b, "stream"):
					w.Header().Set("Content-Type", "text/event-stream")
					if tc.kind == APIChat {
						fmt.Fprint(w, streamChatStart, streamChatEnd)
					} else {
						fmt.Fprint(w, streamResponseStart)
					}
				case tc.protocol == APIResponses:
					io.WriteString(w, `{"status":"completed","output_text":"answer"}`)
				default:
					reviewCompletion(w, getString(b, "model"), "answer")
				}
			}))
			cfg.Models["other"] = cfg.Models["model"]
			for _, name := range []string{"a", "b", "judge"} {
				v := cfg.Targets["t"]
				v.UpstreamModel, v.Protocol = name, string(tc.protocol)
				v.Pricing = PricingSpec{CostOut: 1, UnitTokens: 1000, Currency: "USD"}
				if name == "b" {
					v.Model = "other"
					switch tc.name {
					case "costlier judge choice":
						v.Pricing.CostOut = 2
					case "unpriced judge choice":
						v.Pricing = PricingSpec{}
					}
				}
				if name == "judge" {
					v.Protocol = "chat"
					v.ExtraBody = map[string]any{"max_tokens": tc.probeLimit}
					if tc.name == "free probe" {
						v.Pricing = PricingSpec{Known: boolPtr(true)}
					}
				} else if tc.name == "two answer choices" {
					v.ExtraBody = map[string]any{"n": 2}
				}
				cfg.Targets[name] = v
			}
			judge := JudgeConfig{Enabled: true, Target: "judge", Candidates: []string{"a", "b"}, MarginThreshold: judgeAlwaysFire(), ComplexityThreshold: judgeZeroThreshold()}
			cfg.Routes["auto"] = RouteConfig{Type: "auto", Algorithm: twoStageVersion, Candidates: []string{"a", "b"}, MultiModel: "never", Judge: judge}
			cfg.Services = map[string]ServiceSpec{"public": {Route: "auto", Targets: []string{"a", "b", "judge"}, MaxCalls: 2, MaxProbeCalls: 1, MaxRequestCostMilli: tc.cap}}
			if err := s.ApplyManifest(reviewJSON(t, cfg), "probe-cost"); err != nil {
				t.Fatal(err)
			}
			path := "/v1/chat/completions"
			body := map[string]any{"model": "auto", "messages": []any{}, "max_tokens": 10, "stream": tc.stream}
			if tc.kind == APIResponses {
				path = "/v1/responses"
				body = map[string]any{"model": "auto", "input": "hello", "max_output_tokens": 10, "stream": tc.stream}
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, signedManagedRequest(t, s, path, body, nil))
			page, err := s.journal.Read(0, 10)
			if err != nil {
				t.Fatal(err)
			}
			var targets []string
			for _, record := range page.Records {
				if record.Phase == "started" {
					targets = append(targets, record.TargetID)
				}
			}
			want := []string{"a"}
			if tc.wantProbe {
				want = []string{"judge", "b"}
			}
			if w.Code != 200 || !slices.Equal(targets, want) || calls.Load() != int32(len(want)) {
				t.Errorf("HTTP %d targets=%v want=%v body=%s", w.Code, targets, want, w.Body.String())
			}
		})
	}
}
