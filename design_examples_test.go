package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The teaching config must be accepted by the real strict loader, and all
// sixteen current routes must be both plannable and executable against local
// deterministic responses. This does not assess real model answer quality.
func TestDesignDocumentedRoutes(t *testing.T) {
	t.Setenv("XROUTER_DEMO_ADMIN_KEYS", "demo-admin-key")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		text := "deterministic mock answer with enough visible text"
		if body["model"] == "judge" {
			text = `{"pass":true,"target":"deep","confidence":0.9,"scores":{"deep":0.9}}`
		}
		writeJSON(w, 200, map[string]any{"id": "mock", "object": "chat.completion", "model": body["model"], "choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": text}}}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30}})
	}))
	defer upstream.Close()
	cfg, err := LoadConfig("examples/design/config.mock.json")
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Accounts["mock-local"]
	a.BaseURL = upstream.URL
	cfg.Accounts["mock-local"] = a
	s := NewServer(cfg)
	ids := make([]string, 0, len(cfg.Routes))
	for id := range cfg.Routes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) != 16 {
		t.Fatalf("expected direct + auto + ten MoV + four Race, got %d", len(ids))
	}
	for _, id := range ids {
		t.Run(strings.TrimPrefix(id, "demo/"), func(t *testing.T) {
			path := filepath.Join("examples/design", "chat."+strings.TrimPrefix(id, "demo/")+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(data, &body); err != nil {
				t.Fatal(err)
			}
			if body["model"] != id {
				t.Fatal("example model and route differ")
			}
			plan, _ := StaticPlan(cfg, PlanRequest{ModelID: id, APIKind: APIChat, Body: body, Mode: ModePlan})
			if plan.Err != nil || plan.Plan == nil || len(plan.Plan.Nodes) == 0 || plan.Plan.BoundScope != "core_strategy_only" {
				t.Fatalf("invalid static plan: %+v", plan)
			}
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(data)))
			r.Header.Set("Authorization", "Bearer demo-client-key")
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != 200 || !json.Valid(w.Body.Bytes()) {
				t.Fatalf("%s status=%d body=%s", id, w.Code, w.Body.String())
			}
		})
	}
}
