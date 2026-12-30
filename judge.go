package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type judgeDecision struct {
	Target     string             `json:"target"`
	Confidence json.RawMessage    `json:"confidence"`
	Scores     map[string]float64 `json:"scores"`
	Reason     string             `json:"reason"`
}

func (s *Server) judgeRouterScores(r *http.Request, body map[string]any, route RouteConfig, candidates []string) map[string]float64 {
	out := map[string]float64{}
	// The caller applies request overrides before deciding whether to invoke the judge.
	if route.Judge.Target == "" || len(candidates) == 0 {
		return out
	}
	judgedCandidates := candidates
	if len(route.Judge.Candidates) > 0 {
		judgedCandidates = intersectStringsPreserveOrder(candidates, route.Judge.Candidates)
		if len(judgedCandidates) == 0 {
			return out
		}
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	timeout := time.Duration(route.Judge.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 1200 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	probe := linkedExtensions().Judge
	judgeBody := probe.Request(body, route, judgedCandidates)
	res := s.callTargetWithLease(ctx, route.Judge.Target, APIChat, judgeBody, withFlowNode(r, "router_judge", "probe"), WorkClassProbe)
	s.metrics.RecordResult(ctx, "judge_router", route.Judge.Target, res)
	if !res.UpstreamAttempted {
		return nil // 本地拒绝，未发出探测。已派发但弃权时返回非 nil 空分数表。
	}
	if res.Err != nil || res.Status < 200 || res.Status >= 300 {
		return out
	}
	return probe.Scores(res.Body, judgedCandidates)
}

func judgeEvidence(raw []byte, judgedCandidates []string) map[string]float64 {
	out := map[string]float64{}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return out
	}
	text := strings.TrimSpace(extractChatText(obj))
	if text == "" {
		return out
	}
	// two_stage_v1 契约：整个回复必须是 JSON 对象；不再从混杂文本里宽松截取。
	var jd judgeDecision
	if err := json.Unmarshal([]byte(text), &jd); err != nil {
		return out
	}
	// 只有字段缺省才兼容旧默认；显式零/null/非法/低置信（<0.5）连同 scores 一起弃权。
	conf := 0.75
	if len(jd.Confidence) > 0 {
		if string(jd.Confidence) == "null" || json.Unmarshal(jd.Confidence, &conf) != nil || conf <= 0 || conf > 1 || conf < 0.5 {
			return out
		}
	}
	if len(jd.Scores) > 0 {
		for _, c := range judgedCandidates {
			out[c] = clamp01(jd.Scores[c])
		}
	}
	if jd.Target != "" && stringInSlice(jd.Target, judgedCandidates) {
		if out[jd.Target] < conf {
			out[jd.Target] = clamp01(conf)
		}
	}
	return out
}

func intersectStringsPreserveOrder(left, right []string) []string {
	allowed := map[string]struct{}{}
	for _, v := range uniqueStrings(right) {
		allowed[v] = struct{}{}
	}
	out := make([]string, 0, len(left))
	for _, v := range uniqueStrings(left) {
		if _, ok := allowed[v]; ok {
			out = append(out, v)
		}
	}
	return out
}

func buildJudgeRouterBody(body map[string]any, route RouteConfig, candidates []string) map[string]any {
	prompt := strings.TrimSpace(route.Judge.Prompt)
	if prompt == "" {
		prompt = "You are a routing judge. Choose exactly one target from the candidate list for the request. Return compact JSON only: {\"target\":\"...\",\"confidence\":0.0,\"scores\":{...},\"reason\":\"...\"}."
	}
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\nCandidates:\n")
	for _, c := range candidates {
		b.WriteString("- ")
		b.WriteString(c)
		b.WriteString("\n")
	}
	b.WriteString("\nUser request text:\n")
	kind := APIChat
	if _, ok := body["messages"]; !ok {
		kind = APIResponses
	}
	b.WriteString(truncateRunes(requestText(body, kind), 2000))
	return inheritProviderAPIKeys(map[string]any{
		"model":           route.Judge.Target,
		"stream":          false,
		"temperature":     0,
		"response_format": map[string]any{"type": "json_object"},
		"messages": []any{
			map[string]any{"role": "system", "content": "Return valid JSON only."},
			map[string]any{"role": "user", "content": b.String()},
		},
	}, body)
}

// extractJSONObject 是旧 Flow 解析路径的宽松截取器；仅限尚未迁移的 M3 旧分支
// 使用，two_stage_v1 的 Judge 已改为整体严格解析。
func extractJSONObject(s string) string {
	s = strings.TrimSpace(s)
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end >= start {
		return s[start : end+1]
	}
	return fmt.Sprintf("{\"target\":%q}", s)
}
