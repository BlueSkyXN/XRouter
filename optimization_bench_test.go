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

var leanFloat float64
var leanString string
var leanStrings []string
var leanBool bool

func leanRoutingFixture(n int) (Config, RouteConfig, map[string]any) {
	targets := make(map[string]ResolvedTarget, n)
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("target-%03d", i)
		targets[names[i]] = ResolvedTarget{Provider: "p", Model: names[i], Quality: float64(i%10) / 10,
			Reliability: 0.96, CostIn: float64(i+1) / 10, CostOut: 2, LatencyMS: float64(i+1) * 30,
			Capabilities: CapabilityConfig{Tools: true, JSON: true, Vision: true, Responses: true}, Tags: []string{"code", "general"}}
	}
	route := RouteConfig{Type: "auto", Kind: "auto", Candidates: names, MultiModel: "never", Objective: "balanced",
		KeywordRules: []KeywordRule{{Any: []string{"DEBUG", "sql"}, Tags: []string{"code"}, Boost: 0.12}, {All: []string{"架构"}, Targets: []string{names[0]}, Penalty: 0.03}}}
	cfg := minimalTestConfig(targets, map[string]RouteConfig{"smart": route, "direct": {Type: "direct", Target: names[0]}})
	cfg.PrefixCache.Enabled = false
	cfg.RequestOverrides.Enabled = true
	body := map[string]any{"model": "smart", "messages": []any{map[string]any{"role": "user", "content": strings.Repeat("DEBUG 架构 sql review code. ", 512)}}}
	return cfg, cfg.Routes["smart"], body
}

func BenchmarkLeanScore(b *testing.B) {
	target := ResolvedTarget{Quality: 0.8, Reliability: 0.99, CostIn: 1, CostOut: 3, LatencyMS: 200, Capabilities: CapabilityConfig{Tools: true}}
	route := RouteConfig{Objective: "balanced"}
	features := requestFeatures{NeedsTools: true, Complexity: 0.4}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		leanFloat = scoreTargetV3WithFeatures(target, route, "balanced", 0.4, 6, 1000, 0.5, 0.3, true, features)
	}
}

func BenchmarkLeanRouteCandidates(b *testing.B) {
	for _, n := range []int{16, 128} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			cfg, route, body := leanRoutingFixture(n)
			s := NewServer(cfg)
			req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				leanStrings = s.routeCandidates(route, body, APIChat, "", req, XRouterControls{DryRun: true})
			}
		})
	}
}

func BenchmarkLeanResolvePrefix(b *testing.B) {
	routes := make(map[string]RouteConfig, 256)
	for i := 0; i < 256; i++ {
		routes[fmt.Sprintf("route-%03d*", i)] = RouteConfig{Type: "direct", Target: fmt.Sprint(i), MatchPrefixes: []string{fmt.Sprintf("model/%03d/", i)}}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, leanString, leanBool = ResolveRouteFromConfig(routes, "model/127/latest")
	}
}

func BenchmarkLeanPrefixKey(b *testing.B) {
	for _, n := range []int{4096, 262144} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			p := NewPrefixCacheStore(PrefixCacheConfig{HashSalt: "fixed-test-salt", PrefixChars: 1024, MinPrefixChars: 128})
			c := XRouterControls{CachePrefixHint: strings.Repeat("架构Ab", n/4)}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				leanString, leanBool = p.PrefixKey(nil, APIChat, RouteConfig{}, c)
			}
		})
	}
}

func BenchmarkLeanTruncate(b *testing.B) {
	text := strings.Repeat("架构Ab", 65536)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		leanString = truncateRunes(text, 1024)
	}
}

func BenchmarkLeanExtractKeywords(b *testing.B) {
	text := strings.Repeat("The architecture requires careful review with benchmarks, testing and analysis. ", 32)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		leanStrings = extractKeywords(text)
	}
}

func BenchmarkLeanMetricsRecord(b *testing.B) {
	m := NewMetrics()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Record("route", "target", 200, time.Millisecond)
	}
}

type leanTransport struct{}

func (leanTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"test","choices":[{"message":{"role":"assistant","content":"test response"},"finish_reason":"stop"}],"usage":{"total_tokens":12}}`)), Request: r}, nil
}

func BenchmarkLeanGateway(b *testing.B) {
	for _, mode := range []string{"direct", "auto_dry_run"} {
		b.Run(mode, func(b *testing.B) {
			cfg, _, _ := leanRoutingFixture(16)
			s := NewServer(cfg)
			s.client.Transport = leanTransport{}
			s.SetEventSink(&NoopSink{})
			handler := s.routes()
			payload := `{"model":"direct","messages":[{"role":"user","content":"hello"}]}`
			if mode == "auto_dry_run" {
				payload = `{"model":"smart","messages":[{"role":"user","content":"DEBUG sql"}],"xrouter":{"dry_run":true}}`
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(payload))
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != 200 {
					b.Fatal(w.Code, w.Body.String())
				}
			}
		})
	}
}

func BenchmarkLeanCompactJSON(b *testing.B) {
	_, _, body := leanRoutingFixture(4)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		leanString = compactJSON(body)
	}
}

func BenchmarkLeanNthAvailable(b *testing.B) {
	one, two := []string{"", "a", "a", " b "}, []string{"a", "c", "d"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		leanString = nthAvailable(2, one, two)
	}
}

func BenchmarkLeanConfigResolve(b *testing.B) {
	cfg, _, _ := leanRoutingFixture(128)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cfg.Runtime = cfg.Resolve()
	}
}

func BenchmarkLeanStaticPlan(b *testing.B) {
	cfg, _, body := leanRoutingFixture(16)
	request := PlanRequest{RequestID: "benchmark", ModelID: "smart", Body: body, APIKind: APIChat, Mode: ModePlan}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, _ := StaticPlan(cfg, request)
		if result.Err != nil {
			b.Fatal(result.Err)
		}
	}
}
