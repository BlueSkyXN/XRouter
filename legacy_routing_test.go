package main

// 9b8857d 旧公式/旧规划的差分基线。只编译到测试二进制，绝不进入生产 selector。
// 原 Golden 继续比较历史契约；two_stage_test.go 单独验证新算法及真实 HTTP。
import (
	"fmt"
	"math"
	"sort"
)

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

// ModelRouting 执行阶段一：模型路由
func (p *PurePlanner) legacyModelRouting(eligible []string, route RouteConfig, features *RequestFeatures, sticky string) *ModelRoutingResult {
	result := &ModelRoutingResult{
		SelectedModels: make([]string, 0),
		Scores:         make(map[string]float64),
		ScoreBreakdown: make(map[string]ScoreBreakdown),
	}

	weights := defaultSmartWeights(route.Objective, route.Weights)
	matches := matchingKeywordRules(route.KeywordRules, features.Text)
	liveFeatures := requestFeatures{Text: features.Text, NeedsTools: features.NeedsTools, NeedsJSON: features.NeedsJSON, NeedsVision: features.NeedsVision, Complexity: features.Complexity}

	maxCost, maxLatency := p.legacyMaxCostLatency(eligible)

	scored := make([]scoredTarget, 0, len(eligible))

	for _, targetID := range eligible {
		target, ok := p.catalog.Targets[targetID]
		if !ok {
			continue
		}

		// Static planning has no cache observation and never invokes a judge.
		breakdown := sharedScoreBreakdown(target, weights, features.Complexity, maxCost, maxLatency, 0, 0, sticky == targetID, liveFeatures, route.ScoreNormalization)
		breakdown.Keyword = scoreKeywordMatches(matches, target, targetID)
		breakdown.Components["keyword"] = breakdown.Keyword
		breakdown.Total += breakdown.Keyword
		result.ScoreBreakdown[targetID] = breakdown
		scored = append(scored, scoredTarget{Name: targetID, Score: breakdown.Total})
	}

	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].Score > scored[j].Score
	})

	for _, st := range scored {
		result.SelectedModels = append(result.SelectedModels, st.Name)
		result.Scores[st.Name] = st.Score
	}

	return result
}

// computeMaxCostLatency 计算最大成本和延迟
func (p *PurePlanner) legacyMaxCostLatency(candidates []string) (float64, float64) {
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

func (p *PurePlanner) legacyCompileAutoPlan(plan *TypedPlan, route RouteConfig, modelResult *ModelRoutingResult) {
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

// Plan 执行纯规划（零外部调用）
func (p *PurePlanner) legacyPlan(req PlanRequest, route RouteConfig, sticky string) PlanResult {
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
		matches := matchingKeywordRules(route.KeywordRules, result.Features.Text)
		kept := make([]string, 0, len(result.Eligibility.Eligible))
		for _, id := range result.Eligibility.Eligible {
			if requiredKeywordMatchesSatisfied(matches, p.catalog.Targets[id], id) {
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

	result.ModelRouting = p.legacyModelRouting(result.Eligibility.Eligible, route, result.Features, sticky)
	if route.Type == "direct" {
		primary := firstAvailable(route.Target, route.Candidates)
		if !stringInSlice(primary, result.Eligibility.Eligible) {
			result.Err = fmt.Errorf("direct primary target %q is ineligible", primary)
			return result
		}
		result.ModelRouting.SelectedModels = uniqueStrings(append([]string{primary}, result.ModelRouting.SelectedModels...))
	}
	result.Plan = p.CompileTypedPlan(route, result.ModelRouting, req.Mode)
	if route.Type == "auto" {
		p.legacyCompileAutoPlan(result.Plan, route, result.ModelRouting)
		p.estimatePlanCostLatency(result.Plan)
	}
	result.Decision = p.buildDecisionEvent(req, route, result)
	result.PlanEvent = p.buildPlanEvent(req, result.Plan)

	return result
}
