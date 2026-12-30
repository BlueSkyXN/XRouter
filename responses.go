package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (s *Server) handleResponsesDirectLike(w http.ResponseWriter, r *http.Request, body map[string]any, decision RouteDecision) {
	if getBool(body, "stream") {
		streamDecision := decision
		streamDecision.TargetNames = nil
		for _, name := range decision.TargetNames {
			t, ok := s.targetByName(name)
			if !ok {
				continue
			}
			if e, ok := s.endpointForTarget(t); ok && targetSupportsKind(t, e, APIResponses) {
				streamDecision.TargetNames = append(streamDecision.TargetNames, name)
			}
		}
		if len(streamDecision.TargetNames) == 0 {
			writeError(w, http.StatusBadRequest, "unsupported_streaming", "Responses shim does not support stream=true; use a native responses target or set stream=false")
			return
		}
		s.handleStreamWithFallback(w, r, body, streamDecision, APIResponses, sessionIDWithControls(r, body, decision.Controls))
		return
	}

	// Smart 请求只执行一份两阶段计划；实际部署的协议决定原生转发还是受限 shim。
	if decision.Smart != nil {
		result := s.callWithFallback(r.Context(), body, decision, APIResponses, r)
		if writeRequestDeadline(w, r) {
			return
		}
		if result.Err != nil && result.Status == 0 {
			writeError(w, http.StatusBadGateway, "upstream_error", result.Err.Error())
			return
		}
		if result.ResponsesShim && result.Status >= 200 && result.Status < 300 {
			wrapped, err := chatCompletionToResponse(result.Body, body, result.Target.Model, decision.RouteName, result.TargetName)
			if err != nil {
				// 包装失败不伪造成功，也不透明重放模型。
				writeError(w, http.StatusBadGateway, "responses_wrap_error", err.Error())
				return
			}
			result.Body = wrapped
			result.Status = http.StatusOK
			result.Headers = map[string]string{"Content-Type": "application/json", "x-xrouter-responses-shim": "true"}
		}
		if result.Status >= 200 && result.Status < 300 {
			payload, shadowKind := body, APIResponses
			if result.ResponsesShim && decision.Smart.Features.ShimBody != nil {
				payload, shadowKind = decision.Smart.Features.ShimBody, APIChat
			}
			s.launchShadowCalls(r, payload, decision, shadowKind, result)
			result = s.runSerialListeners(r.Context(), r, body, decision, APIResponses, result)
			if sid := sessionIDWithControls(r, body, decision.Controls); sid != "" && decision.Route.Type == "auto" {
				s.sticky.Set(sid, result.TargetName, time.Duration(decision.Route.StickyTTLSeconds)*time.Second)
			}
			s.writeUpstreamResult(w, decision, result)
			return
		}
		s.writeResponsesFailure(w, decision, result)
		return
	}

	chatBody, shimErr := responsesToChatBody(body)
	plan := s.planner.CompileResolvedPlan(decision)
	r = s.bindExecutionPlan(r, plan)
	var result UpstreamResult
	attempted := false
	// 保留已解析的主备顺序；协议只决定当前目标怎样调用，不重新排序。
	for i, name := range decision.TargetNames {
		t, ok := s.targetByName(name)
		if !ok {
			continue
		}
		e, ok := s.endpointForTarget(t)
		if !ok {
			continue
		}
		kind, payload := APIResponses, body
		if !targetSupportsKind(t, e, APIResponses) {
			if shimErr != nil || !targetSupportsKind(t, e, APIChat) {
				continue
			}
			kind, payload = APIChat, chatBody
		}
		d := decision
		d.TargetNames = []string{name}
		result = s.callWithFallback(r.Context(), payload, d, kind, withExecutionNode(r, plan.Nodes[i]))
		if writeRequestDeadline(w, r) {
			return
		}
		attempted = true
		if result.Err != nil || result.Status < 200 || result.Status >= 300 {
			if (result.Status > 0 && !retryableStatus(result.Status)) || r.Context().Err() != nil {
				break
			}
			continue
		}
		if kind == APIChat {
			wrapped, err := chatCompletionToResponse(result.Body, body, result.Target.Model, decision.RouteName, result.TargetName)
			if err != nil {
				writeError(w, http.StatusBadGateway, "responses_wrap_error", err.Error())
				return
			}
			result.Body = wrapped
			result.Status = http.StatusOK
			result.Headers = map[string]string{"Content-Type": "application/json", "x-xrouter-responses-shim": "true"}
		}
		s.launchShadowCalls(r, payload, decision, kind, result)
		result = s.runSerialListeners(r.Context(), r, body, decision, APIResponses, result)
		if sid := sessionIDWithControls(r, body, decision.Controls); sid != "" && decision.Route.Type == "auto" {
			s.sticky.Set(sid, result.TargetName, time.Duration(decision.Route.StickyTTLSeconds)*time.Second)
		}
		s.writeUpstreamResult(w, decision, result)
		return
	}
	if attempted {
		// 没有可用后继目标时，保留最后一次上游状态/正文，而非改成本地兼容错误。
		s.writeResponsesFailure(w, decision, result)
		return
	}
	if responsesRequiresNativeState(body) {
		writeError(w, http.StatusBadRequest, "unsupported_state", "Responses shim cannot handle previous_response_id or conversation; select a native OpenAI Responses target")
		return
	}
	if shimErr != nil {
		writeError(w, http.StatusBadRequest, "responses_shim_error", shimErr.Error())
		return
	}
	writeError(w, http.StatusBadGateway, "no_shim_target", "no compatible Chat target is available for the Responses shim")
}

func responsesRequiresNativeState(body map[string]any) bool {
	return body["previous_response_id"] != nil || body["conversation"] != nil
}

func (s *Server) writeResponsesFailure(w http.ResponseWriter, decision RouteDecision, result UpstreamResult) {
	if result.Err != nil && result.Status == 0 {
		writeError(w, http.StatusBadGateway, "upstream_error", result.Err.Error())
		return
	}
	if result.Status > 0 {
		s.writeUpstreamResult(w, decision, result)
		return
	}
	writeError(w, http.StatusBadGateway, "upstream_error", "all compatible Responses targets failed")
}

func responsesToChatBody(body map[string]any) (map[string]any, error) {
	chat := map[string]any{}
	if responsesRequiresNativeState(body) {
		return nil, fmt.Errorf("stateful Responses input requires a native Responses target")
	}
	for _, key := range []string{"background", "store"} {
		if getBool(body, key) {
			return nil, fmt.Errorf("%s=true requires a native Responses target", key)
		}
	}
	for _, key := range []string{"prompt", "include", "max_tool_calls", "context_management"} {
		if body[key] != nil {
			return nil, fmt.Errorf("%s is not supported by the Responses shim", key)
		}
	}
	copyKeys := []string{"model", "temperature", "top_p", "presence_penalty", "frequency_penalty", "parallel_tool_calls", "metadata", "stream", "response_format", "seed", "stop"}
	for _, k := range copyKeys {
		if v, ok := body[k]; ok {
			chat[k] = v
		}
	}
	if v, ok := body["xrouter"]; ok {
		chat["xrouter"] = v
	}
	if v, ok := body[internalProviderAPIKeysKey]; ok {
		chat[internalProviderAPIKeysKey] = v
	}
	if v, ok := body["max_output_tokens"]; ok {
		chat["max_tokens"] = v
	}
	if text, ok := body["text"].(map[string]any); ok {
		if format, ok := text["format"].(map[string]any); ok {
			switch stringFromAny(format["type"]) {
			case "json_schema":
				schema := cloneTopLevelJSONMap(format)
				delete(schema, "type")
				chat["response_format"] = map[string]any{"type": "json_schema", "json_schema": schema}
			case "json_object", "text":
				chat["response_format"] = cloneTopLevelJSONMap(format)
			default:
				return nil, fmt.Errorf("unsupported text.format for Responses shim")
			}
		}
	}
	if reasoning, ok := body["reasoning"].(map[string]any); ok {
		for key, value := range reasoning {
			if key != "effort" && value != nil {
				return nil, fmt.Errorf("reasoning.%s requires a native Responses target", key)
			}
		}
		if effort := stringFromAny(reasoning["effort"]); effort != "" {
			chat["reasoning_effort"] = effort
		}
	}
	if raw, ok := body["tools"]; ok && raw != nil {
		tools, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("tools must be an array")
		}
		converted := make([]any, 0, len(tools))
		for _, item := range tools {
			tool, ok := item.(map[string]any)
			if !ok || stringFromAny(tool["type"]) != "function" {
				return nil, fmt.Errorf("only function tools are supported by the Responses shim; use a native target for built-in tools")
			}
			function := cloneTopLevelJSONMap(tool)
			delete(function, "type")
			if nested, ok := tool["function"].(map[string]any); ok {
				function = cloneTopLevelJSONMap(nested)
			}
			if stringFromAny(function["name"]) == "" {
				return nil, fmt.Errorf("function tool requires name")
			}
			converted = append(converted, map[string]any{"type": "function", "function": function})
		}
		chat["tools"] = converted
	}
	if choice, ok := body["tool_choice"].(map[string]any); ok {
		if stringFromAny(choice["type"]) != "function" {
			return nil, fmt.Errorf("this tool_choice requires a native Responses target")
		}
		if name := stringFromAny(choice["name"]); name != "" {
			chat["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": name}}
		} else if fn, ok := choice["function"].(map[string]any); ok {
			chat["tool_choice"] = map[string]any{"type": "function", "function": fn}
		} else {
			return nil, fmt.Errorf("function tool_choice requires name")
		}
	} else if choice, ok := body["tool_choice"]; ok {
		chat["tool_choice"] = choice
	}

	messages := make([]any, 0)
	if inst, ok := body["instructions"].(string); ok && strings.TrimSpace(inst) != "" {
		messages = append(messages, map[string]any{"role": "system", "content": inst})
	}
	input, ok := body["input"]
	if !ok {
		return nil, fmt.Errorf("responses request requires input for chat shim")
	}
	msgs, err := responseInputToMessages(input)
	if err != nil {
		return nil, err
	}
	messages = append(messages, msgs...)
	chat["messages"] = messages
	return chat, nil
}

func responseInputToMessages(input any) ([]any, error) {
	switch v := input.(type) {
	case string:
		return []any{map[string]any{"role": "user", "content": v}}, nil
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("Responses input items must be objects")
			}
			typ := stringFromAny(m["type"])
			switch typ {
			case "function_call":
				id, name := stringFromAny(m["call_id"]), stringFromAny(m["name"])
				arguments, ok := m["arguments"].(string)
				if id == "" || name == "" || !ok {
					return nil, fmt.Errorf("function_call requires call_id, name and string arguments")
				}
				call := map[string]any{"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": arguments}}
				if len(out) > 0 {
					last, _ := out[len(out)-1].(map[string]any)
					if last["role"] == "assistant" && last["tool_calls"] != nil {
						last["tool_calls"] = append(last["tool_calls"].([]any), call)
						continue
					}
				}
				out = append(out, map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}})
			case "function_call_output":
				id := stringFromAny(m["call_id"])
				text, ok := m["output"].(string)
				if id == "" || !ok {
					return nil, fmt.Errorf("shim function_call_output requires call_id and string output")
				}
				out = append(out, map[string]any{"role": "tool", "tool_call_id": id, "content": text})
			case "", "message":
				role := stringFromAny(m["role"])
				if role == "" {
					role = "user"
				}
				switch role {
				case "system", "developer", "user", "assistant":
				default:
					return nil, fmt.Errorf("unsupported Responses message role %q", role)
				}
				message, err := responsesMessageToChat(role, m["content"])
				if err != nil {
					return nil, err
				}
				out = append(out, message)
			default:
				return nil, fmt.Errorf("input type %q requires a native Responses target", typ)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("responses input array is empty")
		}
		return out, nil
	default:
		return nil, fmt.Errorf("responses input must be a string or array")
	}
}

func responsesMessageToChat(role string, content any) (map[string]any, error) {
	var refusals []string
	if parts, ok := content.([]any); ok {
		remaining := make([]any, 0, len(parts))
		for _, item := range parts {
			part, _ := item.(map[string]any)
			if stringFromAny(part["type"]) != "refusal" {
				remaining = append(remaining, item)
				continue
			}
			refusal, ok := part["refusal"].(string)
			if role != "assistant" || !ok {
				return nil, fmt.Errorf("refusal content requires an assistant message and a string refusal")
			}
			refusals = append(refusals, refusal)
		}
		content = remaining
	}
	if err := validateResponsesShimContent(content); err != nil {
		return nil, err
	}
	message := map[string]any{"role": role, "content": normalizeResponsesContent(content)}
	if len(refusals) > 0 {
		message["refusal"] = strings.Join(refusals, "\n")
		if parts, ok := content.([]any); ok && len(parts) == 0 {
			message["content"] = nil
		}
	}
	return message, nil
}

func validateResponsesShimContent(content any) error {
	if _, ok := content.(string); ok {
		return nil
	}
	parts, ok := content.([]any)
	if !ok {
		return fmt.Errorf("shim message content must be text or a content array")
	}
	for _, item := range parts {
		part, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("message content parts must be objects")
		}
		switch stringFromAny(part["type"]) {
		case "input_text", "output_text", "text":
			if _, ok := part["text"].(string); !ok {
				return fmt.Errorf("text content requires a string")
			}
		case "input_image", "image_url":
			if part["image_url"] == nil {
				return fmt.Errorf("file-based images require a native Responses target")
			}
		default:
			return fmt.Errorf("content type %q requires a native Responses target", stringFromAny(part["type"]))
		}
	}
	return nil
}

func normalizeResponsesContent(v any) any {
	switch parts := v.(type) {
	case string:
		return parts
	case []any:
		out := make([]any, 0, len(parts))
		for _, part := range parts {
			pm, ok := part.(map[string]any)
			if !ok {
				out = append(out, map[string]any{"type": "text", "text": contentToText(part)})
				continue
			}
			typ, _ := pm["type"].(string)
			switch typ {
			case "input_text", "output_text", "text":
				text, _ := pm["text"].(string)
				out = append(out, map[string]any{"type": "text", "text": text})
			case "input_image", "image_url":
				if u, ok := pm["image_url"].(string); ok {
					image := map[string]any{"url": u}
					if detail, ok := pm["detail"]; ok {
						image["detail"] = detail
					}
					out = append(out, map[string]any{"type": "image_url", "image_url": image})
				} else {
					out = append(out, pm)
				}
			default:
				out = append(out, map[string]any{"type": "text", "text": compactJSON(pm)})
			}
		}
		if len(out) == 1 {
			if m, ok := out[0].(map[string]any); ok {
				if m["type"] == "text" {
					return m["text"]
				}
			}
		}
		return out
	default:
		return contentToText(v)
	}
}

func chatCompletionToResponse(raw []byte, original map[string]any, upstreamModel, route, target string) ([]byte, error) {
	var chat map[string]any
	if err := json.Unmarshal(raw, &chat); err != nil {
		return nil, err
	}
	choice, ok := firstChatChoice(chat)
	if !ok {
		return nil, fmt.Errorf("upstream Chat response has no choices")
	}
	message, ok := firstChatMessage(chat)
	if !ok {
		return nil, fmt.Errorf("upstream Chat response has no message")
	}
	status := "completed"
	var incomplete any
	if finish := stringFromAny(choice["finish_reason"]); finish == "length" || finish == "content_filter" {
		status = "incomplete"
		reason := finish
		if finish == "length" {
			reason = "max_output_tokens"
		}
		incomplete = map[string]any{"reason": reason}
	}
	text := extractChatText(chat)
	refusal, _ := message["refusal"].(string)
	created := time.Now().Unix()
	if c, ok := chat["created"].(json.Number); ok {
		if i, err := c.Int64(); err == nil {
			created = i
		}
	} else if f, ok := chat["created"].(float64); ok {
		created = int64(f)
	}
	model, _ := chat["model"].(string)
	if model == "" {
		model = upstreamModel
	}
	usage := map[string]any{}
	if u, ok := chat["usage"].(map[string]any); ok {
		usage = map[string]any{
			"input_tokens":  u["prompt_tokens"],
			"output_tokens": u["completion_tokens"],
			"total_tokens":  u["total_tokens"],
		}
	}
	toolCalls := extractChatToolCalls(chat)
	output := make([]any, 0, 1+len(toolCalls))
	if text != "" || refusal != "" || len(toolCalls) == 0 {
		content := make([]any, 0, 2)
		if text != "" || (refusal == "" && len(toolCalls) == 0) {
			content = append(content, map[string]any{"type": "output_text", "text": text, "annotations": []any{}})
		}
		if refusal != "" {
			content = append(content, map[string]any{"type": "refusal", "refusal": refusal})
		}
		output = append(output, map[string]any{
			"type":    "message",
			"id":      randomID("msg_xrouter"),
			"status":  status,
			"role":    "assistant",
			"content": content,
		})
	}
	output = append(output, toolCalls...)
	resp := map[string]any{
		"id":                  randomID("resp_xrouter"),
		"object":              "response",
		"created_at":          created,
		"status":              status,
		"incomplete_details":  incomplete,
		"model":               model,
		"output_text":         text,
		"parallel_tool_calls": true,
		"store":               false,
		"output":              output,
		"usage":               usage,
		"xrouter": map[string]any{
			"mode":           "responses_shim",
			"route":          route,
			"target":         target,
			"upstream_model": model,
		},
	}
	if v, ok := original["parallel_tool_calls"]; ok {
		resp["parallel_tool_calls"] = v
	}
	if v, ok := original["metadata"]; ok {
		resp["metadata"] = v
	}
	return json.Marshal(resp)
}

func extractChatText(chat map[string]any) string {
	if msg, ok := firstChatMessage(chat); ok {
		return contentToText(msg["content"])
	}
	if choice, ok := firstChatChoice(chat); ok {
		if text, ok := choice["text"].(string); ok {
			return text
		}
	}
	return ""
}

func firstChatChoice(chat map[string]any) (map[string]any, bool) {
	choices, ok := chat["choices"].([]any)
	if !ok || len(choices) == 0 {
		return nil, false
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return nil, false
	}
	return choice, true
}

func firstChatMessage(chat map[string]any) (map[string]any, bool) {
	choice, ok := firstChatChoice(chat)
	if !ok {
		return nil, false
	}
	if msg, ok := choice["message"].(map[string]any); ok {
		return msg, true
	}
	return nil, false
}

func extractChatToolCalls(chat map[string]any) []any {
	msg, ok := firstChatMessage(chat)
	if !ok {
		return nil
	}
	raw, ok := msg["tool_calls"].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]any, 0, len(raw))
	for _, item := range raw {
		call, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if typ := strings.ToLower(strings.TrimSpace(stringFromAny(call["type"]))); typ != "" && typ != "function" {
			out = append(out, map[string]any{
				"type":           "tool_call",
				"id":             firstNonEmpty(stringFromAny(call["id"]), randomID("tc_xrouter")),
				"status":         "completed",
				"chat_tool_call": call,
			})
			continue
		}
		fn, _ := call["function"].(map[string]any)
		callID := firstNonEmpty(stringFromAny(call["id"]), randomID("call_xrouter"))
		out = append(out, map[string]any{
			"type":      "function_call",
			"id":        randomID("fc_xrouter"),
			"call_id":   callID,
			"name":      stringFromAny(fn["name"]),
			"arguments": stringFromAny(fn["arguments"]),
			"status":    "completed",
		})
	}
	return out
}
