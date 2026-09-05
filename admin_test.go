package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// ========== TASK-004 Admin Permission Tests (FIND-003, VAL-011~013) ==========

// VAL-011: Public listener does not register admin routes.
func TestPublicListenerReturns404ForAdmin(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)
	handler := s.routes()

	// Try accessing admin endpoint on public mux.
	req := httptest.NewRequest("GET", "/admin/v1/runtime/status", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	// Should be 404 (not found), not 401 (unauthorized).
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on public listener for /admin/v1/*, got %d", rec.Code)
	}
}

// VAL-011: Anonymous access to admin returns 401.
func TestAdminAnonymousReturns401(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)
	admin := NewAdminAPI(s)

	req := httptest.NewRequest("GET", "/admin/v1/runtime/status", nil)
	rec := httptest.NewRecorder()
	admin.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for anonymous admin access, got %d", rec.Code)
	}
}

// VAL-011: Data key on admin returns 403.
func TestAdminDataKeyReturns403(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	// Set a data API key.
	cfg.Auth.APIKeys = []string{"data-key-123"}
	s := NewServer(cfg)
	admin := NewAdminAPI(s)

	req := httptest.NewRequest("GET", "/admin/v1/runtime/status", nil)
	req.Header.Set("Authorization", "Bearer data-key-123")
	rec := httptest.NewRecorder()
	admin.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for data key on admin, got %d", rec.Code)
	}
}

// VAL-011: Admin key grants access.
func TestAdminKeyGrantsAccess(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	// Set admin key via env var.
	os.Setenv("XROUTER_ADMIN_TEST_KEY", "admin-key-456")
	defer os.Unsetenv("XROUTER_ADMIN_TEST_KEY")
	cfg.Admin.APIKeysEnv = "XROUTER_ADMIN_TEST_KEY"

	s := NewServer(cfg)
	admin := NewAdminAPI(s)

	req := httptest.NewRequest("GET", "/admin/v1/runtime/status", nil)
	req.Header.Set("Authorization", "Bearer admin-key-456")
	rec := httptest.NewRecorder()
	admin.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		body := rec.Body.String()
		t.Fatalf("expected 200 for admin key, got %d: %s", rec.Code, body)
	}
}

// VAL-012: Export does not contain secrets.
func TestAdminExportRedactsSecrets(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	os.Setenv("XROUTER_ADMIN_TEST_KEY", "admin-key-789")
	defer os.Unsetenv("XROUTER_ADMIN_TEST_KEY")
	cfg.Admin.APIKeysEnv = "XROUTER_ADMIN_TEST_KEY"

	s := NewServer(cfg)
	admin := NewAdminAPI(s)

	req := httptest.NewRequest("GET", "/admin/v1/runtime/export", nil)
	req.Header.Set("Authorization", "Bearer admin-key-789")
	rec := httptest.NewRecorder()
	admin.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("export failed with status %d", rec.Code)
	}

	body := rec.Body.String()

	// Check that no credential values appear in the export.
	// The example config uses env vars for credentials, so we check
	// that "api_keys" is redacted.
	var export map[string]any
	if err := json.Unmarshal([]byte(body), &export); err != nil {
		t.Fatal(err)
	}

	auth, ok := export["auth"].(map[string]any)
	if !ok {
		t.Fatal("export missing auth section")
	}

	keys, ok := auth["api_keys"].([]any)
	if !ok || len(keys) == 0 {
		// No API keys configured, that's fine.
		return
	}

	// If API keys are present, they must be redacted.
	for _, k := range keys {
		if s, ok := k.(string); ok && s != "**REDACTED**" {
			t.Fatalf("export contains non-redacted API key: %s", s)
		}
	}
}

// VAL-013: Apply with path field is rejected.
func TestAdminApplyRejectsPath(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	os.Setenv("XROUTER_ADMIN_TEST_KEY", "admin-key-abc")
	defer os.Unsetenv("XROUTER_ADMIN_TEST_KEY")
	cfg.Admin.APIKeysEnv = "XROUTER_ADMIN_TEST_KEY"

	s := NewServer(cfg)
	admin := NewAdminAPI(s)

	body := `{"path": "/etc/passwd"}`
	req := httptest.NewRequest("POST", "/admin/v1/runtime/apply", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer admin-key-abc")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	admin.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for apply with path, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "path") {
		t.Fatalf("expected error about path field, got: %s", rec.Body.String())
	}
}

// VAL-013: Apply with bootstrap-owned fields is rejected.
func TestAdminApplyRejectsBootstrapFields(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	os.Setenv("XROUTER_ADMIN_TEST_KEY", "admin-key-def")
	defer os.Unsetenv("XROUTER_ADMIN_TEST_KEY")
	cfg.Admin.APIKeysEnv = "XROUTER_ADMIN_TEST_KEY"

	s := NewServer(cfg)
	admin := NewAdminAPI(s)

	body := `{"manifest": {"server":{},"admin":{"enabled":true},"providers":{},"accounts":{},"models":{},"targets":{},"pools":{},"routes":{}}}`
	req := httptest.NewRequest("POST", "/admin/v1/runtime/apply", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer admin-key-def")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	admin.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for apply with admin field, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "bootstrap") {
		t.Fatalf("expected error about bootstrap fields, got: %s", rec.Body.String())
	}
}

// VAL-011: Invalid admin key returns 401.
func TestAdminInvalidKeyReturns401(t *testing.T) {
	cfg, err := LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	os.Setenv("XROUTER_ADMIN_TEST_KEY", "admin-key-valid")
	defer os.Unsetenv("XROUTER_ADMIN_TEST_KEY")
	cfg.Admin.APIKeysEnv = "XROUTER_ADMIN_TEST_KEY"

	s := NewServer(cfg)
	admin := NewAdminAPI(s)

	req := httptest.NewRequest("GET", "/admin/v1/runtime/status", nil)
	req.Header.Set("Authorization", "Bearer wrong-key")
	rec := httptest.NewRecorder()
	admin.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid admin key, got %d", rec.Code)
	}
}
