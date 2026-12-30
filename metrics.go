package main

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

type Metrics struct {
	// Runtime 视图共享计数及锁，评分观测按目标调用身份选择性共享。
	mu          *sync.Mutex
	counts      map[string]int64
	latency     map[string]time.Duration
	targetStats map[string]*TargetRuntimeStats
}

type TargetRuntimeStats struct {
	Samples             int
	SuccessEWMA         float64
	LatencyEWMA         time.Duration
	ConsecutiveFailures int
	CircuitOpenUntil    time.Time
	window              [128]targetObservation
	windowNext          int
	windowSize          int
	windowSuccesses     int
	totalP95MS          float64
	ttftP95MS           float64
	ttftSamples         int
}

type targetObservation struct {
	Success bool
	Latency time.Duration
	TTFT    time.Duration // 0 表示该样本没有流式首事件
}

const (
	maxMetricSeries         = 4096
	maxRuntimeTargetStats   = 1024
	circuitFailureThreshold = 3
	circuitCooldown         = 30 * time.Second
)

func NewMetrics() *Metrics {
	return &Metrics{mu: &sync.Mutex{}, counts: map[string]int64{}, latency: map[string]time.Duration{}, targetStats: map[string]*TargetRuntimeStats{}}
}

func sameEndpointHealthIdentity(before, after ResolvedEndpoint) bool {
	return before.ProviderID == after.ProviderID && before.AccountID == after.AccountID &&
		before.BaseURL == after.BaseURL && before.APIKey == after.APIKey &&
		reflect.DeepEqual(before.Headers, after.Headers) && reflect.DeepEqual(before.Supports, after.Supports)
}

func sameTargetHealthIdentity(before, after Config, id string) bool {
	// 与执行链共用解析，涵盖静态 Target、禁用目标和显式 passthrough。
	a, aOK := (&Server{cfg: before}).targetByName(id)
	b, bOK := (&Server{cfg: after}).targetByName(id)
	if !aOK || !bOK || a.Provider != b.Provider || a.AccountID != b.AccountID ||
		a.ModelID != b.ModelID || a.Model != b.Model || a.Protocol != b.Protocol ||
		!reflect.DeepEqual(a.ExtraBody, b.ExtraBody) {
		return false
	}
	aEndpoint, aOK := before.Runtime.Endpoints[a.AccountID]
	bEndpoint, bOK := after.Runtime.Endpoints[b.AccountID]
	return aOK && bOK && sameEndpointHealthIdentity(aEndpoint, bEndpoint)
}

// 仅在成功安装 runtime 时调用；旧请求仍持有旧视图，不能写入新身份的观测。
func (m *Metrics) forRuntime(before, after Config) *Metrics {
	unchanged := len(before.Runtime.Targets) == len(after.Runtime.Targets) && len(before.Runtime.Endpoints) == len(after.Runtime.Endpoints) &&
		normalizeUnknownModelPolicy(before.Routing.UnknownModelPolicy) == normalizeUnknownModelPolicy(after.Routing.UnknownModelPolicy) &&
		reflect.DeepEqual(before.Runtime.ByProvider, after.Runtime.ByProvider)
	for id := range before.Runtime.Targets {
		unchanged = unchanged && sameTargetHealthIdentity(before, after, id)
	}
	for id, endpoint := range before.Runtime.Endpoints {
		next, ok := after.Runtime.Endpoints[id]
		unchanged = unchanged && ok && sameEndpointHealthIdentity(endpoint, next)
	}
	if unchanged {
		return m
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := &Metrics{mu: m.mu, counts: m.counts, latency: m.latency, targetStats: map[string]*TargetRuntimeStats{}}
	for id, stats := range m.targetStats {
		if sameTargetHealthIdentity(before, after, id) {
			next.targetStats[id] = stats
		}
	}
	// 超出观测容量时仍按实际请求接纳新样本，不能让空占位挤掉活跃目标。
	if len(after.Runtime.Targets) > maxRuntimeTargetStats {
		return next
	}
	// 为尚未返回首个样本的不变目标共享空观测，保持刷新前后的晚到结果连续。
	ids := make([]string, 0, len(after.Runtime.Targets))
	for id := range after.Runtime.Targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if next.targetStats[id] != nil || !sameTargetHealthIdentity(before, after, id) || len(m.targetStats) >= maxRuntimeTargetStats {
			continue
		}
		stats := &TargetRuntimeStats{SuccessEWMA: 1}
		m.targetStats[id], next.targetStats[id] = stats, stats
	}
	return next
}

// 首次在途调用也要有可共享的观测槽，尤其是静态目录中不存在的透传目标。
func (m *Metrics) prepareTargetStats(target string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.targetStats[target] == nil && len(m.targetStats) < maxRuntimeTargetStats {
		m.targetStats[target] = &TargetRuntimeStats{SuccessEWMA: 1}
	}
}

func (m *Metrics) Record(route, target string, status int, d time.Duration) {
	m.record(route, target, status, d, 0, status, true)
}

// 执行计数与上游健康归因分开：取消或尚未发送的尝试不得使健康目标降权。
func (m *Metrics) RecordResult(ctx context.Context, route, target string, res UpstreamResult) {
	healthStatus := res.Status
	if res.Err != nil {
		healthStatus = 0
	}
	m.record(route, target, res.Status, res.Duration, res.TTFT, healthStatus, shouldRecordUpstreamHealth(ctx, res))
}

func (m *Metrics) record(route, target string, status int, d time.Duration, ttft time.Duration, healthStatus int, observeHealth bool) {
	if route == "" {
		route = "unknown"
	}
	if target == "" {
		target = "unknown"
	}
	key := fmt.Sprintf("route=%q,target=%q,status=%q", route, target, statusClass(status))
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.counts[key]; !ok && len(m.counts) >= maxMetricSeries {
		key = fmt.Sprintf("route=%q,target=%q,status=%q", "__overflow__", "__overflow__", statusClass(status))
	}
	m.counts[key]++
	m.latency[key] += d
	if observeHealth {
		m.recordTargetStatsLocked(target, healthStatus, d, ttft)
	}
}

func (m *Metrics) recordTargetStatsLocked(target string, status int, d time.Duration, ttft time.Duration) {
	if target == "" {
		target = "unknown"
	}
	if _, ok := m.targetStats[target]; !ok && len(m.targetStats) >= maxRuntimeTargetStats {
		target = "__overflow__"
	}
	st := m.targetStats[target]
	if st == nil {
		st = &TargetRuntimeStats{SuccessEWMA: 1}
		m.targetStats[target] = st
	}
	success := status >= 200 && status < 300
	if st.windowSize == len(st.window) {
		if st.window[st.windowNext].Success {
			st.windowSuccesses--
		}
	} else {
		st.windowSize++
	}
	st.window[st.windowNext] = targetObservation{Success: success, Latency: d, TTFT: ttft}
	st.windowNext = (st.windowNext + 1) % len(st.window)
	if success {
		st.windowSuccesses++
	}
	// 更新时缓存 nearest-rank p95；规划快照不逐目标复制/排序采样窗口。
	var durations [128]time.Duration
	var ttfts [128]time.Duration
	ttftCount := 0
	for i := 0; i < st.windowSize; i++ {
		durations[i] = st.window[i].Latency
		if st.window[i].TTFT > 0 {
			ttfts[ttftCount] = st.window[i].TTFT
			ttftCount++
		}
	}
	sort.Slice(durations[:st.windowSize], func(i, j int) bool { return durations[i] < durations[j] })
	st.totalP95MS = float64(durations[(95*st.windowSize+99)/100-1]) / float64(time.Millisecond)
	st.ttftSamples = ttftCount
	if ttftCount > 0 {
		sort.Slice(ttfts[:ttftCount], func(i, j int) bool { return ttfts[i] < ttfts[j] })
		st.ttftP95MS = float64(ttfts[(95*ttftCount+99)/100-1]) / float64(time.Millisecond)
	} else {
		st.ttftP95MS = 0
	}
	retryableFailure := status <= 0 || retryableStatus(status)
	alpha := 0.25
	if st.Samples == 0 {
		if success {
			st.SuccessEWMA = 1
		} else {
			st.SuccessEWMA = 0
		}
		st.LatencyEWMA = d
	} else {
		obs := 0.0
		if success {
			obs = 1
		}
		st.SuccessEWMA = alpha*obs + (1-alpha)*st.SuccessEWMA
		if d > 0 {
			st.LatencyEWMA = time.Duration(alpha*float64(d) + (1-alpha)*float64(st.LatencyEWMA))
		}
	}
	st.Samples++
	if success {
		st.ConsecutiveFailures = 0
		st.CircuitOpenUntil = time.Time{}
		return
	}
	if retryableFailure {
		st.ConsecutiveFailures++
		if st.ConsecutiveFailures >= circuitFailureThreshold {
			st.CircuitOpenUntil = time.Now().Add(circuitCooldown)
		}
	}
}

// RoutingSnapshot 返回真实窗口摘要；TTFT 没有观测时保持无样本，不用 EWMA 冒充。
func (m *Metrics) RoutingSnapshot() map[string]DeploymentEvidence {
	return m.routingSnapshot(nil)
}

func (m *Metrics) routingSnapshot(scope []string) map[string]DeploymentEvidence {
	m.mu.Lock()
	defer m.mu.Unlock()
	if scope != nil {
		out := make(map[string]DeploymentEvidence, len(scope))
		for _, id := range scope {
			if st := m.targetStats[id]; st != nil {
				out[id] = st.deploymentEvidence()
			}
		}
		return out
	}
	out := make(map[string]DeploymentEvidence, len(m.targetStats))
	for id, st := range m.targetStats {
		out[id] = st.deploymentEvidence()
	}
	return out
}

func (st *TargetRuntimeStats) deploymentEvidence() DeploymentEvidence {
	e := DeploymentEvidence{Samples: st.windowSize, Successes: st.windowSuccesses, Failures: st.windowSize - st.windowSuccesses, TotalP95MS: st.totalP95MS, TTFTP95MS: st.ttftP95MS, TTFTSamples: st.ttftSamples}
	if time.Now().Before(st.CircuitOpenUntil) {
		e.Unavailable = "target.circuit_open"
	}
	return e
}

func (m *Metrics) TargetStats(target string) TargetRuntimeStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st := m.targetStats[target]; st != nil {
		return *st
	}
	return TargetRuntimeStats{}
}

func (m *Metrics) TargetScoreAdjustment(target string, maxLatency float64) float64 {
	st := m.TargetStats(target)
	if st.Samples == 0 {
		return 0
	}
	if time.Now().Before(st.CircuitOpenUntil) {
		return -1000
	}
	successAdj := (st.SuccessEWMA - 0.95) * 0.25
	latencyAdj := 0.0
	if maxLatency > 0 && st.LatencyEWMA > 0 {
		latencyAdj = -0.08 * clamp01(float64(st.LatencyEWMA.Milliseconds())/maxLatency)
	}
	return successAdj + latencyAdj
}

func statusClass(status int) string {
	if status <= 0 {
		return "error"
	}
	return fmt.Sprintf("%dxx", status/100)
}

func (m *Metrics) Handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	type sample struct {
		key     string
		count   int64
		latency time.Duration
	}
	m.mu.Lock()
	samples := make([]sample, 0, len(m.counts))
	for key, count := range m.counts {
		samples = append(samples, sample{key, count, m.latency[key]})
	}
	m.mu.Unlock()
	// Formatting and a slow reader must not stall routing statistics updates.
	sort.Slice(samples, func(i, j int) bool { return samples[i].key < samples[j].key })
	var b strings.Builder
	b.WriteString("# HELP xrouter_requests_total Total upstream attempts by route, target, and status class.\n")
	b.WriteString("# TYPE xrouter_requests_total counter\n")
	for _, v := range samples {
		fmt.Fprintf(&b, "xrouter_requests_total{%s} %d\n", v.key, v.count)
	}
	b.WriteString("# HELP xrouter_upstream_latency_seconds_sum Sum of upstream latency.\n")
	b.WriteString("# TYPE xrouter_upstream_latency_seconds_sum counter\n")
	for _, v := range samples {
		fmt.Fprintf(&b, "xrouter_upstream_latency_seconds_sum{%s} %.6f\n", v.key, v.latency.Seconds())
	}
	_, _ = w.Write([]byte(b.String()))
}
