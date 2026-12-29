package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// compileTwoStagePlan 消费已解析的两阶段结果，把逻辑 Model 排名编译成执行计划。
// 它不重新分析特征、不重新评分、不调用 Judge。PlanNode.TargetID 只是规划快照的
// 预测部署；实际派发由执行器在节点 CandidateTargets 范围内重新选择。
// fallback 节点不重复已纳入的物理 Target，也不扩大服务/Pool 范围。
func compileTwoStagePlan(d RouteDecision) *TypedPlan {
	smart := d.Smart
	route := d.Route
	plan := &TypedPlan{
		PlanID:         randomID("plan_"),
		Route:          &route,
		RouteID:        d.RouteName,
		PlanType:       "auto",
		Nodes:          []PlanNode{},
		MaxParallel:    1,
		Variant:        "full",
		BoundScope:     "core_strategy_only",
		EstimateBasis:  "two_stage_v1 plan bounds; est_cost/est_latency are static priors, neither_is_a_request_budget",
		ScoringVersion: twoStageVersion,
		routing:        smart,
		controls:       d.Controls,
	}
	used := map[string]bool{}
	scope := func(targets []string) []string {
		out := make([]string, 0, len(targets))
		for _, id := range targets {
			if id == "" || used[id] {
				continue
			}
			used[id] = true
			out = append(out, id)
		}
		return out
	}
	deps := []string{}
	modelNodes := 0
	for _, choice := range smart.Models {
		candidates := scope(choice.Targets)
		if len(candidates) == 0 {
			continue
		}
		node := PlanNode{
			NodeID:           "primary",
			NodeType:         "invoke",
			TargetID:         choice.PlannedTarget,
			ModelID:          choice.ModelID,
			PoolID:           choice.PoolID,
			CandidateTargets: candidates,
			WorkClass:        "essential",
			DependsOn:        deps,
		}
		if modelNodes > 0 {
			node.NodeID = fmt.Sprintf("model_fallback_%d", modelNodes-1)
			node.NodeType = "fallback"
		}
		plan.Nodes = append(plan.Nodes, node)
		deps = []string{node.NodeID}
		modelNodes++
	}
	for i, choice := range smart.Fallbacks {
		candidates := scope(choice.Targets)
		if len(candidates) == 0 {
			continue
		}
		plan.Nodes = append(plan.Nodes, PlanNode{
			NodeID:           fmt.Sprintf("fallback_%d", i),
			NodeType:         "fallback",
			TargetID:         firstNonEmpty(choice.PlannedTarget, candidates[0]),
			ModelID:          choice.ModelID,
			PoolID:           choice.PoolID,
			CandidateTargets: candidates,
			WorkClass:        "essential",
			DependsOn:        deps,
		})
	}
	for _, node := range plan.Nodes {
		plan.MaxCalls += len(node.CandidateTargets)
	}
	if plan.MaxCalls == 0 {
		plan.Degraded, plan.DegradeReason = true, "two-stage decision has no executable deployment"
	}
	return plan
}

// autoNodeObservation 在派发前刷新一次运行证据；容量与可用性以租约复核为准。
func (s *Server) autoNodeObservation(plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request) RoutingObservation {
	route := RouteConfig{}
	if plan.Route != nil {
		route = *plan.Route
	}
	return s.routingObservation(route, body, kind, plan.controls, sessionIDWithControls(incoming, body, plan.controls))
}

// executeAutoNode 在单个逻辑 Model 节点的获准部署范围内完成实际派发。
// 租约复核失败是容量竞争或本地拒绝，可在同范围重选尚未尝试的部署，不算真实上游失败；
// 真实 retryable 失败返回给调用方进入下一节点。每目标至多派发一次，不会无限忙循环。
// 范围耗尽时返回最后一次真实上游结果（保留真实状态码），而不是泛化的"无可用部署"；
// 每次真实派发都逐次计指标，调用方不重复记录本节点结果。
func (s *Server) executeAutoNode(ctx context.Context, plan *TypedPlan, n *PlanNode, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
	tried := map[string]bool{}
	failedDomain := ""
	var last UpstreamResult
	exhausted := func() UpstreamResult {
		if last.Status > 0 || last.Err != nil {
			return last
		}
		return UpstreamResult{TargetName: n.TargetID, Err: fmt.Errorf("model %q has no available deployment in the authorized scope", n.ModelID)}
	}
	for {
		if ctx.Err() != nil {
			return UpstreamResult{Err: ctx.Err()}
		}
		targetName, payloadKind, payload := s.selectAutoDeployment(plan, n, kind, body, incoming, tried, failedDomain)
		if targetName == "" {
			return exhausted()
		}
		lease, target, err := s.acquireTargetLeaseMode(ctx, targetName, payloadKind, payload, WorkClassEssential, false)
		if err != nil {
			tried[targetName] = true
			if errors.Is(err, ErrRequestBudget) || errors.Is(err, ErrIntermediateSpace) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
				return UpstreamResult{TargetName: targetName, Target: target, Err: err}
			}
			continue
		}
		res := s.callLeasedTarget(ctx, lease, target, payloadKind, payload, incoming)
		if kind == APIResponses && payloadKind == APIChat {
			res.ResponsesShim = true
		}
		s.metrics.RecordResult(ctx, plan.RouteID, res.TargetName, res)
		if (res.Err == nil && res.Status >= 200 && res.Status < 300) || (res.Status > 0 && !retryableStatus(res.Status)) || ctx.Err() != nil {
			return res
		}
		last = res
		tried[targetName] = true
		// 真实 retryable 失败后优先跨 failure domain 重选，但不越出获准范围。
		failedDomain = s.targetFailureDomain(targetName)
	}
}

// targetFailureDomain 返回已编译的 failure domain；未配置时按账号区分，不折叠。
func (s *Server) targetFailureDomain(targetName string) string {
	if t, ok := s.targetByName(targetName); ok {
		return firstNonEmpty(t.FailureDomain, "account:"+t.AccountID)
	}
	return targetName
}

// selectAutoDeployment 刷新观测后在节点范围内选部署，并按实际目标协议决定
// 原生 Responses 或已分析的 Chat shim 载荷。返回空表示范围内没有可尝试目标。
func (s *Server) selectAutoDeployment(plan *TypedPlan, n *PlanNode, kind APIKind, body map[string]any, incoming *http.Request, tried map[string]bool, avoidDomain string) (string, APIKind, map[string]any) {
	targetName := s.pickAutoTarget(plan, n, kind, body, incoming, tried, nil, avoidDomain)
	if targetName == "" {
		return "", "", nil
	}
	payloadKind, payload := kind, body
	if smart := plan.routing; smart != nil && kind == APIResponses && !smart.Features.NativeRequired && smart.Features.ShimBody != nil {
		if t, ok := s.targetByName(targetName); ok {
			if e, ok := s.endpointForTarget(t); ok && !targetSupportsKind(t, e, APIResponses) && targetSupportsKind(t, e, APIChat) {
				payloadKind, payload = APIChat, smart.Features.ShimBody
			}
		}
	}
	return targetName, payloadKind, payload
}

// pickAutoTarget 刷新运行证据后做最高可用 priority 层 + Weighted P2C 选择；
// 观测可能滞后，选不出时仍按顺序交给租约复核仲裁。
func (s *Server) pickAutoTarget(plan *TypedPlan, n *PlanNode, kind APIKind, body map[string]any, incoming *http.Request, tried map[string]bool, scopeFilter func(ResolvedTarget, ResolvedEndpoint) bool, avoidDomain string) string {
	scope := make([]string, 0, len(n.CandidateTargets))
	for _, id := range n.CandidateTargets {
		if tried[id] {
			continue
		}
		if scopeFilter != nil {
			t, ok := s.targetByName(id)
			if !ok {
				continue
			}
			e, ok := s.endpointForTarget(t)
			if !ok || !scopeFilter(t, e) {
				continue
			}
		}
		scope = append(scope, id)
	}
	if len(scope) == 0 {
		return ""
	}
	if avoidDomain != "" {
		cross := make([]string, 0, len(scope))
		for _, id := range scope {
			if s.targetFailureDomain(id) != avoidDomain {
				cross = append(cross, id)
			}
		}
		// 同层内优先跨域；全部同域时退回完整获准范围。
		if len(cross) > 0 {
			scope = cross
		}
	}
	observation := s.autoNodeObservation(plan, body, kind, incoming)
	seed := ""
	if plan.routing != nil {
		seed = plan.routing.Seed + ":exec:" + n.ModelID
	}
	if pick := chooseDeployment(s.cfg, scope, s.resolveScopedTargets(scope), observation, plan.routing.Profile, seed); pick != "" {
		return pick
	}
	return scope[0]
}

// handleTwoStageStream 流式路径复用同一范围选择与租约逻辑，不复制第二个评分器。
// 响应一旦提交不再更换 writer；客户端取消与超时向下传递，缺 usage 记为 unknown。
func (s *Server) handleTwoStageStream(w http.ResponseWriter, r *http.Request, body map[string]any, decision RouteDecision, kind APIKind, sid string) {
	plan := s.planner.CompileResolvedPlan(decision)
	s.emitEvent(s.planner.buildPlanEvent(PlanRequest{RequestID: requestIDFromContext(r)}, plan))
	var last UpstreamResult
	shadowsLaunched := false
	failedDomain := ""
	fail := func() {
		if last.Body != nil && last.Status > 0 {
			s.writeUpstreamResult(w, decision, last)
			return
		}
		if last.Err != nil {
			writeError(w, http.StatusBadGateway, "upstream_error", last.Err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, "upstream_error", "all upstreams failed")
	}
	for i := range plan.Nodes {
		n := &plan.Nodes[i]
		if n.NodeID != "primary" && n.NodeType != "fallback" {
			continue
		}
		tried := map[string]bool{}
		for {
			if r.Context().Err() != nil {
				return
			}
			// 流式不做协议降级：只尝试真正支持当前协议的目标。
			targetName := s.pickAutoTarget(plan, n, kind, body, r, tried, func(t ResolvedTarget, e ResolvedEndpoint) bool {
				return targetSupportsKind(t, e, kind)
			}, failedDomain)
			if targetName == "" {
				break
			}
			lease, target, err := s.acquireTargetLeaseMode(r.Context(), targetName, kind, body, WorkClassEssential, false)
			if err != nil {
				tried[targetName] = true
				if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
					return
				}
				continue
			}
			res := s.streamLeasedTarget(r.Context(), w, lease, target, kind, body, r)
			s.metrics.RecordResult(r.Context(), plan.RouteID, res.TargetName, res)
			last = res
			succeeded := res.Err == nil && res.Status >= 200 && res.Status < 300
			if res.Wrote || succeeded {
				// 旁路最多启动一次，且绑定实际成功的主尝试（posthoc Observer 语义）；
				// 在提交判定之后启动，失败尝试不触发旁路。
				if succeeded && !shadowsLaunched {
					shadowsLaunched = true
					s.launchShadowCalls(r, body, decision, kind, res.TargetName)
				}
				if succeeded && sid != "" && strings.HasPrefix(decision.Route.Type, "auto") {
					s.sticky.Set(sid, res.TargetName, time.Duration(decision.Route.StickyTTLSeconds)*time.Second)
				}
				return
			}
			if res.Status > 0 && !retryableStatus(res.Status) {
				fail()
				return
			}
			tried[targetName] = true
			failedDomain = s.targetFailureDomain(targetName)
		}
	}
	fail()
}
