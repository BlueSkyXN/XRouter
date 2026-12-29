package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

func (s *Server) allowPublication(w http.ResponseWriter) bool {
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM releases WHERE status IN ('publishing','unconfirmed')").Scan(&n); err != nil {
		fail(w, 500, "无法检查发布状态")
		return false
	}
	if n > 0 {
		fail(w, 409, "上一次发布结果仍待核实；后台只回读，不自动重发")
		return false
	}
	return true
}

func (s *Server) recordReleaseResponse(u User, id, operationID, state, message string, code int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE releases SET status=?,message=? WHERE id=?", state, message, id); err != nil {
		return err
	}
	if err = recordAudit(tx, u, "release_response", id, state, operationID, AuditDetails{HTTPStatus: code}); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Server) executePublication(w http.ResponseWriter, r *http.Request, operation, expected, target string, manifest map[string]any, draftID string, draftVersion int, input map[string]any) {
	raw, err := json.Marshal(manifest)
	if err != nil {
		fail(w, 400, "发布内容无法序列化")
		return
	}
	id := randomToken("rel_")
	operationID := randomToken("op_")
	input["operation_id"] = operationID
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if !requireAdmin(w, r) {
		return
	}
	_, err = tx.Exec("INSERT INTO releases(id,status,expected_revision,revision,created_at,operation,draft_id,draft_version,manifest,core_operation_id) VALUES(?,'publishing',?,?,?,?,?,?,?,?)", id, expected, target, now(), operation, draftID, draftVersion, string(raw), operationID)
	if err == nil {
		err = recordAudit(tx, currentUser(r), operation+"_intent", id, "intent", operationID, AuditDetails{})
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, 500, "无法持久记录发布意图")
		return
	}
	out, code, callErr := s.core(r.Context(), "POST", "/admin/v1/runtime/"+operation, input)
	state, message := "unconfirmed", ""
	if callErr != nil {
		message = callErr.Error()
	} else if code == 409 {
		state = "conflict"
	} else if code >= 400 && code < 500 && code != 408 {
		state = "failed"
		message = "Core 拒绝操作"
	}
	if err = s.recordReleaseResponse(currentUser(r), id, operationID, state, message, code); err != nil {
		fail(w, 500, "发布结果记录失败，后台将按意图复核")
		return
	}
	if state == "unconfirmed" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		status, statusCode, e := s.core(ctx, "GET", "/admin/v1/runtime/status", nil)
		if e == nil && statusCode == 200 {
			_ = s.reconcileReleases(status)
			_ = s.reconcileRuntimeOperations(ctx, status)
		}
		if err = s.db.QueryRow("SELECT status FROM releases WHERE id=?", id).Scan(&state); err != nil {
			fail(w, 500, "无法读取发布结果")
			return
		}
	}
	httpStatus := 200
	switch state {
	case "unconfirmed":
		httpStatus = 202
	case "conflict":
		httpStatus = 409
	case "failed":
		httpStatus = 400
	case "canceled":
		httpStatus = 409
	}
	writeJSON(w, httpStatus, map[string]any{"id": id, "status": state, "revision": target, "core": out})
}

// 只用 Core 当前/前驱版本证明生效；未命中仍保持不确定，不推断失败或重发。
func (s *Server) reconcileReleases(status map[string]any) error {
	current, _ := status["revision_id"].(string)
	previous, _ := status["previous_revision"].(string)
	if current == "" {
		return fmt.Errorf("Core 没有有效运行版本")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE releases SET status='superseded' WHERE status='active' AND revision<>?", current); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE releases SET status='active',message='' WHERE status='unconfirmed' AND core_operation_id='' AND revision=?", current); err != nil {
		return err
	}
	if previous != "" {
		if _, err = tx.Exec("UPDATE releases SET status='superseded',message='' WHERE status='unconfirmed' AND core_operation_id='' AND revision=?", previous); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	s.activeRevision = current
	s.mu.Unlock()
	return nil
}

func (s *Server) readAndReconcileRuntime(ctx context.Context) (map[string]any, error) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	status, code, err := s.core(ctx, "GET", "/admin/v1/runtime/status", nil)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("Core 状态读取失败")
	}
	// 持有发布锁，说明此时没有进行中的本地发布；残留 publishing 属于未完成记录。
	if _, err = s.db.Exec("UPDATE releases SET status='unconfirmed' WHERE status='publishing'"); err != nil {
		return nil, err
	}
	if err = s.reconcileReleases(status); err != nil {
		return nil, err
	}
	if err = s.reconcileRuntimeOperations(ctx, status); err != nil {
		return nil, err
	}
	return status, nil
}

func (s *Server) reconcileRuntimeOperations(ctx context.Context, status map[string]any) error {
	rows, err := queryMaps(s.db, "SELECT id,core_operation_id FROM releases WHERE status='unconfirmed' AND core_operation_id<>''")
	if err != nil {
		return err
	}
	for _, row := range rows {
		out, code, e := s.core(ctx, "GET", "/admin/v1/runtime/operations/"+url.PathEscape(row["core_operation_id"].(string)), nil)
		if e != nil || code != 200 {
			continue
		} // 缺失不等于未执行；只有显式恢复操作可创建取消墓碑。
		if err = s.recordOperationReceipt(row["id"].(string), out, status); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) recordOperationReceipt(id string, receipt, status map[string]any) error {
	var operationID, kind, expected, target string
	if err := s.db.QueryRow("SELECT core_operation_id,operation,expected_revision,revision FROM releases WHERE id=?", id).Scan(&operationID, &kind, &expected, &target); err != nil {
		return err
	}
	if receipt["schema"] != "xrouter.operation.v1" || receipt["operation_id"] != operationID {
		return fmt.Errorf("Core 操作回执身份不匹配")
	}
	state := ""
	if receipt["status"] == "canceled" {
		state = "canceled"
	} else {
		if receipt["kind"] != kind || receipt["expected_active_revision"] != expected {
			return fmt.Errorf("Core 操作回执内容不匹配")
		}
		switch receipt["status"] {
		case "committed":
			if receipt["revision_id"] != target {
				return fmt.Errorf("Core 生效版本与发布目标不匹配")
			}
			state = "superseded"
			if status["revision_id"] == target {
				state = "active"
			}
		case "rejected", "interrupted":
			state = "failed"
		case "conflict":
			state = "conflict"
		default:
			return fmt.Errorf("Core 操作回执状态未确定")
		}
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE releases SET status=?,core_receipt=?,message='' WHERE id=?", state, string(raw), id); err != nil {
		return err
	}
	if err = recordAudit(tx, User{ID: "system"}, "release_receipt", id, state, operationID, AuditDetails{}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) resolveRelease(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		Confirm  bool   `json:"confirm"`
		Expected string `json:"expected_revision"`
	}
	if decode(w, r, &in) != nil || !in.Confirm || in.Expected == "" {
		fail(w, 400, "需要明确确认和当前运行版本")
		return
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	id := r.PathValue("id")
	var opID, state string
	if err := s.db.QueryRow("SELECT core_operation_id,status FROM releases WHERE id=?", id).Scan(&opID, &state); err != nil {
		sqlError(w, err)
		return
	}
	if state != "unconfirmed" && state != "publishing" {
		writeJSON(w, 200, map[string]string{"id": id, "status": state})
		return
	}
	if opID == "" {
		s.resolveLegacyRelease(w, r, id, in.Expected)
		return
	}
	var authorized bool
	r, authorized = s.adminAuditIntent(w, r, "resolve_release_intent", id)
	if !authorized {
		return
	}
	out, code, err := s.core(r.Context(), "POST", "/admin/v1/runtime/operations/"+url.PathEscape(opID)+"/cancel", map[string]string{"expected_active_revision": in.Expected})
	if err != nil {
		fail(w, 502, "恢复结果待核实；不会重发发布")
		return
	}
	if code != 200 {
		writeJSON(w, code, out)
		return
	}
	status, code, err := s.core(r.Context(), "GET", "/admin/v1/runtime/status", nil)
	if err != nil || code != 200 {
		fail(w, 502, "Core 已处理恢复请求，等待运行版本回读")
		return
	}
	if err = s.recordOperationReceipt(id, out, status); err != nil {
		fail(w, 502, err.Error())
		return
	}
	if err = s.reconcileReleases(status); err != nil {
		fail(w, 500, "恢复记录同步失败")
		return
	}
	if err = s.db.QueryRow("SELECT status FROM releases WHERE id=?", id).Scan(&state); err != nil {
		fail(w, 500, "读取恢复结果失败")
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "status": state, "receipt": out})
}

// 旧 Platform 的意图没有操作 ID，不能补造历史回执。仅在新 Core 已拒绝所有无 ID
// 托管写入时，允许管理员明确保留历史未知并确认当前版本，解除旧记录的发布阻塞。
func (s *Server) resolveLegacyRelease(w http.ResponseWriter, r *http.Request, id, expected string) {
	status, code, err := s.core(r.Context(), "GET", "/admin/v1/runtime/status", nil)
	if err != nil || code != 200 {
		fail(w, 502, "无法核对 Core 运行状态")
		return
	}
	if status["mode"] != "managed" || status["runtime_operations"] != "xrouter.operation.v1" || status["managed_operation_id_required"] != true {
		fail(w, 409, "Core 尚未禁止旧无操作 ID 的托管写入，不能解除历史待定发布")
		return
	}
	if status["revision_id"] != expected {
		fail(w, 409, "运行版本已变化，请重新核对")
		return
	}
	var authorized bool
	r, authorized = s.adminAuditIntent(w, r, "resolve_legacy_release_intent", id)
	if !authorized {
		return
	}
	// CAS 由 Core 在配置锁内执行；它不修改运行配置，只留下此次核对的持久证据。
	fenceID := randomToken("op_")
	fence, code, err := s.core(r.Context(), "POST", "/admin/v1/runtime/operations/"+fenceID+"/cancel", map[string]string{"expected_active_revision": expected})
	if err != nil {
		fail(w, 502, "核对未完成，请重新读取状态")
		return
	}
	if code != 200 {
		writeJSON(w, code, fence)
		return
	}
	if fence["schema"] != "xrouter.operation.v1" || fence["operation_id"] != fenceID || fence["status"] != "canceled" {
		fail(w, 502, "Core 核对回执无效")
		return
	}
	raw, err := json.Marshal(map[string]any{"legacy_outcome": "unknown", "verified_revision": expected, "fence": fence})
	if err != nil {
		fail(w, 500, "核对结果无法记录")
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法记录核对结果")
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec("UPDATE releases SET status='resolved_unknown',core_receipt=?,message='历史发布结果未知；已核对当前运行版本，新 Core 拒绝旧无操作 ID 的写入' WHERE id=?", string(raw), id)
	if err == nil {
		err = recordAudit(tx, currentUser(r), "resolve_legacy_release", id, "resolved_unknown", fenceID, AuditDetails{})
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, 500, "核对结果保存失败")
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "status": "resolved_unknown", "historical_outcome": "unknown", "verified_revision": expected})
}
