package main

import (
	"context"
	"errors"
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

// 先按 Judge 等已发生的调用裁减，再发布实际执行计划。流式与非流式共用此入口。
func (s *Server) prepareExecutionPlan(ctx context.Context, r *http.Request, plan *TypedPlan) (*http.Request, error) {
	if id := scheduleID(ctx); id != "" {
		remaining := s.scheduler.RemainingCalls(id)
		if _, ok := trimPlanToBudget(plan, remaining); !ok {
			return r, fmt.Errorf("%w: %s plan cannot fit its %d potential calls into the remaining %d", ErrRequestBudget, plan.PlanType, planWorstCalls(plan), remaining)
		}
		if plan.Degraded && plan.PlanType == "direct" {
			s.planner.estimatePlanCostLatency(plan)
		}
	}
	return s.bindExecutionPlan(r, plan), nil
}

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
	incoming, result.Err = pe.server.prepareExecutionPlan(ctx, incoming, plan)
	if result.Err != nil {
		return result
	}
	result.PlanID = plan.PlanID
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
			// 不同模型可能共用刚收到 429 的账号。仅本地拒绝的候选仍记入计划，
			// 但不能覆盖已经收到的上游状态、正文与 Retry-After。
			if result.FinalResult != nil && result.FinalResult.Status > 0 && ctx.Err() == nil &&
				(errors.Is(res.Err, errNoAvailableDeployment) || errors.Is(res.Err, ErrRequestCost)) {
				continue
			}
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
