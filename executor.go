package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// ========== Phase 6: Plan Executor ==========

// ExecutionMode 执行模式
type ExecutionMode string

const (
	ExecModeNormal  ExecutionMode = "normal"
	ExecModeDryRun  ExecutionMode = "dry_run"
	ExecModePreview ExecutionMode = "preview"
)

// NodeResult 节点执行结果
type NodeResult struct {
	NodeID         string
	NodeType       string
	TargetID       string
	Status         int
	Duration       time.Duration
	Body           []byte
	Err            error
	UpstreamResult *UpstreamResult
}

// PlanExecutionResult 计划执行结果
type PlanExecutionResult struct {
	PlanID        string
	RequestID     string
	Mode          ExecutionMode
	NodeResults   []NodeResult
	FinalResult   *UpstreamResult
	TotalDuration time.Duration
	Err           error
	Events        []any // 产生的事件
}

// PlanExecutor 执行 TypedPlan
type PlanExecutor struct {
	server     *Server
	scheduler  *UpstreamScheduler
	deployment *DeploymentScheduler
}

// NewPlanExecutor 创建计划执行器
func NewPlanExecutor(server *Server) *PlanExecutor {
	return &PlanExecutor{
		server:     server,
		scheduler:  server.scheduler,
		deployment: server.deployment,
	}
}

// Execute 执行计划
func (pe *PlanExecutor) Execute(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, mode ExecutionMode) *PlanExecutionResult {
	start := time.Now()
	result := &PlanExecutionResult{
		PlanID:      plan.PlanID,
		RequestID:   "",
		Mode:        mode,
		NodeResults: make([]NodeResult, 0),
		Events:      make([]any, 0),
	}

	// 提取 request_id
	if incoming != nil {
		result.RequestID = requestIDFromContext(incoming)
	}

	// Dry run 模式不执行实际调用
	if mode == ExecModeDryRun {
		result.TotalDuration = time.Since(start)
		return result
	}

	// 构建节点依赖图
	nodeMap := make(map[string]*PlanNode)
	for i := range plan.Nodes {
		nodeMap[plan.Nodes[i].NodeID] = &plan.Nodes[i]
	}

	// 执行计划
	switch plan.PlanType {
	case "direct":
		pe.executeDirectPlan(ctx, plan, body, kind, incoming, result)
	case "auto":
		pe.executeAutoPlan(ctx, plan, body, kind, incoming, result)
	case "moa":
		pe.executeMoAPlan(ctx, plan, body, kind, incoming, result)
	case "mov":
		pe.executeMoVPlan(ctx, plan, body, kind, incoming, result)
	default:
		pe.executeDirectPlan(ctx, plan, body, kind, incoming, result)
	}

	result.TotalDuration = time.Since(start)
	return result
}

// executeDirectPlan 执行 Direct 计划
func (pe *PlanExecutor) executeDirectPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	// 找到主节点
	var primaryNode *PlanNode
	for i := range plan.Nodes {
		if plan.Nodes[i].NodeID == "primary" {
			primaryNode = &plan.Nodes[i]
			break
		}
	}

	if primaryNode == nil {
		result.Err = fmt.Errorf("no primary node in plan")
		return
	}

	// 执行主调用
	res := pe.executeNode(ctx, primaryNode, body, kind, incoming, result.RequestID)
	result.NodeResults = append(result.NodeResults, res)

	if res.Err == nil && res.Status >= 200 && res.Status < 300 {
		result.FinalResult = res.UpstreamResult
		return
	}

	// 尝试 fallback
	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeType == "fallback" {
			fbRes := pe.executeNode(ctx, node, body, kind, incoming, result.RequestID)
			result.NodeResults = append(result.NodeResults, fbRes)

			if fbRes.Err == nil && fbRes.Status >= 200 && fbRes.Status < 300 {
				result.FinalResult = fbRes.UpstreamResult
				return
			}
		}
	}

	// 所有尝试都失败
	if res.UpstreamResult != nil {
		result.FinalResult = res.UpstreamResult
	}
	result.Err = res.Err
}

// executeAutoPlan 执行 Auto/Smart Router 计划
func (pe *PlanExecutor) executeAutoPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	// Auto 计划与 Direct 类似，但可能有更多 fallback
	pe.executeDirectPlan(ctx, plan, body, kind, incoming, result)
}

// executeMoAPlan 执行 MoA 计划
func (pe *PlanExecutor) executeMoAPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	// 并行执行所有 reference 节点
	var wg sync.WaitGroup
	refResults := make([]NodeResult, 0)
	var refMu sync.Mutex

	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeType == "invoke" && len(node.DependsOn) == 0 {
			wg.Add(1)
			go func(n *PlanNode) {
				defer wg.Done()
				res := pe.executeNode(ctx, n, body, kind, incoming, result.RequestID)
				refMu.Lock()
				refResults = append(refResults, res)
				refMu.Unlock()
			}(node)
		}
	}

	wg.Wait()
	result.NodeResults = append(result.NodeResults, refResults...)

	// 收集成功的 reference 输出
	var references []referenceOutput
	for _, res := range refResults {
		if res.Err == nil && res.UpstreamResult != nil {
			ref := referenceOutput{
				Target: res.TargetID,
				Model:  res.UpstreamResult.Target.Model,
				Text:   extractResponseText(res.UpstreamResult.Body),
			}
			references = append(references, ref)
		}
	}

	// 执行 aggregator
	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeType == "reduce" {
			// 构建 aggregator body
			aggBody := buildAggregatorBody(body, RouteConfig{}, references)
			res := pe.executeNodeWithBody(ctx, node, aggBody, kind, incoming, result.RequestID)
			result.NodeResults = append(result.NodeResults, res)

			if res.Err == nil && res.UpstreamResult != nil {
				result.FinalResult = res.UpstreamResult
			}
			return
		}
	}

	result.Err = fmt.Errorf("no aggregator node in MoA plan")
}

// executeMoVPlan 执行 MoV 计划
func (pe *PlanExecutor) executeMoVPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	// 根据 FlowID 选择执行策略
	switch plan.FlowID {
	case "parallel_synthesize_v1":
		pe.executeMoAPlan(ctx, plan, body, kind, incoming, result)
	case "parallel_judge_select_v1":
		pe.executeJudgeSelectPlan(ctx, plan, body, kind, incoming, result)
	case "best_of_n_self_consistency_v1":
		pe.executeBestOfNPlan(ctx, plan, body, kind, incoming, result)
	case "serial_chain_relay_v1":
		pe.executeSerialChainPlan(ctx, plan, body, kind, incoming, result)
	case "cascade_budget_v1":
		pe.executeCascadeBudgetPlan(ctx, plan, body, kind, incoming, result)
	case "verify_then_escalate_v1":
		pe.executeVerifyEscalatePlan(ctx, plan, body, kind, incoming, result)
	case "shadow_evaluation_v1":
		pe.executeShadowEvaluationPlan(ctx, plan, body, kind, incoming, result)
	default:
		// 默认按并行合成处理
		pe.executeMoAPlan(ctx, plan, body, kind, incoming, result)
	}
}

// executeJudgeSelectPlan 执行 parallel_judge_select_v1
func (pe *PlanExecutor) executeJudgeSelectPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	// 并行执行所有候选
	var wg sync.WaitGroup
	candResults := make([]NodeResult, 0)
	var candMu sync.Mutex

	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeType == "invoke" {
			wg.Add(1)
			go func(n *PlanNode) {
				defer wg.Done()
				res := pe.executeNode(ctx, n, body, kind, incoming, result.RequestID)
				candMu.Lock()
				candResults = append(candResults, res)
				candMu.Unlock()
			}(node)
		}
	}

	wg.Wait()
	result.NodeResults = append(result.NodeResults, candResults...)

	// 找到最佳候选（简单策略：第一个成功的）
	var bestResult *NodeResult
	for i := range candResults {
		if candResults[i].Err == nil && candResults[i].Status >= 200 && candResults[i].Status < 300 {
			bestResult = &candResults[i]
			break
		}
	}

	if bestResult != nil {
		result.FinalResult = bestResult.UpstreamResult
	} else {
		result.Err = fmt.Errorf("all candidates failed")
	}
}

// executeBestOfNPlan 执行 best_of_n_self_consistency_v1
func (pe *PlanExecutor) executeBestOfNPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	// 并行执行 N 个样本
	var wg sync.WaitGroup
	sampleResults := make([]NodeResult, 0)
	var sampleMu sync.Mutex

	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeType == "invoke" {
			wg.Add(1)
			go func(n *PlanNode) {
				defer wg.Done()
				// 为每个样本添加温度多样性
				sampleBody := cloneTopLevelJSONMap(body)
				if temp, ok := sampleBody["temperature"].(float64); ok && temp == 0 {
					sampleBody["temperature"] = 0.8
				}
				res := pe.executeNodeWithBody(ctx, n, sampleBody, kind, incoming, result.RequestID)
				sampleMu.Lock()
				sampleResults = append(sampleResults, res)
				sampleMu.Unlock()
			}(node)
		}
	}

	wg.Wait()
	result.NodeResults = append(result.NodeResults, sampleResults...)

	// 选择第一个成功的样本
	for i := range sampleResults {
		if sampleResults[i].Err == nil && sampleResults[i].Status >= 200 && sampleResults[i].Status < 300 {
			result.FinalResult = sampleResults[i].UpstreamResult
			return
		}
	}

	result.Err = fmt.Errorf("all samples failed")
}

// executeSerialChainPlan 执行 serial_chain_relay_v1
func (pe *PlanExecutor) executeSerialChainPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	currentBody := body

	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeType == "invoke" {
			res := pe.executeNodeWithBody(ctx, node, currentBody, kind, incoming, result.RequestID)
			result.NodeResults = append(result.NodeResults, res)

			if res.Err != nil {
				result.Err = res.Err
				return
			}

			// 将输出作为下一个阶段的输入
			if res.UpstreamResult != nil {
				currentBody = buildRelayBody(body, res.UpstreamResult)
			}

			result.FinalResult = res.UpstreamResult
		}
	}
}

// executeCascadeBudgetPlan 执行 cascade_budget_v1
func (pe *PlanExecutor) executeCascadeBudgetPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeType == "invoke" {
			res := pe.executeNode(ctx, node, body, kind, incoming, result.RequestID)
			result.NodeResults = append(result.NodeResults, res)

			if res.Err == nil && res.UpstreamResult != nil {
				// 检查是否满足质量门控
				if cascadeResultAcceptable(*res.UpstreamResult, body, RaceConfig{}) {
					result.FinalResult = res.UpstreamResult
					return
				}
			}
		}
	}

	// 所有层级都不满足，使用最后一个结果
	if len(result.NodeResults) > 0 {
		last := result.NodeResults[len(result.NodeResults)-1]
		result.FinalResult = last.UpstreamResult
	}
}

// executeVerifyEscalatePlan 执行 verify_then_escalate_v1
func (pe *PlanExecutor) executeVerifyEscalatePlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	var primaryResult *NodeResult

	for i := range plan.Nodes {
		node := &plan.Nodes[i]

		switch node.NodeType {
		case "invoke":
			if node.NodeID == "primary" {
				res := pe.executeNode(ctx, node, body, kind, incoming, result.RequestID)
				result.NodeResults = append(result.NodeResults, res)
				primaryResult = &res

				if res.Err != nil {
					result.Err = res.Err
					return
				}
			} else if node.NodeID == "escalate" {
				// 只在验证失败时执行
				res := pe.executeNode(ctx, node, body, kind, incoming, result.RequestID)
				result.NodeResults = append(result.NodeResults, res)
				result.FinalResult = res.UpstreamResult
				return
			}

		case "verify":
			if primaryResult != nil && primaryResult.UpstreamResult != nil {
				// 执行验证
				verifyBody := buildVerifyBody(body, primaryResult.UpstreamResult)
				res := pe.executeNodeWithBody(ctx, node, verifyBody, kind, incoming, result.RequestID)
				result.NodeResults = append(result.NodeResults, res)

				if res.Err == nil && res.UpstreamResult != nil {
					passed := verificationPassed(string(res.UpstreamResult.Body))
					if passed {
						result.FinalResult = primaryResult.UpstreamResult
						return
					}
				}
			}
		}
	}

	// 默认使用 primary 结果
	if primaryResult != nil {
		result.FinalResult = primaryResult.UpstreamResult
	}
}

// executeShadowEvaluationPlan 执行 shadow_evaluation_v1
func (pe *PlanExecutor) executeShadowEvaluationPlan(ctx context.Context, plan *TypedPlan, body map[string]any, kind APIKind, incoming *http.Request, result *PlanExecutionResult) {
	// 执行主调用
	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if node.NodeID == "primary" {
			res := pe.executeNode(ctx, node, body, kind, incoming, result.RequestID)
			result.NodeResults = append(result.NodeResults, res)
			result.FinalResult = res.UpstreamResult

			// 异步执行 shadow（不阻塞主响应），使用独立超时
			go func() {
				shadowCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				for j := range plan.Nodes {
					shadowNode := &plan.Nodes[j]
					if shadowNode.NodeType == "shadow" {
						pe.executeNode(shadowCtx, shadowNode, body, kind, nil, result.RequestID)
					}
				}
			}()

			return
		}
	}
}

// executeNode 执行单个节点
func (pe *PlanExecutor) executeNode(ctx context.Context, node *PlanNode, body map[string]any, kind APIKind, incoming *http.Request, requestID string) NodeResult {
	return pe.executeNodeWithBody(ctx, node, body, kind, incoming, requestID)
}

// executeNodeWithBody executes a single node, acquiring a proper Lease.
// FIX FIND-005: resolves real target/account/provider instead of empty strings.
func (pe *PlanExecutor) executeNodeWithBody(ctx context.Context, node *PlanNode, body map[string]any, kind APIKind, incoming *http.Request, requestID string) NodeResult {
	start := time.Now()
	result := NodeResult{
		NodeID:   node.NodeID,
		NodeType: node.NodeType,
		TargetID: node.TargetID,
	}

	// FIX FIND-005: resolve real account and provider from the target.
	accountID := ""
	providerID := ""
	target, targetOK := pe.server.targetByName(node.TargetID)
	if targetOK {
		accountID = target.AccountID
		providerID = target.Provider
	}

	// Acquire lease with real identifiers.
	attemptID := randomID("att_")
	workClass := WorkClass(node.WorkClass)
	if workClass == "" {
		workClass = WorkClassEssential
	}
	lease, err := pe.scheduler.AcquireLease(ctx, requestID, attemptID, node.TargetID, accountID, providerID, workClass)
	if err != nil {
		if node.WorkClass == string(WorkClassBackground) {
			result.Err = err
			result.Duration = time.Since(start)
			return result
		}
		result.Err = err
		result.Duration = time.Since(start)
		return result
	}
	defer pe.scheduler.ReleaseLease(lease)

	// Execute upstream call.
	upstreamRes := pe.server.callTargetBytes(ctx, node.TargetID, kind, body, incoming)

	result.Status = upstreamRes.Status
	result.Duration = time.Since(start)
	result.Body = upstreamRes.Body
	result.Err = upstreamRes.Err
	result.UpstreamResult = &upstreamRes

	// Record health for the real account.
	if accountID != "" {
		pe.deployment.RecordResult(accountID, upstreamRes.Err == nil && upstreamRes.Status >= 200 && upstreamRes.Status < 300, result.Duration, isRetryableStatus(upstreamRes.Status))
	}

	return result
}

// buildRelayBody 构建中继 body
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
