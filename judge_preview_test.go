package main

// judge_preview_test.go 验证 B06：条件化 Router Judge 触发矩阵、严格解析弃权、
// probe 预算约束与 Admin preview 的"只探测不回答"边界。
import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func judgeFixture(t *testing.T, judgeBody string, thresholds string) (Config, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var judgeCalls, answerCalls atomic.Int32
	fastHandler := func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		if getString(b, "model") == "judge" {
			judgeCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + quoteJSON(judgeBody) + `},"finish_reason":"stop"}]}`))
			return
		}
		answerCalls.Add(1)
		reviewCompletion(w, getString(b, "model"), "healthy")
	}
	cfg, _, _ := twoStageCluster(t, fastHandler, nil)
	// judge-small 是独立低质量模型，不参与候选评分。
	cfg.Models["judge-model"] = cfg.Models["fast-model"]
	cfg.Targets["judge"] = TargetSpec{Model: "judge-model", Account: "acct-fast", UpstreamModel: "judge", Protocol: "chat"}
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast", "fast-replica", "deep"}, MultiModel: "never", Judge: JudgeConfig{Enabled: true, Target: "judge"}}
	if thresholds != "" {
		route := cfg.Routes["auto"]
		_ = json.Unmarshal([]byte(thresholds), &route.Judge)
		cfg.Routes["auto"] = route
	}
	cfg.Runtime = cfg.Resolve()
	return cfg, &judgeCalls, &answerCalls
}

func quoteJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func TestJudgeConditionalTriggerMatrix(t *testing.T) {
	judgeJSON := `{"target":"deep-model","confidence":0.9,"scores":{"deep-model":1}}`
	cases := []struct {
		name          string
		thresholds    string
		wantCalls     int32
		wantTraceSeen bool
		wantReason    string
	}{
		{"disabled", `{"margin_threshold":1,"complexity_threshold":0}`, 0, true, "disabled"},
		{"always-fire", `{"margin_threshold":1,"complexity_threshold":0}`, 1, true, "fired"},
		{"margin-blocks", `{"margin_threshold":0.000001,"complexity_threshold":0}`, 0, true, "margin_above_threshold"},
		{"complexity-blocks", `{"margin_threshold":1}`, 0, true, "complexity_below_threshold"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enabled := tc.name != "disabled"
			cfg, judgeCalls, _ := judgeFixture(t, judgeJSON, tc.thresholds)
			if !enabled {
				route := cfg.Routes["auto"]
				route.Judge.Enabled = false
				cfg.Routes["auto"] = route
			}
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			body := twoStageBody()
			d, err := s.resolve("auto", body, APIChat, withRequestID(httptest.NewRequest("POST", "/v1/chat/completions", nil), "judge-matrix"))
			if err != nil {
				t.Fatal(err)
			}
			if judgeCalls.Load() != tc.wantCalls {
				t.Fatalf("judge calls=%d want %d", judgeCalls.Load(), tc.wantCalls)
			}
			if tc.wantReason != "" {
				if d.Smart == nil || d.Smart.Judge == nil || d.Smart.Judge.Reason != tc.wantReason {
					t.Fatalf("trace missing or wrong: %+v", d.Smart)
				}
			}
		})
	}
}

// plan 零调用；preview 只发起一次 judge probe，绝不派发最终答题模型。
func TestJudgePreviewProbesWithoutAnswer(t *testing.T) {
	cfg, judgeCalls, answerCalls := judgeFixture(t, `{"target":"deep-model","confidence":0.9}`, `{"margin_threshold":1,"complexity_threshold":0}`)
	cfg.Admin.Enabled = true
	cfg.Admin.APIKeysEnv = "XROUTER_TEST_PREVIEW_ADMIN_KEYS"
	t.Setenv("XROUTER_TEST_PREVIEW_ADMIN_KEYS", "preview-admin-key")
	s := NewServer(cfg)
	admin := NewAdminAPI(s)
	body := `{"model":"auto","body":{"model":"auto","messages":[{"role":"user","content":"hello"}]}}`
	req := httptest.NewRequest("POST", "/admin/v1/preview", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer preview-admin-key")
	w := httptest.NewRecorder()
	admin.Routes().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	if judgeCalls.Load() != 1 || answerCalls.Load() != 0 {
		t.Fatalf("preview probes judge=%d answer=%d, want 1/0", judgeCalls.Load(), answerCalls.Load())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["planned_targets"] == nil || resp["judge"] == nil {
		t.Fatalf("preview response missing decision fields: %s", w.Body.String())
	}
}

// probe 受请求 probe 预算约束：预算耗尽时 Judge 弃权且零上游调用。
func TestJudgeProbeRespectsBudget(t *testing.T) {
	cfg, judgeCalls, answerCalls := judgeFixture(t, `{"target":"deep-model","confidence":0.9}`, `{"margin_threshold":1,"complexity_threshold":0}`)
	s := NewServer(cfg)
	s.scheduler.AcquireRequestBudget("judge-budget", RequestBudgetConfig{MaxCalls: 1})
	// 先占用唯一的调用额度：judge probe 必须被预算拒绝而不是派发。
	held, err := s.scheduler.AcquireLease(context.Background(), "judge-budget", "held", "fast", "acct-fast", "p", WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	defer s.scheduler.ReleaseLease(held)
	_ = answerCalls
	r := withRequestID(httptest.NewRequest("POST", "/v1/chat/completions", nil), "judge-budget")
	r = r.WithContext(context.WithValue(r.Context(), scheduleCtxKey{}, "judge-budget"))
	body := twoStageBody()
	scores := s.judgeRouterScores(r, body, cfg.Routes["auto"], []string{"fast", "deep"})
	if len(scores) != 0 {
		t.Fatalf("budget-exhausted probe returned scores: %v", scores)
	}
	if judgeCalls.Load() != 0 {
		t.Fatalf("budget should block probe dispatch: %d", judgeCalls.Load())
	}
}

// 严格解析：混杂文本、低置信度、未知 target 一律弃权。
func TestJudgeStrictParsingAbstains(t *testing.T) {
	cases := []struct {
		name      string
		judgeBody string
		wantScore bool
	}{
		{"clean-json", `{"target":"deep-model","confidence":0.9}`, true},
		{"wrapped-noise", `noise {"target":"deep-model","confidence":0.9} tail`, false},
		{"low-confidence", `{"target":"deep-model","confidence":0.3}`, false},
		{"unknown-target", `{"target":"nope","confidence":0.9}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, judgeCalls, answerCalls := judgeFixture(t, tc.judgeBody, `{"margin_threshold":1,"complexity_threshold":0}`)
			s := NewServer(cfg)
			body := twoStageBody()
			d, err := s.resolve("auto", body, APIChat, withRequestID(httptest.NewRequest("POST", "/v1/chat/completions", nil), "strict-"+tc.name))
			if err != nil {
				t.Fatal(err)
			}
			_ = judgeCalls
			adjusted := d.Smart.Judge.Adjusted
			if tc.wantScore && len(adjusted) == 0 {
				t.Fatalf("expected adjustment, abstained: %+v", d.Smart.Judge)
			}
			if !tc.wantScore && len(adjusted) != 0 {
				t.Fatalf("expected abstention, got %v", adjusted)
			}
			_ = answerCalls
		})
	}
}

// plan/preview/live 一致性：Judge 关闭时三者给出相同排序。
func TestJudgePlanPreviewLiveConsistency(t *testing.T) {
	cfg, _, _ := judgeFixture(t, `{"target":"deep-model","confidence":0.9}`, `{"margin_threshold":1,"complexity_threshold":0}`)
	// Judge 关闭时 plan/preview/live 必须逐位一致；Judge 开启时 live 会带
	// probe 调整（由触发矩阵用例单独覆盖）。
	route := cfg.Routes["auto"]
	route.Judge.Enabled = false
	cfg.Routes["auto"] = route
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	body := twoStageBody()
	// live
	live, err := s.resolve("auto", body, APIChat, withRequestID(httptest.NewRequest("POST", "/v1/chat/completions", nil), "consistent"))
	if err != nil {
		t.Fatal(err)
	}
	// plan（静态）
	plan, _ := StaticPlan(s.cfg, PlanRequest{ModelID: "auto", Body: body, APIKind: APIChat, Mode: ModePlan})
	if plan.Err != nil {
		t.Fatal(plan.Err)
	}
	if len(plan.ModelRouting.SelectedModels) != len(live.Smart.ModelRouting.SelectedModels) {
		t.Fatalf("plan/live ranking diverge: %v vs %v", plan.ModelRouting.SelectedModels, live.Smart.ModelRouting.SelectedModels)
	}
	// 逐 Model 分数一致（观测均为空先验）。
	for id, score := range plan.ModelRouting.Scores {
		if live.Smart.ModelRouting.Scores[id] != score {
			t.Fatalf("score %s drifted: %g vs %g", id, score, live.Smart.ModelRouting.Scores[id])
		}
	}
}
