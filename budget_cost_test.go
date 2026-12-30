package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCostSettlementNeedsBothUsageComponents(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		wantCost    int64
		wantTotal   int
	}{
		{"absent", "null", 10, -1},
		{"chat input only", `{"prompt_tokens":1}`, 10, -1},
		{"chat output only", `{"completion_tokens":1}`, 10, -1},
		{"responses input only", `{"input_tokens":1}`, 10, -1},
		{"responses output only", `{"output_tokens":1}`, 10, -1},
		{"total without split", `{"total_tokens":4,"input_tokens":3}`, 10, 4},
		{"mixed dialect", `{"input_tokens":1,"completion_tokens":2}`, 10, -1},
		{"negative", `{"prompt_tokens":1,"completion_tokens":-1}`, 10, -1},
		{"invalid total", `{"total_tokens":-1,"input_tokens":1,"output_tokens":1}`, 10, -1},
		{"inconsistent total", `{"total_tokens":9,"input_tokens":1,"output_tokens":1}`, 10, 9},
		{"chat", `{"prompt_tokens":2,"completion_tokens":3}`, 3, 5},
		{"responses", `{"input_tokens":2,"output_tokens":3,"total_tokens":5}`, 3, 5},
		{"explicit zero", `{"prompt_tokens":0,"completion_tokens":0}`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfigWithUpstream("http://127.0.0.1", map[string]string{"t": "m"})
			target := cfg.Targets["t"]
			target.Pricing = PricingSpec{CostOut: 1, Currency: "USD"}
			cfg.Targets["t"] = target
			account := cfg.Accounts["p-main"]
			account.TPM = 1000
			cfg.Accounts["p-main"] = account
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			s.scheduler.AcquireRequestBudget("req", RequestBudgetConfig{MaxRequestCostMilli: 10})
			ctx := context.WithValue(context.Background(), scheduleCtxKey{}, "req")
			lease, _, err := s.acquireTargetLease(ctx, "t", APIChat, map[string]any{"max_tokens": 10}, WorkClassEssential)
			if err != nil {
				t.Fatal(err)
			}
			reserved := lease.reservedTokens
			res := UpstreamResult{Status: 200, Body: []byte(`{"usage":` + tc.usage + `}`)}
			s.finishTargetLease(ctx, lease, res)
			if _, cost := s.scheduler.CostBudget("req"); cost != tc.wantCost {
				t.Errorf("cost=%d want=%d", cost, tc.wantCost)
			}
			total := knownTotalTokens(res.Body)
			if tc.wantTotal < 0 {
				if total != nil || lease.reservedTokens != reserved {
					t.Errorf("partial usage settled as %d tokens (reserved %d)", lease.reservedTokens, reserved)
				}
			} else if total == nil || *total != int64(tc.wantTotal) || lease.reservedTokens != tc.wantTotal {
				t.Errorf("wrong total, lease=%d want=%d", lease.reservedTokens, tc.wantTotal)
			}
		})
	}
}

func TestCostCapUsesPreparedOutputBound(t *testing.T) {
	for _, tc := range []struct {
		name              string
		kind              APIKind
		defaults, request map[string]any
		want              int32
	}{
		{"target default", APIChat, map[string]any{"max_tokens": 2500}, nil, 0},
		{"client wins same key", APIChat, map[string]any{"max_tokens": 2500}, map[string]any{"max_tokens": 10}, 1},
		{"other chat cap", APIChat, map[string]any{"max_completion_tokens": 2500}, map[string]any{"max_tokens": 10}, 0},
		{"conflicting bounds", APIChat, map[string]any{"max_tokens": 2500}, map[string]any{"max_completion_tokens": 10}, 0},
		{"responses", APIResponses, map[string]any{"max_output_tokens": 2500}, nil, 0},
		{"responses override", APIResponses, map[string]any{"max_output_tokens": 2500}, map[string]any{"max_output_tokens": 10}, 1},
		{"multiple choices", APIChat, map[string]any{"n": 2}, map[string]any{"max_tokens": 800}, 0},
		{"malformed", APIChat, nil, map[string]any{"max_tokens": 1.5}, 0},
		{"oversized", APIChat, nil, map[string]any{"max_tokens": json.Number("9223372036854775808")}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var got map[string]any
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || requestOutputTokenCap(got, tc.kind) != 10 {
					t.Errorf("unexpected wire body: %v %v", got, err)
				}
				fmt.Fprint(w, `{"status":"completed"}`)
			}))
			defer up.Close()
			cfg := testConfigWithUpstream(up.URL, map[string]string{"t": "m"})
			target := cfg.Targets["t"]
			target.Pricing = PricingSpec{CostOut: 1}
			target.Protocol = string(tc.kind)
			target.ExtraBody = tc.defaults
			cfg.Targets["t"] = target
			cfg.Runtime = cfg.Resolve()
			s := NewServer(cfg)
			s.scheduler.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 1, MaxRequestCostMilli: 1500})
			ctx := context.WithValue(context.Background(), scheduleCtxKey{}, "req")
			res := s.callTargetWithLease(ctx, "t", tc.kind, tc.request, httptest.NewRequest("POST", "/", nil), WorkClassEssential)
			if calls.Load() != tc.want || (res.Err == nil) != (tc.want == 1) || s.scheduler.RemainingCalls("req") != 1-int(tc.want) {
				t.Fatalf("calls=%d remaining=%d err=%v", calls.Load(), s.scheduler.RemainingCalls("req"), res.Err)
			}
		})
	}
}

func TestCostCurrencyAndOverflow(t *testing.T) {
	for _, capMilli := range []int64{0, 100} {
		cfg := testConfigWithUpstream("http://127.0.0.1", map[string]string{"a": "a", "b": "b", "c": "c"})
		for name, currency := range map[string]string{"a": "EUR", "b": "USD", "c": "EUR"} {
			v := cfg.Targets[name]
			v.Pricing = PricingSpec{Currency: currency, CostOut: 1}
			cfg.Targets[name] = v
		}
		cfg.Runtime = cfg.Resolve()
		s := NewServer(cfg)
		ctx := context.WithValue(context.Background(), scheduleCtxKey{}, "req")
		s.scheduler.AcquireRequestBudget("req", RequestBudgetConfig{MaxCalls: 3, MaxRequestCostMilli: capMilli})
		for _, id := range []string{"a", "b", "c"} {
			lease, _, err := s.acquireTargetLease(ctx, id, APIChat, map[string]any{"max_tokens": 10}, WorkClassEssential)
			if (err != nil) != (capMilli > 0 && id == "b") {
				t.Fatalf("cap=%d target=%s err=%v", capMilli, id, err)
			}
			s.scheduler.ReleaseLease(lease)
		}
		if _, cost := s.scheduler.CostBudget("req"); cost != 20 {
			t.Fatalf("mixed currencies in one ledger: %d", cost)
		}
	}
	if _, known := attemptCostMilli(ResolvedTarget{Pricing: PricingSpec{CostIn: 1e100}}, 1000, 0); known {
		t.Fatal("unrepresentable price considered known")
	}
	us := NewUpstreamScheduler(SchedulerConfig{})
	us.AcquireRequestBudget("req", RequestBudgetConfig{MaxRequestCostMilli: math.MaxInt64})
	if !us.ReserveCost("req", math.MaxInt64-1) || us.ReserveCost("req", 2) {
		t.Fatal("cost cap overflow")
	}
}

func TestManagedAutoBudgetUsesProfileCurrency(t *testing.T) {
	for _, currency := range []string{"EUR", "USD"} {
		t.Run(currency, func(t *testing.T) {
			s, cfg, _, calls := consoleFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reviewCompletion(w, "model", "ok") }))
			cfg.RoutingProfiles = map[string]RoutingProfile{"eu": {Version: twoStageVersion, Currency: "EUR"}}
			cfg.Routes["auto"] = RouteConfig{Type: "auto", Algorithm: twoStageVersion, Profile: "eu", Candidates: []string{"t"}, MultiModel: "never"}
			target := cfg.Targets["t"]
			target.Pricing = PricingSpec{Currency: currency, CostOut: 1}
			cfg.Targets["t"] = target
			cfg.Services = map[string]ServiceSpec{"public": {Route: "auto", Targets: []string{"t"}, MaxCalls: 1, MaxRequestCostMilli: 10}}
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.ApplyManifest(raw, "cost-profile"); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, signedManagedRequest(t, s, "/v1/chat/completions", map[string]any{"model": "auto", "max_tokens": 10, "messages": []any{}}, nil))
			if (w.Code == 200) != (currency == "EUR") || (calls.Load() == 1) != (currency == "EUR") {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
			}
		})
	}
}
