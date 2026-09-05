package main

import (
	"context"
	"encoding/json"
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

func buildRelayBody(original map[string]any, prevResult *UpstreamResult) map[string]any {
	body := cloneTopLevelJSONMap(original)

	// 将前一个结果添加到消息历史
	if prevResult != nil && prevResult.Body != nil {
		text := extractResponseText(prevResult.Body)
		if text != "" {
			if msgs, ok := body["messages"].([]any); ok {
				msgs = append(msgs, map[string]any{"role": "assistant", "content": text})
				body["messages"] = msgs
			}
		}
	}

	return body
}

// buildVerifyBody 构建验证 body
func buildVerifyBody(original map[string]any, primaryResult *UpstreamResult) map[string]any {
	body := cloneTopLevelJSONMap(original)

	// 添加验证提示
	primaryText := ""
	if primaryResult != nil && primaryResult.Body != nil {
		primaryText = extractResponseText(primaryResult.Body)
	}

	verifyPrompt := fmt.Sprintf("Verify the following response. Return JSON: {\"pass\": true/false, \"reason\": \"...\"}\n\nResponse to verify:\n%s", primaryText)

	if msgs, ok := body["messages"].([]any); ok {
		msgs = append(msgs, map[string]any{"role": "user", "content": verifyPrompt})
		body["messages"] = msgs
	}

	body["response_format"] = map[string]any{"type": "json_object"}
	body["temperature"] = 0

	return body
}

// extractResponseText 从响应中提取文本
func extractResponseText(body []byte) string {
	if len(body) == 0 {
		return ""
	}

	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return string(body)
	}

	// Chat completion 格式
	if choices, ok := resp["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if message, ok := choice["message"].(map[string]any); ok {
				if content, ok := message["content"].(string); ok {
					return content
				}
			}
		}
	}

	// Responses 格式
	if output, ok := resp["output"].([]any); ok && len(output) > 0 {
		if item, ok := output[0].(map[string]any); ok {
			if content, ok := item["content"].([]any); ok && len(content) > 0 {
				if c, ok := content[0].(map[string]any); ok {
					if text, ok := c["text"].(string); ok {
						return text
					}
				}
			}
		}
	}

	return ""
}

// isRetryableStatus 检查状态码是否可重试
func isRetryableStatus(status int) bool {
	return status == 429 || status == 502 || status == 503 || status == 504
}
