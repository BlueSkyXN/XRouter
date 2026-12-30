package main

import (
	"net/http"
	"strconv"
)

func (a *AdminAPI) handleJournal(w http.ResponseWriter, r *http.Request) {
	j := a.server.journal
	if j == nil {
		writeError(w, 409, "journal_disabled", "persistent call journal is disabled")
		return
	}
	if r.Method == http.MethodGet {
		after, err := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		if r.URL.Query().Get("after") == "" {
			after = 0
			err = nil
		}
		limit := 200
		if x := r.URL.Query().Get("limit"); x != "" {
			limit, _ = strconv.Atoi(x)
		}
		if err != nil {
			writeError(w, 400, "invalid_cursor", "invalid cursor")
			return
		}
		p, err := j.Read(after, limit)
		if err != nil {
			writeError(w, 409, "journal_cursor", err.Error())
			return
		}
		writeJSON(w, 200, p)
		return
	}
	if r.Method == http.MethodPost {
		var in struct {
			Producer string `json:"producer_id"`
			Sequence uint64 `json:"sequence"`
		}
		b, err := a.readAdminBody(r)
		if err != nil || decodeAdminJSON(b, &in) != nil {
			writeError(w, 400, "invalid_ack", "invalid acknowledgement")
			return
		}
		if err := j.Ack(in.Producer, in.Sequence); err != nil {
			writeError(w, 409, "invalid_ack", err.Error())
			return
		}
		w.WriteHeader(204)
		return
	}
	writeError(w, 405, "method_not_allowed", "use GET or POST")
}
