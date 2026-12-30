package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func collectorRecord(sequence int, attempt, phase string) map[string]any {
	r := map[string]any{"schema": "xrouter.call.v1", "producer_id": "producer", "sequence": sequence,
		"event_id": fmt.Sprintf("producer:%d", sequence), "attempt_id": attempt, "request_id": "request",
		"app_id": "app", "service_id": "service", "runtime_revision": "rev_test", "target_id": "target",
		"account_id": "account", "provider_id": "provider", "work_class": "essential", "phase": phase,
		"usage_state": "unknown", "timestamp": "2026-09-11T00:00:00Z"}
	if phase == "completed" {
		r["usage_state"], r["total_tokens"], r["status"] = "known", 8, 200
	}
	return r
}

type collectorCore struct {
	mu                        sync.Mutex
	records                   []map[string]any
	producer                  string
	ack, ackCalls             int
	offline, failAck, loseAck bool
	pageChange                func(map[string]any)
}

func (c *collectorCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.offline {
		fail(w, 503, "offline fixture")
		return
	}
	producer := c.producer
	if producer == "" {
		producer = "producer"
	}
	switch r.URL.Path {
	case "/admin/v1/runtime/status":
		writeJSON(w, 200, map[string]any{"revision_id": "rev_test", "journal": map[string]any{"producer_id": producer, "last_sequence": len(c.records), "acknowledged": c.ack}})
	case "/admin/v1/events":
		if r.Method == "POST" {
			c.ackCalls++
			if c.failAck {
				fail(w, 503, "ack failed")
				return
			}
			var in struct {
				Sequence int `json:"sequence"`
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				fail(w, 400, "bad ack")
				return
			}
			c.ack = in.Sequence
			if c.loseAck {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
			w.WriteHeader(204)
			return
		}
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		end := min(after+200, len(c.records))
		page := map[string]any{"producer_id": producer, "records": c.records[after:end], "next_cursor": end, "acknowledged": c.ack}
		if c.pageChange != nil {
			c.pageChange(page)
		}
		writeJSON(w, 200, page)
	default:
		http.NotFound(w, r)
	}
}

func assertIngestion(t *testing.T, s *Server, events, attempts, cursor, known int) {
	t.Helper()
	var e, a, c, k int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM call_events),(SELECT count(*) FROM attempts),(SELECT COALESCE(MAX(sequence),0) FROM cursors),(SELECT COALESCE(SUM(total_tokens),0) FROM attempts WHERE usage_state='known')").Scan(&e, &a, &c, &k); err != nil {
		t.Fatal(err)
	}
	if e != events || a != attempts || c != cursor || k != known {
		t.Fatalf("events/attempts/cursor/known = %d/%d/%d/%d, want %d/%d/%d/%d", e, a, c, k, events, attempts, cursor, known)
	}
}

func TestCollectorDatabaseFailureRollsBackPage(t *testing.T) {
	for _, commitFailure := range []bool{false, true} {
		t.Run(fmt.Sprint("commit=", commitFailure), func(t *testing.T) {
			core := &collectorCore{records: []map[string]any{collectorRecord(1, "one", "started"), collectorRecord(2, "one", "completed")}}
			s := testPlatform(t, core)
			fault := "CREATE TRIGGER ingest_fault BEFORE UPDATE ON attempts BEGIN SELECT RAISE(ABORT,'fixture update failure'); END"
			if commitFailure {
				if _, err := s.db.Exec("CREATE TABLE deferred_fault(user_id TEXT REFERENCES users(id) DEFERRABLE INITIALLY DEFERRED)"); err != nil {
					t.Fatal(err)
				}
				fault = "CREATE TRIGGER ingest_fault AFTER INSERT ON call_events BEGIN INSERT INTO deferred_fault VALUES('nonexistent'); END"
			}
			if _, err := s.db.Exec(fault); err != nil {
				t.Fatal(err)
			}
			if err := s.collect(context.Background()); err == nil {
				t.Fatal("injected transaction failure accepted")
			}
			assertIngestion(t, s, 0, 0, 0, 0)
			if core.ackCalls != 0 {
				t.Fatal("ack preceded transaction commit")
			}
			if _, err := s.db.Exec("DROP TRIGGER ingest_fault"); err != nil {
				t.Fatal(err)
			}
			if err := s.collect(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertIngestion(t, s, 2, 1, 2, 8)
		})
	}
}

func TestCollectorAckLossDisconnectAndRestart(t *testing.T) {
	for _, responseLost := range []bool{false, true} {
		t.Run(fmt.Sprint("lost=", responseLost), func(t *testing.T) {
			core := &collectorCore{records: []map[string]any{collectorRecord(1, "one", "started"), collectorRecord(2, "one", "completed")}, loseAck: responseLost, failAck: !responseLost}
			s := testPlatform(t, core)
			if err := s.collect(context.Background()); err == nil {
				t.Fatal("ACK failure was hidden")
			}
			assertIngestion(t, s, 2, 1, 2, 8)
			core.mu.Lock()
			core.loseAck, core.failAck, core.offline = false, false, true
			core.records = append(core.records, collectorRecord(3, "two", "started"), collectorRecord(4, "two", "interrupted"))
			core.mu.Unlock()
			if err := s.collect(context.Background()); err == nil {
				t.Fatal("disconnect hidden")
			}
			s.Close()
			restarted, err := NewServer(s.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close()
			core.mu.Lock()
			core.offline = false
			core.mu.Unlock()
			if err = restarted.collect(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err = restarted.collect(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertIngestion(t, restarted, 4, 2, 4, 8)
			var state string
			var total any
			if err = restarted.db.QueryRow("SELECT usage_state,total_tokens FROM attempts WHERE attempt_id='two'").Scan(&state, &total); err != nil || state != "unknown" || total != nil {
				t.Fatal(state, total, err)
			}
			if restarted.collectorError != "" || restarted.lastSync == "" {
				t.Fatal("recovered progress not visible")
			}
		})
	}
}

func TestCollectorRejectsInvalidRecordsWithoutAck(t *testing.T) {
	cases := map[string]func([]map[string]any){
		"schema":              func(r []map[string]any) { r[0]["schema"] = "unknown" },
		"producer":            func(r []map[string]any) { r[0]["producer_id"] = "other" },
		"event id":            func(r []map[string]any) { r[0]["event_id"] = "wrong" },
		"gap":                 func(r []map[string]any) { r[0]["sequence"], r[0]["event_id"] = 2, "producer:2" },
		"identity":            func(r []map[string]any) { delete(r[0], "request_id") },
		"timestamp":           func(r []map[string]any) { r[0]["timestamp"] = "yesterday" },
		"content":             func(r []map[string]any) { r[0]["prompt"] = "must not persist" },
		"unknown total":       func(r []map[string]any) { r[0]["total_tokens"] = 0 },
		"missing known total": func(r []map[string]any) { delete(r[1], "total_tokens") },
		"negative":            func(r []map[string]any) { r[1]["total_tokens"] = -1 },
		"overflow":            func(r []map[string]any) { r[1]["total_tokens"] = json.Number("9223372036854775808") },
		"fraction":            func(r []map[string]any) { r[1]["total_tokens"] = 0.5 },
		"phase":               func(r []map[string]any) { r[1]["phase"] = "skipped" },
		"work class":          func(r []map[string]any) { r[0]["work_class"] = "unrecognized" },
		"response status":     func(r []map[string]any) { r[1]["response_status"] = "unrecognized" },
		"early response end":  func(r []map[string]any) { r[0]["response_status"] = "completed" },
		"changed app":         func(r []map[string]any) { r[1]["app_id"] = "another" },
		"changed revision":    func(r []map[string]any) { r[1]["runtime_revision"] = "another" },
		"missing start":       func(r []map[string]any) { r[1]["attempt_id"] = "missing" },
		"duplicate start":     func(r []map[string]any) { r[1] = collectorRecord(2, "one", "started") },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			records := []map[string]any{collectorRecord(1, "one", "started"), collectorRecord(2, "one", "completed")}
			change(records)
			core := &collectorCore{records: records}
			s := testPlatform(t, core)
			if err := s.collect(context.Background()); err == nil {
				t.Fatal("invalid page accepted")
			}
			assertIngestion(t, s, 0, 0, 0, 0)
			if core.ackCalls != 0 {
				t.Fatal("invalid page acknowledged")
			}
		})
	}
}

func TestCollectorAccountsForRoutingProbe(t *testing.T) {
	// Core 的 Router Judge 用 probe 租约，journal 按原样记录租约的 work_class。
	core := &collectorCore{}
	for i, class := range []string{"probe", "essential", "enhancement", "background"} {
		for j, phase := range []string{"started", "completed"} {
			record := collectorRecord(2*i+j+1, class, phase)
			record["work_class"] = class
			core.records = append(core.records, record)
		}
	}
	s := testPlatform(t, core)
	for range 2 {
		if err := s.collect(context.Background()); err != nil {
			t.Fatal(err)
		}
		assertIngestion(t, s, 8, 4, 8, 32)
	}
	if core.ack != 8 {
		t.Fatal("probe blocked journal acknowledgement", core.ack)
	}
}

func TestCollectorRejectsPageAndSourceGaps(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"source": func(p map[string]any) { p["producer_id"] = "other" },
		"next":   func(p map[string]any) { p["next_cursor"] = 99 },
		"ack":    func(p map[string]any) { p["acknowledged"] = 1 },
		"empty":  func(p map[string]any) { p["records"], p["next_cursor"] = []any{}, 0 },
	} {
		t.Run(name, func(t *testing.T) {
			core := &collectorCore{records: []map[string]any{collectorRecord(1, "one", "started")}, pageChange: change}
			s := testPlatform(t, core)
			if err := s.collect(context.Background()); err == nil {
				t.Fatal("invalid page accepted")
			}
			assertIngestion(t, s, 0, 0, 0, 0)
		})
	}
	for _, replacement := range []string{"new producer", "lost local cursor", "lost Core tail"} {
		t.Run(replacement, func(t *testing.T) {
			core := &collectorCore{records: []map[string]any{collectorRecord(1, "one", "started")}}
			s := testPlatform(t, core)
			if err := s.collect(context.Background()); err != nil {
				t.Fatal(err)
			}
			core.mu.Lock()
			switch replacement {
			case "new producer":
				core.producer, core.ack = "replacement", 0
			case "lost local cursor":
				if _, err := s.db.Exec("DELETE FROM cursors"); err != nil {
					t.Fatal(err)
				}
			case "lost Core tail":
				core.records, core.ack = nil, 0
			}
			core.mu.Unlock()
			if err := s.collect(context.Background()); err == nil {
				t.Fatal("restore gap silently accepted")
			}
			if core.ackCalls != 1 {
				t.Fatal("restore gap ACKed")
			}
		})
	}
}

func TestCollectorDetectsChangedReplayAndTerminal(t *testing.T) {
	core := &collectorCore{records: []map[string]any{collectorRecord(1, "one", "started"), collectorRecord(2, "one", "completed")}}
	s := testPlatform(t, core)
	if err := s.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE cursors SET sequence=0"); err != nil {
		t.Fatal(err)
	}
	core.mu.Lock()
	core.ack = 0
	core.records[1]["total_tokens"] = 9
	core.mu.Unlock()
	if err := s.collect(context.Background()); err == nil || !strings.Contains(err.Error(), "冲突") {
		t.Fatal("altered replay ignored", err)
	}
	assertIngestion(t, s, 2, 1, 0, 8)
	if _, err := s.db.Exec("UPDATE cursors SET sequence=2"); err != nil {
		t.Fatal(err)
	}
	core.mu.Lock()
	core.records = append(core.records, collectorRecord(3, "one", "completed"))
	core.mu.Unlock()
	if err := s.collect(context.Background()); err == nil {
		t.Fatal("second terminal accepted")
	}
	assertIngestion(t, s, 2, 1, 2, 8)
}
