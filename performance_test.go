package main

// performance_test.go 是 D06 的内核性能测量：10/100/1000 候选规模下测量
// 编译、一次特征分析 + 两阶段规划（静态，零上游调用）与执行期部署选择的
// 纯本地耗时。上游等待时间不计入；这是单机测量，不是模型质量或生产容量证明。
import (
	"fmt"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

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

// buildScaleConfig 构造 N 个逻辑 Model（每 Model 2 个账号部署）的目录。
func buildScaleConfig(models int) Config {
	up := "http://127.0.0.1:1"
	cfg := Config{
		Providers: map[string]ProviderSpec{"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat"}}},
		Accounts: map[string]UpstreamAccountSpec{
			"acct-a": {Provider: "p", BaseURL: up, Credential: CredentialRef{Value: "k"}, Priority: 100, Weight: 100},
			"acct-b": {Provider: "p", BaseURL: up, Credential: CredentialRef{Value: "k"}, Priority: 50, Weight: 100},
		},
		Models:  map[string]ModelSpec{},
		Targets: map[string]TargetSpec{},
		Routes:  map[string]RouteConfig{},
	}
	candidates := make([]string, 0, models*2)
	for i := 0; i < models; i++ {
		modelID := fmt.Sprintf("m%04d", i)
		quality := 0.3 + float64(i%50)/100
		cfg.Models[modelID] = ModelSpec{Quality: quality, Reliability: 0.95, LatencyMS: 1000, Capabilities: ModelCapabilitySpec{Chat: true}}
		for suffix, account := range map[string]string{"a": "acct-a", "b": "acct-b"} {
			targetID := modelID + "-" + suffix
			cfg.Targets[targetID] = TargetSpec{Model: modelID, Account: account, UpstreamModel: modelID, Protocol: "chat"}
			candidates = append(candidates, targetID)
		}
	}
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: candidates, MultiModel: "never"}
	cfg.applyDefaults()
	cfg.Runtime = cfg.Resolve()
	return cfg
}
