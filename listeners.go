package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"time"
)

func defaultListenerPrompt() string {
	return "You are an XRouter listener. Review the request and primary answer. Return concise JSON with keys: verdict, risks, notes. Do not answer the user directly."
}

func (s *Server) launchShadowCalls(r *http.Request, body map[string]any, decision RouteDecision, kind APIKind, primary UpstreamResult) {
	if decision.Controls.DisableShadow || r.Context().Err() != nil || primary.Err != nil || primary.streamError || primary.ResponseStatus == "failed" || primary.ResponseStatus == "incomplete" {
		return
	}
	targets := uniqueStrings(append(append([]string{}, decision.Route.ShadowTargets...), decision.Controls.ShadowTargets...))
	if len(targets) == 0 {
		return
	}
	limit := s.cfg.RequestOverrides.MaxShadowTargets
	if limit <= 0 {
		limit = 4
	}
	asyncReq := cloneIncomingRequest(r)
	asyncReq.Header.Del("X-Session-ID")
	deadline := time.Now().Add(20 * time.Second)
	if requestDeadline, ok := r.Context().Deadline(); ok && requestDeadline.Before(deadline) {
		deadline = requestDeadline
	}
	actorFlow := strings.EqualFold(strings.TrimSpace(decision.Route.Flow), "dual_path_tool_acting_v2")
	var excerpt *actorExcerpt
	if actorFlow && len(decision.Route.ShadowTargets) != 0 {
		excerpt = actorObservation(primary, kind)
	}
	primaryID := primary.attemptID
	count := 0
	for _, target := range targets {
		if target == primary.TargetName {
			continue
		}
		count++
		if count > limit {
			break
		}
		target := target
		// 只有路由配置的 Observer 能读取 Actor 节选。请求临时追加的 Shadow 仍只读取原始任务。
		observer := actorFlow && stringInSlice(target, decision.Route.ShadowTargets)
		node := backgroundNode(asyncReq, observer, count-1)
		shadowKind := kind
		shadowBody := cloneTopLevelJSONMap(body)
		if observer {
			if !s.supportsProtocol(target, kind) {
				if kind == APIResponses {
					shadowKind = APIChat
				} else {
					shadowKind = APIResponses
				}
			}
			shadowBody = observerBody(body, kind, shadowKind, excerpt)
		} else if kind == APIResponses && !s.supportsProtocol(target, APIResponses) && s.supportsProtocol(target, APIChat) {
			if chat, err := responsesToChatBody(body); err == nil {
				shadowBody, shadowKind = chat, APIChat
			}
		}
		key := scheduleID(asyncReq.Context())
		retained := s.scheduler.RetainRequest(key)
		if key != "" && !retained {
			continue
		}
		go func() {
			if retained {
				defer s.scheduler.ReleaseRequest(key)
			}
			ctx, cancel := context.WithDeadline(node.Context(), deadline)
			defer cancel()
			res := s.callTargetWithLease(ctx, target, shadowKind, shadowBody, node, WorkClassBackground)
			s.metrics.RecordResult(ctx, decision.RouteName+"/shadow", target, res)
			s.emitSideEvaluation(node, shadowKind, primaryID, res)
		}()
	}
}

func cloneIncomingRequest(r *http.Request) *http.Request {
	if r == nil {
		return &http.Request{Header: http.Header{}}
	}
	return r.Clone(context.WithoutCancel(r.Context()))
}

func (s *Server) runSerialListeners(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision, kind APIKind, primary UpstreamResult) UpstreamResult {
	if decision.Controls.DisableListeners || primary.Status < 200 || primary.Status >= 300 {
		return primary
	}
	listeners := s.listenersForDecision(decision)
	if len(listeners) == 0 {
		return primary
	}
	outputs := make([]map[string]any, 0, len(listeners))
	attach := decision.Controls.IncludeListenerOutput
	for i, listener := range listeners {
		if listener.Target == "" || listener.Mode != "serial" {
			continue
		}
		if listener.SampleRate > 0 && listener.SampleRate < 1 && rand.Float64() > listener.SampleRate {
			continue
		}
		if listener.IncludeResponse {
			attach = true
		}
		timeout := listener.TimeoutMS
		if timeout <= 0 {
			timeout = 15000
		}
		lctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
		listenerBody := buildListenerBody(body, decision, kind, primary, listener)
		res := s.callTargetWithLease(lctx, listener.Target, APIChat, listenerBody, withFlowNode(r, fmt.Sprintf("listener_%d", i), "listener"), WorkClassEssential)
		s.metrics.RecordResult(lctx, decision.RouteName+"/listener", listener.Target, res)
		cancel()
		entry := map[string]any{
			"name":     listener.Name,
			"target":   listener.Target,
			"status":   res.Status,
			"duration": res.Duration.Milliseconds(),
		}
		if entry["name"] == "" {
			entry["name"] = listener.Target
		}
		if res.Err != nil {
			entry["error"] = res.Err.Error()
		} else if res.Status < 200 || res.Status >= 300 {
			entry["error"] = strings.TrimSpace(string(res.Body))
		} else {
			var obj map[string]any
			if err := json.Unmarshal(res.Body, &obj); err == nil {
				entry["text"] = extractChatText(obj)
			} else {
				entry["text"] = strings.TrimSpace(string(res.Body))
			}
		}
		outputs = append(outputs, entry)
	}
	if attach && len(outputs) > 0 {
		primary.Body = attachXRouterMetadata(primary.Body, map[string]any{
			"route":            decision.RouteName,
			"target":           primary.TargetName,
			"upstream_model":   primary.Target.Model,
			"execution_type":   decision.Route.Type,
			"complexity":       decision.Complexity,
			"serial_listeners": outputs,
		})
	}
	return primary
}

func (s *Server) listenersForDecision(decision RouteDecision) []ListenerConfig {
	out := append([]ListenerConfig{}, decision.Route.SerialListeners...)
	for _, target := range decision.Controls.ListenerTargets {
		out = append(out, ListenerConfig{
			Name:            target,
			Target:          target,
			Mode:            "serial",
			Prompt:          defaultListenerPrompt(),
			TimeoutMS:       15000,
			SampleRate:      1,
			IncludeResponse: decision.Controls.IncludeListenerOutput,
		})
	}
	limit := s.cfg.RequestOverrides.MaxListenerTargets
	if limit <= 0 {
		limit = 4
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func buildListenerBody(original map[string]any, decision RouteDecision, kind APIKind, primary UpstreamResult, listener ListenerConfig) map[string]any {
	prompt := listener.Prompt
	if strings.TrimSpace(prompt) == "" {
		prompt = defaultListenerPrompt()
	}
	content := fmt.Sprintf("%s\n\nAPI kind: %s\nRoute: %s\nPrimary target: %s\nPrimary upstream model: %s\n\nOriginal request JSON:\n%s\n\nPrimary response JSON:\n%s",
		prompt, kind, decision.RouteName, primary.TargetName, primary.Target.Model, truncateRunes(promptSafeJSON(original), 4000), truncateRunes(strings.TrimSpace(string(primary.Body)), 4000))
	return inheritProviderAPIKeys(map[string]any{
		"model":       listener.Target,
		"temperature": 0,
		"stream":      false,
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a side-channel evaluator for an LLM gateway."},
			map[string]any{"role": "user", "content": content},
		},
		"response_format": map[string]any{"type": "json_object"},
	}, original)
}

func attachXRouterMetadata(raw []byte, meta map[string]any) []byte {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	xr, _ := obj["xrouter"].(map[string]any)
	if xr == nil {
		xr = map[string]any{}
	}
	for k, v := range meta {
		xr[k] = v
	}
	obj["xrouter"] = xr
	b, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return b
}
