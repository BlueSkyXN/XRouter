package main

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

type ExecutionMode string

const (
	ExecModeNormal  ExecutionMode = "normal"
	ExecModeDryRun  ExecutionMode = "dry_run"
	ExecModePreview ExecutionMode = "preview"
)

type NodeResult struct {
	NodeID, NodeType, TargetID string
	Status                     int
	Duration                   time.Duration
	Body                       []byte
	Err                        error
	UpstreamResult             *UpstreamResult
}
type PlanExecutionResult struct {
	PlanID, RequestID string
	Mode              ExecutionMode
	NodeResults       []NodeResult
	FinalResult       *UpstreamResult
	TotalDuration     time.Duration
	Err               error
	Events            []any
}
type PlanExecutor struct{ server *Server }

func NewPlanExecutor(s *Server) *PlanExecutor { return &PlanExecutor{server: s} }

func (pe *PlanExecutor) Execute(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, mode ExecutionMode) *PlanExecutionResult {
	start := time.Now()
	result := &PlanExecutionResult{Mode: mode, NodeResults: []NodeResult{}, Events: []any{}}
	defer func() { result.TotalDuration = time.Since(start) }()
	if plan == nil {
		result.Err = fmt.Errorf("missing execution plan")
		return result
	}
	result.PlanID = plan.PlanID
	if incoming != nil {
		result.RequestID = requestIDFromContext(incoming)
	}
	if mode == ExecModeDryRun || mode == ExecModePreview {
		return result
	}
	if mode != ExecModeNormal {
		result.Err = fmt.Errorf("unsupported execution mode %q", mode)
		return result
	}
	if err := ctx.Err(); err != nil {
		result.Err = err
		return result
	}
	if scheduleID(ctx) == "" {
		id := randomID("sched_")
		pe.server.scheduler.AcquireRequest(id, plan.MaxCalls)
		defer pe.server.scheduler.ReleaseRequest(id)
		ctx = context.WithValue(ctx, scheduleCtxKey{}, id)
		if incoming != nil {
			incoming = incoming.WithContext(ctx)
		}
	}
	// 预算上界检查：最坏派发数超过剩余预算时按变体裁剪；无法安全裁剪明确失败。
	if remaining := pe.server.scheduler.RemainingCalls(scheduleID(ctx)); planWorstCalls(plan) > remaining {
		if _, ok := trimPlanToBudget(plan, remaining); !ok {
			result.Err = fmt.Errorf("plan worst-case %d calls exceed remaining request budget %d; no safe trim for %s plans", planWorstCalls(plan), remaining, plan.PlanType)
			return result
		}
	}
	switch plan.PlanType {
	case "direct", "auto":
		for i := range plan.Nodes {
			n := &plan.Nodes[i]
			if n.NodeID != "primary" && n.NodeType != "fallback" {
				continue
			}
			var res UpstreamResult
			nodeRequest := withExecutionNode(incoming, *n)
			if len(n.CandidateTargets) > 0 {
				// Auto 节点在其 Model/Pool 获准范围内重新选择部署；TargetID 只是预测展示。
				// 每次真实派发的指标已在 executeAutoNode 内逐次记录。
				res = pe.server.executeAutoNode(ctx, plan, n, kind, body, nodeRequest)
			} else {
				res = pe.server.callTargetWithLease(ctx, n.TargetID, kind, body, nodeRequest, WorkClassEssential)
				// 指标与执行记录使用实际派发的 Target，而不是规划预测。
				pe.server.metrics.RecordResult(ctx, plan.RouteID, res.TargetName, res)
			}
			result.NodeResults = append(result.NodeResults, NodeResult{NodeID: n.NodeID, NodeType: n.NodeType, TargetID: res.TargetName, Status: res.Status, Duration: res.Duration, Body: res.Body, Err: res.Err, UpstreamResult: &res})
			result.FinalResult = &res
			result.Err = res.Err
			if (res.Err == nil && res.Status >= 200 && res.Status < 300) || (res.Status > 0 && !retryableStatus(res.Status)) || ctx.Err() != nil {
				return result
			}
		}
		if result.FinalResult == nil {
			result.Err = fmt.Errorf("plan has no executable primary node")
		}
	case "moa", "mov":
		if plan.Route == nil {
			result.Err = fmt.Errorf("strategy plan is missing its route definition")
			return result
		}
		if kind != APIChat {
			result.Err = fmt.Errorf("multi-model plans require Chat input; convert Responses through the explicit shim first")
			return result
		}
		decision := RouteDecision{Route: *plan.Route, RouteName: plan.RouteID, RequestID: result.RequestID}
		var res UpstreamResult
		var err error
		if plan.PlanType == "moa" {
			res, err = pe.server.executeMoAChat(ctx, incoming, body, decision)
		} else {
			res, err = pe.server.executeMoVChat(ctx, incoming, body, decision)
		}
		result.Err = err
		if err == nil {
			result.FinalResult = &res
			result.Err = res.Err
		}
	default:
		result.Err = fmt.Errorf("unsupported plan type %q", plan.PlanType)
	}
	return result
}
