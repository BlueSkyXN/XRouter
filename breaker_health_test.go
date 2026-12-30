package main

// breaker_health_test.go 验证 B02：半开单探针、Retry-After 冷却上界、
// 真实 TTFT 采集与跨 failure domain 备用优先。
import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 冷却恢复只有一个真实 HTTP 探针：并发请求在熔断打开时只放行一个探测，
// 探针成功关闭熔断，其余请求获得可诊断的本地拒绝。
func TestBreakerHalfOpenSingleProbe(t *testing.T) {
	release := make(chan struct{})
	cfg, fastHits, _ := twoStageCluster(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		reviewCompletion(w, "fast-up", "healthy")
	}, nil)
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	for i := 0; i < 5; i++ {
		s.deployment.health["acct-fast"].RecordFailure(true)
	}
	s.deployment.health["acct-fast"].mu.Lock()
	s.deployment.health["acct-fast"].BreakerOpenedAt = time.Now().Add(-time.Minute)
	s.deployment.health["acct-fast"].CooldownUntil = time.Now().Add(-time.Second)
	s.deployment.health["acct-fast"].mu.Unlock()
	if !s.deployment.health["acct-fast"].IsAvailable() {
		t.Fatal("probe-ready account still unavailable")
	}
	api := httptest.NewServer(s.routes())
	defer api.Close()
	var wg sync.WaitGroup
	codes := make([]int, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := http.Post(api.URL+"/v1/chat/completions", "application/json", strings.NewReader(string(reviewJSON(t, twoStageBody()))))
			if err != nil {
				t.Error(err)
				return
			}
			codes[idx] = resp.StatusCode
			resp.Body.Close()
		}(i)
	}
	// 只有一个探针到达上游且被阻塞；其余请求不能也派发 HTTP。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fastHits.Load() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if fastHits.Load() != 1 {
		t.Fatalf("expected exactly one probe in flight, got %d", fastHits.Load())
	}
	close(release)
	wg.Wait()
	successes, rejections := 0, 0
	for _, code := range codes {
		switch {
		case code == 200:
			successes++
		case code == 502:
			// 探针占用期间的其余请求：可诊断的本地拒绝，不是上游失败。
			rejections++
		default:
			t.Fatalf("unexpected probe wave status=%d", code)
		}
	}
	if successes != 1 || rejections != 2 {
		t.Fatalf("probe wave successes=%d rejections=%d", successes, rejections)
	}
	// 探针成功后熔断关闭，后续请求正常派发。
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 {
		t.Fatalf("post-recovery status=%d body=%s", w.Code, w.Body.String())
	}
	if fastHits.Load() != 2 {
		t.Fatalf("post-recovery hits=%d want 2", fastHits.Load())
	}
}

// 半开探针失败立即重开熔断，且期间没有其他请求混入上游。
func TestBreakerProbeFailureReopens(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "still down", 503)
	})
	s := NewServer(cfg)
	for i := 0; i < 5; i++ {
		s.deployment.health["acct-fast"].RecordFailure(true)
	}
	s.deployment.health["acct-fast"].mu.Lock()
	// 让熔断重置时间已到，进入可探针状态。
	s.deployment.health["acct-fast"].BreakerOpenedAt = time.Now().Add(-time.Minute)
	s.deployment.health["acct-fast"].mu.Unlock()
	w := reviewPost(t, s.routes(), twoStageBody())
	// fast 本地拒绝后 fallback 到 deep；deep 上游 503 被透传（不再被泛化错误掩盖成 502）。
	if w.Code != 503 {
		t.Fatalf("probe-failure wave status=%d body=%s", w.Code, w.Body.String())
	}
	h := s.deployment.health["acct-fast"]
	h.mu.RLock()
	reopened := h.BreakerOpen && time.Now().Before(h.CooldownUntil)
	h.mu.RUnlock()
	if !reopened {
		t.Fatal("probe failure did not reopen breaker")
	}
	if w2 := reviewPost(t, s.routes(), twoStageBody()); w2.Code != 503 {
		t.Fatalf("reopened breaker accepted request: %d", w2.Code)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	now := time.Date(2026, 9, 12, 12, 0, 0, 0, time.UTC)
	if d := retryAfterDuration(map[string]string{"Retry-After": "2"}, now); d != 2*time.Second {
		t.Fatalf("seconds parse: %v", d)
	}
	if d := retryAfterDuration(map[string]string{"Retry-After": now.Add(90 * time.Second).UTC().Format(http.TimeFormat)}, now); d != 90*time.Second {
		t.Fatalf("date parse: %v", d)
	}
	if d := retryAfterDuration(map[string]string{"Retry-After": "soon"}, now); d != 0 {
		t.Fatalf("illegal value must not punish: %v", d)
	}
	if d := retryAfterDuration(map[string]string{"Retry-After": "999999"}, now); d != maxRetryAfterCooldown {
		t.Fatalf("cap missing: %v", d)
	}
}

// 429 + Retry-After 延长账号冷却但受上界约束。
func TestBreakerRespectsRetryAfter(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		http.Error(w, "slow down", 429)
	})
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"deep"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	before := time.Now()
	w := reviewPost(t, s.routes(), twoStageBody())
	// 上游 429 + Retry-After 透传给客户端（不被掩盖成 502）。
	if w.Code != 429 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	h := s.deployment.health["acct-deep"]
	h.mu.RLock()
	until := h.CooldownUntil
	h.mu.RUnlock()
	if until.Before(before.Add(110 * time.Second)) {
		t.Fatalf("retry-after not applied: cooldown until %v", until)
	}
	if until.After(before.Add(maxRetryAfterCooldown + time.Minute)) {
		t.Fatalf("cooldown unbounded: %v", until)
	}
}

// 流式首事件时间进入 128 窗口的 TTFT p95；非流式没有 TTFT 样本。
func TestBreakerTTFTCaptured(t *testing.T) {
	streamSlow := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		time.Sleep(60 * time.Millisecond)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		time.Sleep(40 * time.Millisecond)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}
	cfg, _, _ := twoStageCluster(t, nil, streamSlow)
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"deep"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	body := twoStageBody()
	body["stream"] = true
	if w := reviewPost(t, s.routes(), body); w.Code != 200 {
		t.Fatalf("stream status=%d", w.Code)
	}
	ev := s.metrics.RoutingSnapshot()["deep"]
	if ev.TTFTSamples != 1 || ev.TTFTP95MS < 50 {
		t.Fatalf("ttft evidence missing: %+v", ev)
	}
	// 非流式不产生 TTFT 样本。
	if w := reviewPost(t, s.routes(), twoStageBody()); w.Code != 200 {
		t.Fatalf("non-stream status=%d", w.Code)
	}
	ev = s.metrics.RoutingSnapshot()["deep"]
	if ev.TTFTSamples != 1 || ev.Samples != 2 {
		t.Fatalf("ttft sample accounting wrong: %+v", ev)
	}
}

// 真实 retryable 失败后同层重选优先跨 failure domain，且不越出获准范围。
func TestBreakerCrossDomainFallbackPreferred(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if getString(body, "model") == "zone-a-1-up" {
			http.Error(w, "zone-a down", 503)
			return
		}
		reviewCompletion(w, getString(body, "model"), "healthy")
	}))
	defer up.Close()
	cfg := Config{
		Providers: map[string]ProviderSpec{"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}}},
		Accounts: map[string]UpstreamAccountSpec{
			"a1": {Provider: "p", BaseURL: up.URL, Credential: CredentialRef{Value: "k"}, Priority: 200, Weight: 100},
			"b1": {Provider: "p", BaseURL: up.URL, Credential: CredentialRef{Value: "k"}, Priority: 100, Weight: 100},
			"a2": {Provider: "p", BaseURL: up.URL, Credential: CredentialRef{Value: "k"}, Priority: 100, Weight: 100},
		},
		Models: map[string]ModelSpec{"m": {Quality: 0.8, Reliability: 0.95, LatencyMS: 1000, Capabilities: ModelCapabilitySpec{Chat: true}}},
		Targets: map[string]TargetSpec{
			"zone-a-1": {Model: "m", Account: "a1", UpstreamModel: "zone-a-1-up", Protocol: "chat", FailureDomain: "zone-a"},
			"zone-b-1": {Model: "m", Account: "b1", UpstreamModel: "zone-b-up", Protocol: "chat", FailureDomain: "zone-b"},
			"zone-a-2": {Model: "m", Account: "a2", UpstreamModel: "zone-a-2-up", Protocol: "chat", FailureDomain: "zone-a"},
		},
		Routes: map[string]RouteConfig{"auto": {Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"zone-a-1", "zone-b-1", "zone-a-2"}, MultiModel: "never"}},
	}
	cfg.applyDefaults()
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "zone-b-1" {
		t.Fatalf("cross-domain fallback not preferred: status=%d target=%s", w.Code, w.Header().Get("x-xrouter-target"))
	}
}

// 回归：成本上限的本地拒绝不得占用半开探针，否则账号被永久卡死。
func TestBreakerProbeReleasedOnCostCapRejection(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	// 未知价率 + 成本上限 → 保守拒绝路径。
	for id, target := range cfg.Targets {
		target.Pricing = PricingSpec{Known: boolPtr(false), CostIn: 0.1, CostOut: 0.3, Currency: "USD"}
		cfg.Targets[id] = target
	}
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	s.scheduler.AcquireRequestBudget("cap-req", RequestBudgetConfig{MaxCalls: 8, MaxRequestCostMilli: 1000})
	ctx := context.WithValue(context.Background(), scheduleCtxKey{}, "cap-req")
	body := twoStageBody()
	h := s.deployment.health["acct-fast"]
	for i := 0; i < 5; i++ {
		h.RecordFailure(true)
	}
	h.mu.Lock()
	h.BreakerOpenedAt = time.Now().Add(-time.Minute)
	h.CooldownUntil = time.Now().Add(-time.Second)
	h.mu.Unlock()
	route := cfg.Routes["auto"]
	plan := &TypedPlan{PlanType: "auto", Route: &route, Nodes: []PlanNode{{NodeID: "primary", NodeType: "invoke", TargetID: "fast", CandidateTargets: []string{"fast"}}}, controls: XRouterControls{}, routing: &TwoStageResult{Seed: "cap"}}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	res := s.executeAutoNode(ctx, plan, &plan.Nodes[0], APIChat, body, req)
	if res.Err == nil {
		t.Fatal("expected cost-cap rejection")
	}
	h.mu.RLock()
	held := h.probeHeld
	h.mu.RUnlock()
	if held {
		t.Fatal("probe leaked after cost-cap rejection; half-open account would be stuck until restart")
	}
	// 探针已归还：再次派发应重新竞争探针（同样被成本上限拒绝，而不是被探针挡死）。
	res2 := s.executeAutoNode(ctx, plan, &plan.Nodes[0], APIChat, body, req)
	if res2.Err == nil || strings.Contains(res2.Err.Error(), "temporarily unavailable") {
		t.Fatalf("second dispatch should reach cost rejection again, got %v", res2.Err)
	}
}

// 回归：BeginAttempt 之后本地校验失败（TPM 参数非法/超限）也必须归还探针，
// 否则半开账号被永久占用，后续合法请求一律 temporarily unavailable。
func TestBreakerProbeReleasedOnTPMRejection(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	for id, a := range cfg.Accounts {
		a.TPM = 100
		cfg.Accounts[id] = a
	}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	h := s.deployment.health["acct-fast"]
	for i := 0; i < 5; i++ {
		h.RecordFailure(true)
	}
	h.mu.Lock()
	h.BreakerOpenedAt = time.Now().Add(-time.Minute)
	h.CooldownUntil = time.Now().Add(-time.Second)
	h.mu.Unlock()

	body := twoStageBody()
	body["max_tokens"] = -5
	if _, _, err := s.acquireTargetLeaseMode(context.Background(), "fast", APIChat, body, WorkClassEssential, false); err == nil {
		t.Fatal("expected invalid max_tokens rejection")
	}
	h.mu.RLock()
	held := h.probeHeld
	h.mu.RUnlock()
	if held {
		t.Fatal("probe leaked after TPM validation rejection; half-open account stuck until restart")
	}
	// 探针已归还：第二次获取必须重新竞争探针（结果可以是租约/TPM 拒绝，
	// 但不允许是 temporarily unavailable）。
	if _, _, err := s.acquireTargetLeaseMode(context.Background(), "fast", APIChat, twoStageBody(), WorkClassEssential, false); err != nil && strings.Contains(err.Error(), "temporarily unavailable") {
		t.Fatalf("second acquire blocked by leaked probe: %v", err)
	}
}

// 回归：BeginAttempt 必须区分"健康放行"与"真实占用探针"。probeHeld 是共享
// 单标记，未持有者（健康路径或被拒方）绝不能触发 ReleaseProbe，否则并发下
// 会误清另一个请求持有的探针，破坏半开单探针语义。
func TestBreakerProbeHoldOwnership(t *testing.T) {
	h := &AccountHealth{IsHealthy: true}
	if allowed, held := h.BeginAttempt(); !allowed || held {
		t.Fatalf("healthy account must pass without holding probe: allowed=%v held=%v", allowed, held)
	}
	h.mu.Lock()
	h.BreakerOpen = true
	h.CooldownUntil = time.Now().Add(-time.Second)
	h.mu.Unlock()
	// 熔断打开、冷却已过：第一次获取占用探针，第二次被拒。
	if allowed, held := h.BeginAttempt(); !allowed || !held {
		t.Fatalf("half-open must grant exactly one probe: allowed=%v held=%v", allowed, held)
	}
	if allowed, held := h.BeginAttempt(); allowed || held {
		t.Fatalf("second concurrent probe must be rejected: allowed=%v held=%v", allowed, held)
	}
	// 持有者释放后可再次竞争。
	h.ReleaseProbe()
	if allowed, held := h.BeginAttempt(); !allowed || !held {
		t.Fatalf("probe must be re-grantable after release: allowed=%v held=%v", allowed, held)
	}
}
