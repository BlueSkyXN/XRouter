package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

var ErrCallCursorExpired = errors.New("call query cursor no longer matches retained journal; refresh the query")

// 此索引只缓存已同步追加的元数据，可在启动时从日志重建；归集仍读取磁盘事件。
type JournalAttempt struct {
	FirstSequence uint64     `json:"first_sequence"`
	StartedAt     *time.Time `json:"started_at"`
	StartRetained bool       `json:"start_retained"`
	Record        CallRecord `json:"record"`
}

func (j *CallJournal) indexRecord(record CallRecord) {
	attempt, exists := j.attemptIndex[record.AttemptID]
	if !exists {
		attempt.FirstSequence = record.Sequence
	}
	if record.Phase == "started" {
		started := record.Timestamp
		attempt.StartedAt, attempt.StartRetained = &started, true
	}
	attempt.Record = record
	j.attemptIndex[record.AttemptID] = attempt
}

func (j *CallJournal) retainedAfter() uint64 {
	if len(j.segments) > 0 {
		return j.segments[0].first - 1
	}
	return j.last
}

func (j *CallJournal) pruneAttemptIndex() {
	after := j.retainedAfter()
	for id, attempt := range j.attemptIndex {
		if attempt.Record.Sequence <= after {
			delete(j.attemptIndex, id)
		} else if attempt.FirstSequence <= after {
			attempt.FirstSequence = attempt.Record.Sequence
			attempt.StartedAt, attempt.StartRetained = nil, false
			j.attemptIndex[id] = attempt
		}
	}
}

type CallQuery struct {
	RequestID       string `json:"request_id,omitempty"`
	AppID           string `json:"app_id,omitempty"`
	ServiceID       string `json:"service_id,omitempty"`
	RuntimeRevision string `json:"runtime_revision,omitempty"`
	TargetID        string `json:"target_id,omitempty"`
	Limit           int    `json:"-"`
	Cursor          string `json:"-"`
}

type callQueryCursor struct {
	Version  int    `json:"version"`
	Producer string `json:"producer_id"`
	Pruned   uint64 `json:"pruned_through"`
	Snapshot uint64 `json:"snapshot_sequence"`
	Before   uint64 `json:"before"`
	Filter   string `json:"filter"`
}

type CallRetention struct {
	Producer      string `json:"producer_id"`
	PrunedThrough uint64 `json:"pruned_through"`
	LastSequence  uint64 `json:"last_sequence"`
	Acknowledged  uint64 `json:"acknowledged"`
	HistoryPruned bool   `json:"history_pruned"`
	Bytes         int64  `json:"bytes"`
	MaxBytes      int64  `json:"max_bytes"`
}

type CallSummary struct {
	Attempts        int   `json:"attempts"`
	KnownTokens     int64 `json:"known_tokens"`
	EstimatedTokens int64 `json:"estimated_tokens"`
	UnknownAttempts int   `json:"unknown_attempts"`
	PendingAttempts int   `json:"pending_attempts"`
	MissingStarts   int   `json:"missing_starts"`
}

type CallQueryPage struct {
	Schema     string           `json:"schema"`
	Scope      string           `json:"scope"`
	AsOf       time.Time        `json:"as_of"`
	Snapshot   uint64           `json:"snapshot_sequence"`
	Retention  CallRetention    `json:"retention"`
	Summary    CallSummary      `json:"summary"`
	Data       []JournalAttempt `json:"data"`
	NextCursor *string          `json:"next_cursor"`
}

func (q CallQuery) matches(r CallRecord) bool {
	return (q.RequestID == "" || q.RequestID == r.RequestID) && (q.AppID == "" || q.AppID == r.AppID) &&
		(q.ServiceID == "" || q.ServiceID == r.ServiceID) && (q.RuntimeRevision == "" || q.RuntimeRevision == r.RuntimeRevision) &&
		(q.TargetID == "" || q.TargetID == r.TargetID)
}

func (j *CallJournal) QueryCalls(ctx context.Context, q CallQuery) (CallQueryPage, error) {
	p := CallQueryPage{Schema: "xrouter.calls.v1", Scope: "retained_attempts", Data: []JournalAttempt{}}
	if err := ctx.Err(); err != nil {
		return p, err
	}
	if q.Limit < 1 || q.Limit > 200 {
		return p, fmt.Errorf("limit must be 1..200")
	}
	encoded, _ := json.Marshal(q)
	digest := sha256.Sum256(encoded)
	filter := hex.EncodeToString(digest[:])
	var cursor callQueryCursor
	if q.Cursor != "" {
		if len(q.Cursor) > 1024 {
			return p, fmt.Errorf("invalid call query cursor")
		}
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || decodeAdminJSON(raw, &cursor) != nil || cursor.Version != 1 || cursor.Filter != filter ||
			cursor.Before <= cursor.Pruned || cursor.Before > cursor.Snapshot || cursor.Snapshot <= cursor.Pruned {
			return p, fmt.Errorf("invalid call query cursor or changed filters")
		}
	}
	// 锁内只复制受日志容量约束的索引，不扫描磁盘或排序，避免检索长时间阻塞派发。
	j.mu.Lock()
	p.AsOf = time.Now().UTC()
	p.Retention = CallRetention{Producer: j.state.ProducerID, PrunedThrough: j.retainedAfter(), LastSequence: j.last,
		Acknowledged: j.state.Ack, HistoryPruned: j.retainedAfter() > 0, Bytes: j.used, MaxBytes: j.maxBytes}
	p.Snapshot = j.last
	if q.Cursor != "" {
		if cursor.Producer != j.state.ProducerID || cursor.Pruned != p.Retention.PrunedThrough || cursor.Snapshot > j.last {
			j.mu.Unlock()
			return p, ErrCallCursorExpired
		}
		p.Snapshot = cursor.Snapshot
	}
	attempts := make([]JournalAttempt, 0, len(j.attemptIndex))
	for _, attempt := range j.attemptIndex {
		attempts = append(attempts, attempt)
	}
	j.mu.Unlock()
	matches := make([]JournalAttempt, 0)
	for _, attempt := range attempts {
		if err := ctx.Err(); err != nil {
			return p, err
		}
		if attempt.FirstSequence > p.Snapshot || !q.matches(attempt.Record) {
			continue
		}
		p.Summary.Attempts++
		if !attempt.StartRetained {
			p.Summary.MissingStarts++
		}
		if attempt.Record.Phase == "started" {
			p.Summary.PendingAttempts++
		}
		r := attempt.Record
		if r.TotalTokens == nil || *r.TotalTokens < 0 || (r.UsageState != "known" && r.UsageState != "estimated") {
			p.Summary.UnknownAttempts++
		} else {
			total := &p.Summary.KnownTokens
			if r.UsageState == "estimated" {
				total = &p.Summary.EstimatedTokens
			}
			if *total > math.MaxInt64-*r.TotalTokens {
				return p, fmt.Errorf("call query token total exceeds supported range")
			}
			*total += *r.TotalTokens
		}
		if q.Cursor == "" || attempt.FirstSequence < cursor.Before {
			matches = append(matches, attempt)
		}
	}
	sort.Slice(matches, func(i, k int) bool { return matches[i].FirstSequence > matches[k].FirstSequence })
	if len(matches) > q.Limit {
		matches = matches[:q.Limit]
		next, _ := json.Marshal(callQueryCursor{Version: 1, Producer: p.Retention.Producer, Pruned: p.Retention.PrunedThrough, Snapshot: p.Snapshot, Before: matches[len(matches)-1].FirstSequence, Filter: filter})
		value := base64.RawURLEncoding.EncodeToString(next)
		p.NextCursor = &value
	}
	p.Data = append(p.Data, matches...)
	return p, nil
}
