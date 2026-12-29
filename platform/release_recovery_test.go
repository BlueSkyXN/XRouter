package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestResolveMissingOperationDoesNotReplayPublication(t *testing.T) {
	var applies atomic.Int32
	var cancels atomic.Int32
	var mu sync.Mutex
	var canceled string
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/admin/v1/validate":
			writeJSON(w, 200, map[string]any{"valid": true, "revision_digest": strings.Repeat("c", 64)})
		case r.URL.Path == "/admin/v1/runtime/apply":
			applies.Add(1)
			// 非确定 5xx 不得直接标失败或尝试重发。
			writeJSON(w, 503, map[string]any{"error": "upstream disconnected"})
		case r.URL.Path == "/admin/v1/runtime/status":
			writeJSON(w, 200, map[string]any{"revision_id": "rev_old"})
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			if in["expected_active_revision"] != "rev_old" {
				fail(w, 409, "conflict")
				return
			}
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/admin/v1/runtime/operations/"), "/cancel")
			mu.Lock()
			canceled = id
			mu.Unlock()
			cancels.Add(1)
			writeJSON(w, 200, map[string]any{"schema": "xrouter.operation.v1", "operation_id": id, "status": "canceled", "kind": "cancel"})
		default:
			http.NotFound(w, r)
		}
	}))
	cookie := adminLogin(t, s)
	in := map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "expected_revision": "rev_old"}
	w := request(t, s, "POST", "/api/publish", in, cookie)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var rel map[string]any
	json.Unmarshal(w.Body.Bytes(), &rel)
	id := rel["id"].(string)
	w = request(t, s, "POST", "/api/publish", in, cookie)
	if w.Code != 409 || applies.Load() != 1 {
		t.Fatal("uncertain publication replayed")
	}
	path := "/api/releases/" + id + "/resolve"
	w = request(t, s, "POST", path, map[string]any{"expected_revision": "rev_old"}, cookie)
	if w.Code != 400 || cancels.Load() != 0 {
		t.Fatal("recovery did not require confirmation")
	}
	w = request(t, s, "POST", path, map[string]any{"confirm": true, "expected_revision": "stale"}, cookie)
	if w.Code != 409 {
		t.Fatal("recovery ignored CAS")
	}
	w = request(t, s, "POST", path, map[string]any{"confirm": true, "expected_revision": "rev_old"}, cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "canceled") {
		t.Fatal(w.Code, w.Body.String())
	}
	var opID, receipt string
	if err := s.db.QueryRow("SELECT core_operation_id,core_receipt FROM releases WHERE id=?", id).Scan(&opID, &receipt); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	same := canceled == opID
	mu.Unlock()
	if !same || !strings.Contains(receipt, opID) || applies.Load() != 1 || cancels.Load() != 1 {
		t.Fatal("recovery not bound to operation")
	}
	w = request(t, s, "POST", "/api/publish", in, cookie)
	if w.Code != 202 || applies.Load() != 2 {
		t.Fatal("explicit new publication still blocked", w.Code)
	}
}

func TestOperationReceiptProvesCommitBeyondPreviousRevision(t *testing.T) {
	id := "op_" + strings.Repeat("z", 32)
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/v1/runtime/status" {
			writeJSON(w, 200, map[string]any{"revision_id": "rev_later", "previous_revision": "rev_middle"})
			return
		}
		if r.URL.Path == "/admin/v1/runtime/operations/"+id {
			writeJSON(w, 200, map[string]any{"schema": "xrouter.operation.v1", "operation_id": id, "kind": "apply", "expected_active_revision": "rev_base", "status": "committed", "revision_id": "rev_target"})
			return
		}
		t.Errorf("unexpected mutation or request: %s", r.URL.Path)
	}))
	if _, err := s.db.Exec("INSERT INTO releases(id,status,expected_revision,revision,created_at,core_operation_id) VALUES('r','unconfirmed','rev_base','rev_target',?,?)", now(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.readAndReconcileRuntime(context.Background()); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow("SELECT status FROM releases WHERE id='r'").Scan(&state); err != nil || state != "superseded" {
		t.Fatal(state, err)
	}
}

func TestPublicationAuditFailurePreventsCoreMutation(t *testing.T) {
	var applies atomic.Int32
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/v1/validate" {
			writeJSON(w, 200, map[string]any{"valid": true, "revision_digest": strings.Repeat("d", 64)})
			return
		}
		applies.Add(1)
		w.WriteHeader(500)
	}))
	cookie := adminLogin(t, s)
	if _, err := s.db.Exec("CREATE TRIGGER fail_audit BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT,'test failure'); END"); err != nil {
		t.Fatal(err)
	}
	w := request(t, s, "POST", "/api/publish", map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "expected_revision": "rev_old"}, cookie)
	if w.Code != 500 || applies.Load() != 0 {
		t.Fatal("mutation bypassed audit failure", w.Code, applies.Load())
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM releases").Scan(&n); err != nil || n != 0 {
		t.Fatal("partial release intent committed", n, err)
	}
}
