package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestServiceBudgetsReachValidateAndFrozenDraft(t *testing.T) {
	received := make(chan map[string]any, 1)
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/v1/validate" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		received <- body
		writeJSON(w, 200, map[string]any{"valid": true})
	}))
	admin := adminLogin(t, s)
	call := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		w := request(t, s, method, "/api/"+path, body, admin)
		if w.Code != want {
			t.Fatalf("%s %s status %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		var result map[string]any
		if w.Body.Len() > 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	spec := map[string]any{
		"id": "entry", "name": "Example", "route_id": "direct", "targets": []string{"one", "two"},
		"max_calls": 6, "max_parallel": 4, "max_probe_calls": 2, "max_background_calls": 1,
		"deadline_ms": 600000, "max_intermediate_bytes": 1 << 30, "max_request_cost_milli": 450,
	}
	call("POST", "services", spec, 201)
	call("POST", "teams", map[string]any{"name": "not a service", "max_parallel": 2}, 400)
	call("PATCH", "teams/missing", map[string]any{"max_calls": 3}, 400)
	call("POST", "services", map[string]any{
		"name": "Invalid", "route_id": "direct", "targets": []string{"one"}, "max_calls": 1, "max_parallel": 2,
	}, 400)
	check := func(raw any, delivery bool) {
		t.Helper()
		got := raw.(map[string]any)
		for _, field := range []string{"max_calls", "max_parallel", "max_probe_calls", "max_background_calls", "deadline_ms", "max_intermediate_bytes", "max_request_cost_milli"} {
			if got[field] != float64(spec[field].(int)) {
				t.Errorf("%s: got %v, want %v", field, got[field], spec[field])
			}
		}
		if delivery && (got["route"] != "direct" || len(got["targets"].([]any)) != 2) {
			t.Fatal("service lost target binding")
		}
	}
	read := func() map[string]any { return call("GET", "services", nil, 200)["data"].([]any)[0].(map[string]any) }
	check(read(), false)
	raw := map[string]any{"schema_version": "xrouter/v1", "services": map[string]any{"ignored": "stale"}}
	call("POST", "validate", raw, 200)
	check((<-received)["services"].(map[string]any)["entry"], true)
	draft := call("POST", "drafts", map[string]any{"manifest": raw, "base_revision": "rev_a"}, 200)
	for _, bad := range []map[string]any{
		{"max_calls": 3, "name": "must not survive"},
		{"max_calls": 0}, {"max_parallel": -1}, {"max_background_calls": 7},
		{"max_probe_calls": 7}, {"max_intermediate_bytes": 1<<30 + 1},
		{"deadline_ms": 600001}, {"max_request_cost_milli": -1}, {"max_calls": 1025},
	} {
		call("PATCH", "services/entry", bad, 400)
	}
	if read()["name"] != "Example" {
		t.Fatal("invalid update modified the service")
	}
	call("PATCH", "services/entry", map[string]any{"max_calls": 3, "max_parallel": 3, "deadline_ms": 0}, 204)
	newer := read()
	if newer["max_calls"] != float64(3) || newer["max_parallel"] != float64(3) || newer["deadline_ms"] != float64(0) || newer["max_request_cost_milli"] != float64(450) {
		t.Fatal(newer)
	}
	saved := call("GET", "drafts/"+draft["id"].(string), nil, 200)
	check(saved["manifest"].(map[string]any)["services"].(map[string]any)["entry"], true)
	call("POST", "validate", raw, 200)
	newer = (<-received)["services"].(map[string]any)["entry"].(map[string]any)
	if _, exists := newer["deadline_ms"]; exists || newer["max_calls"] != float64(3) {
		t.Fatal("validation did not follow current service budget")
	}
	path := "drafts/" + draft["id"].(string) + "/validate"
	ref := map[string]any{"draft_version": draft["version"], "expected_revision": "rev_a"}
	call("POST", path, ref, 200)
	check((<-received)["services"].(map[string]any)["entry"], true)
	call("POST", path, map[string]any{"draft_version": 1}, 400)
	call("POST", path, map[string]any{"draft_version": 1, "expected_revision": "rev_a", "manifest": raw}, 400)
	call("POST", path, map[string]any{"draft_version": 1, "expected_revision": "rev_b"}, 409)
	updated := call("POST", "drafts", map[string]any{
		"id": draft["id"], "expected_version": draft["version"], "manifest": raw, "base_revision": "rev_a",
	}, 200)
	call("POST", path, ref, 409)
	if len(received) != 0 {
		t.Fatal("invalid or outdated draft reached Core")
	}
	ref["draft_version"] = updated["version"]
	call("POST", path, ref, 200)
	if (<-received)["services"].(map[string]any)["entry"].(map[string]any)["max_calls"] != float64(3) {
		t.Fatal("new draft did not freeze the updated service budget")
	}
}

func TestServiceBudgetUpgradeFromV9(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previous.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{migration, migration2, migration3, migration4, migration5, migration6, migration7, migration8, migration9} {
		if _, err = old.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = old.Exec(`INSERT INTO services(id,name,route_id,targets,max_calls) VALUES('legacy','Legacy','r','["t"]',9)`); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 2; n++ {
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		var calls, other int
		err = db.QueryRow("SELECT max_calls,max_parallel+max_probe_calls+max_background_calls+deadline_ms+max_intermediate_bytes+max_request_cost_milli FROM services WHERE id='legacy'").Scan(&calls, &other)
		db.Close()
		if err != nil || calls != 9 || other != 0 {
			t.Fatalf("open %d: calls=%d other=%d err=%v", n, calls, other, err)
		}
	}
}
