package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

type sqlReader interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}
type sqlWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

// 仅记录受控元数据，不能把密码、Key、请求正文或 Core 原始响应传入审计。
type AuditDetails struct {
	TeamID        string   `json:"team_id,omitempty"`
	AppID         string   `json:"app_id,omitempty"`
	SubjectUserID string   `json:"subject_user_id,omitempty"`
	ServiceID     string   `json:"service_id,omitempty"`
	Removed       *bool    `json:"removed,omitempty"`
	Enabled       *bool    `json:"enabled,omitempty"`
	Fields        []string `json:"fields,omitempty"`
	HTTPStatus    int      `json:"http_status,omitempty"`
	Role          *string  `json:"role,omitempty"`
}

func recordAudit(db sqlWriter, u User, action, id, outcome, operationID string, details AuditDetails) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = db.Exec("INSERT INTO audit(user_id,action,object_id,created_at,outcome,operation_id,details) VALUES(?,?,?,?,?,?,?)", u.ID, action, id, now(), outcome, operationID, string(b))
	return err
}

func sessionUser(db sqlReader, r *http.Request) (User, error) {
	var u User
	c, err := r.Cookie("xrouter_session")
	if err != nil {
		return u, err
	}
	err = db.QueryRow("SELECT u.id,u.username,u.role FROM sessions s JOIN users u ON s.user_id=u.id WHERE s.digest=? AND s.expires_at>? AND u.enabled=1", digest(c.Value), time.Now().Unix()).Scan(&u.ID, &u.Username, &u.Role)
	return u, err
}

// JSON 解码后才开启事务；权限读取、业务写入、审计在同一 SQLite 视图完成。
func (s *Server) beginMutation(w http.ResponseWriter, r *http.Request) (*sql.Tx, *http.Request) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法开始管理事务")
		return nil, r
	}
	u, err := sessionUser(tx, r)
	if err != nil {
		tx.Rollback()
		fail(w, 401, "登录已失效")
		return nil, r
	}
	return tx, r.WithContext(context.WithValue(r.Context(), userKey{}, u))
}
func commitMutation(w http.ResponseWriter, tx *sql.Tx, u User, action, id string, details AuditDetails) bool {
	if err := recordAudit(tx, u, action, id, "committed", "", details); err != nil {
		fail(w, 500, "审计写入失败，管理修改未提交")
		return false
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, "管理事务提交失败")
		return false
	}
	return true
}

func (s *Server) adminAuditIntent(w http.ResponseWriter, r *http.Request, action, id string) (*http.Request, bool) {
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return r, false
	}
	defer tx.Rollback()
	if !requireAdmin(w, r) {
		return r, false
	}
	if err := recordAudit(tx, currentUser(r), action, id, "intent", "", AuditDetails{}); err != nil {
		fail(w, 500, "无法记录管理操作意图")
		return r, false
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, "无法提交管理操作意图")
		return r, false
	}
	return r, true
}

func (s *Server) auditLog(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200 {
			fail(w, 400, "limit 必须为 1..200")
			return
		}
		limit = v
	}
	condition, args := "1=1", []any{}
	if raw := r.URL.Query().Get("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 1 {
			fail(w, 400, "无效审计游标")
			return
		}
		condition += " AND a.id<?"
		args = append(args, v)
	}
	for _, field := range []string{"action", "object_id", "user_id", "operation_id"} {
		if value := r.URL.Query().Get(field); value != "" {
			condition += " AND a." + field + "=?"
			args = append(args, value)
		}
	}
	args = append(args, limit+1)
	rows, err := queryMaps(s.db, "SELECT a.*,o.status AS operation_status FROM audit a LEFT JOIN admin_operations o ON o.id=a.operation_id WHERE "+condition+" ORDER BY a.id DESC LIMIT ?", args...)
	if err != nil {
		fail(w, 500, "审计查询失败")
		return
	}
	var next any
	if len(rows) > limit {
		rows = rows[:limit]
		next = rows[len(rows)-1]["id"]
	}
	writeJSON(w, 200, map[string]any{"data": rows, "next_cursor": next})
}

// Core 动作不能与本地数据库组成原子事务：先提交不可丢失的意图，再派发一次；
// 结果写入失败或进程退出时保留 unconfirmed，不自动重试有副作用的操作。
func (s *Server) auditedCoreAction(w http.ResponseWriter, r *http.Request, action, objectID, method, path string, input any) {
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if !requireAdmin(w, r) {
		return
	}
	u := currentUser(r)
	id := randomToken("auditop_")
	_, err := tx.Exec("INSERT INTO admin_operations(id,user_id,action,object_id,status,created_at,updated_at) VALUES(?,?,?,?,'unconfirmed',?,?)", id, u.ID, action, objectID, now(), now())
	if err == nil {
		err = recordAudit(tx, u, action, objectID, "intent", id, AuditDetails{})
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, 500, "无法持久记录审计意图，未调用 Core")
		return
	}
	out, code, callErr := s.core(r.Context(), method, path, input)
	outcome := "unconfirmed"
	if callErr == nil {
		if code >= 200 && code < 300 {
			outcome = "completed"
		} else if code >= 400 && code < 500 && code != 408 {
			outcome = "rejected"
		}
	}
	if action == "create_secret" && outcome == "completed" {
		if value, ok := out["id"].(string); ok {
			objectID = value
		}
	}
	if err = s.finishAdminOperation(u, id, action, objectID, outcome, code); err != nil {
		writeJSON(w, 502, map[string]any{"error": map[string]string{"message": "Core 操作可能已完成，审计结果待核实；不会自动重发"}, "audit_operation_id": id})
		return
	}
	if callErr != nil {
		writeJSON(w, 502, map[string]any{"error": map[string]string{"message": callErr.Error() + "；不会自动重发"}, "audit_operation_id": id})
		return
	}
	if code == 204 {
		w.Header().Set("X-Audit-Operation-ID", id)
		w.WriteHeader(204)
		return
	}
	if out == nil {
		out = map[string]any{}
	}
	out["audit_operation_id"] = id
	writeJSON(w, code, out)
}

func (s *Server) finishAdminOperation(u User, id, action, objectID, outcome string, code int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE admin_operations SET object_id=?,status=?,http_status=?,updated_at=? WHERE id=?", objectID, outcome, code, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("missing administrative operation")
	}
	if err = recordAudit(tx, u, action, objectID, outcome, id, AuditDetails{HTTPStatus: code}); err != nil {
		return err
	}
	return tx.Commit()
}
