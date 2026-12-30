package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type TwoStageFeatures struct {
	Version         string                     `json:"version"`
	Text            string                     `json:"-"`
	Signals         [len(routingTasks)]float64 `json:"signals"`
	Complexity      float64                    `json:"complexity"`
	InputTokens     int                        `json:"input_tokens_estimate"`
	OutputTokens    int                        `json:"output_tokens_estimate"`
	ExplicitOutput  int                        `json:"explicit_output_cap,omitempty"`
	OutputBasis     string                     `json:"output_estimate_basis"`
	InputBasis      string                     `json:"input_estimate_basis"`
	UnknownHistory  bool                       `json:"unknown_history"`
	NeedsTools      bool                       `json:"needs_tools"`
	NeedsVision     bool                       `json:"needs_vision"`
	NeedsJSON       bool                       `json:"needs_json_object"`
	NeedsJSONSchema bool                       `json:"needs_json_schema"`
	NativeRequired  bool                       `json:"native_responses_required"`
	Stream          bool                       `json:"stream"`
	ShimBody        map[string]any             `json:"-"`
}

type DeploymentEvidence struct {
	Samples, Successes, Failures int
	TotalP95MS, TTFTP95MS        float64
	TTFTSamples                  int
	Inflight, AccountInflight    int
	Unavailable                  string
}

type RoutingObservation struct {
	CapturedAt time.Time
	Targets    map[string]DeploymentEvidence
	Sticky     string
	Cache      map[string]float64
}

type ModelChoice struct {
	ModelID, PoolID   string
	Targets           []string
	PlannedTarget     string
	Score             float64
	ModelUtility      float64
	DeploymentUtility float64
	Reliability       float64
	ExpectedCost      *float64
	LatencyMS         float64
	Breakdown         ScoreBreakdown
}

type TwoStageResult struct {
	targetOutput map[string]int // 仅记录各部署合并默认参数后的上限，不改请求特征。
	Features     TwoStageFeatures
	Models       []ModelChoice
	Fallbacks    []ModelChoice
	Eligibility  *HardEligibilityResult
	ModelRouting *ModelRoutingResult
	Profile      RoutingProfile
	Observation  RoutingObservation
	Seed         string
	Judge        *JudgeTrace `json:"judge,omitempty"`
}

// JudgeTrace 记录条件化 Judge 的触发决策与降级原因。
type JudgeTrace struct {
	Fired    bool               `json:"fired"`
	Reason   string             `json:"reason"`
	Adjusted map[string]float64 `json:"adjusted,omitempty"`
}

func routingSeed(r *http.Request) string {
	if id := requestIDFromContext(r); id != "" {
		return id
	}
	return "plan"
}

func (r *TwoStageResult) plannedTargets() []string {
	ids := []string{}
	for _, choices := range [][]ModelChoice{r.Models, r.Fallbacks} {
		for _, choice := range choices {
			if choice.PlannedTarget != "" {
				ids = append(ids, choice.PlannedTarget)
			}
		}
	}
	return uniqueStrings(ids)
}

// 与派发预留一致，Chat 同时有两个上限时取较大值。单条生成的模型上限
// 不乘候选数 n；只有累计费用、TPM 需要计算所有候选。
func explicitOutputLimit(body map[string]any, kind APIKind) (int, string, error) {
	var limit int
	var source string
	keys := []string{"max_completion_tokens", "max_tokens"}
	if kind == APIResponses {
		keys = []string{"max_output_tokens"}
	}
	for _, key := range keys {
		value, present := body[key]
		if !present {
			continue
		}
		n := numberFromAny(value)
		if n < 1 || n > math.MaxInt32 || n != math.Trunc(n) || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, "", fmt.Errorf("%s must be a positive bounded integer", key)
		}
		if int(n) > limit {
			limit, source = int(n), key
		}
	}
	return limit, source, nil
}

func analyzeTwoStage(body map[string]any, kind APIKind, p FeatureProfile) (TwoStageFeatures, error) {
	f := TwoStageFeatures{Version: "features_v1", Text: requestText(body, kind), NeedsTools: requestNeedsTools(body), NeedsVision: requestNeedsVision(body), NeedsJSON: requestNeedsJSON(body), Stream: getBool(body, "stream"), OutputTokens: p.OutputTokens, OutputBasis: "profile_default", InputBasis: "visible_input_json_utf8_bytes + configured_image_allowance; not exact tokenization"}
	cap, key, err := explicitOutputLimit(body, kind)
	if err != nil {
		return f, err
	}
	if cap > 0 {
		f.ExplicitOutput, f.OutputTokens, f.OutputBasis = cap, cap, "request."+key
	}
	format := nestedMap(body, "response_format")
	if kind == APIResponses {
		format = nestedMap(nestedMap(body, "text"), "format")
	}
	f.NeedsJSONSchema = stringFromAny(format["type"]) == "json_schema"
	if kind == APIResponses {
		f.UnknownHistory = responsesRequiresNativeState(body)
		shim, err := responsesToChatBody(body)
		f.NativeRequired = f.Stream || err != nil
		if err == nil {
			f.ShimBody = shim
		}
	}
	countImages := func(value any) int { return 0 }
	countImages = func(value any) int {
		switch v := value.(type) {
		case []any:
			n := 0
			for _, child := range v {
				n += countImages(child)
			}
			return n
		case map[string]any:
			if kind := stringFromAny(v["type"]); kind == "image_url" || kind == "input_image" {
				return 1
			}
			return countImages(v["content"])
		}
		return 0
	}
	images := countImages(body["messages"]) + countImages(body["input"])
	input := int64(estimateRequestInputTokens(body)) + int64(images)*int64(p.ImageTokens)
	if input > math.MaxInt32 {
		input = math.MaxInt32
	}
	f.InputTokens = int(input)
	lower := strings.ToLower(f.Text)
	markers := [len(routingTasks)][]string{
		{"```", "debug", "refactor", "func ", "def ", "sql", "代码", "编程"},
		{"prove", "derive", "reason", "证明", "推理"},
		{"math", "calculate", "equation", "计算", "数学"},
		{"plan", "architecture", "设计", "计划", "架构"},
		{"write", "story", "article", "写作", "文章"},
		{"extract", "summarize", "提取", "摘要"}, nil, nil,
		{"security", "medical", "legal", "financial", "安全", "医疗", "法律", "金融"},
	}
	for i, words := range markers {
		for _, word := range words {
			if strings.Contains(lower, word) {
				f.Signals[i] = 1
				break
			}
		}
	}
	if f.NeedsTools {
		f.Signals[6] = 1
	}
	f.Signals[7] = clamp01(float64(f.InputTokens) / 8192)
	messages := 1
	if raw, ok := body["messages"].([]any); ok {
		messages = len(raw)
	}
	if raw, ok := body["input"].([]any); ok {
		messages = len(raw)
	}
	signals := [8]float64{clamp01(float64(utf8.RuneCountInString(f.Text)) / 8000), 0, f.Signals[6], 0, f.Signals[1], f.Signals[0], f.Signals[3], clamp01(float64(messages-1) / 20)}
	if f.NeedsJSON {
		signals[1] = 1
	}
	if f.NeedsVision {
		signals[3] = 1
	}
	for i, weight := range featureValues(p) {
		f.Complexity += weight * signals[i]
	}
	f.Complexity = clamp01(f.Complexity)
	return f, nil
}

// 资格检查与实际派发走同一协议准备函数。原生 Responses 读 max_output_tokens，
// 受限 shim 先映射为 Chat，再按同名字段覆盖 Target 的默认值。
func (r *TwoStageResult) deploymentEligibility(t ResolvedTarget, e ResolvedEndpoint, kind APIKind, body map[string]any) string {
	f := r.Features
	if len(t.ExtraBody) != 0 {
		protocol := kind
		if kind == APIResponses && !f.NativeRequired && !targetSupportsKind(t, e, APIResponses) && f.ShimBody != nil {
			protocol, body = APIChat, f.ShimBody
		}
		prepared := linkedExtensions().Provider.Prepare(body, t, e, protocol)
		limit, _, err := explicitOutputLimit(prepared, protocol)
		if err != nil {
			return "max_output_tokens.invalid"
		}
		if limit > 0 {
			if r.targetOutput == nil {
				r.targetOutput = make(map[string]int)
			}
			r.targetOutput[t.Name] = limit
			f.ExplicitOutput, f.OutputTokens = limit, limit
		}
	}
	return targetTwoStageEligibility(t, e, f, kind)
}

func targetTwoStageEligibility(t ResolvedTarget, e ResolvedEndpoint, f TwoStageFeatures, kind APIKind) string {
	if f.NativeRequired && !targetSupportsKind(t, e, APIResponses) {
		return "responses.native_required"
	}
	if !targetSupportsKind(t, e, kind) && !(kind == APIResponses && !f.NativeRequired && targetSupportsKind(t, e, APIChat)) {
		return "protocol_or_capability_not_supported"
	}
	if f.NeedsTools && !t.Capabilities.Tools {
		return "tools_required_but_not_supported"
	}
	if f.NeedsVision && !t.Capabilities.Vision {
		return "vision_required_but_not_supported"
	}
	if f.NeedsJSON && !t.Capabilities.JSON {
		return "json_required_but_not_supported"
	}
	if f.NeedsJSONSchema && !t.JSONSchema {
		return "json_schema_required_but_not_supported"
	}
	if t.MaxOutputTokens > 0 && f.ExplicitOutput > t.MaxOutputTokens {
		return "max_output_tokens.insufficient"
	}
	output := f.OutputTokens
	if f.ExplicitOutput == 0 && t.MaxOutputTokens > 0 {
		output = min(output, t.MaxOutputTokens)
	}
	if t.ContextWindow > 0 && (f.InputTokens > t.ContextWindow || output > t.ContextWindow-f.InputTokens) {
		return "context_window.insufficient"
	}
	return ""
}

// 规划传 nil 保留完整快照供重放，派发前只刷新节点尚可尝试的部署。
func (s *Server) routingObservation(route RouteConfig, body map[string]any, kind APIKind, controls XRouterControls, session string, scope []string) RoutingObservation {
	o := RoutingObservation{CapturedAt: time.Now(), Targets: map[string]DeploymentEvidence{}, Cache: map[string]float64{}}
	if s.metrics != nil {
		o.Targets = s.metrics.routingSnapshot(scope)
	}
	ids := s.cfg.Runtime.Routing.Targets
	unavailable := map[string]bool{}
	if scope != nil {
		// 透传目标可以有窗口样本，负载、账号状态与前缀证据仍只取静态目录。
		ids = make([]string, 0, len(scope))
		for _, id := range scope {
			if target, ok := s.cfg.Runtime.Targets[id]; ok {
				ids = append(ids, id)
				unavailable[target.AccountID] = false
			}
		}
	}
	if s.scheduler != nil {
		s.scheduler.mu.RLock()
		for _, id := range ids {
			target := s.cfg.Runtime.Targets[id]
			v := o.Targets[id]
			v.Inflight, v.AccountInflight = s.scheduler.targets[id], s.scheduler.accounts[target.AccountID]
			if rate := s.scheduler.rates[target.AccountID]; rate != nil && time.Since(rate.start) < time.Minute {
				account := s.cfg.Accounts[target.AccountID]
				if (account.RPM > 0 && rate.calls >= account.RPM) || (account.TPM > 0 && rate.tokens >= account.TPM) {
					v.Unavailable = "account.rate_limit"
				}
			}
			o.Targets[id] = v
		}
		s.scheduler.mu.RUnlock()
	}
	if s.deployment != nil {
		s.deployment.mu.RLock()
		// 冷却结束后不算不可用：计划仍可包含该部署，唯一半开探针由租约入口原子裁决。
		if scope == nil {
			for id, health := range s.deployment.health {
				unavailable[id] = !health.IsAvailable()
			}
		} else {
			for id := range unavailable {
				if health := s.deployment.health[id]; health != nil {
					unavailable[id] = !health.IsAvailable()
				}
			}
		}
		s.deployment.mu.RUnlock()
		for _, id := range ids {
			if unavailable[s.cfg.Runtime.Targets[id].AccountID] {
				v := o.Targets[id]
				v.Unavailable = "breaker.open"
				o.Targets[id] = v
			}
		}
	}
	if s.sticky != nil {
		o.Sticky, _ = s.sticky.Get(session)
	}
	if s.prefixBK != nil && s.prefixBK.Enabled(route, controls) {
		if key, ok := s.prefixBK.PrefixKey(body, kind, route, controls); ok {
			o.Cache = s.prefixBK.Scores(key, ids, s.cfg.Runtime.Targets, route)
		}
	}
	return o
}

func routingScope(c Config, route RouteConfig) []string {
	r := c.Runtime.Routing
	if route.ModelPool == "" {
		if len(route.Candidates) > 0 {
			return uniqueStrings(route.Candidates)
		}
		return append([]string{}, r.Targets...)
	}
	out := []string{}
	for _, id := range r.Pools[route.ModelPool].Members {
		model := r.Models[id]
		for _, target := range r.Pools[model.DeploymentPool].Members {
			if len(route.Candidates) == 0 || stringInSlice(target, route.Candidates) {
				out = append(out, target)
			}
		}
	}
	return out
}

func (s *Server) planTwoStage(route RouteConfig, body map[string]any, kind APIKind, controls XRouterControls, session, seed string, r *http.Request) (*TwoStageResult, error) {
	compiled := s.cfg.Runtime.Routing
	if compiled == nil {
		return nil, fmt.Errorf("model/pool catalog is not compiled")
	}
	p := compiled.profile(route)
	features, err := analyzeTwoStage(body, kind, p.Features)
	if err != nil {
		return nil, err
	}
	return s.planTwoStageAnalyzed(route, body, kind, controls, session, seed, r, features)
}

func (s *Server) planTwoStageAnalyzed(route RouteConfig, body map[string]any, kind APIKind, controls XRouterControls, session, seed string, r *http.Request, features TwoStageFeatures) (*TwoStageResult, error) {
	compiled := s.cfg.Runtime.Routing
	p := compiled.profile(route)
	result := &TwoStageResult{Features: features, Profile: p, Observation: s.routingObservation(route, body, kind, controls, session, nil), Seed: seed,
		Eligibility: &HardEligibilityResult{Eligible: []string{}, Filtered: []FilteredCandidate{}}, ModelRouting: &ModelRoutingResult{Scores: map[string]float64{}, ScoreBreakdown: map[string]ScoreBreakdown{}}}
	if result.Seed == "" {
		result.Seed = "plan"
	}
	scopeIDs := append(append([]string{}, routingScope(s.cfg, route)...), uniqueStrings(route.Fallbacks)...)
	resolved := s.resolveScopedTargets(scopeIDs)
	matches := matchingKeywordRules(route.KeywordRules, features.Text)
	groups := map[string][]string{}
	eligible := func(id string, report bool) bool {
		t, ok := s.targetByName(id)
		reason := "target_not_found_or_disallowed"
		if ok {
			reason = result.deploymentEligibility(t, s.cfg.Runtime.Endpoints[t.AccountID], kind, body)
			model := compiled.Models[t.ModelID]
			if model.DeploymentPool != "" && !stringInSlice(id, compiled.Pools[model.DeploymentPool].Members) {
				reason = "deployment_pool.outside_scope"
			}
			if route.ModelPool != "" && !stringInSlice(t.ModelID, compiled.Pools[route.ModelPool].Members) {
				reason = "model_pool.outside_scope"
			}
			if reason == "" && !requiredKeywordMatchesSatisfied(matches, t, id) {
				reason = "required_keyword_rule"
			}
			obs := result.Observation.Targets[id]
			if reason == "" {
				reason = obs.Unavailable
			}
			if reason == "" && ((s.cfg.Targets[id].MaxInflight > 0 && obs.Inflight >= s.cfg.Targets[id].MaxInflight) || (s.cfg.Accounts[t.AccountID].MaxInflight > 0 && obs.AccountInflight >= s.cfg.Accounts[t.AccountID].MaxInflight)) {
				reason = "deployment.capacity_full"
			}
		}
		if report {
			if reason == "" {
				result.Eligibility.Eligible = append(result.Eligibility.Eligible, id)
			} else {
				result.Eligibility.Filtered = append(result.Eligibility.Filtered, FilteredCandidate{Target: id, Reason: reason})
			}
		}
		return reason == ""
	}
	for _, id := range routingScope(s.cfg, route) {
		if !eligible(id, true) {
			continue
		}
		// passthrough 等临时部署不在 Runtime.Targets 里；分组必须用解析后的目标。
		if t, ok := s.targetByName(id); ok {
			groups[t.ModelID] = append(groups[t.ModelID], id)
		}
	}
	modelIDs := []string{}
	for id := range groups {
		modelIDs = append(modelIDs, id)
	}
	sort.Strings(modelIDs)
	for _, id := range modelIDs {
		choice := scoreModelChoice(s.cfg, s.compiledModelFor(compiled, id, groups[id]), groups[id], resolved, result, matches, 0)
		result.Models = append(result.Models, choice)
	}
	sort.Slice(result.Models, func(i, j int) bool { return betterModelChoice(result.Models[i], result.Models[j]) })
	// 条件化 Router Judge：先按固定尺度排序，只有分差小且复杂度达标才探测；
	// probe 计入探测预算和总调用数。plan（DryRun）零调用。
	if trace := s.maybeRouterJudge(route, body, kind, controls, r, result, modelIDs); trace != nil {
		result.Judge = trace
		if trace.Fired {
			judge := trace.Adjusted
			result.Models = nil
			for _, id := range modelIDs {
				choice := scoreModelChoice(s.cfg, s.compiledModelFor(compiled, id, groups[id]), groups[id], resolved, result, matches, judge[id])
				result.Models = append(result.Models, choice)
			}
			sort.Slice(result.Models, func(i, j int) bool { return betterModelChoice(result.Models[i], result.Models[j]) })
		}
	}
	for _, model := range result.Models {
		result.ModelRouting.SelectedModels = append(result.ModelRouting.SelectedModels, model.ModelID)
		result.ModelRouting.Scores[model.ModelID], result.ModelRouting.ScoreBreakdown[model.ModelID] = model.Score, model.Breakdown
	}
	for _, id := range uniqueStrings(route.Fallbacks) {
		if !eligible(id, false) || stringInSlice(id, result.Eligibility.Eligible) {
			continue
		}
		target, ok := s.targetByName(id)
		if !ok {
			continue
		}
		result.Fallbacks = append(result.Fallbacks, scoreModelChoice(s.cfg, s.compiledModelFor(compiled, target.ModelID, []string{id}), []string{id}, resolved, result, matches, 0))
	}
	if len(result.Models)+len(result.Fallbacks) == 0 {
		return result, fmt.Errorf("no eligible model has a usable deployment in the authorized pools")
	}
	return result, nil
}

// judge.candidates 配置的是 Target ID。先与本次合格部署求交，再按逻辑模型计票。
func (r *TwoStageResult) judgeModels(targets []string) []string {
	allowed := make(map[string]bool, len(targets))
	for _, id := range targets {
		allowed[strings.TrimSpace(id)] = true
	}
	var models []string
	for _, model := range r.Models {
		for _, id := range model.Targets {
			if allowed[id] {
				models = append(models, model.ModelID)
				break
			}
		}
	}
	return models
}

// 基础排名第一的模型和可获 Judge 加分的模型都有可能答题。对每个模型取可用部署的最低费用，再按这些费用的最大值保留一份答题额度。
func (s *Server) judgeAnswerCost(ctx context.Context, body map[string]any, kind APIKind, result *TwoStageResult, judged []string) (int64, bool) {
	var reserve int64
	for i, model := range result.Models {
		if i > 0 && len(judged) != 0 && !stringInSlice(model.ModelID, judged) {
			continue
		}
		lowest := int64(math.MaxInt64)
		for _, id := range model.Targets {
			if ctx.Err() != nil {
				return 0, false
			}
			target, ok := s.targetByName(id)
			if !ok {
				continue
			}
			endpoint, ok := s.endpointForTarget(target)
			if !ok {
				continue
			}
			protocol, payload := kind, body
			if kind == APIResponses && !targetSupportsKind(target, endpoint, APIResponses) {
				protocol, payload = APIChat, result.Features.ShimBody
			}
			cost, err := s.reservationForAttempt(ctx, target, endpoint, protocol, payload, WorkClassEssential)
			if err == nil {
				lowest = min(lowest, cost.costMilli)
			}
		}
		if lowest == math.MaxInt64 {
			return 0, false
		}
		reserve = max(reserve, lowest)
	}
	return reserve, true
}

// maybeRouterJudge 决定是否触发条件化 Router Judge；返回触发轨迹与原因。
func (s *Server) maybeRouterJudge(route RouteConfig, body map[string]any, kind APIKind, controls XRouterControls, r *http.Request, result *TwoStageResult, modelIDs []string) *JudgeTrace {
	trace := &JudgeTrace{Reason: "disabled"}
	if !route.Judge.Enabled {
		trace.Reason = "disabled"
		return trace
	}
	if len(result.Models) < 2 {
		trace.Reason = "fewer_than_two_models"
		return trace
	}
	margin := judgeMarginThreshold(route.Judge)
	if top := result.Models[0].Score - result.Models[1].Score; top > margin {
		trace.Reason = "margin_above_threshold"
		return trace
	}
	if result.Features.Complexity < judgeComplexityThreshold(route.Judge) {
		trace.Reason = "complexity_below_threshold"
		return trace
	}
	// Preview 判定是否激活多模型时也会先试算基础排名，这一步始终零调用。
	if controls.DryRun {
		trace.Reason = "plan_zero_call"
		return trace
	}
	if !s.supportsProtocol(route.Judge.Target, APIChat) {
		trace.Reason = "judge_unavailable"
		return trace
	}
	if len(route.Judge.Candidates) > 0 {
		route.Judge.Candidates = result.judgeModels(route.Judge.Candidates)
		if len(route.Judge.Candidates) == 0 {
			trace.Reason = "no_eligible_judge_candidates"
			return trace
		}
	}
	// 在线请求必须至少保留一次答题调用。Preview 只探测，无需为答题预留。
	if !controls.Preview && r != nil {
		id := scheduleID(r.Context())
		if id != "" && s.scheduler.RemainingCalls(id) <= 1 {
			trace.Reason = "answer_call_reserved"
			return trace
		}
		if id != "" && s.scheduler.HasCostCap(id) {
			cost, ok := s.judgeAnswerCost(r.Context(), body, kind, result, route.Judge.Candidates)
			if !ok || !s.scheduler.ReserveCost(id, cost) {
				trace.Reason = "insufficient_answer_budget"
				return trace
			}
			// 探测结束即解除临时预留。实际答题部署由自己的租约重新预留、结算。
			defer s.scheduler.SettleCost(id, cost, 0)
		}
	}
	adjusted := s.judgeRouterScores(r, body, route, modelIDs)
	if adjusted == nil {
		trace.Reason = "judge_unavailable"
		return trace
	}
	trace.Fired = true
	trace.Adjusted = adjusted
	trace.Reason = "fired"
	if len(adjusted) == 0 {
		trace.Reason = "fired_but_abstained"
	}
	return trace
}

// compiledModelFor 返回目录中的逻辑 Model；passthrough 等临时部署没有目录条目，
// 从解析后的目标先验合成，避免被当作 0 质量模型参与选模。
func (s *Server) compiledModelFor(compiled *CompiledRouting, modelID string, targets []string) CompiledModel {
	if m, ok := compiled.Models[modelID]; ok {
		return m
	}
	m := CompiledModel{ID: modelID}
	if len(targets) > 0 {
		if t, ok := s.targetByName(targets[0]); ok {
			m.DefaultQuality = t.Quality
			for i := range m.Quality {
				m.Quality[i] = t.Quality
			}
		}
	}
	if m.DefaultQuality == 0 {
		m.DefaultQuality = .5
	}
	return m
}

func (f TwoStageFeatures) requestFeatures() *RequestFeatures {
	labels := []string{}
	for i, signal := range f.Signals {
		if signal > 0 {
			labels = append(labels, routingTasks[i])
		}
	}
	return &RequestFeatures{Text: f.Text, TextLength: utf8.RuneCountInString(f.Text), HasCode: f.Signals[0] > 0, HasImages: f.NeedsVision,
		NeedsTools: f.NeedsTools, NeedsVision: f.NeedsVision, NeedsJSON: f.NeedsJSON, NeedsReasoning: f.Signals[1] > 0,
		Complexity: f.Complexity, TaskLabels: labels, EstimatedInputTokens: f.InputTokens, MaxOutputTokens: f.ExplicitOutput,
		TokenEstimateBasis: f.InputBasis, RequiresNativeResponses: f.NativeRequired}
}

// 预解析目标表：包含 Runtime.Targets 与 passthrough 等临时部署，
// 评分/选择辅助函数一律从这张表取 Target，不直接查 Runtime.Targets。
func (s *Server) resolveScopedTargets(ids []string) map[string]ResolvedTarget {
	resolved := make(map[string]ResolvedTarget, len(ids))
	for _, id := range ids {
		if _, done := resolved[id]; done {
			continue
		}
		if t, ok := s.targetByName(id); ok {
			resolved[id] = t
		}
	}
	return resolved
}

func scoreModelChoice(c Config, model CompiledModel, targets []string, resolved map[string]ResolvedTarget, r *TwoStageResult, rules []KeywordRule, judge float64) ModelChoice {
	p, f := r.Profile, r.Features
	quality, taskQuality, signals := p.QualityBaseWeight*model.DefaultQuality, 0.0, 0.0
	for i, signal := range f.Signals {
		taskQuality += signal * model.Quality[i]
		signals += signal
	}
	quality = (quality + taskQuality) / (p.QualityBaseWeight + signals)
	taskMatch := 0.0
	if signals > 0 {
		taskMatch = taskQuality / signals
	}
	uncertainty := p.PriorStrength / (p.PriorStrength + float64(model.QualitySamples))
	headroom := 0.0
	if spec := c.Models[model.ID]; spec.ContextWindow > 0 {
		headroom = clamp01(float64(spec.ContextWindow-f.InputTokens) / float64(spec.ContextWindow))
	}
	modelUtility := p.Weights.Quality*quality + p.Weights.Capability*headroom + p.TaskMatchWeight*taskMatch - p.ModelUncertaintyWeight*uncertainty
	choice := ModelChoice{ModelID: model.ID, PoolID: model.DeploymentPool, Targets: append([]string{}, targets...), ModelUtility: modelUtility, Score: math.Inf(-1)}
	for _, id := range highestPriorityTargets(c, targets, resolved) {
		t := resolved[id]
		obs := r.Observation.Targets[id]
		reliability := (p.PriorStrength*t.Reliability + float64(obs.Successes)) / (p.PriorStrength + float64(obs.Samples))
		latency := t.LatencyMS
		if obs.Samples > 0 {
			latency = (p.PriorStrength*latency + float64(obs.Samples)*obs.TotalP95MS) / (p.PriorStrength + float64(obs.Samples))
		}
		// 流式优先用真实 TTFT p95；没有有效样本时保持 total p95，不用 EWMA 冒充分位数。
		if f.Stream && obs.TTFTSamples > 0 {
			latency = (p.PriorStrength*latency + float64(obs.TTFTSamples)*obs.TTFTP95MS) / (p.PriorStrength + float64(obs.TTFTSamples))
		}
		costFeatures := f
		if limit := r.targetOutput[id]; limit > 0 {
			costFeatures.ExplicitOutput, costFeatures.OutputTokens = limit, limit
		}
		cost := expectedTargetCost(t, costFeatures, p.Currency)
		costFit := 0.0
		if cost != nil {
			costFit = math.Exp(-*cost / p.CostScale)
		}
		load := targetLoadRatio(c, id, t.AccountID, obs, p.UnboundedLoadCapacity)
		sticky := 0.0
		if id == r.Observation.Sticky && load <= p.SoftAffinityLoadLimit {
			sticky = 1
		}
		cache := clamp01(r.Observation.Cache[id])
		deploymentUncertainty := p.PriorStrength / (p.PriorStrength + float64(obs.Samples))
		latencyFit := math.Exp(-latency / p.LatencyScaleMS)
		deployment := p.Weights.Reliability*reliability + p.Weights.Cost*costFit + p.Weights.Latency*latencyFit + p.Weights.Cache*cache + p.Weights.Sticky*sticky - p.LoadWeight*math.Min(load, 1) - p.DeploymentUncertaintyWeight*deploymentUncertainty
		rule := math.Max(-p.RuleMaxAdjustment, math.Min(p.RuleMaxAdjustment, scoreKeywordMatches(rules, t, id)))
		judgeAdjustment := p.Weights.Judge * clamp01(judge)
		score := quantized(modelUtility + deployment + rule + judgeAdjustment)
		if score > choice.Score || (score == choice.Score && (choice.PlannedTarget == "" || id < choice.PlannedTarget)) {
			choice.Score, choice.DeploymentUtility, choice.PlannedTarget = score, deployment, id
			choice.Reliability, choice.ExpectedCost, choice.LatencyMS = reliability, cost, latency
			choice.Breakdown = ScoreBreakdown{Total: score, Quality: quality, Capability: headroom, Cost: costFit, Reliability: reliability, Latency: latencyFit, Cache: cache, Sticky: sticky, Judge: judgeAdjustment, Keyword: rule,
				Components: map[string]float64{"quality": p.Weights.Quality * quality, "capability": p.Weights.Capability * headroom, "task_match": p.TaskMatchWeight * taskMatch, "model_uncertainty": -p.ModelUncertaintyWeight * uncertainty, "reliability": p.Weights.Reliability * reliability, "cost": p.Weights.Cost * costFit, "latency": p.Weights.Latency * latencyFit, "cache": p.Weights.Cache * cache, "sticky": p.Weights.Sticky * sticky, "load": -p.LoadWeight * math.Min(load, 1), "deployment_uncertainty": -p.DeploymentUncertaintyWeight * deploymentUncertainty, "keyword": rule, "judge": judgeAdjustment}}
		}
	}
	choice.PlannedTarget = chooseDeployment(c, targets, resolved, r.Observation, p, r.Seed+":"+model.ID, "")
	return choice
}

func quantized(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func betterModelChoice(a, b ModelChoice) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if quantized(a.Reliability) != quantized(b.Reliability) {
		return a.Reliability > b.Reliability
	}
	if (a.ExpectedCost == nil) != (b.ExpectedCost == nil) {
		return a.ExpectedCost != nil
	}
	if a.ExpectedCost != nil && quantized(*a.ExpectedCost) != quantized(*b.ExpectedCost) {
		return *a.ExpectedCost < *b.ExpectedCost
	}
	if quantized(a.LatencyMS) != quantized(b.LatencyMS) {
		return a.LatencyMS < b.LatencyMS
	}
	return a.ModelID < b.ModelID
}

func expectedTargetCost(t ResolvedTarget, f TwoStageFeatures, currency string) *float64 {
	price := t.Pricing
	known := boolPtrValue(price.Known, price.CostIn > 0 || price.CostOut > 0)
	if !known || firstNonEmpty(price.Currency, "USD") != currency {
		return nil
	}
	unit := price.UnitTokens
	if unit == 0 {
		unit = 1000
	}
	output := f.OutputTokens
	if f.ExplicitOutput == 0 && t.MaxOutputTokens > 0 {
		output = min(output, t.MaxOutputTokens)
	}
	cost := (float64(f.InputTokens)*price.CostIn + float64(output)*price.CostOut) / float64(unit)
	if math.IsInf(cost, 0) || math.IsNaN(cost) {
		return nil
	}
	return &cost
}

func targetLoadRatio(c Config, id, accountID string, observation DeploymentEvidence, fallback int) float64 {
	targetLimit, accountLimit := c.Targets[id].MaxInflight, c.Accounts[accountID].MaxInflight
	if targetLimit == 0 {
		targetLimit = fallback
	}
	if accountLimit == 0 {
		accountLimit = fallback
	}
	return math.Min(1.5, math.Max(float64(observation.Inflight)/float64(targetLimit), float64(observation.AccountInflight)/float64(accountLimit)))
}

func highestPriorityTargets(c Config, targets []string, resolved map[string]ResolvedTarget) []string {
	priority, found := 0, false
	out := []string{}
	for _, id := range targets {
		t, ok := resolved[id]
		if !ok {
			continue
		}
		value := c.Runtime.Endpoints[t.AccountID].Priority
		if !found || value > priority {
			priority, found, out = value, true, []string{id}
		} else if value == priority {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func chooseDeployment(c Config, targets []string, resolved map[string]ResolvedTarget, observation RoutingObservation, p RoutingProfile, seed, avoidDomain string) string {
	available := []string{}
	for _, id := range targets {
		t, ok := resolved[id]
		if !ok {
			continue
		}
		obs := observation.Targets[id]
		if obs.Unavailable != "" || (c.Targets[id].MaxInflight > 0 && obs.Inflight >= c.Targets[id].MaxInflight) || (c.Accounts[t.AccountID].MaxInflight > 0 && obs.AccountInflight >= c.Accounts[t.AccountID].MaxInflight) {
			continue
		}
		available = append(available, id)
	}
	available = highestPriorityTargets(c, available, resolved)
	if len(available) == 0 {
		return ""
	}
	// 只在最高可用层内优先跨域。若这一层全在同一故障域，保留该层的所有部署。
	if avoidDomain != "" {
		cross := make([]string, 0, len(available))
		for _, id := range available {
			if deploymentDomain(resolved[id]) != avoidDomain {
				cross = append(cross, id)
			}
		}
		if len(cross) > 0 {
			available = cross
		}
	}
	stickyLoad := 1.5
	if t, ok := resolved[observation.Sticky]; ok {
		stickyLoad = targetLoadRatio(c, observation.Sticky, t.AccountID, observation.Targets[observation.Sticky], p.UnboundedLoadCapacity)
	}
	if stringInSlice(observation.Sticky, available) && stickyLoad <= p.SoftAffinityLoadLimit {
		return observation.Sticky
	}
	pick := func(except, salt string) string {
		sum := 0.0
		for _, id := range available {
			if id != except {
				sum += float64(max(1, c.Runtime.Endpoints[resolved[id].AccountID].Weight))
			}
		}
		h := sha256.Sum256([]byte(seed + ":" + salt))
		threshold := float64(binary.BigEndian.Uint64(h[:8])>>11) / float64(uint64(1)<<53) * sum
		for _, id := range available {
			if id != except {
				threshold -= float64(max(1, c.Runtime.Endpoints[resolved[id].AccountID].Weight))
				if threshold < 0 {
					return id
				}
			}
		}
		return available[len(available)-1]
	}
	a := pick("", "a")
	if len(available) == 1 {
		return a
	}
	b := pick(a, "b")
	loadIndex := func(id string) float64 {
		obs := observation.Targets[id]
		errorRate := 0.0
		if obs.Samples > 0 {
			errorRate = float64(obs.Failures) / float64(obs.Samples)
		}
		latency := resolved[id].LatencyMS
		if obs.Samples > 0 {
			latency = (p.PriorStrength*latency + float64(obs.Samples)*obs.TotalP95MS) / (p.PriorStrength + float64(obs.Samples))
		}
		return .50*targetLoadRatio(c, id, resolved[id].AccountID, obs, p.UnboundedLoadCapacity) + .30*clamp01(latency/p.LatencyScaleMS) + .20*errorRate
	}
	if ai, bi := quantized(loadIndex(a)), quantized(loadIndex(b)); bi < ai || (bi == ai && b < a) {
		return b
	}
	return a
}

// judgeMarginThreshold / judgeComplexityThreshold：缺省 0.02 / 0.62；显式 0 表示恒满足。
func judgeMarginThreshold(c JudgeConfig) float64 {
	if c.MarginThreshold == nil {
		return 0.02
	}
	return clamp01(*c.MarginThreshold)
}

func judgeComplexityThreshold(c JudgeConfig) float64 {
	if c.ComplexityThreshold == nil {
		return 0.62
	}
	return clamp01(*c.ComplexityThreshold)
}
