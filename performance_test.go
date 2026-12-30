package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 保留原有的两级优先级样本，计时只覆盖在线 resolve。
func BenchmarkTwoStagePlanScale(b *testing.B) {
	for _, size := range []int{10, 100, 1000} {
		b.Run("candidates_"+strconv.Itoa(size), func(b *testing.B) {
			cfg := buildScaleConfig(size)
			s := NewServer(cfg)
			body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
			req := withRequestID(httptest.NewRequest("POST", "/v1/chat/completions", nil), "bench")
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				d, err := s.resolve("auto", body, APIChat, req)
				if err != nil || d.Smart == nil {
					b.Fatalf("resolve failed: %v", err)
				}
			}
		})
	}
}

// StaticPlanScale 验证静态规划在 1000 候选下的耗时预算（测试而非 benchmark，
// 便于 CI 抓回归）；阈值宽松，只抓数量级退化。
func TestStaticPlanScalePerformance(t *testing.T) {
	for _, size := range []int{10, 100, 1000} {
		cfg := buildScaleConfig(size)
		body := map[string]any{"model": "auto", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
		start := time.Now()
		result, _ := StaticPlan(cfg, PlanRequest{ModelID: "auto", Body: body, APIKind: APIChat, Mode: ModePlan})
		elapsed := time.Since(start)
		if result.Err != nil {
			t.Fatalf("size=%d plan failed: %v", size, result.Err)
		}
		budget := time.Duration(size) * 200 * time.Microsecond
		if elapsed > budget {
			t.Fatalf("size=%d plan took %s, budget %s", size, elapsed, budget)
		}
		t.Logf("size=%d static plan %s", size, elapsed)
	}
}

func buildScaleConfig(models int) Config {
	return buildScaleAccountConfig(models, []int{100, 50})
}

// 每个逻辑 Model 都部署到同一组账号。按账号下标生成候选，固定输入顺序。
func buildScaleAccountConfig(models int, priorities []int) Config {
	up := "http://127.0.0.1:1"
	cfg := Config{
		Providers: map[string]ProviderSpec{"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}}},
		Accounts:  map[string]UpstreamAccountSpec{},
		Models:    map[string]ModelSpec{},
		Targets:   map[string]TargetSpec{},
		Routes:    map[string]RouteConfig{},
	}
	accounts := make([]string, len(priorities))
	for i, priority := range priorities {
		accounts[i] = fmt.Sprintf("acct-%c", 'a'+i)
		cfg.Accounts[accounts[i]] = UpstreamAccountSpec{Provider: "p", BaseURL: up, Credential: CredentialRef{Value: "k"}, Priority: priority, Weight: 100}
	}
	candidates := make([]string, 0, models*len(accounts))
	for i := 0; i < models; i++ {
		modelID := fmt.Sprintf("m%04d", i)
		quality := 0.3 + float64(i%50)/100
		cfg.Models[modelID] = ModelSpec{Quality: quality, Reliability: 0.95, LatencyMS: 1000, Capabilities: ModelCapabilitySpec{Chat: true}}
		for j, account := range accounts {
			targetID := fmt.Sprintf("%s-%c", modelID, 'a'+j)
			cfg.Targets[targetID] = TargetSpec{Model: modelID, Account: account, UpstreamModel: modelID, Protocol: "chat"}
			candidates = append(candidates, targetID)
		}
	}
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: candidates, MultiModel: "never"}
	cfg.applyDefaults()
	cfg.Runtime = cfg.Resolve()
	return cfg
}

func BenchmarkCoreScale(b *testing.B) {
	for _, models := range []int{10, 100, 1000} {
		for _, priorities := range [][]int{{100}, {100, 100, 100, 100}} {
			b.Run(fmt.Sprintf("models=%d/accounts=%d", models, len(priorities)), func(b *testing.B) {
				cfg := buildScaleAccountConfig(models, priorities)
				data, err := json.Marshal(cfg)
				if err != nil {
					b.Fatal(err)
				}
				targets := models * len(priorities)
				compiler := NewManifestCompiler()
				b.Run("Compile", func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(len(data)))
					for i := 0; i < b.N; i++ {
						result := compiler.Compile(data, "bench")
						if result.Err != nil || result.Snapshot == nil || len(result.Snapshot.Catalog.Targets) != targets {
							b.Fatalf("expected %d compiled targets, err=%v", targets, result.Err)
						}
					}
				})

				s := NewServer(cfg)
				body := twoStageBody()
				req := withRequestID(httptest.NewRequest("POST", "/v1/chat/completions", nil), "bench")
				d, err := s.resolve("auto", body, APIChat, req)
				if err != nil || d.Smart == nil || len(d.Smart.Models) != models || len(d.Smart.Eligibility.Eligible) != targets {
					b.Fatalf("expected %d models and %d eligible targets, err=%v", models, targets, err)
				}
				b.Run("Analyze", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						f, err := analyzeTwoStage(body, APIChat, d.Smart.Profile.Features)
						if err != nil || f.InputTokens == 0 {
							b.Fatalf("analyze failed: %v", err)
						}
					}
				})
				// 复用已分析的特征，单独测观测快照、筛选、排序和 TypedPlan 生成。
				b.Run("Plan", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						next := d
						ranked, err := s.planTwoStageAnalyzed(d.Route, body, APIChat, d.Controls, "", d.Smart.Seed, req, d.Smart.Features)
						if err != nil {
							b.Fatal(err)
						}
						next.Smart = ranked
						plan := s.planner.CompileResolvedPlan(next)
						if len(plan.Nodes) != models || plan.MaxCalls != targets {
							b.Fatalf("nodes=%d max_calls=%d", len(plan.Nodes), plan.MaxCalls)
						}
					}
				})
				plan := s.planner.CompileResolvedPlan(d)
				if len(plan.Nodes) != models || len(plan.Nodes[0].CandidateTargets) != len(priorities) {
					b.Fatal("unexpected primary deployment scope")
				}
				b.Run("SelectDeployment", func(b *testing.B) {
					b.ReportAllocs()
					node := &plan.Nodes[0]
					for i := 0; i < b.N; i++ {
						id, kind, _ := s.selectAutoDeployment(plan, node, APIChat, body, req, nil, "")
						if kind != APIChat || !stringInSlice(id, node.CandidateTargets) {
							b.Fatalf("invalid deployment %q (%s)", id, kind)
						}
					}
				})
			})
		}
	}
}

// 每轮共享一份请求账本。等所有尝试返回再释放租约，保证竞争结果与调度顺序无关。
func BenchmarkRequestBudgetContention(b *testing.B) {
	for _, n := range []int{2, 4, 8} {
		for _, tc := range []struct {
			name string
			cfg  RequestBudgetConfig
			want error
		}{
			{"calls", RequestBudgetConfig{MaxCalls: n / 2, MaxParallel: n}, ErrRequestBudget},
			{"parallel", RequestBudgetConfig{MaxCalls: n, MaxParallel: n / 2}, ErrUpstreamCapacity},
		} {
			b.Run(fmt.Sprintf("%s/fanout=%d", tc.name, n), func(b *testing.B) {
				s := NewUpstreamScheduler(SchedulerConfig{})
				ids, leases, errs := make([]string, n), make([]*Lease, n), make([]error, n)
				for j := range ids {
					ids[j] = strconv.Itoa(j)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					s.AcquireRequestBudget("bench", tc.cfg)
					start := make(chan struct{})
					var wg sync.WaitGroup
					wg.Add(n)
					for j := range ids {
						go func() {
							defer wg.Done()
							<-start
							leases[j], errs[j] = s.TryAcquireLeaseWithTokens(context.Background(), "bench", ids[j], "target", "account", "provider", WorkClassEssential, 1)
						}()
					}
					close(start)
					wg.Wait()
					for j, lease := range leases {
						switch {
						case lease != nil && errs[j] == nil:
							s.ReleaseLease(lease)
						case lease == nil && errs[j] == tc.want:
							continue
						default:
							b.Fatalf("attempt %d: lease=%v err=%v", j, lease, errs[j])
						}
					}
					if got := s.RemainingCalls("bench"); got != tc.cfg.MaxCalls-n/2 {
						b.Fatalf("remaining calls=%d", got)
					}
					s.ReleaseRequest("bench")
				}
				b.StopTimer()
				stats := s.Stats()
				want := int64(b.N) * int64(n/2)
				if stats["acquired"] != want || stats["released"] != want || stats["rejected"] != want || stats["active_leases"] != 0 || stats["active_requests"] != 0 {
					b.Fatal(stats)
				}
			})
		}
	}
}

func TestStreamRaceCancelResources(t *testing.T) {
	for _, n := range []int{2, 4, 8} {
		t.Run(fmt.Sprintf("fanout=%d", n), func(t *testing.T) {
			route := RouteConfig{Type: "mov", Flow: "parallel_race_max_output_v1", Candidates: []string{"one"}, Race: RaceConfig{Selection: "fastest_acceptable", Replicas: n}}
			s := NewServer(flowStreamConfig("http://127.0.0.1:1", route, map[string]APIKind{"one": APIChat}))
			s.SetEventSink(&NoopSink{})
			h := s.routes()
			var entered, exited atomic.Int32
			started, returned := make(chan struct{}), make(chan struct{})
			s.streamClient.Transport = cleanupTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if entered.Add(1) == int32(n) {
					close(started)
				}
				<-r.Context().Done()
				exited.Add(1)
				return nil, r.Context().Err()
			})
			// 只检查当前请求继承的标签，避免把进程内其他 goroutine 算作泄漏。
			hasWorkers := func() bool {
				var profile bytes.Buffer
				if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
					t.Fatal(err)
				}
				return bytes.Contains(profile.Bytes(), []byte(t.Name()))
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			watchdog := time.NewTimer(10 * time.Second)
			defer watchdog.Stop()
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"flow","messages":[],"stream":true}`))
			req.Header.Set("X-Request-ID", "bench")
			var before, active, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			go func() {
				defer close(returned)
				pprof.Do(ctx, pprof.Labels("request", t.Name()), func(ctx context.Context) {
					h.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
				})
			}()
			select {
			case <-started:
			case <-returned:
				t.Fatal("handler returned before full fanout")
			case <-watchdog.C:
				t.Fatalf("fanout stalled at %d/%d", entered.Load(), n)
			}
			runtime.ReadMemStats(&active)
			if s.scheduler.Stats()["active_leases"] != int64(n) || !hasWorkers() {
				t.Fatal("missing active leases or goroutine labels")
			}
			start := time.Now()
			cancel()
			select {
			case <-returned:
			case <-watchdog.C:
				t.Fatal("handler blocked after cancellation")
			}
			elapsed := time.Since(start)
			reviewWait(t, func() bool { return !hasWorkers() })
			stats := s.scheduler.Stats()
			admission := s.admission.Stats()
			if entered.Load() != int32(n) || exited.Load() != int32(n) || stats["acquired"] != int64(n) || stats["released"] != int64(n) ||
				stats["active_leases"] != 0 || stats["active_requests"] != 0 || stats["global_inflight"] != 0 || admission["global_inflight"] != 0 {
				t.Fatalf("entered=%d exited=%d stats=%v admission=%v", entered.Load(), exited.Load(), stats, admission)
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(s)
			t.Logf("fanout=%d cancel_to_return=%s exited=%d labeled_goroutines_after=0 leases_after=%d heap_bytes_before/active/after=%d/%d/%d", n, elapsed, exited.Load(), stats["active_leases"], before.HeapAlloc, active.HeapAlloc, after.HeapAlloc)
		})
	}
}
