package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestReviewPreviewNeverExecutes(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()
	c := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m"})
	s := NewServer(c)
	p := &TypedPlan{PlanID: "test", PlanType: "direct", MaxCalls: 1, Nodes: []PlanNode{{NodeID: "primary", NodeType: "invoke", TargetID: "a"}}}
	r := s.executor.Execute(context.Background(), p, map[string]any{"model": "a", "messages": []any{}}, APIChat, nil, ExecModePreview)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if calls.Load() != 0 {
		t.Fatalf("preview made %d upstream calls", calls.Load())
	}
}
func TestReviewNonRetryableDoesNotFallback(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"message":"bad request"}}`))
	}))
	defer upstream.Close()
	c := testConfigWithUpstream(upstream.URL, map[string]string{"a": "m1", "b": "m2"})
	c.Routes["direct"] = RouteConfig{Type: "direct", Target: "a", Fallbacks: []string{"b"}}
	s := NewServer(c)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	s.handleDirectLike(w, r, map[string]any{"model": "direct"}, RouteDecision{RouteName: "direct", Route: c.Routes["direct"], TargetNames: []string{"a", "b"}}, APIChat)
	if calls.Load() != 1 {
		t.Fatalf("non-retryable failure made %d calls", calls.Load())
	}
}
func TestReviewBreakerRecoversAfterCooldown(t *testing.T) {
	h := NewAccountHealth("a", "p")
	h.BreakerThreshold = 1
	h.CooldownMS = -1
	h.BreakerResetMS = -1
	h.RecordFailure(true)
	if !h.IsAvailable() {
		t.Fatal("breaker remains permanently unavailable after cooldown")
	}
}
