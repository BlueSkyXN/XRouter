package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBudgetParallelBodiesShareOneLimit(t *testing.T) {
	const payload = "1234567890"
	for _, tc := range []struct {
		limit    int64
		accepted int
	}{{15, 1}, {30, 3}, {31, 3}} {
		t.Run(fmt.Sprint(tc.limit), func(t *testing.T) {
			var started atomic.Int32
			all := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if started.Add(1) == 3 {
					close(all)
				}
				select {
				case <-r.Context().Done():
					return
				case <-all:
				}
				io.WriteString(w, payload)
			}))
			defer up.Close()
			s := NewServer(testConfigWithUpstream(up.URL, map[string]string{"t": "m"}))
			s.scheduler.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 3, MaxIntermediateBytes: tc.limit})
			ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), scheduleCtxKey{}, "req"), 3*time.Second)
			defer cancel()
			results := make(chan UpstreamResult, 3)
			for i := 0; i < 3; i++ {
				go func() { results <- s.callTargetWithLease(ctx, "t", APIChat, nil, nil, WorkClassEssential) }()
			}
			accepted := 0
			for i := 0; i < 3; i++ {
				res := <-results
				if res.Err == nil && string(res.Body) == payload {
					accepted++
					continue
				}
				if !errors.Is(res.Err, ErrIntermediateSpace) || len(res.Body) != 0 {
					t.Fatalf("unexpected failed response: %+v", res)
				}
				if shouldRecordUpstreamHealth(ctx, res) {
					t.Error("local budget failure counted against upstream health")
				}
			}
			if accepted != tc.accepted || s.scheduler.Stats()["active_leases"] != 0 {
				t.Fatalf("accepted=%d stats=%v", accepted, s.scheduler.Stats())
			}
		})
	}
}

func TestBudgetPartialReadAndCancel(t *testing.T) {
	partial := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "slow") {
			io.WriteString(w, "12345")
			w.(http.Flusher).Flush()
			close(partial)
			<-r.Context().Done()
			return
		}
		io.WriteString(w, "1234567890")
	}))
	defer up.Close()
	s := NewServer(testConfigWithUpstream(up.URL, map[string]string{"slow": "slow", "fast": "fast"}))
	s.scheduler.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 3, MaxIntermediateBytes: 15})
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), scheduleCtxKey{}, "req"), 3*time.Second)
	defer cancel()
	slow, stop := context.WithCancel(ctx)
	defer stop()
	lease, target, err := s.acquireTargetLease(slow, "slow", APIChat, nil, WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan UpstreamResult, 1)
	go func() { done <- s.callLeasedTarget(slow, lease, target, APIChat, nil, nil) }()
	select {
	case <-partial:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	reviewWait(t, func() bool { return s.scheduler.RemainingIntermediateBytes(lease) == 10 })
	fast := s.callTargetWithLease(ctx, "fast", APIChat, nil, nil, WorkClassEssential)
	stop()
	got := <-done
	if fast.Err != nil || string(fast.Body) != "1234567890" || !errors.Is(got.Err, context.Canceled) || len(got.Body) != 0 {
		t.Fatalf("fast=%+v slow=%+v", fast, got)
	}
	if s.scheduler.RemainingIntermediateBytes(lease) != 0 || s.scheduler.Stats()["active_leases"] != 0 {
		t.Fatal("partial bytes refunded or lease leaked")
	}
	if _, _, err = s.acquireTargetLease(ctx, "fast", APIChat, nil, WorkClassEssential); !errors.Is(err, ErrIntermediateSpace) {
		t.Fatalf("exhausted request dispatched again: %v", err)
	}
}
