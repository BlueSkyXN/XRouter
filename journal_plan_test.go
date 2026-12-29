package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestJournalCarriesExecutionNodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		route  RouteConfig
		kind   APIKind
		stream bool
		nodes  []string
	}{
		{"direct fallback", RouteConfig{Type: "direct", Target: "bad", Fallbacks: []string{"ok"}}, APIChat, false, []string{"primary", "fallback_0"}},
		{"direct native stream", RouteConfig{Type: "direct", Target: "bad", Fallbacks: []string{"ok"}}, APIResponses, true, []string{"primary", "fallback_0"}},
		{"direct responses", RouteConfig{Type: "direct", Target: "bad", Fallbacks: []string{"ok"}}, APIResponses, false, []string{"primary", "fallback_0"}},
		{"auto", RouteConfig{Type: "auto", Algorithm: twoStageVersion, Candidates: []string{"ok"}}, APIChat, false, []string{"primary"}},
		{"auto stream", RouteConfig{Type: "auto", Algorithm: twoStageVersion, Candidates: []string{"ok"}}, APIChat, true, []string{"primary"}},
		{"repeated stages", RouteConfig{Type: "mov", Flow: "serial_chain_relay_v2", Candidates: []string{"ok", "ok", "ok"}}, APIChat, false, []string{"stage_0", "stage_1", "stage_2"}},
		{"reducer fallback", RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"ok"}, Aggregator: "bad", Fallbacks: []string{"bad", "ok"}}, APIChat, false, []string{"ref_0", "aggregate", "fallback_1"}},
		{"sample batches", RouteConfig{Type: "mov", Flow: "best_of_n_v2", Target: "ok", Aggregator: "ok"}, APIChat, false, []string{"sample_0", "sample_1", "sample_2", "sample_3", "sample_4", "majority_escalation"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var counter atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b map[string]any
				json.NewDecoder(r.Body).Decode(&b)
				if getString(b, "model") == "bad" {
					http.Error(w, "unavailable", 503)
					return
				}
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					if tc.kind == APIChat {
						fmt.Fprint(w, streamChatStart, streamChatEnd)
					} else {
						fmt.Fprint(w, streamResponseStart, streamResponseEnd)
					}
					return
				}
				if tc.kind == APIResponses {
					fmt.Fprint(w, `{"status":"completed","output_text":"test"}`)
					return
				}
				reviewCompletion(w, "ok", fmt.Sprintf("different-%d", counter.Add(1)))
			}))
			defer up.Close()
			cfg := flowStreamConfig(up.URL, tc.route, map[string]APIKind{"ok": tc.kind, "bad": tc.kind})
			s := NewServer(cfg)
			attachFlowJournal(t, s)
			sink := NewBoundedRecordingSink(100)
			s.SetEventSink(sink)
			w := flowStreamRequest(t, s, tc.kind, map[string]any{"stream": tc.stream, "metadata": map[string]any{"plan_id": "client-plan", "node_id": "client-node"}})
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			planCount := 0
			var plan *PlanEvent
			observed := map[string]*AttemptEvent{}
			for _, event := range sink.Events() {
				switch e := event.(type) {
				case *PlanEvent:
					plan = e
					planCount++
				case *AttemptEvent:
					observed[e.AttemptID] = e
				}
			}
			if planCount != 1 || plan.PlanID == "" || plan.PlanID == "client-plan" {
				t.Fatal("missing or duplicate executed plan", planCount, plan)
			}
			page, err := s.journal.Read(0, 100)
			if err != nil || len(page.Records) != 2*len(tc.nodes) {
				t.Fatalf("records=%d want=%d err=%v", len(page.Records), 2*len(tc.nodes), err)
			}
			var actual []string
			for _, record := range page.Records {
				event := observed[record.AttemptID]
				if record.PlanID != plan.PlanID || !slices.Contains(plan.Nodes, record.NodeID) || event == nil || event.PlanID != record.PlanID || event.NodeID != record.NodeID {
					t.Fatalf("plan=%+v record=%+v attempt=%+v", plan, record, event)
				}
				if record.Phase == "started" {
					actual = append(actual, record.NodeID)
				}
			}
			slices.Sort(actual)
			slices.Sort(tc.nodes)
			if !slices.Equal(actual, tc.nodes) {
				t.Errorf("actual=%v want=%v", actual, tc.nodes)
			}
		})
	}
}

func TestJournalStageIdentityRecoveryAndLegacy(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenCallJournal(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	legacy := queryAttempt("legacy", "r1")
	if err = j.Begin(legacy); err != nil {
		t.Fatal(err)
	}
	if err = j.Finish(legacy.AttemptID, UpstreamResult{Status: 200}); err != nil {
		t.Fatal(err)
	}
	pending := queryAttempt("pending", "r2")
	pending.PlanID, pending.NodeID = "plan-frozen", "stage_2"
	if err = j.Begin(pending); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenCallJournal(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	page, err := restored.QueryCalls(context.Background(), CallQuery{Limit: 10})
	if err != nil || len(page.Data) != 2 {
		t.Fatal(err, page)
	}
	record := page.Data[0].Record
	if record.Phase != "interrupted" || record.PlanID != pending.PlanID || record.NodeID != pending.NodeID {
		t.Fatal(record)
	}
	raw, err := json.Marshal(page.Data[1].Record)
	if err != nil || strings.Contains(string(raw), "plan_id") || strings.Contains(string(raw), "node_id") {
		t.Fatal("legacy node identity invented", err, string(raw))
	}
}
