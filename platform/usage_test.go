package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

type usageResponse struct {
	Summary []struct {
		Attempts  int `json:"attempts"`
		Known     int `json:"known_tokens"`
		Estimated int `json:"estimated_tokens"`
		Unknown   int `json:"unknown_attempts"`
		Pending   int `json:"pending_attempts"`
	} `json:"summary"`
	Data []struct {
		ID      int64  `json:"id"`
		App     string `json:"app_id"`
		Request string `json:"request_id"`
		Attempt string `json:"attempt_id"`
		Total   *int64 `json:"total_tokens"`
	} `json:"data"`
	Next      *int64         `json:"next_cursor"`
	Ingestion map[string]any `json:"ingestion"`
	From      string         `json:"from_month"`
	To        string         `json:"to_month"`
}

func readUsage(t *testing.T, s *Server, cookie *http.Cookie, query string) usageResponse {
	t.Helper()
	w := request(t, s, "GET", "/api/usage"+query, nil, cookie)
	var v usageResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	return v
}

func TestUsageAttemptMonthAndStablePagination(t *testing.T) {
	core := &collectorCore{records: []map[string]any{
		collectorRecord(1, "september", "started"), collectorRecord(2, "september", "completed"),
		collectorRecord(3, "october", "started"), collectorRecord(4, "october", "completed"),
		collectorRecord(5, "estimate", "started"), collectorRecord(6, "estimate", "completed"),
		collectorRecord(7, "pending", "started"),
	}}
	for i := range core.records {
		core.records[i]["timestamp"] = "2026-09-30T16:00:01Z"
	}
	core.records[0]["timestamp"] = "2026-09-30T15:59:59.99Z"
	core.records[5]["usage_state"] = "estimated"
	s := testPlatform(t, core)
	seedApplication(t, s)
	cookie := adminLogin(t, s)
	if err := s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	sep := readUsage(t, s, cookie, "?month=2026-09")
	if sep.Summary[0].Attempts != 1 || sep.Summary[0].Known != 8 || sep.Data[0].Attempt != "september" {
		t.Fatal(sep)
	}
	oct := readUsage(t, s, cookie, "?month=2026-10&limit=1")
	if oct.Summary[0].Attempts != 3 || oct.Summary[0].Known != 8 || oct.Summary[0].Estimated != 8 || oct.Summary[0].Unknown != 1 || oct.Summary[0].Pending != 1 || oct.Next == nil || oct.Data[0].Total != nil {
		t.Fatal(oct)
	}
	if oct.Ingestion["backlog_lower_bound"] != float64(0) {
		t.Fatal(oct.Ingestion)
	}
	// 第一页后终态更新不能改变排序 ID；新开始的尝试不挤入后续页。
	core.mu.Lock()
	core.records = append(core.records, collectorRecord(8, "pending", "interrupted"), collectorRecord(9, "new", "started"))
	core.records[7]["timestamp"], core.records[8]["timestamp"] = "2026-11-01T00:00:00Z", "2026-10-01T00:00:00Z"
	core.mu.Unlock()
	if err := s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := readUsage(t, s, cookie, fmt.Sprintf("?month=2026-10&limit=1&before=%d", *oct.Next))
	third := readUsage(t, s, cookie, fmt.Sprintf("?month=2026-10&limit=1&before=%d", *second.Next))
	if second.Data[0].Attempt != "estimate" || third.Data[0].Attempt != "october" || third.Next != nil {
		t.Fatal(second, third)
	}
	all := readUsage(t, s, cookie, "?from_month=2026-09&to_month=2026-10&request_id=request&service_id=service&app_id=app")
	if all.Summary[0].Attempts != 5 || all.Summary[0].Known != 16 || all.Summary[0].Estimated != 8 || all.Summary[0].Unknown != 2 {
		t.Fatal(all)
	}
	empty := readUsage(t, s, cookie, "?month=2026-10&request_id=absent")
	if empty.Summary[0].Attempts != 0 || empty.Summary[0].Unknown != 0 || len(empty.Data) != 0 || empty.Next != nil {
		t.Fatal(empty)
	}
}

func insertUsage(t *testing.T, s *Server, id, app, state, month string, total any) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES('p',?,?,'service',?,'completed',?,?,?,?, '{}')`, id, app, id, total, state, now(), month); err != nil {
		t.Fatal(err)
	}
}

func TestUsageRoleFiltersAndKnownOnlyQuota(t *testing.T) {
	f := newPermissionFixture(t)
	month := time.Now().In(f.s.location).Format("2006-01")
	insertUsage(t, f.s, "own", "app_a", "known", month, 4)
	insertUsage(t, f.s, "peer", "app_peer", "known", month, 5)
	insertUsage(t, f.s, "foreign", "app_b", "known", month, 90)
	insertUsage(t, f.s, "admin-test", "", "known", month, 3)
	insertUsage(t, f.s, "estimate", "app_a", "estimated", month, 1000)
	// 旧库可能已有不一致记录；不修改历史，但查询和软配额不能把它当已知用量。
	insertUsage(t, f.s, "unknown", "app_a", "unknown", month, 1000)
	for _, tc := range []struct {
		cookie       *http.Cookie
		count, known int
	}{{f.admin, 6, 102}, {f.manager, 4, 9}, {f.member, 3, 4}, {f.foreign, 1, 90}} {
		v := readUsage(t, f.s, tc.cookie, "")
		if v.Summary[0].Attempts != tc.count || v.Summary[0].Known != tc.known {
			t.Fatal(v)
		}
		if tc.cookie != f.admin && v.Ingestion["cursors"] != nil {
			t.Fatal("global source cursor exposed to member")
		}
	}
	unknown := readUsage(t, f.s, f.member, "?request_id=unknown")
	if unknown.Data[0].Total != nil || unknown.Summary[0].Unknown != 1 {
		t.Fatal(unknown)
	}
	if w := request(t, f.s, "GET", "/api/usage?app_id=app_b", nil, f.member); w.Code != 403 {
		t.Fatal(w.Code)
	}
	for _, query := range []string{"?request_id=foreign", "?project_id=project_b", "?team_id=team_b"} {
		v := readUsage(t, f.s, f.member, query)
		if len(v.Data) != 0 || v.Summary[0].Known != 0 {
			t.Fatal("filter expanded scope", v)
		}
	}
	k := applicationKey{ID: "key", AppID: "app_a", TeamID: "team_a", ProjectID: "project_a", MaxInflight: 10,
		AppQuota: sql.NullInt64{Int64: 5, Valid: true}, ProjectQuota: sql.NullInt64{Int64: 10, Valid: true}, TeamQuota: sql.NullInt64{Int64: 10, Valid: true}}
	if err := f.s.acquire(context.Background(), k); err != nil {
		t.Fatal("estimate/unknown counted as known", err)
	}
	f.s.release(k)
	for _, layer := range []string{"app", "project", "team"} {
		x := k
		switch layer {
		case "app":
			x.AppQuota.Int64 = 4
		case "project":
			x.ProjectQuota.Int64 = 9
		case "team":
			x.TeamQuota.Int64 = 9
		}
		if err := f.s.acquire(context.Background(), x); err == nil {
			t.Fatal("quota bypass", layer)
		}
	}
	previous := time.Now().In(f.s.location).AddDate(0, -1, 0).Format("2006-01")
	if _, err := f.s.db.Exec("UPDATE attempts SET period=? WHERE attempt_id='own'", previous); err != nil {
		t.Fatal(err)
	}
	k.AppQuota.Int64 = 1
	if err := f.s.acquire(context.Background(), k); err != nil {
		t.Fatal("previous month counted", err)
	}
	f.s.release(k)
}

func TestUsageQueryValidation(t *testing.T) {
	s := testPlatform(t, nil)
	cookie := adminLogin(t, s)
	for _, query := range []string{"?month=2026-13", "?month=2026-1", "?from_month=2026-10", "?to_month=2026-10", "?from_month=2026-10&to_month=2026-09", "?from_month=2025-09&to_month=2026-09", "?month=2026-09&from_month=2026-09", "?limit=0", "?limit=201", "?before=-1", "?before=0", "?before=9223372036854775808", "?limit=2&limit=3", "?unknown=1", "?month="} {
		if w := request(t, s, "GET", "/api/usage"+query, nil, cookie); w.Code != 400 {
			t.Fatal(query, w.Code)
		}
	}
	if from, to, err := usageMonths(url.Values{"from_month": {"2024-02"}, "to_month": {"2025-01"}}, s.location); err != nil || from != "2024-02" || to != "2025-01" {
		t.Fatal(from, to, err)
	}
}

func TestUsageMigrationPreservesV4Records(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{migration, migration2, migration3, migration4,
		`INSERT INTO attempts VALUES('p','a','app','svc','request','completed',8,'known','2026-10-01T00:00:00Z','2026-09','{"old":"kept"}')`,
		`INSERT INTO cursors VALUES('p',2,'2026-10-01T00:00:01Z')`} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id, total int64
	var period, raw, lastEvent string
	if err = db.QueryRow("SELECT id,total_tokens,period,record FROM attempts").Scan(&id, &total, &period, &raw); err != nil || id != 1 || total != 8 || period != "2026-09" || raw != `{"old":"kept"}` {
		t.Fatal(id, total, period, raw, err)
	}
	if err = db.QueryRow("SELECT last_event_at FROM cursors").Scan(&lastEvent); err != nil || lastEvent != "" {
		t.Fatal("migration invented event watermark", lastEvent, err)
	}
	if _, err = db.Exec("DELETE FROM attempts"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,usage_state,timestamp,period,record) VALUES('p','b','','','r','started','unknown','2026-10-01T00:00:00Z','2026-10','{}')`); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT id FROM attempts").Scan(&id); err != nil || id <= 1 {
		t.Fatal("pagination ID reused", id, err)
	}
}
