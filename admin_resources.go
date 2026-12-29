package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
)

// 发现只读已发布账号的标准 /models，不自动保存映射或发起答题。
func (a *AdminAPI) handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	v := a.server.requestView()
	id := r.PathValue("id")
	endpoint, ok := v.cfg.Runtime.Endpoints[id]
	if !ok {
		writeError(w, 404, "account_unavailable", "unknown or disabled account")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(endpoint.BaseURL, "/")+"/models", nil)
	if err != nil {
		writeError(w, 400, "invalid_endpoint", "account endpoint is invalid")
		return
	}
	applyProviderHeaders(req, endpoint, ResolvedTarget{Provider: endpoint.ProviderID}, nil, nil, false)
	res, err := v.client.Do(req)
	if err != nil {
		writeError(w, 502, "discovery_failed", "model discovery request failed")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		writeJSON(w, 502, map[string]any{"error": map[string]any{"code": "discovery_failed", "message": "upstream does not provide a usable model list", "upstream_status": res.StatusCode}})
		return
	}
	b, err := readLimitedResponseBody(res.Body, 2<<20)
	if err != nil {
		writeError(w, 502, "discovery_failed", "model list response exceeded limit or was interrupted")
		return
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &list) != nil || list.Data == nil {
		writeError(w, 502, "discovery_failed", "invalid model list response")
		return
	}
	seen := map[string]bool{}
	models := []string{}
	for _, model := range list.Data {
		if model.ID != "" && len(model.ID) <= 512 && !seen[model.ID] {
			seen[model.ID] = true
			models = append(models, model.ID)
		}
	}
	sort.Strings(models)
	writeJSON(w, 200, map[string]any{"account_id": id, "models": models, "saved": false})
}

// 显式测试固定 Target，不通过公开 route 同名解析，也不允许调用方扩展资源。
func (a *AdminAPI) handleTestTarget(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Confirm bool    `json:"confirm"`
		Kind    APIKind `json:"kind"`
	}
	b, err := a.readAdminBody(r)
	if err != nil || decodeAdminJSON(b, &input) != nil || !input.Confirm {
		writeError(w, 400, "confirmation_required", "confirm=true is required; this invokes a model and may incur usage")
		return
	}
	if input.Kind == "" {
		input.Kind = APIChat
	}
	if input.Kind != APIChat && input.Kind != APIResponses {
		writeError(w, 400, "unsupported_kind", "use chat or responses")
		return
	}
	v := a.server.requestView()
	target, ok := v.configuredTargetByName(r.PathValue("id"))
	if !ok {
		writeError(w, 404, "target_unavailable", "unknown or disabled target")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	schedule := randomID("admin_test_")
	v.scheduler.AcquireRequest(schedule, 1)
	defer v.scheduler.ReleaseRequest(schedule)
	ctx = context.WithValue(ctx, scheduleCtxKey{}, schedule)
	requestID := randomID("test_")
	incoming := withRequestID((&http.Request{Header: http.Header{}}).WithContext(ctx), requestID)
	body := map[string]any{"model": target.Model, "stream": false, "messages": []any{map[string]any{"role": "user", "content": "Reply OK."}}, "max_tokens": 16}
	if input.Kind == APIResponses {
		body = map[string]any{"model": target.Model, "stream": false, "input": "Reply OK.", "max_output_tokens": 16}
	}
	res := v.callTargetWithLease(ctx, target.Name, input.Kind, body, incoming, WorkClassEssential)
	v.metrics.RecordResult(ctx, "admin_test", target.Name, res)
	ok = res.Err == nil && res.Status >= 200 && res.Status < 300
	if ok && input.Kind == APIChat {
		ok = validRaceChatCompletion(res.Body)
	}
	if ok && input.Kind == APIResponses {
		var response struct {
			Object string            `json:"object"`
			Output []json.RawMessage `json:"output"`
		}
		ok = json.Unmarshal(res.Body, &response) == nil && response.Object == "response" && len(response.Output) > 0
	}
	writeJSON(w, 200, map[string]any{"ok": ok, "target_id": target.Name, "request_id": requestID, "upstream_status": res.Status, "duration_ms": res.Duration.Milliseconds(), "usage": knownTotalTokens(res.Body), "upstream_attempted": res.UpstreamAttempted})
}
