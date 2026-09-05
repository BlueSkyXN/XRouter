package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

type WorkClass string

const (
	WorkClassEssential   WorkClass = "essential"
	WorkClassEnhancement WorkClass = "enhancement"
	WorkClassBackground  WorkClass = "background"
)

type AdmissionDecision struct {
	Admitted                        bool
	Reason                          string
	QueueWait                       time.Duration
	RequestID, AccessProfile, Route string
}
type AdmissionConfig struct {
	GlobalConcurrency                    int
	ProfileConcurrency, RouteConcurrency map[string]int
	QueueSize, QueueTimeoutMS            int
}
type RequestAdmission struct {
	mu                 sync.Mutex
	cfg                AdmissionConfig
	inflight, waiting  int
	profiles, routes   map[string]int
	changed            chan struct{}
	admitted, rejected int64
}

func NewRequestAdmission(c AdmissionConfig) *RequestAdmission {
	if c.GlobalConcurrency <= 0 {
		c.GlobalConcurrency = 100
	}
	if c.QueueSize <= 0 {
		c.QueueSize = 50
	}
	if c.QueueTimeoutMS <= 0 {
		c.QueueTimeoutMS = 5000
	}
	return &RequestAdmission{cfg: c, profiles: map[string]int{}, routes: map[string]int{}, changed: make(chan struct{})}
}
func (ra *RequestAdmission) Acquire(ctx context.Context, id, profile, route string) (*AdmissionDecision, error) {
	start := time.Now()
	d := &AdmissionDecision{RequestID: id, AccessProfile: profile, Route: route}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(ra.cfg.QueueTimeoutMS)*time.Millisecond)
	defer cancel()
	queued := false
	ra.mu.Lock()
	defer ra.mu.Unlock()
	defer func() {
		if queued {
			ra.waiting--
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			ra.rejected++
			d.Reason = "queue_timeout"
			return d, err
		}
		if below(ra.inflight, ra.cfg.GlobalConcurrency) && below(ra.profiles[profile], ra.cfg.ProfileConcurrency[profile]) && below(ra.routes[route], ra.cfg.RouteConcurrency[route]) {
			ra.inflight++
			if ra.cfg.ProfileConcurrency[profile] > 0 {
				ra.profiles[profile]++
			}
			if ra.cfg.RouteConcurrency[route] > 0 {
				ra.routes[route]++
			}
			ra.admitted++
			d.Admitted = true
			d.QueueWait = time.Since(start)
			return d, nil
		}
		if !queued {
			if ra.waiting >= ra.cfg.QueueSize {
				ra.rejected++
				d.Reason = "queue_full"
				return d, fmt.Errorf("request admission queue is full")
			}
			ra.waiting++
			queued = true
		}
		ch := ra.changed
		ra.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-ch:
		}
		ra.mu.Lock()
	}
}
func (ra *RequestAdmission) Release(profile, route string) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	if ra.inflight > 0 {
		ra.inflight--
	}
	if ra.profiles[profile] > 0 {
		ra.profiles[profile]--
	}
	if ra.routes[route] > 0 {
		ra.routes[route]--
	}
	close(ra.changed)
	ra.changed = make(chan struct{})
}
func (ra *RequestAdmission) Stats() map[string]int64 {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return map[string]int64{"global_inflight": int64(ra.inflight), "queued": int64(ra.waiting), "admitted": ra.admitted, "rejected": ra.rejected}
}
func below(n, limit int) bool { return limit <= 0 || n < limit }

var ErrRequestBudget = errors.New("request upstream-call budget exhausted")
var ErrRateLimit = errors.New("account rate budget exhausted")
var ErrUpstreamCapacity = errors.New("upstream capacity unavailable")

type Lease struct {
	ID, RequestID, AttemptID, TargetID, AccountID, ProviderID string
	WorkClass                                                 WorkClass
	AcquiredAt                                                time.Time
	Released                                                  bool
	budget                                                    *requestBudget
	reservedTokens                                            int
	rateWindow                                                time.Time
}
type requestBudget struct{ maxCalls, maxParallel, calls, inflight, refs int }
type rateWindow struct {
	start         time.Time
	calls, tokens int
}
type SchedulerConfig struct {
	GlobalConcurrency                                          int
	ProviderConcurrency, AccountConcurrency, TargetConcurrency map[string]int
	RequestMaxCalls                                            int
	AccountRPM, AccountTPM                                     map[string]int
}
type UpstreamScheduler struct {
	mu                           sync.RWMutex
	cfg                          SchedulerConfig
	global                       int
	providers, accounts, targets map[string]int
	requests                     map[string]*requestBudget
	leases                       map[string]*Lease
	rates                        map[string]*rateWindow
	changed                      chan struct{}
	acquired, rejected, released int64
}

func NewUpstreamScheduler(c SchedulerConfig) *UpstreamScheduler {
	if c.GlobalConcurrency <= 0 {
		c.GlobalConcurrency = 200
	}
	if c.RequestMaxCalls <= 0 {
		c.RequestMaxCalls = 32
	}
	return &UpstreamScheduler{cfg: c, providers: map[string]int{}, accounts: map[string]int{}, targets: map[string]int{}, requests: map[string]*requestBudget{}, leases: map[string]*Lease{}, rates: map[string]*rateWindow{}, changed: make(chan struct{})}
}

// Configuration changes preserve counters, outstanding leases and fixed-window usage.
func (us *UpstreamScheduler) Configure(c Config) {
	us.mu.Lock()
	defer us.mu.Unlock()
	us.cfg.AccountConcurrency = map[string]int{}
	us.cfg.TargetConcurrency = map[string]int{}
	us.cfg.AccountRPM = map[string]int{}
	us.cfg.AccountTPM = map[string]int{}
	for id, a := range c.Accounts {
		us.cfg.AccountConcurrency[id] = a.MaxInflight
		us.cfg.AccountRPM[id] = a.RPM
		us.cfg.AccountTPM[id] = a.TPM
	}
	for id, t := range c.Targets {
		us.cfg.TargetConcurrency[id] = t.MaxInflight
	}
	close(us.changed)
	us.changed = make(chan struct{})
}
func (us *UpstreamScheduler) AcquireRequest(id string, maxCalls int) {
	us.mu.Lock()
	defer us.mu.Unlock()
	if id == "" {
		return
	}
	if _, ok := us.requests[id]; ok {
		return
	}
	if maxCalls <= 0 {
		maxCalls = us.cfg.RequestMaxCalls
	}
	us.requests[id] = &requestBudget{maxCalls: maxCalls, maxParallel: maxCalls, refs: 1}
}
func (us *UpstreamScheduler) RetainRequest(id string) bool {
	us.mu.Lock()
	defer us.mu.Unlock()
	b := us.requests[id]
	if b == nil || b.refs == 0 {
		return false
	}
	b.refs++
	return true
}
func (us *UpstreamScheduler) ReleaseRequest(id string) {
	us.mu.Lock()
	defer us.mu.Unlock()
	if b := us.requests[id]; b != nil {
		if b.refs > 0 {
			b.refs--
		}
		if b.refs == 0 && b.inflight == 0 {
			delete(us.requests, id)
		}
	}
	close(us.changed)
	us.changed = make(chan struct{})
}
func (us *UpstreamScheduler) AcquireLease(ctx context.Context, id, attempt, target, account, provider string, class WorkClass) (*Lease, error) {
	return us.AcquireLeaseWithTokens(ctx, id, attempt, target, account, provider, class, 0)
}
func (us *UpstreamScheduler) AcquireLeaseWithTokens(ctx context.Context, id, attempt, target, account, provider string, class WorkClass, tokens int) (*Lease, error) {
	us.mu.Lock()
	defer us.mu.Unlock()
	reject := func(err error) (*Lease, error) { us.rejected++; return nil, err }
	for {
		if err := ctx.Err(); err != nil {
			return reject(err)
		}
		if _, ok := us.leases[attempt]; ok {
			return reject(fmt.Errorf("duplicate attempt ID"))
		}
		b := us.requests[id]
		if id != "" && b == nil {
			return reject(ErrRequestBudget)
		}
		if b != nil && (b.refs == 0 || b.calls >= b.maxCalls) {
			return reject(ErrRequestBudget)
		}
		now := time.Now()
		rw := us.rates[account]
		if rw == nil || now.Sub(rw.start) >= time.Minute {
			rw = &rateWindow{start: now}
			us.rates[account] = rw
		}
		if (us.cfg.AccountRPM[account] > 0 && rw.calls >= us.cfg.AccountRPM[account]) || (us.cfg.AccountTPM[account] > 0 && (tokens <= 0 || tokens > us.cfg.AccountTPM[account]-rw.tokens)) {
			return reject(ErrRateLimit)
		}
		ready := below(us.global, us.cfg.GlobalConcurrency) && below(us.providers[provider], us.cfg.ProviderConcurrency[provider]) && below(us.accounts[account], us.cfg.AccountConcurrency[account]) && below(us.targets[target], us.cfg.TargetConcurrency[target]) && (b == nil || below(b.inflight, b.maxParallel))
		if ready {
			lease := &Lease{ID: attempt, RequestID: id, AttemptID: attempt, TargetID: target, AccountID: account, ProviderID: provider, WorkClass: class, AcquiredAt: now, budget: b, reservedTokens: tokens, rateWindow: rw.start}
			us.global++
			us.providers[provider]++
			us.accounts[account]++
			us.targets[target]++
			rw.calls++
			rw.tokens += tokens
			if b != nil {
				b.calls++
				b.inflight++
			}
			us.leases[attempt] = lease
			us.acquired++
			return lease, nil
		}
		if class == WorkClassBackground || class == WorkClassEnhancement {
			return reject(ErrUpstreamCapacity)
		}
		changed := us.changed
		us.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
		us.mu.Lock()
	}
}

// Reconcile only when the provider returned actual token usage in the same window.
func (us *UpstreamScheduler) SettleTokens(lease *Lease, actual int) {
	if lease == nil || actual < 0 {
		return
	}
	us.mu.Lock()
	defer us.mu.Unlock()
	if lease.Released {
		return
	}
	if rw := us.rates[lease.AccountID]; rw != nil && rw.start.Equal(lease.rateWindow) {
		rw.tokens += actual - lease.reservedTokens
		lease.reservedTokens = actual
	}
}
func (us *UpstreamScheduler) ReleaseLease(lease *Lease) {
	if lease == nil {
		return
	}
	us.mu.Lock()
	defer us.mu.Unlock()
	if lease.Released || us.leases[lease.ID] != lease {
		return
	}
	lease.Released = true
	delete(us.leases, lease.ID)
	us.global--
	decrementCounter(us.providers, lease.ProviderID)
	decrementCounter(us.accounts, lease.AccountID)
	decrementCounter(us.targets, lease.TargetID)
	if b := lease.budget; b != nil {
		b.inflight--
		if b.refs == 0 && b.inflight == 0 {
			delete(us.requests, lease.RequestID)
		}
	}
	us.released++
	close(us.changed)
	us.changed = make(chan struct{})
}
func decrementCounter(m map[string]int, key string) {
	if m[key] <= 1 {
		delete(m, key)
	} else {
		m[key]--
	}
}
func (us *UpstreamScheduler) Stats() map[string]int64 {
	us.mu.RLock()
	defer us.mu.RUnlock()
	return map[string]int64{"global_inflight": int64(us.global), "acquired": us.acquired, "rejected": us.rejected, "released": us.released, "active_leases": int64(len(us.leases)), "active_requests": int64(len(us.requests))}
}

// ========== Health/Breaker/Cooldown 状态机 ==========

// AccountHealth 账号健康状态
type AccountHealth struct {
	mu sync.RWMutex

	AccountID  string
	ProviderID string

	// 健康状态
	IsHealthy    bool
	FailureCount int
	SuccessCount int

	// 熔断器
	BreakerOpen      bool
	BreakerOpenedAt  time.Time
	BreakerThreshold int
	BreakerResetMS   int

	// 冷却
	InCooldown    bool
	CooldownUntil time.Time
	CooldownMS    int

	// 负载
	CurrentLoad int64
	MaxLoad     int64

	// EWMA 延迟
	LatencyEWMA  float64
	LatencyAlpha float64

	// 统计
	TotalRequests int64
	TotalFailures int64
	TotalSuccess  int64
}

// NewAccountHealth 创建账号健康状态
func NewAccountHealth(accountID, providerID string) *AccountHealth {
	return &AccountHealth{
		AccountID:        accountID,
		ProviderID:       providerID,
		IsHealthy:        true,
		BreakerThreshold: 5,
		BreakerResetMS:   30000,
		CooldownMS:       60000,
		LatencyAlpha:     0.3,
	}
}

// RecordSuccess 记录成功
func (ah *AccountHealth) RecordSuccess(latency time.Duration) {
	ah.mu.Lock()
	defer ah.mu.Unlock()

	ah.SuccessCount++
	ah.FailureCount = 0
	ah.TotalSuccess++
	ah.TotalRequests++

	// 更新 EWMA 延迟
	latencyMS := float64(latency.Milliseconds())
	if ah.LatencyEWMA == 0 {
		ah.LatencyEWMA = latencyMS
	} else {
		ah.LatencyEWMA = ah.LatencyAlpha*latencyMS + (1-ah.LatencyAlpha)*ah.LatencyEWMA
	}

	// 如果熔断器打开且过了重置时间，尝试半开
	if ah.BreakerOpen && time.Since(ah.BreakerOpenedAt) > time.Duration(ah.BreakerResetMS)*time.Millisecond {
		ah.BreakerOpen = false
		ah.FailureCount = 0
	}

	ah.IsHealthy = !ah.BreakerOpen && !ah.InCooldown
}

// RecordFailure 记录失败
func (ah *AccountHealth) RecordFailure(isRetryable bool) {
	ah.mu.Lock()
	defer ah.mu.Unlock()

	if isRetryable {
		ah.FailureCount++
	} else {
		ah.FailureCount = 0
	}
	ah.TotalFailures++
	ah.TotalRequests++

	if isRetryable {
		// 可重试错误增加失败计数
		if ah.FailureCount >= ah.BreakerThreshold {
			ah.BreakerOpen = true
			ah.BreakerOpenedAt = time.Now()
			ah.InCooldown = true
			ah.CooldownUntil = time.Now().Add(time.Duration(ah.CooldownMS) * time.Millisecond)
		}
	}

	ah.IsHealthy = !ah.BreakerOpen && !ah.InCooldown
}

// CheckCooldown 检查并更新冷却状态
func (ah *AccountHealth) CheckCooldown() {
	ah.mu.Lock()
	defer ah.mu.Unlock()

	if ah.InCooldown && time.Now().After(ah.CooldownUntil) {
		ah.InCooldown = false
		ah.BreakerOpen = false
		ah.FailureCount = 0
		ah.IsHealthy = true
	}
}

// IsAvailable 检查账号是否可用
// 先 CheckCooldown（获取写锁），再 RLock 读状态，避免 RWMutex 死锁
func (ah *AccountHealth) IsAvailable() bool {
	ah.CheckCooldown()

	ah.mu.RLock()
	defer ah.mu.RUnlock()

	return ah.IsHealthy && !ah.BreakerOpen && !ah.InCooldown
}

// Snapshot 返回健康状态快照
func (ah *AccountHealth) Snapshot() map[string]any {
	ah.mu.RLock()
	defer ah.mu.RUnlock()

	return map[string]any{
		"account_id":      ah.AccountID,
		"provider_id":     ah.ProviderID,
		"is_healthy":      ah.IsHealthy,
		"breaker_open":    ah.BreakerOpen,
		"in_cooldown":     ah.InCooldown,
		"failure_count":   ah.FailureCount,
		"success_count":   ah.SuccessCount,
		"latency_ewma_ms": ah.LatencyEWMA,
		"total_requests":  ah.TotalRequests,
		"total_failures":  ah.TotalFailures,
		"total_success":   ah.TotalSuccess,
	}
}

// ========== Deployment Scheduler ==========

// DeploymentScheduler 部署调度器
type DeploymentScheduler struct {
	mu sync.RWMutex

	catalog   *RuntimeCatalog
	health    map[string]*AccountHealth // accountID -> health
	scheduler *UpstreamScheduler
}

// NewDeploymentScheduler 创建部署调度器
func NewDeploymentScheduler(catalog *RuntimeCatalog, scheduler *UpstreamScheduler) *DeploymentScheduler {
	ds := &DeploymentScheduler{
		catalog:   catalog,
		health:    make(map[string]*AccountHealth),
		scheduler: scheduler,
	}

	// 为每个账号初始化健康状态
	for accountID, endpoint := range catalog.Endpoints {
		ds.health[accountID] = NewAccountHealth(accountID, endpoint.ProviderID)
	}

	return ds
}

// SelectTarget 选择目标（阶段二：Deployment Routing）
func (ds *DeploymentScheduler) SelectTarget(ctx context.Context, candidates []string, workClass WorkClass) (string, *Lease, error) {
	ds.mu.RLock()
	defer ds.mu.RUnlock()

	// 过滤可用的 targets
	type candidateScore struct {
		targetID  string
		accountID string
		score     float64
	}

	var available []candidateScore

	for _, targetID := range candidates {
		target, ok := ds.catalog.Targets[targetID]
		if !ok {
			continue
		}

		// 检查账号健康
		health, ok := ds.health[target.AccountID]
		if !ok {
			continue
		}

		if !health.IsAvailable() {
			continue
		}

		// 计算部署分数
		score := ds.computeDeploymentScore(target, health)
		available = append(available, candidateScore{
			targetID:  targetID,
			accountID: target.AccountID,
			score:     score,
		})
	}

	if len(available) == 0 {
		return "", nil, fmt.Errorf("no available targets after health filtering")
	}

	// 按分数降序排序
	sort.SliceStable(available, func(i, j int) bool {
		return available[i].score > available[j].score
	})

	// 尝试获取最高分目标的租约
	for _, cand := range available {
		target := ds.catalog.Targets[cand.targetID]
		attemptID := randomID("att_")

		lease, err := ds.scheduler.AcquireLease(ctx, "", attemptID, cand.targetID, cand.accountID, target.Provider, workClass)
		if err != nil {
			// 尝试下一个
			continue
		}

		return cand.targetID, lease, nil
	}

	return "", nil, fmt.Errorf("failed to acquire lease for any target")
}

// computeDeploymentScore 计算部署分数
func (ds *DeploymentScheduler) computeDeploymentScore(target ResolvedTarget, health *AccountHealth) float64 {
	score := 0.0

	health.mu.RLock()
	defer health.mu.RUnlock()

	// 账号优先级（从 endpoint）
	if endpoint, ok := ds.catalog.Endpoints[target.AccountID]; ok {
		score += float64(endpoint.Priority) * 0.5
		score += float64(endpoint.Weight) * 0.1
	}

	// 健康状态
	if health.IsHealthy {
		score += 10
	}
	if health.BreakerOpen {
		score -= 100
	}
	if health.InCooldown {
		score -= 50
	}

	// 失败率惩罚
	if health.TotalRequests > 0 {
		failureRate := float64(health.TotalFailures) / float64(health.TotalRequests)
		score -= failureRate * 20
	}

	// 延迟惩罚（EWMA）
	if health.LatencyEWMA > 0 {
		score -= health.LatencyEWMA / 1000 // 每秒延迟减 1 分
	}

	return score
}

// RecordResult 记录调用结果
func (ds *DeploymentScheduler) RecordResult(accountID string, success bool, latency time.Duration, isRetryable bool) {
	ds.mu.RLock()
	health, ok := ds.health[accountID]
	ds.mu.RUnlock()

	if !ok {
		return
	}

	if success {
		health.RecordSuccess(latency)
	} else {
		health.RecordFailure(isRetryable)
	}
}

// HealthSnapshot 返回所有账号的健康快照
func (ds *DeploymentScheduler) HealthSnapshot() map[string]map[string]any {
	ds.mu.RLock()
	defer ds.mu.RUnlock()

	snapshot := make(map[string]map[string]any)
	for accountID, health := range ds.health {
		snapshot[accountID] = health.Snapshot()
	}
	return snapshot
}
