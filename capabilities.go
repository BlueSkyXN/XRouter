package main

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
)

type RouteCapability struct {
	RouteID     string `json:"route_id"`
	Algorithm   string `json:"algorithm,omitempty"`
	Publishable bool   `json:"publishable"`
	Reason      string `json:"reason,omitempty"`
}

// routeResourceClosure 返回路由在任何角色（primary/fallback/judge/监听/竞速）
// 下可能派发的全部物理 Target；服务发布时必须整体落在服务 targets 内。
func routeResourceClosure(r RouteConfig) []string {
	out := append([]string{}, r.Target)
	out = append(out, r.Candidates...)
	out = append(out, r.Fallbacks...)
	out = append(out, r.References...)
	out = append(out, r.Aggregator)
	out = append(out, r.ShadowTargets...)
	out = append(out, r.Race.Targets...)
	if r.Judge.Enabled {
		out = append(out, r.Judge.Target)
		out = append(out, r.Judge.Candidates...)
	}
	for _, stage := range r.Stages {
		out = append(out, stage.Targets...)
	}
	for _, listener := range r.SerialListeners {
		out = append(out, listener.Target)
	}
	return uniqueStrings(out)
}

// movV2Flows 列出已达 M3 服务契约的新版 flow；旧 v1 flow 不自动放行。
var movV2Flows = map[string]bool{
	"parallel_synthesize_v2":     true,
	"map_reduce_specialists_v2":  true,
	"parallel_judge_select_v2":   true,
	"best_of_n_v2":               true,
	"propose_critique_revise_v2": true,
	"serial_chain_relay_v2":      true,
	"verify_then_escalate_v2":    true,
	"cascade_budget_v2":          true,
	"hedged_race_v1":             true,
	"judge_after_race_v1":        true,
	"dual_path_tool_acting_v2":   true,
}

// movRouteCapability 放行新版 v2 flow 与 F10 race 组合；其余 flow 仍拒发。
func movRouteCapability(id string, r RouteConfig) RouteCapability {
	c := RouteCapability{RouteID: id}
	if !movV2Flows[strings.TrimSpace(r.Flow)] {
		c.Reason = "mov service requires a v2 flow contract (or hedged/judge-after race); legacy flows are not publishable"
		return c
	}
	if len(r.Stages) > 0 {
		c.Reason = "mov service stages are reserved"
		return c
	}
	c.Algorithm, c.Publishable = "mov_v2", true
	return c
}

// 只登记已达到新版服务契约的执行路径；旧独立路由不自动升级为新版算法。
func routeCapability(id string, r RouteConfig) RouteCapability {
	c := RouteCapability{RouteID: id}
	kind := normalizeRouteKind(firstNonEmpty(r.Kind, r.Type))
	if kind != "direct" && kind != "auto" && kind != "mov" {
		c.Reason = "new algorithm contract not implemented; legacy route is not publishable as a model service"
		return c
	}
	if kind == "auto" {
		return autoRouteCapability(id, r)
	}
	if kind == "mov" {
		return movRouteCapability(id, r)
	}
	if r.Target == "" || len(r.Candidates)+len(r.Fallbacks)+len(r.References)+len(r.Stages)+len(r.ShadowTargets)+len(r.SerialListeners) > 0 || r.Aggregator != "" || r.Judge.Enabled || r.MoARoute != "" || (r.MultiModel != "" && r.MultiModel != "never") {
		c.Reason = "direct_v1 requires one fixed target without orchestration, fallback, Judge or side work"
		return c
	}
	c.Algorithm, c.Publishable = "direct_v1", true
	return c
}

// autoRouteCapability 只放行 single-model two_stage_v1：多模型激活、Flow 与
// 旁路工作不在本契约内，须待 M3 验收后以独立算法名发布。
func autoRouteCapability(id string, r RouteConfig) RouteCapability {
	c := RouteCapability{RouteID: id}
	if r.Algorithm != twoStageVersion {
		c.Reason = "auto service requires algorithm=two_stage_v1"
		return c
	}
	if r.Flow != "" || r.Aggregator != "" || r.MoARoute != "" || len(r.References)+len(r.Stages)+len(r.ShadowTargets)+len(r.SerialListeners)+len(r.Race.Targets) > 0 || normalizeMultiModel(firstNonEmpty(r.MultiModel, "never")) != "never" {
		c.Reason = "auto_v1 requires single-model two-stage routing without multi-model activation or side work"
		return c
	}
	if r.Judge.Enabled && r.Judge.Target == "" {
		c.Reason = "auto_v1 with judge requires an explicit judge target"
		return c
	}
	c.Algorithm, c.Publishable = "auto_v1", true
	return c
}

func (c Config) servicePublicationProblems() []string {
	var problems []string
	for id, svc := range c.Services {
		route, ok := c.Routes[svc.Route]
		if !ok {
			continue
		} // 引用完整性由普通配置校验报告。
		capability := routeCapability(svc.Route, route)
		if !capability.Publishable {
			problems = append(problems, fmt.Sprintf("service %q: %s", id, capability.Reason))
		} else {
			// 服务的所有角色资源必须整体落在服务 targets 内。
			for _, target := range routeResourceClosure(route) {
				if !stringInSlice(target, svc.Targets) {
					problems = append(problems, fmt.Sprintf("service %q excludes route resource %q", id, target))
				}
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func (a *AdminAPI) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	cfg := a.server.runtime().Config
	data := make([]RouteCapability, 0, len(cfg.Routes))
	for id, route := range cfg.Routes {
		data = append(data, routeCapability(id, route))
	}
	sort.Slice(data, func(i, j int) bool { return data[i].RouteID < data[j].RouteID })
	writeJSON(w, 200, map[string]any{"schema": "xrouter.capabilities.v1", "config_schema": "xrouter/v1", "service_algorithms": []string{"direct_v1", "auto_v1", "mov_v2"}, "routes": data, "runtime_operations": "xrouter.operation.v1"})
}
