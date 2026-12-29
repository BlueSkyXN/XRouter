package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJournalAckRetainsTerminalBehindPendingSegment(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenCallJournal(dir, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"pending", "finished-later"} {
		if err = j.Begin(CallRecord{AttemptID: id, RequestID: "request"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; len(j.segments) < 2; i++ {
		id := fmt.Sprintf("filler-%d", i)
		if err = j.Begin(CallRecord{AttemptID: id, RequestID: strings.Repeat("x", 8000)}); err != nil {
			t.Fatal(err)
		}
		if err = j.Finish(id, UpstreamResult{Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	if err = j.Finish("finished-later", UpstreamResult{Status: 200}); err != nil {
		t.Fatal(err)
	}
	ack := j.last
	if err = j.Ack(j.state.ProducerID, ack); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenCallJournal(dir, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	page, err := restarted.Read(ack, 100)
	if err != nil || len(page.Records) != 1 || page.Records[0].AttemptID != "pending" || page.Records[0].Phase != "interrupted" {
		t.Fatalf("ACK deleted terminal needed for recovery; page=%+v err=%v", page, err)
	}
	if err = restarted.Ack(restarted.state.ProducerID, restarted.last); err != nil {
		t.Fatal(err)
	}
	if restarted.used != 0 || len(restarted.segments) != 0 {
		t.Fatal("completed log space not reclaimed")
	}
}

func TestJournalCorruptionAndPartialTail(t *testing.T) {
	for _, mode := range []string{"partial-tail", "oversized", "gap", "missing-state"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			j, err := OpenCallJournal(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err = j.Begin(CallRecord{AttemptID: "a", RequestID: "r"}); err != nil {
				t.Fatal(err)
			}
			path := j.segments[0].path
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "partial-tail", "oversized":
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				tail := `{"schema":`
				if mode == "oversized" {
					tail = strings.Repeat("x", 2*journalRecordLimit)
				}
				if _, err = f.WriteString(tail); err != nil {
					t.Fatal(err)
				}
				f.Close()
			case "gap":
				changed := strings.ReplaceAll(string(before), `"sequence":1`, `"sequence":3`)
				if err = os.WriteFile(path, []byte(changed), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing-state":
				if err = os.Remove(filepath.Join(j.dir, "state.json")); err != nil {
					t.Fatal(err)
				}
			}
			restarted, err := OpenCallJournal(dir, 0)
			if mode == "partial-tail" {
				if err != nil {
					t.Fatal(err)
				}
				page, e := restarted.Read(0, 10)
				if e != nil || len(page.Records) != 2 || page.Records[1].Phase != "interrupted" {
					t.Fatal(page, e)
				}
			} else {
				if err == nil {
					t.Fatal("corruption silently accepted")
				}
				if mode == "missing-state" {
					if _, err = os.Stat(filepath.Join(j.dir, "state.json")); !os.IsNotExist(err) {
						t.Fatal("missing state silently replaced")
					}
				}
			}
		})
	}
}

func TestJournalWriteAndAckFailuresPreserveRecovery(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenCallJournal(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = j.Begin(CallRecord{AttemptID: "a"}); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(j.dir, "state.json")
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(statePath, 0700); err != nil {
		t.Fatal(err)
	}
	if err = j.Ack(j.state.ProducerID, 1); err == nil || j.state.Ack != 0 {
		t.Fatal("failed ACK advanced memory cursor", err)
	}
	if err = os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(statePath, state, 0600); err != nil {
		t.Fatal(err)
	}
	segment := j.segments[0].path
	saved := segment + ".fixture"
	if err = os.Rename(segment, saved); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(segment, 0700); err != nil {
		t.Fatal(err)
	}
	if err = j.Finish("a", UpstreamResult{Status: 200}); err == nil {
		t.Fatal("failed write accepted")
	}
	if err = os.Remove(segment); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(saved, segment); err != nil {
		t.Fatal(err)
	}
	if err = j.Begin(CallRecord{AttemptID: "b"}); err == nil {
		t.Fatal("I/O failure latch did not stop new dispatch")
	}
	restarted, err := OpenCallJournal(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	page, err := restarted.Read(0, 10)
	if err != nil || len(page.Records) != 2 || page.Records[1].Phase != "interrupted" || page.Records[1].TotalTokens != nil {
		t.Fatal(page, err)
	}
}
