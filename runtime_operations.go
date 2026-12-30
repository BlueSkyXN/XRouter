package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var runtimeOperationID = regexp.MustCompile(`^op_[A-Za-z0-9_-]{20,100}$`)
var ErrOperationConflict = errors.New("operation ID is already bound to a different request")

type RuntimeOperation struct {
	Schema         string    `json:"schema"`
	ID             string    `json:"operation_id"`
	Kind           string    `json:"kind"`
	Expected       string    `json:"expected_active_revision"`
	RequestDigest  string    `json:"request_digest,omitempty"`
	Status         string    `json:"status"`
	Revision       string    `json:"revision_id,omitempty"`
	RevisionDigest string    `json:"revision_digest,omitempty"`
	Unchanged      bool      `json:"unchanged,omitempty"`
	ErrorCode      string    `json:"error_code,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	FinishedAt     time.Time `json:"finished_at,omitempty"`
}

// 所有操作使用 Server.cfgMu 串行化；pending 与 state.json 的提交标记用于崩溃恢复。
// 终态回执和取消墓碑不自动清理，避免迟到请求重新使用旧 operation ID。
type RuntimeOperations struct{ dir string }

func openRuntimeOperations(stateDir string) (*RuntimeOperations, error) {
	dir := filepath.Join(stateDir, "operations")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &RuntimeOperations{dir: dir}, nil
}
func (o *RuntimeOperations) readFile(path string) (*RuntimeOperation, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var v RuntimeOperation
	if len(b) > 16384 || decodeAdminJSON(b, &v) != nil || v.Schema != "xrouter.operation.v1" || !runtimeOperationID.MatchString(v.ID) {
		return nil, fmt.Errorf("invalid runtime operation record")
	}
	switch v.Status {
	case "pending", "committed", "conflict", "rejected", "interrupted", "canceled":
	default:
		return nil, fmt.Errorf("invalid runtime operation state")
	}
	return &v, nil
}
func (o *RuntimeOperations) read(id string) (*RuntimeOperation, error) {
	if !runtimeOperationID.MatchString(id) {
		return nil, fmt.Errorf("invalid operation ID")
	}
	v, err := o.readFile(filepath.Join(o.dir, id+".json"))
	if err == nil && v != nil && v.ID != id {
		return nil, fmt.Errorf("operation record ID mismatch")
	}
	return v, err
}
func (o *RuntimeOperations) save(name string, v *RuntimeOperation) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(o.dir, name), b)
}
func (o *RuntimeOperations) finish(v *RuntimeOperation) error {
	if err := o.save(v.ID+".json", v); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(o.dir, "pending.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// 调用者持有 cfgMu，或处于尚未对外服务的启动阶段。未成功归档之前不允许下一次配置提交。
func (s *Server) recoverRuntimeOperation() error {
	o := s.operations
	if o == nil {
		return nil
	}
	pending, err := o.readFile(filepath.Join(o.dir, "pending.json"))
	if err != nil || pending == nil {
		return err
	}
	if final, err := o.read(pending.ID); err != nil {
		return err
	} else if final != nil {
		if final.RequestDigest != pending.RequestDigest || final.Status == "pending" {
			return fmt.Errorf("operation recovery record mismatch")
		}
		return o.finish(final)
	}
	st, err := s.snapshots.readState()
	if err != nil {
		return err
	}
	pending.FinishedAt = time.Now().UTC()
	if st.OperationID == pending.ID {
		pending.Status, pending.Revision = "committed", st.Active
		pending.RevisionDigest = s.runtime().RevisionDigest
		pending.Unchanged = pending.Kind == "apply" && pending.Expected == st.Active
	} else {
		pending.Status, pending.ErrorCode = "interrupted", "operation_not_committed"
	}
	return o.finish(pending)
}

func operationDigest(kind, expected string, manifest []byte) (string, error) {
	var content any
	if len(manifest) > 0 {
		d := json.NewDecoder(bytes.NewReader(manifest))
		d.UseNumber()
		if err := d.Decode(&content); err != nil {
			return "", err
		}
	}
	b, err := json.Marshal(map[string]any{"kind": kind, "expected_active_revision": expected, "manifest": content})
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}

func (s *Server) executeRuntimeOperation(id, kind, expected string, manifest, digestInput []byte) (*RuntimeOperation, error) {
	if !runtimeOperationID.MatchString(id) || expected == "" {
		return nil, fmt.Errorf("operation_id and expected_active_revision are required")
	}
	hash, err := operationDigest(kind, expected, digestInput)
	if err != nil {
		return nil, err
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.operations == nil {
		return nil, fmt.Errorf("runtime operations require server.state_dir")
	}
	if err = s.recoverRuntimeOperation(); err != nil {
		return nil, err
	}
	o := s.operations
	old, err := o.read(id)
	if err != nil {
		return nil, err
	}
	if old != nil {
		if old.Status != "canceled" && old.RequestDigest != hash {
			return nil, ErrOperationConflict
		}
		return old, nil
	}
	v := &RuntimeOperation{Schema: "xrouter.operation.v1", ID: id, Kind: kind, Expected: expected, RequestDigest: hash, Status: "pending", CreatedAt: time.Now().UTC()}
	if err = o.save("pending.json", v); err != nil {
		return nil, err
	}
	var snap *RuntimeSnapshot
	if kind == "apply" {
		snap, v.Unchanged, err = s.applyManifestLocked(manifest, "inline", expected, id)
	} else if kind == "rollback" {
		snap, err = s.rollbackLocked(expected, id)
	} else {
		err = fmt.Errorf("invalid runtime operation")
	}
	v.FinishedAt = time.Now().UTC()
	if err != nil {
		v.Status, v.ErrorCode = "rejected", "runtime_operation_rejected"
		if errors.Is(err, ErrRevisionConflict) {
			v.Status, v.ErrorCode = "conflict", "revision_conflict"
		}
		if errors.Is(err, ErrNoPreviousRevision) {
			v.Status, v.ErrorCode = "conflict", "no_previous_revision"
		}
	} else {
		v.Status, v.Revision, v.RevisionDigest = "committed", snap.RevisionID, snap.RevisionDigest
	}
	if err = o.finish(v); err != nil {
		return nil, err
	}
	return v, nil
}

func writeOperationResult(w http.ResponseWriter, v *RuntimeOperation, err error) {
	if err != nil {
		code := 503
		if errors.Is(err, ErrRevisionConflict) || errors.Is(err, ErrOperationConflict) {
			code = 409
		}
		writeError(w, code, "runtime_operation_error", err.Error())
		return
	}
	code := 200
	if v.Status == "rejected" {
		code = 400
	}
	if v.Status == "conflict" || v.Status == "canceled" || v.Status == "interrupted" {
		code = 409
	}
	writeJSON(w, code, v)
}

func (a *AdminAPI) handleRuntimeOperation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !runtimeOperationID.MatchString(id) {
		writeError(w, 400, "invalid_operation_id", "invalid operation ID")
		return
	}
	var in struct {
		Expected string `json:"expected_active_revision"`
	}
	if r.Method == http.MethodPost {
		b, err := a.readAdminBody(r)
		if err != nil || decodeAdminJSON(b, &in) != nil || in.Expected == "" {
			writeError(w, 400, "invalid_request", "expected_active_revision is required")
			return
		}
	}
	s := a.server
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.operations == nil {
		writeError(w, 409, "operations_unavailable", "runtime operations require state_dir")
		return
	}
	if err := s.recoverRuntimeOperation(); err != nil {
		writeOperationResult(w, nil, err)
		return
	}
	v, err := s.operations.read(id)
	if err != nil {
		writeOperationResult(w, nil, err)
		return
	}
	if r.Method == http.MethodPost && v == nil {
		if s.runtime().RevisionID != in.Expected {
			writeOperationResult(w, nil, ErrRevisionConflict)
			return
		}
		// 先持久化墓碑，再返回取消成功；任何迟到 apply/rollback 都会命中同一 ID。
		v = &RuntimeOperation{Schema: "xrouter.operation.v1", ID: id, Kind: "cancel", Expected: in.Expected, Status: "canceled", CreatedAt: time.Now().UTC(), FinishedAt: time.Now().UTC()}
		if err = s.operations.save(id+".json", v); err != nil {
			writeOperationResult(w, nil, err)
			return
		}
	}
	if v == nil {
		writeError(w, 404, "operation_not_found", "operation has not been observed; absence is not proof of cancellation")
		return
	}
	writeJSON(w, 200, v)
}
