package main

import (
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
	Text        string
	NeedsTools  bool
	NeedsJSON   bool
	NeedsVision bool
	Complexity  float64
}

func (s *Server) routeCandidates(route RouteConfig, body map[string]any, kind APIKind, sessionID string, r *http.Request, controls XRouterControls) []string {
	features := analyzeRequest(body, kind)
	candidates := append([]string(nil), route.Candidates...)
	if len(candidates) == 0 {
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
		if !targetSatisfiesRequiredKeywordRules(route.KeywordRules, t, name, features.Text) {
			continue
		}
		filtered = append(filtered, name)
	}
	// Explicit fallbacks are eligible alternatives, not scoring candidates. Keep
	// their configured order after the dynamically ranked primary candidates.
	fallbacks := make([]string, 0, len(route.Fallbacks))
	for _, name := range uniqueStrings(route.Fallbacks) {
		t, ok := s.targetByName(name)
		if ok && targetCompatibleWithFeatures(t, features, kind) && targetSatisfiesRequiredKeywordRules(route.KeywordRules, t, name, features.Text) {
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
	prefixKey := ""
	cacheScores := map[string]float64{}
	if s.prefixBK != nil && s.prefixBK.Enabled(route, controls) {
		if key, ok := s.prefixBK.PrefixKey(body, kind, route, controls); ok {
			prefixKey = key
			cacheScores = s.prefixBK.Scores(key, filtered, s.cfg.Runtime.Targets, route)
		}
	}
	_ = prefixKey // kept for explicit BK decision trace in future persistent traces.
	judgeScores := map[string]float64{}
	// BUG-001 fix: dry_run should not call upstream Judge
	// BUG-002 fix: request judge_enabled can enable Judge even when route default is disabled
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
		score += keywordRuleScore(route.KeywordRules, t, name, features.Text)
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
	if !targetAllowsKind(t, kind) && !(kind == APIResponses && targetAllowsKind(t, APIChat)) {
		return false
	}

	if features.NeedsTools && !t.Capabilities.Tools {
		return false
	}
	if features.NeedsJSON && !t.Capabilities.JSON {
		return false
	}
	if features.NeedsVision && !t.Capabilities.Vision {
		return false
	}
	return true
}

// sharedScoreBreakdown preserves the deployed v3 formula. Cache is supplied
// evidence, never the model's advertised cache-support prior on its own.
func sharedScoreBreakdown(t ResolvedTarget, w SmartWeights, complexity, maxCost, maxLatency, cacheScore, judgeScore float64, sticky bool, features requestFeatures) ScoreBreakdown {
	b := ScoreBreakdown{Components: make(map[string]float64)}
	b.Quality = clamp01(t.Quality)
	b.Cost = 1.0 - math.Min(1, (t.CostIn+t.CostOut)/maxCost)
	b.Latency = 1.0 - math.Min(1, t.LatencyMS/maxLatency)
	b.Reliability = clamp01(t.Reliability)
	b.Capability = capabilityFitScoreWithFeatures(t, features)
	b.Cache, b.Judge = cacheScore, judgeScore
	if sticky {
		b.Sticky = 1
	}
	b.Components["quality"] = w.Quality * b.Quality
	b.Components["cost"] = w.Cost * b.Cost
	b.Components["latency"] = w.Latency * b.Latency
	b.Components["reliability"] = w.Reliability * b.Reliability
	b.Components["capability"] = w.Capability * b.Capability
	b.Components["cache"] = w.Cache * b.Cache
	b.Components["judge"] = w.Judge * b.Judge
	b.Components["sticky"] = w.Sticky * b.Sticky
	b.Components["complexity"] = 0.12 * complexity * b.Quality
	// Keep the original arithmetic order; never sum a map in nondeterministic order.
	b.Total = w.Quality*b.Quality + w.Cost*b.Cost + w.Latency*b.Latency + w.Reliability*b.Reliability + w.Capability*b.Capability + w.Cache*b.Cache + w.Judge*b.Judge
	if sticky {
		b.Total += w.Sticky
	}
	b.Total += b.Components["complexity"]
	return b
}

func scoreTargetV3WithFeatures(t ResolvedTarget, route RouteConfig, objective string, complexity, maxCost, maxLatency, cacheScore, judgeScore float64, sticky bool, features requestFeatures) float64 {
	return sharedScoreBreakdown(t, defaultSmartWeights(objective, route.Weights), complexity, maxCost, maxLatency, cacheScore, judgeScore, sticky, features).Total
}

func capabilityFitScoreWithFeatures(t ResolvedTarget, features requestFeatures) float64 {
	score := 0.5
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
		return score
	}
	return float64(fit) / float64(need)
}

func keywordRuleScore(rules []KeywordRule, t ResolvedTarget, targetName, text string) float64 {
	if len(rules) == 0 {
		return 0
	}
	text = strings.ToLower(text)
	score := 0.0
	for _, rule := range rules {
		if !ruleMatchesText(rule, text) {
			continue
		}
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
	if len(rules) == 0 {
		return true
	}
	text = strings.ToLower(text)
	for _, rule := range rules {
		if !rule.Require || !ruleMatchesText(rule, text) {
			continue
		}
		if !keywordRuleHasTargetSelector(rule) || !keywordRuleAppliesToTarget(rule, t, targetName) {
			return false
		}
	}
	return true
}

func keywordRuleHasTargetSelector(rule KeywordRule) bool {
	return len(uniqueStrings(rule.Targets)) > 0 || len(uniqueStrings(rule.Tags)) > 0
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
	tagSet := map[string]struct{}{}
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
		Text:        text,
		NeedsTools:  requestNeedsTools(body),
		NeedsJSON:   requestNeedsJSON(body),
		NeedsVision: requestNeedsVision(body),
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
				// BUG-004 fix: Recursively process nested content[] in message objects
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
		// BUG-004 fix: Also check for nested content in map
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
