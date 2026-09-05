package main

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"
)

// ========== Pure Planner: current target-based routing; full two-stage design in docs/design ==========

// CanonicalRequest 是规范化的请求表示
type CanonicalRequest struct {
	RequestID      string
	ModelID        string  // 客户端请求的 model ID
	RouteID        string  // 匹配的 Route ID
	APIKind        APIKind // chat 或 responses
	Messages       []CanonicalMessage
	Tools          []string // 工具名称列表
	HasTools       bool
	ToolChoice     string // auto/required/none/specific
	Stream         bool
	Temperature    *float64
	MaxTokens      *int
	ResponseFormat string // json_object/text/其他
	Reasoning      *ReasoningParams
	RawBody        map[string]any // 原始请求体（只读引用）
}

// CanonicalMessage 规范化消息
type CanonicalMessage struct {
	Role      string
	Content   string
	HasImages bool
	ToolCalls []string
}

// ReasoningParams 推理参数
type ReasoningParams struct {
	Effort string // low/medium/high/xhigh
	Budget *int
}

// RequestFeatures 从请求中提取的特征
type RequestFeatures struct {
	Text           string // 合并后的文本内容
	TextLength     int
	HasCode        bool     // 包含代码块
	HasImages      bool     // 包含图像
	NeedsTools     bool     // 需要工具调用
	NeedsVision    bool     // 需要视觉能力
	NeedsJSON      bool     // 需要 JSON 输出
	NeedsReasoning bool     // 需要推理能力
	Complexity     float64  // 0.0-1.0 复杂度评估
	TaskLabels     []string // 任务标签：code/analysis/creative/general 等
	RiskLabels     []string // 风险标签
	Keywords       []string // 提取的关键词
}

// HardEligibilityResult 硬资格检查结果
type HardEligibilityResult struct {
	Eligible []string            // 通过硬检查的候选
	Filtered []FilteredCandidate // 被过滤掉的候选及原因
}

// ModelRoutingResult retains its legacy name; current IDs refer to scored Targets.
type ModelRoutingResult struct {
	SelectedModels []string // Current selected Target IDs, ordered by score.
	Scores         map[string]float64
	ScoreBreakdown map[string]ScoreBreakdown
}

// ScoreBreakdown 分数分解（可解释性）
type ScoreBreakdown struct {
	Total       float64
	Quality     float64
	Cost        float64
	Latency     float64
	Reliability float64
	Capability  float64
	Cache       float64
	Sticky      float64
	Judge       float64
	Keyword     float64
	Components  map[string]float64 // 其他组件
}

// DeploymentRoutingResult describes target/account assignments; it is not a live Pool/P2C scheduler.
type DeploymentRoutingResult struct {
	SelectedTargets  []string          // 选中的 target（按优先级排序）
	AccountSelection map[string]string // target -> account 映射
	FallbackOrder    []string          // 故障转移顺序
}

// TypedPlan 类型化执行计划
type TypedPlan struct {
	Route         *RouteConfig `json:"-"`
	PlanID        string
	RouteID       string
	FlowID        string
	PlanType      string // direct/smart/moa/mov/race
	Nodes         []PlanNode
	MaxCalls      int     // Core plan size only; excludes probes, side work and protocol retries.
	MaxParallel   int     // 静态上界：最大并行数
	EstCost       float64 // Legacy sum of target price rates, not estimated request currency.
	EstLatency    int64   // Maximum target latency prior, not the plan critical path.
	Variant       string  // full/reduced/single_strong/single_fast
	Degraded      bool
	DegradeReason string
	BoundScope    string // core_strategy_only: excludes router judge, listeners, shadows and native/shim attempts
	EstimateBasis string // legacy relative indices, not a request cost or deadline prediction
}

// PlanNode 计划节点
type PlanNode struct {
	NodeID     string
	NodeType   string // invoke/select/fanout/judge/verify/gate/reduce/race/fallback/shadow/emit
	TargetID   string
	ModelID    string
	AccountID  string
	WorkClass  string   // essential/enhancement/background
	DependsOn  []string // 依赖的节点 ID
	MaxRetries int
	Timeout    int64
}

// PlannerMode 规划模式
type PlannerMode string

const (
	ModePlan    PlannerMode = "plan"    // 零外部调用，纯静态规划
	ModePreview PlannerMode = "preview" // Currently static; bounded probes remain a target design.
	ModeExecute PlannerMode = "execute" // 正常执行
)

// ========== Pure Planner ==========

// PurePlanner 是确定性、可测试的纯规划层
// 它不得：调用上游 HTTP、启动 goroutine、更新动态状态、写 Event Sink
type PurePlanner struct {
	catalog *RuntimeCatalog
	routes  map[string]RouteConfig
}

// NewPurePlanner 创建 Pure Planner
func NewPurePlanner(catalog *RuntimeCatalog, routes map[string]RouteConfig) *PurePlanner {
	return &PurePlanner{
		catalog: catalog,
		routes:  routes,
	}
}

// BuildCanonicalRequest 构建规范化请求
func (p *PurePlanner) BuildCanonicalRequest(requestID, modelID string, body map[string]any, kind APIKind, routeID string) *CanonicalRequest {
	cr := &CanonicalRequest{
		RequestID: requestID,
		ModelID:   modelID,
		RouteID:   routeID,
		APIKind:   kind,
		RawBody:   body,
	}

	// 提取 stream
	cr.Stream = getBool(body, "stream")

	// 提取 temperature
	if temp, ok := body["temperature"].(float64); ok {
		cr.Temperature = &temp
	}

	// Preserve the protocol's explicit generation cap; this is not a bill estimate.
	tokenKeys := []string{"max_completion_tokens", "max_tokens"}
	if kind == APIResponses {
		tokenKeys = []string{"max_output_tokens"}
	}
	for _, key := range tokenKeys {
		if n := anyToInt(body[key]); n > 0 {
			cr.MaxTokens = &n
			break
		}
	}
	if rf, ok := body["response_format"].(map[string]any); ok {
		cr.ResponseFormat = stringFromAny(rf["type"])
	}
	if kind == APIResponses {
		if text, ok := body["text"].(map[string]any); ok {
			if format, ok := text["format"].(map[string]any); ok {
				cr.ResponseFormat = stringFromAny(format["type"])
			}
		}
	}

	// 提取 tools
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		cr.HasTools = true
		for _, t := range tools {
			if tm, ok := t.(map[string]any); ok {
				if name, ok := tm["name"].(string); ok {
					cr.Tools = append(cr.Tools, name)
				}
				if fn, ok := tm["function"].(map[string]any); ok {
					if name, ok := fn["name"].(string); ok {
						cr.Tools = append(cr.Tools, name)
					}
				}
			}
		}
	}

	// 提取 tool_choice
	if tc, ok := body["tool_choice"]; ok {
		cr.ToolChoice = fmt.Sprintf("%v", tc)
	}

	// 提取 reasoning
	if reasoning, ok := body["reasoning"].(map[string]any); ok {
		cr.Reasoning = &ReasoningParams{
			Effort: stringFromAny(reasoning["effort"]),
		}
	}

	// 提取 messages
	cr.Messages = extractMessages(body, kind)

	return cr
}

// extractMessages 提取并规范化消息
func extractMessages(body map[string]any, kind APIKind) []CanonicalMessage {
	var messages []CanonicalMessage

	if kind == APIResponses {
		// Responses API: 从 input 提取
		if text, ok := body["input"].(string); ok {
			messages = append(messages, CanonicalMessage{Role: "user", Content: text})
		}
		if input, ok := body["input"].([]any); ok {
			for _, item := range input {
				if m, ok := item.(map[string]any); ok {
					msg := CanonicalMessage{
						Role:      stringFromAny(m["role"]),
						Content:   contentToText(m["content"]),
						HasImages: contentNeedsVision(m["content"]),
					}
					messages = append(messages, msg)
				} else if s, ok := item.(string); ok {
					messages = append(messages, CanonicalMessage{Role: "user", Content: s})
				}
			}
		}
		// 也检查 instructions
		if instructions, ok := body["instructions"].(string); ok && instructions != "" {
			messages = append([]CanonicalMessage{{Role: "system", Content: instructions}}, messages...)
		}
	} else {
		// Chat API: 从 messages 提取
		if msgs, ok := body["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					msg := CanonicalMessage{
						Role:      stringFromAny(mm["role"]),
						Content:   contentToText(mm["content"]),
						HasImages: contentNeedsVision(mm["content"]),
					}
					messages = append(messages, msg)
				}
			}
		}
	}

	return messages
}

// ExtractFeatures 从规范化请求中提取特征
// ExtractFeatures uses the same protocol predicates and complexity formula as
// auto.go. Static and execute modes differ in observations, not request meaning.
func (p *PurePlanner) ExtractFeatures(cr *CanonicalRequest) *RequestFeatures {
	body := cr.RawBody
	if body == nil {
		body = map[string]any{}
		msgs := []any{}
		for _, msg := range cr.Messages {
			content := any(msg.Content)
			if msg.HasImages {
				content = []any{map[string]any{"type": "text", "text": msg.Content}, map[string]any{"type": "image_url"}}
			}
			msgs = append(msgs, map[string]any{"role": msg.Role, "content": content})
		}
		if cr.APIKind == APIResponses {
			body["input"] = msgs
		} else {
			body["messages"] = msgs
		}
		if cr.HasTools {
			body["tools"] = []any{map[string]any{"type": "function"}}
		}
		if cr.ToolChoice != "" {
			body["tool_choice"] = cr.ToolChoice
		}
		if cr.ResponseFormat != "" {
			body["response_format"] = map[string]any{"type": cr.ResponseFormat}
		}
	}
	live := analyzeRequest(body, cr.APIKind)
	features := &RequestFeatures{
		Text: live.Text, TextLength: utf8.RuneCountInString(live.Text),
		NeedsTools: live.NeedsTools, NeedsJSON: live.NeedsJSON,
		HasImages: live.NeedsVision, NeedsVision: live.NeedsVision,
		Complexity:     live.Complexity,
		NeedsReasoning: cr.Reasoning != nil && cr.Reasoning.Effort != "",
	}
	features.HasCode = strings.Contains(features.Text, "```") || strings.Contains(features.Text, "func ") || strings.Contains(features.Text, "def ") || strings.Contains(features.Text, "class ")
	features.TaskLabels = extractTaskLabels(features.Text, features.HasCode)
	features.Keywords = extractKeywords(features.Text)
	return features
}

// extractTaskLabels 提取任务标签
func extractTaskLabels(text string, hasCode bool) []string {
	var labels []string
	textLower := strings.ToLower(text)

	if hasCode {
		labels = append(labels, "code")
	}
	if strings.Contains(textLower, "analyze") || strings.Contains(textLower, "analysis") {
		labels = append(labels, "analysis")
	}
	if strings.Contains(textLower, "creative") || strings.Contains(textLower, "write") || strings.Contains(textLower, "story") {
		labels = append(labels, "creative")
	}
	if strings.Contains(textLower, "translate") || strings.Contains(textLower, "summarize") {
		labels = append(labels, "language")
	}
	if strings.Contains(textLower, "math") || strings.Contains(textLower, "calculate") {
		labels = append(labels, "math")
	}
	if len(labels) == 0 {
		labels = append(labels, "general")
	}

	return labels
}

// extractKeywords 提取关键词
func extractKeywords(text string) []string {
	// 简单的关键词提取：按空格分割，过滤短词
	words := strings.Fields(strings.ToLower(text))
	keywordSet := make(map[string]bool)

	stopWords := map[string]bool{
		"the": true, "a": true, "an": true, "is": true, "are": true,
		"was": true, "were": true, "be": true, "been": true, "being": true,
		"have": true, "has": true, "had": true, "do": true, "does": true,
		"did": true, "will": true, "would": true, "could": true, "should": true,
		"may": true, "might": true, "must": true, "can": true, "shall": true,
		"to": true, "of": true, "in": true, "for": true, "on": true, "with": true,
		"at": true, "by": true, "from": true, "as": true, "into": true, "about": true,
		"it": true, "its": true, "this": true, "that": true, "these": true, "those": true,
		"i": true, "you": true, "he": true, "she": true, "we": true, "they": true,
		"me": true, "him": true, "her": true, "us": true, "them": true,
		"and": true, "or": true, "but": true, "if": true, "then": true, "else": true,
		"when": true, "where": true, "why": true, "how": true, "what": true, "which": true,
		"who": true, "whom": true, "whose": true,
	}

	for _, word := range words {
		// 清理标点
		word = strings.Trim(word, ".,;:!?\"'()[]{}")
		if len(word) >= 4 && !stopWords[word] {
			keywordSet[word] = true
		}
	}

	keywords := make([]string, 0, len(keywordSet))
	for k := range keywordSet {
		keywords = append(keywords, k)
	}
	sort.Strings(keywords)

	// 限制数量
	if len(keywords) > 20 {
		keywords = keywords[:20]
	}

	return keywords
}

// CheckHardEligibility 执行硬资格检查
func (p *PurePlanner) CheckHardEligibility(candidates []string, features *RequestFeatures, kind APIKind) *HardEligibilityResult {
	result := &HardEligibilityResult{
		Eligible: make([]string, 0),
		Filtered: make([]FilteredCandidate, 0),
	}

	for _, targetID := range candidates {
		target, ok := p.catalog.Targets[targetID]
		if !ok {
			result.Filtered = append(result.Filtered, FilteredCandidate{
				Target: targetID,
				Reason: "target_not_found",
			})
			continue
		}

		if !targetAllowsKind(target, kind) && !(kind == APIResponses && targetAllowsKind(target, APIChat)) {
			result.Filtered = append(result.Filtered, FilteredCandidate{Target: targetID, Reason: "protocol_or_capability_not_supported"})
			continue
		}

		// 检查工具支持
		if features.NeedsTools && !target.Capabilities.Tools {
			result.Filtered = append(result.Filtered, FilteredCandidate{
				Target: targetID,
				Reason: "tools_required_but_not_supported",
			})
			continue
		}

		// 检查视觉支持
		if features.NeedsVision && !target.Capabilities.Vision {
			result.Filtered = append(result.Filtered, FilteredCandidate{
				Target: targetID,
				Reason: "vision_required_but_not_supported",
			})
			continue
		}

		// 检查 JSON 支持
		if features.NeedsJSON && !target.Capabilities.JSON {
			result.Filtered = append(result.Filtered, FilteredCandidate{
				Target: targetID,
				Reason: "json_required_but_not_supported",
			})
			continue
		}

		result.Eligible = append(result.Eligible, targetID)
	}

	return result
}

// ModelRouting 执行阶段一：模型路由
func (p *PurePlanner) ModelRouting(eligible []string, route RouteConfig, features *RequestFeatures, sticky string) *ModelRoutingResult {
	result := &ModelRoutingResult{
		SelectedModels: make([]string, 0),
		Scores:         make(map[string]float64),
		ScoreBreakdown: make(map[string]ScoreBreakdown),
	}

	weights := defaultSmartWeights(route.Objective, route.Weights)

	// 计算最大成本和延迟（用于归一化）
	maxCost, maxLatency := p.computeMaxCostLatency(eligible)

	type scoredTarget struct {
		Name      string
		Score     float64
		Breakdown ScoreBreakdown
	}
	scored := make([]scoredTarget, 0, len(eligible))

	for _, targetID := range eligible {
		target, ok := p.catalog.Targets[targetID]
		if !ok {
			continue
		}

		target.Name = targetID
		breakdown := p.scoreTarget(target, route, weights, features, maxCost, maxLatency, sticky == targetID)
		scored = append(scored, scoredTarget{
			Name:      targetID,
			Score:     breakdown.Total,
			Breakdown: breakdown,
		})
	}

	// 按分数降序排序
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].Score > scored[j].Score
	})

	for _, st := range scored {
		result.SelectedModels = append(result.SelectedModels, st.Name)
		result.Scores[st.Name] = st.Score
		result.ScoreBreakdown[st.Name] = st.Breakdown
	}

	return result
}

// computeMaxCostLatency 计算最大成本和延迟
func (p *PurePlanner) computeMaxCostLatency(candidates []string) (float64, float64) {
	maxCost := 0.0
	maxLatency := 0.0

	for _, targetID := range candidates {
		target, ok := p.catalog.Targets[targetID]
		if !ok {
			continue
		}
		cost := target.CostIn + target.CostOut
		if cost > maxCost {
			maxCost = cost
		}
		if target.LatencyMS > maxLatency {
			maxLatency = target.LatencyMS
		}
	}

	if maxCost == 0 {
		maxCost = 1
	}
	if maxLatency == 0 {
		maxLatency = 1
	}

	return maxCost, maxLatency
}

// scoreTarget 计算目标分数（可解释）
func (p *PurePlanner) scoreTarget(target ResolvedTarget, route RouteConfig, weights SmartWeights, features *RequestFeatures, maxCost, maxLatency float64, isSticky bool) ScoreBreakdown {
	f := requestFeatures{Text: features.Text, NeedsTools: features.NeedsTools, NeedsJSON: features.NeedsJSON, NeedsVision: features.NeedsVision, Complexity: features.Complexity}
	// Pure planning has no cache observation and never invokes a judge.
	b := sharedScoreBreakdown(target, weights, features.Complexity, maxCost, maxLatency, 0, 0, isSticky, f)
	b.Keyword = keywordRuleScore(route.KeywordRules, target, target.Name, features.Text)
	b.Components["keyword"] = b.Keyword
	b.Total += b.Keyword
	return b
}

// ========== Typed Plan Compiler ==========

// CompileTypedPlan 编译类型化执行计划
func (p *PurePlanner) CompileTypedPlan(route RouteConfig, modelResult *ModelRoutingResult, mode PlannerMode) *TypedPlan {
	plan := &TypedPlan{
		PlanID:        randomID("plan_"),
		Route:         &route,
		RouteID:       route.Kind,
		PlanType:      route.Type,
		Nodes:         make([]PlanNode, 0),
		MaxCalls:      1,
		MaxParallel:   1,
		Variant:       "full",
		BoundScope:    "core_strategy_only",
		EstimateBasis: "est_cost=sum_target_price_rates; est_latency=max_target_latency_ms; neither_is_a_request_budget",
	}

	switch route.Type {
	case "direct":
		p.compileDirectPlan(plan, route, modelResult)
	case "auto":
		p.compileAutoPlan(plan, route, modelResult)
	case "moa":
		p.compileMoAPlan(plan, route, modelResult)
	case "mov":
		p.compileMoVPlan(plan, route, modelResult, mode)
	default:
		p.compileDirectPlan(plan, route, modelResult)
	}

	p.estimatePlanCostLatency(plan)
	return plan
}

func (p *PurePlanner) compileDirectPlan(plan *TypedPlan, route RouteConfig, modelResult *ModelRoutingResult) {
	plan.PlanType = "direct"
	plan.MaxCalls = 1 + len(route.Fallbacks)
	plan.MaxParallel = 1

	primaryTarget := route.Target
	if primaryTarget == "" && len(route.Candidates) > 0 {
		primaryTarget = route.Candidates[0]
	}
	if primaryTarget == "" && len(modelResult.SelectedModels) > 0 {
		primaryTarget = modelResult.SelectedModels[0]
	}

	if primaryTarget != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{
			NodeID:    "primary",
			NodeType:  "invoke",
			TargetID:  primaryTarget,
			WorkClass: "essential",
		})
	}

	for i, fb := range route.Fallbacks {
		plan.Nodes = append(plan.Nodes, PlanNode{
			NodeID:    fmt.Sprintf("fallback_%d", i),
			NodeType:  "fallback",
			TargetID:  fb,
			WorkClass: "essential",
			DependsOn: []string{"primary"},
		})
	}
}

func (p *PurePlanner) compileAutoPlan(plan *TypedPlan, route RouteConfig, modelResult *ModelRoutingResult) {
	targets := uniqueStrings(append(append([]string{}, modelResult.SelectedModels...), route.Fallbacks...))
	route.Target = ""
	route.Fallbacks = nil
	if len(targets) > 0 {
		route.Target = targets[0]
		route.Fallbacks = targets[1:]
	}
	p.compileDirectPlan(plan, route, modelResult)
	plan.PlanType = "auto"
}

func (p *PurePlanner) compileMoAPlan(plan *TypedPlan, route RouteConfig, modelResult *ModelRoutingResult) {
	plan.PlanType = "moa"
	plan.FlowID = route.Flow

	references := route.References
	aggregator := route.Aggregator

	plan.MaxCalls = len(references) + 1
	plan.MaxParallel = effectiveParallelism(route.Parallelism, len(references))

	refNodeIDs := make([]string, 0, len(references))
	for i, ref := range references {
		nodeID := fmt.Sprintf("ref_%d", i)
		refNodeIDs = append(refNodeIDs, nodeID)
		plan.Nodes = append(plan.Nodes, PlanNode{
			NodeID:    nodeID,
			NodeType:  "invoke",
			TargetID:  ref,
			WorkClass: "essential",
		})
	}

	if aggregator != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{
			NodeID:    "aggregate",
			NodeType:  "reduce",
			TargetID:  aggregator,
			WorkClass: "essential",
			DependsOn: refNodeIDs,
		})
	}
	for i, target := range uniqueStrings(route.Fallbacks) {
		if target != aggregator {
			plan.Nodes = append(plan.Nodes, PlanNode{NodeID: fmt.Sprintf("fallback_%d", i), NodeType: "fallback", TargetID: target, WorkClass: "essential", DependsOn: []string{"aggregate"}})
		}
	}
	plan.MaxCalls = len(plan.Nodes)

}

func (p *PurePlanner) compileMoVPlan(plan *TypedPlan, route RouteConfig, models *ModelRoutingResult, mode PlannerMode) {
	plan.PlanType = "mov"
	plan.FlowID = firstNonEmpty(route.Flow, "parallel_synthesize_v1")
	plan.MaxParallel = 1
	add := func(id, kind, target, class string, deps []string) {
		if target != "" {
			plan.Nodes = append(plan.Nodes, PlanNode{NodeID: id, NodeType: kind, TargetID: target, WorkClass: class, DependsOn: deps})
		}
	}
	sequence := func(targets []string) {
		prev := ""
		for i, target := range uniqueStrings(targets) {
			deps := []string{}
			if prev != "" {
				deps = []string{prev}
			}
			id := fmt.Sprintf("stage_%d", i)
			add(id, "invoke", target, "essential", deps)
			prev = id
		}
	}
	switch plan.FlowID {
	case "parallel_synthesize_v1", "moa_parallel_synthesize_v1", "map_reduce_specialists_v1":
		if len(route.References) == 0 {
			route.References = route.Candidates
		}
		if route.Aggregator == "" {
			route.Aggregator = firstAvailable("", route.Fallbacks, route.Candidates)
		}
		p.compileMoAPlan(plan, route, models)
		plan.PlanType = "mov"
	case "parallel_judge_select_v1":
		refs := uniqueStrings(append(append([]string{}, route.Candidates...), route.References...))
		ids := []string{}
		for i, target := range refs {
			id := fmt.Sprintf("candidate_%d", i)
			ids = append(ids, id)
			add(id, "invoke", target, "essential", nil)
		}
		add("judge", "judge", firstNonEmpty(route.Judge.Target, route.Aggregator), "enhancement", ids)
		plan.MaxParallel = effectiveParallelism(route.Parallelism, len(refs))
	case "best_of_n_self_consistency_v1":
		refs := append([]string{}, route.References...)
		if len(refs) == 0 {
			target := firstAvailable(firstNonEmpty(route.Target, route.Aggregator), route.Candidates)
			n := route.Parallelism
			if n <= 0 {
				n = 3
			}
			for i := 0; i < n; i++ {
				refs = append(refs, target)
			}
		}
		ids := []string{}
		for i, target := range refs {
			id := fmt.Sprintf("sample_%d", i)
			ids = append(ids, id)
			add(id, "invoke", target, "essential", nil)
		}
		aggregator := route.Aggregator
		if aggregator == "" && len(refs) > 0 {
			aggregator = refs[0]
		}
		add("disagreement_escalation", "reduce", aggregator, "essential", ids)
		for i, target := range uniqueStrings(route.Fallbacks) {
			if target != aggregator {
				add(fmt.Sprintf("fallback_%d", i), "fallback", target, "essential", []string{"disagreement_escalation"})
			}
		}
		plan.MaxParallel = effectiveParallelism(route.Parallelism, len(refs))
	case "propose_critique_revise_v1":
		primary := firstAvailable(route.Target, route.Candidates, route.References, []string{route.Aggregator})
		add("propose", "invoke", primary, "essential", nil)
		add("critique", "verify", nthAvailable(1, route.Candidates, route.References), "enhancement", []string{"propose"})
		add("revise", "invoke", firstNonEmpty(route.Aggregator, nthAvailable(2, route.Candidates, route.References), primary), "essential", []string{"critique"})
	case "serial_chain_relay_v1":
		sequence(append(append(append([]string{route.Target}, route.Candidates...), route.References...), route.Aggregator))
	case "verify_then_escalate_v1":
		primary := firstAvailable(route.Target, route.Candidates, route.References)
		add("primary", "invoke", primary, "essential", nil)
		verifier := firstNonEmpty(route.Judge.Target, nthAvailable(1, route.Candidates, route.References))
		if verifier != "" {
			add("verify", "verify", verifier, "enhancement", []string{"primary"})
			add("escalate", "invoke", firstNonEmpty(route.Aggregator, nthAvailable(2, route.Candidates, route.References), primary), "essential", []string{"verify"})
		}
	case "cascade_budget_v1":
		sequence(append(append([]string{route.Target}, route.Candidates...), route.Fallbacks...))
	case "dual_path_tool_acting_v1", "shadow_evaluation_v1":
		add("primary", "invoke", firstAvailable(route.Target, route.Candidates, []string{route.Aggregator}), "essential", nil)
	case "parallel_race_max_output_v1", "race_max_output_v1", "max_output_race_v1", "boundary_guard_race_v1", "parallel_boundary_guard_race_v1", "degradation_guard_race_v1", "effort_ladder_race_v1", "reasoning_effort_ladder_race_v1":
		if (plan.FlowID == "effort_ladder_race_v1" || plan.FlowID == "reasoning_effort_ladder_race_v1") && len(route.Race.Efforts) == 0 {
			route.Race.Efforts = []string{"medium", "high"}
		}
		attempts := buildRacePlans(route)
		for i, attempt := range attempts {
			add(fmt.Sprintf("race_%d", i), "race", attempt.Target, "essential", nil)
		}
		plan.MaxParallel = effectiveParallelism(route.Parallelism, len(attempts))
	case "serial_boundary_escalate_v1", "boundary_guard_escalate_v1":
		sequence(append(append([]string{firstAvailable(route.Target, route.Candidates, route.References), route.Aggregator}, route.Fallbacks...), route.References...))
	}
	plan.MaxCalls = len(plan.Nodes)
}

func (p *PurePlanner) estimatePlanCostLatency(plan *TypedPlan) {
	totalCost := 0.0
	maxLatency := int64(0)
	for _, node := range plan.Nodes {
		if target, ok := p.catalog.Targets[node.TargetID]; ok {
			totalCost += target.CostIn + target.CostOut
			if int64(target.LatencyMS) > maxLatency {
				maxLatency = int64(target.LatencyMS)
			}
		}
	}
	plan.EstCost = totalCost
	plan.EstLatency = maxLatency
}

// ========== Plan/Preview/Execute 模式 ==========

type PlanRequest struct {
	RequestID string
	ModelID   string
	Body      map[string]any
	APIKind   APIKind
	Mode      PlannerMode
}

type PlanResult struct {
	Plan             *TypedPlan
	CanonicalRequest *CanonicalRequest
	Features         *RequestFeatures
	Eligibility      *HardEligibilityResult
	ModelRouting     *ModelRoutingResult
	Decision         *DecisionEvent
	PlanEvent        *PlanEvent
	Err              error
}

// Plan 执行纯规划（零外部调用）
func (p *PurePlanner) Plan(req PlanRequest, route RouteConfig, sticky string) PlanResult {
	result := PlanResult{}

	result.CanonicalRequest = p.BuildCanonicalRequest(req.RequestID, req.ModelID, req.Body, req.APIKind, route.Kind)
	result.Features = p.ExtractFeatures(result.CanonicalRequest)

	candidates := append([]string(nil), route.Candidates...)
	switch route.Type {
	case "direct":
		candidates = uniqueStrings(append(append([]string{route.Target}, route.Candidates...), route.Fallbacks...))
	case "moa", "mov":
		candidates = movPrimaryTargets(route)
	}
	if len(candidates) == 0 {
		for name := range p.catalog.Targets {
			candidates = append(candidates, name)
		}
		sort.Strings(candidates)
	}

	result.Eligibility = p.CheckHardEligibility(uniqueStrings(candidates), result.Features, req.APIKind)
	if route.Type == "auto" {
		kept := make([]string, 0, len(result.Eligibility.Eligible))
		for _, id := range result.Eligibility.Eligible {
			if targetSatisfiesRequiredKeywordRules(route.KeywordRules, p.catalog.Targets[id], id, result.Features.Text) {
				kept = append(kept, id)
			} else {
				result.Eligibility.Filtered = append(result.Eligibility.Filtered, FilteredCandidate{Target: id, Reason: "required_keyword_rule"})
			}
		}
		result.Eligibility.Eligible = kept
	}
	if len(result.Eligibility.Eligible) == 0 {
		result.Err = fmt.Errorf("no eligible candidates after hard filters")
		return result
	}

	result.ModelRouting = p.ModelRouting(result.Eligibility.Eligible, route, result.Features, sticky)
	if route.Type == "direct" {
		primary := firstAvailable(route.Target, route.Candidates)
		if !stringInSlice(primary, result.Eligibility.Eligible) {
			result.Err = fmt.Errorf("direct primary target %q is ineligible", primary)
			return result
		}
		result.ModelRouting.SelectedModels = uniqueStrings(append([]string{primary}, result.ModelRouting.SelectedModels...))
	}
	result.Plan = p.CompileTypedPlan(route, result.ModelRouting, req.Mode)
	result.Decision = p.buildDecisionEvent(req, route, result)
	result.PlanEvent = p.buildPlanEvent(req, result.Plan)

	return result
}

func (p *PurePlanner) buildDecisionEvent(req PlanRequest, route RouteConfig, result PlanResult) *DecisionEvent {
	evt := NewDecisionEvent(req.RequestID, route.Kind, req.ModelID)
	evt.MatchReason = "route_configured"
	evt.CandidatesIn = route.Candidates
	evt.CandidatesOut = result.ModelRouting.SelectedModels
	evt.FilteredOut = result.Eligibility.Filtered
	if len(result.ModelRouting.SelectedModels) > 0 {
		evt.SelectedTarget = result.ModelRouting.SelectedModels[0]
		evt.SelectionReason = "highest_score"
	}
	evt.Complexity = result.Features.Complexity
	evt.JudgeEnabled = route.Judge.Enabled
	return evt
}

func (p *PurePlanner) buildPlanEvent(req PlanRequest, plan *TypedPlan) *PlanEvent {
	evt := NewPlanEvent(req.RequestID, plan.PlanID, plan.RouteID)
	evt.FlowID = plan.FlowID
	evt.PlanVariant = plan.Variant
	evt.MaxCalls = plan.MaxCalls
	evt.MaxParallel = plan.MaxParallel
	evt.EstimatedCost = plan.EstCost
	evt.Degraded = plan.Degraded
	evt.DegradeReason = plan.DegradeReason
	for _, node := range plan.Nodes {
		evt.Nodes = append(evt.Nodes, node.NodeID)
	}
	return evt
}

// CompileResolvedPlan preserves the actual request decision (judge, keyword
// requirements, sticky choice and explicit target overrides). Never score twice.
func (p *PurePlanner) CompileResolvedPlan(d RouteDecision) *TypedPlan {
	route := d.Route
	route.Type = "direct"
	route.Target = ""
	route.Candidates = nil
	route.Fallbacks = nil
	if len(d.TargetNames) > 0 {
		route.Target = d.TargetNames[0]
		route.Fallbacks = append([]string(nil), d.TargetNames[1:]...)
	}
	plan := p.CompileTypedPlan(route, &ModelRoutingResult{}, ModeExecute)
	plan.RouteID = d.RouteName
	if d.Route.Type == "auto" {
		plan.PlanType = "auto"
	}
	return plan
}

// StaticPlan uses the same route resolution and candidate ordering as live HTTP,
// but with isolated empty observations and forced dry-run. It does not construct
// a live Server, write state_dir, call a judge, launch shadows or emit events.
func StaticPlan(cfg Config, req PlanRequest) (PlanResult, string) {
	cfg.Runtime = cfg.Resolve()
	view := &Server{cfg: cfg, metrics: NewMetrics(), sticky: NewStickyStore(), planner: NewPurePlanner(&cfg.Runtime, cfg.Routes)}
	body := cloneJSONMap(req.Body)
	body["model"] = req.ModelID
	request, _ := http.NewRequest("POST", "http://xrouter.invalid/v1/chat/completions", nil)
	controls, err := view.controlsFromRequest(request, body)
	if err != nil {
		return PlanResult{Err: err}, ""
	}
	controls.DryRun = true
	decision, err := view.resolveWithControls(req.ModelID, body, req.APIKind, request, controls)
	if err != nil {
		return PlanResult{Err: err}, ""
	}
	planner := view.planner
	canonical := planner.BuildCanonicalRequest(req.RequestID, req.ModelID, body, req.APIKind, decision.RouteName)
	result := PlanResult{CanonicalRequest: canonical, Features: planner.ExtractFeatures(canonical)}
	if decision.Route.Type == "direct" || decision.Route.Type == "auto" {
		result.Plan = planner.CompileResolvedPlan(decision)
	} else {
		result.Plan = planner.CompileTypedPlan(decision.Route, &ModelRoutingResult{}, ModePlan)
	}
	result.Eligibility = &HardEligibilityResult{Eligible: []string{}, Filtered: []FilteredCandidate{}}
	result.ModelRouting = &ModelRoutingResult{SelectedModels: []string{}, Scores: map[string]float64{}, ScoreBreakdown: map[string]ScoreBreakdown{}}
	if decision.Route.Type == "auto" {
		route := decision.Route
		if controls.Objective != "" {
			route.Objective = controls.Objective
		}
		ids := append([]string{}, route.Candidates...)
		if len(ids) == 0 {
			for id := range cfg.Runtime.Targets {
				ids = append(ids, id)
			}
			sort.Strings(ids)
		}
		result.Eligibility = planner.CheckHardEligibility(uniqueStrings(ids), result.Features, req.APIKind)
		kept := []string{}
		for _, id := range result.Eligibility.Eligible {
			if targetSatisfiesRequiredKeywordRules(route.KeywordRules, cfg.Runtime.Targets[id], id, result.Features.Text) {
				kept = append(kept, id)
			} else {
				result.Eligibility.Filtered = append(result.Eligibility.Filtered, FilteredCandidate{Target: id, Reason: "required_keyword_rule"})
			}
		}
		result.Eligibility.Eligible = kept
		result.ModelRouting = planner.ModelRouting(kept, route, result.Features, "")
	} else {
		// Fixed direct / flow roles have no model-ranking decision.
		result.Eligibility.Eligible = append([]string{}, decision.TargetNames...)
	}
	result.Decision = planner.buildDecisionEvent(req, decision.Route, result)
	result.Decision.RouteID = decision.RouteName
	result.Decision.Complexity = decision.Complexity
	if len(decision.TargetNames) > 0 {
		result.Decision.SelectedTarget = decision.TargetNames[0]
	}
	result.Plan.RouteID = decision.RouteName
	if len(result.Plan.Nodes) == 0 {
		result.Err = fmt.Errorf("route has no executable plan nodes")
	}
	result.PlanEvent = planner.buildPlanEvent(req, result.Plan)
	return result, decision.RouteName
}
