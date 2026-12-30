package main

// two_stage_test.go 验证 two_stage_v1 的真实链路：逻辑 Model 投票、硬筛选、
// Pool 范围、priority/P2C 部署选择、租约竞争重选、fallback/停止语义、
// 流式 writer 提交与 Responses 单一执行路径。全部使用本地 httptest，不访问真实 provider。
import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

// twoStageCluster 构造两个逻辑 Model、三个物理部署的 Auto 集群：
// fast-model 有两个账号副本（acct-fast priority 100 / acct-deep priority 50），
// deep-model 只有 acct-deep。两个上游分开，HTTP 命中可归因。
func twoStageCluster(t *testing.T, fastHandler, deepHandler http.HandlerFunc) (Config, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	fastHits, deepHits := &atomic.Int32{}, &atomic.Int32{}
	fastUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fastHits.Add(1)
		if fastHandler != nil {
			fastHandler(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		reviewCompletion(w, getString(body, "model"), "healthy")
	}))
	deepUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deepHits.Add(1)
		if deepHandler != nil {
			deepHandler(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		reviewCompletion(w, getString(body, "model"), "healthy")
	}))
	t.Cleanup(fastUp.Close)
	t.Cleanup(deepUp.Close)
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat", "responses"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"acct-fast": {Provider: "p", BaseURL: fastUp.URL, Credential: CredentialRef{Value: "k-fast"}, Priority: 100, Weight: 100},
			"acct-deep": {Provider: "p", BaseURL: deepUp.URL, Credential: CredentialRef{Value: "k-deep"}, Priority: 50, Weight: 100},
		},
		Models: map[string]ModelSpec{
			"fast-model": {Quality: 0.55, Reliability: 0.95, LatencyMS: 1000, CacheSupportScore: 0.5,
				Capabilities: ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, Vision: true, JSON: true}},
			"deep-model": {Quality: 0.85, Reliability: 0.95, LatencyMS: 1000, CacheSupportScore: 0.5,
				Capabilities: ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, Vision: true, JSON: true}},
		},
		Targets: map[string]TargetSpec{
			"fast":         {Model: "fast-model", Account: "acct-fast", UpstreamModel: "fast-up", Protocol: "chat", Pricing: PricingSpec{CostIn: 0.1, CostOut: 0.3, Currency: "USD"}},
			"fast-replica": {Model: "fast-model", Account: "acct-deep", UpstreamModel: "fast-up", Protocol: "chat", Pricing: PricingSpec{CostIn: 0.1, CostOut: 0.3, Currency: "USD"}},
			"deep":         {Model: "deep-model", Account: "acct-deep", UpstreamModel: "deep-up", Protocol: "chat", Pricing: PricingSpec{CostIn: 0.1, CostOut: 0.3, Currency: "USD"}},
		},
		Routes: map[string]RouteConfig{
			"auto": {Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast", "fast-replica", "deep"}, MultiModel: "never"},
		},
	}
	cfg.applyDefaults()
	cfg.Runtime = cfg.Resolve()
	return cfg, fastHits, deepHits
}

func twoStageBody() map[string]any {
	return map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
}

// 同一 Model 的两个账号副本只算一个逻辑候选：3 个物理 Target 折叠成 2 个 Model 投票。
func TestTwoStageModelVotesCollapseAccountReplicas(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	s := NewServer(cfg)
	d, err := s.resolve("auto", twoStageBody(), APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil {
		t.Fatal(err)
	}
	if d.Smart == nil || len(d.Smart.Models) != 2 {
		t.Fatalf("expected 2 logical models, got %+v", d.Smart)
	}
	for _, choice := range d.Smart.Models {
		if choice.ModelID == "fast-model" && len(choice.Targets) != 2 {
			t.Fatalf("fast-model replicas collapsed incorrectly: %+v", choice)
		}
	}
	if len(d.TargetNames) != 2 {
		t.Fatalf("replica votes leaked into plan targets: %v", d.TargetNames)
	}
	if got := d.Smart.ModelRouting.SelectedModels; !reflect.DeepEqual(got, []string{"deep-model", "fast-model"}) {
		t.Fatalf("unexpected model ranking: %v", got)
	}
	// 计划上界覆盖所有物理部署尝试，而不是 Model 节点数。
	plan, _ := StaticPlan(cfg, PlanRequest{ModelID: "auto", Body: twoStageBody(), APIKind: APIChat})
	if plan.Err != nil || plan.Plan.MaxCalls != 3 {
		t.Fatalf("plan max_calls=%d want 3 covering every deployment: %+v", plan.Plan.MaxCalls, plan.Plan)
	}
}

// 硬筛选：能力、context、output 不足的模型被排除并给出原因。
func TestTwoStageHardFiltersExcludeInfeasibleModels(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	m := cfg.Models["deep-model"]
	m.Capabilities.Tools = false
	cfg.Models["deep-model"] = m
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	body := twoStageBody()
	body["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}}}
	d, err := s.resolve("auto", body, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Smart.ModelRouting.SelectedModels, []string{"fast-model"}) {
		t.Fatalf("tools-infeasible model survived: %v", d.Smart.ModelRouting.SelectedModels)
	}
	reasons := map[string]string{}
	for _, f := range d.Smart.Eligibility.Filtered {
		reasons[f.Target] = f.Reason
	}
	if reasons["deep"] != "tools_required_but_not_supported" {
		t.Fatalf("missing filter reason: %+v", d.Smart.Eligibility)
	}

	// context 不足。
	cfg, _, _ = twoStageCluster(t, nil, nil)
	m = cfg.Models["deep-model"]
	m.ContextWindow = 16
	cfg.Models["deep-model"] = m
	cfg.Runtime = cfg.Resolve()
	s = NewServer(cfg)
	long := twoStageBody()
	long["messages"] = []any{map[string]any{"role": "user", "content": strings.Repeat("hello ", 100)}}
	d, err = s.resolve("auto", long, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil || !reflect.DeepEqual(d.TargetNames, []string{"fast"}) {
		t.Fatalf("context-infeasible model survived: %v err=%v", d.TargetNames, err)
	}

	// 显式 output 上限不足。
	cfg, _, _ = twoStageCluster(t, nil, nil)
	m = cfg.Models["deep-model"]
	m.MaxOutputTokens = 8
	cfg.Models["deep-model"] = m
	cfg.Runtime = cfg.Resolve()
	s = NewServer(cfg)
	capped := twoStageBody()
	capped["max_completion_tokens"] = json.Number("64")
	d, err = s.resolve("auto", capped, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil || !reflect.DeepEqual(d.TargetNames, []string{"fast"}) {
		t.Fatalf("output-infeasible model survived: %v err=%v", d.TargetNames, err)
	}
}

// 显式 model_pool 的候选不能逃逸 Pool 范围；合法 Pool 路由只包含成员部署。
func TestTwoStagePoolScopeNotEscaped(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	cfg.Pools["pool-fast"] = PoolSpec{Kind: "model_pool", Models: []string{"fast-model"}}
	cfg.Pools["pool-fast-deploy"] = PoolSpec{Kind: "target_pool", Targets: []string{"fast", "fast-replica"}}
	m := cfg.Models["fast-model"]
	m.DeploymentPool = "pool-fast-deploy"
	cfg.Models["fast-model"] = m
	escaped := cfg
	escaped.Routes = map[string]RouteConfig{
		"bad": {Kind: "smart_router", Algorithm: twoStageVersion, ModelPool: "pool-fast", Candidates: []string{"fast", "deep"}},
	}
	raw, _ := json.Marshal(escaped)
	if result := NewManifestCompiler().Compile(raw, "test"); result.Err == nil {
		t.Fatal("pool-escaping candidate accepted")
	}
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, ModelPool: "pool-fast", MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	d, err := s.resolve("auto", twoStageBody(), APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range d.TargetNames {
		if id == "deep" {
			t.Fatalf("deployment escaped model pool: %v", d.TargetNames)
		}
	}
	if !reflect.DeepEqual(d.Smart.ModelRouting.SelectedModels, []string{"fast-model"}) {
		t.Fatalf("pool scope changed ranking: %v", d.Smart.ModelRouting.SelectedModels)
	}
}

// 最高可用 priority 层实际命中：同层高优先级账号拿到 HTTP 请求，低层不派发。
func TestTwoStageHighestPriorityTierHitsHTTP(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, nil)
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast", "fast-replica"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("x-xrouter-target"); got != "fast" {
		t.Fatalf("priority tier ignored, target=%s", got)
	}
	if fastHits.Load() != 1 || deepHits.Load() != 0 {
		t.Fatalf("hits fast=%d deep=%d, want 1/0", fastHits.Load(), deepHits.Load())
	}
}

// 满载部署在观测中不可用：派发落到同 Model 的另一账号，不会死等第一个满载账号。
func TestTwoStageFullCapacityReselectsSameTier(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, nil)
	target := cfg.Targets["fast"]
	target.MaxInflight = 1
	cfg.Targets["fast"] = target
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast", "fast-replica"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	lease, _, err := s.acquireTargetLease(context.Background(), "fast", APIChat, twoStageBody(), WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	defer s.scheduler.ReleaseLease(lease)
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast-replica" {
		t.Fatalf("full capacity not bypassed: status=%d target=%s", w.Code, w.Header().Get("x-xrouter-target"))
	}
	if fastHits.Load() != 0 || deepHits.Load() != 1 {
		t.Fatalf("hits fast=%d deep=%d, want 0/1", fastHits.Load(), deepHits.Load())
	}
}

// 本地租约拒绝（TPM 无法为请求预留输出上界）不等于上游失败：同范围内重选未试部署。
func TestTwoStageLocalLeaseRejectionReselects(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, nil)
	account := cfg.Accounts["acct-fast"]
	account.TPM = 1000
	cfg.Accounts["acct-fast"] = account
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast", "fast-replica"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast-replica" {
		t.Fatalf("local rejection did not reselect: status=%d target=%s body=%s", w.Code, w.Header().Get("x-xrouter-target"), w.Body.String())
	}
	if fastHits.Load() != 0 || deepHits.Load() != 1 {
		t.Fatalf("hits fast=%d deep=%d, want 0/1", fastHits.Load(), deepHits.Load())
	}
}

// 真实 retryable 上游失败按计划进入下一逻辑 Model；每目标至多派发一次。
func TestTwoStageRetryableFailureFallsToNextModel(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "deep unavailable", 503)
	})
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast" {
		t.Fatalf("fallback failed: status=%d target=%s body=%s", w.Code, w.Header().Get("x-xrouter-target"), w.Body.String())
	}
	if deepHits.Load() != 1 || fastHits.Load() != 1 {
		t.Fatalf("attempt counts deep=%d fast=%d, want 1/1", deepHits.Load(), fastHits.Load())
	}
	st := s.scheduler.Stats()
	if st["acquired"] != 2 || st["released"] != 2 || st["active_leases"] != 0 {
		t.Fatalf("lease accounting drift: %+v", st)
	}
}

// 非 retryable 4xx 明确停止：不再消耗后续部署。
func TestTwoStageNonRetryableFailureStops(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"bad request"}}`, 400)
	})
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 400 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if deepHits.Load() != 1 || fastHits.Load() != 0 {
		t.Fatalf("non-retryable failure dispatched more targets: deep=%d fast=%d", deepHits.Load(), fastHits.Load())
	}
}

// 全部部署不可用时零上游 HTTP，请求得到可诊断错误。
func TestTwoStageAllDeploymentsExhaustedSendsZeroHTTP(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, nil)
	for _, id := range []string{"fast", "fast-replica", "deep"} {
		target := cfg.Targets[id]
		target.MaxInflight = 1
		cfg.Targets[id] = target
	}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	var leases []*Lease
	for _, id := range []string{"fast", "fast-replica", "deep"} {
		lease, _, err := s.acquireTargetLease(context.Background(), id, APIChat, twoStageBody(), WorkClassEssential)
		if err != nil {
			t.Fatal(err)
		}
		leases = append(leases, lease)
	}
	defer func() {
		for _, lease := range leases {
			s.scheduler.ReleaseLease(lease)
		}
	}()
	w := reviewPost(t, s.routes(), twoStageBody())
	// 计划阶段的容量过滤在派发前拒绝全部候选；这里验证的关键属性是零上游 HTTP。
	if w.Code != 400 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if fastHits.Load() != 0 || deepHits.Load() != 0 {
		t.Fatalf("exhausted scope still dispatched: fast=%d deep=%d", fastHits.Load(), deepHits.Load())
	}
}

// 同输入、同配置、同观测下排序可重放；满载只改变实际派发，不改变 Model/Pool 获准范围。
func TestTwoStageReplayableOrdering(t *testing.T) {
	cfgA, _, _ := twoStageCluster(t, nil, nil)
	cfgB, _, _ := twoStageCluster(t, nil, nil)
	a, _ := StaticPlan(cfgA, PlanRequest{ModelID: "auto", Body: twoStageBody(), APIKind: APIChat})
	b, _ := StaticPlan(cfgB, PlanRequest{ModelID: "auto", Body: twoStageBody(), APIKind: APIChat})
	if a.Err != nil || b.Err != nil {
		t.Fatalf("static plans failed: %v / %v", a.Err, b.Err)
	}
	if !reflect.DeepEqual(a.ModelRouting.SelectedModels, b.ModelRouting.SelectedModels) {
		t.Fatalf("order not replayable: %v vs %v", a.ModelRouting.SelectedModels, b.ModelRouting.SelectedModels)
	}
	for id, score := range a.ModelRouting.Scores {
		if b.ModelRouting.Scores[id] != score {
			t.Fatalf("score %s drifted: %g vs %g", id, score, b.ModelRouting.Scores[id])
		}
	}
	// 满载一个部署后，计划不再预测它，实际派发避开它；Model 范围仍然覆盖 fast-model 的两个部署。
	cfgA.Targets["deep"] = TargetSpec{Model: "deep-model", Account: "acct-deep", UpstreamModel: "deep-up", Protocol: "chat", MaxInflight: 1, Pricing: PricingSpec{CostIn: 0.1, CostOut: 0.3, Currency: "USD"}}
	cfgA.Runtime = cfgA.Resolve()
	s := NewServer(cfgA)
	lease, _, err := s.acquireTargetLease(context.Background(), "deep", APIChat, twoStageBody(), WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	defer s.scheduler.ReleaseLease(lease)
	d, err := s.resolve("auto", twoStageBody(), APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil || !reflect.DeepEqual(d.TargetNames, []string{"fast"}) {
		t.Fatalf("capacity-full deployment still planned: %v err=%v", d.TargetNames, err)
	}
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast" {
		t.Fatalf("post-capacity dispatch failed: status=%d target=%s", w.Code, w.Header().Get("x-xrouter-target"))
	}
}

// 流式：提交前失败可换部署；一旦向客户端写入便固定 writer，不再发起备用。
func TestTwoStageStreamFailoverBeforeCommit(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "stream unavailable", 503)
	})
	s := NewServer(cfg)
	body := twoStageBody()
	body["stream"] = true
	w := reviewPost(t, s.routes(), body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "healthy") {
		t.Fatalf("stream fallback failed: status=%d body=%q", w.Code, w.Body.String())
	}
	if deepHits.Load() != 1 || fastHits.Load() != 1 {
		t.Fatalf("stream attempts deep=%d fast=%d, want 1/1", deepHits.Load(), fastHits.Load())
	}
}

func TestTwoStageStreamWriterCommitted(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"))
	})
	s := NewServer(cfg)
	api := httptest.NewServer(s.routes())
	defer api.Close()
	req, _ := http.NewRequest("POST", api.URL+"/v1/chat/completions", strings.NewReader(string(reviewJSON(t, twoStageBody()))))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(raw), "partial") {
		t.Fatalf("committed stream missing first event: status=%d body=%q", resp.StatusCode, string(raw))
	}
	if deepHits.Load() != 1 || fastHits.Load() != 0 {
		t.Fatalf("writer switched after commit: deep=%d fast=%d", deepHits.Load(), fastHits.Load())
	}
}

// Responses：一份 Smart 计划只执行一次；协议由实际部署决定（原生或受限 shim）。
func TestTwoStageResponsesSinglePlanExecution(t *testing.T) {
	// 混合协议目标：仅 Chat 的 deep-model 质量更高会成为 primary，经已分析的 shim 完成。
	cfg, fastHits, deepHits := twoStageCluster(t, nil, nil)
	s := NewServer(cfg)
	w := responsesPost(t, s.routes(), map[string]any{"model": "auto", "input": "hello"})
	if w.Code != 200 || w.Header().Get("x-xrouter-responses-shim") != "true" {
		t.Fatalf("chat shim missing: status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
	}
	if fastHits.Load()+deepHits.Load() != 1 {
		t.Fatalf("shim plan executed %d times, want 1", fastHits.Load()+deepHits.Load())
	}

	// 原生目标成为 primary 时原样转发 Responses，不做 shim。
	cfg, fastHits, deepHits = twoStageCluster(t, nil, nil)
	for _, id := range []string{"fast", "fast-replica"} {
		target := cfg.Targets[id]
		target.Protocol = "responses"
		cfg.Targets[id] = target
	}
	m := cfg.Models["fast-model"]
	m.Quality = 0.95
	cfg.Models["fast-model"] = m
	cfg.Runtime = cfg.Resolve()
	s = NewServer(cfg)
	w = responsesPost(t, s.routes(), map[string]any{"model": "auto", "input": "hello"})
	if w.Code != 200 || w.Header().Get("x-xrouter-responses-shim") == "true" {
		t.Fatalf("native forwarding broken: status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
	}
	if fastHits.Load()+deepHits.Load() != 1 {
		t.Fatalf("native plan executed %d times, want 1", fastHits.Load()+deepHits.Load())
	}

	// 需要 native 状态时不能降级为 shim，也不派发上游。
	cfg, fastHits, deepHits = twoStageCluster(t, nil, nil)
	s = NewServer(cfg)
	w = responsesPost(t, s.routes(), map[string]any{"model": "auto", "input": "hello", "previous_response_id": "resp_old"})
	if w.Code != 400 {
		t.Fatalf("native-required status=%d body=%s", w.Code, w.Body.String())
	}
	if fastHits.Load()+deepHits.Load() != 0 {
		t.Fatalf("rejected request dispatched upstream: %d", fastHits.Load()+deepHits.Load())
	}
}

func responsesPost(t *testing.T, handler http.Handler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", strings.NewReader(string(reviewJSON(t, body)))))
	return w
}

// 已取消的上下文不再产生任何上游 HTTP，也不泄漏租约。
func TestTwoStageCanceledContextSendsZeroHTTP(t *testing.T) {
	cfg, fastHits, deepHits := twoStageCluster(t, nil, nil)
	s := NewServer(cfg)
	body := twoStageBody()
	decision, err := s.resolve("auto", body, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if err != nil || decision.Smart == nil {
		t.Fatalf("resolve failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	plan := s.planner.CompileResolvedPlan(decision)
	result := s.executor.Execute(ctx, plan, body, APIChat, httptest.NewRequest("POST", "/v1/chat/completions", nil), ExecModeNormal)
	if result.Err == nil {
		t.Fatal("canceled execution reported success")
	}
	if fastHits.Load() != 0 || deepHits.Load() != 0 {
		t.Fatalf("canceled execution dispatched HTTP: fast=%d deep=%d", fastHits.Load(), deepHits.Load())
	}
	if st := s.scheduler.Stats(); st["active_leases"] != 0 {
		t.Fatalf("canceled execution leaked leases: %+v", st)
	}
}

// 响应头反映实际派发的 Target 与执行类型，而不是规划预测。
func TestTwoStageResponseHeadersReflectActualTarget(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "deep unavailable", 503)
	})
	s := NewServer(cfg)
	w := reviewPost(t, s.routes(), twoStageBody())
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast" {
		t.Fatalf("headers=%v status=%d", w.Header(), w.Code)
	}
	if got := w.Header().Get("x-xrouter-execution-type"); got != "auto" {
		t.Fatalf("execution type=%q", got)
	}
}

// 回归：auto 范围耗尽时保留最后一次真实上游结果（429 保持 429，不被泛化
// 错误覆盖），并且每次真实派发都逐次计 target 指标。
func TestAutoExhaustionKeepsLastUpstreamError(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	})
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast"}, MultiModel: "never"}
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	route := cfg.Routes["auto"]
	plan := &TypedPlan{PlanType: "auto", Route: &route, Nodes: []PlanNode{{NodeID: "primary", NodeType: "invoke", TargetID: "fast", CandidateTargets: []string{"fast"}}}, controls: XRouterControls{}, routing: &TwoStageResult{Seed: "exh"}}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	res := s.executeAutoNode(context.Background(), plan, &plan.Nodes[0], APIChat, twoStageBody(), req)
	if res.Status != 429 {
		t.Fatalf("last upstream status lost: status=%d err=%v", res.Status, res.Err)
	}
	if res.TargetName != "fast" {
		t.Fatalf("result should carry real target, got %q", res.TargetName)
	}
	if st := s.metrics.TargetStats("fast"); st.Samples != 1 {
		t.Fatalf("per-attempt metrics missing: samples=%d", st.Samples)
	}
}

// 回归：发布门禁放行的每个 mov_v2 / hedged / judge-after flow 都必须能静态
// 编译出非空执行计划，且 MaxCalls 覆盖运行时最坏派发数；门禁与 planner 不得脱节。
func TestStaticPlanCompilesAllPublishableMovFlows(t *testing.T) {
	targets := []string{"a", "b", "agg", "judge"}
	cases := []struct {
		flow      string
		configure func(*RouteConfig)
		wantCalls int
	}{
		{"parallel_synthesize_v2", func(r *RouteConfig) { r.References = []string{"a", "b"}; r.Aggregator = "agg" }, 3},
		{"map_reduce_specialists_v2", func(r *RouteConfig) { r.References = []string{"a", "b"}; r.Aggregator = "agg" }, 6},
		{"parallel_judge_select_v2", func(r *RouteConfig) {
			r.Candidates = []string{"a", "b"}
			r.Judge = JudgeConfig{Enabled: true, Target: "judge"}
		}, 3},
		{"best_of_n_v2", func(r *RouteConfig) { r.Target = "a" }, 6},
		{"propose_critique_revise_v2", func(r *RouteConfig) { r.Target = "a"; r.Candidates = []string{"b"} }, 3},
		{"serial_chain_relay_v2", func(r *RouteConfig) { r.Target = "a"; r.Candidates = []string{"b"}; r.Aggregator = "agg" }, 3},
		{"verify_then_escalate_v2", func(r *RouteConfig) { r.Target = "a"; r.Candidates = []string{"b", "agg"} }, 3},
		{"cascade_budget_v2", func(r *RouteConfig) { r.Target = "a"; r.Candidates = []string{"b"}; r.Fallbacks = []string{"agg"} }, 3},
		{"hedged_race_v1", func(r *RouteConfig) { r.Candidates = []string{"a", "b"} }, 2},
		{"judge_after_race_v1", func(r *RouteConfig) {
			r.Candidates = []string{"a", "b"}
			r.Judge = JudgeConfig{Enabled: true, Target: "judge"}
		}, 5},
		{"dual_path_tool_acting_v2", func(r *RouteConfig) { r.Target = "a" }, 1},
	}
	for _, tc := range cases {
		t.Run(tc.flow, func(t *testing.T) {
			cfg := testConfigWithUpstream("http://xrouter.invalid", map[string]string{})
			for _, name := range targets {
				cfg.Models[name] = ModelSpec{Family: "test", Capabilities: ModelCapabilitySpec{Chat: true}, Quality: 0.5, Reliability: 0.95, LatencyMS: 1000, CacheSupportScore: 0.5}
				cfg.Targets[name] = TargetSpec{Model: name, Account: "p-main", UpstreamModel: name, Protocol: "chat"}
			}
			route := RouteConfig{Type: "mov", Flow: tc.flow}
			tc.configure(&route)
			cfg.Routes["flow"] = route
			cfg.Runtime = cfg.Resolve()
			result, routeName := StaticPlan(cfg, PlanRequest{ModelID: "flow", Body: map[string]any{"model": "flow", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, APIKind: APIChat})
			if result.Err != nil {
				t.Fatalf("published flow has no executable plan: %v", result.Err)
			}
			if routeName != "flow" {
				t.Fatalf("route resolution: %q", routeName)
			}
			plan := result.Plan
			if len(plan.Nodes) == 0 || plan.MaxCalls != tc.wantCalls {
				t.Fatalf("nodes=%d max_calls=%d want %d (%+v)", len(plan.Nodes), plan.MaxCalls, tc.wantCalls, plan.Nodes)
			}
			closure := map[string]bool{}
			for _, id := range routeResourceClosure(route) {
				closure[id] = true
			}
			for _, node := range plan.Nodes {
				if !closure[node.TargetID] {
					t.Fatalf("node %q target %q escapes route resource closure", node.NodeID, node.TargetID)
				}
			}
		})
	}
}
