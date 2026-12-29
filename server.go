package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// RuntimeState is the immutable, atomically-swappable runtime configuration.
// Every request loads this once and uses it for the entire request lifetime.
// FIX FIND-001/002: replaces scattered s.cfg, s.planner, s.apiKeys, etc.
type RuntimeState struct {
	ManagedKey     []byte
	RevisionID     string
	RevisionDigest string
	CompiledAt     time.Time

	Snapshot     *RuntimeSnapshot
	Client       *http.Client
	StreamClient *http.Client
	Config       Config
	Catalog      RuntimeCatalog
	DataKeys     map[string]struct{}
	Planner      *PurePlanner
	Admission    *RequestAdmission
	Scheduler    *UpstreamScheduler
	Deployment   *DeploymentScheduler
	Prefix       *PrefixCacheStore
	Metrics      *Metrics
}

type Server struct {
	operations     *RuntimeOperations
	journal        *CallJournal
	managedKey     []byte
	access         *ManagedContext
	allowedTargets map[string]bool
	// active is the single atomic pointer to the current RuntimeState.
	active atomic.Pointer[RuntimeState]

	// cfgMu protects the legacy fields (cfg, planner, apiKeys, etc.) from
	// writers during apply/rollback. HTTP handlers use immutable request views;
	// no configuration lock is held across an HTTP call.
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
	eventStore   *atomic.Pointer[eventSinkSlot]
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
	s, err := NewServerChecked(cfg)
	if err != nil {
		panic(err)
	}
	return s
}

// NewServerChecked reports startup recovery/persistence failures to the CLI.
func NewServerChecked(cfg Config) (*Server, error) {
	extensions := linkedExtensions()
	if err := extensions.validate(); err != nil {
		return nil, err
	}
	// Own the configuration maps; callers cannot mutate an active revision.
	cfg.applyDefaults()
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	cfg, err = StrictDecodeConfig(raw)
	if err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	if err := cfg.resolveSecrets(); err != nil {
		return nil, err
	}
	if problems := cfg.validateManaged(); len(problems) > 0 {
		return nil, fmt.Errorf("runtime contract: %v", problems)
	}
	if problems := cfg.routingProblems(); len(problems) > 0 {
		return nil, fmt.Errorf("routing contract: %v", problems)
	}
	bootstrap := cfg
	compiler := NewManifestCompiler()
	snapshots := NewSnapshotHolder(cfg.Server.StateDir)
	restored, err := snapshots.Restore(compiler)
	if err != nil {
		return nil, fmt.Errorf("restore runtime: %w", err)
	}
	var initialSnap *RuntimeSnapshot
	if restored {
		initialSnap = snapshots.Current()
		cfg = initialSnap.Config
		if cfg.Mode != bootstrap.Mode {
			return nil, fmt.Errorf("persisted runtime mode differs from bootstrap; use a separate state directory")
		}
		cfg.Managed = bootstrap.Managed
		cfg.Console = bootstrap.Console
		cfg.Journal = bootstrap.Journal
		cfg.Admin = bootstrap.Admin
		cfg.Server.Listen = bootstrap.Server.Listen
		cfg.Server.StateDir = bootstrap.Server.StateDir
		cfg.Server.ReadHeaderTimeoutMS = bootstrap.Server.ReadHeaderTimeoutMS
		cfg.Runtime = cfg.Resolve()
		copySnap := *initialSnap
		copySnap.Config = cfg
		copySnap.Catalog = cfg.Runtime
		initialSnap = &copySnap
	} else {
		initialSnap = snapshotForConfig(cfg, "startup")
		cfg = initialSnap.Config
		if err := snapshots.Apply(initialSnap); err != nil {
			return nil, fmt.Errorf("initialize runtime: %w", err)
		}
	}

	if cfg.Runtime.Targets == nil {
		cfg.Runtime = cfg.Resolve()
	}
	if problems := cfg.validateManaged(); len(problems) > 0 {
		return nil, fmt.Errorf("runtime contract: %v", problems)
	}
	timeout := time.Duration(cfg.Server.RequestTimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 120 * time.Second
	}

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
	scheduler.Configure(cfg)
	deployment := NewDeploymentScheduler(&cfg.Runtime, scheduler)
	prefixBK := NewPrefixCacheStore(cfg.PrefixCache)
	dataKeys := configuredAPIKeys(cfg.Auth)
	managedKey, err := managedSigningKey(cfg)
	if err != nil {
		return nil, err
	}

	initialState := &RuntimeState{
		ManagedKey:     managedKey,
		RevisionID:     initialSnap.RevisionID,
		RevisionDigest: initialSnap.RevisionDigest,
		Snapshot:       initialSnap,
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
		managedKey:   managedKey,
		cfg:          cfg,
		client:       &http.Client{Timeout: timeout, Transport: upstreamTransport(timeout), CheckRedirect: noUpstreamRedirect},
		streamClient: &http.Client{Transport: upstreamTransport(timeout), CheckRedirect: noUpstreamRedirect},
		sticky:       NewStickyStore(),
		metrics:      NewMetrics(),
		prefixBK:     prefixBK,
		apiKeys:      dataKeys,
		startTime:    time.Now(),
		eventStore:   &atomic.Pointer[eventSinkSlot]{},
		snapshots:    snapshots,
		compiler:     compiler,
		planner:      planner,
		admission:    admission,
		scheduler:    scheduler,
		deployment:   deployment,
	}
	s.SetEventSink(extensions.NewSink())
	if cfg.Mode == "managed" || cfg.Journal.Enabled {
		journal, err := OpenCallJournal(cfg.Server.StateDir, cfg.Journal.MaxBytes)
		if err != nil {
			return nil, fmt.Errorf("open call journal: %w", err)
		}
		s.journal = journal
	}
	initialState.Client = s.client
	initialState.StreamClient = s.streamClient
	initialState.Metrics = s.metrics
	s.executor = NewPlanExecutor(s)
	s.active.Store(initialState)
	if cfg.Server.StateDir != "" {
		s.operations, err = openRuntimeOperations(cfg.Server.StateDir)
		if err != nil {
			return nil, err
		}
		if err = s.recoverRuntimeOperation(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

type eventSinkSlot struct{ sink EventSink }

func (s *Server) emitEvent(event any) {
	revision := ""
	if state := s.runtime(); state != nil {
		revision = state.RevisionID
	}
	switch e := event.(type) {
	case *RequestEvent:
		e.RuntimeRevision = revision
	case *DecisionEvent:
		e.RuntimeRevision = revision
	case *PlanEvent:
		e.RuntimeRevision = revision
	case *AttemptEvent:
		e.RuntimeRevision = revision
	case *EvaluationEvent:
		e.RuntimeRevision = revision
	}
	if s.eventStore != nil {
		if slot := s.eventStore.Load(); slot != nil && slot.sink != nil {
			slot.sink.Emit(event)
			return
		}
	}
	if s.eventSink != nil {
		s.eventSink.Emit(event)
	}
}
func (s *Server) SetEventSink(sink EventSink) {
	if s.eventStore != nil {
		s.eventStore.Store(&eventSinkSlot{sink: sink})
		return
	}
	s.eventSink = sink
}

// buildRuntimeState constructs a complete RuntimeState from compiled config.
// This is the single point where all config-derived objects are built together.
func (s *Server) buildRuntimeState(cfg Config, revID, revDigest string, compiledAt time.Time) *RuntimeState {
	cfg.Runtime = cfg.Resolve()
	catalog := cfg.Runtime
	prefix := s.prefixBK
	if prefix == nil || !reflect.DeepEqual(s.cfg.PrefixCache, cfg.PrefixCache) {
		prefix = NewPrefixCacheStore(cfg.PrefixCache)
	}
	timeout := time.Duration(cfg.Server.RequestTimeoutMS) * time.Millisecond
	client, stream := s.client, s.streamClient
	if client == nil || cfg.Server.RequestTimeoutMS != s.cfg.Server.RequestTimeoutMS {
		client = &http.Client{Timeout: timeout, Transport: upstreamTransport(timeout), CheckRedirect: noUpstreamRedirect}
		stream = &http.Client{Transport: upstreamTransport(timeout), CheckRedirect: noUpstreamRedirect}
	}
	deployment := NewDeploymentScheduler(&catalog, s.scheduler)
	if s.deployment != nil {
		s.deployment.mu.RLock()
		for id, h := range s.deployment.health {
			before, existed := s.cfg.Runtime.Endpoints[id]
			after, present := catalog.Endpoints[id]
			// Endpoint or credential replacement starts with fresh health; a
			// changed account must not inherit an unrelated endpoint's breaker.
			if existed && present && sameEndpointHealthIdentity(before, after) {
				deployment.health[id] = h
			}
		}
		s.deployment.mu.RUnlock()
	}
	return &RuntimeState{ManagedKey: s.managedKey, RevisionID: revID, RevisionDigest: revDigest, CompiledAt: compiledAt,
		Config: cfg, Catalog: catalog, DataKeys: configuredAPIKeys(cfg.Auth), Planner: NewPurePlanner(&catalog, cfg.Routes),
		Admission: s.admission, Scheduler: s.scheduler, Deployment: deployment, Prefix: prefix, Client: client, StreamClient: stream}
}

var ErrRevisionConflict = errors.New("active revision does not match expected_active_revision")

func (s *Server) ApplyManifest(data []byte, sourcePath string) error {
	_, _, err := s.applyManifestExpected(data, sourcePath, "")
	return err
}
func (s *Server) applyManifestExpected(data []byte, sourcePath, expected string) (*RuntimeSnapshot, bool, error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if err := s.recoverRuntimeOperation(); err != nil {
		return nil, false, err
	}
	return s.applyManifestLocked(data, sourcePath, expected, "")
}
func (s *Server) applyManifestLocked(data []byte, sourcePath, expected, operationID string) (*RuntimeSnapshot, bool, error) {
	current := s.runtime()
	if expected != "" && expected != current.RevisionID {
		return nil, false, ErrRevisionConflict
	}
	result := s.compiler.Compile(data, sourcePath)
	if result.Err != nil {
		return nil, false, fmt.Errorf("manifest compile failed: %w", result.Err)
	}
	snap := result.Snapshot
	snap.OperationID = operationID
	// Listener addresses, admin identity and state_dir belong to process startup.
	if snap.Config.Admin != s.cfg.Admin || snap.Config.Server.Listen != s.cfg.Server.Listen || snap.Config.Server.StateDir != s.cfg.Server.StateDir || snap.Config.Server.ReadHeaderTimeoutMS != s.cfg.Server.ReadHeaderTimeoutMS {
		return nil, false, fmt.Errorf("bootstrap settings cannot change during runtime apply")
	}
	if snap.Config.Mode != s.cfg.Mode || snap.Config.Managed != s.cfg.Managed || snap.Config.Server.SecretKeyEnv != s.cfg.Server.SecretKeyEnv {
		return nil, false, fmt.Errorf("runtime mode and credential bootstrap cannot change during apply")
	}
	if snap.Config.Journal != s.cfg.Journal || snap.Config.Console != s.cfg.Console {
		return nil, false, fmt.Errorf("journal settings cannot change during runtime apply")
	}
	state := s.buildRuntimeState(snap.Config, snap.RevisionID, snap.RevisionDigest, snap.CompiledAt)
	state.Snapshot = snap
	if err := s.snapshots.Apply(snap); err != nil {
		return nil, false, fmt.Errorf("snapshot apply failed: %w", err)
	}
	s.installRuntime(state)
	return snap, current.RevisionDigest == snap.RevisionDigest, nil
}
func (s *Server) installRuntime(state *RuntimeState) {
	// Only compatibility/test entry points read these fields; HTTP uses a pinned
	// request view. Keeping them under cfgMu also supports legacy direct callers.
	state.Metrics = s.metrics.forRuntime(s.cfg, state.Config)
	s.scheduler.Configure(state.Config)
	s.cfg = state.Config
	s.metrics = state.Metrics
	s.planner = state.Planner
	s.admission = state.Admission
	s.deployment = state.Deployment
	s.apiKeys = state.DataKeys
	s.prefixBK = state.Prefix
	s.client = state.Client
	s.streamClient = state.StreamClient
	s.executor = NewPlanExecutor(s)
	s.active.Store(state)
}
func (s *Server) ApplyManifestFromFile(path string) error {
	b, err := readConfigFile(path)
	if err != nil {
		return err
	}
	return s.ApplyManifest(b, path)
}
func (s *Server) CurrentRevision() *RuntimeSnapshot {
	if state := s.runtime(); state != nil {
		return state.Snapshot
	}
	return nil
}
func (s *Server) RollbackToLastKnownGood() error { _, err := s.rollbackExpected(""); return err }
func (s *Server) rollbackExpected(expected string) (*RuntimeSnapshot, error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if err := s.recoverRuntimeOperation(); err != nil {
		return nil, err
	}
	return s.rollbackLocked(expected, "")
}
func (s *Server) rollbackLocked(expected, operationID string) (*RuntimeSnapshot, error) {
	if expected != "" && s.runtime().RevisionID != expected {
		return nil, ErrRevisionConflict
	}
	snap, err := s.snapshots.LoadPrevious(s.compiler)
	if err != nil {
		return nil, err
	}
	// Recompile to resolve current env credentials without mutating the saved state.
	cfg := snap.Config
	cfg.Admin = s.cfg.Admin
	cfg.Server.Listen = s.cfg.Server.Listen
	cfg.Server.StateDir = s.cfg.Server.StateDir
	cfg.Server.ReadHeaderTimeoutMS = s.cfg.Server.ReadHeaderTimeoutMS
	if err := cfg.resolveSecrets(); err != nil {
		return nil, err
	}
	snap = snapshotForConfig(cfg, snap.SourcePath)
	snap.OperationID = operationID
	state := s.buildRuntimeState(snap.Config, snap.RevisionID, snap.RevisionDigest, snap.CompiledAt)
	state.Snapshot = snap
	if err := s.snapshots.RollbackTo(snap); err != nil {
		return nil, err
	}
	s.installRuntime(state)
	return snap, nil
}

// requestView binds the whole request (including shadow goroutines) to one
// immutable revision. It never copies a mutex and never holds a lock during I/O.
func (s *Server) requestView() *Server {
	st := s.runtime()
	v := &Server{cfg: st.Config, client: st.Client, streamClient: st.StreamClient, sticky: s.sticky,
		journal:    s.journal,
		managedKey: st.ManagedKey,
		metrics:    st.Metrics, prefixBK: st.Prefix, apiKeys: st.DataKeys, startTime: s.startTime,
		eventStore: s.eventStore, snapshots: s.snapshots, compiler: s.compiler,
		planner: st.Planner, admission: st.Admission, scheduler: st.Scheduler, deployment: st.Deployment}
	v.active.Store(st)
	v.executor = NewPlanExecutor(v)
	return v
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
	bind := func(next func(*Server, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			v := s.requestView()
			ctx, cancel := context.WithTimeout(r.Context(), time.Duration(v.cfg.Server.RequestTimeoutMS)*time.Millisecond)
			defer cancel()
			v.withAuth(func(w http.ResponseWriter, r *http.Request) { next(v, w, r) })(w, r.WithContext(ctx))
		}
	}
	mux.HandleFunc("/metrics", bind(func(v *Server, w http.ResponseWriter, r *http.Request) { v.handleMetrics(w, r) }))
	mux.HandleFunc("/debug/prefix-cache", bind(func(v *Server, w http.ResponseWriter, r *http.Request) {
		if !v.cfg.Server.Debug {
			http.NotFound(w, r)
			return
		}
		v.handlePrefixCacheSnapshot(w, r)
	}))
	mux.HandleFunc("/v1/models", bind((*Server).handleModels))
	mux.HandleFunc("/v1/chat/completions", bind((*Server).handleChat))
	mux.HandleFunc("/v1/responses", bind((*Server).handleResponses))
	return s.withCommonHeaders(mux)
}

// adminRoutes returns the handler for the independent admin listener.
func (s *Server) adminRoutes() http.Handler {
	adminAPI := NewAdminAPI(s)
	if !s.cfg.Console.Enabled {
		return adminAPI.Routes()
	}
	mux := http.NewServeMux()
	mux.Handle("/console/", s.consoleHandler(adminAPI))
	mux.Handle("/", adminAPI.Routes())
	return mux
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
	return keyMatches(token, s.apiKeys)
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

// Following a redirect can issue another billable request outside the attempt
// accounting boundary. Return the 3xx to the caller instead.
func noUpstreamRedirect(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	s.metrics.Handler(w, r)
	for key, value := range s.scheduler.Stats() {
		fmt.Fprintf(w, "xrouter_scheduler_%s %d\n", key, value)
	}
	for key, value := range s.admission.Stats() {
		fmt.Fprintf(w, "xrouter_admission_%s %d\n", key, value)
	}
	if s.eventStore != nil {
		if slot := s.eventStore.Load(); slot != nil {
			if bounded, ok := slot.sink.(interface{ Dropped() int64 }); ok {
				fmt.Fprintf(w, "xrouter_events_dropped_total %d\n", bounded.Dropped())
			}
		}
	}
}
