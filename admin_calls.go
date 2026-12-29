package main

import (
	"errors"
	"net/http"
	"strconv"
)

func (a *AdminAPI) handleCalls(w http.ResponseWriter, r *http.Request) {
	if a.server.journal == nil {
		writeError(w, 409, "journal_disabled", "persistent call journal is disabled; enable journal and state_dir at startup to inspect attempts")
		return
	}
	query := r.URL.Query()
	for key, values := range query {
		max := journalRecordLimit
		switch key {
		case "request_id", "app_id", "service_id", "runtime_revision", "target_id", "limit":
		case "cursor":
			max = 1024
		default:
			writeError(w, 400, "invalid_query", "unsupported call query field")
			return
		}
		if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > max {
			writeError(w, 400, "invalid_query", "invalid or duplicate call query field")
			return
		}
	}
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		limit, _ = strconv.Atoi(raw)
	}
	p, err := a.server.journal.QueryCalls(r.Context(), CallQuery{RequestID: query.Get("request_id"), AppID: query.Get("app_id"), ServiceID: query.Get("service_id"), RuntimeRevision: query.Get("runtime_revision"), TargetID: query.Get("target_id"), Limit: limit, Cursor: query.Get("cursor")})
	if err != nil {
		status, code := 400, "invalid_query"
		if errors.Is(err, ErrCallCursorExpired) {
			status, code = 409, "call_cursor_expired"
		}
		writeError(w, status, code, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, p)
}
