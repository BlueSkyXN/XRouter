package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

func usageMonths(q url.Values, location *time.Location) (string, string, error) {
	from, to, month := q.Get("from_month"), q.Get("to_month"), q.Get("month")
	if month != "" && (from != "" || to != "") {
		return "", "", fmt.Errorf("month 不能与 from_month/to_month 混用")
	}
	if from == "" && to == "" {
		if month == "" {
			month = time.Now().In(location).Format("2006-01")
		}
		from, to = month, month
	}
	a, e1 := time.Parse("2006-01", from)
	b, e2 := time.Parse("2006-01", to)
	if e1 != nil || e2 != nil || a.Year() < 1 || b.Before(a) || !b.Before(a.AddDate(1, 0, 0)) {
		return "", "", fmt.Errorf("使用 YYYY-MM 月份；范围必须完整、顺序正确且不超过 12 个自然月")
	}
	return from, to, nil
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	allowed := map[string]bool{"month": true, "from_month": true, "to_month": true, "before": true, "limit": true, "app_id": true, "team_id": true, "project_id": true, "request_id": true, "service_id": true}
	for key, values := range q {
		if !allowed[key] || len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 256 {
			fail(w, 400, "不支持、重复或无效的用量查询参数")
			return
		}
	}
	from, to, err := usageMonths(q, s.location)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			fail(w, 400, "limit 必须为 1..200")
			return
		}
	}
	var before int64
	if raw := q.Get("before"); raw != "" {
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before < 1 {
			fail(w, 400, "before 必须为正整数游标")
			return
		}
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "用量快照不可用")
		return
	}
	defer tx.Rollback()
	u, err := sessionUser(tx, r)
	if err != nil {
		fail(w, 401, "登录已失效")
		return
	}
	condition := "x.period>=? AND x.period<=?"
	args := []any{from, to}
	if u.Role != "admin" {
		condition += " AND EXISTS(SELECT 1 FROM memberships m WHERE m.team_id=p.team_id AND m.user_id=?)"
		args = append(args, u.ID)
		if u.Role == "member" {
			condition += " AND a.owner_id=?"
			args = append(args, u.ID)
		}
	}
	if app := q.Get("app_id"); app != "" && !appAccess(tx, u, app) {
		fail(w, 403, "没有应用权限")
		return
	}
	for _, field := range []struct{ key, column string }{{"app_id", "x.app_id"}, {"team_id", "p.team_id"}, {"project_id", "p.id"}, {"service_id", "x.service_id"}, {"request_id", "x.request_id"}} {
		if value := q.Get(field.key); value != "" {
			condition += " AND " + field.column + "=?"
			args = append(args, value)
		}
	}
	base := " FROM attempts x LEFT JOIN apps a ON a.id=x.app_id LEFT JOIN projects p ON p.id=a.project_id WHERE " + condition
	summary, err := queryMaps(tx, `SELECT count(*) AS attempts,
COALESCE(SUM(CASE WHEN x.usage_state='known' AND x.total_tokens>=0 THEN x.total_tokens ELSE 0 END),0) AS known_tokens,
COALESCE(SUM(CASE WHEN x.usage_state='estimated' AND x.total_tokens>=0 THEN x.total_tokens ELSE 0 END),0) AS estimated_tokens,
COALESCE(SUM(CASE WHEN x.usage_state='estimated' AND x.total_tokens>=0 THEN 1 ELSE 0 END),0) AS estimated_attempts,
COALESCE(SUM(CASE WHEN x.usage_state NOT IN ('known','estimated') OR x.total_tokens IS NULL OR x.total_tokens<0 THEN 1 ELSE 0 END),0) AS unknown_attempts,
COALESCE(SUM(CASE WHEN x.phase='started' THEN 1 ELSE 0 END),0) AS pending_attempts`+base, args...)
	if err != nil {
		fail(w, 500, "用量汇总不可用，不能当作零")
		return
	}
	// 明细已归档的月份从 usage_summary 并入汇总：删除明细不改变账面。
	// request_id 过滤无法作用于聚合行，此时不并聚合（明细查询本身会返回空）。
	archivedPeriods := []string{}
	if q.Get("request_id") == "" {
		archCondition := "us.period>=? AND us.period<=?"
		archArgs := []any{from, to}
		if u.Role != "admin" {
			archCondition += " AND EXISTS(SELECT 1 FROM memberships m WHERE m.team_id=us.team_id AND m.user_id=?)"
			archArgs = append(archArgs, u.ID)
			if u.Role == "member" {
				archCondition += " AND EXISTS(SELECT 1 FROM apps a3 WHERE a3.id=us.app_id AND a3.owner_id=?)"
				archArgs = append(archArgs, u.ID)
			}
		}
		if app := q.Get("app_id"); app != "" {
			archCondition += " AND us.app_id=?"
			archArgs = append(archArgs, app)
		}
		if team := q.Get("team_id"); team != "" {
			archCondition += " AND us.team_id=?"
			archArgs = append(archArgs, team)
		}
		if project := q.Get("project_id"); project != "" {
			// app 归属唯一 project：用 app→project 精确匹配，不能退化为 team 口径。
			archCondition += " AND EXISTS(SELECT 1 FROM apps a4 WHERE a4.id=us.app_id AND a4.project_id=?)"
			archArgs = append(archArgs, project)
		}
		if service := q.Get("service_id"); service != "" {
			archCondition += " AND us.service_id=?"
			archArgs = append(archArgs, service)
		}
		archived, err := queryMaps(tx, `SELECT us.period,
COALESCE(SUM(us.attempts),0) AS attempts,
COALESCE(SUM(us.known_tokens),0) AS known_tokens,
COALESCE(SUM(us.estimated_tokens),0) AS estimated_tokens,
COALESCE(SUM(us.estimated_attempts),0) AS estimated_attempts,
COALESCE(SUM(us.unknown_attempts),0) AS unknown_attempts
FROM usage_summary us WHERE `+archCondition+" GROUP BY us.period ORDER BY us.period", archArgs...)
		if err != nil {
			fail(w, 500, "已归档用量汇总不可用，不能当作零")
			return
		}
		if len(archived) > 0 && len(summary) > 0 {
			addInt := func(key string) {
				total := toInt64(summary[0][key])
				for _, row := range archived {
					total += toInt64(row[key])
				}
				summary[0][key] = total
			}
			for _, key := range []string{"attempts", "known_tokens", "estimated_tokens", "estimated_attempts", "unknown_attempts"} {
				addInt(key)
			}
			for _, row := range archived {
				if period, ok := row["period"].(string); ok {
					archivedPeriods = append(archivedPeriods, period)
				}
			}
		}
	}
	if before > 0 {
		base += " AND x.id<?"
		args = append(args, before)
	}
	args = append(args, limit+1)
	records, err := queryMaps(tx, `SELECT x.id,x.producer_id,x.attempt_id,x.request_id,x.app_id,x.service_id,x.phase,
CASE WHEN x.usage_state IN ('known','estimated') AND x.total_tokens>=0 THEN x.total_tokens ELSE NULL END AS total_tokens,
x.usage_state,x.timestamp,x.period,x.record`+base+" ORDER BY x.id DESC LIMIT ?", args...)
	if err != nil {
		fail(w, 500, "明细读取失败")
		return
	}
	var next any
	if len(records) > limit {
		records = records[:limit]
		next = records[len(records)-1]["id"]
	}
	ingestion, err := queryMaps(tx, "SELECT producer_id,sequence AS committed_sequence,updated_at AS committed_at,last_event_at FROM cursors ORDER BY producer_id")
	if err != nil {
		fail(w, 500, "归集进度读取失败")
		return
	}
	asOf := now()
	if tx.Commit() != nil {
		fail(w, 500, "用量快照读取失败")
		return
	}
	s.mu.Lock()
	last, collectorError, observed, observedAt := s.lastSync, s.collectorError, s.observedJournal, s.observedAt
	s.mu.Unlock()
	progress := map[string]any{"last_successful_poll": last, "observed_at": observedAt}
	if u.Role == "admin" {
		progress["cursors"] = ingestion
		progress["observed_producer"] = observed.ProducerID
		progress["observed_sequence"] = observed.Last
		// 是最近状态快照下的缺口下界，不是当前 Core 实时队列长度。
		for _, row := range ingestion {
			if row["producer_id"] == observed.ProducerID && observed.Last != nil {
				progress["backlog_lower_bound"] = max(int64(0), *observed.Last-row["committed_sequence"].(int64))
			}
		}
	} else if collectorError != "" {
		collectorError = "调用记录归集异常，请联系平台管理员核对；未收到的用量不当作零"
	}
	writeJSON(w, 200, map[string]any{"summary": summary, "data": records, "next_cursor": next, "as_of": asOf,
		"from_month": from, "to_month": to, "period_basis": "attempt_started", "timezone": s.location.String(),
		"archived_periods": archivedPeriods,
		"ingestion":        progress, "last_sync": last, "collector_error": collectorError, "quota_mode": "known_token_soft"})
}
