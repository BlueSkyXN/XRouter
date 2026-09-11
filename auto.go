package main

import (
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"
)

type scoredTarget struct {
	Name  string
	Score float64
}

type requestFeatures struct {
	Text                    string
	NeedsTools              bool
	NeedsJSON               bool
	NeedsVision             bool
	Complexity              float64
	EstimatedInputTokens    int  `json:"-"`
	MaxOutputTokens         int  `json:"-"`
	RequiresNativeResponses bool `json:"-"`
}

func (s *Server) routeCandidates(route RouteConfig, body map[string]any, kind APIKind, sessionID string, r *http.Request, controls XRouterControls) []string {
	features := analyzeRequest(body, kind)
	features.EstimatedInputTokens = estimateRequestInputTokens(body)
	matches := matchingKeywordRules(route.KeywordRules, features.Text)
	candidates := route.Candidates
	if len(candidates) == 0 {
		candidates = nil
		for name := range s.cfg.Targets {
			candidates = append(candidates, name)
		}
		sort.Strings(candidates)
	}
	candidates = uniqueStrings(candidates)
	filtered := make([]string, 0, len(candidates))
	for _, name := range candidates {
		t, ok := s.targetByName(name)
		if !ok {
			continue
		}
		if !targetCompatibleWithFeatures(t, features, kind) {
			continue
		}
		if !requiredKeywordMatchesSatisfied(matches, t, name) {
			continue
		}
		filtered = append(filtered, name)
	}
	// Explicit fallbacks are eligible alternatives, not scoring candidates. Keep
	// their configured order after the dynamically ranked primary candidates.
	fallbacks := make([]string, 0, len(route.Fallbacks))
	for _, name := range uniqueStrings(route.Fallbacks) {
		t, ok := s.targetByName(name)
		if ok && targetCompatibleWithFeatures(t, features, kind) && requiredKeywordMatchesSatisfied(matches, t, name) {
			fallbacks = append(fallbacks, name)
		}
	}
	if len(filtered) == 0 {
		return fallbacks
	}
	stickyName := ""
	if sticky, ok := s.sticky.Get(sessionID); ok && stringInSlice(sticky, filtered) {
		stickyName = sticky
	}
	objective := objectiveFrom(body, route)
	if controls.Objective != "" {
		objective = controls.Objective
	}
	complexity := features.Complexity
	maxCost, maxLatency := maxCostAndLatency(s, filtered)
	if n := route.ScoreNormalization; n != nil && n.Version == "fixed_scale_v1" {
		// 健康延迟修正也必须使用与候选集合无关的尺度。
		maxLatency = n.LatencyScaleMS
	}
	var cacheScores map[string]float64
	if s.prefixBK != nil && s.prefixBK.Enabled(route, controls) {
		if key, ok := s.prefixBK.PrefixKey(body, kind, route, controls); ok {
			cacheScores = s.prefixBK.Scores(key, filtered, s.cfg.Runtime.Targets, route)
		}
	}
	var judgeScores map[string]float64
	// A dry-run must not consume a provider call.
	if !controls.DryRun {
		judgeEnabled := route.Judge.Enabled
		if controls.JudgeEnabled != nil {
			judgeEnabled = *controls.JudgeEnabled
		}
		if judgeEnabled {
			judgeScores = s.judgeRouterScores(r, body, route, filtered)
		}
	}
	scored := make([]scoredTarget, 0, len(filtered))
	for _, name := range filtered {
		t, _ := s.targetByName(name)
		score := scoreTargetV3WithFeatures(t, route, objective, complexity, maxCost, maxLatency, cacheScores[name], judgeScores[name], stickyName == name, features)
		score += scoreKeywordMatches(matches, t, name)
		score += s.metrics.TargetScoreAdjustment(name, maxLatency)
		scored = append(scored, scoredTarget{Name: name, Score: score})
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	out := make([]string, 0, len(scored))
	for _, st := range scored {
		out = append(out, st.Name)
	}
	return uniqueStrings(append(out, fallbacks...))
}

func maxCostAndLatency(s *Server, candidates []string) (float64, float64) {
	maxCost := 0.0
	maxLatency := 0.0
	for _, name := range candidates {
		t, _ := s.targetByName(name)
		cost := t.CostIn + t.CostOut
		if cost > maxCost {
			maxCost = cost
		}
		if t.LatencyMS > maxLatency {
			maxLatency = t.LatencyMS
		}
	}
	if maxCost <= 0 {
		maxCost = 1
	}
	if maxLatency <= 0 {
		maxLatency = 1
	}
	return maxCost, maxLatency
}

func targetCompatibleWithFeatures(t ResolvedTarget, features requestFeatures, kind APIKind) bool {
	return targetIneligibilityReason(t, features, kind) == ""
}

func targetIneligibilityReason(t ResolvedTarget, features requestFeatures, kind APIKind) string {
	if features.RequiresNativeResponses && !targetAllowsKind(t, APIResponses) {
		return "responses.native_required"
	}
	if !targetAllowsKind(t, kind) && !(kind == APIResponses && targetAllowsKind(t, APIChat)) {
		return "protocol_or_capability_not_supported"
	}

	if features.NeedsTools && !t.Capabilities.Tools {
		return "tools_required_but_not_supported"
	}
	if features.NeedsJSON && !t.Capabilities.JSON {
		return "json_required_but_not_supported"
	}
	if features.NeedsVision && !t.Capabilities.Vision {
		return "vision_required_but_not_supported"
	}
	if t.MaxOutputTokens > 0 && features.MaxOutputTokens > t.MaxOutputTokens {
		return "max_output_tokens.insufficient"
	}
	if t.ContextWindow > 0 && (features.EstimatedInputTokens > t.ContextWindow || features.MaxOutputTokens > t.ContextWindow-features.EstimatedInputTokens) {
		return "context_window.insufficient"
	}
	return ""
}

// 默认保留 v3，固定尺度须显式启用。Cache 来自观测，不单凭支持先验加分。
func sharedScoreBreakdown(t ResolvedTarget, w SmartWeights, complexity, maxCost, maxLatency, cacheScore, judgeScore float64, sticky bool, features requestFeatures, normalization *ScoreNormalizationConfig) ScoreBreakdown {
	b := targetScore(t, w, complexity, maxCost, maxLatency, cacheScore, judgeScore, sticky, features, normalization)
	b.Components = map[string]float64{
		"quality":     w.Quality * b.Quality,
		"cost":        w.Cost * b.Cost,
		"latency":     w.Latency * b.Latency,
		"reliability": w.Reliability * b.Reliability,
		"capability":  w.Capability * b.Capability,
		"cache":       w.Cache * b.Cache,
		"judge":       w.Judge * b.Judge,
		"sticky":      w.Sticky * b.Sticky,
		"complexity":  0.12 * complexity * b.Quality,
	}
	return b
}

// Live ranking needs only Total; diagnostic maps must not be allocated per candidate.
func targetScore(t ResolvedTarget, w SmartWeights, complexity, maxCost, maxLatency, cacheScore, judgeScore float64, sticky bool, features requestFeatures, normalization *ScoreNormalizationConfig) ScoreBreakdown {
	b := ScoreBreakdown{
		Quality:     clamp01(t.Quality),
		Cost:        1.0 - math.Min(1, (t.CostIn+t.CostOut)/maxCost),
		Latency:     1.0 - math.Min(1, t.LatencyMS/maxLatency),
		Reliability: clamp01(t.Reliability),
		Capability:  capabilityFitScoreWithFeatures(t, features),
		Cache:       cacheScore, Judge: judgeScore,
	}
	if n := normalization; n != nil && n.Version == "fixed_scale_v1" {
		b.Cost = math.Exp(-(t.CostIn + t.CostOut) / n.CostScale)
		b.Latency = math.Exp(-t.LatencyMS / n.LatencyScaleMS)
	}
	// Preserve the deployed arithmetic order, including the conditional sticky addition.
	b.Total = w.Quality*b.Quality + w.Cost*b.Cost + w.Latency*b.Latency + w.Reliability*b.Reliability + w.Capability*b.Capability + w.Cache*b.Cache + w.Judge*b.Judge
	if sticky {
		b.Sticky = 1
		b.Total += w.Sticky
	}
	b.Total += 0.12 * complexity * b.Quality
	return b
}

func scoreTargetV3WithFeatures(t ResolvedTarget, route RouteConfig, objective string, complexity, maxCost, maxLatency, cacheScore, judgeScore float64, sticky bool, features requestFeatures) float64 {
	return targetScore(t, defaultSmartWeights(objective, route.Weights), complexity, maxCost, maxLatency, cacheScore, judgeScore, sticky, features, route.ScoreNormalization).Total
}

func capabilityFitScoreWithFeatures(t ResolvedTarget, features requestFeatures) float64 {
	need := 0
	fit := 0
	if features.NeedsTools {
		need++
		if t.Capabilities.Tools {
			fit++
		}
	}
	if features.NeedsJSON {
		need++
		if t.Capabilities.JSON {
			fit++
		}
	}
	if features.NeedsVision {
		need++
		if t.Capabilities.Vision {
			fit++
		}
	}
	if need == 0 {
		return 0.5
	}
	return float64(fit) / float64(need)
}

func matchingKeywordRules(rules []KeywordRule, text string) []KeywordRule {
	if len(rules) == 0 {
		return nil
	}
	text = strings.ToLower(text)
	matched := make([]KeywordRule, 0, len(rules))
	for _, rule := range rules {
		if ruleMatchesText(rule, text) {
			matched = append(matched, rule)
		}
	}
	return matched
}

func keywordRuleScore(rules []KeywordRule, t ResolvedTarget, targetName, text string) float64 {
	return scoreKeywordMatches(matchingKeywordRules(rules, text), t, targetName)
}

func scoreKeywordMatches(rules []KeywordRule, t ResolvedTarget, targetName string) float64 {
	score := 0.0
	for _, rule := range rules {
		if !keywordRuleAppliesToTarget(rule, t, targetName) {
			continue
		}
		boost := rule.Boost
		if boost == 0 {
			boost = 0.05
		}
		score += boost - rule.Penalty
	}
	return score
}

func targetSatisfiesRequiredKeywordRules(rules []KeywordRule, t ResolvedTarget, targetName, text string) bool {
	return requiredKeywordMatchesSatisfied(matchingKeywordRules(rules, text), t, targetName)
}

func requiredKeywordMatchesSatisfied(rules []KeywordRule, t ResolvedTarget, targetName string) bool {
	for _, rule := range rules {
		if rule.Require && (!keywordRuleHasTargetSelector(rule) || !keywordRuleAppliesToTarget(rule, t, targetName)) {
			return false
		}
	}
	return true
}

func keywordRuleHasTargetSelector(rule KeywordRule) bool {
	for _, list := range [][]string{rule.Targets, rule.Tags} {
		for _, value := range list {
			if strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

func keywordRuleAppliesToTarget(rule KeywordRule, t ResolvedTarget, targetName string) bool {
	if !keywordRuleHasTargetSelector(rule) {
		return true
	}
	for _, name := range rule.Targets {
		if strings.TrimSpace(name) == targetName {
			return true
		}
	}
	if len(rule.Tags) == 0 {
		return false
	}
	tagSet := make(map[string]struct{}, len(t.Tags))
	for _, tag := range t.Tags {
		tagSet[strings.ToLower(strings.TrimSpace(tag))] = struct{}{}
	}
	for _, tag := range rule.Tags {
		if _, ok := tagSet[strings.ToLower(strings.TrimSpace(tag))]; ok {
			return true
		}
	}
	return false
}

func ruleMatchesText(rule KeywordRule, text string) bool {
	if len(rule.Any) > 0 {
		ok := false
		for _, kw := range rule.Any {
			if strings.Contains(text, strings.ToLower(kw)) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, kw := range rule.All {
		if !strings.Contains(text, strings.ToLower(kw)) {
			return false
		}
	}
	return true
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func estimateComplexity(body map[string]any, kind APIKind) float64 {
	return analyzeRequest(body, kind).Complexity
}

func analyzeRequest(body map[string]any, kind APIKind) requestFeatures {
	text := requestText(body, kind)
	chars := utf8.RuneCountInString(text)
	score := math.Min(0.45, float64(chars)/8000.0)
	lower := strings.ToLower(text)
	markers := []string{"```", "prove", "derive", "architecture", "debug", "refactor", "security", "benchmark", "math", "sql", "rust", "golang", "kubernetes", "distributed", "并发", "架构", "推理", "证明", "代码"}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			score += 0.06
		}
	}
	features := requestFeatures{
		Text:                    text,
		NeedsTools:              requestNeedsTools(body),
		NeedsJSON:               requestNeedsJSON(body),
		NeedsVision:             requestNeedsVision(body),
		MaxOutputTokens:         requestOutputTokenCap(body, kind),
		RequiresNativeResponses: kind == APIResponses && (getBool(body, "stream") || responsesRequiresNativeState(body)),
	}
	if features.NeedsTools {
		score += 0.12
	}
	if features.NeedsJSON {
		score += 0.08
	}
	if features.NeedsVision {
		score += 0.15
	}
	features.Complexity = clamp01(score)
	return features
}

// 保守估算输入字段的 UTF-8 字节数；不是精确 tokenizer 或多模态/历史用量保证。
func estimateRequestInputTokens(body map[string]any) int {
	input := make(map[string]any)
	for _, key := range []string{"messages", "instructions", "input", "tools", "tool_choice", "response_format", "text"} {
		if value, ok := body[key]; ok {
			input[key] = value
		}
	}
	if len(input) == 0 {
		return 0
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return 0 // 非法 JSON 由请求入口拒绝。
	}
	return len(raw)
}

func requestOutputTokenCap(body map[string]any, kind APIKind) int {
	keys := []string{"max_completion_tokens", "max_tokens"}
	if kind == APIResponses {
		keys = []string{"max_output_tokens"}
	}
	for _, key := range keys {
		if n := anyToInt(body[key]); n > 0 {
			return n
		}
	}
	return 0
}

func requestText(body map[string]any, kind APIKind) string {
	var b strings.Builder
	if kind == APIChat {
		if msgs, ok := body["messages"].([]any); ok {
			for _, msg := range msgs {
				if mm, ok := msg.(map[string]any); ok {
					b.WriteString(" ")
					b.WriteString(contentToText(mm["content"]))
				}
			}
		}
	} else {
		if s, ok := body["instructions"].(string); ok {
			b.WriteString(s)
			b.WriteString(" ")
		}
		b.WriteString(contentToText(body["input"]))
	}
	return b.String()
}

func contentToText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, p := range x {
			switch pp := p.(type) {
			case string:
				parts = append(parts, pp)
			case map[string]any:
				if content, ok := pp["content"]; ok {
					parts = append(parts, contentToText(content))
				} else {
					for _, key := range []string{"text", "input_text", "output_text"} {
						if s, ok := pp[key].(string); ok {
							parts = append(parts, s)
						}
					}
				}
			default:
				parts = append(parts, compactJSON(pp))
			}
		}
		return strings.Join(parts, " ")
	case map[string]any:
		if content, ok := x["content"]; ok {
			return contentToText(content)
		}
		return compactJSON(x)
	default:
		if v == nil {
			return ""
		}
		return compactJSON(v)
	}
}

func requestNeedsTools(body map[string]any) bool {
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		return true
	}
	if choice, ok := body["tool_choice"]; ok {
		return toolChoiceRequiresTools(choice)
	}
	return false
}

func toolChoiceRequiresTools(choice any) bool {
	switch v := choice.(type) {
	case nil:
		return false
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		return s != "" && s != "none"
	default:
		return true
	}
}

func requestNeedsJSON(body map[string]any) bool {
	if rf, ok := body["response_format"].(map[string]any); ok {
		if typ, _ := rf["type"].(string); strings.Contains(strings.ToLower(typ), "json") {
			return true
		}
	}
	if text, ok := body["text"].(map[string]any); ok {
		if format, ok := text["format"].(map[string]any); ok {
			if typ, _ := format["type"].(string); strings.Contains(strings.ToLower(typ), "json") {
				return true
			}
		}
	}
	return false
}

func requestNeedsVision(body map[string]any) bool {
	if msgs, ok := body["messages"].([]any); ok {
		for _, msg := range msgs {
			if mm, ok := msg.(map[string]any); ok && contentNeedsVision(mm["content"]) {
				return true
			}
		}
	}
	return contentNeedsVision(body["input"])
}

func contentNeedsVision(v any) bool {
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if contentNeedsVision(item) {
				return true
			}
		}
	case map[string]any:
		typ := strings.ToLower(strings.TrimSpace(stringFromAny(x["type"])))
		if typ == "image_url" || typ == "input_image" {
			return true
		}
		if _, ok := x["image_url"]; ok {
			return true
		}
		for _, key := range []string{"content", "input"} {
			if contentNeedsVision(x[key]) {
				return true
			}
		}
	}
	return false
}
