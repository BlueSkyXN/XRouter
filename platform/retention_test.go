package main

// retention_test.go 验证 D01：归档把明细聚合进 usage_summary、删除不改月份、
// unknown 不补零、归档后重复补拉不重复计账。
import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestRetentionArchivePreservesAggregates(t *testing.T) {
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	admin := adminLogin(t, s)
	// 种历史月份明细：2 known + 1 unknown（2026-01），当前月 1 known。
	for _, row := range []struct {
		producer, attempt, period, state string
		tokens                           any
	}{
		{"p1", "a1", "2026-01", "known", 100},
		{"p1", "a2", "2026-01", "known", 50},
		{"p1", "a3", "2026-01", "unknown", nil},
		{"p1", "a4", timeNowPeriod(), "known", 7},
	} {
		var tok any
		if row.tokens == nil {
			tok = nil
		} else {
			tok = row.tokens
		}
		if _, err := s.db.Exec(`INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			row.producer, row.attempt, "app", "service", "req", "completed", tok, row.state, row.period+"-05T00:00:00Z", row.period, "{}"); err != nil {
			t.Fatal(err)
		}
	}

	// 归档 2026-01（当前月之前的完整月份）。
	w := request(t, s, "POST", "/api/retention", map[string]any{"archive_before_period": "2026-02"}, admin)
	if w.Code != 200 {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		DeletedAttempts int64 `json:"deleted_attempts"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.DeletedAttempts != 3 {
		t.Fatalf("deleted=%d want 3", resp.DeletedAttempts)
	}
	// 当前月明细保留。
	var remaining int
	s.db.QueryRow(`SELECT count(*) FROM attempts WHERE period=?`, timeNowPeriod()).Scan(&remaining)
	if remaining != 1 {
		t.Fatalf("current month rows=%d want 1", remaining)
	}
	// 聚合覆盖已归档月份：2 known=150、1 unknown。
	var attempts, known, unknown int
	if err := s.db.QueryRow(`SELECT attempts, known_tokens, unknown_attempts FROM usage_summary WHERE period='2026-01'`).Scan(&attempts, &known, &unknown); err != nil {
		t.Fatal(err)
	}
	if attempts != 3 || known != 150 || unknown != 1 {
		t.Fatalf("summary attempts=%d known=%d unknown=%d", attempts, known, unknown)
	}
	// 幂等：重复归档同一边界不再删除或重复累加（当前月不受影响）。
	w = request(t, s, "POST", "/api/retention", map[string]any{"archive_before_period": "2026-02"}, admin)
	if w.Code != 200 {
		t.Fatalf("second archive: %d", w.Code)
	}
	var attempts2 int
	s.db.QueryRow(`SELECT attempts FROM usage_summary WHERE period='2026-01'`).Scan(&attempts2)
	if attempts2 != 3 {
		t.Fatalf("duplicate archive inflated summary: %d", attempts2)
	}

	// 关键回归：归档后用量接口的账面必须仍然完整（明细 2026-01 已删，
	// 聚合并入汇总：attempts=3+1、known=150+7、unknown=1）。
	w = request(t, s, "GET", "/api/usage?from_month=2026-01&to_month="+time.Now().Format("2006-01"), nil, admin)
	if w.Code != 200 {
		t.Fatalf("usage after archive: %d %s", w.Code, w.Body.String())
	}
	var usageResp struct {
		Summary         []map[string]any `json:"summary"`
		ArchivedPeriods []string         `json:"archived_periods"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &usageResp); err != nil {
		t.Fatal(err)
	}
	if len(usageResp.Summary) == 0 {
		t.Fatal("missing summary row")
	}
	sm := usageResp.Summary[0]
	if toInt64(sm["attempts"]) != 4 || toInt64(sm["known_tokens"]) != 157 || toInt64(sm["unknown_attempts"]) != 1 {
		t.Fatalf("merged summary wrong: %+v", sm)
	}
	if len(usageResp.ArchivedPeriods) != 1 || usageResp.ArchivedPeriods[0] != "2026-01" {
		t.Fatalf("archived periods not surfaced: %v", usageResp.ArchivedPeriods)
	}
}

func TestRetentionAccessControl(t *testing.T) {
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	admin := adminLogin(t, s)
	if w := request(t, s, "POST", "/api/users", map[string]any{"username": "plain2", "password": "plain-password-123", "role": "member"}, admin); w.Code >= 300 {
		t.Fatalf("member create: %d", w.Code)
	}
	member := loginAs(t, s, "plain2", "plain-password-123")
	if w := request(t, s, "GET", "/api/retention", nil, member); w.Code != 403 {
		t.Fatalf("member retention read: %d", w.Code)
	}
	if w := request(t, s, "POST", "/api/retention", map[string]any{"archive_before_period": "2026-02"}, member); w.Code != 403 {
		t.Fatalf("member retention write: %d", w.Code)
	}
	// 当前月与未来月不能归档。
	if w := request(t, s, "POST", "/api/retention", map[string]any{"archive_before_period": timeNowPeriod()}, admin); w.Code != 400 {
		t.Fatalf("current month archived: %d", w.Code)
	}
	if w := request(t, s, "POST", "/api/retention", map[string]any{"archive_before_period": "2999-01"}, admin); w.Code != 400 {
		t.Fatalf("future month archived: %d", w.Code)
	}
}

func timeNowPeriod() string { return nowRFC3339()[:7] }

// TestRetentionArchiveKeepsStartedAttempts 回归：归档不得删除未终态（started）
// 尝试——终态回填依赖同表 started 行配对；提前删除会让迟到终态永久卡住游标。
func TestRetentionArchiveKeepsStartedAttempts(t *testing.T) {
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	admin := adminLogin(t, s)
	record := func(sequence int64, phase string, status int, tokens *int64) (callRecord, string) {
		r := callRecord{
			Schema: "xrouter.call.v1", ProducerID: "p1", Sequence: sequence,
			EventID: fmt.Sprintf("p1:%d", sequence), RequestID: "req-1", AttemptID: "a1",
			AppID: "app-1", ServiceID: "svc-1", RuntimeRevision: "rev-1",
			TargetID: "t1", AccountID: "acc1", ProviderID: "prov1", WorkClass: "essential",
			Phase: phase, Timestamp: "2026-01-05T00:00:00.123456789Z", Status: status,
		}
		if tokens != nil {
			r.TotalTokens = tokens
			r.UsageState = "known"
		} else {
			r.UsageState = "unknown"
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return r, string(b)
	}
	ingest := func(r callRecord, raw string) {
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := s.ingestRecord(context.Background(), tx, r, raw); err != nil {
			t.Fatalf("ingest %s seq %d: %v", r.Phase, r.Sequence, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	started, startedRaw := record(1, "started", 0, nil)
	ingest(started, startedRaw)

	// 归档整个历史月份：started 行必须保留、不计入汇总。
	w := request(t, s, "POST", "/api/retention", map[string]any{"archive_before_period": "2026-02"}, admin)
	if w.Code != 200 {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	var startedLeft int
	if err := s.db.QueryRow(`SELECT count(*) FROM attempts WHERE attempt_id='a1' AND phase='started'`).Scan(&startedLeft); err != nil {
		t.Fatal(err)
	}
	if startedLeft != 1 {
		t.Fatalf("started attempt deleted by archive")
	}
	var summaryAttempts int
	s.db.QueryRow(`SELECT COALESCE(SUM(attempts),0) FROM usage_summary WHERE period='2026-01'`).Scan(&summaryAttempts)
	if summaryAttempts != 0 {
		t.Fatalf("started attempt counted into summary: %d", summaryAttempts)
	}

	// 迟到终态：补拉终态记录必须能配对回填，游标不被卡住。
	tokens := int64(42)
	completed, completedRaw := record(2, "completed", 200, &tokens)
	ingest(completed, completedRaw)
	var phase string
	var stored int64
	if err := s.db.QueryRow(`SELECT phase, COALESCE(total_tokens,-1) FROM attempts WHERE attempt_id='a1'`).Scan(&phase, &stored); err != nil {
		t.Fatal(err)
	}
	if phase != "completed" || stored != 42 {
		t.Fatalf("terminal backfill lost: phase=%s tokens=%d", phase, stored)
	}

	// 终态补齐后的下一次归档把它折算进汇总（known 42）。
	w = request(t, s, "POST", "/api/retention", map[string]any{"archive_before_period": "2026-02"}, admin)
	if w.Code != 200 {
		t.Fatalf("second archive: %d %s", w.Code, w.Body.String())
	}
	var attempts, known int
	if err := s.db.QueryRow(`SELECT attempts, known_tokens FROM usage_summary WHERE period='2026-01'`).Scan(&attempts, &known); err != nil {
		t.Fatalf("late attempt missing from summary: %v", err)
	}
	if attempts != 1 || known != 42 {
		t.Fatalf("summary after late terminal: attempts=%d known=%d", attempts, known)
	}
	status := s.retentionStatus()
	if toInt64(status["started_attempts"]) != 0 {
		t.Fatalf("started_attempts should drain to 0: %v", status["started_attempts"])
	}
}
