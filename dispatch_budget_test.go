package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func runBudgetRequest(t *testing.T, s *Server, kind APIKind, stream bool) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/chat/completions"
	body := map[string]any{"model": "flow", "stream": stream}
	if kind == APIResponses {
		path = "/v1/responses"
		body["input"] = "question"
	} else {
		body["messages"] = []any{map[string]any{"role": "user", "content": "question"}}
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, signedManagedRequest(t, s, path, body, nil))
	return w
}

func TestServiceDeadlineBeforeAndAfterCommit(t *testing.T) {
	for _, route := range []RouteConfig{
		{Type: "direct", Target: "one"},
		{Type: "auto", Algorithm: twoStageVersion, Candidates: []string{"one", "two"}, MultiModel: "never"},
		{Type: "mov", Flow: "dual_path_tool_acting_v2", Target: "one"},
	} {
		for _, kind := range []APIKind{APIChat, APIResponses} {
			for _, state := range []string{"buffered", "before-stream", "committed"} {
				t.Run(fmt.Sprintf("%s/%s/%s", route.Type, kind, state), func(t *testing.T) {
					first := streamChatStart
					if kind == APIResponses {
						first = streamResponseStart
					}
					budget := ServiceSpec{MaxCalls: 2, DeadlineMS: 120}
					s, calls := managedStreamFixture(t, route, map[string]APIKind{"one": kind, "two": kind}, budget, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.Copy(io.Discard, r.Body)
						if state == "committed" {
							w.Header().Set("Content-Type", "text/event-stream")
							io.WriteString(w, first)
							w.(http.Flusher).Flush()
						}
						select {
						case <-r.Context().Done():
						case <-time.After(3 * time.Second):
							t.Error("deadline did not cancel upstream")
						}
					}))
					sink := NewBoundedRecordingSink(20)
					s.SetEventSink(sink)
					w := runBudgetRequest(t, s, kind, state != "buffered")
					if state == "committed" {
						if w.Code != 200 || w.Body.String() != first {
							t.Errorf("committed stream changed: HTTP %d %q", w.Code, w.Body.String())
						}
					} else if w.Code != 504 || !strings.Contains(w.Body.String(), "request_deadline_exceeded") {
						t.Errorf("uncommitted response: HTTP %d %q", w.Code, w.Body.String())
					}
					events := sink.Events()
					final, ok := events[len(events)-1].(*RequestEvent)
					if !ok || final.FinalStatus != w.Code {
						t.Errorf("request status mismatch: %+v", final)
					}
					page, err := s.journal.Read(0, 10)
					if err != nil || calls.Load() != 1 || len(page.Records) != 2 || page.Records[1].Phase != "failed" {
						t.Errorf("calls=%d records=%+v err=%v", calls.Load(), page.Records, err)
					}
				})
			}
		}
	}
}
