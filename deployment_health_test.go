package main

import (
	"fmt"
	"io"
	"net/http"
	"testing"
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
