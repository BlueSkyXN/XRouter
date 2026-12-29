package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestOptimizationRuneBoundaries(t *testing.T) {
	inputs := []string{"", "a", "架构😀abc", "e\u0301中文", "a\xffb\xfe中文", "\xed\xa0\x80abc", strings.Repeat("架构Ab", 4096)}
	rng := rand.New(rand.NewSource(31))
	for n := 0; n < 200; n++ {
		raw := make([]byte, rng.Intn(100))
		_, _ = rng.Read(raw)
		inputs = append(inputs, string(raw))
	}
	for _, text := range inputs {
		for _, limit := range []int{-1, 0, 1, 2, 3, 8, 64, 1024} {
			want := ""
			if limit > 0 {
				want = text
				if r := []rune(text); len(r) > limit {
					want = string(r[:limit]) + "\n[truncated]"
				}
			}
			if got := truncateRunes(text, limit); got != want {
				t.Fatalf("truncate %q/%d: %q != %q", text, limit, got, want)
			}
		}
		for _, max := range []int{0, 1, 3, 64, 1024} {
			for _, min := range []int{0, 1, 5, 128} {
				p := NewPrefixCacheStore(PrefixCacheConfig{HashSalt: "parity-salt", PrefixChars: max, MinPrefixChars: min})
				body := map[string]any{"input": text}
				got, ok := p.PrefixKey(body, APIResponses, RouteConfig{}, XRouterControls{})
				runes := []rune(text)
				wantOK := len(runes) >= min
				if ok != wantOK {
					t.Fatalf("prefix acceptance %q min=%d max=%d", text, min, max)
				}
				if !ok {
					continue
				}
				if len(runes) > max {
					runes = runes[:max]
				}
				// 键材料包含请求结构签名（tools/tool_choice/roles）。
				sum := sha256.Sum256([]byte("parity-salt\x00" + string(runes) + "\x00" + requestShape(body, APIResponses)))
				if want := hex.EncodeToString(sum[:]); got != want {
					t.Fatalf("prefix value %q min=%d max=%d", text, min, max)
				}
			}
		}
	}
}

func TestOptimizationKeywordMatching(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	words := []string{"", " ", "target", "OTHER", "sql", "DEBUG", "架构", "İ", "Σ", "ς", "K", " K "}
	list := func() []string {
		out := make([]string, rng.Intn(4))
		for i := range out {
			out[i] = words[rng.Intn(len(words))]
		}
		return out
	}
	for i := 0; i < 2000; i++ {
		target := ResolvedTarget{Tags: list()}
		name := words[rng.Intn(len(words))]
		text := strings.Join(list(), " ")
		rules := make([]KeywordRule, rng.Intn(5))
		wantScore, wantAllowed := 0.0, true
		for j := range rules {
			rule := KeywordRule{Any: list(), All: list(), Targets: list(), Tags: list(), Require: rng.Intn(2) == 0, Boost: float64(rng.Intn(3)) / 10, Penalty: float64(rng.Intn(3)) / 100}
			rules[j] = rule
			if !ruleMatchesText(rule, strings.ToLower(text)) {
				continue
			}
			hasSelector := len(uniqueStrings(rule.Targets)) > 0 || len(uniqueStrings(rule.Tags)) > 0
			applies := !hasSelector
			for _, v := range rule.Targets {
				applies = applies || strings.TrimSpace(v) == name
			}
			for _, a := range rule.Tags {
				for _, b := range target.Tags {
					applies = applies || strings.ToLower(strings.TrimSpace(a)) == strings.ToLower(strings.TrimSpace(b))
				}
			}
			if rule.Require && (!hasSelector || !applies) {
				wantAllowed = false
			}
			if applies {
				boost := rule.Boost
				if boost == 0 {
					boost = 0.05
				}
				wantScore += boost - rule.Penalty
			}
		}
		matched := matchingKeywordRules(rules, text)
		if got := scoreKeywordMatches(matched, target, name); math.Float64bits(got) != math.Float64bits(wantScore) {
			t.Fatalf("score case %d: %g != %g", i, got, wantScore)
		}
		if got := requiredKeywordMatchesSatisfied(matched, target, name); got != wantAllowed {
			t.Fatalf("require case %d", i)
		}
		if keywordRuleScore(rules, target, name, text) != wantScore || targetSatisfiesRequiredKeywordRules(rules, target, name, text) != wantAllowed {
			t.Fatalf("compatibility entry points case %d", i)
		}
	}
}

func TestOptimizationScoreArithmetic(t *testing.T) {
	rng := rand.New(rand.NewSource(59))
	for i := 0; i < 4000; i++ {
		target := ResolvedTarget{Quality: rng.Float64(), Reliability: rng.Float64(), CostIn: rng.Float64() * 4, CostOut: rng.Float64() * 8, LatencyMS: rng.Float64() * 2000, Capabilities: CapabilityConfig{Tools: i%2 == 0, JSON: i%3 == 0, Vision: i%5 == 0}}
		features := requestFeatures{Complexity: rng.Float64(), NeedsTools: i%7 == 0, NeedsJSON: i%11 == 0, NeedsVision: i%13 == 0}
		route := RouteConfig{Objective: []string{"balanced", "quality", "cost", "latency"}[i%4]}
		w := defaultSmartWeights(route.Objective, route.Weights)
		cache, judge, sticky := rng.Float64(), rng.Float64(), i%2 == 0
		q, c, l, rel, cap := clamp01(target.Quality), 1-math.Min(1, (target.CostIn+target.CostOut)/12), 1-math.Min(1, target.LatencyMS/2000), clamp01(target.Reliability), capabilityFitScoreWithFeatures(target, features)
		// The deployed expression uses this order; a mathematically equivalent reordering can change ties.
		want := w.Quality*q + w.Cost*c + w.Latency*l + w.Reliability*rel + w.Capability*cap + w.Cache*cache + w.Judge*judge
		if sticky {
			want += w.Sticky
		}
		contribution := map[string]float64{"complexity": 0.12 * features.Complexity * q}
		want += contribution["complexity"]
		got := scoreTargetV3WithFeatures(target, route, route.Objective, features.Complexity, 12, 2000, cache, judge, sticky, features)
		explained := sharedScoreBreakdown(target, w, features.Complexity, 12, 2000, cache, judge, sticky, features, nil)
		// Ranking and explanation must stay bit-identical to each other. Against the
		// inline oracle, allow at most 1 ULP: the compiler may fuse multiply-add
		// chains differently in this test body than in targetScore, which can shift
		// the final bit without any arithmetic reordering in the source.
		withinOneULP := func(a, b float64) bool { return a == b || math.Nextafter(a, b) == b }
		if got != explained.Total || !withinOneULP(got, want) || !withinOneULP(explained.Total, want) {
			t.Fatalf("formula case %d: %g/%g != %g", i, got, explained.Total, want)
		}
		if len(explained.Components) != 9 || explained.Components["complexity"] != contribution["complexity"] {
			t.Fatalf("explanation changed: %+v", explained)
		}
	}
}

func TestOptimizationPrefixResolver(t *testing.T) {
	// A sorted traversal is an independent oracle for longest-prefix and tie behavior.
	oracle := func(routes map[string]RouteConfig, model string) (RouteConfig, string, bool) {
		if route, ok := routes[model]; ok {
			return route, model, true
		}
		names := make([]string, 0, len(routes))
		for name := range routes {
			names = append(names, name)
		}
		sort.Strings(names)
		bestName, bestLen := "", -1
		var best RouteConfig
		for _, name := range names {
			route := routes[name]
			prefixes := append([]string{}, route.MatchPrefixes...)
			if strings.HasSuffix(name, "*") {
				prefixes = append(prefixes, strings.TrimSuffix(name, "*"))
			}
			for _, prefix := range prefixes {
				prefix = strings.TrimSpace(prefix)
				if prefix != "" && strings.HasPrefix(model, prefix) && (len(prefix) > bestLen || (len(prefix) == bestLen && (bestName == "" || name < bestName))) {
					bestName, bestLen, best = name, len(prefix), route
				}
			}
		}
		if bestName != "" {
			return best, bestName, true
		}
		return RouteConfig{}, "", false
	}
	rng := rand.New(rand.NewSource(71))
	for i := 0; i < 1000; i++ {
		routes := map[string]RouteConfig{}
		for j := 0; j < 15; j++ {
			name := fmt.Sprintf("route-%d", j)
			if j == 0 {
				name = ""
			}
			if j > 0 && j%3 == 0 {
				name += "*"
			}
			routes[name] = RouteConfig{Target: fmt.Sprint(j), MatchPrefixes: []string{[]string{"m", "model/", " model/a ", "model/b", " ", ""}[rng.Intn(6)]}}
		}
		for _, model := range []string{"", "route-1", "route-3/x", "model/a/xx", "model/b", "other"} {
			want, wn, wo := oracle(routes, model)
			got, gn, goOK := ResolveRouteFromConfig(routes, model)
			if wn != gn || wo != goOK || !reflect.DeepEqual(want, got) {
				t.Fatalf("resolver case %d %q: %s/%v != %s/%v", i, model, gn, goOK, wn, wo)
			}
		}
	}
}

func TestOptimizationKeywordExtraction(t *testing.T) {
	text := `the that this these those architecture Architecture, analysis debug SQL into about from been being have were will would could should might must shall with they them then else when where what which whom whose 中文架构 cafe café İSTANBUL`
	want := []string{"analysis", "architecture", "cafe", "café", "debug", "istanbul", "中文架构"}
	if got := extractKeywords(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("keywords: %#v", got)
	}
	if got := extractKeywords(""); got == nil || len(got) != 0 {
		t.Fatalf("empty keywords must remain []: %#v", got)
	}
}

type leanBlockingWriter struct {
	header           http.Header
	entered, release chan struct{}
}

func (w *leanBlockingWriter) Header() http.Header { return w.header }
func (w *leanBlockingWriter) WriteHeader(int)     {}
func (w *leanBlockingWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return len(p), nil
}

func TestOptimizationMetricsSlowReader(t *testing.T) {
	m := NewMetrics()
	m.Record("route", "target", 200, time.Millisecond)
	w := &leanBlockingWriter{header: make(http.Header), entered: make(chan struct{}), release: make(chan struct{})}
	served := make(chan struct{})
	recorded := make(chan struct{})
	go func() { m.Handler(w, httptest.NewRequest("GET", "/metrics", nil)); close(served) }()
	defer func() { close(w.release); <-served; <-recorded }()
	<-w.entered
	go func() { m.Record("route", "target", 200, time.Millisecond); close(recorded) }()
	select {
	case <-recorded:
	case <-time.After(time.Second):
		t.Error("a slow metrics response blocks routing statistics updates")
	}
}

func TestOptimizationMetricsWireFormat(t *testing.T) {
	m := NewMetrics()
	m.Record("b", "target", 200, 3*time.Millisecond)
	m.Record("a", "target", 503, 2*time.Millisecond)
	w := httptest.NewRecorder()
	m.Handler(w, httptest.NewRequest("GET", "/metrics", nil))
	want := "# HELP xrouter_requests_total Total upstream attempts by route, target, and status class.\n# TYPE xrouter_requests_total counter\nxrouter_requests_total{route=\"a\",target=\"target\",status=\"5xx\"} 1\nxrouter_requests_total{route=\"b\",target=\"target\",status=\"2xx\"} 1\n# HELP xrouter_upstream_latency_seconds_sum Sum of upstream latency.\n# TYPE xrouter_upstream_latency_seconds_sum counter\nxrouter_upstream_latency_seconds_sum{route=\"a\",target=\"target\",status=\"5xx\"} 0.002000\nxrouter_upstream_latency_seconds_sum{route=\"b\",target=\"target\",status=\"2xx\"} 0.003000\n"
	if w.Code != 200 || w.Body.String() != want || w.Header().Get("Content-Type") != "text/plain; version=0.0.4" {
		t.Fatalf("metrics response changed: %d %s", w.Code, w.Body.String())
	}
}

type leanJSONMarshaler string

func (v leanJSONMarshaler) MarshalJSON() ([]byte, error) { return []byte(v), nil }

func TestOptimizationCompactJSON(t *testing.T) {
	values := []any{nil, true, " a b ", "<>&", json.Number("1e9"), map[string]any{"a": []any{1, "x y", true}}, json.RawMessage(` { "a" : [1, 2] } `), leanJSONMarshaler(` { "b" : " x ", "a" : 1 } `), leanJSONMarshaler(`invalid`), math.NaN()}
	for _, value := range values {
		raw, err := json.Marshal(value)
		var want string
		if err != nil {
			want = fmt.Sprint(value)
		} else {
			var buf bytes.Buffer
			if err := json.Compact(&buf, raw); err != nil {
				want = string(raw)
			} else {
				want = buf.String()
			}
		}
		if got := compactJSON(value); got != want {
			t.Fatalf("%T: %q != %q", value, got, want)
		}
	}
}

func TestOptimizationNthAvailable(t *testing.T) {
	cases := [][][]string{nil, {nil}, {{"a", "a", " b "}, {"b", "c"}}, {{"", " "}, {"中文", "中文", "Σ", "ς"}}}
	for _, lists := range cases {
		var flat []string
		for _, list := range lists {
			flat = append(flat, list...)
		}
		flat = uniqueStrings(flat)
		for n := -1; n < len(flat)+2; n++ {
			want := ""
			if n >= 0 && n < len(flat) {
				want = flat[n]
			}
			if got := nthAvailable(n, lists...); got != want {
				t.Fatalf("n=%d %#v: %q != %q", n, lists, got, want)
			}
		}
	}
}

func TestOptimizationPrefixInvalidConstructorLimit(t *testing.T) {
	// Compiled configs disallow this limit; direct constructors historically panic only after the minimum-length check.
	for _, tc := range []struct {
		text    string
		minimum int
		panics  bool
	}{{"", 0, true}, {"a", 0, true}, {"a", 5, false}} {
		p := NewPrefixCacheStore(PrefixCacheConfig{HashSalt: "salt", PrefixChars: -1, MinPrefixChars: tc.minimum})
		panicked := false
		func() {
			defer func() { panicked = recover() != nil }()
			_, _ = p.PrefixKey(map[string]any{"input": tc.text}, APIResponses, RouteConfig{}, XRouterControls{})
		}()
		if panicked != tc.panics {
			t.Fatalf("%+v: panic=%v", tc, panicked)
		}
	}
}

func TestOptimizationCandidateSliceOwnership(t *testing.T) {
	cfg, route, body := leanRoutingFixture(4)
	server := NewServer(cfg)
	backing := []string{"sentinel-c", "sentinel-b", "sentinel-a", "sentinel-d"}
	original := append([]string(nil), backing...)
	route.Candidates = backing[:0]
	_ = server.routeCandidates(route, body, APIChat, "", httptest.NewRequest("POST", "/v1/chat/completions", nil), XRouterControls{DryRun: true})
	if !reflect.DeepEqual(backing, original) {
		t.Fatalf("candidate backing array mutated: %#v", backing)
	}
}
