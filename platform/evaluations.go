package main

// evaluations.go 实现显式批量评测与版本对照（TASK-22 / U05）。
// 只记录显式提交的数据集、配置版本与结果；普通调用绝不自动积累内容。
// 版本对照通过 base_revision/target_revision 记录，不支持按请求任意回跑历史 revision。
import (
	"encoding/json"
	"fmt"
	"net/http"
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
		s.getEval(w, r, path)
	case http.MethodPost:
		s.createEval(w, r)
	case http.MethodDelete:
		s.deleteEval(w, r, r.PathValue("id"))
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
	out, err := queryMaps(s.db, query, args...)
	if err != nil {
		fail(w, 500, "无法读取评测数据集列表")
		return
	}
	writeJSON(w, 200, map[string]any{"data": out})
}

func (s *Server) getEval(w http.ResponseWriter, r *http.Request, id string) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法读取评测数据集")
		return
	}
	defer tx.Rollback()
	var teamID, name, createdAt string
	if err := tx.QueryRow("SELECT team_id,name,created_at FROM eval_datasets WHERE id=?", id).Scan(&teamID, &name, &createdAt); err != nil {
		fail(w, 404, "评测数据集不存在")
		return
	}
	u, err := sessionUser(tx, r)
	if err != nil || !teamAccess(tx, u, teamID, false) {
		fail(w, 403, "没有读取该数据集的权限")
		return
	}
	samples, err := queryMaps(tx, "SELECT id,input,expected FROM eval_samples WHERE dataset_id=? ORDER BY rowid", id)
	if err != nil {
		fail(w, 500, "无法读取评测样本")
		return
	}
	runs, err := queryMaps(tx, "SELECT "+evalRunColumns+" FROM eval_runs WHERE dataset_id=? AND team_id=? ORDER BY rowid DESC", id, teamID)
	if err != nil {
		fail(w, 500, "无法读取评测运行")
		return
	}
	current, historical := []map[string]any{}, []map[string]any{}
	for _, run := range runs {
		if app := run["app_id"].(string); app != "" && u.Role == "member" && !appAccess(tx, u, app) {
			delete(run, "app_id")
		}
		if run["dataset_binding"] == "current" {
			current = append(current, run)
		} else {
			historical = append(historical, run)
		}
	}
	if tx.Commit() != nil {
		fail(w, 500, "无法读取评测快照")
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "team_id": teamID, "name": name, "created_at": createdAt, "samples": samples, "runs": current, "historical_runs": historical})
}

func (s *Server) createEval(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string            `json:"id"`
		TeamID  string            `json:"team_id"`
		Name    string            `json:"name"`
		Samples []evalSampleInput `json:"samples"`
	}
	if decode(w, r, &in) != nil || strings.TrimSpace(in.Name) == "" || in.TeamID == "" || len(in.Samples) == 0 {
		fail(w, 400, "请填写团队、数据集名称和至少一条样本")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	u := currentUser(r)
	if !teamAccess(tx, u, in.TeamID, true) {
		fail(w, 403, "需要本团队的评测管理权限")
		return
	}
	var n int
	if tx.QueryRow("SELECT 1 FROM teams WHERE id=?", in.TeamID).Scan(&n) != nil {
		fail(w, 400, "团队不存在")
		return
	}
	id := in.ID
	if id == "" {
		id = randomToken("eval_")
	}
	// 历史运行保留在原团队。禁止用删除后的 ID 重建数据集并挂接旧结果。
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM eval_runs WHERE dataset_id=? UNION ALL SELECT 1 FROM eval_datasets WHERE id=?)", id, id).Scan(&n); err != nil || n != 0 {
		fail(w, 409, "数据集 ID 已使用，请更换 ID")
		return
	}
	if _, err := tx.Exec("INSERT INTO eval_datasets(id,team_id,name,created_by,created_at) VALUES(?,?,?,?,?)", id, in.TeamID, in.Name, u.ID, now()); err != nil {
		fail(w, 500, "无法保存评测数据集")
		return
	}
	for i, sample := range in.Samples {
		if strings.TrimSpace(sample.Input) == "" {
			fail(w, 400, fmt.Sprintf("第 %d 条样本缺少输入", i+1))
			return
		}
		if _, err := tx.Exec("INSERT INTO eval_samples(id,dataset_id,input,expected) VALUES(?,?,?,?)", randomToken("smp_"), id, sample.Input, sample.Expected); err != nil {
			fail(w, 500, "无法保存评测样本")
			return
		}
	}
	if !commitMutation(w, tx, u, "create_evaluation", id, AuditDetails{TeamID: in.TeamID}) {
		return
	}
	writeJSON(w, 201, map[string]any{"id": id, "team_id": in.TeamID, "name": in.Name, "samples": len(in.Samples)})
}

func (s *Server) deleteEval(w http.ResponseWriter, r *http.Request, id string) {
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	u := currentUser(r)
	var team string
	if err := tx.QueryRow("SELECT team_id FROM eval_datasets WHERE id=?", id).Scan(&team); err != nil {
		fail(w, 404, "评测数据集不存在")
		return
	}
	if !teamAccess(tx, u, team, true) {
		fail(w, 403, "没有删除该数据集的权限")
		return
	}
	var running int
	if err := tx.QueryRow("SELECT count(*) FROM eval_runs WHERE dataset_id=? AND app_id<>'' AND status='running'", id).Scan(&running); err != nil || running != 0 {
		fail(w, 409, "请先结束正在执行的评测")
		return
	}
	if _, err := tx.Exec("DELETE FROM eval_samples WHERE dataset_id=?", id); err != nil {
		fail(w, 500, "无法删除评测样本")
		return
	}
	if _, err := tx.Exec("DELETE FROM eval_datasets WHERE id=?", id); err != nil {
		fail(w, 500, "无法删除评测数据集")
		return
	}
	if commitMutation(w, tx, u, "delete_evaluation", id, AuditDetails{TeamID: team}) {
		w.WriteHeader(204)
	}
}

// 保留原有外部登记入口。它不会启动执行器，也不能指定应用或内部请求标识。
func (s *Server) evalRunCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ServiceID      string `json:"service_id"`
		TargetRevision string `json:"target_revision"`
		Algorithm      string `json:"algorithm"`
	}
	if decode(w, r, &in) != nil || in.ServiceID == "" || in.TargetRevision == "" {
		fail(w, 400, "请指定服务和目标版本")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	u := currentUser(r)
	datasetID := r.PathValue("id")
	var team, base string
	if err := tx.QueryRow("SELECT team_id FROM eval_datasets WHERE id=?", datasetID).Scan(&team); err != nil {
		fail(w, 404, "评测数据集不存在")
		return
	}
	if !teamAccess(tx, u, team, true) {
		fail(w, 403, "需要本团队的评测管理权限")
		return
	}
	if err := tx.QueryRow(`SELECT revision FROM releases WHERE status='active' AND revision=?
		AND EXISTS(SELECT 1 FROM services WHERE id=?) LIMIT 1`, in.TargetRevision, in.ServiceID).Scan(&base); err != nil {
		fail(w, 400, "请指定已存在的服务和已生效的版本")
		return
	}
	id := randomToken("run_")
	if _, err := tx.Exec(`INSERT INTO eval_runs(id,dataset_id,team_id,service_id,base_revision,target_revision,algorithm,status,created_by,created_at)
		VALUES(?,?,?,?,?,?,?,'running',?,?)`, id, datasetID, team, in.ServiceID, base, in.TargetRevision, in.Algorithm, u.ID, now()); err != nil {
		fail(w, 500, "无法登记评测运行")
		return
	}
	if commitMutation(w, tx, u, "register_evaluation", id, AuditDetails{TeamID: team, ServiceID: in.ServiceID}) {
		writeJSON(w, 201, map[string]any{"id": id, "base_revision": base, "target_revision": in.TargetRevision, "status": "running", "source": "external"})
	}
}

func (s *Server) evalRunPost(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SampleID   string   `json:"sample_id"`
		AttemptIDs []string `json:"attempt_ids"`
		Output     string   `json:"output"`
		Verdict    string   `json:"verdict"`
		Error      string   `json:"error"`
	}
	if decode(w, r, &in) != nil {
		fail(w, 400, "评测结果格式错误")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	u := currentUser(r)
	runID := r.PathValue("runid")
	var team, dataset, status, app, service, revision, binding string
	if err := tx.QueryRow("SELECT team_id,dataset_id,status,app_id,service_id,target_revision,"+evalDatasetBinding+" FROM eval_runs WHERE id=?", runID).Scan(&team, &dataset, &status, &app, &service, &revision, &binding); err != nil {
		fail(w, 404, "评测运行不存在")
		return
	}
	if !teamAccess(tx, u, team, true) {
		fail(w, 403, "没有登记评测结果的权限")
		return
	}
	if app != "" || status != "running" {
		fail(w, 409, "只能向未结束的外部登记运行提交结果")
		return
	}
	if binding != "current" {
		fail(w, 409, "无法确认该运行属于当前数据集，请单独查看历史记录")
		return
	}
	if in.Verdict != "pending" && in.Verdict != "pass" && in.Verdict != "fail" && in.Verdict != "error" {
		fail(w, 400, "判定须为 pending、pass、fail 或 error")
		return
	}
	var found int
	if tx.QueryRow("SELECT 1 FROM eval_samples WHERE id=? AND dataset_id=?", in.SampleID, dataset).Scan(&found) != nil {
		fail(w, 400, "样本不属于此数据集")
		return
	}
	if len(in.AttemptIDs) > 0 {
		attempts, err := externalEvalAttempts(tx, in.AttemptIDs, team, service, revision)
		if err != nil || len(attempts) == 0 {
			fail(w, 400, "尝试须来自本团队同一应用、服务和版本的同一请求，且已经归集")
			return
		}
	}
	ids, _ := json.Marshal(in.AttemptIDs)
	if _, err := tx.Exec(`INSERT INTO eval_results(id,run_id,sample_id,attempt_ids,output,verdict,error) VALUES(?,?,?,?,?,?,?)`,
		randomToken("res_"), runID, in.SampleID, string(ids), in.Output, in.Verdict, in.Error); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			fail(w, 409, "该样本已登记，不能重复提交")
			return
		}
		fail(w, 500, "评测结果保存失败")
		return
	}
	if commitMutation(w, tx, u, "register_evaluation_result", runID, AuditDetails{TeamID: team, ServiceID: service}) {
		writeJSON(w, 201, map[string]bool{"ok": true})
	}
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }
