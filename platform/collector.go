package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// 独立的 HTTP 事件契约，不导入 Core 实现，也不接收 prompt/回答等内容字段。
type callRecord struct {
	Schema          string `json:"schema"`
	ProducerID      string `json:"producer_id"`
	Sequence        int64  `json:"sequence"`
	EventID         string `json:"event_id"`
	RequestID       string `json:"request_id"`
	AttemptID       string `json:"attempt_id"`
	PlanID          string `json:"plan_id,omitempty"`
	NodeID          string `json:"node_id,omitempty"`
	AppID           string `json:"app_id,omitempty"`
	ServiceID       string `json:"service_id,omitempty"`
	RuntimeRevision string `json:"runtime_revision"`
	TargetID        string `json:"target_id"`
	AccountID       string `json:"account_id"`
	ProviderID      string `json:"provider_id"`
	WorkClass       string `json:"work_class"`
	Phase           string `json:"phase"`
	Timestamp       string `json:"timestamp"`
	Status          int    `json:"status,omitempty"`
	ResponseStatus  string `json:"response_status,omitempty"`
	DurationMS      int64  `json:"duration_ms,omitempty"`
	TotalTokens     *int64 `json:"total_tokens,omitempty"`
	UsageState      string `json:"usage_state"`
}

func parseCallRecord(raw any, producer string) (callRecord, string, error) {
	var r callRecord
	b, err := json.Marshal(raw)
	if err != nil || len(b) > 16<<10 {
		return callRecord{}, "", fmt.Errorf("调用记录超过契约限制")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil {
		return callRecord{}, "", fmt.Errorf("调用记录字段或类型不符合 xrouter.call.v1")
	}
	if r.Schema != "xrouter.call.v1" || r.ProducerID != producer || r.Sequence < 1 || r.EventID != producer+":"+strconv.FormatInt(r.Sequence, 10) ||
		r.RequestID == "" || r.AttemptID == "" || r.RuntimeRevision == "" || r.TargetID == "" || r.AccountID == "" || r.ProviderID == "" || (r.AppID == "") != (r.ServiceID == "") {
		return r, "", fmt.Errorf("调用记录身份不完整或不一致")
	}
	if r.WorkClass != "essential" && r.WorkClass != "enhancement" && r.WorkClass != "background" && r.WorkClass != "probe" {
		return r, "", fmt.Errorf("调用记录 work_class 无效")
	}
	if _, err = time.Parse(time.RFC3339Nano, r.Timestamp); err != nil || r.DurationMS < 0 || r.Status < 0 || r.Status > 599 {
		return r, "", fmt.Errorf("调用记录时间或状态无效")
	}
	if r.ResponseStatus != "" && r.ResponseStatus != "completed" && r.ResponseStatus != "failed" && r.ResponseStatus != "incomplete" {
		return r, "", fmt.Errorf("调用记录 Responses 终态无效")
	}
	switch r.UsageState {
	case "unknown":
		if r.TotalTokens != nil {
			return r, "", fmt.Errorf("未知用量不能携带 Token 总量")
		}
	case "known", "estimated":
		if r.TotalTokens == nil || *r.TotalTokens < 0 {
			return r, "", fmt.Errorf("已知或估算用量需要非负 Token 总量")
		}
	default:
		return r, "", fmt.Errorf("调用记录用量分类无效")
	}
	switch r.Phase {
	case "started", "interrupted":
		if r.UsageState != "unknown" || r.Status != 0 || r.ResponseStatus != "" {
			return r, "", fmt.Errorf("开始或中断记录不能伪造已完成用量")
		}
	case "completed":
		if r.Status < 200 || r.Status >= 300 {
			return r, "", fmt.Errorf("成功尝试缺少成功 HTTP 状态")
		}
	case "failed":
	default:
		return r, "", fmt.Errorf("调用记录阶段无效")
	}
	return r, string(b), nil
}

func sameAttempt(a, b callRecord) bool {
	return a.RequestID == b.RequestID && a.AppID == b.AppID && a.ServiceID == b.ServiceID &&
		a.RuntimeRevision == b.RuntimeRevision && a.TargetID == b.TargetID && a.AccountID == b.AccountID &&
		a.ProviderID == b.ProviderID && a.WorkClass == b.WorkClass &&
		a.PlanID == b.PlanID && a.NodeID == b.NodeID
}

func decodeStoredRecord(raw string) (any, error) {
	if !json.Valid([]byte(raw)) {
		return nil, fmt.Errorf("已归集调用记录 JSON 损坏")
	}
	var v any
	d := json.NewDecoder(bytes.NewBufferString(raw))
	d.UseNumber()
	err := d.Decode(&v)
	return v, err
}

func (s *Server) ingestRecord(ctx context.Context, tx *sql.Tx, r callRecord, raw string) error {
	var old string
	err := tx.QueryRowContext(ctx, "SELECT record FROM call_events WHERE producer_id=? AND sequence=?", r.ProducerID, r.Sequence).Scan(&old)
	if err == nil {
		v, e := decodeStoredRecord(old)
		canonical, marshalErr := json.Marshal(v)
		if e != nil || marshalErr != nil || string(canonical) != raw {
			return fmt.Errorf("重复调用记录内容冲突；未推进游标")
		}
		return nil
	}
	if err != sql.ErrNoRows {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO call_events(producer_id,sequence,record) VALUES(?,?,?)", r.ProducerID, r.Sequence, raw); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, "SELECT record FROM attempts WHERE producer_id=? AND attempt_id=?", r.ProducerID, r.AttemptID).Scan(&old)
	if r.Phase == "started" {
		if err != sql.ErrNoRows {
			return fmt.Errorf("尝试重复开始或历史记录不可读")
		}
		ts, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
		_, err = tx.ExecContext(ctx, `INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			r.ProducerID, r.AttemptID, r.AppID, r.ServiceID, r.RequestID, r.Phase, nil, r.UsageState, r.Timestamp, ts.In(s.location).Format("2006-01"), raw)
		if err != nil {
			return err
		}
		return recordEvalAttempt(ctx, tx, r)
	}
	if err != nil {
		return fmt.Errorf("尝试终态缺少已归集开始记录")
	}
	v, err := decodeStoredRecord(old)
	if err != nil {
		return fmt.Errorf("已归集尝试损坏")
	}
	start, _, err := parseCallRecord(v, r.ProducerID)
	if err != nil || start.Phase != "started" || !sameAttempt(start, r) || start.Sequence >= r.Sequence {
		return fmt.Errorf("尝试身份变化或非法阶段转换")
	}
	// period 与稳定分页 ID 固定在 started；终态跨月或迟到都不挪账。
	_, err = tx.ExecContext(ctx, "UPDATE attempts SET phase=?,total_tokens=?,usage_state=?,timestamp=?,record=? WHERE producer_id=? AND attempt_id=?",
		r.Phase, r.TotalTokens, r.UsageState, r.Timestamp, raw, r.ProducerID, r.AttemptID)
	if err != nil {
		return err
	}
	return recordEvalAttempt(ctx, tx, r)
}

type journalObservation struct {
	ProducerID string `json:"producer_id"`
	Last       *int64 `json:"last_sequence"`
	Ack        *int64 `json:"acknowledged"`
}

func (s *Server) collectLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		_ = s.collect(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) collect(ctx context.Context) (err error) {
	s.collectMu.Lock()
	defer s.collectMu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			s.collectorError = err.Error()
		} else {
			s.collectorError = ""
			s.lastSync = now()
		}
	}()
	status, err := s.readAndReconcileRuntime(ctx)
	if err != nil {
		return err
	}
	var observed journalObservation
	b, _ := json.Marshal(status["journal"])
	if json.Unmarshal(b, &observed) != nil || observed.ProducerID == "" || observed.Last == nil || observed.Ack == nil || *observed.Ack < 0 || *observed.Last < *observed.Ack {
		return fmt.Errorf("Core 缺少有效持久日志状态")
	}
	s.mu.Lock()
	s.observedJournal, s.observedAt = observed, now()
	s.mu.Unlock()
	producer := observed.ProducerID
	var cursor int64
	err = s.db.QueryRowContext(ctx, "SELECT sequence FROM cursors WHERE producer_id=?", producer).Scan(&cursor)
	if err == sql.ErrNoRows {
		var count int
		if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM cursors").Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return fmt.Errorf("Core producer 已变化；需核对状态备份，不能自动切换并跳过历史用量")
		}
	} else if err != nil {
		return err
	}
	if cursor < *observed.Ack || cursor > *observed.Last {
		return fmt.Errorf("持久游标不在 Core 保留范围；需核对备份，不能补零或重放推理")
	}
	page, code, err := s.core(ctx, http.MethodGet, "/admin/v1/events?after="+strconv.FormatInt(cursor, 10)+"&limit=200", nil)
	if err != nil {
		return err
	}
	if code != 200 || page["producer_id"] != producer {
		return fmt.Errorf("调用记录游标不可用或来源变化；未跳过缺口")
	}
	records, ok := page["records"].([]any)
	next, nextErr := strconv.ParseInt(fmt.Sprint(page["next_cursor"]), 10, 64)
	ack, ackErr := strconv.ParseInt(fmt.Sprint(page["acknowledged"]), 10, 64)
	if !ok || len(records) > 200 || nextErr != nil || ackErr != nil || ack < 0 || ack > cursor || next < cursor || next-cursor != int64(len(records)) || (len(records) == 0 && cursor < *observed.Last) {
		return fmt.Errorf("调用记录分页范围无效或缺少已观测记录")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lastEvent := ""
	for _, raw := range records {
		r, encoded, e := parseCallRecord(raw, producer)
		if e != nil {
			return e
		}
		if r.Sequence != cursor+1 {
			return fmt.Errorf("调用记录序号不连续")
		}
		if err = s.ingestRecord(ctx, tx, r, encoded); err != nil {
			return err
		}
		cursor, lastEvent = r.Sequence, r.Timestamp
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cursors(producer_id,sequence,updated_at,last_event_at) VALUES(?,?,?,?) ON CONFLICT(producer_id) DO UPDATE SET sequence=excluded.sequence,updated_at=CASE WHEN excluded.last_event_at='' THEN cursors.updated_at ELSE excluded.updated_at END,last_event_at=CASE WHEN excluded.last_event_at='' THEN cursors.last_event_at ELSE excluded.last_event_at END`, producer, cursor, now(), lastEvent)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	_, code, err = s.core(ctx, http.MethodPost, "/admin/v1/events", map[string]any{"producer_id": producer, "sequence": cursor})
	if err != nil {
		return err
	}
	if code != 204 {
		return fmt.Errorf("调用记录已入库但 Core 确认失败；下次从持久游标补拉/确认，不重放推理")
	}
	return nil
}
