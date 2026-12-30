package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// AdminAPI handles the independent admin listener.
type AdminAPI struct {
	platformKeys map[string]struct{}
	server       *Server
	adminKeys    map[string]struct{}
	maxBody      int64
}

// NewAdminAPI creates the Admin API handler.
func NewAdminAPI(server *Server) *AdminAPI {
	adminKeys := configuredAdminKeys(server.runtime().Config.Admin)
	maxBody := server.runtime().Config.Admin.MaxRequestBodyBytes
	if maxBody <= 0 {
		maxBody = 32 * 1024 * 1024 // 32 MB default
	}
	return &AdminAPI{
		platformKeys: configuredPlatformKeys(server.runtime().Config.Admin),
		server:       server,
		adminKeys:    adminKeys,
		maxBody:      maxBody,
	}
}

// Routes returns the admin API mux.
func (a *AdminAPI) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/v1/calls", a.withAdminAuth(a.handleCalls))
	mux.HandleFunc("GET /admin/v1/capabilities", a.withAdminAuth(a.handleCapabilities))
	mux.HandleFunc("GET /admin/v1/runtime/operations/{id}", a.withAdminAuth(a.handleRuntimeOperation))
	mux.HandleFunc("POST /admin/v1/runtime/operations/{id}/cancel", a.withAdminAuth(a.handleRuntimeOperation))
	mux.HandleFunc("POST /admin/v1/accounts/{id}/discover-models", a.withAdminAuth(a.handleDiscoverModels))
	mux.HandleFunc("POST /admin/v1/targets/{id}/test", a.withAdminAuth(a.handleTestTarget))
	mux.HandleFunc("/admin/v1/events", a.withAdminAuth(a.handleJournal))
	mux.HandleFunc("/admin/v1/secrets", a.withAdminAuth(a.handleSecrets))
	mux.HandleFunc("/admin/v1/secrets/", a.withAdminAuth(a.handleSecrets))

	mux.HandleFunc("/admin/v1/runtime/status", a.withAdminAuth(a.handleRuntimeStatus))
	mux.HandleFunc("/admin/v1/runtime/apply", a.withAdminAuth(a.handleRuntimeApply))
	mux.HandleFunc("/admin/v1/runtime/rollback", a.withAdminAuth(a.handleRuntimeRollback))
	mux.HandleFunc("/admin/v1/runtime/export", a.withAdminAuth(a.handleRuntimeExport))
	mux.HandleFunc("/admin/v1/runtime/previous", a.withAdminAuth(a.handleRuntimePrevious))

	mux.HandleFunc("/admin/v1/validate", a.withAdminAuth(a.handleValidate))
	mux.HandleFunc("/admin/v1/plan", a.withAdminAuth(a.handlePlan))
	mux.HandleFunc("/admin/v1/preview", a.withAdminAuth(a.handlePreview))

	mux.HandleFunc("/admin/v1/providers", a.withAdminAuth(a.handleProviders))
	mux.HandleFunc("/admin/v1/accounts", a.withAdminAuth(a.handleAccounts))
	mux.HandleFunc("/admin/v1/models", a.withAdminAuth(a.handleModelsList))
	mux.HandleFunc("/admin/v1/targets", a.withAdminAuth(a.handleTargets))
	mux.HandleFunc("/admin/v1/pools", a.withAdminAuth(a.handlePools))
	mux.HandleFunc("/admin/v1/routes", a.withAdminAuth(a.handleRoutes))
	mux.HandleFunc("/admin/v1/routing_profiles", a.withAdminAuth(a.handleRoutingProfiles))
	mux.HandleFunc("/admin/v1/services", a.withAdminAuth(a.handleServices))

	mux.HandleFunc("/admin/v1/health", a.withAdminAuth(a.handleHealth))
	mux.HandleFunc("/admin/v1/scheduler/stats", a.withAdminAuth(a.handleSchedulerStats))
	mux.HandleFunc("/admin/v1/admission/stats", a.withAdminAuth(a.handleAdmissionStats))

	return mux
}

// withAdminAuth enforces mandatory admin key authentication.
// Anonymous -> 401, data key -> 403, admin key -> proceed.
func (a *AdminAPI) withAdminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "admin key required")
			return
		}

		// Check admin keys.
		platform := keyMatches(token, a.platformKeys)
		if !a.validAdminKey(token) && !platform {
			// Check if it's a data key (403 forbidden, not 401).
			if keyMatches(token, a.server.runtime().DataKeys) {
				writeError(w, http.StatusForbidden, "forbidden", "data key does not grant admin access")
				return
			}
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid admin key")
			return
		}
		if a.server.runtime().Config.Mode == "managed" && r.Method != http.MethodGet && (strings.HasPrefix(r.URL.Path, "/admin/v1/runtime/") || strings.HasPrefix(r.URL.Path, "/admin/v1/secrets") || strings.HasPrefix(r.URL.Path, "/admin/v1/events") || strings.HasPrefix(r.URL.Path, "/admin/v1/accounts/") || strings.HasPrefix(r.URL.Path, "/admin/v1/targets/")) && !platform {
			writeError(w, 403, "managed_read_only", "only the platform identity may mutate managed state")
			return
		}

		next(w, r)
	}
}

func (a *AdminAPI) validAdminKey(token string) bool {
	return keyMatches(token, a.adminKeys)
}

// readAdminBody reads the request body with size limit.
func (a *AdminAPI) readAdminBody(r *http.Request) ([]byte, error) {
	return readLimitedResponseBody(r.Body, a.maxBody)
}

// handleRuntimeStatus returns current runtime state.
func (a *AdminAPI) handleRuntimeStatus(w http.ResponseWriter, r *http.Request) {
	a.server.cfgMu.RLock()
	defer a.server.cfgMu.RUnlock()
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	snapshot := a.server.CurrentRevision()
	if snapshot == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "no_active_revision"})
		return
	}

	cfg := snapshot.Config
	previous := ""
	if p := a.server.snapshots.Previous(); p != nil {
		previous = p.RevisionID
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"revision_id":                   snapshot.RevisionID,
		"previous_revision":             previous,
		"mode":                          cfg.Mode,
		"persistent_state":              cfg.Server.StateDir != "",
		"runtime_operations":            "xrouter.operation.v1",
		"managed_operation_id_required": cfg.Mode == "managed",
		"journal":                       a.server.journalStatus(),
		"revision_digest":               snapshot.RevisionDigest,
		"compiled_at":                   snapshot.CompiledAt.Format(time.RFC3339),
		"source_path":                   snapshot.SourcePath,
		"providers":                     len(cfg.Providers),
		"accounts":                      len(cfg.Accounts),
		"models":                        len(cfg.Models),
		"targets":                       len(cfg.Targets),
		"pools":                         len(cfg.Pools),
		"routes":                        len(cfg.Routes),
	})
}

// handleRuntimeApply applies a new manifest.
// Only inline manifests are accepted; admin clients cannot read server-side paths.
// Bootstrap-owned fields are rejected.
func (a *AdminAPI) handleRuntimeApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}

	body, err := a.readAdminBody(r)
	if err != nil {
		writeError(w, 400, "read_error", err.Error())
		return
	}
	if err = checkJSONObject(body); err != nil {
		writeError(w, 400, "invalid_json", err.Error())
		return
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(body, &raw); err != nil {
		writeError(w, 400, "invalid_json", err.Error())
		return
	}
	manifest := body
	expected := ""
	operationID := ""
	if wrapped, ok := raw["manifest"]; ok {
		for key := range raw {
			if key != "manifest" && key != "expected_active_revision" && key != "operation_id" {
				writeError(w, 400, "invalid_request", "unsupported apply field: "+key)
				return
			}
		}
		manifest = wrapped
		if value, ok := raw["operation_id"]; ok {
			if json.Unmarshal(value, &operationID) != nil || !runtimeOperationID.MatchString(operationID) {
				writeError(w, 400, "invalid_operation_id", "invalid operation ID")
				return
			}
		}
		if value, ok := raw["expected_active_revision"]; ok {
			if err = json.Unmarshal(value, &expected); err != nil {
				writeError(w, 400, "invalid_request", "expected_active_revision must be a string")
				return
			}
		}
	} else if _, ok := raw["path"]; ok {
		writeError(w, 400, "invalid_request", "path field is not allowed; send inline manifest")
		return
	}
	digestInput := manifest
	manifest, err = a.runtimeManifestBytes(manifest)
	if a.server.runtime().Config.Mode == "managed" && expected == "" {
		writeError(w, 400, "expected_revision_required", "managed publication requires expected_active_revision")
		return
	}
	if err != nil {
		writeError(w, 400, "invalid_manifest", err.Error())
		return
	}
	if operationID != "" {
		if expected == "" {
			writeError(w, 400, "expected_revision_required", "operation requires expected_active_revision")
			return
		}
		v, e := a.server.executeRuntimeOperation(operationID, "apply", expected, manifest, digestInput)
		writeOperationResult(w, v, e)
		return
	}
	if a.server.runtime().Config.Mode == "managed" {
		writeError(w, 400, "operation_id_required", "managed publication requires operation_id")
		return
	}
	snapshot, unchanged, err := a.server.applyManifestExpected(manifest, "inline", expected)
	if err != nil {
		status := 400
		code := "apply_failed"
		if errors.Is(err, ErrRevisionConflict) {
			status = 409
			code = "revision_conflict"
		}
		writeError(w, status, code, err.Error())
		return
	}
	status := "applied"
	if unchanged {
		status = "unchanged"
	}
	writeJSON(w, 200, map[string]any{"status": status, "revision_id": snapshot.RevisionID, "revision_digest": snapshot.RevisionDigest})
}

// Runtime manifests cannot replace process bootstrap fields. Merge the actual
// startup values before the common compiler, rather than letting defaults reset them.
func (a *AdminAPI) runtimeManifestBytes(data []byte) ([]byte, error) {
	if err := checkJSONObject(data); err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	for _, key := range []string{"admin", "server"} {
		if _, ok := raw[key]; ok {
			return nil, fmt.Errorf("manifest must not contain bootstrap-owned fields (%s)", key)
		}
	}
	cfg := a.server.runtime().Config
	raw["admin"], _ = json.Marshal(cfg.Admin)
	raw["server"], _ = json.Marshal(cfg.Server)
	return json.Marshal(raw)
}

func (a *AdminAPI) handleRuntimeRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "method_not_allowed", "use POST")
		return
	}
	data, err := a.readAdminBody(r)
	if err != nil {
		writeError(w, 400, "read_error", err.Error())
		return
	}
	var req struct {
		Expected    string `json:"expected_active_revision"`
		OperationID string `json:"operation_id"`
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := decodeAdminJSON(data, &req); err != nil {
			writeError(w, 400, "invalid_json", err.Error())
			return
		}
	}
	if a.server.runtime().Config.Mode == "managed" && req.Expected == "" {
		writeError(w, 400, "expected_revision_required", "managed rollback requires expected_active_revision")
		return
	}
	if req.OperationID != "" {
		if req.Expected == "" {
			writeError(w, 400, "expected_revision_required", "operation requires expected_active_revision")
			return
		}
		if !runtimeOperationID.MatchString(req.OperationID) {
			writeError(w, 400, "invalid_operation_id", "invalid operation ID")
			return
		}
		v, e := a.server.executeRuntimeOperation(req.OperationID, "rollback", req.Expected, nil, nil)
		writeOperationResult(w, v, e)
		return
	}
	if a.server.runtime().Config.Mode == "managed" {
		writeError(w, 400, "operation_id_required", "managed rollback requires operation_id")
		return
	}
	snap, err := a.server.rollbackExpected(req.Expected)
	if err != nil {
		status := 400
		code := "rollback_failed"
		if errors.Is(err, ErrNoPreviousRevision) {
			status = 409
			code = "no_previous_revision"
		}
		if errors.Is(err, ErrRevisionConflict) {
			status = 409
			code = "revision_conflict"
		}
		writeError(w, status, code, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"status": "rolled_back", "revision_id": snap.RevisionID, "revision_digest": snap.RevisionDigest})
}

func decodeAdminJSON(data []byte, v any) error {
	if err := checkJSONObject(data); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}
	return nil
}

// handleRuntimeExport exports the current config with secrets redacted.
// Export the credential-free representation, not the runtime Config.
func (a *AdminAPI) handleRuntimeExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	snapshot := a.server.CurrentRevision()
	if snapshot == nil {
		writeError(w, http.StatusNotFound, "no_revision", "no active revision")
		return
	}

	cfg := snapshot.Config

	// Build redacted export: strip credential values and API keys.
	export := redactedConfigExport(cfg)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=xrouter-config-%s.json", snapshot.RevisionID))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(export)
}

// 比较只读当前的回滚前驱，不按浏览器传入的路径或历史版本号加载配置。
func (a *AdminAPI) handleRuntimePrevious(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	previous := a.server.snapshots.Previous()
	if previous == nil {
		writeError(w, http.StatusNotFound, "no_previous_revision", "no previous revision available")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"revision_id": previous.RevisionID,
		"manifest":    redactedConfigExport(previous.Config),
	})
}

// redactedConfigExport creates a safe copy of the config for export.
// All credential values and API keys are replaced with redaction markers.
func redactedConfigExport(cfg Config) map[string]any {
	b, _ := json.Marshal(cfg)
	var out map[string]any
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	_ = decoder.Decode(&out)
	if len(cfg.Auth.APIKeys) > 0 {
		out["auth"].(map[string]any)["api_keys"] = []string{"**REDACTED**"}
	}
	for id, a := range cfg.Accounts {
		m := out["accounts"].(map[string]any)[id].(map[string]any)
		cred := m["credential_ref"].(map[string]any)
		if a.Credential.Value != "" {
			cred["value"] = "**REDACTED**"
		}
		headers := make(map[string]string, len(a.Headers))
		for h, v := range a.Headers {
			if sensitiveHeader(h) {
				v = "**REDACTED**"
			}
			headers[h] = v
		}
		m["headers"] = headers
		if u, err := url.Parse(a.BaseURL); err == nil {
			if u.User != nil {
				u.User = url.User("REDACTED")
			}
			if u.RawQuery != "" {
				u.RawQuery = "REDACTED"
			}
			m["base_url"] = u.String()
		}
	}
	return out
}

// handleValidate validates a config without applying it.
func (a *AdminAPI) handleValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}

	body, err := a.readAdminBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "read_error", err.Error())
		return
	}

	// Platform 提交的草稿可能来自迁移前的目录。发布时由当前 Core
	// 提供启动设置，校验凭据也必须在同一目录中查找，不能改写原草稿。
	stateDir := ""
	if cfg := a.server.runtime().Config; cfg.Mode == "managed" && keyMatches(bearerToken(r), a.platformKeys) {
		stateDir = cfg.Server.StateDir
	}
	result := a.server.compiler.compile(body, "validation", stateDir)

	response := map[string]any{
		"valid":    result.Err == nil,
		"problems": result.Problems,
	}

	if result.Err != nil {
		response["error"] = result.Err.Error()
	} else if result.Snapshot != nil {
		response["revision_digest"] = result.Snapshot.RevisionDigest
		response["providers"] = len(result.Snapshot.Config.Providers)
		response["accounts"] = len(result.Snapshot.Config.Accounts)
		response["models"] = len(result.Snapshot.Config.Models)
		response["targets"] = len(result.Snapshot.Config.Targets)
		response["routes"] = len(result.Snapshot.Config.Routes)
	}

	writeJSON(w, http.StatusOK, response)
}

// handlePlan generates an execution plan (zero upstream calls).
func (a *AdminAPI) handlePlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}

	var req struct {
		Model string         `json:"model"`
		Body  map[string]any `json:"body"`
		Kind  string         `json:"kind"`
	}

	data, err := a.readAdminBody(r)
	if err != nil {
		writeError(w, 400, "read_error", err.Error())
		return
	}
	if err := decodeAdminJSON(data, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "missing_model", "model is required")
		return
	}

	kind := APIChat
	if req.Kind != "" && req.Kind != "chat" && req.Kind != "responses" {
		writeError(w, 400, "invalid_kind", "kind must be chat or responses")
		return
	}
	if req.Kind == "responses" {
		kind = APIResponses
	}

	view := a.server.requestView()
	result, routeName := StaticPlan(view.cfg, PlanRequest{RequestID: randomID("req_"), ModelID: req.Model, Body: req.Body, APIKind: kind, Mode: ModePlan})

	if result.Err != nil {
		writeError(w, http.StatusBadRequest, "plan_failed", result.Err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"route":          routeName,
		"plan_id":        result.Plan.PlanID,
		"plan_type":      result.Plan.PlanType,
		"flow_id":        result.Plan.FlowID,
		"max_calls":      result.Plan.MaxCalls,
		"max_parallel":   result.Plan.MaxParallel,
		"bound_scope":    result.Plan.BoundScope,
		"estimate_basis": result.Plan.EstimateBasis,
		"observations":   "empty_static_snapshot",
		"est_cost":       result.Plan.EstCost,
		"est_latency":    result.Plan.EstLatency,
		"nodes":          result.Plan.Nodes,
		"features":       result.Features,
		"eligibility":    result.Eligibility,
		"model_routing":  result.ModelRouting,
	})
}

// handlePreview runs the live two-stage analysis with judge probes allowed.
// It never dispatches the final answer model; probes run inside an ephemeral
// request budget and cannot use API keys or overrides to widen scope.
func (a *AdminAPI) handlePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}
	srv := a.server.requestView()
	var req struct {
		Model string         `json:"model"`
		Body  map[string]any `json:"body"`
		Kind  string         `json:"kind"`
	}
	data, err := a.readAdminBody(r)
	if err != nil {
		writeError(w, 400, "read_error", err.Error())
		return
	}
	if err := decodeAdminJSON(data, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "missing_model", "model is required")
		return
	}
	kind := APIChat
	if req.Kind == "responses" {
		kind = APIResponses
	} else if req.Kind != "" && req.Kind != "chat" {
		writeError(w, 400, "invalid_kind", "kind must be chat or responses")
		return
	}
	requestID := randomID("req_")
	schedID := randomID("sched_")
	// Preview 在独立的临时账本上探测，不派发最终答题模型。
	srv.scheduler.AcquireRequestBudget(schedID, RequestBudgetConfig{MaxCalls: 8})
	defer srv.scheduler.ReleaseRequest(schedID)
	r = withRequestID(r, requestID)
	r = r.WithContext(context.WithValue(r.Context(), scheduleCtxKey{}, schedID))
	controls, err := srv.controlsFromRequest(r, req.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_controls", err.Error())
		return
	}
	controls.DryRun = false
	controls.Preview = true
	decision, err := srv.resolveWithControls(req.Model, req.Body, kind, r, controls)
	if err != nil {
		writeError(w, http.StatusBadRequest, "preview_failed", err.Error())
		return
	}
	if decision.Smart == nil {
		writeError(w, http.StatusBadRequest, "preview_unsupported", "preview probes require a two-stage (auto) route decision")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"route":           decision.RouteName,
		"plan_type":       decision.Route.Type,
		"features":        decision.Smart.Features.requestFeatures(),
		"eligibility":     decision.Smart.Eligibility,
		"model_routing":   decision.Smart.ModelRouting,
		"models":          decision.Smart.Models,
		"judge":           decision.Smart.Judge,
		"planned_targets": decision.TargetNames,
		"probes":          "judge_probe_only; final answer model is not dispatched",
	})
}

// handleProviders lists all providers.
func (a *AdminAPI) handleProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	cfg := a.server.runtime().Config

	providers := make([]map[string]any, 0)
	for id, p := range cfg.Providers {
		providers = append(providers, map[string]any{
			"id":        id,
			"kind":      p.Kind,
			"adapter":   p.Adapter,
			"protocols": p.Protocols,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"providers": providers})
}

// handleAccounts lists all accounts.
func (a *AdminAPI) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	cfg := a.server.runtime().Config

	accounts := make([]map[string]any, 0)
	for id, acc := range cfg.Accounts {
		accounts = append(accounts, map[string]any{
			"id":             id,
			"provider":       acc.Provider,
			"base_url":       acc.BaseURL,
			"priority":       acc.Priority,
			"weight":         acc.Weight,
			"max_inflight":   acc.MaxInflight,
			"enabled":        acc.Enabled == nil || *acc.Enabled,
			"failure_domain": acc.FailureDomain,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

// handleModelsList lists all models.
func (a *AdminAPI) handleModelsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	cfg := a.server.runtime().Config

	models := make([]map[string]any, 0)
	for id, m := range cfg.Models {
		models = append(models, map[string]any{
			"id":                id,
			"family":            m.Family,
			"context_window":    m.ContextWindow,
			"max_output_tokens": m.MaxOutputTokens,
			"capabilities":      m.Capabilities,
			"quality":           m.Quality,
			"reliability":       m.Reliability,
			"latency_ms":        m.LatencyMS,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// handleTargets lists all targets.
func (a *AdminAPI) handleTargets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	cfg := a.server.runtime().Config

	targets := make([]map[string]any, 0)
	for id, t := range cfg.Targets {
		targets = append(targets, map[string]any{
			"id":             id,
			"model":          t.Model,
			"account":        t.Account,
			"upstream_model": t.UpstreamModel,
			"protocol":       t.Protocol,
			"pricing":        t.Pricing,
			"tags":           t.Tags,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"targets": targets})
}

// handlePools lists all pools.
func (a *AdminAPI) handlePools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	cfg := a.server.runtime().Config

	pools := make([]map[string]any, 0)
	for id, p := range cfg.Pools {
		pools = append(pools, map[string]any{
			"id":             id,
			"kind":           p.Kind,
			"models":         p.Models,
			"targets":        p.Targets,
			"fallback_order": p.FallbackOrder,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"pools": pools})
}

// handleRoutes lists all routes.
func (a *AdminAPI) handleRoutes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	cfg := a.server.runtime().Config

	routes := make([]map[string]any, 0)
	for id, route := range cfg.Routes {
		routes = append(routes, map[string]any{
			"id":          id,
			"type":        route.Type,
			"kind":        route.Kind,
			"target":      route.Target,
			"candidates":  route.Candidates,
			"flow":        route.Flow,
			"algorithm":   route.Algorithm,
			"profile":     route.Profile,
			"model_pool":  route.ModelPool,
			"multi_model": route.MultiModel,
			"quorum":      route.Quorum,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"routes": routes})
}

// handleRoutingProfiles lists the compiled two_stage_v1 routing profiles.
func (a *AdminAPI) handleRoutingProfiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	cfg := a.server.runtime().Config
	profiles := make([]map[string]any, 0, len(cfg.RoutingProfiles))
	for id, profile := range cfg.RoutingProfiles {
		profiles = append(profiles, map[string]any{
			"id":         id,
			"version":    profile.Version,
			"weights":    profile.Weights,
			"cost_scale": profile.CostScale,
			"latency_ms": profile.LatencyScaleMS,
			"prior":      profile.PriorStrength,
			"currency":   profile.Currency,
		})
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i]["id"].(string) < profiles[j]["id"].(string) })
	writeJSON(w, http.StatusOK, map[string]any{"routing_profiles": profiles})
}

// handleServices lists model-service publication contracts.
func (a *AdminAPI) handleServices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	cfg := a.server.runtime().Config
	services := make([]map[string]any, 0, len(cfg.Services))
	for id, svc := range cfg.Services {
		capability := RouteCapability{}
		if route, ok := cfg.Routes[svc.Route]; ok {
			capability = routeCapability(svc.Route, route)
		}
		services = append(services, map[string]any{
			"id":          id,
			"route":       svc.Route,
			"targets":     svc.Targets,
			"max_calls":   svc.MaxCalls,
			"deadline_ms": svc.DeadlineMS,
			"capability":  capability.Algorithm,
			"publishable": capability.Publishable,
		})
	}
	sort.Slice(services, func(i, j int) bool { return services[i]["id"].(string) < services[j]["id"].(string) })
	writeJSON(w, http.StatusOK, map[string]any{"services": services})
}

// handleHealth returns dynamic health status.
func (a *AdminAPI) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	healthSnapshot := a.server.runtime().Deployment.HealthSnapshot()

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "healthy",
		"uptime_s": int64(time.Since(a.server.startTime).Seconds()),
		"accounts": healthSnapshot,
	})
}

// handleSchedulerStats returns scheduler statistics.
func (a *AdminAPI) handleSchedulerStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	writeJSON(w, http.StatusOK, a.server.runtime().Scheduler.Stats())
}

// handleAdmissionStats returns admission statistics.
func (a *AdminAPI) handleAdmissionStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	writeJSON(w, http.StatusOK, a.server.runtime().Admission.Stats())
}

func keyMatches(token string, keys map[string]struct{}) bool {
	if token == "" {
		return false
	}
	for key := range keys {
		if subtle.ConstantTimeCompare([]byte(token), []byte(key)) == 1 {
			return true
		}
	}
	return false
}
