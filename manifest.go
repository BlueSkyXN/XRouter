package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ========== Phase 3: Manifest Compiler + Immutable Snapshot ==========

// RuntimeSnapshot 是不可变的运行时配置快照
type RuntimeSnapshot struct {
	// Revision 信息
	RevisionID     string    `json:"revision_id"`
	RevisionDigest string    `json:"revision_digest"`
	CompiledAt     time.Time `json:"compiled_at"`

	// 编译后的配置（不可变）
	Config  Config         `json:"-"` // 不序列化，避免循环
	Catalog RuntimeCatalog `json:"catalog"`

	// 元数据
	SourcePath string `json:"source_path,omitempty"`
	SourceHash string `json:"source_hash,omitempty"`
}

// ManifestCompiler 处理 Manifest 编译流程
type ManifestCompiler struct {
	mu sync.RWMutex
}

// NewManifestCompiler 创建编译器
func NewManifestCompiler() *ManifestCompiler {
	return &ManifestCompiler{}
}

// CompileResult 编译结果
type CompileResult struct {
	Snapshot *RuntimeSnapshot
	Problems []string
	Err      error
}

// Compile 执行完整的 Manifest 编译流程
// Strict Decode → Normalize → Validate → Resolve References → Detect Cycle → Compute Digest → Snapshot
func (mc *ManifestCompiler) Compile(data []byte, sourcePath string) CompileResult {
	result := CompileResult{Problems: make([]string, 0)}

	// Step 1: Strict Decode (shared entry point, FIX FIND-006)
	cfg, err := StrictDecodeConfig(data)
	if err != nil {
		result.Err = fmt.Errorf("strict decode: %w", err)
		return result
	}

	// Step 2: Normalize (applyDefaults)
	cfg.applyDefaults()

	// Step 3: Validate
	if err := cfg.Validate(); err != nil {
		result.Err = fmt.Errorf("validation: %w", err)
		return result
	}

	// Step 4: Resolve References
	catalog := cfg.Resolve()

	// Step 5: Detect Cycle/Conflict
	cycles := detectReferenceCycles(cfg)
	if len(cycles) > 0 {
		result.Problems = append(result.Problems, cycles...)
		result.Err = fmt.Errorf("reference cycles detected: %v", cycles)
		return result
	}

	// Step 6: Compute Revision Digest
	digest := computeRevisionDigest(data)

	// Step 7: Create Immutable Snapshot
	snapshot := &RuntimeSnapshot{
		RevisionID:     fmt.Sprintf("rev_%s", digest[:12]),
		RevisionDigest: digest,
		CompiledAt:     time.Now(),
		Config:         cfg,
		Catalog:        catalog,
		SourcePath:     sourcePath,
		SourceHash:     digest,
	}

	result.Snapshot = snapshot
	return result
}

// CompileFromFile 从文件编译 Manifest
func (mc *ManifestCompiler) CompileFromFile(path string) CompileResult {
	data, err := os.ReadFile(path)
	if err != nil {
		return CompileResult{Err: fmt.Errorf("read manifest: %w", err)}
	}
	return mc.Compile(data, path)
}

// detectReferenceCycles 检测引用循环
func detectReferenceCycles(cfg Config) []string {
	var problems []string

	// 检测 Pool 循环引用
	for poolID, pool := range cfg.Pools {
		visited := make(map[string]bool)
		if hasCycle(poolID, pool, cfg.Pools, visited) {
			problems = append(problems, fmt.Sprintf("pool %q has circular reference", poolID))
		}
	}

	// 检测 Route → MoA Route 循环
	for routeID, route := range cfg.Routes {
		if route.MoARoute != "" {
			visited := make(map[string]bool)
			if hasRouteCycle(routeID, route.MoARoute, cfg.Routes, visited) {
				problems = append(problems, fmt.Sprintf("route %q has circular moa_route reference", routeID))
			}
		}
	}

	return problems
}

func hasCycle(poolID string, pool PoolSpec, pools map[string]PoolSpec, visited map[string]bool) bool {
	if visited[poolID] {
		return true
	}
	visited[poolID] = true

	// Pool 目前不引用其他 Pool，但预留扩展
	return false
}

func hasRouteCycle(routeID, moaRoute string, routes map[string]RouteConfig, visited map[string]bool) bool {
	if visited[routeID] {
		return true
	}
	visited[routeID] = true

	if moaRoute == "" {
		return false
	}

	nextRoute, ok := routes[moaRoute]
	if !ok {
		return false // 引用缺失由 Validate 处理
	}

	return hasRouteCycle(moaRoute, nextRoute.MoARoute, routes, visited)
}

// computeRevisionDigest 计算配置的 SHA-256 digest
// 使用 canonicalized JSON 确保相同内容产生相同 digest
func computeRevisionDigest(data []byte) string {
	// 解析并重新序列化以确保 canonical form
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		// 如果解析失败，直接对原始数据计算 hash
		h := sha256.Sum256(data)
		return fmt.Sprintf("%x", h)
	}

	// Canonicalize: 排序 key
	canonical := canonicalizeJSON(raw)
	h := sha256.Sum256([]byte(canonical))
	return fmt.Sprintf("%x", h)
}

// canonicalizeJSON 将 JSON 对象转换为 canonical 形式（key 排序）
func canonicalizeJSON(v any) string {
	switch val := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		var sb strings.Builder
		sb.WriteString("{")
		for i, k := range keys {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(fmt.Sprintf("%q:", k))
			sb.WriteString(canonicalizeJSON(val[k]))
		}
		sb.WriteString("}")
		return sb.String()

	case []any:
		var sb strings.Builder
		sb.WriteString("[")
		for i, item := range val {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(canonicalizeJSON(item))
		}
		sb.WriteString("]")
		return sb.String()

	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// ========== Atomic Snapshot Holder ==========

// SnapshotHolder manages Runtime Snapshot atomic switching with active/previous tracking.
// FIX FIND-004: now tracks previous revision for proper rollback.
type SnapshotHolder struct {
	current  atomic.Pointer[RuntimeSnapshot]
	previous atomic.Pointer[RuntimeSnapshot]
	mu       sync.Mutex // serializes apply/rollback operations
	stateDir string
}

// NewSnapshotHolder creates a Snapshot Holder
func NewSnapshotHolder(stateDir string) *SnapshotHolder {
	return &SnapshotHolder{
		stateDir: stateDir,
	}
}

// Current returns the current active Snapshot
func (sh *SnapshotHolder) Current() *RuntimeSnapshot {
	return sh.current.Load()
}

// Previous returns the previous Snapshot (for rollback), or nil if none.
func (sh *SnapshotHolder) Previous() *RuntimeSnapshot {
	return sh.previous.Load()
}

// Apply atomically applies a new Snapshot.
// The current snapshot becomes the previous one.
func (sh *SnapshotHolder) Apply(snapshot *RuntimeSnapshot) error {
	sh.mu.Lock()
	defer sh.mu.Unlock()

	if snapshot == nil {
		return fmt.Errorf("cannot apply nil snapshot")
	}

	// Save current as previous before switching.
	old := sh.current.Load()
	if old != nil {
		sh.previous.Store(old)
	}

	// Atomic swap to new snapshot.
	sh.current.Store(snapshot)

	// Persist to state_dir.
	if sh.stateDir != "" {
		if err := sh.persistState(); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: failed to persist state: %v\n", err)
		}
	}

	return nil
}

// RollbackTo atomically swaps to the previous revision.
// FIX FIND-004: swaps active and previous.
func (sh *SnapshotHolder) RollbackTo(snapshot *RuntimeSnapshot) error {
	sh.mu.Lock()
	defer sh.mu.Unlock()

	if snapshot == nil {
		return fmt.Errorf("cannot rollback to nil snapshot")
	}

	old := sh.current.Load()
	if old != nil {
		sh.previous.Store(old)
	}
	sh.current.Store(snapshot)

	if sh.stateDir != "" {
		if err := sh.persistState(); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: failed to persist state after rollback: %v\n", err)
		}
	}

	return nil
}

// LoadPrevious loads the previous revision from state_dir.
// FIX FIND-004: loads the actual previous, not the current.
func (sh *SnapshotHolder) LoadPrevious(compiler *ManifestCompiler) (*RuntimeSnapshot, error) {
	// First try in-memory previous.
	if prev := sh.previous.Load(); prev != nil {
		return prev, nil
	}

	// Fall back to state_dir.
	if sh.stateDir == "" {
		return nil, fmt.Errorf("no previous revision available")
	}

	stateFile := filepath.Join(sh.stateDir, "state.json")
	data, err := os.ReadFile(stateFile)
	if err != nil {
		return nil, fmt.Errorf("read state.json: %w", err)
	}

	var state struct {
		ActiveRevision   string `json:"active_revision"`
		PreviousRevision string `json:"previous_revision"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("parse state.json: %w", err)
	}

	if state.PreviousRevision == "" {
		return nil, fmt.Errorf("no previous revision in state.json")
	}

	// Load the previous revision file.
	revPath := filepath.Join(sh.stateDir, "revisions", state.PreviousRevision+".json")
	result := compiler.CompileFromFile(revPath)
	if result.Err != nil {
		return nil, fmt.Errorf("compile previous revision: %w", result.Err)
	}

	return result.Snapshot, nil
}

// persistState writes state.json and revision files.
func (sh *SnapshotHolder) persistState() error {
	revisionsDir := filepath.Join(sh.stateDir, "revisions")
	if err := os.MkdirAll(revisionsDir, 0700); err != nil {
		return fmt.Errorf("create state_dir: %w", err)
	}

	current := sh.current.Load()
	previous := sh.previous.Load()

	// Persist current revision file.
	if current != nil {
		if err := sh.persistRevisionFile(revisionsDir, current); err != nil {
			return err
		}
	}

	// Persist previous revision file.
	if previous != nil {
		if err := sh.persistRevisionFile(revisionsDir, previous); err != nil {
			return err
		}
	}

	// Write state.json.
	stateData := map[string]string{
		"updated_at": time.Now().Format(time.RFC3339),
	}
	if current != nil {
		stateData["active_revision"] = current.RevisionID
	}
	if previous != nil {
		stateData["previous_revision"] = previous.RevisionID
	}

	stateJSON, _ := json.MarshalIndent(stateData, "", "  ")
	statePath := filepath.Join(sh.stateDir, "state.json")
	if err := os.WriteFile(statePath, stateJSON, 0600); err != nil {
		return fmt.Errorf("write state.json: %w", err)
	}

	return nil
}

// persistRevisionFile writes a single revision file.
func (sh *SnapshotHolder) persistRevisionFile(dir string, snapshot *RuntimeSnapshot) error {
	revPath := filepath.Join(dir, snapshot.RevisionID+".json")
	// Skip if already exists (revision files are immutable).
	if _, err := os.Stat(revPath); err == nil {
		return nil
	}

	data, err := json.MarshalIndent(snapshot.Config, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal revision: %w", err)
	}

	if err := os.WriteFile(revPath, data, 0600); err != nil {
		return fmt.Errorf("write revision %s: %w", snapshot.RevisionID, err)
	}
	return nil
}

// LoadLastKnownGood loads the active revision from state_dir (for startup recovery).
func (sh *SnapshotHolder) LoadLastKnownGood(compiler *ManifestCompiler) (*RuntimeSnapshot, error) {
	if sh.stateDir == "" {
		return nil, fmt.Errorf("state_dir not configured")
	}

	stateFile := filepath.Join(sh.stateDir, "state.json")
	if _, err := os.Stat(stateFile); os.IsNotExist(err) {
		// Fall back to legacy last-known-good.json.
		manifestPath := filepath.Join(sh.stateDir, "last-known-good.json")
		if _, err := os.Stat(manifestPath); os.IsNotExist(err) {
			return nil, fmt.Errorf("no persisted manifest found")
		}
		result := compiler.CompileFromFile(manifestPath)
		if result.Err != nil {
			return nil, fmt.Errorf("compile last-known-good: %w", result.Err)
		}
		return result.Snapshot, nil
	}

	data, err := os.ReadFile(stateFile)
	if err != nil {
		return nil, fmt.Errorf("read state.json: %w", err)
	}

	var state struct {
		ActiveRevision string `json:"active_revision"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("parse state.json: %w", err)
	}

	if state.ActiveRevision == "" {
		return nil, fmt.Errorf("no active revision in state.json")
	}

	revPath := filepath.Join(sh.stateDir, "revisions", state.ActiveRevision+".json")
	result := compiler.CompileFromFile(revPath)
	if result.Err != nil {
		return nil, fmt.Errorf("compile active revision: %w", result.Err)
	}

	return result.Snapshot, nil
}

// ========== Config 扩展：支持 Runtime Snapshot ==========

// RuntimeRevision 返回当前运行时配置版本信息
func (c Config) RuntimeRevision() string {
	// 这里返回一个占位符，实际版本由 SnapshotHolder 管理
	return "unknown"
}
