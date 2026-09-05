package main

import (
	"encoding/json"
	"net/http/httptest"
	"sync"
	"testing"
)

// ========== TASK-003 Regression Tests (FIND-001, FIND-002, FIND-004) ==========

// VAL-001: Same-config apply preserves route/target availability.
// FIX FIND-001: after apply, Config.Runtime must remain populated.
func TestApplySameConfigPreservesRoutes(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)

	// Verify dry-run works before apply.
	body := map[string]any{
		"model":    "gpt-4o-mini",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
	}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	_, err = s.resolve("gpt-4o-mini", body, APIChat, req)
	if err != nil {
		t.Fatalf("before apply: resolve failed: %v", err)
	}

	// Apply the same config as inline manifest.
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyManifest(data, "inline"); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	// Verify dry-run still works after apply.
	req2 := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	_, err = s.resolve("gpt-4o-mini", body, APIChat, req2)
	if err != nil {
		t.Fatalf("after apply: resolve failed: %v", err)
	}

	// Verify Runtime.Targets is populated.
	if len(s.cfg.Runtime.Targets) == 0 {
		t.Fatal("after apply: Runtime.Targets is empty")
	}
}

// VAL-002: Invalid apply preserves active state.
func TestInvalidApplyPreservesActive(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)

	revBefore := s.CurrentRevision()

	// Apply invalid JSON.
	err = s.ApplyManifest([]byte(`{invalid json}`), "inline")
	if err == nil {
		t.Fatal("expected apply of invalid JSON to fail")
	}

	// Verify active revision unchanged.
	revAfter := s.CurrentRevision()
	if revBefore.RevisionID != revAfter.RevisionID {
		t.Fatal("active revision should not change after failed apply")
	}

	// Verify routes still work.
	body := map[string]any{
		"model":    "gpt-4o-mini",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
	}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	_, err = s.resolve("gpt-4o-mini", body, APIChat, req)
	if err != nil {
		t.Fatalf("after failed apply: resolve failed: %v", err)
	}
}

// VAL-003: A -> apply B -> rollback == A.
// FIX FIND-004: rollback now loads the previous revision, not the current.
func TestApplyThenRollbackRestoresPrevious(t *testing.T) {
	cfgA, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfgA)

	// Record initial state.
	initialRoutes := len(s.cfg.Routes)

	// Build a modified config B (different routes count).
	cfgBData, _ := json.Marshal(cfgA)

	// Modify B: add a synthetic field change by adding a new route.
	var rawB map[string]any
	json.Unmarshal(cfgBData, &rawB)
	routes := rawB["routes"].(map[string]any)
	routes["test-route-b"] = map[string]any{
		"type":   "direct",
		"kind":   "direct",
		"target": "openai-fast",
	}
	modifiedB, _ := json.Marshal(rawB)

	// Apply B.
	err = s.ApplyManifest(modifiedB, "inline-b")
	if err != nil {
		t.Fatalf("apply B failed: %v", err)
	}

	// Verify B is active (has the new route).
	if _, ok := s.cfg.Routes["test-route-b"]; !ok {
		t.Fatal("after apply B: test-route-b should exist")
	}

	// Rollback.
	err = s.RollbackToLastKnownGood()
	if err != nil {
		t.Fatalf("rollback failed: %v", err)
	}

	// Verify A is active (original routes count).
	if len(s.cfg.Routes) != initialRoutes {
		t.Fatalf("after rollback: expected %d routes, got %d", initialRoutes, len(s.cfg.Routes))
	}

	// Verify the added route is gone.
	if _, ok := s.cfg.Routes["test-route-b"]; ok {
		t.Fatal("after rollback: test-route-b should NOT exist")
	}

	// Verify routes still work.
	body := map[string]any{
		"model":    "gpt-4o-mini",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
	}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	_, err = s.resolve("gpt-4o-mini", body, APIChat, req)
	if err != nil {
		t.Fatalf("after rollback: resolve failed: %v", err)
	}
}

// VAL-005: Concurrent apply/read under race detector should have no race.
// FIX FIND-002: all config-derived objects are swapped atomically.
func TestConcurrentApplyAndReadNoRace(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)

	cfgData, _ := json.Marshal(cfg)

	var wg sync.WaitGroup
	const iterations = 50

	// Concurrent readers (simulate handler with config read lock).
	for i := 0; i < iterations; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := map[string]any{
				"model":    "gpt-4o-mini",
				"messages": []any{map[string]any{"role": "user", "content": "hello"}},
			}
			req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			s.cfgMu.RLock()
			s.resolve("gpt-4o-mini", body, APIChat, req)
			s.cfgMu.RUnlock()
		}()
	}

	// Concurrent appliers.
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.ApplyManifest(cfgData, "inline")
		}()
	}

	// Concurrent models handler (with config read lock).
	for i := 0; i < iterations; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/v1/models", nil)
			s.cfgMu.RLock()
			s.handleModels(rec, req)
			s.cfgMu.RUnlock()
		}()
	}

	wg.Wait()

	// Verify state is consistent after concurrent operations.
	if len(s.cfg.Runtime.Targets) == 0 {
		t.Fatal("after concurrent ops: Runtime.Targets should not be empty")
	}
}

// VAL-001: Apply preserves Config.Runtime population.
func TestApplyPopulatesConfigRuntime(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)

	data, _ := json.Marshal(cfg)
	if err := s.ApplyManifest(data, "inline"); err != nil {
		t.Fatal(err)
	}

	// Verify Runtime is populated.
	if len(s.cfg.Runtime.Targets) == 0 {
		t.Fatal("Runtime.Targets should be populated after apply")
	}
	if len(s.cfg.Runtime.Endpoints) == 0 {
		t.Fatal("Runtime.Endpoints should be populated after apply")
	}

	// Verify specific target exists.
	if _, ok := s.cfg.Runtime.Targets["openai-fast"]; !ok {
		t.Fatal("openai-fast target should exist in Runtime.Targets after apply")
	}
}
