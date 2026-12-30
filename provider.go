package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	internalReasoningEffortKey = "_xrouter_internal_reasoning_effort"
	internalProviderAPIKeysKey = "_xrouter_internal_provider_api_keys"
)

// 派生请求只继承入口解析后的凭据，不复制路由控制字段或把凭据放进 prompt。
func inheritProviderAPIKeys(derived, original map[string]any) map[string]any {
	if keys, ok := original[internalProviderAPIKeysKey]; ok {
		derived[internalProviderAPIKeysKey] = keys
	}
	return derived
}

func (s *Server) targetByName(name string) (ResolvedTarget, bool) {
	if s.allowedTargets != nil && !s.allowedTargets[name] {
		return ResolvedTarget{}, false
	}
	if t, ok := s.configuredTargetByName(name); ok {
		return t, true
	}
	if _, configured := s.cfg.Targets[name]; configured {
		return ResolvedTarget{}, false
	}
	switch normalizeUnknownModelPolicy(s.cfg.Routing.UnknownModelPolicy) {
	case "passthrough_openrouter":
		return s.passthroughTarget(name, "openrouter")
	case "passthrough_openai":
		return s.passthroughTarget(name, "openai")
	default:
		return ResolvedTarget{}, false
	}
}

func (s *Server) configuredTargetByName(name string) (ResolvedTarget, bool) {
	if t, ok := s.cfg.Runtime.Targets[name]; ok {
		return t, true
	}
	return ResolvedTarget{}, false
}

func (s *Server) passthroughTarget(model, providerName string) (ResolvedTarget, bool) {
	model = strings.TrimSpace(model)
	providerName = strings.TrimSpace(strings.ToLower(providerName))
	if model == "" || providerName == "" {
		return ResolvedTarget{}, false
	}
	// 检查 provider 是否存在
	if _, ok := s.cfg.Providers[providerName]; !ok {
		return ResolvedTarget{}, false
	}
	// 从 Runtime.ByProvider 选最高优先级账号
	accounts, ok := s.cfg.Runtime.ByProvider[providerName]
	if !ok || len(accounts) == 0 {
		return ResolvedTarget{}, false
	}
	accountID := accounts[0] // 已按 priority 降序排序
	// 验证 endpoint 存在
	if _, ok := s.cfg.Runtime.Endpoints[accountID]; !ok {
		return ResolvedTarget{}, false
	}
	caps := CapabilityConfig{Chat: true, Tools: true, Vision: true, JSON: true, Responses: providerName == "openai"}
	return ResolvedTarget{
		Name:              model,
		Provider:          providerName,
		Model:             model,
		AccountID:         accountID,
		ModelID:           model,
		Protocol:          "",
		Quality:           0.5,
		Reliability:       0.95,
		LatencyMS:         1500,
		CacheSupportScore: 0.5,
		Capabilities:      caps,
	}, true
}

func (s *Server) endpointForTarget(target ResolvedTarget) (ResolvedEndpoint, bool) {
	e, ok := s.cfg.Runtime.Endpoints[target.AccountID]
	return e, ok
}

func endpointSupportsKind(endpoint ResolvedEndpoint, kind APIKind) bool {
	for _, s := range endpoint.Supports {
		if strings.EqualFold(s, string(kind)) {
			return true
		}
	}
	return false
}

func upstreamURL(endpoint ResolvedEndpoint, kind APIKind) (string, error) {
	base := strings.TrimRight(endpoint.BaseURL, "/")
	if base == "" {
		return "", fmt.Errorf("endpoint base_url is empty")
	}
	if _, err := url.Parse(base); err != nil {
		return "", fmt.Errorf("invalid endpoint base_url %q: %w", base, err)
	}
	switch kind {
	case APIChat:
		return base + "/chat/completions", nil
	case APIResponses:
		return base + "/responses", nil
	default:
		return "", fmt.Errorf("unsupported API kind %q", kind)
	}
}

type scheduleCtxKey struct{}

func scheduleID(ctx context.Context) string { id, _ := ctx.Value(scheduleCtxKey{}).(string); return id }

// One scheduling boundary protects every HTTP attempt, including streaming.
func (s *Server) acquireTargetLease(ctx context.Context, targetName string, kind APIKind, body map[string]any, class WorkClass) (*Lease, ResolvedTarget, error) {
	return s.acquireTargetLeaseMode(ctx, targetName, kind, body, class, true)
}

func (s *Server) acquireTargetLeaseMode(ctx context.Context, targetName string, kind APIKind, body map[string]any, class WorkClass, wait bool) (*Lease, ResolvedTarget, error) {
	target, ok := s.targetByName(targetName)
	if !ok {
		return nil, target, fmt.Errorf("unknown or disabled target %q", targetName)
	}
	endpoint, ok := s.endpointForTarget(target)
	if !ok || !targetSupportsKind(target, endpoint, kind) {
		return nil, target, fmt.Errorf("target %q does not support %s", targetName, kind)
	}
	if s.scheduler == nil {
		return nil, target, fmt.Errorf("upstream scheduler is not initialized")
	}
	if class == "" {
		class = WorkClassEssential
	}
	probeAccount := ""
	probeHeld := false
	if s.deployment != nil {
		s.deployment.mu.RLock()
		h := s.deployment.health[target.AccountID]
		s.deployment.mu.RUnlock()
		// 半开单探针：冷却结束后的可用由这里原子裁决，只放行一个真实 HTTP 探测。
		// held=false 表示账号健康、没有占用探针；此时绝不能调用 ReleaseProbe，
		// 否则并发下会误清另一个请求持有的探针。
		if h != nil {
			allowed, held := h.BeginAttempt()
			if !allowed {
				return nil, target, fmt.Errorf("account temporarily unavailable")
			}
			probeAccount, probeHeld = target.AccountID, held
		}
	}
	// BeginAttempt 之后的所有本地拒绝都必须归还探针，否则半开账号被永久占用。
	fail := func(err error) (*Lease, ResolvedTarget, error) {
		if probeHeld {
			s.releaseAccountProbe(probeAccount)
		}
		return nil, target, err
	}
	reservation, err := s.reservationForAttempt(ctx, target, endpoint, kind, body, class)
	if err != nil {
		return fail(err)
	}
	lease, err := s.scheduler.acquireLease(ctx, scheduleID(ctx), randomID("att_"), targetName, target.AccountID, target.Provider, class, reservation, wait)
	if err != nil {
		return fail(err)
	}
	lease.heldProbe = probeHeld
	return lease, target, nil
}

// 探测前估算答题费用和实际派发共用同一份目标参数、价率与输出上限。
func (s *Server) reservationForAttempt(ctx context.Context, target ResolvedTarget, endpoint ResolvedEndpoint, kind APIKind, body map[string]any, class WorkClass) (attemptReservation, error) {
	prepared := prepareAttemptBody(ctx, body, target, endpoint, kind, class)
	payload, err := json.Marshal(prepared)
	if err != nil {
		return attemptReservation{}, err
	}
	tpm := s.cfg.Accounts[target.AccountID].TPM
	capped := s.scheduler.HasCostCap(scheduleID(ctx))
	output, err := attemptOutputBound(target, kind, prepared, tpm > 0)
	if err != nil && (capped || tpm > 0) {
		return attemptReservation{}, err
	}
	var reservation attemptReservation
	if tpm > 0 {
		// UTF-8 bytes conservatively bound ordinary tokenizer input length.
		if output > tpm || len(payload) > tpm-output {
			return attemptReservation{}, ErrRateLimit
		}
		reservation.tokens = len(payload) + output
	}
	milli, known := estimateAttemptCostMilli(target, int64(len(payload)), int64(output))
	currency := firstNonEmpty(target.Pricing.Currency, "USD")
	if s.access != nil {
		route := s.cfg.Routes[s.cfg.Services[s.access.ServiceID].Route]
		if normalizeRouteKind(firstNonEmpty(route.Kind, route.Type)) == "auto" && currency != s.cfg.Runtime.Routing.profile(route).Currency {
			known = false
		}
	}
	if known && err == nil {
		reservation.costMilli, reservation.currency = milli, currency
	} else if capped {
		return attemptReservation{}, errors.New("upstream pricing is unknown or in a mismatched currency under a request cost cap")
	}
	return reservation, nil
}

// releaseAccountProbe 释放本请求占用的半开探针；未派发的探针必须归还，
// 否则账号会卡在 probeHeld 状态直到重启。调用方必须确认本请求确实持有探针
// （Lease.heldProbe），不能按账号无条件释放——probeHeld 是共享单标记。
func (s *Server) releaseAccountProbe(accountID string) {
	if s.deployment == nil || accountID == "" {
		return
	}
	s.deployment.mu.RLock()
	h := s.deployment.health[accountID]
	s.deployment.mu.RUnlock()
	if h != nil {
		h.ReleaseProbe()
	}
}

func (s *Server) finishTargetLease(ctx context.Context, lease *Lease, res UpstreamResult) {
	defer s.scheduler.ReleaseLease(lease)
	if res.Err == nil {
		total, input, output := openAIReportedUsage(res.Body)
		if total != nil && *total <= math.MaxInt {
			s.scheduler.SettleTokens(lease, int(*total))
		}
		if lease.reservedCostMilli > 0 && input != nil && output != nil {
			if target, ok := s.targetByName(lease.TargetID); ok {
				if actual, known := settleAttemptCostMilli(target, *input, *output); known {
					s.scheduler.SettleCost(lease.RequestID, lease.reservedCostMilli, actual)
					lease.reservedCostMilli = 0
				}
			}
		}
	}
	// A client cancellation is not evidence that an account is unhealthy.
	if s.deployment != nil {
		s.deployment.mu.RLock()
		h := s.deployment.health[lease.AccountID]
		s.deployment.mu.RUnlock()
		if h != nil {
			if shouldRecordUpstreamHealth(ctx, res) {
				success := res.Err == nil && res.Status >= 200 && res.Status < 300
				var retryAfter time.Duration
				if !success {
					retryAfter = retryAfterDuration(res.Headers, time.Now())
				}
				s.deployment.RecordResult(lease.AccountID, success, res.Duration, res.Err != nil || retryableStatus(res.Status), retryAfter)
			} else if lease.heldProbe {
				// 取消/本地拒绝：只由探针持有者释放，不惩罚账号。
				h.ReleaseProbe()
			}
		}
	}
}

func shouldRecordUpstreamHealth(ctx context.Context, res UpstreamResult) bool {
	if !res.UpstreamAttempted || errors.Is(res.Err, ErrIntermediateSpace) || errors.Is(res.Err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	// 普通客户端/配置 4xx 不作为上游可靠性样本。
	return res.Err != nil || (res.Status >= 200 && res.Status < 300) || retryableStatus(res.Status)
}
func (s *Server) callTargetWithLease(ctx context.Context, targetName string, kind APIKind, body map[string]any, incoming *http.Request, class WorkClass) UpstreamResult {
	if trace := requestTrace(incoming); trace.role == "reference" || trace.role == "sample" {
		ctx = context.WithValue(ctx, flowTraceKey{}, trace)
	}
	lease, target, err := s.acquireTargetLease(ctx, targetName, kind, body, class)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Err: err}
	}
	return s.callLeasedTarget(ctx, lease, target, kind, body, incoming)
}

// 与固定 Target、动态部署选择共用已获租约后的日志和 HTTP 边界。
func (s *Server) callLeasedTarget(ctx context.Context, lease *Lease, target ResolvedTarget, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
	targetName := lease.TargetID
	s.metrics.prepareTargetStats(targetName)
	if err := s.beginJournal(lease, incoming); err != nil {
		s.scheduler.ReleaseLease(lease)
		if lease.heldProbe {
			s.releaseAccountProbe(lease.AccountID)
		}
		return UpstreamResult{TargetName: targetName, Target: target, Err: err}
	}
	res := s.callTargetBytesUnleased(ctx, lease, kind, body, incoming)
	res.attemptID = lease.AttemptID
	s.finishTargetLease(ctx, lease, res)
	if s.journal != nil {
		if err := s.journal.Finish(lease.AttemptID, res); err != nil {
			res.Err = fmt.Errorf("call journal finalization failed: %w", err)
		}
	}
	s.emitLeaseAttempt(incoming, lease, kind, res)
	return res
}

// 限制单次读取并保留一个探测 EOF 的字节。等待上游时不持锁，读到数据后
// 必须在交给缓冲区前原子扣减，防止并发分支重复使用同一份剩余额度。
type attemptBodyReader struct {
	src       io.Reader
	scheduler *UpstreamScheduler
	lease     *Lease
}

func (r attemptBodyReader) Read(p []byte) (int, error) {
	remaining := r.scheduler.RemainingIntermediateBytes(r.lease)
	if remaining < int64(len(p)) {
		p = p[:remaining+1]
	}
	n, err := r.src.Read(p)
	if !r.scheduler.ReserveAttemptBytes(r.lease, int64(n)) {
		return 0, ErrIntermediateSpace
	}
	return n, err
}

func (s *Server) readAttemptBody(src io.Reader, lease *Lease) ([]byte, error) {
	data, err := readLimitedResponseBody(attemptBodyReader{src, s.scheduler, lease}, s.cfg.Server.MaxUpstreamBodyBytes)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// Compatibility entry point for unit callers; still protected by the scheduler.
func (s *Server) callTargetBytes(ctx context.Context, target string, kind APIKind, body map[string]any, r *http.Request) UpstreamResult {
	return s.callTargetWithLease(ctx, target, kind, body, r, WorkClassEssential)
}

func (s *Server) callTargetBytesUnleased(ctx context.Context, lease *Lease, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
	targetName := lease.TargetID
	start := time.Now()

	target, ok := s.targetByName(targetName)
	if !ok {
		return UpstreamResult{TargetName: targetName, Status: 0, Duration: time.Since(start), Err: fmt.Errorf("unknown target %q", targetName)}
	}
	endpoint, ok := s.endpointForTarget(target)
	if !ok {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: fmt.Errorf("unknown endpoint for account %q", target.AccountID)}
	}
	if !targetSupportsKind(target, endpoint, kind) {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: fmt.Errorf("provider %q does not support %s", target.Provider, kind)}
	}
	url, err := upstreamURL(endpoint, kind)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err}
	}
	upBody := prepareAttemptBody(ctx, body, target, endpoint, kind, lease.WorkClass)
	payload, err := json.Marshal(upBody)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err}
	}
	applyProviderHeaders(req, endpoint, target, incoming, body, s.cfg.RequestOverrides.Enabled && s.cfg.RequestOverrides.AllowProviderKeyOverride)
	resp, err := s.client.Do(req)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err, UpstreamAttempted: true}
	}
	defer resp.Body.Close()
	data, readErr := s.readAttemptBody(resp.Body, lease)
	if readErr != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Headers: flattenHeaders(resp.Header), Duration: time.Since(start), Err: readErr, UpstreamAttempted: true}
	}
	responseStatus := ""
	if kind == APIResponses {
		responseStatus = observedResponseStatus(data)
	}
	return UpstreamResult{TargetName: targetName, Target: target, Status: resp.StatusCode, ResponseStatus: responseStatus, Headers: flattenHeaders(resp.Header), Body: data, Duration: time.Since(start), UpstreamAttempted: true}
}

// Emit one terminal event for the same attempt ID tracked by its lease.
func (s *Server) emitLeaseAttempt(r *http.Request, lease *Lease, kind APIKind, res UpstreamResult) {
	id := requestIDFromContext(r)
	if id == "" || lease == nil {
		return
	}
	evt := NewAttemptEvent(id, lease.AttemptID, "upstream", lease.TargetID)
	if trace := requestTrace(r); trace.planID != "" {
		evt.PlanID, evt.NodeID = trace.planID, trace.nodeID
		if trace.role != "" {
			evt.AttemptType = trace.role
		}
	}
	evt.TTFBMS = res.TTFT.Milliseconds()
	evt.ModelID = res.Target.ModelID
	evt.AccountID = lease.AccountID
	evt.ProviderID = lease.ProviderID
	evt.Protocol = string(kind)
	evt.WorkClass = string(lease.WorkClass)
	evt.Status = res.Status
	evt.Duration = res.Duration
	evt.UpstreamMS = res.Duration.Milliseconds()
	evt.Phase = "completed"
	if res.Err != nil || res.Status < 200 || res.Status >= 300 {
		evt.Phase = "failed"
		evt.Error = &TypedError{Code: "upstream_error", Message: "upstream attempt failed", Type: "upstream", Retry: res.Err != nil || retryableStatus(res.Status)}
		if errors.Is(res.Err, ErrIntermediateSpace) {
			evt.Error = &TypedError{Code: "intermediate_space_exhausted", Message: ErrIntermediateSpace.Error(), Type: "budget"}
		}
	}
	s.emitEvent(evt)
}

func (s *Server) streamTarget(ctx context.Context, w http.ResponseWriter, targetName string, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
	lease, target, err := s.acquireTargetLease(ctx, targetName, kind, body, WorkClassEssential)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Err: err}
	}
	return s.streamLeasedTarget(ctx, w, lease, target, kind, body, incoming)
}

func (s *Server) streamLeasedTarget(ctx context.Context, w http.ResponseWriter, lease *Lease, target ResolvedTarget, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
	return s.streamLeasedWithGate(ctx, w, lease, target, kind, body, incoming, nil)
}

// gate 只用于显式流式 Flow。HTTP 成功且首个协议事件通过 Guard 后才竞争写权。
func (s *Server) streamLeasedWithGate(ctx context.Context, w http.ResponseWriter, lease *Lease, target ResolvedTarget, kind APIKind, body map[string]any, incoming *http.Request, gate func() error) UpstreamResult {
	targetName := lease.TargetID
	s.metrics.prepareTargetStats(targetName)
	if err := s.beginJournal(lease, incoming); err != nil {
		s.scheduler.ReleaseLease(lease)
		if lease.heldProbe {
			s.releaseAccountProbe(lease.AccountID)
		}
		return UpstreamResult{TargetName: targetName, Target: target, Err: err}
	}
	res := s.streamTargetUnleased(ctx, w, lease, kind, body, incoming, gate)
	res.attemptID = lease.AttemptID
	s.finishTargetLease(ctx, lease, res)
	if s.journal != nil {
		if err := s.journal.Finish(lease.AttemptID, res); err != nil {
			res.Err = fmt.Errorf("call journal finalization failed: %w", err)
		}
	}
	s.emitLeaseAttempt(incoming, lease, kind, res)
	return res
}
func (s *Server) streamTargetUnleased(ctx context.Context, w http.ResponseWriter, lease *Lease, kind APIKind, body map[string]any, incoming *http.Request, gate func() error) UpstreamResult {
	targetName := lease.TargetID
	start := time.Now()
	target, ok := s.targetByName(targetName)
	if !ok {
		return UpstreamResult{TargetName: targetName, Status: 0, Duration: time.Since(start), Err: fmt.Errorf("unknown target %q", targetName)}
	}
	endpoint, ok := s.endpointForTarget(target)
	if !ok {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: fmt.Errorf("unknown endpoint for account %q", target.AccountID)}
	}
	if !targetSupportsKind(target, endpoint, kind) {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: fmt.Errorf("provider %q does not support %s", target.Provider, kind)}
	}
	url, err := upstreamURL(endpoint, kind)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err}
	}
	upBody := linkedExtensions().Provider.Prepare(body, target, endpoint, kind)
	payload, err := json.Marshal(upBody)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err}
	}
	applyProviderHeaders(req, endpoint, target, incoming, body, s.cfg.RequestOverrides.Enabled && s.cfg.RequestOverrides.AllowProviderKeyOverride)
	resp, err := s.streamClient.Do(req)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Duration: time.Since(start), Err: err, UpstreamAttempted: true}
	}
	defer resp.Body.Close()
	if retryableStatus(resp.StatusCode) || (gate != nil && (resp.StatusCode < 200 || resp.StatusCode >= 300)) {
		data, readErr := s.readAttemptBody(resp.Body, lease)
		return UpstreamResult{TargetName: targetName, Target: target, Status: resp.StatusCode, Headers: flattenHeaders(resp.Header), Body: data, Duration: time.Since(start), Err: readErr, UpstreamAttempted: true}
	}
	capture := linkedExtensions().Provider.Capture(start)
	if requestTrace(incoming).observeActor {
		capture.observer = &actorExcerpt{}
	}
	reader := io.TeeReader(resp.Body, capture)
	result := UpstreamResult{TargetName: targetName, Target: target, Status: resp.StatusCode, Headers: flattenHeaders(resp.Header), UpstreamAttempted: true}
	finishCapture := func() UpstreamResult {
		res := capture.result(result, kind)
		// 已提交的流只对保留的用量片段记账，不能因空间耗尽中断转发或丢失用量。
		s.scheduler.ReserveAttemptBytes(lease, int64(len(res.Body)))
		return res
	}
	if gate != nil {
		mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if mediaType != "text/event-stream" {
			result.Err = errFirstStreamEvent
		} else {
			reader, result.Err = firstStreamEvent(reader, kind, min(int64(maxFirstStreamEvent), s.cfg.Server.MaxUpstreamBodyBytes))
		}
		if result.Err == nil {
			result.Err = gate()
		}
		if result.Err != nil {
			return finishCapture()
		}
	}
	copyResponseHeaders(w, resp.Header)
	w.Header().Set("x-xrouter-target", targetName)
	w.Header().Set("x-xrouter-upstream-model", target.Model)
	w.WriteHeader(resp.StatusCode)
	writer := io.Writer(w)
	if f, ok := w.(http.Flusher); ok {
		writer = flushWriter{w: w, f: f}
	}
	result.Wrote = true
	_, result.Err = io.Copy(writer, reader)
	return finishCapture()
}

// 成本预留与真实派发必须使用同一份处理规则。合并目标默认参数之后再剥离
// 旁路工具，防止 extra_body 把工具权限或上游会话带回 Observer。
func prepareAttemptBody(ctx context.Context, body map[string]any, target ResolvedTarget, endpoint ResolvedEndpoint, kind APIKind, class WorkClass) map[string]any {
	up := linkedExtensions().Provider.Prepare(body, target, endpoint, kind)
	trace, _ := ctx.Value(flowTraceKey{}).(flowTrace)
	if class == WorkClassBackground || trace.role == "reference" || trace.role == "sample" {
		stripSideEffects(up)
		up["stream"] = false
		if kind == APIResponses {
			up["store"] = false
		}
	}
	return up
}

func prepareBodyForTarget(body map[string]any, target ResolvedTarget, endpoint ResolvedEndpoint, kind APIKind) map[string]any {
	up := cloneTopLevelJSONMap(body)
	translateInternalReasoning := boolFromAny(up[internalReasoningEffortKey])
	delete(up, internalReasoningEffortKey)
	delete(up, internalProviderAPIKeysKey)
	delete(up, "xrouter")
	for k, v := range target.ExtraBody {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if _, exists := up[k]; exists {
			continue
		}
		up[k] = v
	}
	up["model"] = target.Model
	// Avoid leaking OpenRouter-only extensions to non-OpenRouter providers.
	if target.Provider != "openrouter" {
		delete(up, "session_id")
		delete(up, "plugins")
		delete(up, "provider")
		delete(up, "models")
	}
	if kind == APIChat {
		// Chat endpoint does not understand Responses-only fields.
		delete(up, "instructions")
		delete(up, "input")
		delete(up, "previous_response_id")
		delete(up, "max_output_tokens")
	}
	translateBodyForProvider(up, target, translateInternalReasoning)
	return up
}

func translateBodyForProvider(body map[string]any, target ResolvedTarget, translateInternalReasoning bool) {
	if target.Provider != "openai" || !translateInternalReasoning {
		return
	}
	reasoning, ok := body["reasoning"].(map[string]any)
	if !ok {
		return
	}
	if effort := strings.TrimSpace(stringFromAny(reasoning["effort"])); effort != "" {
		body["reasoning_effort"] = effort
	}
	delete(body, "reasoning")
}

// errResponseBodyLimit 标记响应体超过读取上界；全局 max_upstream_body_bytes
// 与请求级中间空间预算都会走到这里，由调用方决定如何归类。
var errResponseBodyLimit = errors.New("response body limit exceeded")

func readLimitedResponseBody(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return io.ReadAll(r)
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return data, fmt.Errorf("read upstream response: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: upstream response of %d bytes", errResponseBodyLimit, len(data))
	}
	return data, nil
}

type flushWriter struct {
	w io.Writer
	f http.Flusher
}

func (fw flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if fw.f != nil {
		fw.f.Flush()
	}
	return n, err
}

func applyProviderHeaders(req *http.Request, endpoint ResolvedEndpoint, target ResolvedTarget, incoming *http.Request, body map[string]any, allowKeyOverride bool) {
	req.Header.Set("Content-Type", "application/json")
	key := strings.TrimSpace(endpoint.APIKey)
	if allowKeyOverride {
		if override := providerAPIKeyOverride(incoming, body, target.Provider); override != "" {
			key = override
		}
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range endpoint.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	if target.Provider == "openrouter" && incoming != nil {
		if s := strings.TrimSpace(incoming.Header.Get("x-session-id")); s != "" {
			req.Header.Set("x-session-id", s)
		}
	}
}

func flattenHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for k, vals := range h {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out
}

func copyResponseHeaders(w http.ResponseWriter, h http.Header) {
	for k, vals := range h {
		if isHopByHopHeader(k) {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
}

func providerAPIKeyOverride(incoming *http.Request, body map[string]any, providerName string) string {
	providerName = strings.ToLower(strings.TrimSpace(providerName))
	if incoming != nil {
		for _, h := range []string{
			"x-xrouter-provider-key-" + providerName,
			"x-xrouter-provider-api-key-" + providerName,
			"x-xrouter-provider-key",
		} {
			if s := strings.TrimSpace(incoming.Header.Get(h)); s != "" {
				return s
			}
		}
	}
	x := requestExtension(body)
	if m, ok := x["provider_api_keys"].(map[string]any); ok {
		for k, v := range m {
			if strings.EqualFold(strings.TrimSpace(k), providerName) {
				return stringFromAny(v)
			}
		}
	}
	if m, ok := x["provider_keys"].(map[string]any); ok {
		for k, v := range m {
			if strings.EqualFold(strings.TrimSpace(k), providerName) {
				return stringFromAny(v)
			}
		}
	}
	if m, ok := body[internalProviderAPIKeysKey].(map[string]string); ok {
		for k, v := range m {
			if strings.EqualFold(strings.TrimSpace(k), providerName) {
				return strings.TrimSpace(v)
			}
		}
	}
	if m, ok := body[internalProviderAPIKeysKey].(map[string]any); ok {
		for k, v := range m {
			if strings.EqualFold(strings.TrimSpace(k), providerName) {
				return stringFromAny(v)
			}
		}
	}
	return ""
}

func targetAllowsKind(target ResolvedTarget, kind APIKind) bool {
	if target.Protocol != "" && target.Protocol != string(kind) {
		return false
	}
	switch kind {
	case APIChat:
		return target.Capabilities.Chat
	case APIResponses:
		return target.Capabilities.Responses
	default:
		return false
	}
}
func targetSupportsKind(target ResolvedTarget, endpoint ResolvedEndpoint, kind APIKind) bool {
	return linkedExtensions().Provider.Supports(target, endpoint, kind)
}
func openAIProtocolSupported(target ResolvedTarget, endpoint ResolvedEndpoint, kind APIKind) bool {
	return targetAllowsKind(target, kind) && endpointSupportsKind(endpoint, kind)
}

// 在目标默认参数合并后读上限。Chat 的两个别名同时出现时按较大者预留，
// 每个候选都可能生成到上限。这里不改写发送给上游的参数。
func attemptOutputBound(target ResolvedTarget, kind APIKind, prepared map[string]any, requireBound bool) (int, error) {
	keys := []string{"max_completion_tokens", "max_tokens", "n"}
	if kind == APIResponses {
		keys = []string{"max_output_tokens"}
	}
	output, choices := 0, 1
	for _, key := range keys {
		value, exists := prepared[key]
		if !exists {
			continue
		}
		n := numberFromAny(value)
		if n <= 0 || n != math.Trunc(n) || n >= float64(math.MaxInt) {
			return 0, fmt.Errorf("invalid %s for token accounting", key)
		}
		if key == "n" {
			choices = int(n)
		} else {
			output = max(output, int(n))
		}
	}
	if output == 0 {
		output = target.MaxOutputTokens
	}
	if output <= 0 {
		if requireBound {
			return 0, errors.New("TPM accounting requires an output-token bound on the request or model")
		}
		output = 1024 // 沿用费用估计缺省值，不作为真实用量。
	}
	if output > math.MaxInt/choices {
		return 0, errors.New("output-token reservation exceeds accounting range")
	}
	return output * choices, nil
}

// estimateAttemptCostMilli 用保守输入/输出上界估计一次尝试的成本（毫单位）。
func estimateAttemptCostMilli(target ResolvedTarget, inputBytes, outputTokens int64) (int64, bool) {
	return attemptCostMilli(target, inputBytes, outputTokens)
}

// settleAttemptCostMilli 用实际用量结算成本；usage 缺失时由调用方保留预留。
func settleAttemptCostMilli(target ResolvedTarget, promptTokens, completionTokens int64) (int64, bool) {
	return attemptCostMilli(target, promptTokens, completionTokens)
}

func attemptCostMilli(target ResolvedTarget, inputTokens, outputTokens int64) (int64, bool) {
	price := target.Pricing
	known := boolPtrValue(price.Known, price.CostIn > 0 || price.CostOut > 0)
	if !known || inputTokens < 0 || outputTokens < 0 || price.CostIn < 0 || price.CostOut < 0 || price.UnitTokens < 0 {
		return 0, false
	}
	unit := int64(price.UnitTokens)
	if unit == 0 {
		unit = 1000 // 每 1K token 价率是唯一缺省；不静默改为 1M
	}
	cost := (float64(inputTokens)*price.CostIn + float64(outputTokens)*price.CostOut) / float64(unit)
	milli := math.Ceil(cost * 1000)
	if math.IsNaN(milli) || milli >= float64(math.MaxInt64) {
		return 0, false
	}
	return int64(milli), true
}
