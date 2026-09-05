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
	switch plan.PlanType {
	case "direct", "auto":
		for i := range plan.Nodes {
			n := &plan.Nodes[i]
			if n.NodeID != "primary" && n.NodeType != "fallback" {
				continue
			}
			res := pe.server.callTargetWithLease(ctx, n.TargetID, kind, body, incoming, WorkClassEssential)
			pe.server.metrics.Record(plan.RouteID, n.TargetID, res.Status, res.Duration)
			result.NodeResults = append(result.NodeResults, NodeResult{NodeID: n.NodeID, NodeType: n.NodeType, TargetID: n.TargetID, Status: res.Status, Duration: res.Duration, Body: res.Body, Err: res.Err, UpstreamResult: &res})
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
