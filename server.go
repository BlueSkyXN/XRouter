package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// RuntimeState is the immutable, atomically-swappable runtime configuration.
// Every request loads this once and uses it for the entire request lifetime.
// FIX FIND-001/002: replaces scattered s.cfg, s.planner, s.apiKeys, etc.
type RuntimeState struct {
	RevisionID     string
	RevisionDigest string
	CompiledAt     time.Time

	Config     Config
	Catalog    RuntimeCatalog
	DataKeys   map[string]struct{}
	Planner    *PurePlanner
	Admission  *RequestAdmission
	Scheduler  *UpstreamScheduler
	Deployment *DeploymentScheduler
	Prefix     *PrefixCacheStore
}

type Server struct {
	// active is the single atomic pointer to the current RuntimeState.
	active atomic.Pointer[RuntimeState]

	// cfgMu protects the legacy fields (cfg, planner, apiKeys, etc.) from
	// concurrent read/write during apply/rollback. Handlers acquire RLock;
	// ApplyManifest/Rollback acquire Lock.
	cfgMu sync.RWMutex

	// Legacy fields kept for incremental migration.
	cfg          Config // kept in sync with active.Config+Catalog
	client       *http.Client
	streamClient *http.Client
	sticky       *StickyStore
	metrics      *Metrics
	prefixBK     *PrefixCacheStore
	apiKeys      map[string]struct{}
	startTime    time.Time
	eventSink    EventSink
	snapshots    *SnapshotHolder
	compiler     *ManifestCompiler
	planner      *PurePlanner
	admission    *RequestAdmission
	scheduler    *UpstreamScheduler
	deployment   *DeploymentScheduler
	executor     *PlanExecutor
}

// runtime loads the current RuntimeState atomically.
// Each handler should call this once at request start.
func (s *Server) runtime() *RuntimeState {
	return s.active.Load()
}

func NewServer(cfg Config) *Server {
	// Phase 0: 兜底解析 Runtime
	if cfg.Runtime.Targets == nil {
		cfg.Runtime = cfg.Resolve()
	}
	timeout := time.Duration(cfg.Server.RequestTimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 120 * time.Second
	}

	compiler := NewManifestCompiler()
	snapshots := NewSnapshotHolder(cfg.Server.StateDir)

	planner := NewPurePlanner(&cfg.Runtime, cfg.Routes)
	admission := NewRequestAdmission(AdmissionConfig{
		GlobalConcurrency: 100,
		QueueSize:         50,
		QueueTimeoutMS:    5000,
	})
	scheduler := NewUpstreamScheduler(SchedulerConfig{
		GlobalConcurrency: 200,
		RequestMaxCalls:   32,
	})
	deployment := NewDeploymentScheduler(&cfg.Runtime, scheduler)
	prefixBK := NewPrefixCacheStore(cfg.PrefixCache)
	dataKeys := configuredAPIKeys(cfg.Auth)

	initialState := &RuntimeState{
		RevisionID:     "rev_initial",
		RevisionDigest: "initial",
		CompiledAt:     time.Now(),
		Config:         cfg,
		Catalog:        cfg.Runtime,
		DataKeys:       dataKeys,
		Planner:        planner,
		Admission:      admission,
		Scheduler:      scheduler,
		Deployment:     deployment,
		Prefix:         prefixBK,
	}

	s := &Server{
		cfg:          cfg,
		client:       &http.Client{Timeout: timeout, Transport: upstreamTransport(timeout)},
		streamClient: &http.Client{Transport: upstreamTransport(timeout)},
		sticky:       NewStickyStore(),
		metrics:      NewMetrics(),
		prefixBK:     prefixBK,
		apiKeys:      dataKeys,
		startTime:    time.Now(),
		eventSink:    &NoopSink{},
		snapshots:    snapshots,
		compiler:     compiler,
		planner:      planner,
		admission:    admission,
		scheduler:    scheduler,
		deployment:   deployment,
	}
	// FIX FIND-005: create PlanExecutor for production use.
	s.executor = NewPlanExecutor(s)
	s.active.Store(initialState)

	// Persist initial state as a RuntimeSnapshot.
	initialSnap := &RuntimeSnapshot{
		RevisionID:     "rev_initial",
		RevisionDigest: "initial",
		CompiledAt:     time.Now(),
		Config:         cfg,
		Catalog:        cfg.Runtime,
	}
	snapshots.Apply(initialSnap)

	return s
}

func (s *Server) emitEvent(event any) {
	if s.eventSink != nil {
		s.eventSink.Emit(event)
	}
}

func (s *Server) SetEventSink(sink EventSink) {
	s.eventSink = sink
}

// ========== Runtime Manifest Management (FIX FIND-001/002/004) ==========

// buildRuntimeState constructs a complete RuntimeState from compiled config.
// This is the single point where all config-derived objects are built together.
func (s *Server) buildRuntimeState(cfg Config, revID, revDigest string, compiledAt time.Time) *RuntimeState {
	catalog := cfg.Runtime

	planner := NewPurePlanner(&catalog, cfg.Routes)
	admission := NewRequestAdmission(AdmissionConfig{
		GlobalConcurrency: 100,
		QueueSize:         50,
		QueueTimeoutMS:    5000,
	})
	scheduler := s.scheduler // Reuse existing scheduler for capacity continuity
	if scheduler == nil {
		scheduler = NewUpstreamScheduler(SchedulerConfig{
			GlobalConcurrency: 200,
			RequestMaxCalls:   32,
		})
	}
	deployment := NewDeploymentScheduler(&catalog, scheduler)
	dataKeys := configuredAPIKeys(cfg.Auth)

	return &RuntimeState{
		RevisionID:     revID,
		RevisionDigest: revDigest,
		CompiledAt:     compiledAt,
		Config:         cfg,
		Catalog:        catalog,
		DataKeys:       dataKeys,
		Planner:        planner,
		Admission:      admission,
		Scheduler:      scheduler,
		Deployment:     deployment,
		Prefix:         s.prefixBK,
	}
}

// ApplyManifest compiles and applies a new Manifest atomically.
// FIX FIND-001: Config.Runtime is now populated before swapping.
// FIX FIND-002: all config-derived objects are swapped together atomically.
func (s *Server) ApplyManifest(data []byte, sourcePath string) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	result := s.compiler.Compile(data, sourcePath)
	if result.Err != nil {
		return fmt.Errorf("manifest compile failed: %w", result.Err)
	}
	if len(result.Problems) > 0 {
		for _, p := range result.Problems {
			fmt.Fprintf(os.Stderr, "WARNING: %s\n", p)
		}
	}

	snapshot := result.Snapshot

	// FIX FIND-001: ensure Config.Runtime is populated from catalog.
	snapshot.Config.Runtime = snapshot.Catalog

	// Build complete runtime state from compiled config.
	newState := s.buildRuntimeState(
		snapshot.Config,
		snapshot.RevisionID,
		snapshot.RevisionDigest,
		snapshot.CompiledAt,
	)

	// Persist before swap.
	if err := s.snapshots.Apply(snapshot); err != nil {
		return fmt.Errorf("snapshot apply failed: %w", err)
	}

	// Atomic swap: all config-derived objects switch together.
	s.active.Store(newState)
	s.cfg = newState.Config
	s.planner = newState.Planner
	s.admission = newState.Admission
	s.deployment = newState.Deployment
	s.apiKeys = newState.DataKeys

	return nil
}

func (s *Server) ApplyManifestFromFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read manifest file: %w", err)
	}
	return s.ApplyManifest(data, path)
}

func (s *Server) CurrentRevision() *RuntimeSnapshot {
	return s.snapshots.Current()
}

// RollbackToLastKnownGood rolls back to the previous active revision.
// FIX FIND-004: now loads the previous revision, not the current one.
func (s *Server) RollbackToLastKnownGood() error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	snapshot, err := s.snapshots.LoadPrevious(s.compiler)
	if err != nil {
		return fmt.Errorf("load previous revision: %w", err)
	}

	// Ensure Runtime is populated.
	snapshot.Config.Runtime = snapshot.Catalog

	newState := s.buildRuntimeState(
		snapshot.Config,
		snapshot.RevisionID,
		snapshot.RevisionDigest,
		snapshot.CompiledAt,
	)

	if err := s.snapshots.RollbackTo(snapshot); err != nil {
		return fmt.Errorf("rollback apply failed: %w", err)
	}

	s.active.Store(newState)
	s.cfg = newState.Config
	s.planner = newState.Planner
	s.admission = newState.Admission
	s.deployment = newState.Deployment
	s.apiKeys = newState.DataKeys

	return nil
}

func upstreamTransport(responseHeaderTimeout time.Duration) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = responseHeaderTimeout
	t.MaxIdleConns = 200
	t.MaxIdleConnsPerHost = 100
	t.IdleConnTimeout = 90 * time.Second
	t.ForceAttemptHTTP2 = true
	return t
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/metrics", s.withAuth(s.withConfigRead(s.metrics.Handler)))
	if s.cfg.Server.Debug {
		mux.HandleFunc("/debug/prefix-cache", s.withAuth(s.withConfigRead(s.handlePrefixCacheSnapshot)))
	}
	mux.HandleFunc("/v1/models", s.withAuth(s.withConfigRead(s.handleModels)))
	mux.HandleFunc("/v1/chat/completions", s.withAuth(s.withConfigRead(s.handleChat)))
	mux.HandleFunc("/v1/responses", s.withAuth(s.withConfigRead(s.handleResponses)))

	// FIX FIND-003: Admin routes removed from public mux.
	// Admin is served on an independent listener when admin.enabled=true.

	return s.withCommonHeaders(mux)
}

// adminRoutes returns the handler for the independent admin listener.
func (s *Server) adminRoutes() http.Handler {
	adminAPI := NewAdminAPI(s)
	return adminAPI.Routes()
}

// withConfigRead acquires a read lock on cfgMu for the duration of the handler.
// This prevents data races between handler reads and ApplyManifest writes.
func (s *Server) withConfigRead(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.cfgMu.RLock()
		defer s.cfgMu.RUnlock()
		next(w, r)
	}
}

func (s *Server) withCommonHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-xrouter", "xrouter-go-only")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(s.apiKeys) == 0 {
			next(w, r)
			return
		}
		if !s.validAPIKey(bearerToken(r)) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid XRouter API key")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "impl": "go", "uptime_seconds": int(time.Since(s.startTime).Seconds())})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	type modelObj struct {
		ID      string         `json:"id"`
		Object  string         `json:"object"`
		Created int64          `json:"created"`
		OwnedBy string         `json:"owned_by"`
		Meta    map[string]any `json:"xrouter,omitempty"`
	}
	ids := make([]string, 0, len(s.cfg.Routes)+len(s.cfg.Runtime.Targets))
	for id := range s.cfg.Routes {
		ids = append(ids, id)
	}
	for id := range s.cfg.Runtime.Targets {
		ids = append(ids, id)
	}
	ids = uniqueStrings(ids)
	sort.Strings(ids)
	data := make([]modelObj, 0, len(ids))
	for _, id := range ids {
		if route, ok := s.cfg.Routes[id]; ok {
			data = append(data, modelObj{ID: id, Object: "model", Created: 0, OwnedBy: "xrouter", Meta: map[string]any{"type": route.Type, "kind": route.Kind, "flow": route.Flow, "candidates": route.Candidates, "references": route.References, "aggregator": route.Aggregator}})
			continue
		}
		if target, ok := s.cfg.Runtime.Targets[id]; ok {
			data = append(data, modelObj{ID: id, Object: "model", Created: 0, OwnedBy: target.Provider, Meta: map[string]any{"upstream_model": target.Model, "provider": target.Provider, "model_id": target.ModelID, "account_id": target.AccountID, "quality": target.Quality, "cost_in": target.CostIn, "cost_out": target.CostOut}})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

func (s *Server) validAPIKey(token string) bool {
	if token == "" {
		return false
	}
	for key := range s.apiKeys {
		if subtle.ConstantTimeCompare([]byte(token), []byte(key)) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) handlePrefixCacheSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	if s.prefixBK == nil {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": s.cfg.PrefixCache.Enabled, "entries": s.prefixBK.Snapshot()})
}
