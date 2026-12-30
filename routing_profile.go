package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

const twoStageVersion = "two_stage_v1"

var routingTasks = [...]string{"code", "reasoning", "math", "planning", "writing", "extraction", "tool_use", "long_context", "risk"}

type FeatureProfile struct {
	Length       float64 `json:"length"`
	Structure    float64 `json:"structure"`
	Tools        float64 `json:"tools"`
	Vision       float64 `json:"vision"`
	Reasoning    float64 `json:"reasoning"`
	Code         float64 `json:"code"`
	Planning     float64 `json:"planning"`
	Conversation float64 `json:"conversation"`
	OutputTokens int     `json:"output_tokens"`
	ImageTokens  int     `json:"image_tokens"`
}

type RoutingProfile struct {
	Version                     string         `json:"version"`
	Features                    FeatureProfile `json:"features"`
	Weights                     SmartWeights   `json:"weights"`
	TaskMatchWeight             float64        `json:"task_match_weight"`
	ModelUncertaintyWeight      float64        `json:"model_uncertainty_weight"`
	DeploymentUncertaintyWeight float64        `json:"deployment_uncertainty_weight"`
	LoadWeight                  float64        `json:"load_weight"`
	QualityBaseWeight           float64        `json:"quality_base_weight"`
	PriorStrength               float64        `json:"prior_strength"`
	CostScale                   float64        `json:"cost_scale"`
	Currency                    string         `json:"currency"`
	LatencyScaleMS              float64        `json:"latency_scale_ms"`
	UnboundedLoadCapacity       int            `json:"unbounded_load_capacity"`
	SoftAffinityLoadLimit       float64        `json:"soft_affinity_load_limit"`
	RuleMaxAdjustment           float64        `json:"rule_max_adjustment"`
}

type CompiledModel struct {
	ID, DeploymentPool string
	Targets            []string
	Quality            [len(routingTasks)]float64
	DefaultQuality     float64
	QualitySamples     int64
}

type CompiledPool struct {
	Kind    string
	Members []string
	ByModel map[string][]string
}

type CompiledRouting struct {
	Models   map[string]CompiledModel
	Pools    map[string]CompiledPool
	Profiles map[string]RoutingProfile
	Defaults map[string]RoutingProfile
	Targets  []string
}

func featureValues(f FeatureProfile) [8]float64 {
	return [8]float64{f.Length, f.Structure, f.Tools, f.Vision, f.Reasoning, f.Code, f.Planning, f.Conversation}
}

func normalizeRoutingProfile(p RoutingProfile, objective string) RoutingProfile {
	p.Version = twoStageVersion
	f := p.Features
	values := featureValues(f)
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	if sum == 0 {
		values = [8]float64{.2, .1, .15, .15, .2, .1, .05, .05}
		sum = 1
	}
	p.Features.Length, p.Features.Structure, p.Features.Tools, p.Features.Vision = values[0]/sum, values[1]/sum, values[2]/sum, values[3]/sum
	p.Features.Reasoning, p.Features.Code, p.Features.Planning, p.Features.Conversation = values[4]/sum, values[5]/sum, values[6]/sum, values[7]/sum
	if p.Features.OutputTokens == 0 {
		p.Features.OutputTokens = 1024
	}
	if p.Features.ImageTokens == 0 {
		p.Features.ImageTokens = 16384
	}
	p.Weights = defaultSmartWeights(objective, p.Weights)
	w := &p.Weights
	sum = w.Quality + w.Capability + w.Cost + w.Latency + w.Reliability + w.Cache + w.Sticky + w.Judge + p.TaskMatchWeight
	w.Quality /= sum
	w.Capability /= sum
	w.Cost /= sum
	w.Latency /= sum
	w.Reliability /= sum
	w.Cache /= sum
	w.Sticky /= sum
	w.Judge /= sum
	p.TaskMatchWeight /= sum
	if p.QualityBaseWeight == 0 {
		p.QualityBaseWeight = 1
	}
	if p.PriorStrength == 0 {
		p.PriorStrength = 20
	}
	if p.CostScale == 0 {
		p.CostScale = .02
	}
	if p.LatencyScaleMS == 0 {
		p.LatencyScaleMS = 2000
	}
	if p.Currency == "" {
		p.Currency = "USD"
	}
	if p.UnboundedLoadCapacity == 0 {
		p.UnboundedLoadCapacity = 32
	}
	if p.SoftAffinityLoadLimit == 0 {
		p.SoftAffinityLoadLimit = .75
	}
	if p.RuleMaxAdjustment == 0 {
		p.RuleMaxAdjustment = .25
	}
	return p
}

func defaultRoutingProfile(objective string, weights SmartWeights) RoutingProfile {
	return normalizeRoutingProfile(RoutingProfile{Weights: weights, ModelUncertaintyWeight: .02, DeploymentUncertaintyWeight: .02, LoadWeight: .1}, objective)
}

func compileRouting(c Config, catalog RuntimeCatalog) *CompiledRouting {
	r := &CompiledRouting{Models: map[string]CompiledModel{}, Pools: map[string]CompiledPool{}, Profiles: map[string]RoutingProfile{}, Defaults: map[string]RoutingProfile{}}
	for _, objective := range []string{"balanced", "quality", "cost", "latency"} {
		r.Defaults[objective] = defaultRoutingProfile(objective, SmartWeights{})
	}
	for id, profile := range c.RoutingProfiles {
		r.Profiles[id] = normalizeRoutingProfile(profile, "balanced")
	}
	for id, spec := range c.Models {
		m := CompiledModel{ID: id, DeploymentPool: spec.DeploymentPool, DefaultQuality: spec.Quality, QualitySamples: spec.QualitySamples}
		if m.DefaultQuality == 0 {
			m.DefaultQuality = .5
		}
		if value, present := spec.QualityPriors["default"]; present {
			m.DefaultQuality = value
		}
		for i, task := range routingTasks {
			m.Quality[i] = m.DefaultQuality
			if value, present := spec.QualityPriors[task]; present {
				m.Quality[i] = value
			}
		}
		r.Models[id] = m
	}
	for id, target := range catalog.Targets {
		r.Targets = append(r.Targets, id)
		m := r.Models[target.ModelID]
		m.Targets = append(m.Targets, id)
		r.Models[target.ModelID] = m
	}
	sort.Strings(r.Targets)
	for id, model := range r.Models {
		sort.Strings(model.Targets)
		r.Models[id] = model
	}
	for id, spec := range c.Pools {
		pool := CompiledPool{Kind: spec.Kind, ByModel: map[string][]string{}}
		if spec.Kind == "model_pool" {
			pool.Members = uniqueStrings(spec.Models)
		} else {
			pool.Members = uniqueStrings(spec.Targets)
			for _, targetID := range pool.Members {
				if target, ok := catalog.Targets[targetID]; ok {
					pool.ByModel[target.ModelID] = append(pool.ByModel[target.ModelID], targetID)
				}
			}
		}
		r.Pools[id] = pool
	}
	return r
}

func (r *CompiledRouting) profile(route RouteConfig) RoutingProfile {
	if route.Profile != "" {
		return r.Profiles[route.Profile]
	}
	if route.Weights != (SmartWeights{}) {
		return defaultRoutingProfile(route.Objective, route.Weights)
	}
	if p, ok := r.Defaults[route.Objective]; ok {
		return p
	}
	return r.Defaults["balanced"]
}

func (c Config) routingProblems() []string {
	problems := []string{}
	bad := func(message string, args ...any) { problems = append(problems, fmt.Sprintf(message, args...)) }
	finiteNonnegative := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }
	// 上界防止指数/除法饱和与算术溢出：量级按设计手册 §5.2 的每 1K 价率与毫秒延迟标定。
	const (
		maxProfileWeight      = 1000.0
		maxProfileScale       = 1000000.0
		maxLatencyScaleMS     = 86400000.0
		maxProfileTokens      = 1000000
		maxProfileImageTokens = 100000000
		maxProfileCapacity    = 1000000
	)
	for id, profile := range c.RoutingProfiles {
		if strings.TrimSpace(id) != id || id == "" || profile.Version != twoStageVersion {
			bad("routing profile %q requires version=%s and a nonempty ID", id, twoStageVersion)
		}
		bounded := func(name string, value, max float64) {
			if !finiteNonnegative(value) {
				bad("routing profile %q %s must be finite and non-negative", id, name)
			} else if value > max {
				bad("routing profile %q %s=%g exceeds the supported bound %g", id, name, value, max)
			}
		}
		w := profile.Weights
		for name, value := range map[string]float64{"weights.quality": w.Quality, "weights.cost": w.Cost, "weights.latency": w.Latency, "weights.reliability": w.Reliability, "weights.capability": w.Capability, "weights.cache": w.Cache, "weights.sticky": w.Sticky, "weights.judge": w.Judge} {
			bounded(name, value, maxProfileWeight)
		}
		bounded("task_match_weight", profile.TaskMatchWeight, maxProfileWeight)
		bounded("model_uncertainty_weight", profile.ModelUncertaintyWeight, maxProfileWeight)
		bounded("deployment_uncertainty_weight", profile.DeploymentUncertaintyWeight, maxProfileWeight)
		bounded("load_weight", profile.LoadWeight, maxProfileWeight)
		bounded("quality_base_weight", profile.QualityBaseWeight, maxProfileWeight)
		bounded("prior_strength", profile.PriorStrength, maxProfileScale)
		bounded("cost_scale", profile.CostScale, maxProfileScale)
		bounded("latency_scale_ms", profile.LatencyScaleMS, maxLatencyScaleMS)
		for name, value := range map[string]float64{"features.length": profile.Features.Length, "features.structure": profile.Features.Structure, "features.tools": profile.Features.Tools, "features.vision": profile.Features.Vision, "features.reasoning": profile.Features.Reasoning, "features.code": profile.Features.Code, "features.planning": profile.Features.Planning, "features.conversation": profile.Features.Conversation} {
			bounded(name, value, 1)
		}
		weightSum := w.Quality + w.Cost + w.Latency + w.Reliability + w.Capability + w.Cache + w.Sticky + w.Judge + profile.TaskMatchWeight
		if math.IsInf(weightSum, 0) || math.IsNaN(weightSum) {
			bad("routing profile %q weight sum must stay finite", id)
		}
		bounded("features.output_tokens", float64(profile.Features.OutputTokens), maxProfileTokens)
		bounded("features.image_tokens", float64(profile.Features.ImageTokens), maxProfileImageTokens)
		bounded("unbounded_load_capacity", float64(profile.UnboundedLoadCapacity), maxProfileCapacity)
		bounded("soft_affinity_load_limit", profile.SoftAffinityLoadLimit, 1)
		bounded("rule_max_adjustment", profile.RuleMaxAdjustment, 1)
	}
	for id, model := range c.Models {
		if model.QualitySamples < 0 {
			bad("model %q quality_samples must be non-negative", id)
		}
		for task, quality := range model.QualityPriors {
			valid := task == "default"
			for _, name := range routingTasks {
				valid = valid || task == name
			}
			if !valid || !finiteNonnegative(quality) || quality > 1 {
				bad("model %q has invalid quality prior %q", id, task)
			}
		}
		if model.DeploymentPool == "" {
			continue
		}
		pool, ok := c.Pools[model.DeploymentPool]
		if !ok || pool.Kind != "target_pool" || len(pool.Targets) == 0 {
			bad("model %q deployment_pool must reference a nonempty target_pool", id)
			continue
		}
		for _, target := range pool.Targets {
			if t, ok := c.Targets[target]; !ok || t.Model != id {
				bad("model %q deployment_pool contains foreign or missing target %q", id, target)
			}
		}
	}
	for id, target := range c.Targets {
		if target.Pricing.UnitTokens < 0 || len(target.FailureDomain) > 256 {
			bad("target %q has invalid unit_tokens/failure_domain", id)
		}
	}
	for id, pool := range c.Pools {
		members := pool.Targets
		if pool.Kind == "model_pool" {
			members = pool.Models
		}
		seen := map[string]bool{}
		for _, member := range members {
			if member == "" || seen[member] {
				bad("pool %q contains empty or duplicate member", id)
			}
			seen[member] = true
		}
		for _, member := range pool.FallbackOrder {
			if !seen[member] {
				bad("pool %q fallback_order escapes its members", id)
			}
		}
		if (pool.Kind == "model_pool" && len(pool.Targets) != 0) || (pool.Kind == "target_pool" && len(pool.Models) != 0) {
			bad("pool %q mixes model and target members", id)
		}
	}
	for id, route := range c.Routes {
		kind := normalizeRouteKind(firstNonEmpty(route.Kind, route.Type))
		if route.Profile != "" {
			if _, ok := c.RoutingProfiles[route.Profile]; !ok {
				bad("route %q references missing routing profile", id)
			}
		}
		if kind != "auto" {
			if route.ModelPool != "" || route.Profile != "" || route.Algorithm != "" {
				bad("route %q Model/Pool routing fields require auto", id)
			}
			continue
		}
		if route.Algorithm != "" && route.Algorithm != twoStageVersion {
			bad("route %q requires algorithm=%s", id, twoStageVersion)
		}
		if route.Profile != "" && route.Weights != (SmartWeights{}) {
			bad("route %q cannot combine routing profile with explicit weights; move weights into the profile", id)
		}
		if route.ScoreNormalization != nil {
			bad("route %q score_normalization is replaced by routing_profiles cost/latency scales; no legacy scoring path remains", id)
		}
		if route.ModelPool != "" {
			pool, ok := c.Pools[route.ModelPool]
			if !ok || pool.Kind != "model_pool" || len(pool.Models) == 0 {
				bad("route %q model_pool must reference a nonempty model_pool", id)
				continue
			}
			allowed := map[string]bool{}
			for _, modelID := range pool.Models {
				model, ok := c.Models[modelID]
				if !ok || model.DeploymentPool == "" {
					bad("route %q model %q requires an explicit deployment_pool", id, modelID)
					continue
				}
				for _, targetID := range c.Pools[model.DeploymentPool].Targets {
					allowed[targetID] = true
				}
			}
			for _, target := range append(append([]string{}, route.Candidates...), route.Fallbacks...) {
				if !allowed[target] {
					bad("route %q target %q escapes model_pool/deployment_pool", id, target)
				}
			}
		}
	}
	sort.Strings(problems)
	return problems
}
