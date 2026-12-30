package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const journalRecordLimit = 16 << 10
const journalSegmentLimit = 1 << 20

type JournalConfig struct {
	Enabled  bool  `json:"enabled"`
	MaxBytes int64 `json:"max_bytes"`
}
type CallRecord struct {
	Schema          string    `json:"schema"`
	ProducerID      string    `json:"producer_id"`
	Sequence        uint64    `json:"sequence"`
	EventID         string    `json:"event_id"`
	RequestID       string    `json:"request_id"`
	AttemptID       string    `json:"attempt_id"`
	PlanID          string    `json:"plan_id,omitempty"`
	NodeID          string    `json:"node_id,omitempty"`
	AppID           string    `json:"app_id,omitempty"`
	ServiceID       string    `json:"service_id,omitempty"`
	RuntimeRevision string    `json:"runtime_revision"`
	TargetID        string    `json:"target_id"`
	AccountID       string    `json:"account_id"`
	ProviderID      string    `json:"provider_id"`
	WorkClass       WorkClass `json:"work_class"`
	Phase           string    `json:"phase"`
	Timestamp       time.Time `json:"timestamp"`
	Status          int       `json:"status,omitempty"`
	ResponseStatus  string    `json:"response_status,omitempty"`
	DurationMS      int64     `json:"duration_ms,omitempty"`
	TotalTokens     *int64    `json:"total_tokens,omitempty"`
	UsageState      string    `json:"usage_state"`
}
type journalState struct {
	ProducerID string `json:"producer_id"`
	Ack        uint64 `json:"ack"`
}
type journalSegment struct {
	path        string
	first, last uint64
	size        int64
}
type CallJournal struct {
	mu             sync.Mutex
	dir            string
	state          journalState
	last           uint64
	maxBytes, used int64
	segments       []journalSegment
	pending        map[string]CallRecord
	attemptIndex   map[string]JournalAttempt
	err            error
}
type JournalPage struct {
	ProducerID string       `json:"producer_id"`
	Records    []CallRecord `json:"records"`
	Next       uint64       `json:"next_cursor"`
	Ack        uint64       `json:"acknowledged"`
}

func OpenCallJournal(dir string, maxBytes int64) (*CallJournal, error) {
	if dir == "" {
		return nil, fmt.Errorf("journal requires state directory")
	}
	if maxBytes == 0 {
		maxBytes = 64 << 20
	}
	if maxBytes < 2*journalRecordLimit {
		return nil, fmt.Errorf("journal max_bytes is too small")
	}
	dir = filepath.Join(dir, "calls")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	j := &CallJournal{dir: dir, maxBytes: maxBytes, pending: make(map[string]CallRecord), attemptIndex: make(map[string]JournalAttempt)}
	paths, err := filepath.Glob(filepath.Join(dir, "segment-*.jsonl"))
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if os.IsNotExist(err) {
		if len(paths) != 0 {
			return nil, fmt.Errorf("journal state missing while segments exist; restore matching state instead of replacing producer")
		}
		j.state.ProducerID = randomID("producer_")
		if err := j.saveState(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if json.Unmarshal(b, &j.state) != nil || j.state.ProducerID == "" {
		return nil, fmt.Errorf("invalid journal state")
	}
	sort.Strings(paths)
	for i, path := range paths {
		seg := journalSegment{path: path}
		err = scanSegment(path, i == len(paths)-1, func(r CallRecord, n int64) error {
			if r.ProducerID != j.state.ProducerID || r.Sequence <= j.last {
				return fmt.Errorf("invalid journal sequence")
			}
			if r.Sequence > j.state.Ack+1 && r.Sequence != j.last+1 {
				return fmt.Errorf("gap in unacknowledged journal records")
			}
			if seg.first == 0 {
				seg.first = r.Sequence
			}
			seg.last = r.Sequence
			seg.size += n
			j.last = r.Sequence
			j.indexRecord(r)
			if r.Phase == "started" {
				j.pending[r.AttemptID] = r
			} else {
				delete(j.pending, r.AttemptID)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		j.used += seg.size
		j.segments = append(j.segments, seg)
	}
	if j.last < j.state.Ack {
		j.last = j.state.Ack
	}
	// 重启只生成明确的中断结果，不重放真实模型请求。
	ids := make([]string, 0, len(j.pending))
	for id := range j.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := j.pending[id]
		r.Phase = "interrupted"
		r.UsageState = "unknown"
		if err := j.complete(r); err != nil {
			return nil, err
		}
	}
	return j, nil
}

func scanSegment(path string, repairTail bool, visit func(CallRecord, int64) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, journalRecordLimit)
	var offset int64
	for {
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			return fmt.Errorf("oversized journal record")
		}
		if err == io.EOF {
			if len(line) > 0 {
				if !repairTail {
					return fmt.Errorf("truncated journal segment")
				}
				return os.Truncate(path, offset)
			}
			return nil
		}
		if err != nil {
			return err
		}
		var r CallRecord
		if json.Unmarshal(line, &r) != nil || r.Schema != "xrouter.call.v1" {
			return fmt.Errorf("corrupt journal record")
		}
		if err := visit(r, int64(len(line))); err != nil {
			return err
		}
		offset += int64(len(line))
	}
}

func (j *CallJournal) saveState() error {
	b, err := json.Marshal(j.state)
	if err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(j.dir, "state.json"), b)
}

func (j *CallJournal) append(r CallRecord, reserve int) (CallRecord, error) {
	if j.err != nil {
		return r, j.err
	}
	r.Schema = "xrouter.call.v1"
	r.ProducerID = j.state.ProducerID
	r.Sequence = j.last + 1
	r.EventID = fmt.Sprintf("%s:%d", r.ProducerID, r.Sequence)
	r.Timestamp = time.Now().UTC()
	b, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	b = append(b, '\n')
	if len(b) > journalRecordLimit {
		return r, fmt.Errorf("call record too large")
	}
	if j.used+int64(len(b))+int64(len(j.pending)+reserve)*journalRecordLimit > j.maxBytes {
		return r, fmt.Errorf("call journal capacity exhausted; acknowledge collected records")
	}
	newSegment := len(j.segments) == 0 || j.segments[len(j.segments)-1].size >= journalSegmentLimit
	if newSegment {
		j.segments = append(j.segments, journalSegment{path: filepath.Join(j.dir, fmt.Sprintf("segment-%020d.jsonl", r.Sequence)), first: r.Sequence})
	}
	seg := &j.segments[len(j.segments)-1]
	f, err := os.OpenFile(seg.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		j.err = err
		return r, err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil && newSegment {
		d, e := os.Open(j.dir)
		if e != nil {
			err = e
		} else {
			err = d.Sync()
			d.Close()
		}
	}
	if err != nil {
		j.err = err
		return r, err
	}
	seg.size += int64(len(b))
	seg.last = r.Sequence
	j.used += int64(len(b))
	j.last = r.Sequence
	j.indexRecord(r)
	return r, nil
}

func (j *CallJournal) Begin(r CallRecord) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.attemptIndex[r.AttemptID]; ok {
		return fmt.Errorf("duplicate attempt")
	}
	r.Phase = "started"
	r.UsageState = "unknown"
	r, err := j.append(r, 1)
	if err == nil {
		j.pending[r.AttemptID] = r
	}
	return err
}
func (j *CallJournal) complete(r CallRecord) error {
	if _, ok := j.pending[r.AttemptID]; !ok {
		return fmt.Errorf("unknown journal attempt")
	}
	_, err := j.append(r, -1)
	if err == nil {
		delete(j.pending, r.AttemptID)
	}
	return err
}
func (j *CallJournal) Finish(id string, res UpstreamResult) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	r, ok := j.pending[id]
	if !ok {
		return fmt.Errorf("unknown journal attempt")
	}
	r.Phase = "completed"
	if res.Err != nil || res.Status < 200 || res.Status >= 300 {
		r.Phase = "failed"
	}
	r.Status = res.Status
	r.ResponseStatus = terminalResponseStatus(res.ResponseStatus)
	r.DurationMS = res.Duration.Milliseconds()
	r.TotalTokens = knownTotalTokens(res.Body)
	if r.TotalTokens != nil {
		r.UsageState = "known"
	}
	return j.complete(r)
}
func knownTotalTokens(b []byte) *int64 {
	return linkedExtensions().Provider.UsageTotal(b)
}

func openAIUsageTotal(b []byte) *int64 {
	total, _, _ := openAIReportedUsage(b)
	return total
}

// 总量可以单独用于归集和 TPM，按价率结算还需要同一协议的完整输入、输出明细。
func openAIReportedUsage(b []byte) (total, input, output *int64) {
	var v struct {
		Usage struct {
			Total      *int64 `json:"total_tokens"`
			Input      *int64 `json:"input_tokens"`
			Output     *int64 `json:"output_tokens"`
			Prompt     *int64 `json:"prompt_tokens"`
			Completion *int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(b, &v) != nil || (v.Usage.Total != nil && *v.Usage.Total < 0) {
		return nil, nil, nil
	}
	total, input, output = v.Usage.Total, v.Usage.Input, v.Usage.Output
	if input == nil && output == nil {
		input, output = v.Usage.Prompt, v.Usage.Completion
	}
	if input == nil || output == nil || *input < 0 || *output < 0 || *input > int64(^uint64(0)>>1)-*output {
		return total, nil, nil
	}
	n := *input + *output
	if total != nil && *total != n {
		return total, nil, nil
	}
	return &n, input, output
}

func (j *CallJournal) Read(after uint64, limit int) (JournalPage, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	p := JournalPage{ProducerID: j.state.ProducerID, Records: []CallRecord{}, Next: after, Ack: j.state.Ack}
	if after < j.state.Ack || after > j.last {
		return p, fmt.Errorf("cursor outside retained journal")
	}
	if limit < 1 || limit > 1000 {
		return p, fmt.Errorf("limit must be 1..1000")
	}
	for _, seg := range j.segments {
		if seg.last <= after {
			continue
		}
		err := scanSegment(seg.path, false, func(r CallRecord, _ int64) error {
			if r.Sequence > after && len(p.Records) < limit {
				if r.Sequence != p.Next+1 {
					return fmt.Errorf("gap in retained journal records")
				}
				p.Records = append(p.Records, r)
				p.Next = r.Sequence
			}
			return nil
		})
		if err != nil {
			return p, err
		}
		if len(p.Records) >= limit {
			break
		}
	}
	return p, nil
}
func (j *CallJournal) Ack(producer string, sequence uint64) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if producer != j.state.ProducerID || sequence < j.state.Ack || sequence > j.last {
		return fmt.Errorf("invalid acknowledgement")
	}
	previous := j.state.Ack
	j.state.Ack = sequence
	if err := j.saveState(); err != nil {
		j.state.Ack = previous
		return err
	}
	removeCount := 0
	var gcErr error
	for _, seg := range j.segments {
		retain := seg.last > sequence
		for _, r := range j.pending {
			if r.Sequence >= seg.first && r.Sequence <= seg.last {
				retain = true
			}
		}
		if retain {
			break
		}
		if err := os.Remove(seg.path); err != nil {
			break
		}
		j.used -= seg.size
		removeCount++
		d, err := os.Open(j.dir)
		if err == nil {
			err = d.Sync()
			d.Close()
		}
		if err != nil {
			gcErr, j.err = err, err
			break
		}
	}
	// 只删除完整前缀；保留段中的其他 started 可能在后续段才有 terminal。
	// 同样不能越过删除失败的段，否则重启会把已完成尝试误判为中断。
	j.segments = j.segments[removeCount:]
	if removeCount > 0 {
		j.pruneAttemptIndex()
	}
	return gcErr
}
