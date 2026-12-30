package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
)

// 与调用记录、归集游标同时提交。只为执行器预登记的请求保留最小证据，
// 在普通明细归档之后仍可对照。迟到的终态和旁路尝试也能关联到原样本。
func recordEvalAttempt(ctx context.Context, tx *sql.Tx, c callRecord) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO eval_attempts(result_id,producer_id,attempt_id,work_class,phase,usage_state,total_tokens)
		SELECT e.id,?,?,?,?,?,? FROM eval_results e JOIN eval_runs r ON e.run_id=r.id
		WHERE e.request_id<>'' AND e.request_id=? AND r.app_id=? AND r.service_id=? AND r.target_revision=?
		ON CONFLICT(result_id,producer_id,attempt_id) DO UPDATE SET
		phase=excluded.phase,usage_state=excluded.usage_state,total_tokens=excluded.total_tokens`,
		c.ProducerID, c.AttemptID, c.WorkClass, c.Phase, c.UsageState, c.TotalTokens,
		c.RequestID, c.AppID, c.ServiceID, c.RuntimeRevision)
	return err
}

// v8 允许删除后复用数据集 ID，旧运行没有代际标识。所有已登记的样本都必须属于
// 现有数据集。v8 的时间只精确到秒，同秒又没有结果的运行不能单凭 ID 认领。
// v9 新登记的运行有独立审计，且创建数据集时已禁止复用有历史的 ID。
const evalDatasetBinding = `COALESCE((SELECT CASE
	WHEN julianday(eval_runs.created_at) < julianday(d.created_at) THEN 'historical'
	WHEN EXISTS (SELECT 1 FROM eval_results x WHERE x.run_id=eval_runs.id AND NOT EXISTS (
		SELECT 1 FROM eval_samples s WHERE s.id=x.sample_id AND s.dataset_id=d.id)) THEN 'unverified'
	WHEN eval_runs.app_id<>'' OR julianday(eval_runs.created_at) > julianday(d.created_at)
		OR EXISTS (SELECT 1 FROM eval_results x WHERE x.run_id=eval_runs.id)
		OR EXISTS (SELECT 1 FROM audit a WHERE a.action='register_evaluation' AND a.object_id=eval_runs.id AND a.outcome='committed')
		THEN 'current'
	ELSE 'unverified' END
	FROM eval_datasets d WHERE d.id=eval_runs.dataset_id AND d.team_id=eval_runs.team_id), 'historical')`

const evalRunColumns = `id,dataset_id,team_id,service_id,app_id,base_revision,target_revision,algorithm,
	status,error,created_at,finished_at,CASE WHEN app_id='' THEN 'external' ELSE 'platform' END AS source,` +
	evalDatasetBinding + ` AS dataset_binding`

// 外部登记只有 attempt ID。要求可唯一定位同一请求，不能把跨团队、跨版本或
// 无法核实的历史明细展示为本次用量。登记的回答和判定由提交人提供。
func externalEvalAttempts(tx *sql.Tx, ids []string, team, service, revision string) ([]map[string]any, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	raw, _ := json.Marshal(ids)
	rows, err := queryMaps(tx, `SELECT x.producer_id,x.attempt_id,x.request_id,x.app_id,x.phase,x.usage_state,x.total_tokens,
		json_extract(x.record,'$.work_class') AS work_class
		FROM attempts x JOIN apps a ON a.id=x.app_id JOIN projects p ON p.id=a.project_id
		WHERE x.attempt_id IN (SELECT value FROM json_each(?)) AND p.team_id=? AND x.service_id=?
		AND CASE WHEN json_valid(x.record) THEN json_extract(x.record,'$.runtime_revision') END=?
		ORDER BY x.id`, string(raw), team, service, revision)
	if err != nil || len(rows) != len(ids) {
		return nil, err
	}
	seen := map[any]bool{}
	for _, row := range rows {
		if seen[row["attempt_id"]] || row["app_id"] != rows[0]["app_id"] || row["request_id"] != rows[0]["request_id"] || row["producer_id"] != rows[0]["producer_id"] {
			return nil, nil
		}
		seen[row["attempt_id"]] = true
	}
	return rows, nil
}

func (s *Server) evalRunGet(w http.ResponseWriter, r *http.Request) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法读取评测记录")
		return
	}
	defer tx.Rollback()
	u, err := sessionUser(tx, r)
	if err != nil {
		fail(w, 401, "登录已失效")
		return
	}
	id := r.PathValue("runid")
	runs, err := queryMaps(tx, "SELECT "+evalRunColumns+" FROM eval_runs WHERE id=?", id)
	if err != nil || len(runs) != 1 {
		fail(w, 404, "评测运行不存在")
		return
	}
	run := runs[0]
	team := run["team_id"].(string)
	if !teamAccess(tx, u, team, false) {
		fail(w, 403, "没有读取该评测的权限")
		return
	}
	app := run["app_id"].(string)
	visible := app == "" || appAccess(tx, u, app)
	if !visible {
		delete(run, "app_id")
	}
	results, err := queryMaps(tx, `SELECT id,sample_id,attempt_ids,request_id,output,outcome,verdict,error
		FROM eval_results WHERE run_id=? ORDER BY sample_id`, id)
	if err != nil {
		fail(w, 500, "无法读取评测结果")
		return
	}
	var known, estimated, unknown, pending, observed, estimatedCount int64
	// 旧的外部结果可能在不同样本引用了同一次尝试。运行汇总按归集主键去重。
	counted := make(map[[2]string]bool)
	// 一次读取在同一个 SQLite 快照内完成。已关闭 rows 才查询明细。
	for _, result := range results {
		var attempts []map[string]any
		allowed := visible
		if app != "" && visible {
			attempts, err = queryMaps(tx, `SELECT producer_id,attempt_id,work_class,phase,usage_state,total_tokens
				FROM eval_attempts WHERE result_id=? ORDER BY rowid`, result["id"])
		} else if app == "" {
			var ids []string
			if json.Unmarshal([]byte(result["attempt_ids"].(string)), &ids) == nil {
				attempts, err = externalEvalAttempts(tx, ids, team, run["service_id"].(string), run["target_revision"].(string))
			}
			if len(attempts) > 0 {
				allowed = appAccess(tx, u, attempts[0]["app_id"].(string))
				result["request_id"] = attempts[0]["request_id"]
			}
		}
		if err != nil {
			fail(w, 500, "无法核对评测用量")
			return
		}
		delete(result, "id")
		result["attempt_ids"] = []string{}
		switch {
		case !allowed:
			delete(result, "request_id")
			result["evidence"] = "restricted"
		case len(attempts) == 0:
			result["evidence"] = "unavailable"
		default:
			ids := make([]string, 0, len(attempts))
			for _, a := range attempts {
				ids = append(ids, a["attempt_id"].(string))
				key := [2]string{a["producer_id"].(string), a["attempt_id"].(string)}
				if counted[key] {
					continue
				}
				counted[key] = true
				observed++
				if a["phase"] == "started" {
					pending++
				}
				total, ok := a["total_tokens"].(int64)
				switch {
				case ok && total >= 0 && a["usage_state"] == "known":
					known += total
				case ok && total >= 0 && a["usage_state"] == "estimated":
					estimatedCount++
					estimated += total
				default:
					unknown++
					a["total_tokens"] = nil
				}
			}
			result["attempt_ids"], result["attempts"], result["evidence"] = ids, attempts, "observed"
		}
	}
	asOf := now()
	if tx.Commit() != nil {
		fail(w, 500, "无法读取评测快照")
		return
	}
	out := map[string]any{"data": results, "run": run, "as_of": asOf}
	if observed > 0 {
		out["usage"] = map[string]any{"attempts": observed, "known_tokens": known, "estimated_attempts": estimatedCount,
			"estimated_tokens": estimated, "unknown_attempts": unknown, "pending_attempts": pending}
	}
	writeJSON(w, 200, out)
}
