package main

import (
	"bytes"
	"encoding/json"
	"time"
)

// 只保留有界的当前 SSE 行和 usage，不缓存回答，不改变转发字节。
type streamUsageCapture struct {
	line           []byte
	overflow       bool
	usage          json.RawMessage
	responseStatus string
	start          time.Time // 请求起点；首个 data: 事件与它的差即 TTFT
	firstEvent     time.Time
	observer       *actorExcerpt
	streamError    bool
}

func newStreamUsageCapture(start time.Time) *streamUsageCapture {
	return &streamUsageCapture{start: start}
}

func (c *streamUsageCapture) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			if !c.overflow {
				c.parseLine()
			}
			c.line = c.line[:0]
			c.overflow = false
			continue
		}
		if !c.overflow {
			if len(c.line) < 64<<10 {
				c.line = append(c.line, b)
			} else {
				c.overflow = true
				c.line = c.line[:0]
			}
		}
	}
	return len(p), nil
}
func (c *streamUsageCapture) parseLine() {
	line := bytes.TrimSpace(c.line)
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	if c.firstEvent.IsZero() {
		c.firstEvent = time.Now()
	}
	line = bytes.TrimSpace(line[5:])
	var event struct {
		Type     string          `json:"type"`
		Error    json.RawMessage `json:"error"`
		Usage    json.RawMessage `json:"usage"`
		Response struct {
			Usage  json.RawMessage `json:"usage"`
			Status string          `json:"status"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if event.Type == "error" || (len(event.Error) != 0 && !bytes.Equal(event.Error, []byte("null"))) {
		c.streamError = true
	}
	if c.observer != nil {
		c.observer.observe(line, event.Type)
	}
	if status := terminalResponseStatus(event.Response.Status); status != "" && event.Type == "response."+status {
		c.responseStatus = status
	}
	usage := event.Usage
	if len(event.Response.Usage) > 0 {
		usage = event.Response.Usage
	}
	if len(usage) > 0 && !bytes.Equal(usage, []byte("null")) {
		c.usage = append(c.usage[:0], usage...)
	}
}

func terminalResponseStatus(status string) string {
	switch status {
	case "completed", "failed", "incomplete":
		return status
	default:
		return ""
	}
}

func observedResponseStatus(body []byte) string {
	var response struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &response) != nil {
		return ""
	}
	return terminalResponseStatus(response.Status)
}
func (c *streamUsageCapture) body() []byte {
	if len(c.usage) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]json.RawMessage{"usage": c.usage})
	return b
}

func (c *streamUsageCapture) result(res UpstreamResult, kind APIKind) UpstreamResult {
	res.observer, res.streamError = c.observer, c.streamError
	res.Body = c.body()
	res.Duration = time.Since(c.start)
	if kind == APIResponses {
		res.ResponseStatus = c.responseStatus
	}
	if !c.firstEvent.IsZero() {
		res.TTFT = c.firstEvent.Sub(c.start)
	}
	return res
}
