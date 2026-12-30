package main

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"
)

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
	Text                    string // 合并后的文本内容
	TextLength              int
	HasCode                 bool     // 包含代码块
	HasImages               bool     // 包含图像
	NeedsTools              bool     // 需要工具调用
	NeedsVision             bool     // 需要视觉能力
	NeedsJSON               bool     // 需要 JSON 输出
	NeedsReasoning          bool     // 需要推理能力
	Complexity              float64  // 0.0-1.0 复杂度评估
	TaskLabels              []string // 任务标签：code/analysis/creative/general 等
	RiskLabels              []string // 风险标签
	Keywords                []string // 提取的关键词
	EstimatedInputTokens    int
	MaxOutputTokens         int
	TokenEstimateBasis      string
	RequiresNativeResponses bool
}

// HardEligibilityResult 硬资格检查结果
type HardEligibilityResult struct {
	Eligible []string            // 通过硬检查的候选
	Filtered []FilteredCandidate // 被过滤掉的候选及原因
}

// ModelRoutingResult 是逻辑 Model 排名；账号副本不是额外的选模候选。
type ModelRoutingResult struct {
	SelectedModels []string // Logical Model IDs, ordered by score.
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
	routing        *TwoStageResult
	controls       XRouterControls // 请求入口解析后的控制上下文；执行期刷新观测与亲和使用
	Route          *RouteConfig    `json:"-"`
	PlanID         string
	RouteID        string
	FlowID         string
	PlanType       string // direct/smart/moa/mov/race
	Nodes          []PlanNode
	MaxCalls       int     // Core plan size only; excludes probes, side work and protocol retries.
	MaxParallel    int     // 静态上界：最大并行数
	EstCost        float64 // Legacy sum of target price rates, not estimated request currency.
	EstLatency     int64   // Maximum target latency prior, not the plan critical path.
	Variant        string  // full/reduced/single_strong/single_fast
	Degraded       bool
	DegradeReason  string
	BoundScope     string // core_strategy_only: excludes router judge, listeners, shadows and native/shim attempts
	EstimateBasis  string // legacy relative indices, not a request cost or deadline prediction
	ScoringVersion string `json:",omitempty"`
}

// PlanNode 计划节点
type PlanNode struct {
	callLimit        int // 裁减后可用的派发次数，0 表示允许尝试每个候选部署一次。
	NodeID           string
	NodeType         string // invoke/select/fanout/judge/verify/gate/reduce/race/fallback/shadow/emit
	TargetID         string
	ModelID          string
	PoolID           string   `json:",omitempty"`
	CandidateTargets []string `json:",omitempty"` // Auto 执行范围；TargetID 只是规划快照的预测部署。
	AccountID        string
	WorkClass        string   // essential/enhancement/background
	DependsOn        []string // 依赖的节点 ID
	MaxRetries       int
	Timeout          int64
}

// PlannerMode 规划模式
type PlannerMode string

const (
	ModePlan    PlannerMode = "plan"    // 零外部调用，纯静态规划
	ModePreview PlannerMode = "preview" // Currently static; bounded probes remain a target design.
	ModeExecute PlannerMode = "execute" // 正常执行
)

// PurePlanner 是确定性、可测试的纯规划层
// 它不得：调用上游 HTTP、启动 goroutine、更新动态状态、写 Event Sink
type PurePlanner struct {
	catalog *RuntimeCatalog
}

// NewPurePlanner 创建 Pure Planner
func NewPurePlanner(catalog *RuntimeCatalog, routes map[string]RouteConfig) *PurePlanner {
	return &PurePlanner{catalog: catalog}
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

	cr.Stream = getBool(body, "stream")

	if temp, ok := body["temperature"].(float64); ok {
		cr.Temperature = &temp
	}

	// Preserve the protocol's explicit generation cap; this is not a bill estimate.
	if n := requestOutputTokenCap(body, kind); n > 0 {
		cr.MaxTokens = &n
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

	if tc, ok := body["tool_choice"]; ok {
		cr.ToolChoice = fmt.Sprintf("%v", tc)
	}

	if reasoning, ok := body["reasoning"].(map[string]any); ok {
		cr.Reasoning = &ReasoningParams{
			Effort: stringFromAny(reasoning["effort"]),
		}
	}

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
		body["stream"] = cr.Stream
		if cr.MaxTokens != nil {
			key := "max_completion_tokens"
			if cr.APIKind == APIResponses {
				key = "max_output_tokens"
			}
			body[key] = *cr.MaxTokens
		}
	}
	live := analyzeRequest(body, cr.APIKind)
	live.EstimatedInputTokens = estimateRequestInputTokens(body)
	features := &RequestFeatures{
		Text: live.Text, TextLength: utf8.RuneCountInString(live.Text),
		NeedsTools: live.NeedsTools, NeedsJSON: live.NeedsJSON,
		HasImages: live.NeedsVision, NeedsVision: live.NeedsVision,
		Complexity:              live.Complexity,
		NeedsReasoning:          cr.Reasoning != nil && cr.Reasoning.Effort != "",
		EstimatedInputTokens:    live.EstimatedInputTokens,
		MaxOutputTokens:         live.MaxOutputTokens,
		TokenEstimateBasis:      "request_json_utf8_bytes; not provider tokenization, image tokens or stored Responses history",
		RequiresNativeResponses: live.RequiresNativeResponses,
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

	for _, word := range words {
		// 清理标点
		word = strings.Trim(word, ".,;:!?\"'()[]{}")
		if len(word) >= 4 && !isKeywordStopWord(word) {
			keywordSet[word] = true
		}
	}

	keywords := make([]string, 0, len(keywordSet))
	for k := range keywordSet {
		keywords = append(keywords, k)
	}
	sort.Strings(keywords)

	if len(keywords) > 20 {
		keywords = keywords[:20]
	}

	return keywords
}

func isKeywordStopWord(word string) bool {
	switch word {
	case "were", "been", "being", "have", "does", "will", "would", "could", "should", "might", "must", "shall", "with", "from", "into", "about", "this", "that", "these", "those", "they", "them", "then", "else", "when", "where", "what", "which", "whom", "whose":
		return true
	default:
		return false
	}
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

		live := requestFeatures{NeedsTools: features.NeedsTools, NeedsVision: features.NeedsVision, NeedsJSON: features.NeedsJSON,
			EstimatedInputTokens: features.EstimatedInputTokens, MaxOutputTokens: features.MaxOutputTokens, RequiresNativeResponses: features.RequiresNativeResponses}
		if reason := targetIneligibilityReason(target, live, kind); reason != "" {
			result.Filtered = append(result.Filtered, FilteredCandidate{Target: targetID, Reason: reason})
			continue
		}

		result.Eligible = append(result.Eligible, targetID)
	}

	return result
}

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
	if route.ScoreNormalization != nil {
		plan.ScoringVersion = route.ScoreNormalization.Version
	}

	switch route.Type {
	case "direct":
		p.compileDirectPlan(plan, route, modelResult)
	case "auto":
		// Auto 必须由已解析的两阶段结果编译，不能把 Model IDs 当作 Targets。
		plan.Degraded, plan.DegradeReason = true, "auto requires CompileResolvedPlan and a two-stage decision"
		plan.MaxCalls = 0
	case "moa":
		p.compileMoAPlan(plan, route, modelResult)
	case "mov":
		linkedExtensions().CompileMoV(p, plan, route, modelResult, mode)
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
	case "parallel_synthesize_v1", "moa_parallel_synthesize_v1", "parallel_synthesize_v2", "map_reduce_specialists_v1":
		if len(route.References) == 0 {
			route.References = route.Candidates
		}
		if route.Aggregator == "" {
			route.Aggregator = firstAvailable("", route.Fallbacks, route.Candidates)
		}
		p.compileMoAPlan(plan, route, models)
		plan.PlanType = "mov"
	case "map_reduce_specialists_v2":
		// 上界 = 1 split + max_subtasks 个 map（specialist 轮转）+ 1 reduce + fallbacks。
		maxSubtasks := route.MaxSubtasks
		if maxSubtasks > 8 {
			break
		}
		if maxSubtasks <= 0 {
			maxSubtasks = 4
		}
		if len(route.References) >= 2 {
			splitter, specialists := route.References[0], route.References[1:]
			add("split", "invoke", splitter, "essential", nil)
			ids := []string{"split"}
			for i := 0; i < maxSubtasks; i++ {
				id := fmt.Sprintf("map_%d", i)
				ids = append(ids, id)
				add(id, "invoke", specialists[i%len(specialists)], "essential", []string{"split"})
			}
			reducer := firstNonEmpty(route.Aggregator, splitter)
			add("reduce", "reduce", reducer, "essential", ids)
			for i, fallback := range uniqueStrings(route.Fallbacks) {
				if fallback != reducer {
					add(fmt.Sprintf("fallback_%d", i), "fallback", fallback, "essential", []string{"reduce"})
				}
			}
			plan.MaxParallel = effectiveParallelism(route.Parallelism, maxSubtasks)
		}
	case "parallel_judge_select_v1", "parallel_judge_select_v2":
		refs := uniqueStrings(append(append([]string{}, route.Candidates...), route.References...))
		ids := []string{}
		for i, target := range refs {
			id := fmt.Sprintf("candidate_%d", i)
			ids = append(ids, id)
			add(id, "invoke", target, "essential", nil)
		}
		add("judge", "judge", firstNonEmpty(route.Judge.Target, route.Aggregator), "enhancement", ids)
		plan.MaxParallel = effectiveParallelism(route.Parallelism, len(refs))
	case "best_of_n_v2":
		// 上界 = sample_max（默认 5，上界 16）个独立采样 + 无多数时的显式聚合 + fallbacks。
		target := firstNonEmpty(route.Target, route.Aggregator)
		if target == "" && len(route.Candidates) > 0 {
			target = route.Candidates[0]
		}
		if target != "" {
			nMax := route.SampleMax
			if nMax <= 0 {
				nMax = 5
			}
			if nMax > 16 {
				nMax = 16
			}
			ids := []string{}
			for i := 0; i < nMax; i++ {
				id := fmt.Sprintf("sample_%d", i)
				ids = append(ids, id)
				add(id, "invoke", target, "essential", nil)
			}
			agg := firstNonEmpty(route.Aggregator, target)
			add("majority_escalation", "reduce", agg, "essential", ids)
			for i, fallback := range uniqueStrings(route.Fallbacks) {
				if fallback != agg {
					add(fmt.Sprintf("fallback_%d", i), "fallback", fallback, "essential", []string{"majority_escalation"})
				}
			}
			plan.MaxParallel = effectiveParallelism(route.Parallelism, nMax)
		}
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
	case "propose_critique_revise_v2":
		// 上界 = 1 draft + 全部 critic（任一失败整体失败）+ 1 revise。
		draftTarget := firstAvailable(route.Target, route.Candidates, route.References, []string{route.Aggregator})
		critics := uniqueStrings(append(append([]string{}, route.Candidates...), route.References...))
		if draftTarget != "" && len(critics) > 0 {
			add("propose", "invoke", draftTarget, "essential", nil)
			ids := []string{"propose"}
			for i, critic := range critics {
				id := fmt.Sprintf("critic_%d", i)
				ids = append(ids, id)
				add(id, "verify", critic, "enhancement", []string{"propose"})
			}
			add("revise", "invoke", firstNonEmpty(route.Aggregator, draftTarget), "essential", ids)
		}
	case "serial_chain_relay_v1":
		sequence(append(append(append([]string{route.Target}, route.Candidates...), route.References...), route.Aggregator))
	case "serial_chain_relay_v2":
		// 与运行时一致不去重：同一 Target 可在多个 stage 重复并各计一次派发。
		chain := append(append([]string{}, route.Candidates...), route.References...)
		if route.Target != "" {
			chain = append([]string{route.Target}, chain...)
		}
		if route.Aggregator != "" {
			chain = append(chain, route.Aggregator)
		}
		prev := ""
		for i, target := range chain {
			deps := []string{}
			if prev != "" {
				deps = []string{prev}
			}
			id := fmt.Sprintf("stage_%d", i)
			add(id, "invoke", target, "essential", deps)
			prev = id
		}
	case "verify_then_escalate_v1":
		primary := firstAvailable(route.Target, route.Candidates, route.References)
		add("primary", "invoke", primary, "essential", nil)
		verifier := firstNonEmpty(route.Judge.Target, nthAvailable(1, route.Candidates, route.References))
		if verifier != "" {
			add("verify", "verify", verifier, "enhancement", []string{"primary"})
			add("escalate", "invoke", firstNonEmpty(route.Aggregator, nthAvailable(2, route.Candidates, route.References), primary), "essential", []string{"verify"})
		}
	case "verify_then_escalate_v2":
		// 与运行时契约一致：verifier != primary；无升级目标时不编 escalate 节点
		//（运行时在 fail/abstain 且无法升级时明确失败）。
		primary := firstAvailable(route.Target, route.Candidates, route.References)
		if primary != "" {
			add("primary", "invoke", primary, "essential", nil)
			verifier := route.Judge.Target
			if verifier == "" || verifier == primary {
				for _, candidate := range uniqueStrings(append(append([]string{}, route.Candidates...), route.References...)) {
					if candidate != primary {
						verifier = candidate
						break
					}
				}
			}
			if verifier != "" && verifier != primary {
				add("verify", "verify", verifier, "enhancement", []string{"primary"})
				escalation := route.Aggregator
				if escalation == "" {
					for _, candidate := range uniqueStrings(append(append([]string{}, route.Candidates...), route.References...)) {
						if candidate != primary && candidate != verifier {
							escalation = candidate
							break
						}
					}
				}
				if escalation != "" {
					add("escalate", "invoke", escalation, "essential", []string{"verify"})
				}
			}
		}
	case "cascade_budget_v1", "cascade_budget_v2":
		sequence(append(append([]string{route.Target}, route.Candidates...), route.Fallbacks...))
	case "dual_path_tool_acting_v1", "shadow_evaluation_v1", "dual_path_tool_acting_v2":
		// Observer 是 posthoc 后台旁路（独立 background 预算），不进 essential 上界。
		add("primary", "invoke", firstAvailable(route.Target, route.Candidates, []string{route.Aggregator}), "essential", nil)
	case "hedged_race_v1":
		// 上界 = 主尝试 + 全部备用（阈值到或主失败后都会派发）。
		targets := uniqueStrings(route.Race.Targets)
		if len(targets) == 0 {
			targets = uniqueStrings(append(append([]string{}, route.Candidates...), route.Target))
		}
		for i, target := range targets {
			add(fmt.Sprintf("hedge_%d", i), "race", target, "essential", nil)
		}
		plan.MaxParallel = effectiveParallelism(route.Parallelism, len(targets))
	case "judge_after_race_v1":
		attempts := buildRacePlans(route)
		ids := []string{}
		for i, attempt := range attempts {
			id := fmt.Sprintf("race_%d", i)
			ids = append(ids, id)
			add(id, "race", attempt.Target, "essential", nil)
		}
		if judge := firstNonEmpty(route.Judge.Target, route.Aggregator); judge != "" {
			add("judge", "judge", judge, "enhancement", ids)
		}
		plan.MaxParallel = effectiveParallelism(route.Parallelism, len(attempts))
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

// Auto 节点的候选范围决定可选部署，预算另行限制实际尝试次数。
func (n PlanNode) callBound() int {
	if n.callLimit > 0 {
		return n.callLimit
	}
	return max(1, len(n.CandidateTargets))
}

func planWorstCalls(plan *TypedPlan) int {
	n := 0
	for _, node := range plan.Nodes {
		n += node.callBound()
	}
	return n
}

// direct/auto 可只保留 primary。保留同模型的部署选择权，避免固定到已满的账号。
// 多模型 Flow 仍由各自的契约保护 reducer、verifier 等必要角色。
func trimPlanToBudget(plan *TypedPlan, maxCalls int) (string, bool) {
	if planWorstCalls(plan) <= maxCalls {
		return plan.Variant, true
	}
	if maxCalls <= 0 || (plan.PlanType != "direct" && plan.PlanType != "auto") {
		return plan.Variant, false
	}
	for _, primary := range plan.Nodes {
		if primary.NodeID == "primary" {
			primary.callLimit = min(maxCalls, primary.callBound())
			plan.Nodes = []PlanNode{primary}
			plan.MaxCalls = primary.callLimit
			plan.Variant = "single_strong"
			plan.Degraded = true
			plan.DegradeReason = fmt.Sprintf("request budget kept the primary node with a call limit of %d", plan.MaxCalls)
			return plan.Variant, true
		}
	}
	return plan.Variant, false
}

// CompileResolvedPlan preserves the actual request decision (judge, keyword
// requirements, sticky choice and explicit target overrides). Never score twice.
func (p *PurePlanner) CompileResolvedPlan(d RouteDecision) *TypedPlan {
	if d.Smart != nil {
		return compileTwoStagePlan(d)
	}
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
	plan.controls = d.Controls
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
	request = withRequestID(request, firstNonEmpty(req.RequestID, "plan"))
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
	result := PlanResult{CanonicalRequest: canonical}
	if decision.Smart != nil {
		result.Features = decision.Smart.Features.requestFeatures()
	} else {
		result.Features = planner.ExtractFeatures(canonical)
	}
	if decision.Route.Type == "mov" && canonical.Stream {
		flow, err := view.prepareFlowStream(body, decision, req.APIKind)
		if err != nil {
			return PlanResult{Err: err}, decision.RouteName
		}
		result.Plan = flow.plan
	} else if decision.Route.Type == "direct" || decision.Route.Type == "auto" {
		result.Plan = planner.CompileResolvedPlan(decision)
	} else {
		result.Plan = planner.CompileTypedPlan(decision.Route, &ModelRoutingResult{}, ModePlan)
	}
	result.Eligibility = &HardEligibilityResult{Eligible: []string{}, Filtered: []FilteredCandidate{}}
	result.ModelRouting = &ModelRoutingResult{SelectedModels: []string{}, Scores: map[string]float64{}, ScoreBreakdown: map[string]ScoreBreakdown{}}
	if decision.Smart != nil {
		result.Eligibility = decision.Smart.Eligibility
		result.ModelRouting = decision.Smart.ModelRouting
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
