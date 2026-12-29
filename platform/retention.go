package main

// retention.go 实现明细保留与聚合回迁（TASK-23 / D01）：删除明细前必须先把
// 已知/估算 token 折算进 usage_summary 聚合；删除不改归属月份，unknown 不补零；
// 聚合读取与明细读取在同一查询口径下合并，重复补拉不会重复计账（明细表有
// UNIQUE(producer_id,attempt_id) 去重，聚合表按主键 UPSERT 累加）。
import (
	"net/http"
	"time"
)

// archiveAttemptsBefore 把截止日期之前的明细按 (period,team,service,app) 聚合
// 写入 usage_summary（同事务），然后删除这些明细。返回删除的行数。
// 整个操作在一个事务中：聚合失败则不删除，明细保留，不会丢账。
// phase='started' 的尝试不参与归档：终态回填依赖同表 started 行配对
// （collector.ingestRecord），提前删除会让迟到终态永久卡住归集游标；
// 终态补齐后的下一次归档自然把它折算进汇总。
func (s *Server) archiveAttemptsBefore(cutoff time.Time) (int64, error) {
	cutoffPeriod := cutoff.Format("2006-01")
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// 先把待删除明细聚合 UPSERT 进汇总表。候选集与 DELETE 完全一致。
	if _, err := tx.Exec(`INSERT INTO usage_summary(period,team_id,service_id,app_id,attempts,known_tokens,estimated_tokens,estimated_attempts,unknown_attempts,updated_at)
SELECT x.period,
       COALESCE(p.team_id, ''),
       x.service_id,
       x.app_id,
       count(*),
       COALESCE(SUM(CASE WHEN x.usage_state='known' AND x.total_tokens>=0 THEN x.total_tokens ELSE 0 END),0),
       COALESCE(SUM(CASE WHEN x.usage_state='estimated' AND x.total_tokens>=0 THEN x.total_tokens ELSE 0 END),0),
       COALESCE(SUM(CASE WHEN x.usage_state='estimated' AND x.total_tokens>=0 THEN 1 ELSE 0 END),0),
       COALESCE(SUM(CASE WHEN x.usage_state NOT IN ('known','estimated') OR x.total_tokens IS NULL OR x.total_tokens<0 THEN 1 ELSE 0 END),0),
       ?
FROM attempts x LEFT JOIN apps a ON a.id=x.app_id LEFT JOIN projects p ON p.id=a.project_id
WHERE x.period < ? AND x.phase <> 'started'
GROUP BY x.period, COALESCE(p.team_id,''), x.service_id, x.app_id
ON CONFLICT(period,team_id,service_id,app_id) DO UPDATE SET
  attempts=attempts+excluded.attempts,
  known_tokens=known_tokens+excluded.known_tokens,
  estimated_tokens=estimated_tokens+excluded.estimated_tokens,
  estimated_attempts=estimated_attempts+excluded.estimated_attempts,
  unknown_attempts=unknown_attempts+excluded.unknown_attempts,
  updated_at=excluded.updated_at`, nowRFC3339(), cutoffPeriod); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM attempts WHERE period < ? AND phase <> 'started'`, cutoffPeriod)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// retentionStatus 报告当前明细保留范围与聚合表覆盖范围。
func (s *Server) retentionStatus() map[string]any {
	var oldestAttempt, oldestSummary string
	_ = s.db.QueryRow(`SELECT MIN(period) FROM attempts`).Scan(&oldestAttempt)
	_ = s.db.QueryRow(`SELECT MIN(period) FROM usage_summary`).Scan(&oldestSummary)
	var attemptCount, summaryCount, startedCount int64
	_ = s.db.QueryRow(`SELECT count(*) FROM attempts`).Scan(&attemptCount)
	_ = s.db.QueryRow(`SELECT count(*) FROM usage_summary`).Scan(&summaryCount)
	// 停留在 started 的尝试等待终态回填；长期不降说明有尝试丢失，需要人工核对。
	_ = s.db.QueryRow(`SELECT count(*) FROM attempts WHERE phase='started'`).Scan(&startedCount)
	return map[string]any{
		"oldest_attempt_period": oldestAttempt,
		"oldest_summary_period": oldestSummary,
		"attempt_rows":          attemptCount,
		"summary_rows":          summaryCount,
		"started_attempts":      startedCount,
		"current_month":         time.Now().In(s.location).Format("2006-01"),
	}
}

// handleRetention 是管理员保留/归档入口。
func (s *Server) handleRetention(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if u.Role != "admin" {
		fail(w, 403, "只有平台管理员可以管理保留策略")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.retentionStatus())
	case http.MethodPost:
		var in struct {
			ArchiveBefore string `json:"archive_before_period"`
		}
		if err := decode(w, r, &in); err != nil {
			fail(w, 400, err.Error())
			return
		}
		cutoff, err := time.Parse("2006-01", in.ArchiveBefore)
		if err != nil {
			fail(w, 400, "archive_before_period 必须是 YYYY-MM")
			return
		}
		// 只允许归档完整历史月份：不能归档当前月或未来月。
		current := time.Now().In(s.location).Format("2006-01")
		if !cutoff.Before(time.Now().In(s.location)) || in.ArchiveBefore >= current {
			fail(w, 400, "只能归档早于当前自然月的完整月份")
			return
		}
		deleted, err := s.archiveAttemptsBefore(cutoff)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"archived": true, "deleted_attempts": deleted, "status": s.retentionStatus()})
	default:
		fail(w, http.StatusMethodNotAllowed, "use GET/POST")
	}
}

// toInt64 把 SQLite 驱动返回的聚合数值统一为 int64。
func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}
