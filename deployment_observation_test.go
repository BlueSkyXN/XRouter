package main

import (
	"context"
	"math"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAutoNodeObservationMatchesPlanningEvidence(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	account := cfg.Accounts["acct-deep"]
	account.RPM = 1
	cfg.Accounts["acct-deep"] = account
	cfg.PrefixCache = PrefixCacheConfig{Enabled: true, MinPrefixChars: 1, PrefixChars: 64, TTLSeconds: 3600, RecencyHalfLifeSec: 86400}
	s := NewServer(cfg)
	body := twoStageBody()
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	route := cfg.Routes["auto"]
	plan := &TypedPlan{Route: &route, controls: XRouterControls{SessionID: "s", Namespace: "app"}}
	s.sticky.Set("s", "fast-replica", time.Minute)
	key, ok := s.prefixBK.PrefixKey(body, APIChat, route, plan.controls)
	if !ok {
		t.Fatal("missing prefix key")
	}
	for _, id := range []string{"fast", "fast-replica", "deep", "dynamic"} {
		s.metrics.RecordResult(context.Background(), "auto", id, UpstreamResult{UpstreamAttempted: true, Status: 200, Duration: 25 * time.Millisecond, TTFT: 5 * time.Millisecond})
		s.prefixBK.Touch(key, id, s.cfg.Runtime.Targets[id], 1024)
	}
	for i := 0; i < circuitFailureThreshold; i++ {
		s.metrics.Record("auto", "fast", 503, time.Millisecond)
	}
	// deep 不在本次范围内；它占用的账号容量和速率仍会影响 fast-replica。
	lease, _, err := s.acquireTargetLease(context.Background(), "deep", APIChat, body, WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	defer s.scheduler.ReleaseLease(lease)
	scope := []string{"fast", "fast-replica", "dynamic"}
	for _, reason := range []string{"account.rate_limit", "breaker.open"} {
		if reason == "breaker.open" {
			s.deployment.health["acct-deep"].RecordFailure(true, time.Minute)
		}
		full := s.routingObservation(route, body, APIChat, plan.controls, "s", nil)
		got := s.autoNodeObservation(plan, body, APIChat, req, scope)
		if len(full.Targets) != 4 || len(full.Cache) != 3 || len(got.Targets) != 3 || len(got.Cache) != 2 || got.Sticky != "fast-replica" {
			t.Fatalf("unexpected observation scope: full=%+v node=%+v", full, got)
		}
		for _, id := range scope {
			if got.Targets[id] != full.Targets[id] || got.Targets[id].TTFTSamples != 1 || math.Abs(got.Cache[id]-full.Cache[id]) > 0.0001 {
				t.Fatalf("%s: full=%+v node=%+v", id, full, got)
			}
		}
		if v := got.Targets["fast-replica"]; v.Inflight != 0 || v.AccountInflight != 1 || v.Unavailable != reason || got.Targets["fast"].Unavailable != "target.circuit_open" {
			t.Fatalf("lost target or shared account state: %+v", got.Targets)
		}
	}
}

// 已排除部署的账号即使正在更新健康状态，也不应阻塞剩余候选的选择。
func TestPickAutoTargetSkipsTriedAccount(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	s := NewServer(cfg)
	body := twoStageBody()
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	decision, err := s.resolve("auto", body, APIChat, req)
	if err != nil {
		t.Fatal(err)
	}
	plan := s.planner.CompileResolvedPlan(decision)
	node := &PlanNode{ModelID: "fast-model", CandidateTargets: []string{"fast", "fast-replica"}}
	other := s.deployment.health["acct-deep"]
	other.mu.Lock()
	defer other.mu.Unlock()
	picked := make(chan string, 1)
	go func() {
		picked <- s.pickAutoTarget(plan, node, APIChat, body, req, map[string]bool{"fast-replica": true}, nil, "")
	}()
	select {
	case id := <-picked:
		if id != "fast" {
			t.Fatalf("picked %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deployment selection blocked on an excluded account")
	}
}

func TestAutoNodeObservationUsesPinnedRevision(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	s := NewServer(cfg)
	old := s.requestView()
	account := cfg.Accounts["acct-fast"]
	account.BaseURL += "/replacement"
	cfg.Accounts["acct-fast"] = account
	if err := s.ApplyManifest(reviewJSON(t, cfg), "replace"); err != nil {
		t.Fatal(err)
	}
	current := s.requestView()
	old.metrics.Record("auto", "fast", 503, time.Second)
	health := old.deployment.health["acct-fast"]
	health.RecordFailure(true, time.Minute)
	observe := func(view *Server) DeploymentEvidence {
		plan := &TypedPlan{}
		req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		return view.autoNodeObservation(plan, twoStageBody(), APIChat, req, []string{"fast"}).Targets["fast"]
	}
	if prev, next := observe(old), observe(current); prev.Failures != 1 || prev.Unavailable != "breaker.open" || next != (DeploymentEvidence{}) {
		t.Fatalf("observations crossed revisions: old=%+v current=%+v", prev, next)
	}
	health.mu.Lock()
	health.CooldownUntil = time.Now().Add(-time.Second)
	health.mu.Unlock()
	if allowed, held := health.BeginAttempt(); !allowed || !held {
		t.Fatal("failed to acquire half-open probe")
	}
	defer health.ReleaseProbe()
	if v := observe(old); v.Unavailable != "" {
		t.Fatalf("observation denied half-open competition: %+v", v)
	}
	if allowed, _ := health.BeginAttempt(); allowed {
		t.Fatal("observation released another attempt's probe")
	}
}
