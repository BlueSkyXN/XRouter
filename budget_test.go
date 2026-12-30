package main

// budget_test.go 验证 B04 统一请求预算：累计调用不因释放重置、并发/probe/
// background/中间结果空间边界、请求 deadline 与服务预算校验。
import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBudgetCumulativeCallsNotReset(t *testing.T) {
	us := NewUpstreamScheduler(SchedulerConfig{})
	us.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 2})
	for i := 0; i < 2; i++ {
		lease, err := us.AcquireLease(context.Background(), "req", "att-"+string(rune('a'+i)), "t", "a", "p", WorkClassEssential)
		if err != nil {
			t.Fatal(err)
		}
		us.ReleaseLease(lease)
	}
	if _, err := us.AcquireLease(context.Background(), "req", "att-c", "t", "a", "p", WorkClassEssential); !errors.Is(err, ErrRequestBudget) {
		t.Fatalf("released concurrency refunded cumulative calls: %v", err)
	}
}

func TestBudgetParallelCap(t *testing.T) {
	us := NewUpstreamScheduler(SchedulerConfig{})
	us.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 4, MaxParallel: 1})
	l1, err := us.AcquireLease(context.Background(), "req", "att-1", "t", "a", "p", WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	defer us.ReleaseLease(l1)
	// 非等待路径（执行期实际使用的语义）在并行上限处立即拒绝。
	if _, err := us.TryAcquireLeaseWithTokens(context.Background(), "req", "att-2", "t2", "a", "p", WorkClassEssential, 0); !errors.Is(err, ErrUpstreamCapacity) {
		t.Fatalf("parallel cap not enforced: %v", err)
	}
}

func TestBudgetProbeAndBackgroundCaps(t *testing.T) {
	us := NewUpstreamScheduler(SchedulerConfig{})
	us.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 10, MaxProbeCalls: 1, MaxBackgroundCalls: 1})
	if l, err := us.AcquireLease(context.Background(), "req", "p1", "t", "a", "p", WorkClassProbe); err != nil {
		t.Fatal(err)
	} else {
		us.ReleaseLease(l)
	}
	if _, err := us.AcquireLease(context.Background(), "req", "p2", "t", "a", "p", WorkClassProbe); !errors.Is(err, ErrRequestBudget) {
		t.Fatalf("probe cap not enforced: %v", err)
	}
	// enhancement（critic/升级）不再消耗 probe 上限：第二个 enhancement 仍可派发。
	if l, err := us.AcquireLease(context.Background(), "req", "e-p1", "t", "a", "p", WorkClassEnhancement); err != nil {
		t.Fatalf("enhancement wrongly blocked by probe cap: %v", err)
	} else {
		us.ReleaseLease(l)
	}
	if l, err := us.AcquireLease(context.Background(), "req", "e-p2", "t", "a", "p", WorkClassEnhancement); err != nil {
		t.Fatalf("second enhancement blocked by probe cap: %v", err)
	} else {
		us.ReleaseLease(l)
	}
	if l, err := us.AcquireLease(context.Background(), "req", "b1", "t", "a", "p", WorkClassBackground); err != nil {
		t.Fatal(err)
	} else {
		us.ReleaseLease(l)
	}
	if _, err := us.AcquireLease(context.Background(), "req", "b2", "t", "a", "p", WorkClassBackground); !errors.Is(err, ErrRequestBudget) {
		t.Fatalf("background cap not enforced: %v", err)
	}
	// essential 不受 probe/background 上限影响。
	if _, err := us.AcquireLease(context.Background(), "req", "e1", "t", "a", "p", WorkClassEssential); err != nil {
		t.Fatalf("essential blocked by side budgets: %v", err)
	}
}

func TestBudgetIntermediateSpace(t *testing.T) {
	us := NewUpstreamScheduler(SchedulerConfig{})
	us.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 10, MaxIntermediateBytes: 100})
	lease, err := us.AcquireLease(context.Background(), "req", "att-1", "t", "a", "p", WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	us.ReserveAttemptBytes(lease, 120)
	us.ReleaseLease(lease)
	if _, err := us.AcquireLease(context.Background(), "req", "att-2", "t", "a", "p", WorkClassEssential); !errors.Is(err, ErrIntermediateSpace) {
		t.Fatalf("intermediate space cap not enforced: %v", err)
	}
}

// 服务级请求 deadline 到期后返回 504，且不再发起新的上游尝试。
func TestBudgetServiceDeadlineReturns504(t *testing.T) {
	block := make(chan struct{})
	s, cfg, _, calls := consoleFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
		reviewCompletion(w, "t", "healthy")
	}))
	if cfg.Services == nil {
		cfg.Services = map[string]ServiceSpec{}
	}
	cfg.Services["public"] = ServiceSpec{Route: "direct", Targets: []string{"t"}, MaxCalls: 4, DeadlineMS: 100}
	b, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(b, "budget-deadline"); err != nil {
		t.Fatal(err)
	}
	req := signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "direct", "messages": []any{}}, nil)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	close(block)
	if w.Code != 504 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("deadline exceeded but attempts=%d", got)
	}
}

// 并发竞争不超过 parallel 上限。
func TestBudgetConcurrentRaceRespectsParallel(t *testing.T) {
	us := NewUpstreamScheduler(SchedulerConfig{GlobalConcurrency: 100})
	us.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 8, MaxParallel: 2})
	var mu sync.Mutex
	admitted := 0
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			lease, err := us.TryAcquireLeaseWithTokens(context.Background(), "req", "att-"+string(rune('a'+idx)), "t", "a", "p", WorkClassEssential, 0)
			if err == nil {
				mu.Lock()
				admitted++
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
				us.ReleaseLease(lease)
			}
		}(i)
	}
	wg.Wait()
	if admitted > 2 {
		t.Fatalf("parallel cap exceeded under race: %d admitted", admitted)
	}
}

func TestBudgetServiceSpecValidation(t *testing.T) {
	base := func() Config {
		cfg, _, _ := twoStageCluster(t, nil, nil)
		cfg.Routes["direct"] = RouteConfig{Type: "direct", Target: "fast"}
		cfg.Services = map[string]ServiceSpec{"public": {Route: "direct", Targets: []string{"fast"}, MaxCalls: 2}}
		return cfg
	}
	cases := []struct {
		name   string
		mutate func(svc *ServiceSpec)
		want   bool
	}{
		{"valid", func(s *ServiceSpec) {
			s.MaxParallel, s.MaxProbeCalls, s.MaxBackgroundCalls, s.DeadlineMS = 2, 1, 1, 30000
		}, false},
		{"parallel-over", func(s *ServiceSpec) { s.MaxParallel = 3 }, true},
		{"parallel-negative", func(s *ServiceSpec) { s.MaxParallel = -1 }, true},
		{"probe-negative", func(s *ServiceSpec) { s.MaxProbeCalls = -1 }, true},
		{"background-negative", func(s *ServiceSpec) { s.MaxBackgroundCalls = -1 }, true},
		{"probe-over", func(s *ServiceSpec) { s.MaxProbeCalls = 3 }, true},
		{"background-over", func(s *ServiceSpec) { s.MaxBackgroundCalls = 5 }, true},
		{"deadline-over", func(s *ServiceSpec) { s.DeadlineMS = 600001 }, true},
		{"bytes-over", func(s *ServiceSpec) { s.MaxIntermediateBytes = 1<<30 + 1 }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			svc := cfg.Services["public"]
			tc.mutate(&svc)
			cfg.Services["public"] = svc
			raw, _ := json.Marshal(cfg)
			result := NewManifestCompiler().Compile(raw, "test")
			if (result.Err != nil) != tc.want {
				t.Fatalf("error=%v wantErr=%v", result.Err, tc.want)
			}
		})
	}
}

// 单位换算与未知/零价语义：unit_tokens 显式换算不静默变化；known:true 且零费率
// 才是明确免费；未知价率在配置上限时保守拒绝。
func TestCostEstimateUnitsAndUnknowns(t *testing.T) {
	target := ResolvedTarget{Pricing: PricingSpec{Known: boolPtr(true), CostIn: 1, CostOut: 0, Currency: "USD"}}
	if milli, ok := attemptCostMilli(target, 1000, 0); !ok || milli != 1000 {
		t.Fatalf("unit default: %d %v", milli, ok)
	}
	target.Pricing.UnitTokens = 1000000
	if milli, ok := attemptCostMilli(target, 1000000, 0); !ok || milli != 1000 {
		t.Fatalf("explicit 1M unit must convert, not silently change: %d %v", milli, ok)
	}
	free := ResolvedTarget{Pricing: PricingSpec{Known: boolPtr(true), CostIn: 0, CostOut: 0}}
	if milli, ok := attemptCostMilli(free, 1000, 1000); !ok || milli != 0 {
		t.Fatalf("known zero rate is explicitly free: %d %v", milli, ok)
	}
	unknown := ResolvedTarget{Pricing: PricingSpec{Known: boolPtr(false)}}
	if _, ok := attemptCostMilli(unknown, 1000, 1000); ok {
		t.Fatal("unknown pricing must not estimate")
	}
}

// 配置成本上限时：已知价率按预留执行；未知价率保守拒绝派发；缺 usage 保留预留。
func TestCostCapReserveAndSettle(t *testing.T) {
	us := NewUpstreamScheduler(SchedulerConfig{})
	us.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 10, MaxRequestCostMilli: 1500})
	us.AcquireRequest("capless", 10)
	// 并发预留冲突：累计不超过上限。
	if !us.ReserveCost("req", 1000) {
		t.Fatal("first reserve rejected")
	}
	if us.ReserveCost("req", 1000) {
		t.Fatal("over-cap reserve accepted")
	}
	us.SettleCost("req", 1000, 200) // 实际用量替换预留
	if _, committed := us.CostBudget("req"); committed != 200 {
		t.Fatalf("settle mismatch: %d", committed)
	}
	// 缺 usage：预留不返还。
	us.ReserveCost("req", 800)
	if _, committed := us.CostBudget("req"); committed != 1000 {
		t.Fatalf("missing usage must keep reserve: %d", committed)
	}
	_ = us.AcquireRequest // silence potential unused warning
}

// 预算不足时 auto 计划裁剪为 single_strong（保留最终写手），Flow 计划明确失败。
// 服务发布门禁仍 Direct-only（B08 前的正确行为），因此直接驱动执行器验证。
func TestBudgetTrimVariants(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, nil)
	s := NewServer(cfg)
	body := twoStageBody()
	decision, err := s.resolve("auto", body, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil {
		t.Fatal(err)
	}
	plan := s.planner.CompileResolvedPlan(decision)
	if planWorstCalls(plan) != 3 {
		t.Fatalf("fixture plan worst calls=%d want 3", planWorstCalls(plan))
	}
	s.scheduler.AcquireRequestBudget("trim-req", RequestBudgetConfig{MaxCalls: 1})
	ctx := context.WithValue(context.Background(), scheduleCtxKey{}, "trim-req")
	result := s.executor.Execute(ctx, plan, body, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil), ExecModeNormal)
	if result.Err != nil || result.FinalResult == nil || result.FinalResult.TargetName != "deep" {
		t.Fatalf("trimmed execution failed: %+v", result)
	}
	if plan.Variant != "single_strong" || len(plan.Nodes) != 1 {
		t.Fatalf("variant trim not applied: variant=%s nodes=%d", plan.Variant, len(plan.Nodes))
	}
	if deepHits.Load() != 1 || fastHits.Load() != 0 {
		t.Fatalf("trim did not confine dispatch: deep=%d fast=%d", deepHits.Load(), fastHits.Load())
	}

	// Flow 计划：trimPlanToBudget 必须拒绝假裁剪（Flow 的安全裁剪语义由 M3 实现）。
	flowPlan := &TypedPlan{PlanType: "moa", Nodes: []PlanNode{{NodeID: "ref_0", NodeType: "invoke"}, {NodeID: "aggregate", NodeType: "reduce"}}}
	if _, ok := trimPlanToBudget(flowPlan, 1); ok {
		t.Fatal("flow plan must not be trimmed by the direct/auto ladder")
	}
}

// 回归：准入排队等待必须消耗请求 deadline；排队中到期返回 504（队列自身
// 超时仍是 429）。
func TestBudgetDeadlineIncludesAdmissionQueue(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	s, cfg, _, _ := consoleFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-release
		reviewCompletion(w, "t", "healthy")
	}))
	t.Cleanup(func() { close(release) })
	if cfg.Services == nil {
		cfg.Services = map[string]ServiceSpec{}
	}
	cfg.Services["public"] = ServiceSpec{Route: "direct", Targets: []string{"t"}, MaxCalls: 8, DeadlineMS: 150}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyManifest(b, "queue-deadline"); err != nil {
		t.Fatal(err)
	}
	// 收紧准入：单个并发槽位，排队槽 1 个。
	s.admission = NewRequestAdmission(AdmissionConfig{GlobalConcurrency: 1, QueueSize: 1, QueueTimeoutMS: 5000})

	// 第一个请求占满唯一的并发槽（阻塞在上游）。
	go func() {
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "direct", "messages": []any{}}, nil))
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("blocker never reached upstream: %d", calls.Load())
	}

	// 第二个请求进入排队；150ms deadline 在排队期间到期 → 504。
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "direct", "messages": []any{}}, nil))
	if w.Code != 504 {
		t.Fatalf("queued deadline expiry status=%d body=%s", w.Code, w.Body.String())
	}
}

// 回归：结算只认真实存在的 usage。缺 usage 保留预留（不退回）；Chat 的
// prompt/completion 与 Responses 的 input/output 两种用量格式都要能结算。

// 回归：中间空间预算在读路径生效——响应超过请求剩余预算时按失败尝试处理
// （ErrIntermediateSpace），不再先完整读入内存后照常返回 200。
func TestBudgetIntermediateSpaceBoundsReadPath(t *testing.T) {
	big := strings.Repeat("x", 4096)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + big + `"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	t.Cleanup(up.Close)
	cfg := testConfigWithUpstream(up.URL, map[string]string{"t": "t"})
	s := NewServer(cfg)
	body := map[string]any{"model": "t", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)

	// 预算 64 字节：响应必然超限，读取被硬上界截断为失败尝试。
	s.scheduler.AcquireRequestBudget("bytes-req", RequestBudgetConfig{MaxCalls: 4, MaxIntermediateBytes: 64})
	ctx := context.WithValue(context.Background(), scheduleCtxKey{}, "bytes-req")
	res := s.callTargetWithLease(ctx, "t", APIChat, body, req, WorkClassEssential)
	if res.Err == nil || !errors.Is(res.Err, ErrIntermediateSpace) {
		t.Fatalf("oversized response must fail with intermediate space error: err=%v status=%d len=%d", res.Err, res.Status, len(res.Body))
	}

	// 宽裕预算：同一响应正常返回 200。
	s.scheduler.AcquireRequestBudget("roomy-req", RequestBudgetConfig{MaxCalls: 4, MaxIntermediateBytes: 1 << 20})
	ctx2 := context.WithValue(context.Background(), scheduleCtxKey{}, "roomy-req")
	res2 := s.callTargetWithLease(ctx2, "t", APIChat, body, req, WorkClassEssential)
	if res2.Err != nil || res2.Status != 200 || len(res2.Body) <= 64 {
		t.Fatalf("roomy budget must pass: err=%v status=%d len=%d", res2.Err, res2.Status, len(res2.Body))
	}
}
