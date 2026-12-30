package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestBestOfNV2NumericKeys(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		equal bool
	}{
		{"1", "1.00", true},
		{"1", "1e0", true},
		{"-0.000", "0", true},
		{"-1250e-4", "-0.125", true},
		{"1e1000000", "100e999998", true},
		{"9007199254740993.00", "9007199254740993", true},
		{"9007199254740992", "9007199254740993", false},
		{"1.0000000000000000001", "1", false},
		{`{"b":12.30,"a":[1e3,true]}`, `{"a":[1000,true],"b":123e-1}`, true},
		{`"1"`, "1", false},
		{`{"n":"1"}`, `{"n":1}`, false},
		{"answer 1.00", "answer 1", false},
		{"two  words", "two words", true},
		{"1 2", "1", false},
	} {
		if (consistencyKey(tc.a) == consistencyKey(tc.b)) != tc.equal {
			t.Errorf("grouping %q with %q: want equal=%t", tc.a, tc.b, tc.equal)
		}
	}
}

func TestBestOfNV2SamplingAcrossBatches(t *testing.T) {
	for _, majority := range []bool{true, false} {
		t.Run(fmt.Sprintf("majority=%t", majority), func(t *testing.T) {
			var mu sync.Mutex
			temperatures := map[float64]bool{}
			samples, aggregations := 0, 0
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				dec := json.NewDecoder(r.Body)
				dec.UseNumber()
				if err := dec.Decode(&b); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				temp := numberFromAny(b["temperature"])
				if b["seed"] != json.Number("43") || numberFromAny(b["top_p"]) != 0.82 {
					t.Errorf("changed seed or top_p: %v", b)
				}
				if b["model"] == "agg" {
					aggregations++
					if temp != 0 {
						t.Errorf("sample settings leaked into reducer: %v", b)
					}
					reviewCompletion(w, "agg", "reduced")
					return
				}
				temperatures[temp] = true
				samples++
				text := strconv.Itoa(samples)
				if majority && samples <= 3 {
					text = []string{"1", "1.00", "1e0"}[samples-1]
				}
				reviewCompletion(w, "sample", text)
			}))
			defer up.Close()
			cfg := testConfigWithUpstream(up.URL, map[string]string{"sample": "sample", "agg": "agg"})
			cfg.Routes["best"] = RouteConfig{Type: "mov", Flow: "best_of_n_v2", Target: "sample", Aggregator: "agg", Parallelism: 1}
			s := NewServer(cfg)
			w := reviewPost(t, s.routes(), map[string]any{"model": "best", "messages": []any{}, "temperature": 0, "seed": 43, "top_p": 0.82})
			mu.Lock()
			defer mu.Unlock()
			want, agg := 5, 1
			if majority {
				want, agg = 3, 0
			}
			if w.Code != 200 || samples != want || aggregations != agg || len(temperatures) != want {
				t.Fatalf("status=%d samples=%d reducer=%d temperatures=%v", w.Code, samples, aggregations, temperatures)
			}
			if majority && (!strings.Contains(w.Body.String(), `"total_tokens":5`) || !strings.Contains(w.Body.String(), `"content":"1`)) {
				t.Fatalf("lost original completion: %s", w.Body.String())
			}
		})
	}
}
