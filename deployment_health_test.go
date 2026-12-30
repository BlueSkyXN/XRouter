package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestAutoRetryKeepsLastHTTPResponseWhenNextModelIsCoolingDown(t *testing.T) {
	const limited = `{"error":{"message":"slow down"}}`
	for _, kind := range []APIKind{APIChat, APIResponses} {
		for _, stream := range []bool{false, true} {
			for _, shared := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%v/shared=%v", kind, stream, shared), func(t *testing.T) {
					cfg, other, primary := twoStageCluster(t, autoSuccess, func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Retry-After", "60")
						w.WriteHeader(http.StatusTooManyRequests)
						io.WriteString(w, limited)
					})
					fallback := "fast"
					if shared {
						fallback = "fast-replica"
					}
					rt := cfg.Routes["auto"]
					rt.Candidates = []string{"deep", fallback}
					cfg.Routes["auto"] = rt
					for _, id := range rt.Candidates {
						v := cfg.Targets[id]
						v.Protocol = string(kind)
						cfg.Targets[id] = v
					}
					cfg.Runtime = cfg.Resolve()
					body := twoStageBody()
					if kind == APIResponses {
						body = map[string]any{"model": "auto", "input": "hello"}
					}
					body["stream"] = stream
					s := NewServer(cfg)
					w := postAutoRequest(t, s, kind, body)
					if primary.Load() != 1 || s.scheduler.Stats()["active_leases"] != 0 {
						t.Fatalf("primary=%d stats=%v", primary.Load(), s.scheduler.Stats())
					}
					if shared {
						if w.Code != 429 || w.Header().Get("Retry-After") != "60" || w.Body.String() != limited || w.Header().Get("x-xrouter-target") != "deep" || other.Load() != 0 {
							t.Fatalf("lost upstream response: status=%d header=%v body=%s other=%d", w.Code, w.Header(), w.Body.String(), other.Load())
						}
					} else if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast" || other.Load() != 1 {
						t.Fatalf("healthy alternative was skipped: status=%d target=%s other=%d", w.Code, w.Header().Get("x-xrouter-target"), other.Load())
					}
				})
			}
		}
	}
}

// 普通请求在冷却前获得租约，却在半开探针启动后才完成。成功和失败都只能
// 记到各自的尝试统计，不能抢先给探针下结论。
func TestOnlyProbeLeaseMayFinishHalfOpenAttempt(t *testing.T) {
	for _, oldStatus := range []int{200, 503} {
		for _, probeStatus := range []int{200, 503, 0} {
			t.Run(fmt.Sprintf("old=%d/probe=%d", oldStatus, probeStatus), func(t *testing.T) {
				cfg, _, _ := twoStageCluster(t, nil, nil)
				s := NewServer(cfg)
				health := s.deployment.health["acct-fast"]
				ctx := context.Background()
				acquire := func() (*Lease, error) {
					l, _, err := s.acquireTargetLease(ctx, "fast", APIChat, twoStageBody(), WorkClassEssential)
					return l, err
				}
				old, err := acquire()
				if err != nil || old.heldProbe {
					t.Fatalf("invalid ordinary lease %v %v", old, err)
				}
				health.RecordFailure(true, time.Minute)
				health.mu.Lock()
				health.CooldownUntil = time.Now().Add(-time.Second)
				health.mu.Unlock()
				probe, err := acquire()
				if err != nil || !probe.heldProbe {
					t.Fatalf("missing half-open lease %v %v", probe, err)
				}
				s.finishTargetLease(ctx, old, UpstreamResult{UpstreamAttempted: true, Status: oldStatus})
				health.mu.RLock()
				held, opened, cooling, requests := health.probeHeld, health.BreakerOpen, health.InCooldown, health.TotalRequests
				health.mu.RUnlock()
				if !held || opened || !cooling || requests != 2 {
					t.Fatalf("late result changed probe: held=%v opened=%v cooling=%v total=%d", held, opened, cooling, requests)
				}
				if extra, err := acquire(); err == nil {
					t.Fatalf("second probe admitted: %+v", extra)
				}
				res := UpstreamResult{UpstreamAttempted: true, Status: probeStatus}
				if probeStatus == 0 {
					res.Err = context.Canceled
				}
				s.finishTargetLease(ctx, probe, res)
				next, err := acquire()
				if probeStatus == 503 {
					if err == nil || health.IsAvailable() {
						t.Fatal("failed probe did not reopen breaker")
					}
				} else {
					if err != nil || next.heldProbe != (probeStatus == 0) {
						t.Fatalf("unexpected next lease %+v err=%v", next, err)
					}
					s.finishTargetLease(ctx, next, UpstreamResult{UpstreamAttempted: true, Status: 200})
				}
				if stats := s.scheduler.Stats(); stats["active_leases"] != 0 {
					t.Fatal(stats)
				}
			})
		}
	}
}
