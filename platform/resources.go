package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

var resourceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:-]{0,127}$`)

type resourceInput struct {
	serviceBudgetInput
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Username    string   `json:"username"`
	Password    string   `json:"password"`
	Role        string   `json:"role"`
	TeamID      string   `json:"team_id"`
	ProjectID   string   `json:"project_id"`
	OwnerID     string   `json:"owner_id"`
	RouteID     string   `json:"route_id"`
	Targets     []string `json:"targets"`
	Quota       *int64   `json:"quota"`
	MaxInflight int      `json:"max_inflight"`
}

// PATCH 省略的字段不变，显式 0 清除该项的单独限制。
type serviceBudgetInput struct {
	MaxCalls             *int64 `json:"max_calls"`
	MaxParallel          *int64 `json:"max_parallel"`
	MaxProbeCalls        *int64 `json:"max_probe_calls"`
	MaxBackgroundCalls   *int64 `json:"max_background_calls"`
	DeadlineMS           *int64 `json:"deadline_ms"`
	MaxIntermediateBytes *int64 `json:"max_intermediate_bytes"`
	MaxRequestCostMilli  *int64 `json:"max_request_cost_milli"`
}

func (b serviceBudgetInput) columns() ([]string, []any) {
	var columns []string
	var values []any
	for _, field := range []struct {
		name  string
		value *int64
	}{
		{"max_calls", b.MaxCalls}, {"max_parallel", b.MaxParallel},
		{"max_probe_calls", b.MaxProbeCalls}, {"max_background_calls", b.MaxBackgroundCalls},
		{"deadline_ms", b.DeadlineMS}, {"max_intermediate_bytes", b.MaxIntermediateBytes},
		{"max_request_cost_milli", b.MaxRequestCostMilli},
	} {
		if field.value != nil {
			columns = append(columns, field.name)
			values = append(values, *field.value)
		}
	}
	return columns, values
}

func queryMaps(db sqlReader, q string, args ...any) ([]map[string]any, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(cols))
		ptr := make([]any, len(cols))
		for i := range values {
			ptr[i] = &values[i]
		}
		if err := rows.Scan(ptr...); err != nil {
			return nil, err
		}
		v := map[string]any{}
		for i, k := range cols {
			v[k] = values[i]
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Server) listResource(w http.ResponseWriter, r *http.Request, kind string) {
	u := currentUser(r)
	q := ""
	args := []any{}
	switch kind {
	case "users":
		if !requireAdmin(w, r) {
			return
		}
		q = "SELECT id,username,role,enabled FROM users"
	case "teams":
		q = "SELECT t.* FROM teams t"
		if u.Role != "admin" {
			q += " JOIN memberships m ON m.team_id=t.id WHERE m.user_id=?"
			args = append(args, u.ID)
		}
	case "projects":
		q = "SELECT p.* FROM projects p"
		if u.Role != "admin" {
			q += " JOIN memberships m ON m.team_id=p.team_id WHERE m.user_id=?"
			args = append(args, u.ID)
		}
	case "apps":
		q = "SELECT a.* FROM apps a JOIN projects p ON p.id=a.project_id"
		if u.Role != "admin" {
			q += " JOIN memberships m ON m.team_id=p.team_id WHERE m.user_id=?"
			args = append(args, u.ID)
			if u.Role == "member" {
				q += " AND a.owner_id=?"
				args = append(args, u.ID)
			}
		}
	case "services":
		q = "SELECT DISTINCT s.* FROM services s"
		if u.Role != "admin" {
			q += " JOIN team_services g ON g.service_id=s.id JOIN memberships m ON m.team_id=g.team_id WHERE m.user_id=? AND s.enabled=1"
			args = append(args, u.ID)
		}
	default:
		fail(w, 404, "资源不存在")
		return
	}
	q += " LIMIT 1000"
	data, err := queryMaps(s.db, q, args...)
	if err != nil {
		fail(w, 500, "读取资源失败")
		return
	}
	writeJSON(w, 200, map[string]any{"data": data})
}
func (s *Server) createResource(w http.ResponseWriter, r *http.Request, kind string) {
	var in resourceInput
	if decode(w, r, &in) != nil {
		fail(w, 400, "资源格式错误")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	u := currentUser(r)
	if in.ID == "" {
		in.ID = randomToken(kind + "_")
	}
	if !resourceID.MatchString(in.ID) || len(in.Name) > 200 || (in.Quota != nil && *in.Quota < 0) {
		fail(w, 400, "名称、标识或配额无效")
		return
	}
	if kind != "services" && in.serviceBudgetInput != (serviceBudgetInput{}) {
		fail(w, 400, "只有模型服务可设置请求预算")
		return
	}
	var err error
	switch kind {
	case "users":
		if !requireAdmin(w, r) {
			return
		}
		if in.Username == "" || len(in.Password) < 12 || len(in.Password) > 1024 || (in.Role != "admin" && in.Role != "team_admin" && in.Role != "member") {
			fail(w, 400, "用户名、角色或密码无效（至少 12 字符）")
			return
		}
		_, err = tx.Exec("INSERT INTO users(id,username,password_hash,role) VALUES(?,?,?,?)", in.ID, in.Username, passwordHash(in.Password), in.Role)
	case "teams":
		if !requireAdmin(w, r) {
			return
		}
		if in.MaxInflight == 0 {
			in.MaxInflight = 100
		}
		_, err = tx.Exec("INSERT INTO teams(id,name,quota,max_inflight) VALUES(?,?,?,?)", in.ID, in.Name, in.Quota, in.MaxInflight)
	case "projects":
		if !teamAccess(tx, u, in.TeamID, true) {
			fail(w, 403, "不能管理该团队")
			return
		}
		if in.MaxInflight == 0 {
			in.MaxInflight = 50
		}
		_, err = tx.Exec("INSERT INTO projects(id,team_id,name,quota,max_inflight) VALUES(?,?,?,?,?)", in.ID, in.TeamID, in.Name, in.Quota, in.MaxInflight)
	case "apps":
		var team string
		if tx.QueryRow("SELECT team_id FROM projects WHERE id=?", in.ProjectID).Scan(&team) != nil || !teamAccess(tx, u, team, true) {
			fail(w, 403, "不能管理该项目")
			return
		}
		if in.OwnerID == "" {
			in.OwnerID = u.ID
		}
		var n int
		if tx.QueryRow("SELECT count(*) FROM memberships m JOIN users u ON u.id=m.user_id WHERE m.user_id=? AND m.team_id=? AND u.enabled=1", in.OwnerID, team).Scan(&n) != nil || (n == 0 && in.OwnerID != u.ID) {
			fail(w, 400, "应用负责人必须属于团队")
			return
		}
		if in.MaxInflight == 0 {
			in.MaxInflight = 10
		}
		_, err = tx.Exec("INSERT INTO apps(id,project_id,owner_id,name,quota,max_inflight) VALUES(?,?,?,?,?,?)", in.ID, in.ProjectID, in.OwnerID, in.Name, in.Quota, in.MaxInflight)
	case "services":
		if !requireAdmin(w, r) {
			return
		}
		if in.RouteID == "" || len(in.Targets) == 0 {
			fail(w, 400, "服务必须绑定 Route 和允许的 Target")
			return
		}
		if in.MaxCalls == nil || *in.MaxCalls == 0 {
			defaultLimit := int64(32)
			in.MaxCalls = &defaultLimit
		}
		b, _ := json.Marshal(in.Targets)
		columns, values := in.columns()
		// 列名来自固定字段表，数值全部经参数绑定。组合约束与写入在同一条语句检查。
		args := append([]any{in.ID, in.Name, in.RouteID, string(b)}, values...)
		_, err = tx.Exec("INSERT INTO services(id,name,route_id,targets,"+strings.Join(columns, ",")+
			") VALUES(?,?,?,?"+strings.Repeat(",?", len(columns))+")", args...)
	default:
		fail(w, 404, "资源不存在")
		return
	}
	if err != nil {
		sqlError(w, err)
		return
	}
	if !commitMutation(w, tx, u, "create_"+kind, in.ID, AuditDetails{TeamID: in.TeamID, SubjectUserID: in.OwnerID}) {
		return
	}
	writeJSON(w, 201, map[string]string{"id": in.ID})
}
func (s *Server) updateResource(w http.ResponseWriter, r *http.Request, kind string) {
	id := r.PathValue("id")
	var in struct {
		serviceBudgetInput
		Name        *string         `json:"name"`
		Enabled     *bool           `json:"enabled"`
		Quota       json.RawMessage `json:"quota"`
		MaxInflight *int            `json:"max_inflight"`
		Role        *string         `json:"role"`
		OwnerID     *string         `json:"owner_id"`
	}
	if decode(w, r, &in) != nil {
		fail(w, 400, "更新格式错误")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	u := currentUser(r)
	team := ""
	if kind == "projects" {
		tx.QueryRow("SELECT team_id FROM projects WHERE id=?", id).Scan(&team)
	}
	if kind == "apps" {
		tx.QueryRow("SELECT p.team_id FROM apps a JOIN projects p ON p.id=a.project_id WHERE a.id=?", id).Scan(&team)
	}
	if u.Role != "admin" && (team == "" || !teamAccess(tx, u, team, true)) {
		fail(w, 403, "没有修改权限")
		return
	}
	fields := []string{}
	args := []any{}
	if columns, values := in.columns(); len(columns) > 0 {
		if kind != "services" {
			fail(w, 400, "只有模型服务可设置请求预算")
			return
		}
		for _, column := range columns {
			fields = append(fields, column+"=?")
		}
		args = append(args, values...)
	}
	if in.Role != nil {
		if kind != "users" || (*in.Role != "admin" && *in.Role != "team_admin" && *in.Role != "member") {
			fail(w, 400, "角色无效")
			return
		}
		if id == u.ID && *in.Role != "admin" {
			fail(w, 400, "不能降低当前管理员的权限")
			return
		}
		fields = append(fields, "role=?")
		args = append(args, *in.Role)
	}
	if in.OwnerID != nil {
		if kind != "apps" {
			fail(w, 400, "只有应用可指定负责人")
			return
		}
		var n int
		if tx.QueryRow("SELECT count(*) FROM memberships m JOIN users u ON u.id=m.user_id WHERE m.team_id=? AND m.user_id=? AND u.enabled=1", team, *in.OwnerID).Scan(&n) != nil || (n == 0 && *in.OwnerID != u.ID) {
			fail(w, 400, "负责人必须是本团队有效成员")
			return
		}
		fields = append(fields, "owner_id=?")
		args = append(args, *in.OwnerID)
	}
	if in.Name != nil && kind != "users" {
		fields = append(fields, "name=?")
		args = append(args, *in.Name)
	}
	if in.Enabled != nil {
		if kind == "users" && id == u.ID && !*in.Enabled {
			fail(w, 400, "不能停用当前管理员")
			return
		}
		fields = append(fields, "enabled=?")
		args = append(args, *in.Enabled)
	}
	if in.Quota != nil && (kind == "teams" || kind == "projects" || kind == "apps") {
		var n *int64
		if json.Unmarshal(in.Quota, &n) != nil || (n != nil && *n < 0) {
			fail(w, 400, "配额必须为非负整数或 null")
			return
		}
		fields = append(fields, "quota=?")
		args = append(args, n)
	}
	if in.MaxInflight != nil && (kind == "apps" || kind == "teams" || kind == "projects") {
		if *in.MaxInflight < 1 {
			fail(w, 400, "并发上限必须大于零")
			return
		}
		fields = append(fields, "max_inflight=?")
		args = append(args, *in.MaxInflight)
	}
	if len(fields) == 0 {
		fail(w, 400, "没有可更新字段")
		return
	}
	args = append(args, id)
	res, err := tx.Exec("UPDATE "+kind+" SET "+strings.Join(fields, ",")+" WHERE id=?", args...)
	if err != nil {
		sqlError(w, err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		fail(w, 404, "资源不存在")
		return
	}
	auditFields := make([]string, 0, len(fields))
	for _, f := range fields {
		auditFields = append(auditFields, strings.TrimSuffix(f, "=?"))
	}
	details := AuditDetails{TeamID: team, Enabled: in.Enabled, Fields: auditFields, Role: in.Role}
	if in.OwnerID != nil {
		details.SubjectUserID = *in.OwnerID
	}
	if !commitMutation(w, tx, u, "update_"+kind, id, details) {
		return
	}
	w.WriteHeader(204)
}
func (s *Server) membership(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		UserID string `json:"user_id"`
		TeamID string `json:"team_id"`
		Remove bool   `json:"remove"`
	}
	if decode(w, r, &in) != nil {
		fail(w, 400, "成员格式错误")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if !requireAdmin(w, r) {
		return
	}
	q := "INSERT OR IGNORE INTO memberships(user_id,team_id) VALUES(?,?)"
	if in.Remove {
		q = "DELETE FROM memberships WHERE user_id=? AND team_id=?"
	}
	if _, err := tx.Exec(q, in.UserID, in.TeamID); err != nil {
		sqlError(w, err)
		return
	}
	if !commitMutation(w, tx, currentUser(r), "membership", in.TeamID, AuditDetails{TeamID: in.TeamID, SubjectUserID: in.UserID, Removed: &in.Remove}) {
		return
	}
	w.WriteHeader(204)
}
func (s *Server) grant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TeamID    string `json:"team_id"`
		AppID     string `json:"app_id"`
		ServiceID string `json:"service_id"`
		Remove    bool   `json:"remove"`
	}
	if decode(w, r, &in) != nil || (in.TeamID == "") == (in.AppID == "") {
		fail(w, 400, "指定一个团队或应用")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	table, column, id := "team_services", "team_id", in.TeamID
	if in.AppID == "" {
		if !requireAdmin(w, r) {
			return
		}
	} else {
		var team string
		tx.QueryRow("SELECT p.team_id FROM apps a JOIN projects p ON a.project_id=p.id WHERE a.id=?", in.AppID).Scan(&team)
		if !teamAccess(tx, currentUser(r), team, true) {
			fail(w, 403, "不能为此应用授权")
			return
		}
		var n int
		tx.QueryRow("SELECT count(*) FROM team_services WHERE team_id=? AND service_id=?", team, in.ServiceID).Scan(&n)
		if n == 0 && !in.Remove {
			fail(w, 403, "不能超过团队授权")
			return
		}
		table, column, id = "app_services", "app_id", in.AppID
	}
	q := fmt.Sprintf("INSERT OR IGNORE INTO %s(%s,service_id) VALUES(?,?)", table, column)
	if in.Remove {
		q = fmt.Sprintf("DELETE FROM %s WHERE %s=? AND service_id=?", table, column)
	}
	if _, err := tx.Exec(q, id, in.ServiceID); err != nil {
		sqlError(w, err)
		return
	}
	if !commitMutation(w, tx, currentUser(r), "grant", id, AuditDetails{TeamID: in.TeamID, AppID: in.AppID, ServiceID: in.ServiceID, Removed: &in.Remove}) {
		return
	}
	w.WriteHeader(204)
}
func (s *Server) listKeys(w http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app_id")
	if !s.appAccess(currentUser(r), app) {
		fail(w, 403, "没有应用权限")
		return
	}
	data, err := queryMaps(s.db, "SELECT id,app_id,name,prefix,enabled,services,max_inflight,created_at FROM api_keys WHERE app_id=?", app)
	if err != nil {
		fail(w, 500, "读取 Key 失败")
		return
	}
	writeJSON(w, 200, map[string]any{"data": data})
}
func (s *Server) createKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AppID       string   `json:"app_id"`
		Name        string   `json:"name"`
		Services    []string `json:"services"`
		MaxInflight int      `json:"max_inflight"`
	}
	if decode(w, r, &in) != nil {
		fail(w, 400, "Key 格式错误")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if !appAccess(tx, currentUser(r), in.AppID) {
		fail(w, 403, "没有应用权限")
		return
	}
	allowed, err := authorizedServices(r.Context(), tx, in.AppID)
	if err != nil {
		fail(w, 500, "读取授权失败")
		return
	}
	for _, id := range in.Services {
		if _, ok := allowed[id]; !ok {
			fail(w, 403, "Key 服务范围超过应用授权")
			return
		}
	}
	if in.Services == nil {
		in.Services = []string{}
	}
	b, _ := json.Marshal(in.Services)
	key := randomToken("xrp_")
	id := randomToken("key_")
	if in.MaxInflight == 0 {
		in.MaxInflight = 10
	}
	_, err = tx.Exec("INSERT INTO api_keys(id,app_id,name,prefix,digest,services,created_at,max_inflight) VALUES(?,?,?,?,?,?,?,?)", id, in.AppID, in.Name, key[:12], digest(key), string(b), now(), in.MaxInflight)
	if err != nil {
		sqlError(w, err)
		return
	}
	if !commitMutation(w, tx, currentUser(r), "create_key", id, AuditDetails{AppID: in.AppID}) {
		return
	}
	writeJSON(w, 201, map[string]string{"id": id, "key": key})
}
func (s *Server) updateKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled     *bool `json:"enabled"`
		MaxInflight *int  `json:"max_inflight"`
	}
	if decode(w, r, &in) != nil || (in.Enabled == nil && in.MaxInflight == nil) || (in.MaxInflight != nil && *in.MaxInflight < 1) {
		fail(w, 400, "需要 enabled 或正数 max_inflight")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var app string
	if tx.QueryRow("SELECT app_id FROM api_keys WHERE id=?", r.PathValue("id")).Scan(&app) != nil || !appAccess(tx, currentUser(r), app) {
		fail(w, 403, "没有应用权限")
		return
	}
	if _, err := tx.Exec("UPDATE api_keys SET enabled=COALESCE(?,enabled),max_inflight=COALESCE(?,max_inflight) WHERE id=?", in.Enabled, in.MaxInflight, r.PathValue("id")); err != nil {
		sqlError(w, err)
		return
	}
	if !commitMutation(w, tx, currentUser(r), "update_key", r.PathValue("id"), AuditDetails{AppID: app, Enabled: in.Enabled}) {
		return
	}
	w.WriteHeader(204)
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var app string
	if tx.QueryRow("SELECT app_id FROM api_keys WHERE id=?", id).Scan(&app) != nil || !appAccess(tx, currentUser(r), app) {
		fail(w, 403, "没有应用权限")
		return
	}
	if _, err := tx.Exec("DELETE FROM api_keys WHERE id=?", id); err != nil {
		fail(w, 500, "无法回收 Key")
		return
	}
	if !commitMutation(w, tx, currentUser(r), "delete_key", id, AuditDetails{AppID: app}) {
		return
	}
	w.WriteHeader(204)
}
