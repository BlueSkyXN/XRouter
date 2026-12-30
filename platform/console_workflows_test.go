package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestReadMembershipAndEffectiveGrants(t *testing.T) {
	f := newPermissionFixture(t)
	read := func(path string, cookie *http.Cookie, want int) []map[string]any {
		t.Helper()
		resp := request(t, f.s, "GET", path, nil, cookie)
		if resp.Code != want {
			t.Fatalf("GET %s: got %d, want %d", path, resp.Code, want)
		}
		if want != 200 {
			return nil
		}
		var rows struct{ Data []map[string]any }
		if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil || rows.Data == nil {
			t.Fatal("missing result list", err)
		}
		return rows.Data
	}
	members := read("/api/memberships?team_id=team_a", f.manager, 200)
	if len(members) != 3 || len(members[0]) != 3 || members[0]["user_id"] != "manager_a" ||
		members[0]["username"] != "manager_a" || members[0]["enabled"] != float64(1) {
		t.Fatalf("unexpected team roster: %v", members)
	}
	read("/api/memberships?team_id=team_a", f.member, 403)
	read("/api/memberships?team_id=team_b", f.manager, 403)
	read("/api/grants", f.admin, 400)
	read("/api/grants?team_id=team_a&app_id=app_a", f.admin, 400)
	read("/api/grants?app_id=app_peer", f.member, 403)
	read("/api/grants?team_id=team_a", f.foreign, 403)
	for _, scope := range []string{"team_id=team_a", "app_id=app_a"} {
		rows := read("/api/grants?"+scope, f.manager, 200)
		if len(rows) != 1 || rows[0]["service_id"] != "service_a" || rows[0]["effective"] != true {
			t.Fatal(scope, rows)
		}
	}
	if got := read("/api/grants?app_id=app_a", f.member, 200); len(got) != 1 {
		t.Fatal(got)
	}
	if w := request(t, f.s, "POST", "/api/grants", map[string]any{
		"team_id": "team_a", "service_id": "service_a", "remove": true,
	}, f.admin); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if got := read("/api/grants?app_id=app_a", f.member, 200); len(got) != 0 {
		t.Fatal("revoked grant offered to member")
	}
	if got := read("/api/grants?app_id=app_a", f.manager, 200); len(got) != 1 || got[0]["effective"] != false {
		t.Fatal("team admin cannot review inactive assignment")
	}
}

func TestUpstreamHealthReadThrough(t *testing.T) {
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/v1/health" || r.Method != "GET" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, 200, map[string]any{"status": "healthy", "accounts": map[string]any{"local": map[string]any{}}})
	}))
	w := request(t, s, "GET", "/api/upstreams/health", nil, adminLogin(t, s))
	var got struct{ Status string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Status != "healthy" {
		t.Fatal("missing upstream health", w.Code)
	}
}

func TestCollectorRetainsNodeIdentity(t *testing.T) {
	record := collectorRecord(1, "attempt", "started")
	record["node_id"] = "writer"
	record["plan_id"] = "plan-1"
	start, _, err := parseCallRecord(record, "producer")
	if err != nil {
		t.Fatal(err)
	}
	done := collectorRecord(2, "attempt", "completed")
	done["node_id"] = "writer"
	done["plan_id"] = "plan-1"
	end, _, err := parseCallRecord(done, "producer")
	if err != nil || !sameAttempt(start, end) {
		t.Fatal("valid completion rejected", err)
	}
	done["node_id"] = "other"
	end, _, err = parseCallRecord(done, "producer")
	if err != nil || sameAttempt(start, end) {
		t.Fatal("switched nodes", err)
	}
	if _, _, err := parseCallRecord(collectorRecord(3, "legacy", "started"), "producer"); err != nil {
		t.Fatal(err)
	}
}
