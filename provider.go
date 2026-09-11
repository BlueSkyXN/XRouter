package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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
	if s.deployment != nil {
		s.deployment.mu.RLock()
		h := s.deployment.health[target.AccountID]
		s.deployment.mu.RUnlock()
		if h != nil && !h.IsAvailable() {
			return nil, target, fmt.Errorf("account temporarily unavailable")
		}
	}
	tokens := 0
	if a, ok := s.cfg.Accounts[target.AccountID]; ok && a.TPM > 0 {
		// Account for the actual target-specific payload, including extra_body.
		prepared := prepareBodyForTarget(body, target, endpoint, kind)
		payload, err := json.Marshal(prepared)
		if err != nil {
			return nil, target, err
		}
		output := 0
		keys := []string{"max_completion_tokens", "max_tokens"}
		if kind == APIResponses {
			keys = []string{"max_output_tokens"}
		}
		for _, key := range keys {
			value, exists := prepared[key]
			if !exists {
				continue
			}
			n := numberFromAny(value)
			if n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) || n > float64(a.TPM) {
				return nil, target, fmt.Errorf("invalid or over-budget %s for TPM accounting", key)
			}
			output = int(n)
			break
		}
		if output <= 0 {
			output = s.cfg.Models[target.ModelID].MaxOutputTokens
		}
		if output <= 0 {
			return nil, target, fmt.Errorf("TPM accounting requires an output-token bound on the request or model")
		}
		// UTF-8 bytes conservatively bound ordinary tokenizer input length. Upstream
		// tokenization/hidden accounting is provider-specific; returned usage reconciles it.
		if output > a.TPM || len(payload) > a.TPM-output {
			return nil, target, ErrRateLimit
		}
		tokens = len(payload) + output
	}
	lease, err := s.scheduler.AcquireLeaseWithTokens(ctx, scheduleID(ctx), randomID("att_"), targetName, target.AccountID, target.Provider, class, tokens)
	return lease, target, err
}
func (s *Server) finishTargetLease(ctx context.Context, lease *Lease, res UpstreamResult) {
	defer s.scheduler.ReleaseLease(lease)
	if res.Err == nil {
		var v struct {
			Usage struct {
				Total int `json:"total_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(res.Body, &v) == nil && v.Usage.Total > 0 {
			s.scheduler.SettleTokens(lease, v.Usage.Total)
		}
	}
	// A client cancellation is not evidence that an account is unhealthy.
	if s.deployment != nil && shouldRecordUpstreamHealth(ctx, res) {
		s.deployment.RecordResult(lease.AccountID, res.Err == nil && res.Status >= 200 && res.Status < 300, res.Duration, res.Err != nil || retryableStatus(res.Status))
	}
}

func shouldRecordUpstreamHealth(ctx context.Context, res UpstreamResult) bool {
	if !res.UpstreamAttempted || errors.Is(res.Err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	// 普通客户端/配置 4xx 不作为上游可靠性样本。
	return res.Err != nil || (res.Status >= 200 && res.Status < 300) || retryableStatus(res.Status)
}
func (s *Server) callTargetWithLease(ctx context.Context, targetName string, kind APIKind, body map[string]any, incoming *http.Request, class WorkClass) UpstreamResult {
	lease, target, err := s.acquireTargetLease(ctx, targetName, kind, body, class)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Err: err}
	}
	s.metrics.prepareTargetStats(targetName)
	res := s.callTargetBytesUnleased(ctx, targetName, kind, body, incoming)
	s.finishTargetLease(ctx, lease, res)
	s.emitLeaseAttempt(incoming, lease, kind, res)
	return res
}

// Compatibility entry point for unit callers; still protected by the scheduler.
func (s *Server) callTargetBytes(ctx context.Context, target string, kind APIKind, body map[string]any, r *http.Request) UpstreamResult {
	return s.callTargetWithLease(ctx, target, kind, body, r, WorkClassEssential)
}

func (s *Server) callTargetBytesUnleased(ctx context.Context, targetName string, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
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
	upBody := prepareBodyForTarget(body, target, endpoint, kind)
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
	data, readErr := readLimitedResponseBody(resp.Body, s.cfg.Server.MaxUpstreamBodyBytes)
	if readErr != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Status: 0, Headers: flattenHeaders(resp.Header), Duration: time.Since(start), Err: readErr, UpstreamAttempted: true}
	}
	return UpstreamResult{TargetName: targetName, Target: target, Status: resp.StatusCode, Headers: flattenHeaders(resp.Header), Body: data, Duration: time.Since(start), UpstreamAttempted: true}
}

// Emit one terminal event for the same attempt ID tracked by its lease.
func (s *Server) emitLeaseAttempt(r *http.Request, lease *Lease, kind APIKind, res UpstreamResult) {
	id := requestIDFromContext(r)
	if id == "" || lease == nil {
		return
	}
	evt := NewAttemptEvent(id, lease.AttemptID, "upstream", lease.TargetID)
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
	}
	s.emitEvent(evt)
}

func (s *Server) streamTarget(ctx context.Context, w http.ResponseWriter, targetName string, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
	lease, target, err := s.acquireTargetLease(ctx, targetName, kind, body, WorkClassEssential)
	if err != nil {
		return UpstreamResult{TargetName: targetName, Target: target, Err: err}
	}
	s.metrics.prepareTargetStats(targetName)
	res := s.streamTargetUnleased(ctx, w, targetName, kind, body, incoming)
	s.finishTargetLease(ctx, lease, res)
	s.emitLeaseAttempt(incoming, lease, kind, res)
	return res
}
func (s *Server) streamTargetUnleased(ctx context.Context, w http.ResponseWriter, targetName string, kind APIKind, body map[string]any, incoming *http.Request) UpstreamResult {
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
	upBody := prepareBodyForTarget(body, target, endpoint, kind)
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
	if retryableStatus(resp.StatusCode) {
		data, readErr := readLimitedResponseBody(resp.Body, s.cfg.Server.MaxUpstreamBodyBytes)
		return UpstreamResult{TargetName: targetName, Target: target, Status: resp.StatusCode, Headers: flattenHeaders(resp.Header), Body: data, Duration: time.Since(start), Err: readErr, UpstreamAttempted: true}
	}
	copyResponseHeaders(w, resp.Header)
	w.Header().Set("x-xrouter-target", targetName)
	w.Header().Set("x-xrouter-upstream-model", target.Model)
	w.WriteHeader(resp.StatusCode)
	writer := io.Writer(w)
	if f, ok := w.(http.Flusher); ok {
		writer = flushWriter{w: w, f: f}
	}
	_, copyErr := io.Copy(writer, resp.Body)
	return UpstreamResult{TargetName: targetName, Target: target, Status: resp.StatusCode, Headers: flattenHeaders(resp.Header), Duration: time.Since(start), Wrote: true, Err: copyErr, UpstreamAttempted: true}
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

func readLimitedResponseBody(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return io.ReadAll(r)
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return data, fmt.Errorf("read upstream response: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("upstream response exceeded max_upstream_body_bytes (%d)", maxBytes)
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
	return targetAllowsKind(target, kind) && endpointSupportsKind(endpoint, kind)
}
