package main

// evaluations.go 实现显式批量评测与版本对照（TASK-22 / U05）。
// 只记录显式提交的数据集、配置版本与结果；普通调用绝不自动积累内容。
// 版本对照通过 base_revision/target_revision 记录，不支持按请求任意回跑历史 revision。
import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

type evalSampleInput struct {
	Input    string `json:"input"`
	Expected string `json:"expected"`
}

func (s *Server) evaluations(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	switch r.Method {
	case http.MethodGet:
		path := r.PathValue("id")
		if path == "" {
			s.listEvals(w, r, u)
			return
		}
		s.getEval(w, r, u, path)
	case http.MethodPost:
		s.createEval(w, r, u)
	case http.MethodDelete:
		s.deleteEval(w, r, u, r.PathValue("id"))
	default:
		fail(w, http.StatusMethodNotAllowed, "use GET/POST/DELETE")
	}
}

// listEvals 列出调用者可见的评测：admin 全部，其他角色限本团队。
// 权限过滤必须在这条查询内完成：SQLite 连接池只有 1 个连接，
// 迭代 rows 期间再发嵌套查询会永久死锁。
func (s *Server) listEvals(w http.ResponseWriter, r *http.Request, u User) {
	query := `SELECT e.id, e.team_id, e.name, e.created_at,
		(SELECT count(*) FROM eval_samples s WHERE s.dataset_id=e.id) AS samples
		FROM eval_datasets e`
	args := []any{}
	if u.Role != "admin" {
		query += ` WHERE EXISTS(SELECT 1 FROM memberships m WHERE m.user_id=? AND m.team_id=e.team_id)`
		args = append(args, u.ID)
	}
	query += ` ORDER BY e.created_at DESC, e.id`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, teamID, name, createdAt string
		var samples int
		if err := rows.Scan(&id, &teamID, &name, &createdAt, &samples); err != nil {
			fail(w, 500, err.Error())
			return
		}
		out = append(out, map[string]any{"id": id, "team_id": teamID, "name": name, "samples": samples, "created_at": createdAt})
	}
	writeJSON(w, 200, map[string]any{"data": out})
}

func (s *Server) getEval(w http.ResponseWriter, r *http.Request, u User, id string) {
	var teamID, name, createdAt string
	if err := s.db.QueryRow(`SELECT team_id, name, created_at FROM eval_datasets WHERE id=?`, id).Scan(&teamID, &name, &createdAt); err != nil {
		fail(w, 404, "eval dataset not found")
		return
	}
	if u.Role != "admin" {
		if !s.teamAccess(u, teamID, false) {
			fail(w, 403, "dataset belongs to another team")
			return
		}
	}
	samples := []map[string]any{}
	rows, err := s.db.Query(`SELECT id, input, expected FROM eval_samples WHERE dataset_id=? ORDER BY id`, id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	for rows.Next() {
		var sid, input, expected string
		if err := rows.Scan(&sid, &input, &expected); err == nil {
			samples = append(samples, map[string]any{"id": sid, "input": input, "expected": expected})
		}
	}
	runs := []map[string]any{}
	runRows, err := s.db.Query(`SELECT id, service_id, base_revision, target_revision, status, created_at FROM eval_runs WHERE dataset_id=? ORDER BY created_at DESC`, id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer runRows.Close()
	for runRows.Next() {
		var rid, service, base, target, status, created string
		if err := runRows.Scan(&rid, &service, &base, &target, &status, &created); err == nil {
			runs = append(runs, map[string]any{"id": rid, "service_id": service, "base_revision": base, "target_revision": target, "status": status, "created_at": created})
		}
	}
	writeJSON(w, 200, map[string]any{"id": id, "team_id": teamID, "name": name, "created_at": createdAt, "samples": samples, "runs": runs})
}

// createEval 创建数据集（admin/team_admin）并幂等导入样本。
func (s *Server) createEval(w http.ResponseWriter, r *http.Request, u User) {
	if u.Role != "admin" && u.Role != "team_admin" {
		fail(w, 403, "only admins manage evaluation datasets")
		return
	}
	var in struct {
		ID      string            `json:"id"`
		TeamID  string            `json:"team_id"`
		Name    string            `json:"name"`
		Samples []evalSampleInput `json:"samples"`
	}
	if err := decode(w, r, &in); err != nil {
		return
	}
	if in.Name == "" || len(in.Samples) == 0 {
		fail(w, 400, "name and at least one sample are required")
		return
	}
	if u.Role != "admin" {
		if !s.teamAccess(u, in.TeamID, false) {
			fail(w, 403, "team_admin may only manage own team datasets")
			return
		}
	}
	if in.TeamID == "" {
		fail(w, 400, "team_id is required")
		return
	}
	id := in.ID
	if id == "" {
		id = randomToken("eval_")
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO eval_datasets(id,team_id,name,created_by,created_at) VALUES(?,?,?,?,?)`, id, in.TeamID, in.Name, u.ID, nowRFC3339()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	for i, sample := range in.Samples {
		if strings.TrimSpace(sample.Input) == "" {
			fail(w, 400, fmt.Sprintf("sample %d input is empty", i))
			return
		}
		if _, err := tx.Exec(`INSERT INTO eval_samples(id,dataset_id,input,expected) VALUES(?,?,?,?)`, randomToken("smp_"), id, sample.Input, sample.Expected); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"id": id, "team_id": in.TeamID, "name": in.Name, "samples": len(in.Samples)})
}

func (s *Server) deleteEval(w http.ResponseWriter, r *http.Request, u User, id string) {
	if u.Role != "admin" && u.Role != "team_admin" {
		fail(w, 403, "only admins manage evaluation datasets")
		return
	}
	var teamID string
	if err := s.db.QueryRow(`SELECT team_id FROM eval_datasets WHERE id=?`, id).Scan(&teamID); err != nil {
		fail(w, 404, "eval dataset not found")
		return
	}
	if u.Role != "admin" {
		if !s.teamAccess(u, teamID, false) {
			fail(w, 403, "dataset belongs to another team")
			return
		}
	}
	if _, err := s.db.Exec(`DELETE FROM eval_samples WHERE dataset_id=?`, id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if _, err := s.db.Exec(`DELETE FROM eval_datasets WHERE id=?`, id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.WriteHeader(204)
}

// createEvalRun 记录一次评测运行：必须引用已发布 target revision（当前 active 或历史记录值），
// 不允许借评测切换生产配置。
func (s *Server) createEvalRun(w http.ResponseWriter, r *http.Request, u User, datasetID string) {
	if u.Role != "admin" && u.Role != "team_admin" {
		fail(w, 403, "only admins manage evaluation runs")
		return
	}
	var in struct {
		ServiceID      string `json:"service_id"`
		TargetRevision string `json:"target_revision"`
		Algorithm      string `json:"algorithm"`
	}
	if err := decode(w, r, &in); err != nil {
		return
	}
	var teamID string
	if err := s.db.QueryRow(`SELECT team_id FROM eval_datasets WHERE id=?`, datasetID).Scan(&teamID); err != nil {
		fail(w, 404, "eval dataset not found")
		return
	}
	if u.Role != "admin" {
		if !s.teamAccess(u, teamID, false) {
			fail(w, 403, "dataset belongs to another team")
			return
		}
	}
	if in.ServiceID == "" || in.TargetRevision == "" {
		fail(w, 400, "service_id and target_revision are required")
		return
	}
	// 运行引用的服务必须真实存在；结果关联在结果录入时校验。
	var serviceKnown int
	if err := s.db.QueryRow(`SELECT count(*) FROM services WHERE id=?`, in.ServiceID).Scan(&serviceKnown); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if serviceKnown == 0 {
		fail(w, 400, "service_id does not exist")
		return
	}
	// target revision 必须是真实存在的历史发布；当前 active 版本由调用方读取后显式传入。
	var known int
	if err := s.db.QueryRow(`SELECT count(*) FROM releases WHERE revision=? AND status='active'`, in.TargetRevision).Scan(&known); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if known == 0 {
		fail(w, 400, "target_revision must reference an active release; evaluation cannot run arbitrary historical configs")
		return
	}
	var base string
	if err := s.db.QueryRow(`SELECT revision FROM releases WHERE status='active' ORDER BY created_at DESC LIMIT 1`).Scan(&base); err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, 500, err.Error())
		return
	}
	runID := randomToken("run_")
	if _, err := s.db.Exec(`INSERT INTO eval_runs(id,dataset_id,team_id,service_id,base_revision,target_revision,algorithm,status,created_by,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		runID, datasetID, teamID, in.ServiceID, base, in.TargetRevision, in.Algorithm, "running", u.ID, nowRFC3339()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"id": runID, "base_revision": base, "target_revision": in.TargetRevision, "status": "running"})
}

// evalRunResults 录入/查询结果。结果由显式评测执行者提交，必须关联真实存在的
// 样本（属于该运行的数据集）与已归集尝试 ID；同一 run 内每样本只允许一条结果。
func (s *Server) evalRunResults(w http.ResponseWriter, r *http.Request, u User, runID string) {
	var teamID, datasetID, runStatus string
	if err := s.db.QueryRow(`SELECT team_id, dataset_id, status FROM eval_runs WHERE id=?`, runID).Scan(&teamID, &datasetID, &runStatus); err != nil {
		fail(w, 404, "eval run not found")
		return
	}
	if u.Role != "admin" {
		if !s.teamAccess(u, teamID, false) {
			fail(w, 403, "run belongs to another team")
			return
		}
	}
	if r.Method == http.MethodPost {
		if u.Role != "admin" && u.Role != "team_admin" {
			fail(w, 403, "only admins record evaluation results")
			return
		}
		if runStatus != "running" {
			fail(w, 409, "eval run is finished; recorded results are immutable")
			return
		}
		var in struct {
			SampleID   string   `json:"sample_id"`
			AttemptIDs []string `json:"attempt_ids"`
			Output     string   `json:"output"`
			Verdict    string   `json:"verdict"`
			Error      string   `json:"error"`
		}
		if err := decode(w, r, &in); err != nil {
			return
		}
		if in.Verdict != "pending" && in.Verdict != "pass" && in.Verdict != "fail" && in.Verdict != "error" {
			fail(w, 400, "verdict must be pending/pass/fail/error")
			return
		}
		if in.SampleID == "" {
			fail(w, 400, "sample_id is required")
			return
		}
		var sampleKnown int
		if err := s.db.QueryRow(`SELECT count(*) FROM eval_samples WHERE id=? AND dataset_id=?`, in.SampleID, datasetID).Scan(&sampleKnown); err != nil {
			fail(w, 500, err.Error())
			return
		}
		if sampleKnown == 0 {
			fail(w, 400, "sample_id does not belong to this run's dataset")
			return
		}
		seenAttempt := map[string]bool{}
		placeholders := make([]string, 0, len(in.AttemptIDs))
		args := make([]any, 0, len(in.AttemptIDs))
		for i, id := range in.AttemptIDs {
			if id == "" || seenAttempt[id] {
				fail(w, 400, fmt.Sprintf("attempt_ids[%d] is empty or duplicated", i))
				return
			}
			seenAttempt[id] = true
			placeholders = append(placeholders, "?")
			args = append(args, id)
		}
		if len(args) > 0 {
			var known int
			query := `SELECT count(*) FROM attempts WHERE attempt_id IN (` + strings.Join(placeholders, ",") + `)`
			if err := s.db.QueryRow(query, args...).Scan(&known); err != nil {
				fail(w, 500, err.Error())
				return
			}
			if known != len(args) {
				fail(w, 400, "attempt_ids reference attempts never collected from Core")
				return
			}
		}
		attempts, _ := json.Marshal(in.AttemptIDs)
		if _, err := s.db.Exec(`INSERT INTO eval_results(id,run_id,sample_id,attempt_ids,output,verdict,error) VALUES(?,?,?,?,?,?,?)`,
			randomToken("res_"), runID, in.SampleID, string(attempts), in.Output, in.Verdict, in.Error); err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				fail(w, 409, "a result for this sample is already recorded; recorded results are immutable")
				return
			}
			fail(w, 500, err.Error())
			return
		}
		writeJSON(w, 201, map[string]bool{"ok": true})
		return
	}
	results := []map[string]any{}
	rows, err := s.db.Query(`SELECT sample_id, attempt_ids, output, verdict, error FROM eval_results WHERE run_id=? ORDER BY id`, runID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	for rows.Next() {
		var sample, attemptsRaw, output, verdict, failure string
		if err := rows.Scan(&sample, &attemptsRaw, &output, &verdict, &failure); err == nil {
			attempts := []string{}
			_ = json.Unmarshal([]byte(attemptsRaw), &attempts)
			results = append(results, map[string]any{"sample_id": sample, "attempt_ids": attempts, "output": output, "verdict": verdict, "error": failure})
		}
	}
	sort.Slice(results, func(i, j int) bool { return fmt.Sprint(results[i]["sample_id"]) < fmt.Sprint(results[j]["sample_id"]) })
	writeJSON(w, 200, map[string]any{"data": results})
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

// evalRunGet / evalRunPost 是 /api/eval_runs/{runid} 的入口。
func (s *Server) evalRunGet(w http.ResponseWriter, r *http.Request) {
	s.evalRunResults(w, r, currentUser(r), r.PathValue("runid"))
}

func (s *Server) evalRunPost(w http.ResponseWriter, r *http.Request) {
	s.evalRunResults(w, r, currentUser(r), r.PathValue("runid"))
}

// evalRunCreate 是 POST /api/evaluations/{id}/runs 的入口。
func (s *Server) evalRunCreate(w http.ResponseWriter, r *http.Request) {
	s.createEvalRun(w, r, currentUser(r), r.PathValue("id"))
}
