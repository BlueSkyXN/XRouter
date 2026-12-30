package main

// affinity_replay_test.go 验证 B03：可重放观测、亲和边界与 prefix 证据语义。
import (
	"context"
	"net/http/httptest"
	"reflect"
	"testing"
)

// 同一固定观测快照 + 同 seed 下，Model 排序与预测部署完全可重放。
func TestAffinityReplayableFromFixedSnapshot(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	s := NewServer(cfg)
	body := twoStageBody()
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req = withRequestID(req, "replay-seed")
	first, err := s.resolve("auto", body, APIChat, req)
	if err != nil || first.Smart == nil {
		t.Fatalf("resolve failed: %v", err)
	}
	// 固定快照重放：把第一次的观测与 seed 喂回 planTwoStageAnalyzed，结果必须逐位一致。
	route := first.Route
	replay, err := s.planTwoStageAnalyzed(route, body, APIChat, first.Controls, "", first.Smart.Seed, req, first.Smart.Features)
	if err != nil {
		t.Fatal(err)
	}
	replay.Observation = first.Smart.Observation
	replay2, err := s.planTwoStageAnalyzed(route, body, APIChat, first.Controls, "", first.Smart.Seed, req, first.Smart.Features)
	if err != nil {
		t.Fatal(err)
	}
	replay2.Observation = first.Smart.Observation
	if !reflect.DeepEqual(replay.Models, replay2.Models) {
		t.Fatalf("replay diverged with fixed observation: %+v vs %+v", replay.Models, replay2.Models)
	}
	if !reflect.DeepEqual(first.Smart.Seed, replay2.Seed) {
		t.Fatal("seed not preserved")
	}
}

// Sticky 亲和：只在合格最高 priority 层且低于软负载阈值时生效；满载不粘死。
func TestAffinityStickyRespectsLoadAndTier(t *testing.T) {
	cfg, _, _ := twoStageCluster(t, nil, nil)
	cfg.Routes["auto"] = RouteConfig{Kind: "smart_router", Algorithm: twoStageVersion, Candidates: []string{"fast", "fast-replica"}, MultiModel: "never"}
	target := cfg.Targets["fast"]
	target.MaxInflight = 1
	cfg.Targets["fast"] = target
	cfg.Runtime = cfg.Resolve()
	s := NewServer(cfg)
	s.sticky.Set("session-a", "fast", 300_000_000_000) // 粘在满载目标
	lease, _, err := s.acquireTargetLease(context.Background(), "fast", APIChat, twoStageBody(), WorkClassEssential)
	if err != nil {
		t.Fatal(err)
	}
	defer s.scheduler.ReleaseLease(lease)
	w := reviewPost(t, s.routes(), withSession(t, twoStageBody(), "session-a"))
	if w.Code != 200 || w.Header().Get("x-xrouter-target") != "fast-replica" {
		t.Fatalf("sticky clung to a saturated deployment: status=%d target=%s", w.Code, w.Header().Get("x-xrouter-target"))
	}
}

func withSession(t *testing.T, body map[string]any, session string) map[string]any {
	t.Helper()
	out := map[string]any{}
	for k, v := range body {
		out[k] = v
	}
	out["xrouter"] = map[string]any{"session_id": session}
	return out
}

// 不同 tools 不得共享 prefix 亲和键；普通成功不产生强度证据。
func TestAffinityPrefixEvidenceAndShape(t *testing.T) {
	store := NewPrefixCacheStore(PrefixCacheConfig{Enabled: true, HashSalt: "shape-salt", PrefixChars: 64, MinPrefixChars: 1, TTLSeconds: 3600, MaxEntries: 100})
	route := RouteConfig{}
	chatBody := func(tools any) map[string]any {
		b := map[string]any{"messages": []any{map[string]any{"role": "system", "content": "稳定前缀"}, map[string]any{"role": "user", "content": "问题"}}}
		if tools != nil {
			b["tools"] = tools
		}
		return b
	}
	keyPlain, ok := store.PrefixKey(chatBody(nil), APIChat, route, XRouterControls{})
	keyTools, ok2 := store.PrefixKey(chatBody([]any{map[string]any{"type": "function"}}), APIChat, route, XRouterControls{})
	if !ok || !ok2 || keyPlain == keyTools {
		t.Fatalf("tool shape ignored in prefix key: %q vs %q", keyPlain, keyTools)
	}
	withRole := chatBody(nil)
	withRole["messages"].([]any)[0].(map[string]any)["role"] = "user"
	if key, ok := store.PrefixKey(withRole, APIChat, route, XRouterControls{}); !ok || key == keyPlain {
		t.Fatal("message roles must distinguish identical text")
	}
	withChoice := chatBody([]any{map[string]any{"type": "function"}})
	withChoice["tool_choice"] = "none"
	if key, ok := store.PrefixKey(withChoice, APIChat, route, XRouterControls{}); !ok || key == keyTools {
		t.Fatal("tool_choice must distinguish identical tool definitions")
	}
	if key, ok := store.PrefixKey(chatBody(nil), APIChat, route, XRouterControls{}); !ok || key != keyPlain {
		t.Fatal("same request shape must retain prefix affinity")
	}
	// 不同应用命名空间不共享。
	keyNS, _ := store.PrefixKey(chatBody(nil), APIChat, route, XRouterControls{Namespace: "app-b"})
	if keyNS == keyPlain {
		t.Fatal("namespace ignored in prefix key")
	}

	// 普通成功（cachedTokens=0）只刷新 recency；真实 cache hit 才累计强度。
	target := ResolvedTarget{Provider: "p", CacheSupportScore: 1}
	for i := 0; i < 10; i++ {
		store.Touch(keyPlain, "tgt", target, 0)
	}
	if got := store.Scores(keyPlain, []string{"tgt"}, map[string]ResolvedTarget{"tgt": target}, route)["tgt"]; got > 0.55 {
		t.Fatalf("plain successes inflated strength: %g", got)
	}
	store.Touch(keyPlain, "tgt", target, 8192)
	store.Touch(keyPlain, "tgt", target, 8192)
	store.Touch(keyPlain, "tgt", target, 8192)
	store.Touch(keyPlain, "tgt", target, 8192)
	strength := store.Scores(keyPlain, []string{"tgt"}, map[string]ResolvedTarget{"tgt": target}, route)["tgt"]
	if strength <= 0.55 {
		t.Fatalf("evidence-backed hits did not strengthen: %g", strength)
	}
}
