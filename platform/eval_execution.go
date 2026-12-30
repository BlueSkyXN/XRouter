package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// 批次与提交请求同寿命。先持久化运行，再逐样本记录派发意图，
// 取消、断线或崩溃后只核对已收集的证据，不重新发起推理。
const maxEvalSamples = 100
const maxEvalOutput = 64 << 10

var evalExecutionID = regexp.MustCompile(`^exec_[A-Za-z0-9_-]{43}$`)

type evalService struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Algorithm string `json:"algorithm"`
	MaxCalls  int    `json:"max_calls"`
	route     string
}

type evalPlan struct {
	ID            string        `json:"run_id"`
	App           string        `json:"app_id"`
	Revision      string        `json:"target_revision"`
	Snapshot      string        `json:"snapshot"`
	SampleCount   int           `json:"sample_count"`
	Services      []evalService `json:"services"`
	dataset, team string
	samples       []map[string]any
}

type evalConfirmation struct {
	ID       string `json:"run_id"`
	App      string `json:"app_id"`
	Service  string `json:"service_id"`
	Revision string `json:"target_revision"`
	Snapshot string `json:"snapshot"`
	Confirm  bool   `json:"confirm"`
}

// 在同一事务内重新读取管理会话、应用 Key、各层启用状态及服务授权。
// 即使是平台管理员，Key 所属团队也必须与评测材料一致。
func evalAccess(tx *sql.Tx, r *http.Request, team string) (applicationKey, map[string]Service, bool) {
	u, err := sessionUser(tx, r)
	if err != nil || !teamAccess(tx, u, team, true) {
		return applicationKey{}, nil, false
	}
	key, err := authenticateApplicationKey(tx, r)
	if err != nil || key.TeamID != team {
		return applicationKey{}, nil, false
	}
	allowed, err := authorizedServices(r.Context(), tx, key.AppID)
	if err != nil {
		return applicationKey{}, nil, false
	}
	for id := range allowed {
		if !keyAllows(key, id) {
			delete(allowed, id)
		}
	}
	return key, allowed, true
}

func (s *Server) evalRevision(ctx context.Context, revision string) bool {
	s.mu.Lock()
	active := s.activeRevision
	s.mu.Unlock()
	if active == "" || active != revision {
		return false
	}
	var published int
	if s.db.QueryRowContext(ctx, "SELECT 1 FROM releases WHERE revision=? AND status='active' LIMIT 1", revision).Scan(&published) != nil {
		return false
	}
	status, code, err := s.core(ctx, "GET", "/admin/v1/runtime/status", nil)
	return err == nil && code == 200 && status["revision_id"] == revision
}

// 只向调用者返回可用服务和版本，不下发管理资源或完整 manifest。
func (s *Server) prepareEval(w http.ResponseWriter, r *http.Request) *evalPlan {
	p := &evalPlan{dataset: r.PathValue("id"), Services: []evalService{}}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法读取评测数据集")
		return nil
	}
	defer tx.Rollback()
	if err = tx.QueryRow("SELECT team_id FROM eval_datasets WHERE id=?", p.dataset).Scan(&p.team); err != nil {
		fail(w, 404, "评测数据集不存在")
		return nil
	}
	key, allowed, ok := evalAccess(tx, r, p.team)
	if !ok || len(allowed) == 0 {
		fail(w, 403, "需要本团队的评测管理权限和已获服务授权的应用 Key")
		return nil
	}
	p.App = key.AppID
	p.samples, err = queryMaps(tx, "SELECT id,input FROM eval_samples WHERE dataset_id=? ORDER BY rowid LIMIT ?", p.dataset, maxEvalSamples+1)
	if err != nil || tx.Commit() != nil {
		fail(w, 500, "无法读取评测样本")
		return nil
	}
	p.SampleCount = len(p.samples)
	if p.SampleCount == 0 || p.SampleCount > maxEvalSamples {
		fail(w, 400, fmt.Sprintf("一次可执行 1 至 %d 条样本，请拆分数据集", maxEvalSamples))
		return nil
	}
	// 样本没有编辑接口，重新创建数据集时每个样本都会获得新 ID。
	ids := make([]string, 0, p.SampleCount)
	for _, sample := range p.samples {
		ids = append(ids, sample["id"].(string))
	}
	p.Snapshot = digest(strings.Join(ids, ","))
	s.mu.Lock()
	p.Revision = s.activeRevision
	s.mu.Unlock()
	if !s.evalRevision(r.Context(), p.Revision) {
		fail(w, 409, "尚未核实当前生效的发布版本，请核对发布记录后重新预览")
		return nil
	}
	services, code, err := s.core(r.Context(), "GET", "/admin/v1/services", nil)
	if err != nil || code != 200 {
		fail(w, 502, "无法读取已发布的服务")
		return nil
	}
	rows, _ := services["services"].([]any)
	for _, raw := range rows {
		item, _ := raw.(map[string]any)
		id, _ := item["id"].(string)
		algorithm, _ := item["capability"].(string)
		maxCalls, _ := item["max_calls"].(json.Number)
		limit, err := maxCalls.Int64()
		svc, exists := allowed[id]
		if !exists || item["route"] != svc.Route || item["publishable"] != true || algorithm == "" || err != nil || limit <= 0 || limit > 1024 {
			continue
		}
		p.Services = append(p.Services, evalService{id, svc.Name, algorithm, int(limit), svc.Route})
	}
	if len(p.Services) == 0 {
		fail(w, 409, "应用 Key 授权范围内没有与当前发布版本一致的服务")
		return nil
	}
	// capability 是服务契约。auto 与 mov 还要记录该 Route 实际采用的算法或 Flow 版本。
	if !s.evalAlgorithms(r.Context(), p.Services) {
		fail(w, 502, "无法核实已发布服务的算法版本")
		return nil
	}
	if !s.evalRevision(r.Context(), p.Revision) {
		fail(w, 409, "运行版本已变化，请重新预览")
		return nil
	}
	sort.Slice(p.Services, func(i, j int) bool { return p.Services[i].ID < p.Services[j].ID })
	return p
}

func (s *Server) evalAlgorithms(ctx context.Context, services []evalService) bool {
	var routes map[string]map[string]any
	for i, service := range services {
		field := ""
		switch service.Algorithm {
		case "auto_v1":
			field = "algorithm"
		case "mov_v2":
			field = "flow"
		default:
			continue
		}
		if routes == nil {
			out, code, err := s.core(ctx, "GET", "/admin/v1/routes", nil)
			if err != nil || code != 200 {
				return false
			}
			routes = map[string]map[string]any{}
			rows, _ := out["routes"].([]any)
			for _, raw := range rows {
				row, _ := raw.(map[string]any)
				id, _ := row["id"].(string)
				routes[id] = row
			}
		}
		version, _ := routes[service.route][field].(string)
		if version == "" {
			return false
		}
		services[i].Algorithm += " / " + version
	}
	return true
}

func (s *Server) evalPreview(w http.ResponseWriter, r *http.Request) {
	if decode(w, r, &struct{}{}) != nil {
		fail(w, 400, "请提交空的 JSON 对象")
		return
	}
	if p := s.prepareEval(w, r); p != nil {
		p.ID = randomToken("exec_")
		writeJSON(w, 200, p)
	}
}

func (s *Server) evalExecute(w http.ResponseWriter, r *http.Request) {
	var in evalConfirmation
	if decode(w, r, &in) != nil || !in.Confirm || !evalExecutionID.MatchString(in.ID) ||
		in.App == "" || in.Service == "" || in.Revision == "" || in.Snapshot == "" {
		fail(w, 400, "请先核对应用、服务、样本和版本，并确认本批次可能产生用量")
		return
	}
	p := s.prepareEval(w, r)
	if p == nil {
		return
	}
	var svc evalService
	for _, service := range p.Services {
		if service.ID == in.Service {
			svc = service
		}
	}
	if svc.ID == "" || in.App != p.App || in.Revision != p.Revision || in.Snapshot != p.Snapshot {
		fail(w, 409, "样本、应用、授权或版本已变化，请重新预览")
		return
	}
	p.ID = in.ID
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	k, allowed, ok := evalAccess(tx, r, p.team)
	if !ok || k.AppID != p.App || allowed[svc.ID].Route != svc.route {
		fail(w, 403, "评测权限或服务授权已变化")
		return
	}
	// 同一确认标识只插入一次。拒绝再次使用，不能在请求结果未知时重放。
	res, err := tx.Exec(`INSERT INTO eval_runs(id,dataset_id,team_id,app_id,service_id,base_revision,target_revision,algorithm,status,created_by,created_at)
		SELECT ?,?,?,?,?,?,?,?,'running',?,? FROM eval_datasets d
		WHERE d.id=? AND d.team_id=? AND EXISTS(SELECT 1 FROM eval_samples WHERE id=? AND dataset_id=d.id)
		ON CONFLICT(id) DO NOTHING`,
		p.ID, p.dataset, p.team, p.App, svc.ID, p.Revision, p.Revision, svc.Algorithm, currentUser(r).ID, now(),
		p.dataset, p.team, p.samples[0]["id"])
	if err != nil {
		fail(w, 500, "无法登记评测运行")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		fail(w, 409, "该运行已登记或数据集已变化，请刷新运行记录，勿重复提交")
		return
	}
	if !commitMutation(w, tx, currentUser(r), "execute_evaluation", p.ID, AuditDetails{TeamID: p.team, AppID: p.App, ServiceID: svc.ID}) {
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s.evalCancels.Store(p.ID, cancel)
	defer s.evalCancels.Delete(p.ID)
	status, reason := "completed", ""
	for _, sample := range p.samples {
		if reason = s.evalOne(r.WithContext(ctx), p, svc, sample); reason != "" {
			status = "failed"
			break
		}
	}
	if ctx.Err() != nil {
		status, reason = "canceled", "已取消运行，已提交的请求可能产生用量"
	}
	if err = s.finishEval(p.ID, status, reason); err != nil {
		fail(w, 500, "评测结果待核对，请刷新运行记录，勿重复提交")
		return
	}
	var savedStatus, savedReason string
	if err = s.db.QueryRow("SELECT status,error FROM eval_runs WHERE id=?", p.ID).Scan(&savedStatus, &savedReason); err != nil {
		fail(w, 500, "评测结果待核对，请刷新运行记录")
		return
	}
	writeJSON(w, 201, map[string]any{"id": p.ID, "status": savedStatus, "error": savedReason})
}

func (s *Server) evalOne(r *http.Request, p *evalPlan, svc evalService, sample map[string]any) string {
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.RequestTimeout)
	defer cancel()
	if !s.evalRevision(ctx, p.Revision) {
		return "无法确认原运行版本，已停止派发"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "无法核对评测状态"
	}
	defer tx.Rollback()
	key, allowed, ok := evalAccess(tx, r.WithContext(ctx), p.team)
	if !ok || key.AppID != p.App || allowed[svc.ID].Route != svc.route {
		return "管理会话、应用 Key 或服务授权已失效"
	}
	requestID := randomToken("req_")
	res, err := tx.Exec(`INSERT INTO eval_results(id,run_id,sample_id,request_id,verdict,outcome)
		SELECT ?,id,?,?,'pending','running' FROM eval_runs WHERE id=? AND status='running'`,
		randomToken("res_"), sample["id"], requestID, p.ID)
	if err != nil {
		return "无法登记样本，已停止派发"
	}
	if n, _ := res.RowsAffected(); n != 1 || tx.Commit() != nil {
		return "运行已结束或样本登记失败"
	}
	if err = s.acquire(ctx, key); err != nil {
		return "并发、软配额或用量检查未通过，已停止派发"
	}
	defer s.release(key)
	payload, _ := json.Marshal(map[string]any{"model": svc.route, "messages": []map[string]any{{"role": "user", "content": sample["input"]}}, "stream": false})
	call := managedCall{requestID, key.AppID, svc.ID, p.Revision, "/v1/chat/completions"}
	req, err := s.managedRequest(ctx, call, payload)
	if err != nil {
		return "无法创建评测请求"
	}
	response, err := s.streamClient.Do(req)
	if err != nil {
		return "未收到确定响应，已停止派发，请核对尝试记录"
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Sprintf("Core 返回 HTTP %d，已停止派发", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
	var chat struct {
		Choices []struct {
			Message struct {
				Role         json.RawMessage   `json:"role"`
				Content      string            `json:"content"`
				Refusal      string            `json:"refusal"`
				Tools        []json.RawMessage `json:"tool_calls"`
				FunctionCall *json.RawMessage  `json:"function_call"`
			} `json:"message"`
			Finish json.RawMessage `json:"finish_reason"`
		} `json:"choices"`
	}
	if err != nil || len(raw) > 4<<20 || json.Unmarshal(raw, &chat) != nil || len(chat.Choices) != 1 {
		return "响应不完整、格式错误或超过大小限制"
	}
	choice := chat.Choices[0]
	if !evalFieldMatches(choice.Message.Role, "assistant") || !evalFieldMatches(choice.Finish, "stop") ||
		choice.Message.Refusal != "" || len(choice.Message.Tools) > 0 || choice.Message.FunctionCall != nil ||
		strings.TrimSpace(choice.Message.Content) == "" || len(choice.Message.Content) > maxEvalOutput {
		return "未收到完整文本回答，或回答超过 64 KiB"
	}
	// 不读取响应中的 usage，不据参考文本自动判定正确。用量仅来自持久调用记录。
	res, err = s.db.Exec(`UPDATE eval_results SET output=?,outcome='answered' WHERE request_id=? AND outcome='running'`, choice.Message.Content, requestID)
	if err != nil {
		return "回答保存失败，请核对尝试记录"
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "运行已结束"
	}
	return ""
}

// 部分兼容服务省略文本回答的元数据。显式 null、空串或其他值不能当作省略。
func evalFieldMatches(raw json.RawMessage, want string) bool {
	var value string
	return raw == nil || (json.Unmarshal(raw, &value) == nil && value == want)
}

func (s *Server) finishEval(id, status, reason string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = endEval(tx, id, status, reason); err != nil {
		return err
	}
	return tx.Commit()
}

func endEval(tx *sql.Tx, id, status, reason string) error {
	res, err := tx.Exec("UPDATE eval_runs SET status=?,error=?,finished_at=? WHERE id=? AND status='running' AND app_id<>''", status, reason, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 0 && status != "completed" {
		_, err = tx.Exec("UPDATE eval_results SET outcome=?,verdict='error',error=? WHERE run_id=? AND outcome='running'", status, reason, id)
	}
	return err
}

func (s *Server) evalCancel(w http.ResponseWriter, r *http.Request) {
	if decode(w, r, &struct{}{}) != nil {
		fail(w, 400, "请提交空的 JSON 对象")
		return
	}
	id := r.PathValue("runid")
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var team, app, status string
	if err := tx.QueryRow("SELECT team_id,app_id,status FROM eval_runs WHERE id=?", id).Scan(&team, &app, &status); err != nil {
		fail(w, 404, "评测运行不存在")
		return
	}
	if !teamAccess(tx, currentUser(r), team, true) {
		fail(w, 403, "没有取消该评测的权限")
		return
	}
	if app == "" || status != "running" {
		fail(w, 409, "只能取消执行中的平台评测")
		return
	}
	if err := endEval(tx, id, "canceled", "已取消运行，已提交的请求可能产生用量"); err != nil {
		fail(w, 500, "无法保存取消状态")
		return
	}
	if !commitMutation(w, tx, currentUser(r), "cancel_evaluation", id, AuditDetails{TeamID: team, AppID: app}) {
		return
	}
	if fn, ok := s.evalCancels.Load(id); ok {
		fn.(context.CancelFunc)()
	}
	w.WriteHeader(204)
}

func interruptEvalRuns(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const reason = "平台重启，评测已中断，请核对已归集尝试"
	if _, err = tx.Exec(`UPDATE eval_results SET outcome='interrupted',verdict='error',error=?
		WHERE outcome='running' AND request_id<>''`, reason); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE eval_runs SET status='failed',error=?,finished_at=? WHERE app_id<>'' AND status='running'`, reason, now()); err != nil {
		return err
	}
	return tx.Commit()
}
