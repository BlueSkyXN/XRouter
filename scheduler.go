package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

type WorkClass string

const (
	WorkClassEssential   WorkClass = "essential"
	WorkClassEnhancement WorkClass = "enhancement"
	WorkClassBackground  WorkClass = "background"
	WorkClassProbe       WorkClass = "probe" // 仅路由 Judge 类探测；受 max_probe_calls 约束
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
	// parent 用于区分"准入自身的队列超时"与"请求 deadline/客户端取消"。
	parent := ctx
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
			if parent.Err() == nil {
				// 请求本身还活着：是准入队列自己的超时，调用方按 429 处理。
				return d, fmt.Errorf("admission queue timeout: %w", ErrAdmissionQueueTimeout)
			}
			// 请求 deadline/取消先到期：原样上抛，由调用方映射 504。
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

var ErrAdmissionQueueTimeout = errors.New("admission queue timeout")
var ErrRequestBudget = errors.New("request upstream-call budget exhausted")
var ErrRequestCost = errors.New("attempt cost exceeds remaining request budget")
var ErrRateLimit = errors.New("account rate budget exhausted")
var ErrUpstreamCapacity = errors.New("upstream capacity unavailable")

type Lease struct {
	ID, RequestID, AttemptID, TargetID, AccountID, ProviderID string
	WorkClass                                                 WorkClass
	AcquiredAt                                                time.Time
	Released                                                  bool
	budget                                                    *requestBudget
	reservedTokens                                            int
	reservedCostMilli                                         int64
	rateWindow                                                time.Time
	heldProbe                                                 bool
}
type requestBudget struct {
	maxCalls, maxParallel, calls, inflight, refs int
	maxProbe, probe                              int
	maxBackground, background                    int
	maxIntermediateBytes, reservedBytes          int64
	maxCostMilli, committedCostMilli             int64
	costCurrency                                 string
}

// 一次派发的限额在同一把锁下核准，本地拒绝不消耗调用次数或账号速率。
type attemptReservation struct {
	tokens    int
	costMilli int64
	currency  string
}

// RequestBudgetConfig 是请求级预算的版本化缺省交集：0 表示沿用全局默认。
type RequestBudgetConfig struct {
	MaxCalls, MaxParallel, MaxProbeCalls, MaxBackgroundCalls int
	DeadlineMS                                               int
	MaxIntermediateBytes                                     int64
	MaxRequestCostMilli                                      int64
}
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
	us.AcquireRequestBudget(id, RequestBudgetConfig{MaxCalls: maxCalls})
}

// AcquireRequestBudget 建立请求账本：累计调用、并发、probe/background 与中间
// 结果空间都记在同一账本上；失败或取消释放并发，不返还已派发的累计量。
func (us *UpstreamScheduler) AcquireRequestBudget(id string, cfg RequestBudgetConfig) {
	us.mu.Lock()
	defer us.mu.Unlock()
	if id == "" {
		return
	}
	if _, ok := us.requests[id]; ok {
		return
	}
	if cfg.MaxCalls <= 0 {
		cfg.MaxCalls = us.cfg.RequestMaxCalls
	}
	if cfg.MaxParallel <= 0 {
		cfg.MaxParallel = cfg.MaxCalls
	}
	if cfg.MaxIntermediateBytes <= 0 {
		cfg.MaxIntermediateBytes = 64 << 20
	}
	us.requests[id] = &requestBudget{maxCalls: cfg.MaxCalls, maxParallel: cfg.MaxParallel, maxProbe: cfg.MaxProbeCalls, maxBackground: cfg.MaxBackgroundCalls, maxIntermediateBytes: cfg.MaxIntermediateBytes, maxCostMilli: cfg.MaxRequestCostMilli, refs: 1}
}

// CostBudget 报告请求成本上限与已提交（预留+结算）金额；无账本时上限为 0。
func (us *UpstreamScheduler) CostBudget(id string) (maxMilli, committedMilli int64) {
	us.mu.RLock()
	defer us.mu.RUnlock()
	if b := us.requests[id]; b != nil {
		return b.maxCostMilli, b.committedCostMilli
	}
	return 0, 0
}

// HasCostCap 报告请求是否配置了金额上限。
func (us *UpstreamScheduler) HasCostCap(id string) bool {
	us.mu.RLock()
	defer us.mu.RUnlock()
	if b := us.requests[id]; b != nil {
		return b.maxCostMilli > 0
	}
	return false
}

// ReserveCost 在派发前原子预留估计成本；返回 false 表示预算已超。
func (us *UpstreamScheduler) ReserveCost(id string, milli int64) bool {
	us.mu.Lock()
	defer us.mu.Unlock()
	b := us.requests[id]
	if b == nil {
		return true
	}
	return b.reserveCost(milli)
}

func (b *requestBudget) reserveCost(milli int64) bool {
	if milli < 0 || milli > math.MaxInt64-b.committedCostMilli || (b.maxCostMilli > 0 && milli > b.maxCostMilli-b.committedCostMilli) {
		return false
	}
	b.committedCostMilli += milli
	return true
}

// SettleCost 把估计预留替换为实际用量金额；缺 usage 时不返还预留（保守）。
func (us *UpstreamScheduler) SettleCost(id string, reservedMilli, actualMilli int64) {
	us.mu.Lock()
	defer us.mu.Unlock()
	b := us.requests[id]
	if b == nil {
		return
	}
	if reservedMilli < 0 || reservedMilli > b.committedCostMilli || actualMilli < 0 {
		return
	}
	remaining := b.committedCostMilli - reservedMilli
	b.committedCostMilli = remaining + min(actualMilli, math.MaxInt64-remaining)
}

// RemainingCalls 报告预算剩余可派发次数（变体裁减的依据）。
func (us *UpstreamScheduler) RemainingCalls(id string) int {
	us.mu.RLock()
	defer us.mu.RUnlock()
	if b := us.requests[id]; b != nil {
		return b.maxCalls - b.calls
	}
	return 0
}

// 并发读取共用一个累计上限。超限块不得交给调用方，已读取的空间也不再退回。
func (us *UpstreamScheduler) ReserveAttemptBytes(lease *Lease, n int64) bool {
	if lease == nil || lease.budget == nil || lease.budget.maxIntermediateBytes <= 0 || n <= 0 {
		return true
	}
	us.mu.Lock()
	defer us.mu.Unlock()
	b := lease.budget
	if n > b.maxIntermediateBytes-b.reservedBytes {
		b.reservedBytes = b.maxIntermediateBytes
		return false
	}
	b.reservedBytes += n
	return true
}

// RemainingIntermediateBytes 返回本请求剩余中间结果空间；未配置上限时返回
// MaxInt64（该路径只受全局 MaxUpstreamBodyBytes 约束）。读路径用它做硬上界。
func (us *UpstreamScheduler) RemainingIntermediateBytes(lease *Lease) int64 {
	if lease == nil || lease.budget == nil || lease.budget.maxIntermediateBytes <= 0 {
		return math.MaxInt64
	}
	us.mu.RLock()
	defer us.mu.RUnlock()
	remaining := lease.budget.maxIntermediateBytes - lease.budget.reservedBytes
	if remaining < 0 {
		return 0
	}
	return remaining
}

var ErrIntermediateSpace = errors.New("request intermediate-output space exhausted")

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
	return us.acquireLease(ctx, id, attempt, target, account, provider, class, attemptReservation{tokens: tokens}, true)
}

// TryAcquireLeaseWithTokens 原子复核容量，但不排队等待某个已满部署。
func (us *UpstreamScheduler) TryAcquireLeaseWithTokens(ctx context.Context, id, attempt, target, account, provider string, class WorkClass, tokens int) (*Lease, error) {
	return us.acquireLease(ctx, id, attempt, target, account, provider, class, attemptReservation{tokens: tokens}, false)
}

func (us *UpstreamScheduler) acquireLease(ctx context.Context, id, attempt, target, account, provider string, class WorkClass, reservation attemptReservation, wait bool) (*Lease, error) {
	tokens := reservation.tokens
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
		if b != nil && b.maxIntermediateBytes > 0 && b.reservedBytes >= b.maxIntermediateBytes {
			return reject(ErrIntermediateSpace)
		}
		// probe 上限只约束显式探测类；enhancement（critic/升级）由累计 calls 约束。
		if b != nil && class == WorkClassProbe && b.maxProbe > 0 && b.probe >= b.maxProbe {
			return reject(ErrRequestBudget)
		}
		if b != nil && class == WorkClassBackground && b.maxBackground > 0 && b.background >= b.maxBackground {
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
			if b != nil && reservation.costMilli > 0 {
				// 首笔有价预留固定本请求的币种。无上限时仍允许异币调用，但不把金额相加。
				if b.costCurrency != "" && reservation.currency != b.costCurrency {
					if b.maxCostMilli > 0 {
						return reject(errors.New("upstream currency does not match request cost budget"))
					}
					reservation.costMilli = 0
				} else if !b.reserveCost(reservation.costMilli) {
					return reject(ErrRequestCost)
				} else {
					b.costCurrency = reservation.currency
				}
			}
			lease := &Lease{ID: attempt, RequestID: id, AttemptID: attempt, TargetID: target, AccountID: account, ProviderID: provider, WorkClass: class, AcquiredAt: now, budget: b, reservedTokens: tokens, rateWindow: rw.start}
			lease.reservedCostMilli = reservation.costMilli
			us.global++
			us.providers[provider]++
			us.accounts[account]++
			us.targets[target]++
			rw.calls++
			rw.tokens += tokens
			if b != nil {
				b.calls++
				b.inflight++
				if class == WorkClassProbe {
					b.probe++
				}
				if class == WorkClassBackground {
					b.background++
				}
			}
			us.leases[attempt] = lease
			us.acquired++
			return lease, nil
		}
		if !wait || class == WorkClassBackground || class == WorkClassEnhancement || class == WorkClassProbe {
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
		others := rw.tokens - lease.reservedTokens
		rw.tokens = others + min(actual, math.MaxInt-others)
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

// AccountHealth 账号健康状态
type AccountHealth struct {
	mu sync.RWMutex

	// 半开探针占用：冷却结束后只允许一个真实 HTTP 探测，成功关闭、失败重开。
	probeHeld bool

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

// RecordSuccess 记录普通成功。只有持有探针的租约可以关闭熔断。
func (ah *AccountHealth) RecordSuccess(latency time.Duration) {
	ah.recordSuccess(latency, false)
}

func (ah *AccountHealth) recordSuccess(latency time.Duration, heldProbe bool) {
	ah.mu.Lock()
	defer ah.mu.Unlock()

	ah.TotalSuccess++
	ah.TotalRequests++
	if ah.probeHeld != heldProbe {
		// 冷却前发出的普通请求可能比半开探针更晚结束，只计入累计统计。
		return
	}
	ah.SuccessCount++
	ah.FailureCount = 0

	// 更新 EWMA 延迟
	latencyMS := float64(latency.Milliseconds())
	if ah.LatencyEWMA == 0 {
		ah.LatencyEWMA = latencyMS
	} else {
		ah.LatencyEWMA = ah.LatencyAlpha*latencyMS + (1-ah.LatencyAlpha)*ah.LatencyEWMA
	}

	if heldProbe {
		ah.probeHeld = false
		ah.BreakerOpen = false
		ah.InCooldown = false
	}
	ah.IsHealthy = !ah.BreakerOpen && !ah.InCooldown
}

// RecordFailure 记录失败；可选 Retry-After 只延长冷却且封顶，不造成无限冷却。
func (ah *AccountHealth) RecordFailure(isRetryable bool, retryAfter ...time.Duration) {
	ah.recordFailure(false, isRetryable, retryAfter...)
}

func (ah *AccountHealth) recordFailure(heldProbe, isRetryable bool, retryAfter ...time.Duration) {
	ah.mu.Lock()
	defer ah.mu.Unlock()

	ah.TotalFailures++
	ah.TotalRequests++
	if ah.probeHeld != heldProbe {
		return
	}
	ah.probeHeld = false
	if isRetryable {
		ah.FailureCount++
	} else {
		ah.FailureCount = 0
	}
	if isRetryable {
		cooldown := time.Duration(ah.CooldownMS) * time.Millisecond
		if len(retryAfter) > 0 && retryAfter[0] > cooldown {
			cooldown = retryAfter[0]
		}
		// 半开探针失败立即重开；连续可重试错误达到阈值也会打开。
		if heldProbe || ah.FailureCount >= ah.BreakerThreshold {
			ah.BreakerOpen = true
			ah.BreakerOpenedAt = time.Now()
			ah.InCooldown = true
			ah.CooldownUntil = time.Now().Add(cooldown)
		} else if len(retryAfter) > 0 && retryAfter[0] > 0 {
			// Retry-After 是上游显式退避信号：首次失败也进入冷却，但不计入熔断。
			ah.InCooldown = true
			ah.CooldownUntil = time.Now().Add(retryAfter[0])
		}
	}

	ah.IsHealthy = !ah.BreakerOpen && !ah.InCooldown
}

// probeReadyAt 返回冷却与熔断重置都到达、允许竞争探针的时间点。
func (ah *AccountHealth) probeReadyAt() time.Time {
	readyAt := ah.CooldownUntil
	if reset := ah.BreakerOpenedAt.Add(time.Duration(ah.BreakerResetMS) * time.Millisecond); reset.After(readyAt) {
		readyAt = reset
	}
	return readyAt
}

// BeginAttempt 原子占用冷却结束后的唯一半开探针；健康账号直接放行。
// 第二个返回值标记本次是否真的占用了探针：只有持有者才允许 ReleaseProbe，
// 否则并发请求会误清他人持有的探针，破坏半开单探针语义。
func (ah *AccountHealth) BeginAttempt() (allowed bool, held bool) {
	ah.mu.Lock()
	defer ah.mu.Unlock()
	if !ah.BreakerOpen && !ah.InCooldown {
		return true, false
	}
	if time.Now().Before(ah.probeReadyAt()) || ah.probeHeld {
		return false, false
	}
	ah.probeHeld = true
	return true, true
}

// ReleaseProbe 释放未产生上游结果的探针占用（取消/本地拒绝），不惩罚账号。
func (ah *AccountHealth) ReleaseProbe() {
	ah.mu.Lock()
	defer ah.mu.Unlock()
	ah.probeHeld = false
}

// CheckCooldown 仅作只读状态判断；状态翻转由探针结果驱动，避免冷却到期
// 直接放开绕过半开单探针。
func (ah *AccountHealth) CheckCooldown() {
	ah.mu.RLock()
	defer ah.mu.RUnlock()
}

// IsAvailable 报告账号是否可被选为部署；冷却结束后的"可用"表示允许竞争
// 唯一半开探针，最终由 BeginAttempt 原子裁决。
func (ah *AccountHealth) IsAvailable() bool {
	ah.mu.RLock()
	defer ah.mu.RUnlock()
	if !ah.BreakerOpen && !ah.InCooldown {
		return ah.IsHealthy
	}
	return !time.Now().Before(ah.probeReadyAt())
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

// RecordResult 记录调用结果；retryAfter 仅在失败时有意义。
func (ds *DeploymentScheduler) RecordResult(accountID string, success bool, latency time.Duration, isRetryable bool, retryAfter ...time.Duration) {
	ds.mu.RLock()
	health, ok := ds.health[accountID]
	ds.mu.RUnlock()

	if !ok {
		return
	}

	if success {
		health.RecordSuccess(latency)
	} else {
		health.RecordFailure(isRetryable, retryAfter...)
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
