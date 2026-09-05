package main

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// ========== Phase 5: Admission + Account Scheduler ==========

// WorkClass 工作优先级
type WorkClass string

const (
	WorkClassEssential   WorkClass = "essential"   // Primary, Acting Model, Required Reducer/Verifier, Required Fallback
	WorkClassEnhancement WorkClass = "enhancement" // Semantic Probe, Router Judge, Extra Reference/Critic, Hedge Attempt
	WorkClassBackground  WorkClass = "background"  // Shadow, Posthoc Evaluation
)

// AdmissionDecision 准入决策
type AdmissionDecision struct {
	Admitted      bool
	Reason        string
	QueueWait     time.Duration
	RequestID     string
	AccessProfile string
	Route         string
}

// RequestAdmission 请求准入控制
type RequestAdmission struct {
	mu sync.RWMutex

	// 全局并发限制
	globalSem      chan struct{}
	globalInflight int64

	// AccessProfile 并发限制
	profileSems     map[string]chan struct{}
	profileInflight map[string]*int64

	// Route 并发限制
	routeSems     map[string]chan struct{}
	routeInflight map[string]*int64

	// 队列配置
	queueSize    int
	queueTimeout time.Duration

	// 统计
	admitted int64
	rejected int64
	queued   int64
}

// AdmissionConfig 准入配置
type AdmissionConfig struct {
	GlobalConcurrency  int
	ProfileConcurrency map[string]int
	RouteConcurrency   map[string]int
	QueueSize          int
	QueueTimeoutMS     int
}

// NewRequestAdmission 创建请求准入控制器
func NewRequestAdmission(cfg AdmissionConfig) *RequestAdmission {
	if cfg.GlobalConcurrency <= 0 {
		cfg.GlobalConcurrency = 100
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 50
	}
	if cfg.QueueTimeoutMS <= 0 {
		cfg.QueueTimeoutMS = 5000
	}

	ra := &RequestAdmission{
		globalSem:       make(chan struct{}, cfg.GlobalConcurrency),
		profileSems:     make(map[string]chan struct{}),
		profileInflight: make(map[string]*int64),
		routeSems:       make(map[string]chan struct{}),
		routeInflight:   make(map[string]*int64),
		queueSize:       cfg.QueueSize,
		queueTimeout:    time.Duration(cfg.QueueTimeoutMS) * time.Millisecond,
	}

	// 初始化 AccessProfile 信号量
	for profile, limit := range cfg.ProfileConcurrency {
		if limit > 0 {
			ra.profileSems[profile] = make(chan struct{}, limit)
			zero := int64(0)
			ra.profileInflight[profile] = &zero
		}
	}

	// 初始化 Route 信号量
	for route, limit := range cfg.RouteConcurrency {
		if limit > 0 {
			ra.routeSems[route] = make(chan struct{}, limit)
			zero := int64(0)
			ra.routeInflight[route] = &zero
		}
	}

	return ra
}

// Acquire 尝试获取准入
func (ra *RequestAdmission) Acquire(ctx context.Context, requestID, profile, route string) (*AdmissionDecision, error) {
	start := time.Now()
	decision := &AdmissionDecision{
		RequestID:     requestID,
		AccessProfile: profile,
		Route:         route,
	}

	// 创建超时上下文
	timeoutCtx, cancel := context.WithTimeout(ctx, ra.queueTimeout)
	defer cancel()

	// 1. 尝试获取全局信号量
	select {
	case ra.globalSem <- struct{}{}:
		atomic.AddInt64(&ra.globalInflight, 1)
	case <-timeoutCtx.Done():
		decision.Admitted = false
		decision.Reason = "global_queue_timeout"
		atomic.AddInt64(&ra.rejected, 1)
		return decision, fmt.Errorf("admission timeout: global queue full")
	}

	// 2. 尝试获取 AccessProfile 信号量
	if sem, ok := ra.profileSems[profile]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(ra.profileInflight[profile], 1)
		case <-timeoutCtx.Done():
			// 释放全局信号量
			<-ra.globalSem
			atomic.AddInt64(&ra.globalInflight, -1)
			decision.Admitted = false
			decision.Reason = "profile_queue_timeout"
			atomic.AddInt64(&ra.rejected, 1)
			return decision, fmt.Errorf("admission timeout: profile %s queue full", profile)
		}
	}

	// 3. 尝试获取 Route 信号量
	if sem, ok := ra.routeSems[route]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(ra.routeInflight[route], 1)
		case <-timeoutCtx.Done():
			// 释放已获取的信号量
			if profileSem, ok := ra.profileSems[profile]; ok {
				<-profileSem
				atomic.AddInt64(ra.profileInflight[profile], -1)
			}
			<-ra.globalSem
			atomic.AddInt64(&ra.globalInflight, -1)
			decision.Admitted = false
			decision.Reason = "route_queue_timeout"
			atomic.AddInt64(&ra.rejected, 1)
			return decision, fmt.Errorf("admission timeout: route %s queue full", route)
		}
	}

	decision.Admitted = true
	decision.QueueWait = time.Since(start)
	atomic.AddInt64(&ra.admitted, 1)

	return decision, nil
}

// Release 释放准入
func (ra *RequestAdmission) Release(profile, route string) {
	// 释放 Route 信号量
	if sem, ok := ra.routeSems[route]; ok {
		select {
		case <-sem:
			atomic.AddInt64(ra.routeInflight[route], -1)
		default:
		}
	}

	// 释放 AccessProfile 信号量
	if sem, ok := ra.profileSems[profile]; ok {
		select {
		case <-sem:
			atomic.AddInt64(ra.profileInflight[profile], -1)
		default:
		}
	}

	// 释放全局信号量
	select {
	case <-ra.globalSem:
		atomic.AddInt64(&ra.globalInflight, -1)
	default:
	}
}

// Stats 返回统计信息
func (ra *RequestAdmission) Stats() map[string]int64 {
	return map[string]int64{
		"global_inflight": atomic.LoadInt64(&ra.globalInflight),
		"admitted":        atomic.LoadInt64(&ra.admitted),
		"rejected":        atomic.LoadInt64(&ra.rejected),
	}
}

// ========== Upstream Call Scheduler ==========

// Lease 上游调用租约
type Lease struct {
	ID         string
	RequestID  string
	AttemptID  string
	TargetID   string
	AccountID  string
	ProviderID string
	WorkClass  WorkClass
	AcquiredAt time.Time
	Released   bool
}

// UpstreamScheduler 上游调用调度器
type UpstreamScheduler struct {
	mu sync.RWMutex

	// 全局并发限制
	globalSem      chan struct{}
	globalInflight int64

	// Provider 并发限制
	providerSems     map[string]chan struct{}
	providerInflight map[string]*int64

	// Account 并发限制
	accountSems     map[string]chan struct{}
	accountInflight map[string]*int64

	// Target 并发限制
	targetSems     map[string]chan struct{}
	targetInflight map[string]*int64

	// Request 级限制
	requestSems     map[string]chan struct{}
	requestInflight map[string]*int64

	// 活跃租约
	leases map[string]*Lease

	// 统计
	acquired int64
	rejected int64
	released int64
}

// SchedulerConfig 调度器配置
type SchedulerConfig struct {
	GlobalConcurrency   int
	ProviderConcurrency map[string]int
	AccountConcurrency  map[string]int
	TargetConcurrency   map[string]int
	RequestMaxCalls     int
}

// NewUpstreamScheduler 创建上游调度器
func NewUpstreamScheduler(cfg SchedulerConfig) *UpstreamScheduler {
	if cfg.GlobalConcurrency <= 0 {
		cfg.GlobalConcurrency = 200
	}
	if cfg.RequestMaxCalls <= 0 {
		cfg.RequestMaxCalls = 32
	}

	us := &UpstreamScheduler{
		globalSem:        make(chan struct{}, cfg.GlobalConcurrency),
		providerSems:     make(map[string]chan struct{}),
		providerInflight: make(map[string]*int64),
		accountSems:      make(map[string]chan struct{}),
		accountInflight:  make(map[string]*int64),
		targetSems:       make(map[string]chan struct{}),
		targetInflight:   make(map[string]*int64),
		requestSems:      make(map[string]chan struct{}),
		requestInflight:  make(map[string]*int64),
		leases:           make(map[string]*Lease),
	}

	// 初始化 Provider 信号量
	for provider, limit := range cfg.ProviderConcurrency {
		if limit > 0 {
			us.providerSems[provider] = make(chan struct{}, limit)
			zero := int64(0)
			us.providerInflight[provider] = &zero
		}
	}

	// 初始化 Account 信号量
	for account, limit := range cfg.AccountConcurrency {
		if limit > 0 {
			us.accountSems[account] = make(chan struct{}, limit)
			zero := int64(0)
			us.accountInflight[account] = &zero
		}
	}

	// 初始化 Target 信号量
	for target, limit := range cfg.TargetConcurrency {
		if limit > 0 {
			us.targetSems[target] = make(chan struct{}, limit)
			zero := int64(0)
			us.targetInflight[target] = &zero
		}
	}

	return us
}

// AcquireRequest 为请求创建信号量
func (us *UpstreamScheduler) AcquireRequest(requestID string, maxCalls int) {
	us.mu.Lock()
	defer us.mu.Unlock()

	if maxCalls <= 0 {
		maxCalls = 32
	}
	us.requestSems[requestID] = make(chan struct{}, maxCalls)
	zero := int64(0)
	us.requestInflight[requestID] = &zero
}

// ReleaseRequest 释放请求信号量
func (us *UpstreamScheduler) ReleaseRequest(requestID string) {
	us.mu.Lock()
	defer us.mu.Unlock()

	delete(us.requestSems, requestID)
	delete(us.requestInflight, requestID)
}

// AcquireLease 获取上游调用租约
func (us *UpstreamScheduler) AcquireLease(ctx context.Context, requestID, attemptID, targetID, accountID, providerID string, workClass WorkClass) (*Lease, error) {
	// Background 工作使用 TryAcquire，不排队
	if workClass == WorkClassBackground {
		return us.tryAcquireLease(requestID, attemptID, targetID, accountID, providerID, workClass)
	}

	// Essential 和 Enhancement 排队等待
	return us.acquireLeaseWithWait(ctx, requestID, attemptID, targetID, accountID, providerID, workClass)
}

// tryAcquireLease 尝试获取租约（不排队）
func (us *UpstreamScheduler) tryAcquireLease(requestID, attemptID, targetID, accountID, providerID string, workClass WorkClass) (*Lease, error) {
	// 尝试全局
	select {
	case us.globalSem <- struct{}{}:
		atomic.AddInt64(&us.globalInflight, 1)
	default:
		atomic.AddInt64(&us.rejected, 1)
		return nil, fmt.Errorf("global capacity full")
	}

	// 尝试 Provider
	if sem, ok := us.providerSems[providerID]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(us.providerInflight[providerID], 1)
		default:
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, fmt.Errorf("provider %s capacity full", providerID)
		}
	}

	// 尝试 Account
	if sem, ok := us.accountSems[accountID]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(us.accountInflight[accountID], 1)
		default:
			// 释放已获取的
			if providerSem, ok := us.providerSems[providerID]; ok {
				<-providerSem
				atomic.AddInt64(us.providerInflight[providerID], -1)
			}
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, fmt.Errorf("account %s capacity full", accountID)
		}
	}

	// 尝试 Target
	if sem, ok := us.targetSems[targetID]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(us.targetInflight[targetID], 1)
		default:
			// 释放已获取的
			if accountSem, ok := us.accountSems[accountID]; ok {
				<-accountSem
				atomic.AddInt64(us.accountInflight[accountID], -1)
			}
			if providerSem, ok := us.providerSems[providerID]; ok {
				<-providerSem
				atomic.AddInt64(us.providerInflight[providerID], -1)
			}
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, fmt.Errorf("target %s capacity full", targetID)
		}
	}

	// 尝试 Request
	us.mu.RLock()
	requestSem, hasRequestSem := us.requestSems[requestID]
	us.mu.RUnlock()

	if hasRequestSem {
		select {
		case requestSem <- struct{}{}:
			atomic.AddInt64(us.requestInflight[requestID], 1)
		default:
			// 释放已获取的
			if targetSem, ok := us.targetSems[targetID]; ok {
				<-targetSem
				atomic.AddInt64(us.targetInflight[targetID], -1)
			}
			if accountSem, ok := us.accountSems[accountID]; ok {
				<-accountSem
				atomic.AddInt64(us.accountInflight[accountID], -1)
			}
			if providerSem, ok := us.providerSems[providerID]; ok {
				<-providerSem
				atomic.AddInt64(us.providerInflight[providerID], -1)
			}
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, fmt.Errorf("request %s max calls reached", requestID)
		}
	}

	lease := &Lease{
		ID:         attemptID,
		RequestID:  requestID,
		AttemptID:  attemptID,
		TargetID:   targetID,
		AccountID:  accountID,
		ProviderID: providerID,
		WorkClass:  workClass,
		AcquiredAt: time.Now(),
	}

	us.mu.Lock()
	us.leases[attemptID] = lease
	us.mu.Unlock()

	atomic.AddInt64(&us.acquired, 1)
	return lease, nil
}

// acquireLeaseWithWait 排队等待获取租约
func (us *UpstreamScheduler) acquireLeaseWithWait(ctx context.Context, requestID, attemptID, targetID, accountID, providerID string, workClass WorkClass) (*Lease, error) {
	// 等待全局
	select {
	case us.globalSem <- struct{}{}:
		atomic.AddInt64(&us.globalInflight, 1)
	case <-ctx.Done():
		atomic.AddInt64(&us.rejected, 1)
		return nil, ctx.Err()
	}

	// 等待 Provider
	if sem, ok := us.providerSems[providerID]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(us.providerInflight[providerID], 1)
		case <-ctx.Done():
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, ctx.Err()
		}
	}

	// 等待 Account
	if sem, ok := us.accountSems[accountID]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(us.accountInflight[accountID], 1)
		case <-ctx.Done():
			if providerSem, ok := us.providerSems[providerID]; ok {
				<-providerSem
				atomic.AddInt64(us.providerInflight[providerID], -1)
			}
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, ctx.Err()
		}
	}

	// 等待 Target
	if sem, ok := us.targetSems[targetID]; ok {
		select {
		case sem <- struct{}{}:
			atomic.AddInt64(us.targetInflight[targetID], 1)
		case <-ctx.Done():
			if accountSem, ok := us.accountSems[accountID]; ok {
				<-accountSem
				atomic.AddInt64(us.accountInflight[accountID], -1)
			}
			if providerSem, ok := us.providerSems[providerID]; ok {
				<-providerSem
				atomic.AddInt64(us.providerInflight[providerID], -1)
			}
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, ctx.Err()
		}
	}

	// 等待 Request
	us.mu.RLock()
	requestSem, hasRequestSem := us.requestSems[requestID]
	us.mu.RUnlock()

	if hasRequestSem {
		select {
		case requestSem <- struct{}{}:
			atomic.AddInt64(us.requestInflight[requestID], 1)
		case <-ctx.Done():
			if targetSem, ok := us.targetSems[targetID]; ok {
				<-targetSem
				atomic.AddInt64(us.targetInflight[targetID], -1)
			}
			if accountSem, ok := us.accountSems[accountID]; ok {
				<-accountSem
				atomic.AddInt64(us.accountInflight[accountID], -1)
			}
			if providerSem, ok := us.providerSems[providerID]; ok {
				<-providerSem
				atomic.AddInt64(us.providerInflight[providerID], -1)
			}
			<-us.globalSem
			atomic.AddInt64(&us.globalInflight, -1)
			atomic.AddInt64(&us.rejected, 1)
			return nil, ctx.Err()
		}
	}

	lease := &Lease{
		ID:         attemptID,
		RequestID:  requestID,
		AttemptID:  attemptID,
		TargetID:   targetID,
		AccountID:  accountID,
		ProviderID: providerID,
		WorkClass:  workClass,
		AcquiredAt: time.Now(),
	}

	us.mu.Lock()
	us.leases[attemptID] = lease
	us.mu.Unlock()

	atomic.AddInt64(&us.acquired, 1)
	return lease, nil
}

// ReleaseLease 释放租约
func (us *UpstreamScheduler) ReleaseLease(lease *Lease) {
	if lease == nil || lease.Released {
		return
	}

	us.mu.Lock()
	delete(us.leases, lease.ID)
	us.mu.Unlock()

	// 释放 Request
	us.mu.RLock()
	requestSem, hasRequestSem := us.requestSems[lease.RequestID]
	us.mu.RUnlock()

	if hasRequestSem {
		select {
		case <-requestSem:
			atomic.AddInt64(us.requestInflight[lease.RequestID], -1)
		default:
		}
	}

	// 释放 Target
	if sem, ok := us.targetSems[lease.TargetID]; ok {
		select {
		case <-sem:
			atomic.AddInt64(us.targetInflight[lease.TargetID], -1)
		default:
		}
	}

	// 释放 Account
	if sem, ok := us.accountSems[lease.AccountID]; ok {
		select {
		case <-sem:
			atomic.AddInt64(us.accountInflight[lease.AccountID], -1)
		default:
		}
	}

	// 释放 Provider
	if sem, ok := us.providerSems[lease.ProviderID]; ok {
		select {
		case <-sem:
			atomic.AddInt64(us.providerInflight[lease.ProviderID], -1)
		default:
		}
	}

	// 释放全局
	select {
	case <-us.globalSem:
		atomic.AddInt64(&us.globalInflight, -1)
	default:
	}

	lease.Released = true
	atomic.AddInt64(&us.released, 1)
}

// Stats 返回统计信息
func (us *UpstreamScheduler) Stats() map[string]int64 {
	us.mu.RLock()
	activeLeases := int64(len(us.leases))
	us.mu.RUnlock()
	return map[string]int64{
		"global_inflight": atomic.LoadInt64(&us.globalInflight),
		"acquired":        atomic.LoadInt64(&us.acquired),
		"rejected":        atomic.LoadInt64(&us.rejected),
		"released":        atomic.LoadInt64(&us.released),
		"active_leases":   activeLeases,
	}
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

	ah.FailureCount++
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
		ah.FailureCount = 0
		ah.IsHealthy = !ah.BreakerOpen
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
