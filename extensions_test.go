package main

import (
	"strings"
	"testing"
)

func TestLinkedExtensionsContracts(t *testing.T) {
	registry := linkedExtensions()
	if err := registry.validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		remove func(*staticExtensions)
	}{
		{"provider", func(e *staticExtensions) { e.Provider.Prepare = nil }},
		{"probe", func(e *staticExtensions) { e.Judge.Scores = nil }},
		{"guard", func(e *staticExtensions) { e.Guard.FirstEvent = nil }},
		{"sink", func(e *staticExtensions) { e.NewSink = nil }},
		{"compiler", func(e *staticExtensions) { e.CompileMoV = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := registry
			tc.remove(&copy)
			if err := copy.validate(); err == nil || !strings.Contains(err.Error(), tc.name) {
				t.Errorf("missing component accepted: %v", err)
			}
			if err := linkedExtensions().validate(); err != nil {
				t.Fatal("caller mutated live registry", err)
			}
		})
	}
	if registry.Provider.UsageTotal([]byte(`{}`)) != nil || !registry.Provider.Retryable(429) || registry.Provider.Retryable(400) {
		t.Fatal("provider compatibility lost")
	}
	if registry.Guard.Verdict(raceMetrics{VisibleTokens: 3}, RaceConfig{}) != "unknown" || registry.Guard.FirstEvent(APIChat, "", []byte("{}")) {
		t.Fatal("missing evidence became a pass")
	}
	candidates := []string{"allowed"}
	if got := registry.Judge.Scores([]byte(`{"choices":[{"message":{"content":"{\"target\":\"outside\",\"confidence\":0.9}"}}]}`), candidates); len(got) != 0 {
		t.Fatal("probe expanded scope", got)
	}
	planner := NewPurePlanner(&RuntimeCatalog{}, nil)
	plan := planner.CompileTypedPlan(RouteConfig{Type: "mov", Flow: "parallel_synthesize_v2", References: []string{"a", "b"}, Aggregator: "writer"}, &ModelRoutingResult{}, ModePlan)
	if plan.MaxCalls != 3 || len(plan.Nodes) != 3 || plan.Nodes[2].NodeType != "reduce" {
		t.Fatalf("lost writer or call bound: %+v", plan)
	}
	sink, ok := registry.NewSink().(*BoundedRecordingSink)
	if !ok || sink.capacity != 4096 {
		t.Fatal("expected bounded built-in sink")
	}
}
