package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

const maxFirstStreamEvent = 64 << 10

var errFirstStreamEvent = errors.New("upstream did not send a valid first SSE event")

// 首事件由空行结束，可能跨多个 HTTP 分块。保留原始字节和预读数据，选定
// writer 后才透传。空行、注释和心跳都计入上限，不能单独触发选胜。
func firstStreamEvent(reader io.Reader, kind APIKind, limit int64) (io.Reader, error) {
	buffered := bufio.NewReader(reader)
	var prefix, data []byte
	var eventName string
	for {
		start := len(prefix)
		for {
			chunk, err := buffered.ReadSlice('\n')
			if int64(len(prefix)+len(chunk)) > limit {
				return nil, errFirstStreamEvent
			}
			prefix = append(prefix, chunk...)
			if err == bufio.ErrBufferFull {
				continue
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil, errFirstStreamEvent
				}
				return nil, err
			}
			break
		}
		line := bytes.TrimSuffix(prefix[start:len(prefix)-1], []byte("\r"))
		switch {
		case len(line) == 0:
			if len(data) == 0 {
				eventName = ""
				continue
			}
			if !linkedExtensions().Guard.FirstEvent(kind, eventName, data) {
				return nil, errFirstStreamEvent
			}
			return io.MultiReader(bytes.NewReader(prefix), buffered), nil
		case bytes.HasPrefix(line, []byte("data:")):
			data = append(data, bytes.TrimPrefix(line[5:], []byte(" "))...)
			data = append(data, '\n')
		case bytes.HasPrefix(line, []byte("event:")):
			eventName = string(bytes.TrimSpace(line[6:]))
		}
	}
}

// 只判断可观察的首事件结构。终态、usage 或完整参数需等到最后，不能由此推断。
func validFirstEvent(kind APIKind, eventName string, data []byte) bool {
	var event struct {
		Type     string `json:"type"`
		Error    any    `json:"error"`
		Response *struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  any    `json:"error"`
		} `json:"response"`
		Delta   string         `json:"delta"`
		Item    map[string]any `json:"item"`
		Part    map[string]any `json:"part"`
		Choices []struct {
			Delta struct {
				Role    string `json:"role"`
				Content string `json:"content"`
				Refusal string `json:"refusal"`
				Tools   []struct {
					ID       string `json:"id"`
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &event) != nil || event.Error != nil || eventName == "error" {
		return false
	}
	if kind == APIChat {
		if len(event.Choices) == 0 || event.Type == "error" {
			return false
		}
		for _, choice := range event.Choices {
			d := choice.Delta
			if choice.Finish != "" || (d.Role != "" && d.Role != "assistant") {
				return false
			}
			if d.Role == "assistant" || d.Content != "" || d.Refusal != "" {
				continue
			}
			if len(d.Tools) == 0 || d.Tools[0].ID == "" || d.Tools[0].Function.Name == "" {
				return false
			}
		}
		return true
	}
	if eventName != "" && eventName != "message" && eventName != event.Type {
		return false
	}
	switch event.Type {
	case "response.created", "response.in_progress":
		r := event.Response
		return r != nil && r.Error == nil && (r.Status == "in_progress" || r.Status == "queued" || (r.Status == "" && r.ID != ""))
	case "response.output_text.delta", "response.refusal.delta", "response.function_call_arguments.delta", "response.reasoning_summary_text.delta":
		return event.Delta != ""
	case "response.output_item.added":
		return getString(event.Item, "type") != ""
	case "response.content_part.added":
		return getString(event.Part, "type") != ""
	}
	return false
}
