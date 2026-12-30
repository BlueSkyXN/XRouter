package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func operationFixture(t *testing.T) (*Server, Config) {
	t.Helper()
	t.Setenv("OPERATION_ADMIN_TEST", "operation-admin")
	cfg := testConfigWithTarget("t")
	cfg.Server.StateDir = t.TempDir()
	cfg.Admin.APIKeysEnv = "OPERATION_ADMIN_TEST"
	cfg.Routes = map[string]RouteConfig{"svc": {Type: "direct", Target: "t"}}
	cfg.applyDefaults()
	s, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, cfg
}
func operationPayload(t *testing.T, cfg Config, id, expected string) map[string]any {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err = json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	delete(value, "server")
	delete(value, "admin")
	return map[string]any{"operation_id": id, "expected_active_revision": expected, "manifest": value}
}
func callOperation(t *testing.T, s *Server, method, path string, input any) (*httptest.ResponseRecorder, RuntimeOperation) {
	t.Helper()
	b, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer operation-admin")
	w := httptest.NewRecorder()
	s.adminRoutes().ServeHTTP(w, r)
	var out RuntimeOperation
	json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}
func changedOperationConfig(cfg Config, quality float64) Config {
	raw, _ := json.Marshal(cfg)
	json.Unmarshal(raw, &cfg)
	for id, m := range cfg.Models {
		m.Quality = quality
		cfg.Models[id] = m
	}
	return cfg
}
func TestRuntimeOperationReceiptPreventsReplayAndSurvivesRestart(t *testing.T) {
	s, cfg := operationFixture(t)
	base := s.CurrentRevision().RevisionID
	id := "op_" + strings.Repeat("a", 32)
	input := operationPayload(t, changedOperationConfig(cfg, .23), id, base)
	w, receipt := callOperation(t, s, "POST", "/admin/v1/runtime/apply", input)
	if w.Code != 200 || receipt.Status != "committed" || receipt.Revision == base {
		t.Fatal(w.Code, w.Body.String())
	}
	id2 := "op_" + strings.Repeat("b", 32)
	w, second := callOperation(t, s, "POST", "/admin/v1/runtime/apply", operationPayload(t, changedOperationConfig(cfg, .37), id2, receipt.Revision))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w, replay := callOperation(t, s, "POST", "/admin/v1/runtime/apply", input)
	if w.Code != 200 || replay.Revision != receipt.Revision || s.CurrentRevision().RevisionID != second.Revision {
		t.Fatal("operation was re-executed", w.Body.String())
	}
	w, _ = callOperation(t, s, "POST", "/admin/v1/runtime/apply", operationPayload(t, cfg, id, base))
	if w.Code != 409 {
		t.Fatal("operation ID accepted different payload", w.Code)
	}
	s, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w, replay = callOperation(t, s, "GET", "/admin/v1/runtime/operations/"+id, nil)
	if w.Code != 200 || replay.Status != "committed" || replay.Revision != receipt.Revision {
		t.Fatal("receipt lost on restart")
	}
}
func TestRuntimeOperationCancelFencesLateApplyAndRollback(t *testing.T) {
	s, cfg := operationFixture(t)
	base := s.CurrentRevision().RevisionID
	id := "op_" + strings.Repeat("c", 32)
	w, _ := callOperation(t, s, "GET", "/admin/v1/runtime/operations/"+id, nil)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	w, _ = callOperation(t, s, "POST", "/admin/v1/runtime/operations/"+id+"/cancel", map[string]string{"expected_active_revision": "stale"})
	if w.Code != 409 {
		t.Fatal("cancel ignored CAS", w.Code)
	}
	w, v := callOperation(t, s, "POST", "/admin/v1/runtime/operations/"+id+"/cancel", map[string]string{"expected_active_revision": base})
	if w.Code != 200 || v.Status != "canceled" {
		t.Fatal(w.Code, w.Body.String())
	}
	s, err := NewServerChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w, v = callOperation(t, s, "POST", "/admin/v1/runtime/apply", operationPayload(t, changedOperationConfig(cfg, .44), id, base))
	if w.Code != 409 || v.Status != "canceled" || s.CurrentRevision().RevisionID != base {
		t.Fatal("late apply escaped cancellation", w.Body.String())
	}
	w, v = callOperation(t, s, "POST", "/admin/v1/runtime/rollback", map[string]string{"operation_id": id, "expected_active_revision": base})
	if w.Code != 409 || v.Status != "canceled" {
		t.Fatal("late rollback escaped cancellation")
	}
}
func TestRuntimeOperationCrashRecoveryAtCommitBoundary(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_commit", true: "after_commit"}[committed], func(t *testing.T) {
			s, cfg := operationFixture(t)
			id := "op_" + strings.Repeat("d", 32)
			base := s.CurrentRevision().RevisionID
			next := changedOperationConfig(cfg, .49)
			input := operationPayload(t, next, id, base)
			digestInput, _ := json.Marshal(input["manifest"])
			hash, _ := operationDigest("apply", base, digestInput)
			pending := &RuntimeOperation{Schema: "xrouter.operation.v1", ID: id, Kind: "apply", Expected: base, RequestDigest: hash, Status: "pending", CreatedAt: time.Now().UTC()}
			if err := s.operations.save("pending.json", pending); err != nil {
				t.Fatal(err)
			}
			if committed {
				raw, _ := json.Marshal(next)
				s.cfgMu.Lock()
				_, _, err := s.applyManifestLocked(raw, "test", base, id)
				s.cfgMu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			restarted, err := NewServerChecked(cfg)
			if err != nil {
				t.Fatal(err)
			}
			w, receipt := callOperation(t, restarted, "GET", "/admin/v1/runtime/operations/"+id, nil)
			want := "interrupted"
			if committed {
				want = "committed"
			}
			if w.Code != 200 || receipt.Status != want {
				t.Fatal(w.Code, w.Body.String())
			}
			before := restarted.CurrentRevision().RevisionID
			_, replayed := callOperation(t, restarted, "POST", "/admin/v1/runtime/apply", input)
			if replayed.Status != want || restarted.CurrentRevision().RevisionID != before {
				t.Fatal("interrupted operation was retried")
			}
		})
	}
}
func TestRuntimeOperationReceiptFailureBlocksNextCommit(t *testing.T) {
	s, cfg := operationFixture(t)
	id := "op_" + strings.Repeat("e", 32)
	blocked := filepath.Join(s.operations.dir, id+".json")
	base := s.CurrentRevision().RevisionID
	next := changedOperationConfig(cfg, .57)
	digestInput, _ := json.Marshal(operationPayload(t, next, id, base)["manifest"])
	hash, _ := operationDigest("apply", base, digestInput)
	pending := &RuntimeOperation{Schema: "xrouter.operation.v1", ID: id, Kind: "apply", Expected: base, RequestDigest: hash, Status: "pending", CreatedAt: time.Now().UTC()}
	if err := s.operations.save("pending.json", pending); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(next)
	s.cfgMu.Lock()
	_, _, err := s.applyManifestLocked(raw, "test", base, id)
	s.cfgMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	pending.Status = "committed"
	if err := s.operations.finish(pending); err == nil {
		t.Fatal("receipt failure not injected")
	}
	committed := s.CurrentRevision().RevisionID
	raw, _ = json.Marshal(cfg)
	if err := s.ApplyManifest(raw, "test"); err == nil || s.CurrentRevision().RevisionID != committed {
		t.Fatal("advanced past unrecoverable receipt")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyManifest(raw, "test"); err != nil {
		t.Fatal(err)
	}
	w, receipt := callOperation(t, s, "GET", "/admin/v1/runtime/operations/"+id, nil)
	if w.Code != 200 || receipt.Revision != committed {
		t.Fatal("committed receipt not recovered")
	}
}
func TestConcurrentRuntimeOperationExecutesOnce(t *testing.T) {
	s, cfg := operationFixture(t)
	base := s.CurrentRevision().RevisionID
	id := "op_" + strings.Repeat("f", 32)
	input := operationPayload(t, changedOperationConfig(cfg, .63), id, base)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, _ := callOperation(t, s, http.MethodPost, "/admin/v1/runtime/apply", input)
			if w.Code != 200 {
				t.Error(w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	if s.snapshots.Previous().RevisionID != base {
		t.Fatal("duplicate operation altered predecessor")
	}
}
func TestServicePublicationCapabilityGate(t *testing.T) {
	s, cfg := operationFixture(t)
	cfg.Services = map[string]ServiceSpec{"public": {Route: "svc", Targets: []string{"t"}, MaxCalls: 1}}
	for _, route := range []RouteConfig{
		{Type: "mov", Flow: "map_reduce_specialists_v1", References: []string{"t"}, Aggregator: "t"},
		{Type: "direct", Target: "t", ShadowTargets: []string{"t"}},
		{Type: "direct", Target: "t", Fallbacks: []string{"t"}},
		{Type: "auto", Candidates: []string{"t"}, MultiModel: "always"},
		{Type: "auto", Candidates: []string{"t"}, MoARoute: "multi"},
	} {
		cfg.Routes["svc"] = route
		cfg.applyDefaults()
		raw, _ := json.Marshal(cfg)
		if s.compiler.Compile(raw, "test").Err == nil {
			t.Fatalf("unimplemented service published: %+v", route)
		}
	}
	cfg.Routes["svc"] = RouteConfig{Type: "direct", Target: "t"}
	cfg.applyDefaults()
	raw, _ := json.Marshal(cfg)
	if result := s.compiler.Compile(raw, "test"); result.Err != nil {
		t.Fatal(result.Err)
	}
	// B08：single-model two_stage_v1 以 auto_v1 发布；资源闭包必须落在服务 targets 内。
	cfg.Services["public"] = ServiceSpec{Route: "svc", Targets: []string{"t", "t2"}, MaxCalls: 1}
	cfg.Targets["t2"] = cfg.Targets["t"]
	cfg.Routes["svc"] = RouteConfig{Type: "auto", Candidates: []string{"t", "t2"}}
	cfg.applyDefaults()
	raw, _ = json.Marshal(cfg)
	if result := s.compiler.Compile(raw, "test"); result.Err != nil {
		t.Fatalf("auto_v1 service rejected: %v", result.Err)
	}
	cfg.Services["public"] = ServiceSpec{Route: "svc", Targets: []string{"t"}, MaxCalls: 1}
	raw, _ = json.Marshal(cfg)
	if result := s.compiler.Compile(raw, "test"); result.Err == nil || !strings.Contains(result.Err.Error(), "excludes route resource") {
		t.Fatalf("closure escape not rejected: %v", result.Err)
	}
	w, _ := callOperation(t, s, "GET", "/admin/v1/capabilities", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "direct_v1") || !strings.Contains(w.Body.String(), "auto_v1") {
		t.Fatal(w.Body.String())
	}
}
