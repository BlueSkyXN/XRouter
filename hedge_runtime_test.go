package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestHedgeWaitsForThresholdAndParallelSlot(t *testing.T) {
	for _, mode := range []string{"early failure", "busy primary", "cancel while waiting", "client error"} {
		t.Run(mode, func(t *testing.T) {
			const threshold = 80 * time.Millisecond
			var hits, active, peak atomic.Int32
			primaryFailed := make(chan struct{})
			started := time.Now()
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				n := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				hits.Add(1)
				if getString(b, "model") == "main" {
					switch mode {
					case "client error":
						http.Error(w, "invalid request", 400)
					case "busy primary":
						time.Sleep(2 * threshold)
						reviewCompletion(w, "main", "primary")
					default:
						http.Error(w, "try later", 503)
						close(primaryFailed)
					}
					return
				}
				if elapsed := time.Since(started); elapsed < threshold {
					t.Errorf("hedge started at %v before %v", elapsed, threshold)
				}
				reviewCompletion(w, "backup", "ok")
			}))
			defer up.Close()
			route := RouteConfig{Type: "mov", Flow: "hedged_race_v1", Candidates: []string{"main", "backup", "last"}, Parallelism: 1, HedgeThresholdMS: int(threshold / time.Millisecond)}
			s := NewServer(flowStreamConfig(up.URL, route, map[string]APIKind{"main": APIChat, "backup": APIChat, "last": APIChat}))
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if mode == "cancel while waiting" {
				go func() {
					select {
					case <-primaryFailed:
						time.Sleep(10 * time.Millisecond)
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			req := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(ctx)
			res, err := s.movHedgedRace(ctx, req, map[string]any{"messages": []any{}}, RouteDecision{Route: route})
			wantHits := int32(1)
			if mode == "early failure" {
				wantHits = 2
			}
			if hits.Load() != wantHits || peak.Load() != 1 || s.scheduler.Stats()["active_leases"] != 0 {
				t.Fatalf("mode=%s hits=%d peak=%d stats=%v", mode, hits.Load(), peak.Load(), s.scheduler.Stats())
			}
			switch mode {
			case "client error":
				if err != nil || res.Status != 400 {
					t.Fatalf("client error: status=%d err=%v", res.Status, err)
				}
			case "cancel while waiting":
				if err != context.Canceled {
					t.Fatalf("canceled hedge: %v", err)
				}
			default:
				if err != nil || res.Status != 200 {
					t.Fatalf("status=%d err=%v", res.Status, err)
				}
			}
		})
	}
}
