package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 两个逻辑模型、三个部署和单独的 Judge 账号。各层的 ID 故意不同。
func scopedJudgeConfig(t *testing.T, probe func(string)) (Config, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var probes, answers atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		model := getString(body, "model")
		if model == "judge" {
			probes.Add(1)
			if probe != nil {
				probe(requestText(body, APIChat))
			}
			reviewCompletion(w, model, `{"target":"fast-model","confidence":1,"scores":{"fast-model":1}}`)
			return
		}
		answers.Add(1)
		reviewCompletion(w, model, "answer")
	}
	cfg, _, _ := twoStageCluster(t, handler, handler)
	cfg.Accounts["probe"] = cfg.Accounts["acct-fast"]
	cfg.Targets["judge"] = TargetSpec{Model: "fast-model", Account: "probe", UpstreamModel: "judge", Protocol: "chat"}
	route := cfg.Routes["auto"]
	route.Judge = JudgeConfig{Enabled: true, Target: "judge", MarginThreshold: judgeAlwaysFire(), ComplexityThreshold: judgeZeroThreshold(), TimeoutMS: 5000}
	route.Weights = SmartWeights{Quality: 0.1, Judge: 0.9}
	cfg.Routes["auto"] = route
	cfg.Admin.Enabled = true
	cfg.Admin.APIKeysEnv = "TEST_ROUTER_JUDGE_ADMIN"
	t.Setenv(cfg.Admin.APIKeysEnv, "fixture-admin")
	return cfg, &probes, &answers
}

func TestRouterJudgeProjectsOnlyEligibleTargets(t *testing.T) {
	for _, tc := range []struct {
		name       string
		subset     []string
		wantModels []string
		wantTarget string
	}{
		{"all", nil, []string{"deep-model", "fast-model"}, "fast"},
		{"targets", []string{"fast", "deep"}, []string{"deep-model", "fast-model"}, "fast"},
		{"replicas", []string{"fast", "fast-replica", "deep"}, []string{"deep-model", "fast-model"}, "fast"},
		{"ineligible replica", []string{"fast", "deep"}, []string{"deep-model"}, "deep"},
		{"empty intersection", []string{"judge"}, nil, "deep"},
		{"name collision", []string{"fast-model"}, []string{"deep-model"}, "fast-model"},
		{"disabled probe", []string{"fast", "deep"}, nil, "deep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, probes, answers := scopedJudgeConfig(t, func(prompt string) {
				var models []string
				for _, line := range strings.Split(prompt, "\n") {
					if strings.HasPrefix(line, "- ") {
						models = append(models, strings.TrimPrefix(line, "- "))
					}
				}
				if !slices.Equal(models, tc.wantModels) {
					t.Errorf("judge saw models %v, want %v", models, tc.wantModels)
				}
			})
			route := cfg.Routes["auto"]
			route.Judge.Candidates = tc.subset
			switch tc.name {
			case "ineligible replica":
				target := cfg.Targets["fast"]
				target.Protocol = "responses"
				cfg.Targets["fast"] = target
			case "name collision":
				cfg.Targets["fast-model"] = cfg.Targets["deep"]
				route.Candidates = []string{"fast", "fast-model"}
			case "disabled probe":
				account := cfg.Accounts["probe"]
				account.Enabled = boolPtr(false)
				cfg.Accounts["probe"] = account
			}
			cfg.Routes["auto"] = route
			s := regressionServer(t, cfg)
			w := reviewPost(t, s.routes(), twoStageBody())
			wantProbes := int32(0)
			if len(tc.wantModels) != 0 {
				wantProbes = 1
			}
			if w.Code != 200 || w.Header().Get("x-xrouter-target") != tc.wantTarget || probes.Load() != wantProbes || answers.Load() != 1 {
				t.Fatalf("HTTP %d target=%q probes=%d answers=%d body=%s", w.Code, w.Header().Get("x-xrouter-target"), probes.Load(), answers.Load(), w.Body.String())
			}
			if !slices.Equal(s.runtime().Config.Routes["auto"].Judge.Candidates, tc.subset) {
				t.Fatal("runtime changed the configured target IDs")
			}
			if wantProbes == 0 {
				preview := judgeAdminRequest(s.adminRoutes(), "preview")
				var got struct {
					Judge JudgeTrace `json:"judge"`
				}
				if err := json.Unmarshal(preview.Body.Bytes(), &got); err != nil || preview.Code != 200 || got.Judge.Fired || got.Judge.Reason == "" || probes.Load() != 0 || answers.Load() != 1 {
					t.Errorf("incorrect abstention in preview: %+v err=%v", got, err)
				}
			}
		})
	}
}

func TestRouterJudgeRejectsBadReferences(t *testing.T) {
	cfg, _, _ := scopedJudgeConfig(t, nil)
	route := cfg.Routes["auto"]
	for _, tc := range []struct{ target, candidate, want string }{
		{"missing", "fast", "judge.target"},
		{"judge", "fast-model", "judge.candidates"},
	} {
		route.Judge.Target, route.Judge.Candidates = tc.target, []string{tc.candidate}
		cfg.Routes["auto"] = route
		result := NewManifestCompiler().Compile(reviewJSON(t, cfg), "judge-validation")
		if result.Err == nil || !strings.Contains(result.Err.Error(), tc.want) {
			t.Errorf("bad reference accepted or wrong error: %v", result.Err)
		}
	}
}

func judgeAdminRequest(h http.Handler, operation string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/admin/v1/"+operation, strings.NewReader(`{"model":"auto","body":{"messages":[{"role":"user","content":"hello"}]}}`))
	req.Header.Set("Authorization", "Bearer fixture-admin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestRouterJudgePreviewActivation(t *testing.T) {
	for _, tc := range []struct {
		policy string
		min    float64
		status int
		probes int32
	}{
		{"never", 0, 200, 1}, {"auto", 0.95, 200, 1}, {"auto", 0.0001, 400, 0}, {"always", 0, 400, 0},
	} {
		t.Run(tc.policy, func(t *testing.T) {
			cfg, probes, answers := scopedJudgeConfig(t, nil)
			route := cfg.Routes["auto"]
			route.MultiModel, route.MoAComplexityThreshold, route.MoARoute = tc.policy, tc.min, "multi"
			cfg.Routes["auto"] = route
			cfg.Routes["multi"] = RouteConfig{Kind: "moa", References: []string{"fast"}, Aggregator: "deep"}
			admin := regressionServer(t, cfg).adminRoutes()
			if w := judgeAdminRequest(admin, "plan"); w.Code != 200 || probes.Load() != 0 || answers.Load() != 0 {
				t.Fatal("static plan", w.Code, probes.Load(), answers.Load())
			}
			w := judgeAdminRequest(admin, "preview")
			if w.Code != tc.status || probes.Load() != tc.probes || answers.Load() != 0 {
				t.Fatalf("preview HTTP %d probes=%d answers=%d", w.Code, probes.Load(), answers.Load())
			}
		})
	}
}

func TestRouterJudgePreviewPinsRevision(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	cfg, probes, answers := scopedJudgeConfig(t, func(string) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-time.After(3 * time.Second):
			t.Error("apply blocked by preview")
		}
	})
	s := regressionServer(t, cfg)
	sink := NewBoundedRecordingSink(8)
	s.SetEventSink(sink)
	admin := s.adminRoutes()
	before := s.runtime().RevisionID
	inFlight := make(chan *httptest.ResponseRecorder, 1)
	go func() { inFlight <- judgeAdminRequest(admin, "preview") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("preview never reached the judge")
	}
	account := cfg.Accounts["acct-deep"]
	account.Priority = 200
	cfg.Accounts["acct-deep"] = account
	err := s.ApplyManifest(reviewJSON(t, cfg), "changed-priority")
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	after := s.runtime().RevisionID
	for i, w := range []*httptest.ResponseRecorder{<-inFlight, judgeAdminRequest(admin, "preview")} {
		var got struct {
			Targets []string `json:"planned_targets"`
		}
		want := []string{"fast", "fast-replica"}[i]
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || len(got.Targets) == 0 || got.Targets[0] != want {
			t.Errorf("preview %d target=%v want %s err=%v", i, got.Targets, want, err)
		}
	}
	var revisions []string
	for _, e := range sink.Events() {
		if attempt, ok := e.(*AttemptEvent); ok {
			revisions = append(revisions, attempt.RuntimeRevision)
		}
	}
	if before == after || !slices.Equal(revisions, []string{before, after}) || probes.Load() != 2 || answers.Load() != 0 {
		t.Fatalf("preview revisions=%v want %s then %s probes=%d answers=%d", revisions, before, after, probes.Load(), answers.Load())
	}
}
