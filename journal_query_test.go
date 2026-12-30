package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func queryAttempt(id, request string) CallRecord {
	return CallRecord{AttemptID: id, RequestID: request, RuntimeRevision: "rev_old", TargetID: "t", AccountID: "a", ProviderID: "p", WorkClass: WorkClassEssential}
}

func TestCallQueryPaginationFiltersAndRestart(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenCallJournal(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		r := queryAttempt(fmt.Sprint(i), "request/one?x=1&y=2")
		if i == 1 {
			r.RequestID, r.RuntimeRevision = "other", "rev_new"
		}
		if i == 2 {
			r.AppID, r.ServiceID = "app", "svc"
		}
		if err = j.Begin(r); err != nil {
			t.Fatal(err)
		}
		if i != 3 {
			result := UpstreamResult{Status: 200, Body: []byte(`{"usage":{"total_tokens":7}}`)}
			if i == 4 {
				result.Body = nil
			}
			if err = j.Finish(r.AttemptID, result); err != nil {
				t.Fatal(err)
			}
		}
	}
	q := CallQuery{Limit: 2, RequestID: "request/one?x=1&y=2"}
	page, err := j.QueryCalls(context.Background(), q)
	if err != nil || len(page.Data) != 2 || page.NextCursor == nil || page.Summary.Attempts != 4 || page.Summary.KnownTokens != 14 || page.Summary.UnknownAttempts != 2 || page.Summary.PendingAttempts != 1 {
		t.Fatal(page, err)
	}
	if page.Data[0].Record.AttemptID != "5" || page.Data[1].Record.AttemptID != "4" {
		t.Fatal("unexpected sort order", page.Data)
	}
	// 对较早 attempt 的终态更新不移动分页顺序；新 attempt 不进入已有分页快照。
	if err = j.Finish("3", UpstreamResult{Status: 200, Body: []byte(`{"usage":{"total_tokens":2}}`)}); err != nil {
		t.Fatal(err)
	}
	if err = j.Begin(queryAttempt("new", q.RequestID)); err != nil {
		t.Fatal(err)
	}
	q.Cursor = *page.NextCursor
	next, err := j.QueryCalls(context.Background(), q)
	if err != nil || len(next.Data) != 2 || next.NextCursor != nil || next.Data[0].Record.AttemptID != "3" || next.Data[1].Record.AttemptID != "2" || next.Summary.Attempts != 4 || next.Summary.KnownTokens != 16 {
		t.Fatal(next, err)
	}
	for _, query := range []CallQuery{{Limit: 50, AppID: "app", ServiceID: "svc"}, {Limit: 50, RuntimeRevision: "rev_new"}, {Limit: 50, RequestID: "other", TargetID: "t"}} {
		filtered, err := j.QueryCalls(context.Background(), query)
		if err != nil || len(filtered.Data) != 1 {
			t.Fatal(filtered, err)
		}
	}
	if _, err = j.QueryCalls(context.Background(), CallQuery{Limit: 2, Cursor: q.Cursor, RequestID: "changed"}); err == nil {
		t.Fatal("cursor reused under different filter")
	}
	if err = j.Finish("new", UpstreamResult{Status: 200}); err != nil {
		t.Fatal(err)
	}
	before, err := j.QueryCalls(context.Background(), CallQuery{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenCallJournal(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	after, err := restarted.QueryCalls(context.Background(), CallQuery{Limit: 200})
	if err != nil || !reflect.DeepEqual(before.Data, after.Data) || before.Summary != after.Summary || before.Retention != after.Retention {
		t.Fatal("query index did not rebuild from durable data", before, after, err)
	}
	if j.state.Ack != 0 {
		t.Fatal("inspection acknowledged collector data")
	}
}

func TestCallQueryRetentionBoundaryAndPartialAttempt(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenCallJournal(dir, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err = j.Begin(queryAttempt("spans-segments", "request")); err != nil {
		t.Fatal(err)
	}
	for i := 0; len(j.segments) < 2; i++ {
		r := queryAttempt(fmt.Sprint("filler", i), strings.Repeat("r", 8000))
		if err = j.Begin(r); err != nil {
			t.Fatal(err)
		}
		if err = j.Finish(r.AttemptID, UpstreamResult{Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	if err = j.Finish("spans-segments", UpstreamResult{Status: 200, Body: []byte(`{"usage":{"total_tokens":9}}`)}); err != nil {
		t.Fatal(err)
	}
	page, err := j.QueryCalls(context.Background(), CallQuery{Limit: 1})
	if err != nil || page.NextCursor == nil {
		t.Fatal(page, err)
	}
	if err = j.Ack(j.state.ProducerID, j.segments[0].last); err != nil {
		t.Fatal(err)
	}
	if _, err = j.QueryCalls(context.Background(), CallQuery{Limit: 1, Cursor: *page.NextCursor}); !errors.Is(err, ErrCallCursorExpired) {
		t.Fatal("pruned cursor was silently reused", err)
	}
	q := CallQuery{Limit: 50, RequestID: "request"}
	partial, err := j.QueryCalls(context.Background(), q)
	if err != nil || len(partial.Data) != 1 || partial.Data[0].StartRetained || partial.Data[0].StartedAt != nil || !partial.Retention.HistoryPruned || partial.Summary.MissingStarts != 1 || partial.Summary.KnownTokens != 9 {
		t.Fatal(partial, err)
	}
	restarted, err := OpenCallJournal(dir, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := restarted.QueryCalls(context.Background(), q)
	if err != nil || !reflect.DeepEqual(partial.Data, rebuilt.Data) {
		t.Fatal("partial history guessed on restart", rebuilt, err)
	}
	if err = restarted.Ack(restarted.state.ProducerID, restarted.last); err != nil {
		t.Fatal(err)
	}
	empty, err := restarted.QueryCalls(context.Background(), q)
	if err != nil || len(empty.Data) != 0 || !empty.Retention.HistoryPruned || empty.Retention.PrunedThrough != restarted.last {
		t.Fatal("pruned history treated as never called", empty, err)
	}
	if len(restarted.attemptIndex) != 0 {
		t.Fatal("reclaimed attempts leaked in index")
	}
}

func TestCallQueryCancellationAndConcurrentJournal(t *testing.T) {
	j, err := OpenCallJournal(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = j.QueryCalls(ctx, CallQuery{Limit: 50}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			r := queryAttempt(fmt.Sprint(i), "request")
			if err := j.Begin(r); err != nil {
				t.Error(err)
				return
			}
			if err := j.Finish(r.AttemptID, UpstreamResult{Status: 200}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for i := 0; i < 60; i++ {
		page, err := j.QueryCalls(context.Background(), CallQuery{Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Data {
			if r.Record.AttemptID == "" || !r.StartRetained {
				t.Fatal("partial append exposed", r)
			}
		}
	}
	wg.Wait()
	if err = j.Begin(queryAttempt("1", "request")); err == nil {
		t.Fatal("retained attempt ID reused")
	}
}
