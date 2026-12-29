package main

import (
	"encoding/json"
	"math"
	"net/http"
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

// 供诊断与测试调用的预测序列；实际执行通过 PlanNode 的 Model/Pool 范围重新取得部署租约。
func (s *Server) routeCandidates(route RouteConfig, body map[string]any, kind APIKind, sessionID string, r *http.Request, controls XRouterControls) []string {
	result, err := s.planTwoStage(route, body, kind, controls, sessionID, routingSeed(r), r)
	if err != nil {
		return nil
	}
	return result.plannedTargets()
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
