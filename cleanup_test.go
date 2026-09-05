package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestCleanupControlListPreservesPriorityAndOwnership(t *testing.T) {
	for _, lists := range [][][]string{
		nil, {nil, {}, {" ", "\t"}}, {{" a ", "a", "b"}, {"c"}}, {{""}, {" β ", "β", "B"}},
	} {
		var want []string
		for _, list := range lists {
			if len(uniqueStrings(list)) > 0 {
				want = uniqueStrings(list)
				break
			}
		}
		if got := firstNonEmptyList(lists...); !reflect.DeepEqual(got, want) {
			t.Fatalf("firstNonEmptyList(%#v)=%#v, want %#v", lists, got, want)
		}
	}
	input := []string{" a ", "a", "b", "unused"}
	out := firstNonEmptyList(input[:3])
	out[0] = "changed"
	out = append(out, "extra")
	if !reflect.DeepEqual(input, []string{" a ", "a", "b", "unused"}) {
		t.Fatal("normalization reused the caller's backing array")
	}
	if got, err := boundedControlList("targets", []string{"a", "b"}, 1); got != nil || err == nil || err.Error() != "request override targets has 2 entries, max 1" {
		t.Fatalf("changed over-limit result: %v, %v", got, err)
	}
}

func TestCleanupKeyMatching(t *testing.T) {
	keys := map[string]struct{}{"": {}, "valid": {}, "λ-key": {}}
	s := &Server{apiKeys: keys}
	a := &AdminAPI{adminKeys: keys}
	for _, token := range []string{"", "valid", "VALID", "valid ", " valid", "λ-key", "invalid", "valid\x00"} {
		want := token == "valid" || token == "λ-key"
		if s.validAPIKey(token) != want || a.validAdminKey(token) != want || keyMatches(token, keys) != want {
			t.Fatalf("matching changed for %q", token)
		}
	}
	if (&Server{}).validAPIKey("valid") || (&AdminAPI{}).validAdminKey("valid") {
		t.Fatal("empty key sets accepted a token")
	}
}

// This is the 48804dd formula, kept independent of the optimized implementation.
func cleanupOriginalTokenCount(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	words := len(strings.Fields(s))
	runes := utf8.RuneCountInString(s)
	cjk, other := 0, 0
	for _, r := range s {
		if unicode.IsSpace(r) {
			continue
		}
		if unicode.In(r, unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana) {
			cjk++
		} else {
			other++
		}
	}
	byChars := cjk + int(math.Ceil(float64(other)/4.0))
	if byChars <= 0 {
		byChars = int(math.Ceil(float64(runes) / 4.0))
	}
	if words > byChars {
		return words
	}
	return byChars
}

func TestCleanupTokenCountMatchesOriginal(t *testing.T) {
	check := func(text string) {
		t.Helper()
		if got, want := approxTokenCount(text), cleanupOriginalTokenCount(text); got != want {
			t.Fatalf("token count for %q: got %d, want %d", text, got, want)
		}
	}
	for _, text := range []string{"", " \t\n", "a b c", "汉字かなカナ한글", "é e\u0301 👨‍👩‍👧‍👦", "\xff a\x80\xe2", strings.Repeat("a ", 8192)} {
		check(text)
	}
	for _, whitespace := range []rune{' ', '\t', '\n', '\r', '\v', '\f', 0x85, 0xa0, 0x1680, 0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000} {
		check(string(whitespace))
		check("one" + string(whitespace) + "二" + string(whitespace) + "three")
	}
	rng := rand.New(rand.NewSource(48804))
	alphabet := []rune("abc汉字かなカナ한글é🙂 \t\r\n\u0085\u00a0\u2003\u200b\ufffd\x00")
	for i := 0; i < 2000; i++ {
		var b strings.Builder
		for n := rng.Intn(200); n > 0; n-- {
			if rng.Intn(8) == 0 {
				b.WriteByte(byte(rng.Intn(256)))
			} else {
				b.WriteRune(alphabet[rng.Intn(len(alphabet))])
			}
		}
		check(b.String())
	}
}

func TestCleanupReasoningTokenLookupPriority(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      int
	}{
		{"chat", `{"usage":{"completion_tokens_details":{"reasoning_tokens":7},"output_tokens_details":{"reasoning_tokens":8}},"nested":{"reasoning_output_tokens":99}}`, 7},
		{"responses", `{"usage":{"output_tokens_details":{"reasoning_tokens":8},"reasoning_output_tokens":9}}`, 8},
		{"usage", `{"usage":{"reasoning_output_tokens":9},"token_count":{"reasoning_output_tokens":10}}`, 9},
		{"token_count", `{"token_count":{"reasoning_output_tokens":10},"nested":{"reasoning_output_tokens":99}}`, 10},
		{"nested", `{"usage":{"completion_tokens_details":{"reasoning_tokens":0}},"nested":[{"Reasoning_Output_Tokens":11}]}`, 11},
		{"zero", `{"reasoning_output_tokens":0}`, 0},
		{"negative", `{"reasoning_output_tokens":-10}`, 0},
		{"negative_standard", `{"usage":{"completion_tokens_details":{"reasoning_tokens":-7},"output_tokens_details":{"reasoning_tokens":8}}}`, 8},
		{"wrong_type", `{"reasoning_output_tokens":"12"}`, 0},
		{"fraction", `{"usage":{"completion_tokens_details":{"reasoning_tokens":7.9}}}`, 7},
		{"invalid", `{`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := metricsFromResult(UpstreamResult{Status: 200, Body: []byte(tc.raw)}, RaceConfig{})
			if got.ReasoningTokens != tc.want {
				t.Fatalf("reasoning tokens=%d, want %d", got.ReasoningTokens, tc.want)
			}
		})
	}
}

func TestCleanupPoolValidationAndRouteCycles(t *testing.T) {
	cfg := testConfigWithUpstream("http://example.invalid/v1", map[string]string{"t": "m"})
	cfg.Pools = map[string]PoolSpec{"m": {Kind: "model_pool", Models: []string{"m"}}, "t": {Kind: "target_pool", Targets: []string{"t"}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := detectReferenceCycles(cfg); got != nil {
		t.Fatalf("model/target IDs are not pool edges: %v", got)
	}
	cfg.Pools["bad"] = PoolSpec{Kind: "target_pool", Targets: []string{"missing"}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), `pool "bad" references missing target "missing"`) {
		t.Fatalf("missing pool member was not rejected: %v", err)
	}
	cfg.Routes = map[string]RouteConfig{"b": {MoARoute: "a"}, "a": {MoARoute: "b"}, "unrelated": {MoARoute: "absent"}}
	want := []string{`route "a" has circular moa_route reference`, `route "b" has circular moa_route reference`}
	if got := detectReferenceCycles(cfg); !reflect.DeepEqual(got, want) {
		t.Fatalf("route-cycle detection changed: %v", got)
	}
}

type cleanupTransport func(*http.Request) (*http.Response, error)

func (f cleanupTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCleanupStrategyOrderAndInputOwnership(t *testing.T) {
	for _, flow := range []string{"serial_chain_relay_v1", "cascade_budget_v1", "serial_boundary_escalate_v1"} {
		t.Run(flow, func(t *testing.T) {
			cfg := testConfigWithUpstream("http://example.invalid/v1", map[string]string{"a": "a", "b": "b", "c": "c"})
			s := NewServer(cfg)
			var calls []string
			s.client.Transport = cleanupTransport(func(r *http.Request) (*http.Response, error) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				calls = append(calls, stringFromAny(body["model"]))
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"short"},"finish_reason":"length"}]}`))}, nil
			})
			candidates := []string{" b ", "a", "b", "unused"}
			references := []string{" c ", "b", "unused"}
			route := RouteConfig{Type: "mov", Flow: flow, Target: "a", Candidates: candidates[:3], References: references[:2], Fallbacks: []string{" b ", "c", "c"}, Aggregator: "b", Race: RaceConfig{MinVisibleTokens: 100}}
			body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "original"}}}
			before, _ := json.Marshal(body)
			_, err := s.executeMoVChat(context.Background(), httptest.NewRequest("POST", "/", nil), body, RouteDecision{Route: route, RouteName: "test"})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(calls, []string{"a", "b", "c"}) {
				t.Fatalf("unexpected calls: %v", calls)
			}
			after, _ := json.Marshal(body)
			if string(before) != string(after) || !reflect.DeepEqual(candidates, []string{" b ", "a", "b", "unused"}) || !reflect.DeepEqual(references, []string{" c ", "b", "unused"}) {
				t.Fatal("strategy mutated the original request or configuration slices")
			}
		})
	}
}

func TestCleanupVerifyEscalationPrompts(t *testing.T) {
	cfg := testConfigWithUpstream("http://example.invalid/v1", map[string]string{"primary": "primary", "verifier": "verifier", "final": "final"})
	s := NewServer(cfg)
	var calls []string
	draft := "Draft 汉字\nexact spacing  preserved"
	verdict := `{"pass":false,"reason":"needs detail"}`
	s.client.Transport = cleanupTransport(func(r *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		model := stringFromAny(body["model"])
		calls = append(calls, model)
		text := draft
		switch model {
		case "verifier":
			text = verdict
			want := "Verify the following answer. Return JSON only: {\"pass\":true|false,\"reason\":\"...\"}.\n\nANSWER:\n" + draft
			if got := body["messages"].([]any)[0].(map[string]any)["content"]; got != want {
				return nil, fmt.Errorf("unexpected verification prompt: %q", got)
			}
		case "final":
			text = "final answer"
			want := "The initial answer did not pass verification or verification failed. Produce a stronger final answer.\n\nINITIAL ANSWER:\n" + draft + "\n\nVERIFIER:\n" + verdict
			if got := body["messages"].([]any)[0].(map[string]any)["content"]; got != want {
				return nil, fmt.Errorf("unexpected escalation prompt: %q", got)
			}
		}
		raw, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": text}}}})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(raw)))}, err
	})
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "question"}}}
	res, err := s.movVerifyThenEscalate(context.Background(), httptest.NewRequest("POST", "/", nil), body, RouteDecision{Route: RouteConfig{Target: "primary", Judge: JudgeConfig{Target: "verifier"}, Aggregator: "final"}})
	if err != nil || res.Err != nil || res.TargetName != "final" || !reflect.DeepEqual(calls, []string{"primary", "verifier", "final"}) {
		t.Fatalf("escalation failed: result=%+v err=%v calls=%v", res, err, calls)
	}
}
