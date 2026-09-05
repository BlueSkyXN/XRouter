package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ========== Admin API (FIX FIND-003) ==========

// AdminAPI handles the independent admin listener.
type AdminAPI struct {
	server    *Server
	adminKeys map[string]struct{}
	maxBody   int64
}

// NewAdminAPI creates the Admin API handler.
func NewAdminAPI(server *Server) *AdminAPI {
	adminKeys := configuredAdminKeys(server.cfg.Admin)
	maxBody := server.cfg.Admin.MaxRequestBodyBytes
	if maxBody <= 0 {
		maxBody = 32 * 1024 * 1024 // 32 MB default
	}
	return &AdminAPI{
		server:    server,
		adminKeys: adminKeys,
		maxBody:   maxBody,
	}
}

// Routes returns the admin API mux.
func (a *AdminAPI) Routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/admin/v1/runtime/status", a.withAdminAuth(a.handleRuntimeStatus))
	mux.HandleFunc("/admin/v1/runtime/apply", a.withAdminAuth(a.handleRuntimeApply))
	mux.HandleFunc("/admin/v1/runtime/rollback", a.withAdminAuth(a.handleRuntimeRollback))
	mux.HandleFunc("/admin/v1/runtime/export", a.withAdminAuth(a.handleRuntimeExport))

	mux.HandleFunc("/admin/v1/validate", a.withAdminAuth(a.handleValidate))
	mux.HandleFunc("/admin/v1/plan", a.withAdminAuth(a.handlePlan))
	mux.HandleFunc("/admin/v1/preview", a.withAdminAuth(a.handlePreview))

	mux.HandleFunc("/admin/v1/providers", a.withAdminAuth(a.handleProviders))
	mux.HandleFunc("/admin/v1/accounts", a.withAdminAuth(a.handleAccounts))
	mux.HandleFunc("/admin/v1/models", a.withAdminAuth(a.handleModelsList))
	mux.HandleFunc("/admin/v1/targets", a.withAdminAuth(a.handleTargets))
	mux.HandleFunc("/admin/v1/pools", a.withAdminAuth(a.handlePools))
	mux.HandleFunc("/admin/v1/routes", a.withAdminAuth(a.handleRoutes))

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
		if !a.validAdminKey(token) {
			// Check if it's a data key (403 forbidden, not 401).
			if a.server.validAPIKey(token) {
				writeError(w, http.StatusForbidden, "forbidden", "data key does not grant admin access")
				return
			}
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid admin key")
			return
		}

		next(w, r)
	}
}

func (a *AdminAPI) validAdminKey(token string) bool {
	if token == "" {
		return false
	}
	for key := range a.adminKeys {
		if subtle.ConstantTimeCompare([]byte(token), []byte(key)) == 1 {
			return true
		}
	}
	return false
}

// readAdminBody reads the request body with size limit.
func (a *AdminAPI) readAdminBody(r *http.Request) ([]byte, error) {
	return readLimitedResponseBody(r.Body, a.maxBody)
}

// handleRuntimeStatus returns current runtime state.
func (a *AdminAPI) handleRuntimeStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	snapshot := a.server.CurrentRevision()
	if snapshot == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "no_active_revision"})
		return
	}

	a.server.cfgMu.RLock()
	cfg := a.server.cfg
	a.server.cfgMu.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"revision_id":     snapshot.RevisionID,
		"revision_digest": snapshot.RevisionDigest,
		"compiled_at":     snapshot.CompiledAt.Format(time.RFC3339),
		"source_path":     snapshot.SourcePath,
		"providers":       len(cfg.Providers),
		"accounts":        len(cfg.Accounts),
		"models":          len(cfg.Models),
		"targets":         len(cfg.Targets),
		"pools":           len(cfg.Pools),
		"routes":          len(cfg.Routes),
	})
}

// handleRuntimeApply applies a new manifest.
// FIX FIND-003: path field removed; only inline manifest accepted.
// Bootstrap-owned fields are rejected.
func (a *AdminAPI) handleRuntimeApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}

	body, err := a.readAdminBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "read_error", err.Error())
		return
	}

	var req struct {
		Manifest               json.RawMessage `json:"manifest"`
		ExpectedActiveRevision string          `json:"expected_active_revision"`
		// Reject path field and bootstrap fields.
		Path  string          `json:"path"`
		Admin json.RawMessage `json:"admin"`
	}

	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	// Reject path field (server-side file read removed).
	if req.Path != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "path field is not allowed; send inline manifest")
		return
	}

	// Reject bootstrap-owned fields BEFORE compile.
	if len(req.Admin) > 0 && string(req.Admin) != "null" {
		writeError(w, http.StatusBadRequest, "invalid_manifest", "manifest must not contain bootstrap-owned fields (admin)")
		return
	}

	manifestBytes := req.Manifest
	if manifestBytes == nil {
		// Try treating the entire body as the manifest.
		manifestBytes = body
	}

	// Check the manifest itself for bootstrap fields.
	var rawManifest map[string]json.RawMessage
	if err := json.Unmarshal(manifestBytes, &rawManifest); err == nil {
		if _, hasAdmin := rawManifest["admin"]; hasAdmin {
			writeError(w, http.StatusBadRequest, "invalid_manifest", "manifest must not contain bootstrap-owned fields (admin)")
			return
		}
	}

	if err := a.server.ApplyManifest(manifestBytes, "inline"); err != nil {
		writeError(w, http.StatusBadRequest, "apply_failed", err.Error())
		return
	}

	snapshot := a.server.CurrentRevision()
	if snapshot == nil {
		writeError(w, http.StatusInternalServerError, "no_revision", "no active revision after apply")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "applied",
		"revision_id":     snapshot.RevisionID,
		"revision_digest": snapshot.RevisionDigest,
	})
}

// handleRuntimeRollback rolls back to the previous revision.
func (a *AdminAPI) handleRuntimeRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}

	if err := a.server.RollbackToLastKnownGood(); err != nil {
		writeError(w, http.StatusBadRequest, "rollback_failed", err.Error())
		return
	}

	snapshot := a.server.CurrentRevision()
	if snapshot == nil {
		writeError(w, http.StatusInternalServerError, "no_revision", "no active revision after rollback")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "rolled_back",
		"revision_id":     snapshot.RevisionID,
		"revision_digest": snapshot.RevisionDigest,
	})
}

// handleRuntimeExport exports the current config with secrets redacted.
// FIX FIND-003: export uses safe DTO, no raw Config serialization.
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

	a.server.cfgMu.RLock()
	cfg := a.server.cfg
	a.server.cfgMu.RUnlock()

	// Build redacted export: strip credential values and API keys.
	export := redactedConfigExport(cfg)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=xrouter-config-%s.json", snapshot.RevisionID))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(export)
}

// redactedConfigExport creates a safe copy of the config for export.
// All credential values and API keys are replaced with redaction markers.
func redactedConfigExport(cfg Config) map[string]any {
	// Copy accounts with redacted credentials.
	accounts := make(map[string]any)
	for id, acc := range cfg.Accounts {
		cred := map[string]any{}
		if acc.Credential.Env != "" {
			cred["env"] = acc.Credential.Env
		}
		if acc.Credential.Value != "" {
			cred["value"] = "**REDACTED**"
		}
		if acc.Credential.File != "" {
			cred["file"] = "**UNSUPPORTED**"
		}
		accounts[id] = map[string]any{
			"provider":       acc.Provider,
			"base_url":       acc.BaseURL,
			"credential_ref": cred,
			"priority":       acc.Priority,
			"weight":         acc.Weight,
			"max_inflight":   acc.MaxInflight,
			"enabled":        acc.Enabled,
		}
	}

	// Redact auth API keys.
	auth := map[string]any{
		"api_keys_env": cfg.Auth.APIKeysEnv,
		"api_keys":     []string{},
	}
	if len(cfg.Auth.APIKeys) > 0 {
		auth["api_keys"] = []string{"**REDACTED**"}
	}

	return map[string]any{
		"server":            cfg.Server,
		"admin":             map[string]any{"enabled": cfg.Admin.Enabled, "listen": cfg.Admin.Listen, "api_keys_env": cfg.Admin.APIKeysEnv},
		"auth":              auth,
		"request_overrides": cfg.RequestOverrides,
		"routing":           cfg.Routing,
		"prefix_cache":      cfg.PrefixCache,
		"providers":         cfg.Providers,
		"accounts":          accounts,
		"models":            cfg.Models,
		"targets":           cfg.Targets,
		"pools":             cfg.Pools,
		"routes":            cfg.Routes,
	}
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

	result := a.server.compiler.Compile(body, "validation")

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

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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
	}

	a.server.cfgMu.RLock()
	route, routeName, ok := a.server.resolveRouteByModelID(req.Model)
	a.server.cfgMu.RUnlock()

	if !ok {
		writeError(w, http.StatusNotFound, "route_not_found", fmt.Sprintf("no route for model %q", req.Model))
		return
	}

	body := req.Body
	if body == nil {
		body = map[string]any{"model": req.Model}
	}

	planReq := PlanRequest{
		RequestID: randomID("req_"),
		ModelID:   req.Model,
		Body:      body,
		APIKind:   kind,
		Mode:      ModePlan,
	}

	a.server.cfgMu.RLock()
	result := a.server.planner.Plan(planReq, route, "")
	a.server.cfgMu.RUnlock()

	if result.Err != nil {
		writeError(w, http.StatusBadRequest, "plan_failed", result.Err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"route":         routeName,
		"plan_id":       result.Plan.PlanID,
		"plan_type":     result.Plan.PlanType,
		"flow_id":       result.Plan.FlowID,
		"max_calls":     result.Plan.MaxCalls,
		"max_parallel":  result.Plan.MaxParallel,
		"est_cost":      result.Plan.EstCost,
		"est_latency":   result.Plan.EstLatency,
		"nodes":         result.Plan.Nodes,
		"features":      result.Features,
		"eligibility":   result.Eligibility,
		"model_routing": result.ModelRouting,
	})
}

// handlePreview is like plan but could allow probes (currently delegates to plan).
func (a *AdminAPI) handlePreview(w http.ResponseWriter, r *http.Request) {
	a.handlePlan(w, r)
}

// handleProviders lists all providers.
func (a *AdminAPI) handleProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	a.server.cfgMu.RLock()
	defer a.server.cfgMu.RUnlock()

	providers := make([]map[string]any, 0)
	for id, p := range a.server.cfg.Providers {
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

	a.server.cfgMu.RLock()
	defer a.server.cfgMu.RUnlock()

	accounts := make([]map[string]any, 0)
	for id, acc := range a.server.cfg.Accounts {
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

	a.server.cfgMu.RLock()
	defer a.server.cfgMu.RUnlock()

	models := make([]map[string]any, 0)
	for id, m := range a.server.cfg.Models {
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

	a.server.cfgMu.RLock()
	defer a.server.cfgMu.RUnlock()

	targets := make([]map[string]any, 0)
	for id, t := range a.server.cfg.Targets {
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

	a.server.cfgMu.RLock()
	defer a.server.cfgMu.RUnlock()

	pools := make([]map[string]any, 0)
	for id, p := range a.server.cfg.Pools {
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

	a.server.cfgMu.RLock()
	defer a.server.cfgMu.RUnlock()

	routes := make([]map[string]any, 0)
	for id, route := range a.server.cfg.Routes {
		routes = append(routes, map[string]any{
			"id":         id,
			"type":       route.Type,
			"kind":       route.Kind,
			"target":     route.Target,
			"candidates": route.Candidates,
			"flow":       route.Flow,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"routes": routes})
}

// handleHealth returns dynamic health status.
func (a *AdminAPI) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	healthSnapshot := a.server.deployment.HealthSnapshot()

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

	writeJSON(w, http.StatusOK, a.server.scheduler.Stats())
}

// handleAdmissionStats returns admission statistics.
func (a *AdminAPI) handleAdmissionStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	writeJSON(w, http.StatusOK, a.server.admission.Stats())
}
