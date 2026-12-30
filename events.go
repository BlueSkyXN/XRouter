package main

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"
)

// EventEnvelope 是所有事件的通用信封
type EventEnvelope struct {
	Schema          string    `json:"schema"`            // "xrouter.event.v1"
	EventID         string    `json:"event_id"`          // 唯一事件 ID
	EventType       string    `json:"event_type"`        // request/decision/plan/attempt/evaluation
	Timestamp       time.Time `json:"timestamp"`         // 事件时间戳
	RequestID       string    `json:"request_id"`        // 请求级关联 ID
	RuntimeRevision string    `json:"runtime_revision"`  // 运行时配置版本
	AccessProfileID string    `json:"access_profile_id"` // 访问配置 ID（可选）
}

// RequestEvent 记录一次 Northbound 请求的生命周期
type RequestEvent struct {
	EventEnvelope
	Phase          string        `json:"phase"`            // "started" | "completed" | "failed"
	RouteID        string        `json:"route_id"`         // 匹配的 Route ID
	ModelID        string        `json:"model_id"`         // 客户端请求的 model ID
	FinalTarget    string        `json:"final_target"`     // 最终选择的 target
	FinalStatus    int           `json:"final_status"`     // HTTP 状态码
	RequestTotalMS int64         `json:"request_total_ms"` // 请求总耗时
	QueueWaitMS    int64         `json:"queue_wait_ms"`    // 队列等待时间
	Usage          *UsageSummary `json:"usage,omitempty"`  // 聚合 usage
	Error          *TypedError   `json:"error,omitempty"`  // 错误信息
}

// DecisionEvent 记录路由决策过程
type DecisionEvent struct {
	EventEnvelope
	RouteID         string              `json:"route_id"`
	ModelID         string              `json:"model_id"`
	MatchReason     string              `json:"match_reason"`     // 为什么匹配这个 Route
	CandidatesIn    []string            `json:"candidates_in"`    // 输入的候选列表
	CandidatesOut   []string            `json:"candidates_out"`   // 输出的候选列表（排序后）
	FilteredOut     []FilteredCandidate `json:"filtered_out"`     // 被过滤掉的候选
	SelectedTarget  string              `json:"selected_target"`  // 最终选择的 target
	SelectionReason string              `json:"selection_reason"` // 选择原因
	Complexity      float64             `json:"complexity"`       // 请求复杂度
	JudgeEnabled    bool                `json:"judge_enabled"`    // 是否启用 Judge
}

// FilteredCandidate 记录被过滤掉的候选及原因
type FilteredCandidate struct {
	Target string `json:"target"`
	Reason string `json:"reason"`
}

// PlanEvent 记录执行计划
type PlanEvent struct {
	EventEnvelope
	PlanID        string   `json:"plan_id"`
	RouteID       string   `json:"route_id"`
	FlowID        string   `json:"flow_id"`        // MoV Flow ID
	PlanVariant   string   `json:"plan_variant"`   // full/reduced/single_strong/single_fast
	MaxCalls      int      `json:"max_calls"`      // 静态上界：最大调用数
	MaxParallel   int      `json:"max_parallel"`   // 静态上界：最大并行数
	EstimatedCost float64  `json:"estimated_cost"` // 预估成本
	Degraded      bool     `json:"degraded"`       // 是否降级
	DegradeReason string   `json:"degrade_reason"` // 降级原因
	Nodes         []string `json:"nodes"`          // Plan 节点列表
}

// AttemptEvent 记录每一次上游调用
type AttemptEvent struct {
	EventEnvelope
	AttemptID    string        `json:"attempt_id"`
	AttemptIndex int           `json:"attempt_index"`
	PlanID       string        `json:"plan_id"`
	NodeID       string        `json:"node_id"`
	WorkClass    string        `json:"work_class"`   // essential/enhancement/background
	AttemptType  string        `json:"attempt_type"` // primary/fallback/judge/reference/reducer/race/shadow/listener/probe
	TargetID     string        `json:"target_id"`
	ModelID      string        `json:"model_id"`
	AccountID    string        `json:"account_id"`
	ProviderID   string        `json:"provider_id"`
	Protocol     string        `json:"protocol"` // chat/responses
	Phase        string        `json:"phase"`    // started/completed/failed
	Status       int           `json:"status"`   // HTTP 状态码
	Duration     time.Duration `json:"duration"`
	TTFBMS       int64         `json:"ttfb_ms"`         // 首字节时间
	UpstreamMS   int64         `json:"upstream_ms"`     // 上游耗时
	Usage        *UsageDetail  `json:"usage,omitempty"` // 单次调用 usage
	Error        *TypedError   `json:"error,omitempty"` // 错误信息
}

// EvaluationEvent 记录评估结果
type EvaluationEvent struct {
	EventEnvelope
	EvaluationType string         `json:"evaluation_type"` // shadow/judge_select/verifier/guard/offline
	PlanID         string         `json:"plan_id"`
	TargetID       string         `json:"target_id"`
	Score          float64        `json:"score"`
	Passed         *bool          `json:"passed,omitempty"`
	Reason         string         `json:"reason"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

// UsageSummary 请求级聚合 usage
type UsageSummary struct {
	InputTokens       int     `json:"input_tokens"`
	OutputTokens      int     `json:"output_tokens"`
	CachedInputTokens int     `json:"cached_input_tokens"`
	ReasoningTokens   int     `json:"reasoning_tokens"`
	TotalTokens       int     `json:"total_tokens"`
	EstimatedCost     float64 `json:"estimated_cost"`
	ReportedCost      float64 `json:"reported_cost,omitempty"`
	UsageSource       string  `json:"usage_source"` // upstream/reconstructed/unknown
}

// UsageDetail 单次调用 usage
type UsageDetail struct {
	InputTokens       int    `json:"input_tokens"`
	OutputTokens      int    `json:"output_tokens"`
	CachedInputTokens int    `json:"cached_input_tokens"`
	ReasoningTokens   int    `json:"reasoning_tokens"`
	TotalTokens       int    `json:"total_tokens"`
	UsageSource       string `json:"usage_source"` // upstream/reconstructed/unknown
}

// TypedError 类型化错误
type TypedError struct {
	Code    string `json:"code"`    // 错误代码
	Message string `json:"message"` // 错误消息
	Type    string `json:"type"`    // 错误类型：upstream/timeout/rate_limit/auth/validation/internal
	Retry   bool   `json:"retry"`   // 是否可重试
}

// EventSink 是事件输出的抽象接口
type EventSink interface {
	// Emit 发送事件到 sink
	Emit(event any)
	// Close 关闭 sink
	Close() error
}

// NoopSink 是一个不做任何事情的 sink（默认）
type NoopSink struct{}

func (s *NoopSink) Emit(event any) {}
func (s *NoopSink) Close() error   { return nil }

// RecordingSink 记录所有事件到内存（用于测试和调试）
type RecordingSink struct {
	mu     sync.Mutex
	Events []any
}

func NewRecordingSink() *RecordingSink {
	return &RecordingSink{Events: make([]any, 0)}
}

func (s *RecordingSink) Emit(event any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Events = append(s.Events, event)
}

func (s *RecordingSink) Close() error {
	return nil
}

// BoundedRecordingSink is a capacity-limited sink that drops events when full.
// FIX GOAL-005: bounded buffer with drop metric; sink failure does not block responses.
type BoundedRecordingSink struct {
	mu       sync.Mutex
	events   []any
	capacity int
	dropped  int64
}

// NewBoundedRecordingSink creates a bounded sink with the given capacity.
func NewBoundedRecordingSink(capacity int) *BoundedRecordingSink {
	if capacity <= 0 {
		capacity = 4096
	}
	return &BoundedRecordingSink{
		events:   make([]any, 0, capacity),
		capacity: capacity,
	}
}

// Emit sends an event to the bounded sink. If full, the event is dropped.
func (s *BoundedRecordingSink) Emit(event any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) >= s.capacity {
		s.dropped++
		return
	}
	s.events = append(s.events, event)
}

// Dropped returns the count of dropped events.
func (s *BoundedRecordingSink) Dropped() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// Events returns a copy of the recorded events.
func (s *BoundedRecordingSink) Events() []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]any, len(s.events))
	copy(out, s.events)
	return out
}

func (s *BoundedRecordingSink) Close() error {
	return nil
}

// NewEventEnvelope 创建事件信封
func NewEventEnvelope(eventType, requestID string) EventEnvelope {
	return EventEnvelope{
		Schema:    "xrouter.event.v1",
		EventID:   randomID("evt_"),
		EventType: eventType,
		Timestamp: time.Now(),
		RequestID: requestID,
	}
}

// NewRequestEvent 创建请求事件
func NewRequestEvent(requestID, phase, routeID, modelID string) *RequestEvent {
	return &RequestEvent{
		EventEnvelope: NewEventEnvelope("request", requestID),
		Phase:         phase,
		RouteID:       routeID,
		ModelID:       modelID,
	}
}

// NewDecisionEvent 创建决策事件
func NewDecisionEvent(requestID, routeID, modelID string) *DecisionEvent {
	return &DecisionEvent{
		EventEnvelope: NewEventEnvelope("decision", requestID),
		RouteID:       routeID,
		ModelID:       modelID,
	}
}

// NewPlanEvent 创建计划事件
func NewPlanEvent(requestID, planID, routeID string) *PlanEvent {
	return &PlanEvent{
		EventEnvelope: NewEventEnvelope("plan", requestID),
		PlanID:        planID,
		RouteID:       routeID,
	}
}

// NewAttemptEvent 创建尝试事件
func NewAttemptEvent(requestID, attemptID, attemptType, targetID string) *AttemptEvent {
	return &AttemptEvent{
		EventEnvelope: NewEventEnvelope("attempt", requestID),
		AttemptID:     attemptID,
		AttemptType:   attemptType,
		TargetID:      targetID,
	}
}

// NewEvaluationEvent 创建评估事件
func NewEvaluationEvent(requestID, evalType, targetID string) *EvaluationEvent {
	return &EvaluationEvent{
		EventEnvelope:  NewEventEnvelope("evaluation", requestID),
		EvaluationType: evalType,
		TargetID:       targetID,
	}
}

// requestIDCtxKey is the context key for injected request IDs.
type requestIDCtxKey struct{}

// 节点身份从调用点传到租约边界。同一 Target 可在多个节点出现，不能反推步骤。
type flowTraceKey struct{}
type flowTrace struct {
	planID, nodeID, role string
	plan                 *TypedPlan
	observeActor         bool
}

func requestTrace(r *http.Request) flowTrace {
	if r == nil {
		return flowTrace{}
	}
	trace, _ := r.Context().Value(flowTraceKey{}).(flowTrace)
	return trace
}

// 最终汇总等步骤复用 Direct 子计划执行 fallback，保持外层计划的身份和事件。
func (s *Server) bindExecutionPlan(r *http.Request, plan *TypedPlan) *http.Request {
	trace := requestTrace(r)
	if trace.planID != "" {
		plan.PlanID = trace.planID
	}
	if trace.plan != nil {
		return r
	}
	s.emitEvent(s.planner.buildPlanEvent(PlanRequest{RequestID: requestIDFromContext(r)}, plan))
	if r == nil {
		return nil
	}
	trace.planID, trace.plan = plan.PlanID, plan
	return r.WithContext(context.WithValue(r.Context(), flowTraceKey{}, trace))
}

func withExecutionNode(r *http.Request, node PlanNode) *http.Request {
	trace := requestTrace(r)
	if node.NodeID == "primary" {
		if trace.nodeID != "" {
			return r
		}
		return withFlowNode(r, node.NodeID, "primary")
	}
	if trace.plan != nil && trace.nodeID != "" {
		// 外层 fallback 已按目标去重，编号可因去掉与主目标重复的项而不连续。
		for _, outer := range trace.plan.Nodes {
			if outer.NodeType == "fallback" && outer.TargetID == node.TargetID {
				return withFlowNode(r, outer.NodeID, "fallback")
			}
		}
	}
	return withFlowNode(r, node.NodeID, node.NodeType)
}

func withFlowNode(r *http.Request, nodeID, role string) *http.Request {
	trace := requestTrace(r)
	if trace.planID == "" {
		return r
	}
	trace.nodeID, trace.role = nodeID, role
	return r.WithContext(context.WithValue(r.Context(), flowTraceKey{}, trace))
}

// withRequestID returns a copy of r with requestID stored in its context.
func withRequestID(r *http.Request, requestID string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), requestIDCtxKey{}, requestID))
}

// requestIDFromContext 从 request context 中提取 request_id，不存在时返回空字符串。
func requestIDFromContext(r *http.Request) string {
	if r == nil {
		return ""
	}
	id, _ := r.Context().Value(requestIDCtxKey{}).(string)
	return id
}

// requestIDFromRequest 从请求中提取或生成 request_id
func requestIDFromRequest(r *http.Request) string {
	// 优先从 context 读取（由 handler 入口注入）
	if id, ok := r.Context().Value(requestIDCtxKey{}).(string); ok && id != "" {
		return id
	}
	// 其次使用客户端提供的 request_id
	if id := r.Header.Get("x-request-id"); id != "" {
		return strings.TrimSpace(id)
	}
	if id := r.Header.Get("x-xrouter-request-id"); id != "" {
		return strings.TrimSpace(id)
	}
	// 生成新的 request_id
	return randomID("req_")
}
