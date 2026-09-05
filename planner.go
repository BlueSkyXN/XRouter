package main

import (
	"fmt"
	"sort"
	"strings"
)

// ========== Phase 4: Pure Planner + 两阶段 Smart Router ==========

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

// ModelRoutingResult 模型路由结果（阶段一）
type ModelRoutingResult struct {
	SelectedModels []string // 选中的模型（按分数排序）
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

// DeploymentRoutingResult 部署路由结果（阶段二）
type DeploymentRoutingResult struct {
	SelectedTargets  []string          // 选中的 target（按优先级排序）
	AccountSelection map[string]string // target -> account 映射
	FallbackOrder    []string          // 故障转移顺序
}

// TypedPlan 类型化执行计划
type TypedPlan struct {
	PlanID        string
	RouteID       string
	FlowID        string
	PlanType      string // direct/smart/moa/mov/race
	Nodes         []PlanNode
	MaxCalls      int     // 静态上界：最大调用数
	MaxParallel   int     // 静态上界：最大并行数
	EstCost       float64 // 预估成本
	EstLatency    int64   // 预估延迟 (ms)
	Variant       string  // full/reduced/single_strong/single_fast
	Degraded      bool
	DegradeReason string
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
	ModePreview PlannerMode = "preview" // 可选 Probe，不改变状态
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

	// 提取 max_tokens
	switch v := body["max_tokens"].(type) {
	case float64:
		maxTokens := int(v)
		cr.MaxTokens = &maxTokens
	case int:
		cr.MaxTokens = &v
	}

	// 提取 response_format
	if rf, ok := body["response_format"].(map[string]any); ok {
		cr.ResponseFormat = stringFromAny(rf["type"])
	}

	// 提取 tools
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		cr.HasTools = true
		for _, t := range tools {
			if tm, ok := t.(map[string]any); ok {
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
		if input, ok := body["input"].([]any); ok {
			for _, item := range input {
				if m, ok := item.(map[string]any); ok {
					msg := CanonicalMessage{
						Role:    stringFromAny(m["role"]),
						Content: contentToText(m["content"]),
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
						Role:    stringFromAny(mm["role"]),
						Content: contentToText(mm["content"]),
					}
					messages = append(messages, msg)
				}
			}
		}
	}

	return messages
}

// ExtractFeatures 从规范化请求中提取特征
func (p *PurePlanner) ExtractFeatures(cr *CanonicalRequest) *RequestFeatures {
	features := &RequestFeatures{
		NeedsTools: cr.HasTools,
	}

	// 合并所有消息文本
	var textParts []string
	for _, msg := range cr.Messages {
		if msg.Content != "" {
			textParts = append(textParts, msg.Content)
		}
		if msg.HasImages {
			features.HasImages = true
		}
	}
	features.Text = strings.Join(textParts, "\n")
	features.TextLength = len(features.Text)

	// 检测代码块
	features.HasCode = strings.Contains(features.Text, "```") ||
		strings.Contains(features.Text, "func ") ||
		strings.Contains(features.Text, "def ") ||
		strings.Contains(features.Text, "class ")

	// 检测视觉需求
	features.NeedsVision = features.HasImages

	// 检测 JSON 需求
	features.NeedsJSON = cr.ResponseFormat == "json_object"

	// 检测推理需求
	features.NeedsReasoning = cr.Reasoning != nil && cr.Reasoning.Effort != ""

	// 提取任务标签
	features.TaskLabels = extractTaskLabels(features.Text, features.HasCode)

	// 计算复杂度
	features.Complexity = computeComplexity(features)

	// 提取关键词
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

// computeComplexity 计算请求复杂度
func computeComplexity(features *RequestFeatures) float64 {
	score := 0.0

	// 文本长度贡献
	if features.TextLength > 1000 {
		score += 0.2
	} else if features.TextLength > 500 {
		score += 0.1
	}

	// 代码贡献
	if features.HasCode {
		score += 0.3
	}

	// 工具需求贡献
	if features.NeedsTools {
		score += 0.2
	}

	// 推理需求贡献
	if features.NeedsReasoning {
		score += 0.2
	}

	// 任务标签贡献
	for _, label := range features.TaskLabels {
		switch label {
		case "code", "analysis", "math":
			score += 0.1
		}
	}

	// 限制在 0-1 范围
	if score > 1.0 {
		score = 1.0
	}

	return score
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

		// 检查协议支持
		if kind == APIResponses && !target.Capabilities.Responses {
			// Responses 可以通过 shim 支持，不硬过滤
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
	breakdown := ScoreBreakdown{
		Components: make(map[string]float64),
	}

	// 质量分数
	breakdown.Quality = clamp01(target.Quality)

	// 成本分数（越低越好）
	cost := target.CostIn + target.CostOut
	breakdown.Cost = 1.0 - clamp01(cost/maxCost)

	// 延迟分数（越低越好）
	breakdown.Latency = 1.0 - clamp01(target.LatencyMS/maxLatency)

	// 可靠性分数
	breakdown.Reliability = clamp01(target.Reliability)

	// 能力匹配分数
	breakdown.Capability = p.capabilityFitScore(target, features)

	// 缓存分数
	breakdown.Cache = clamp01(target.CacheSupportScore)

	// Sticky 分数
	if isSticky {
		breakdown.Sticky = 1.0
	}

	// 关键词规则分数
	breakdown.Keyword = p.keywordRuleScore(route.KeywordRules, target, features.Text)

	// 计算总分
	breakdown.Total = breakdown.Quality*weights.Quality +
		breakdown.Cost*weights.Cost +
		breakdown.Latency*weights.Latency +
		breakdown.Reliability*weights.Reliability +
		breakdown.Capability*weights.Capability +
		breakdown.Cache*weights.Cache +
		breakdown.Sticky*weights.Sticky +
		breakdown.Judge*weights.Judge +
		breakdown.Keyword

	// 记录组件
	breakdown.Components["quality"] = breakdown.Quality * weights.Quality
	breakdown.Components["cost"] = breakdown.Cost * weights.Cost
	breakdown.Components["latency"] = breakdown.Latency * weights.Latency
	breakdown.Components["reliability"] = breakdown.Reliability * weights.Reliability
	breakdown.Components["capability"] = breakdown.Capability * weights.Capability
	breakdown.Components["cache"] = breakdown.Cache * weights.Cache
	breakdown.Components["sticky"] = breakdown.Sticky * weights.Sticky
	breakdown.Components["judge"] = breakdown.Judge * weights.Judge
	breakdown.Components["keyword"] = breakdown.Keyword

	return breakdown
}

// capabilityFitScore 计算能力匹配分数
func (p *PurePlanner) capabilityFitScore(target ResolvedTarget, features *RequestFeatures) float64 {
	score := 0.5
	need := 0
	fit := 0

	if features.NeedsTools {
		need++
		if target.Capabilities.Tools {
			fit++
		}
	}
	if features.NeedsVision {
		need++
		if target.Capabilities.Vision {
			fit++
		}
	}
	if features.NeedsJSON {
		need++
		if target.Capabilities.JSON {
			fit++
		}
	}
	if features.NeedsReasoning {
		need++
		// Reasoning 能力检查（如果有）
		fit++ // 暂时假设都支持
	}

	if need > 0 {
		score = float64(fit) / float64(need)
	}

	return score
}

// keywordRuleScore 计算关键词规则分数
func (p *PurePlanner) keywordRuleScore(rules []KeywordRule, target ResolvedTarget, content string) float64 {
	if len(rules) == 0 {
		return 0
	}

	score := 0.0
	contentLower := strings.ToLower(content)

	for _, rule := range rules {
		matched := false

		// 检查 any 关键词
		for _, kw := range rule.Any {
			if strings.Contains(contentLower, strings.ToLower(kw)) {
				matched = true
				break
			}
		}

		// 检查 all 关键词
		if !matched && len(rule.All) > 0 {
			allMatched := true
			for _, kw := range rule.All {
				if !strings.Contains(contentLower, strings.ToLower(kw)) {
					allMatched = false
					break
				}
			}
			matched = allMatched
		}

		if matched {
			// 检查 target 是否有匹配的 tag
			if len(rule.Tags) > 0 {
				hasTag := false
				for _, tag := range rule.Tags {
					for _, t := range target.Tags {
						if strings.EqualFold(tag, t) {
							hasTag = true
							break
						}
					}
					if hasTag {
						break
					}
				}
				if hasTag {
					score += rule.Boost
				}
			} else {
				score += rule.Boost
			}
		}
	}

	return score
}

// ========== Typed Plan Compiler ==========

// CompileTypedPlan 编译类型化执行计划
func (p *PurePlanner) CompileTypedPlan(route RouteConfig, modelResult *ModelRoutingResult, mode PlannerMode) *TypedPlan {
	plan := &TypedPlan{
		PlanID:      randomID("plan_"),
		RouteID:     route.Kind,
		PlanType:    route.Type,
		Nodes:       make([]PlanNode, 0),
		MaxCalls:    1,
		MaxParallel: 1,
		Variant:     "full",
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
	plan.PlanType = "auto"
	selectedTarget := ""
	if len(modelResult.SelectedModels) > 0 {
		selectedTarget = modelResult.SelectedModels[0]
	}

	plan.MaxCalls = 1 + len(route.Fallbacks)
	plan.MaxParallel = 1

	if selectedTarget != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{
			NodeID:    "primary",
			NodeType:  "invoke",
			TargetID:  selectedTarget,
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
}

func (p *PurePlanner) compileMoVPlan(plan *TypedPlan, route RouteConfig, modelResult *ModelRoutingResult, mode PlannerMode) {
	plan.PlanType = "mov"
	plan.FlowID = route.Flow

	switch route.Flow {
	case "parallel_synthesize_v1":
		p.compileParallelSynthesizePlan(plan, route)
	case "parallel_judge_select_v1":
		p.compileParallelJudgeSelectPlan(plan, route)
	case "best_of_n_self_consistency_v1":
		p.compileBestOfNPlan(plan, route)
	case "propose_critique_revise_v1":
		p.compileProposeCritiqueRevisePlan(plan, route)
	case "serial_chain_relay_v1":
		p.compileSerialChainPlan(plan, route)
	case "map_reduce_specialists_v1":
		p.compileMapReducePlan(plan, route)
	case "verify_then_escalate_v1":
		p.compileVerifyEscalatePlan(plan, route)
	case "cascade_budget_v1":
		p.compileCascadeBudgetPlan(plan, route)
	case "dual_path_tool_acting_v1":
		p.compileDualPathPlan(plan, route)
	case "shadow_evaluation_v1":
		p.compileShadowEvaluationPlan(plan, route, mode)
	default:
		p.compileParallelSynthesizePlan(plan, route)
	}
}

func (p *PurePlanner) compileParallelSynthesizePlan(plan *TypedPlan, route RouteConfig) {
	references := route.References
	aggregator := route.Aggregator
	plan.MaxCalls = len(references) + 1
	plan.MaxParallel = effectiveParallelism(route.Parallelism, len(references))

	refNodeIDs := make([]string, 0, len(references))
	for i, ref := range references {
		nodeID := fmt.Sprintf("ref_%d", i)
		refNodeIDs = append(refNodeIDs, nodeID)
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: nodeID, NodeType: "invoke", TargetID: ref, WorkClass: "essential"})
	}
	if aggregator != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "synthesize", NodeType: "reduce", TargetID: aggregator, WorkClass: "essential", DependsOn: refNodeIDs})
	}
}

func (p *PurePlanner) compileParallelJudgeSelectPlan(plan *TypedPlan, route RouteConfig) {
	candidates := route.Candidates
	aggregator := route.Aggregator
	plan.MaxCalls = len(candidates) + 1
	plan.MaxParallel = effectiveParallelism(route.Parallelism, len(candidates))

	candNodeIDs := make([]string, 0, len(candidates))
	for i, cand := range candidates {
		nodeID := fmt.Sprintf("cand_%d", i)
		candNodeIDs = append(candNodeIDs, nodeID)
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: nodeID, NodeType: "invoke", TargetID: cand, WorkClass: "essential"})
	}
	if aggregator != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "judge", NodeType: "judge", TargetID: aggregator, WorkClass: "essential", DependsOn: candNodeIDs})
	}
}

func (p *PurePlanner) compileBestOfNPlan(plan *TypedPlan, route RouteConfig) {
	target := route.Target
	if target == "" && len(route.Candidates) > 0 {
		target = route.Candidates[0]
	}
	n := route.Parallelism
	if n <= 0 {
		n = 3
	}
	plan.MaxCalls = n + 1
	plan.MaxParallel = n

	sampleNodeIDs := make([]string, 0, n)
	for i := 0; i < n; i++ {
		nodeID := fmt.Sprintf("sample_%d", i)
		sampleNodeIDs = append(sampleNodeIDs, nodeID)
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: nodeID, NodeType: "invoke", TargetID: target, WorkClass: "essential"})
	}
	aggregator := route.Aggregator
	if aggregator == "" {
		aggregator = target
	}
	plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "select", NodeType: "select", TargetID: aggregator, WorkClass: "essential", DependsOn: sampleNodeIDs})
}

func (p *PurePlanner) compileProposeCritiqueRevisePlan(plan *TypedPlan, route RouteConfig) {
	candidates := route.Candidates
	aggregator := route.Aggregator
	proposer, critic := "", ""
	if len(candidates) > 0 {
		proposer = candidates[0]
	}
	if len(candidates) > 1 {
		critic = candidates[1]
	} else if aggregator != "" {
		critic = aggregator
	}
	plan.MaxCalls = 3
	plan.MaxParallel = 1

	if proposer != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "propose", NodeType: "invoke", TargetID: proposer, WorkClass: "essential"})
	}
	if critic != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "critique", NodeType: "verify", TargetID: critic, WorkClass: "essential", DependsOn: []string{"propose"}})
	}
	reviser := aggregator
	if reviser == "" {
		reviser = proposer
	}
	if reviser != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "revise", NodeType: "invoke", TargetID: reviser, WorkClass: "essential", DependsOn: []string{"critique"}})
	}
}

func (p *PurePlanner) compileSerialChainPlan(plan *TypedPlan, route RouteConfig) {
	candidates := route.Candidates
	plan.MaxCalls = len(candidates)
	plan.MaxParallel = 1

	prevNodeID := ""
	for i, cand := range candidates {
		nodeID := fmt.Sprintf("stage_%d", i)
		node := PlanNode{NodeID: nodeID, NodeType: "invoke", TargetID: cand, WorkClass: "essential"}
		if prevNodeID != "" {
			node.DependsOn = []string{prevNodeID}
		}
		plan.Nodes = append(plan.Nodes, node)
		prevNodeID = nodeID
	}
}

func (p *PurePlanner) compileMapReducePlan(plan *TypedPlan, route RouteConfig) {
	references := route.References
	aggregator := route.Aggregator
	plan.MaxCalls = len(references) + 1
	plan.MaxParallel = effectiveParallelism(route.Parallelism, len(references))

	refNodeIDs := make([]string, 0, len(references))
	for i, ref := range references {
		nodeID := fmt.Sprintf("specialist_%d", i)
		refNodeIDs = append(refNodeIDs, nodeID)
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: nodeID, NodeType: "invoke", TargetID: ref, WorkClass: "essential"})
	}
	if aggregator != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "reduce", NodeType: "reduce", TargetID: aggregator, WorkClass: "essential", DependsOn: refNodeIDs})
	}
}

func (p *PurePlanner) compileVerifyEscalatePlan(plan *TypedPlan, route RouteConfig) {
	candidates := route.Candidates
	judgeTarget := route.Judge.Target
	aggregator := route.Aggregator
	primary, verifier, escalation := "", "", ""

	if len(candidates) > 0 {
		primary = candidates[0]
	}
	if judgeTarget != "" {
		verifier = judgeTarget
	} else if len(candidates) > 1 {
		verifier = candidates[1]
	}
	if aggregator != "" {
		escalation = aggregator
	} else if len(candidates) > 2 {
		escalation = candidates[2]
	}
	plan.MaxCalls = 3
	plan.MaxParallel = 1

	if primary != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "primary", NodeType: "invoke", TargetID: primary, WorkClass: "essential"})
	}
	if verifier != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "verify", NodeType: "verify", TargetID: verifier, WorkClass: "essential", DependsOn: []string{"primary"}})
	}
	if escalation != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "escalate", NodeType: "invoke", TargetID: escalation, WorkClass: "essential", DependsOn: []string{"verify"}})
	}
}

func (p *PurePlanner) compileCascadeBudgetPlan(plan *TypedPlan, route RouteConfig) {
	candidates := route.Candidates
	plan.MaxCalls = len(candidates)
	plan.MaxParallel = 1

	prevNodeID := ""
	for i, cand := range candidates {
		nodeID := fmt.Sprintf("tier_%d", i)
		node := PlanNode{NodeID: nodeID, NodeType: "invoke", TargetID: cand, WorkClass: "essential"}
		if prevNodeID != "" {
			node.DependsOn = []string{prevNodeID}
		}
		plan.Nodes = append(plan.Nodes, node)
		prevNodeID = nodeID
	}
}

func (p *PurePlanner) compileDualPathPlan(plan *TypedPlan, route RouteConfig) {
	target := route.Target
	if target == "" && len(route.Candidates) > 0 {
		target = route.Candidates[0]
	}
	plan.MaxCalls = 2
	plan.MaxParallel = 1

	if target != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "reasoning", NodeType: "invoke", TargetID: target, WorkClass: "essential"})
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "acting", NodeType: "invoke", TargetID: target, WorkClass: "essential", DependsOn: []string{"reasoning"}})
	}
}

func (p *PurePlanner) compileShadowEvaluationPlan(plan *TypedPlan, route RouteConfig, mode PlannerMode) {
	target := route.Target
	if target == "" && len(route.Candidates) > 0 {
		target = route.Candidates[0]
	}
	shadowTargets := route.ShadowTargets
	plan.MaxCalls = 1 + len(shadowTargets)
	plan.MaxParallel = 1

	if target != "" {
		plan.Nodes = append(plan.Nodes, PlanNode{NodeID: "primary", NodeType: "invoke", TargetID: target, WorkClass: "essential"})
	}
	if mode == ModeExecute {
		for i, shadow := range shadowTargets {
			plan.Nodes = append(plan.Nodes, PlanNode{NodeID: fmt.Sprintf("shadow_%d", i), NodeType: "shadow", TargetID: shadow, WorkClass: "background", DependsOn: []string{"primary"}})
		}
	}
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

	candidates := route.Candidates
	if len(candidates) == 0 {
		for targetID := range p.catalog.Targets {
			candidates = append(candidates, targetID)
		}
	}

	result.Eligibility = p.CheckHardEligibility(candidates, result.Features, req.APIKind)
	if len(result.Eligibility.Eligible) == 0 {
		result.Err = fmt.Errorf("no eligible candidates after hard filters")
		return result
	}

	result.ModelRouting = p.ModelRouting(result.Eligibility.Eligible, route, result.Features, sticky)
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
