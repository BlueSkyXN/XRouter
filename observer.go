package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

const maxObserverTextBytes = 4096

// 仅双路径 Actor 的旁路使用这段短期数据。工具事件只保留是否出现，参数和
// call ID 不进入给 Observer 的上下文。普通流仍只提取 usage 和终态。
type actorExcerpt struct {
	text                         strings.Builder
	toolCall, refusal, truncated bool
}

func (a *actorExcerpt) addText(text string) {
	if a.truncated {
		return
	}
	available := maxObserverTextBytes - a.text.Len()
	if len(text) > available {
		a.truncated = true
		text = text[:available]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	a.text.WriteString(text)
}

func (a *actorExcerpt) observe(raw []byte, eventType string) {
	switch eventType {
	case "":
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string     `json:"content"`
					Refusal   string     `json:"refusal"`
					ToolCalls []struct{} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal(raw, &chunk) == nil && len(chunk.Choices) > 0 {
			d := chunk.Choices[0].Delta
			a.addText(d.Content)
			a.toolCall = a.toolCall || len(d.ToolCalls) > 0
			a.refusal = a.refusal || d.Refusal != ""
		}
	case "response.output_text.delta":
		var delta struct {
			Delta string `json:"delta"`
		}
		if json.Unmarshal(raw, &delta) == nil {
			a.addText(delta.Delta)
		}
	case "response.refusal.delta":
		a.refusal = true
	case "response.function_call_arguments.delta":
		a.toolCall = true
	case "response.output_item.added":
		var item struct {
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Item.Type == "function_call" {
			a.toolCall = true
		}
	}
}

func actorObservation(primary UpstreamResult, kind APIKind) *actorExcerpt {
	if primary.observer != nil {
		return primary.observer
	}
	a := &actorExcerpt{}
	var obj map[string]any
	if json.Unmarshal(primary.Body, &obj) != nil {
		return a
	}
	if kind == APIChat {
		msg, _ := firstChatMessage(obj)
		a.addText(extractChatText(obj))
		calls, _ := msg["tool_calls"].([]any)
		a.toolCall = len(calls) > 0
		a.refusal = getString(msg, "refusal") != ""
		return a
	}
	a.addText(nativeReferenceText(obj))
	output, _ := obj["output"].([]any)
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		a.toolCall = a.toolCall || getString(item, "type") == "function_call"
		parts, _ := item["content"].([]any)
		for _, p := range parts {
			part, _ := p.(map[string]any)
			a.refusal = a.refusal || getString(part, "type") == "refusal"
		}
	}
	return a
}

func observerBody(body map[string]any, original, kind APIKind, actor *actorExcerpt) map[string]any {
	data := map[string]any{"request_text": truncateRunes(requestText(body, original), 4000), "actor_text": actor.text.String(), "actor_text_truncated": actor.truncated, "tool_call": actor.toolCall, "refusal": actor.refusal}
	prompt := defaultListenerPrompt()
	observed := promptSafeJSON(data)
	out := map[string]any{"stream": false}
	limit := requestOutputTokenCap(body, original)
	if kind == APIResponses {
		out["instructions"], out["input"] = prompt, observed
		if limit > 0 {
			out["max_output_tokens"] = limit
		}
	} else {
		out["messages"] = []any{map[string]any{"role": "system", "content": prompt}, map[string]any{"role": "user", "content": observed}}
		if limit > 0 {
			out["max_tokens"] = limit
		}
	}
	return inheritProviderAPIKeys(out, body)
}

func stripSideEffects(body map[string]any) {
	for _, field := range []string{"tools", "tool_choice", "parallel_tool_calls", "functions", "function_call", "plugins", "extra_body", "stream_options", "previous_response_id", "conversation", "prompt", "background", "store", "session_id", "max_tool_calls"} {
		delete(body, field)
	}
}

// 不持久化评价输入、模型回答或错误正文。成功仅表示传输与可知终态，
// Passed 留空，不能把一次旁路响应推断为质量判断。
func (s *Server) emitSideEvaluation(r *http.Request, kind APIKind, primaryID string, res UpstreamResult) {
	trace := requestTrace(r)
	event := NewEvaluationEvent(requestIDFromContext(r), trace.role, res.TargetName)
	event.PlanID = trace.planID
	event.Reason = "completed"
	if !res.UpstreamAttempted {
		event.Reason = "skipped"
	} else if res.Err != nil || res.Status < 200 || res.Status >= 300 || res.ResponseStatus == "failed" || res.ResponseStatus == "incomplete" {
		event.Reason = "failed"
	}
	event.Metadata = map[string]any{"primary_result_id": primaryID, "node_id": trace.nodeID, "protocol": string(kind), "duration_ms": res.Duration.Milliseconds(), "status": res.Status, "output_bytes": len(res.Body), "usage_state": "unknown"}
	if res.attemptID != "" {
		event.Metadata["result_id"] = res.attemptID
	}
	if res.ResponseStatus != "" {
		event.Metadata["response_status"] = res.ResponseStatus
	}
	if total := knownTotalTokens(res.Body); total != nil {
		event.Metadata["usage_state"] = "known"
		event.Metadata["total_tokens"] = *total
	}
	s.emitEvent(event)
}

func backgroundNode(r *http.Request, observer bool, index int) *http.Request {
	role := "shadow"
	if observer {
		role = "observer"
	}
	return withFlowNode(r, fmt.Sprintf("shadow_%d", index), role)
}
