package main

import (
	"reflect"
	"testing"
	"time"
)

func TestCleanupStickyRefreshAtCapacity(t *testing.T) {
	for _, refresh := range []string{"old", "recent"} {
		t.Run(refresh, func(t *testing.T) {
			now := time.Now()
			store := NewStickyStore()
			store.max = 2
			store.items["old"] = StickyItem{Target: "a", UpdatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}
			store.items["recent"] = StickyItem{Target: "b", UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
			store.Set(refresh, "updated", 2*time.Hour)
			if len(store.items) != 2 {
				t.Fatalf("refresh evicted another active session: %#v", store.items)
			}
			for id, want := range map[string]string{"old": "a", "recent": "b"} {
				if id == refresh {
					want = "updated"
				}
				if got, ok := store.Get(id); !ok || got != want {
					t.Fatalf("Get(%q)=(%q,%v), want (%q,true)", id, got, ok, want)
				}
			}
			if !store.items[refresh].ExpiresAt.After(now.Add(time.Hour)) {
				t.Fatal("refresh did not extend the expiry")
			}
		})
	}
}

func TestCleanupStickyInsertionAndExpiry(t *testing.T) {
	now := time.Now()
	store := NewStickyStore()
	store.max = 2
	store.items["old"] = StickyItem{Target: "a", UpdatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}
	store.items["recent"] = StickyItem{Target: "b", UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
	store.items["expired"] = StickyItem{Target: "x", ExpiresAt: now.Add(-time.Hour)}
	store.Set("new", "c", time.Hour)
	if len(store.items) != 2 {
		t.Fatalf("wrong size after expiry/eviction: %d", len(store.items))
	}
	for _, id := range []string{"old", "expired"} {
		if _, ok := store.Get(id); ok {
			t.Fatalf("Get(%q) unexpectedly found an evicted/expired session", id)
		}
	}
	for id, want := range map[string]string{"recent": "b", "new": "c"} {
		if got, ok := store.Get(id); !ok || got != want {
			t.Fatalf("Get(%q)=(%q,%v), want (%q,true)", id, got, ok, want)
		}
	}
}

func TestCleanupStickyInvalidUpdateIsNoop(t *testing.T) {
	store := NewStickyStore()
	store.Set("session", "target", time.Hour)
	before := store.items["session"]
	store.Set("session", "", time.Hour)
	store.Set("session", "replacement", 0)
	store.Set("", "replacement", time.Hour)
	if len(store.items) != 1 || !reflect.DeepEqual(store.items["session"], before) {
		t.Fatal("invalid update changed the existing session")
	}
}
