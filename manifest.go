package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RuntimeSnapshot 是不可变的运行时配置快照
type RuntimeSnapshot struct {
	OperationID string `json:"-"`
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
	return mc.compile(data, sourcePath, "")
}

func (mc *ManifestCompiler) compile(data []byte, sourcePath, restoredStateDir string) CompileResult {
	result := CompileResult{Problems: make([]string, 0)}

	// Step 1: Strict Decode (shared entry point, FIX FIND-006)
	cfg, err := StrictDecodeConfig(data)
	if err != nil {
		result.Err = fmt.Errorf("strict decode: %w", err)
		return result
	}

	if err := cfg.validateRawValues(); err != nil {
		result.Err = err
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
	// 仅在读取或复核持久版本时使用当前状态目录。旧文件可能仍记着备份前的路径；
	// state_dir 属于启动设置，不参与版本摘要，普通发布仍按输入校验。
	if restoredStateDir != "" {
		cfg.Server.StateDir = restoredStateDir
	}
	if err := cfg.resolveSecrets(); err != nil {
		result.Err = err
		return result
	}
	catalog := cfg.Resolve()

	// Step 5: Detect Cycle/Conflict
	cycles := detectReferenceCycles(cfg)
	if len(cycles) > 0 {
		result.Problems = append(result.Problems, cycles...)
		result.Err = fmt.Errorf("reference cycles detected: %v", cycles)
		return result
	}

	// Step 6: Compute Revision Digest
	cfg.Runtime = catalog
	digest := configRevisionDigest(cfg)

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
	return mc.compileFromFile(path, "")
}

func (mc *ManifestCompiler) compileFromFile(path, restoredStateDir string) CompileResult {
	data, err := readConfigFile(path)
	if err != nil {
		return CompileResult{Err: fmt.Errorf("read manifest: %w", err)}
	}
	return mc.compile(data, path, restoredStateDir)
}

// detectReferenceCycles 检测引用循环
func detectReferenceCycles(cfg Config) []string {
	var problems []string

	// 检测 Route → MoA Route 循环
	for routeID, route := range cfg.Routes {
		if route.MoARoute != "" {
			visited := make(map[string]bool)
			if hasRouteCycle(routeID, route.MoARoute, cfg.Routes, visited) {
				problems = append(problems, fmt.Sprintf("route %q has circular moa_route reference", routeID))
			}
		}
	}

	sort.Strings(problems)
	return problems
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
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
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

// Snapshot files contain only restartable configuration, never resolved credentials.
var ErrNoPreviousRevision = errors.New("no previous revision available")
var revisionNamePattern = regexp.MustCompile(`^rev_[0-9a-f]{12,64}$`)

type SnapshotHolder struct {
	current  atomic.Pointer[RuntimeSnapshot]
	previous atomic.Pointer[RuntimeSnapshot]
	mu       sync.Mutex
	stateDir string
}

func NewSnapshotHolder(dir string) *SnapshotHolder    { return &SnapshotHolder{stateDir: dir} }
func (sh *SnapshotHolder) Current() *RuntimeSnapshot  { return sh.current.Load() }
func (sh *SnapshotHolder) Previous() *RuntimeSnapshot { return sh.previous.Load() }

func configRevisionDigest(cfg Config) string {
	// Bootstrap fields are not a runtime revision. Secret *sources*, not their values,
	// identify a revision; a same-revision apply still refreshes the runtime keys.
	cfg.Admin = AdminConfig{}
	cfg.Server.Listen = ""
	cfg.Server.StateDir = ""
	cfg.Server.ReadHeaderTimeoutMS = 0
	cfg.Auth.APIKeys = append([]string(nil), cfg.Auth.APIKeys...)
	for i := range cfg.Auth.APIKeys {
		cfg.Auth.APIKeys[i] = "**INLINE**"
	}
	accounts := make(map[string]UpstreamAccountSpec, len(cfg.Accounts))
	for k, a := range cfg.Accounts {
		if a.Credential.Value != "" {
			a.Credential.Value = "**INLINE**"
		}
		headers := make(map[string]string, len(a.Headers))
		for name, v := range a.Headers {
			if sensitiveHeader(name) {
				v = "**INLINE**"
			}
			headers[name] = v
		}
		a.Headers = headers
		accounts[k] = a
	}
	cfg.Accounts = accounts
	b, _ := json.Marshal(cfg)
	return computeRevisionDigest(b)
}
func snapshotForConfig(cfg Config, source string) *RuntimeSnapshot {
	cfg.Runtime = cfg.Resolve()
	d := configRevisionDigest(cfg)
	return &RuntimeSnapshot{RevisionID: "rev_" + d[:12], RevisionDigest: d, CompiledAt: time.Now(), Config: cfg, Catalog: cfg.Runtime, SourcePath: source, SourceHash: d}
}
func sensitiveHeader(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "authorization") || strings.Contains(n, "api-key") || strings.Contains(n, "apikey") || strings.Contains(n, "token") || strings.Contains(n, "secret") || strings.Contains(n, "cookie")
}
func persistableConfig(cfg Config) error {
	if len(cfg.Auth.APIKeys) > 0 {
		return fmt.Errorf("non_persistable_secret: use auth.api_keys_env when server.state_dir is configured")
	}
	for id, a := range cfg.Accounts {
		if a.Credential.Value != "" {
			return fmt.Errorf("non_persistable_secret: account %q must use credential_ref.env or credential_ref.secret", id)
		}
		for h := range a.Headers {
			if sensitiveHeader(h) {
				return fmt.Errorf("non_persistable_secret: account %q contains an inline credential header", id)
			}
		}
		if _, err := urlForPersistence(a.BaseURL); err != nil {
			return fmt.Errorf("non_persistable_secret: account %q: %w", id, err)
		}
	}
	return nil
}
func (sh *SnapshotHolder) Apply(next *RuntimeSnapshot) error {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if next == nil {
		return fmt.Errorf("cannot apply nil snapshot")
	}
	previous := sh.current.Load()
	if previous != nil && previous.RevisionDigest == next.RevisionDigest {
		previous = sh.previous.Load()
	}
	return sh.commit(next, previous)
}
func (sh *SnapshotHolder) RollbackTo(next *RuntimeSnapshot) error {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if next == nil {
		return ErrNoPreviousRevision
	}
	return sh.commit(next, sh.current.Load())
}
func (sh *SnapshotHolder) commit(next, previous *RuntimeSnapshot) error {
	if sh.stateDir != "" {
		if err := sh.persist(next, previous); err != nil {
			return err
		}
	}
	sh.previous.Store(previous)
	sh.current.Store(next)
	return nil
}

type persistedState struct {
	OperationID string `json:"operation_id,omitempty"`
	Active      string `json:"active_revision"`
	Previous    string `json:"previous_revision,omitempty"`
	UpdatedAt   string `json:"updated_at"`
}

func (sh *SnapshotHolder) persist(next, previous *RuntimeSnapshot) error {
	if err := persistableConfig(next.Config); err != nil {
		return err
	}
	if previous != nil {
		if err := persistableConfig(previous.Config); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(sh.stateDir, 0700); err != nil {
		return err
	}
	dir := filepath.Join(sh.stateDir, "revisions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	for _, snap := range []*RuntimeSnapshot{next, previous} {
		if snap != nil {
			if err := sh.persistRevisionFile(dir, snap); err != nil {
				return err
			}
		}
	}
	st := persistedState{Active: next.RevisionID, OperationID: next.OperationID, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if previous != nil {
		st.Previous = previous.RevisionID
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(sh.stateDir, "state.json"), b)
}
func (sh *SnapshotHolder) persistRevisionFile(dir string, snap *RuntimeSnapshot) error {
	if !revisionNamePattern.MatchString(snap.RevisionID) {
		return fmt.Errorf("invalid revision ID")
	}
	if err := persistableConfig(snap.Config); err != nil {
		return err
	}
	path := filepath.Join(dir, snap.RevisionID+".json")
	if b, err := readConfigFile(path); err == nil {
		r := NewManifestCompiler().compile(b, path, sh.stateDir)
		if r.Err != nil {
			return fmt.Errorf("existing revision is corrupt: %w", r.Err)
		}
		if r.Snapshot.RevisionDigest != snap.RevisionDigest {
			return fmt.Errorf("existing revision digest mismatch")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	b, err := json.MarshalIndent(snap.Config, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicFile(path, b)
}

// Write the candidate first; state.json is the commit point. A failed write never
// changes in-memory active/previous. Directory sync is supported on Unix systems.
func writeAtomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".xrouter-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	defer f.Close()
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	// A rename has already committed. Do not report failure and leave RAM on an
	// older revision if the filesystem cannot fsync directories.
	if runtime.GOOS != "windows" {
		if d, e := os.Open(dir); e == nil {
			if e = d.Sync(); e != nil {
				fmt.Fprintln(os.Stderr, "WARNING: state directory fsync failed:", e)
			}
			d.Close()
		}
	}
	return nil
}
func (sh *SnapshotHolder) readState() (persistedState, error) {
	var st persistedState
	b, err := readConfigFile(filepath.Join(sh.stateDir, "state.json"))
	if err != nil {
		return st, err
	}
	if err = json.Unmarshal(b, &st); err != nil {
		return st, err
	}
	if !revisionNamePattern.MatchString(st.Active) || (st.Previous != "" && !revisionNamePattern.MatchString(st.Previous)) {
		return st, fmt.Errorf("invalid persisted revision name")
	}
	if st.OperationID != "" && !runtimeOperationID.MatchString(st.OperationID) {
		return st, fmt.Errorf("invalid persisted operation ID")
	}
	return st, nil
}
func (sh *SnapshotHolder) readRevision(c *ManifestCompiler, id string) (*RuntimeSnapshot, error) {
	if !revisionNamePattern.MatchString(id) {
		return nil, fmt.Errorf("invalid revision name")
	}
	r := c.compileFromFile(filepath.Join(sh.stateDir, "revisions", id+".json"), sh.stateDir)
	if r.Err != nil {
		return nil, r.Err
	}
	if r.Snapshot.RevisionID != id {
		return nil, fmt.Errorf("persisted revision digest mismatch")
	}
	if err := persistableConfig(r.Snapshot.Config); err != nil {
		return nil, err
	}
	return r.Snapshot, nil
}
func (sh *SnapshotHolder) LoadPrevious(c *ManifestCompiler) (*RuntimeSnapshot, error) {
	if p := sh.previous.Load(); p != nil {
		return p, nil
	}
	if sh.stateDir == "" {
		return nil, ErrNoPreviousRevision
	}
	st, err := sh.readState()
	if os.IsNotExist(err) {
		return nil, ErrNoPreviousRevision
	}
	if err != nil {
		return nil, err
	}
	if st.Previous == "" {
		return nil, ErrNoPreviousRevision
	}
	return sh.readRevision(c, st.Previous)
}
func (sh *SnapshotHolder) LoadLastKnownGood(c *ManifestCompiler) (*RuntimeSnapshot, error) {
	st, err := sh.readState()
	if err != nil {
		return nil, err
	}
	return sh.readRevision(c, st.Active)
}
func (sh *SnapshotHolder) Restore(c *ManifestCompiler) (bool, error) {
	if sh.stateDir == "" {
		return false, nil
	}
	st, err := sh.readState()
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	active, err := sh.readRevision(c, st.Active)
	if err != nil {
		return false, err
	}
	var previous *RuntimeSnapshot
	if st.Previous != "" {
		previous, err = sh.readRevision(c, st.Previous)
		if err != nil {
			return false, err
		}
	}
	sh.current.Store(active)
	sh.previous.Store(previous)
	return true, nil
}

func urlForPersistence(base string) (*url.URL, error) {
	u, e := url.Parse(base)
	if e != nil {
		return nil, fmt.Errorf("invalid base_url")
	}
	if u.User != nil || u.RawQuery != "" {
		return nil, fmt.Errorf("base_url cannot contain userinfo or query credentials")
	}
	return u, nil
}
