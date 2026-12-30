package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type permissionFixture struct {
	s                                     *Server
	admin, manager, member, peer, foreign *http.Cookie
	key                                   string
	calls                                 *atomic.Int32
}

func newPermissionFixture(t *testing.T) permissionFixture {
	t.Helper()
	calls := &atomic.Int32{}
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeJSON(w, 200, map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "ok"}}}})
	}))
	admin := adminLogin(t, s)
	for _, q := range []string{
		"INSERT INTO teams(id,name) VALUES('team_a','A'),('team_b','B')",
		"INSERT INTO projects(id,team_id,name) VALUES('project_a','team_a','A'),('project_b','team_b','B')",
		`INSERT INTO services(id,name,route_id,targets,max_calls) VALUES('service_a','A','route_a','["t"]',1),('service_b','B','route_b','["t"]',1)`,
		"INSERT INTO team_services VALUES('team_a','service_a'),('team_b','service_b')",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	login := func(id, role, team string) *http.Cookie {
		w := request(t, s, "POST", "/api/users", map[string]any{"id": id, "username": id, "password": "permission-test-password", "role": role}, admin)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		w = request(t, s, "POST", "/api/memberships", map[string]any{"user_id": id, "team_id": team}, admin)
		if w.Code != 204 {
			t.Fatal(w.Code)
		}
		w = request(t, s, "POST", "/api/login", map[string]any{"username": id, "password": "permission-test-password"}, nil)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Result().Cookies()[0]
	}
	f := permissionFixture{s: s, admin: admin, calls: calls}
	f.manager = login("manager_a", "team_admin", "team_a")
	f.member = login("member_a", "member", "team_a")
	f.peer = login("peer_a", "member", "team_a")
	f.foreign = login("member_b", "member", "team_b")
	if _, err := s.db.Exec("INSERT INTO apps(id,project_id,owner_id,name) VALUES('app_a','project_a','member_a','A'),('app_peer','project_a','peer_a','Peer'),('app_b','project_b','member_b','B')"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO app_services VALUES('app_a','service_a'),('app_peer','service_a'),('app_b','service_b')"); err != nil {
		t.Fatal(err)
	}
	w := request(t, s, "POST", "/api/keys", map[string]any{"app_id": "app_a", "name": "fixture"}, f.member)
	var key map[string]string
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &key) != nil {
		t.Fatal(w.Code)
	}
	f.key = key["key"]
	s.activeRevision = "rev_test"
	return f
}

func TestRoleAndTeamPermissionMatrix(t *testing.T) {
	f := newPermissionFixture(t)
	for _, tc := range []struct {
		name, method, path string
		body               any
		cookie             *http.Cookie
		want               int
	}{
		{"anonymous", "GET", "/api/teams", nil, nil, 401},
		{"manager cannot list users", "GET", "/api/users", nil, f.manager, 403},
		{"member cannot audit", "GET", "/api/audit", nil, f.member, 403},
		{"manager cannot audit", "GET", "/api/audit", nil, f.manager, 403},
		{"admin can audit", "GET", "/api/audit", nil, f.admin, 200},
		{"manager own project", "POST", "/api/projects", map[string]any{"team_id": "team_a", "name": "new"}, f.manager, 201},
		{"manager foreign project", "POST", "/api/projects", map[string]any{"team_id": "team_b", "name": "escape"}, f.manager, 403},
		{"member cannot create project", "POST", "/api/projects", map[string]any{"team_id": "team_a", "name": "escape"}, f.member, 403},
		{"manager own app", "POST", "/api/apps", map[string]any{"project_id": "project_a", "owner_id": "member_a", "name": "new"}, f.manager, 201},
		{"manager foreign app", "POST", "/api/apps", map[string]any{"project_id": "project_b", "name": "escape"}, f.manager, 403},
		{"manager foreign owner", "POST", "/api/apps", map[string]any{"project_id": "project_a", "owner_id": "member_b", "name": "escape"}, f.manager, 400},
		{"manager own app update", "PATCH", "/api/apps/app_a", map[string]any{"max_inflight": 3}, f.manager, 204},
		{"manager foreign app update", "PATCH", "/api/apps/app_b", map[string]any{"enabled": false}, f.manager, 403},
		{"member cannot edit app", "PATCH", "/api/apps/app_a", map[string]any{"quota": 0}, f.member, 403},
		{"member own keys", "GET", "/api/keys?app_id=app_a", nil, f.member, 200},
		{"member peer keys", "GET", "/api/keys?app_id=app_peer", nil, f.member, 403},
		{"manager own team keys", "GET", "/api/keys?app_id=app_peer", nil, f.manager, 200},
		{"manager foreign keys", "GET", "/api/keys?app_id=app_b", nil, f.manager, 403},
		{"foreign member cannot create key", "POST", "/api/keys", map[string]any{"app_id": "app_a", "name": "escape"}, f.foreign, 403},
		{"member cannot expand key scope", "POST", "/api/keys", map[string]any{"app_id": "app_a", "name": "escape", "services": []string{"service_b"}}, f.member, 403},
		{"member cannot grant app", "POST", "/api/grants", map[string]any{"app_id": "app_a", "service_id": "service_a"}, f.member, 403},
		{"manager own app grant", "POST", "/api/grants", map[string]any{"app_id": "app_a", "service_id": "service_a"}, f.manager, 204},
		{"manager cannot exceed team", "POST", "/api/grants", map[string]any{"app_id": "app_a", "service_id": "service_b"}, f.manager, 403},
		{"manager cannot grant foreign app", "POST", "/api/grants", map[string]any{"app_id": "app_b", "service_id": "service_b"}, f.manager, 403},
		{"manager cannot expand team", "POST", "/api/grants", map[string]any{"team_id": "team_a", "service_id": "service_b"}, f.manager, 403},
		{"manager cannot add membership", "POST", "/api/memberships", map[string]any{"team_id": "team_a", "user_id": "member_b"}, f.manager, 403},
		{"manager cannot promote user", "PATCH", "/api/users/member_a", map[string]any{"role": "admin"}, f.manager, 403},
		{"member cannot read runtime", "GET", "/api/runtime", nil, f.member, 403},
		{"member cannot create secret", "POST", "/api/secrets", map[string]any{"value": "not-sent"}, f.member, 403},
		{"manager cannot delete secret", "DELETE", "/api/secrets/sec_test", nil, f.manager, 403},
		{"manager cannot test upstream", "POST", "/api/targets/t/test", map[string]any{"confirm": true}, f.manager, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := request(t, f.s, tc.method, tc.path, tc.body, tc.cookie)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
		})
	}
	if f.calls.Load() != 0 {
		t.Fatal("denied administrative action called Core")
	}
	for _, tc := range []struct {
		path, absent string
		cookie       *http.Cookie
	}{
		{"/api/teams", "team_b", f.manager}, {"/api/projects", "project_b", f.member},
		{"/api/apps", "app_b", f.manager}, {"/api/apps", "app_peer", f.member},
		{"/api/services", "service_b", f.member},
	} {
		w := request(t, f.s, "GET", tc.path, nil, tc.cookie)
		if w.Code != 200 || strings.Contains(w.Body.String(), tc.absent) {
			t.Fatal("cross-scope list", tc.path, w.Code)
		}
	}
}

func TestPermissionChangesApplyToExistingSessions(t *testing.T) {
	f := newPermissionFixture(t)
	w := request(t, f.s, "PATCH", "/api/apps/app_a", map[string]any{"owner_id": "peer_a"}, f.manager)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w = request(t, f.s, "GET", "/api/keys?app_id=app_a", nil, f.member); w.Code != 403 {
		t.Fatal("former owner retained management")
	}
	if w = request(t, f.s, "GET", "/api/keys?app_id=app_a", nil, f.peer); w.Code != 200 {
		t.Fatal("new owner missing access")
	}
	w = request(t, f.s, "PATCH", "/api/users/manager_a", map[string]any{"role": "member"}, f.admin)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w = request(t, f.s, "PATCH", "/api/apps/app_a", map[string]any{"enabled": false}, f.manager); w.Code != 403 {
		t.Fatal("old session retained manager role")
	}
	w = request(t, f.s, "POST", "/api/memberships", map[string]any{"user_id": "peer_a", "team_id": "team_a", "remove": true}, f.admin)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w = request(t, f.s, "POST", "/api/keys", map[string]any{"app_id": "app_a", "name": "escape"}, f.peer); w.Code != 403 {
		t.Fatal("removed member retained app management")
	}
	w = request(t, f.s, "PATCH", "/api/users/member_a", map[string]any{"enabled": false}, f.admin)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w = request(t, f.s, "GET", "/api/me", nil, f.member); w.Code != 401 {
		t.Fatal("disabled user session accepted")
	}
}

func TestGrantIntersectionAndDisableRejectBeforeDispatch(t *testing.T) {
	f := newPermissionFixture(t)
	infer := func(model string) int {
		b, _ := json.Marshal(map[string]any{"model": model, "messages": []any{}})
		r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+f.key)
		w := httptest.NewRecorder()
		f.s.Routes().ServeHTTP(w, r)
		return w.Code
	}
	if code := infer("service_a"); code != 200 {
		t.Fatal(code)
	}
	if code := infer("service_b"); code != 403 {
		t.Fatal("foreign service accepted", code)
	}
	for _, table := range []string{"teams", "projects", "apps", "api_keys", "services"} {
		if _, err := f.s.db.Exec("UPDATE " + table + " SET enabled=0"); err != nil {
			t.Fatal(err)
		}
		if code := infer("service_a"); code != 401 && code != 403 {
			t.Fatal("disabled resource accepted", table, code)
		}
		if _, err := f.s.db.Exec("UPDATE " + table + " SET enabled=1"); err != nil {
			t.Fatal(err)
		}
	}
	w := request(t, f.s, "POST", "/api/grants", map[string]any{"team_id": "team_a", "service_id": "service_a", "remove": true}, f.admin)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	if code := infer("service_a"); code != 403 {
		t.Fatal("application grant exceeded revoked team grant", code)
	}
	if f.calls.Load() != 1 {
		t.Fatal("denied inference reached Core", f.calls.Load())
	}
}

func TestConcurrencyNamespacesCannotCollideAcrossTeams(t *testing.T) {
	s := testPlatform(t, nil)
	attacker := applicationKey{ID: "one", AppID: "team:victim", TeamID: "own", ProjectID: "own", MaxInflight: 1, TeamInflight: 1, ProjectInflight: 1, KeyInflight: 1}
	victim := applicationKey{ID: "two", AppID: "normal", TeamID: "victim", ProjectID: "victim", MaxInflight: 1, TeamInflight: 1, ProjectInflight: 1, KeyInflight: 1}
	if err := s.acquire(context.Background(), attacker); err != nil {
		t.Fatal(err)
	}
	defer s.release(attacker)
	if err := s.acquire(context.Background(), victim); err != nil {
		t.Fatal("application ID occupied another team's capacity", err)
	}
	s.release(victim)
}

func TestAllAdministrativeSurfacesDenyNonAdminRoles(t *testing.T) {
	f := newPermissionFixture(t)
	for _, cookie := range []*http.Cookie{f.manager, f.member} {
		for _, path := range []string{"/api/users", "/api/runtime", "/api/runtime/export", "/api/releases", "/api/drafts", "/api/drafts/id", "/api/secrets", "/api/upstreams/accounts", "/api/upstreams/targets", "/api/capabilities", "/api/audit"} {
			if w := request(t, f.s, "GET", path, nil, cookie); w.Code != 403 {
				t.Fatal(path, w.Code)
			}
		}
		for _, tc := range []struct {
			path string
			body any
		}{
			{"/api/validate", map[string]any{"schema_version": "xrouter/v1"}},
			{"/api/drafts/id/validate", map[string]any{"draft_version": 1, "expected_revision": "rev_a"}},
			{"/api/publish", map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "expected_revision": "rev_test"}},
			{"/api/rollback", map[string]any{"expected_revision": "rev_test"}},
			{"/api/releases/id/resolve", map[string]any{"confirm": true, "expected_revision": "rev_test"}},
			{"/api/drafts", map[string]any{"manifest": map[string]any{"schema_version": "xrouter/v1"}, "base_revision": "rev_test", "expected_version": 0}},
			{"/api/secrets", map[string]any{"value": "not-sent"}},
			{"/api/accounts/id/discover-models", map[string]any{}},
			{"/api/targets/id/test", map[string]any{"confirm": true}},
			{"/api/plan", map[string]any{"model": "route", "body": map[string]any{}}},
		} {
			if w := request(t, f.s, "POST", tc.path, tc.body, cookie); w.Code != 403 {
				t.Fatal(tc.path, w.Code)
			}
		}
	}
	if f.calls.Load() != 0 {
		t.Fatal("non-admin administrative request reached Core")
	}
}
