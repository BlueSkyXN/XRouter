package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// 流式只改变最终 writer 的输出方式。派发仍按同一份静态计划、请求预算和租约执行。
type flowStreamPlan struct {
	plan          *TypedPlan
	chatReference map[string]any
}

func (s *Server) supportsProtocol(name string, kind APIKind) bool {
	target, ok := s.targetByName(name)
	if !ok {
		return false
	}
	endpoint, ok := s.endpointForTarget(target)
	return ok && targetSupportsKind(target, endpoint, kind)
}

// 入口与静态试算共用此检查。不支持的协议或依赖完整回答的步骤在任何参考调用之前失败。
func (s *Server) prepareFlowStream(body map[string]any, d RouteDecision, kind APIKind) (*flowStreamPlan, error) {
	route := d.Route
	route.Flow = strings.ToLower(strings.TrimSpace(route.Flow))
	if !d.Controls.DisableListeners && len(s.listenersForDecision(d)) != 0 {
		return nil, errors.New("serial listeners require stream=false")
	}
	flow := &flowStreamPlan{}
	switch route.Flow {
	case "dual_path_tool_acting_v2", "shadow_evaluation_v1":
		// 固定 primary 独占写权。旁路只在主响应成功后运行。
	case "hedged_race_v1", "parallel_race_max_output_v1", "race_max_output_v1", "max_output_race_v1":
		if err := validateStreamRace(route, body, kind); err != nil {
			return nil, err
		}
	case "parallel_synthesize_v2":
		var err error
		route, err = synthesisRoute(route)
		if err != nil {
			return nil, err
		}
		if kind == APIResponses {
			if responsesRequiresNativeState(body) || body["prompt"] != nil || getBool(body, "background") || getBool(body, "store") {
				return nil, errors.New("streaming synthesis requires stateless Responses input")
			}
			switch body["input"].(type) {
			case string, []any:
			default:
				return nil, errors.New("streaming synthesis requires a string or array input")
			}
		}
		for _, ref := range route.References {
			if s.supportsProtocol(ref, kind) {
				continue
			}
			if kind != APIResponses || !s.supportsProtocol(ref, APIChat) {
				return nil, fmt.Errorf("reference %q has no compatible protocol", ref)
			}
			if flow.chatReference == nil {
				flow.chatReference, err = responsesToChatBody(body)
				if err != nil {
					return nil, err
				}
			}
		}
	default:
		return nil, fmt.Errorf("flow %q requires stream=false", route.Flow)
	}
	flow.plan = s.planner.CompileTypedPlan(route, &ModelRoutingResult{}, ModeExecute)
	flow.plan.RouteID = d.RouteName
	if len(flow.plan.Nodes) == 0 {
		return nil, errors.New("streaming flow has no writer")
	}
	for _, node := range flow.plan.Nodes {
		if strings.HasPrefix(node.NodeID, "ref_") {
			continue
		}
		if !s.supportsProtocol(node.TargetID, kind) {
			return nil, fmt.Errorf("streaming writer %q requires native %s support", node.TargetID, kind)
		}
		if node.NodeType == "race" {
			// 目标默认值也可能声明工具或要求结构化输出，按实际派发内容检查。
			target, _ := s.targetByName(node.TargetID)
			endpoint, _ := s.endpointForTarget(target)
			prepared := linkedExtensions().Provider.Prepare(body, target, endpoint, kind)
			if err := validateStreamRace(route, prepared, kind); err != nil {
				return nil, err
			}
		}
	}
	return flow, nil
}

func (s *Server) handleMoVStream(w http.ResponseWriter, r *http.Request, body map[string]any, d RouteDecision, kind APIKind) {
	flow, err := s.prepareFlowStream(body, d, kind)
	if err != nil {
		writeError(w, 400, "unsupported_streaming", err.Error())
		return
	}
	plan := flow.plan
	r = s.bindExecutionPlan(r, plan)
	var result UpstreamResult
	switch plan.FlowID {
	case "dual_path_tool_acting_v2", "shadow_evaluation_v1":
		if plan.FlowID == "dual_path_tool_acting_v2" && !d.Controls.DisableShadow && len(d.Route.ShadowTargets) > 0 {
			trace := requestTrace(r)
			trace.observeActor = true
			r = r.WithContext(context.WithValue(r.Context(), flowTraceKey{}, trace))
		}
		result = s.streamFlowNode(w, r, body, kind, plan.RouteID, plan.Nodes[0], r.Context().Err)
	case "parallel_synthesize_v2":
		result = s.streamSynthesis(w, r, body, kind, flow)
	default:
		result = s.streamRace(w, r, body, kind, plan)
	}
	if result.Wrote {
		if r.Context().Err() == nil && result.Err == nil && result.ResponseStatus != "failed" && result.ResponseStatus != "incomplete" {
			s.launchShadowCalls(r, body, d, kind, result)
		}
		return
	}
	switch {
	case errors.Is(r.Context().Err(), context.DeadlineExceeded):
		writeError(w, 504, "request_deadline_exceeded", "request deadline exhausted before stream commitment")
	case result.Status >= 300 && result.Err == nil:
		s.writeUpstreamResult(w, d, result)
	case result.Err != nil:
		writeError(w, 502, "mov_error", result.Err.Error())
	default:
		writeError(w, 502, "mov_error", "no acceptable upstream stream")
	}
}

func (s *Server) streamSynthesis(w http.ResponseWriter, r *http.Request, body map[string]any, kind APIKind, flow *flowStreamPlan) UpstreamResult {
	ctx := r.Context()
	route := *flow.plan.Route
	if s.scheduler.RemainingCalls(scheduleID(ctx)) < len(route.References)+1 {
		return UpstreamResult{Err: fmt.Errorf("%w: synthesis requires references and a reducer", ErrRequestBudget)}
	}
	refs := s.collectReferenceCalls(ctx, r, route, flow.plan.RouteID+"/synthesize-v2", func(i int, target string) (map[string]any, APIKind) {
		if kind == APIChat {
			return buildReferenceBody(body, route, i), APIChat
		}
		if !s.supportsProtocol(target, APIResponses) {
			return buildReferenceBody(flow.chatReference, route, i), APIChat
		}
		ref := cloneTopLevelJSONMap(body)
		ref["stream"] = false
		stripSideEffects(ref)
		ref["store"] = false
		ref["input"] = prependResponseInput([]any{map[string]any{"role": "system", "content": route.ReferencePrompt}}, body["input"])
		return ref, APIResponses
	})
	usable, err := synthesisQuorum(route, refs)
	if err != nil {
		return UpstreamResult{Err: err}
	}
	writerBody := cloneTopLevelJSONMap(body)
	if kind == APIResponses {
		writerBody["input"] = prependResponseInput(synthesisMessages(route, usable), body["input"])
	} else {
		writerBody = buildAggregatorBody(body, route, usable)
		writerBody["stream"] = true
	}
	var last UpstreamResult
	for _, node := range flow.plan.Nodes[len(route.References):] {
		if ctx.Err() != nil {
			return UpstreamResult{Err: ctx.Err()}
		}
		result := s.streamFlowNode(w, r, writerBody, kind, flow.plan.RouteID, node, ctx.Err)
		if result.Wrote {
			return result
		}
		if result.UpstreamAttempted || !last.UpstreamAttempted {
			last = result
		}
		if (result.Status >= 300 && !retryableStatus(result.Status)) || errors.Is(result.Err, ErrIntermediateSpace) || errors.Is(result.Err, ErrRequestBudget) {
			break
		}
	}
	return last
}

func (s *Server) streamFlowNode(w http.ResponseWriter, r *http.Request, body map[string]any, kind APIKind, routeID string, node PlanNode, gate func() error) UpstreamResult {
	ctx := r.Context()
	lease, target, err := s.acquireTargetLease(ctx, node.TargetID, kind, body, WorkClassEssential)
	if err != nil {
		return UpstreamResult{TargetName: node.TargetID, Target: target, Err: err}
	}
	role := node.NodeType
	if role == "invoke" {
		role = "primary"
	}
	if role == "reduce" {
		role = "reducer"
	}
	res := s.streamLeasedWithGate(ctx, w, lease, target, kind, body, withFlowNode(r, node.NodeID, role), gate)
	s.metrics.RecordResult(ctx, routeID, res.TargetName, res)
	return res
}

func prependResponseInput(prefix []any, input any) []any {
	if items, ok := input.([]any); ok {
		return append(prefix, items...)
	}
	return append(prefix, map[string]any{"role": "user", "content": input})
}

func nativeReferenceText(response map[string]any) string {
	if getString(response, "status") != "completed" {
		return ""
	}
	if text := getString(response, "output_text"); text != "" {
		return text
	}
	var text strings.Builder
	output, _ := response["output"].([]any)
	for _, item := range output {
		message, _ := item.(map[string]any)
		if getString(message, "type") != "message" {
			continue
		}
		parts, _ := message["content"].([]any)
		for _, part := range parts {
			content, _ := part.(map[string]any)
			if getString(content, "type") == "output_text" {
				text.WriteString(getString(content, "text"))
			}
		}
	}
	return text.String()
}
