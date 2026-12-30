package main

import "net/http"

// 团队负责人只需要自己团队的成员标识和可用状态，不读取整个平台的用户目录。
func (s *Server) listMemberships(w http.ResponseWriter, r *http.Request) {
	team := r.URL.Query().Get("team_id")
	if !resourceID.MatchString(team) {
		fail(w, 400, "请选择团队")
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法读取团队成员")
		return
	}
	defer tx.Rollback()
	u, err := sessionUser(tx, r)
	if err != nil {
		fail(w, 401, "登录已失效")
		return
	}
	if !teamAccess(tx, u, team, true) {
		fail(w, 403, "没有该团队的管理权限")
		return
	}
	data, err := queryMaps(tx, `SELECT u.id AS user_id,u.username,u.enabled
		FROM memberships m JOIN users u ON u.id=m.user_id
		WHERE m.team_id=? ORDER BY u.username,u.id`, team)
	if err != nil {
		fail(w, 500, "读取团队成员失败")
		return
	}
	writeJSON(w, 200, map[string]any{"data": data})
}

// 上级授权撤回时不删除应用分配记录。负责人需要看见未生效的分配才能撤销它，
// 成员的 Key 选择器只接收此刻可用的服务。同一事务固定角色、成员关系与授予范围。
func (s *Server) listGrants(w http.ResponseWriter, r *http.Request) {
	app, team := r.URL.Query().Get("app_id"), r.URL.Query().Get("team_id")
	scope := team
	if app != "" {
		scope = app
	}
	if (app == "") == (team == "") || !resourceID.MatchString(scope) {
		fail(w, 400, "请指定一个团队或应用")
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法读取服务授权")
		return
	}
	defer tx.Rollback()
	u, err := sessionUser(tx, r)
	if err != nil {
		fail(w, 401, "登录已失效")
		return
	}
	var query string
	if app != "" {
		if !appAccess(tx, u, app) {
			fail(w, 403, "没有该应用的读取权限")
			return
		}
		query = `SELECT s.id, a.enabled AND p.enabled AND t.enabled AND s.enabled AND ts.service_id IS NOT NULL
			FROM app_services g JOIN services s ON s.id=g.service_id
			JOIN apps a ON a.id=g.app_id JOIN projects p ON p.id=a.project_id
			JOIN teams t ON t.id=p.team_id
			LEFT JOIN team_services ts ON ts.team_id=t.id AND ts.service_id=s.id
			WHERE g.app_id=? ORDER BY s.id`
	} else {
		if !teamAccess(tx, u, team, false) {
			fail(w, 403, "没有该团队的读取权限")
			return
		}
		query = `SELECT s.id,t.enabled AND s.enabled FROM team_services g
			JOIN services s ON s.id=g.service_id JOIN teams t ON t.id=g.team_id
			WHERE g.team_id=? ORDER BY s.id`
	}
	rows, err := tx.QueryContext(r.Context(), query, scope)
	if err != nil {
		fail(w, 500, "读取服务授权失败")
		return
	}
	defer rows.Close()
	type grant struct {
		ServiceID string `json:"service_id"`
		Effective bool   `json:"effective"`
	}
	data := []grant{}
	for rows.Next() {
		var entry grant
		if err := rows.Scan(&entry.ServiceID, &entry.Effective); err != nil {
			fail(w, 500, "无法识别服务授权")
			return
		}
		if entry.Effective || u.Role != "member" {
			data = append(data, entry)
		}
	}
	if err := rows.Err(); err != nil {
		fail(w, 500, "读取服务授权失败")
		return
	}
	writeJSON(w, 200, map[string]any{"data": data})
}
