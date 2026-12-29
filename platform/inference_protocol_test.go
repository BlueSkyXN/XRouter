package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func protocolApplication(t *testing.T, s *Server) string {
	t.Helper()
	seedApplication(t, s)
	w := request(t, s, "POST", "/api/keys", map[string]any{"app_id": "app", "name": "protocol"}, adminLogin(t, s))
	var key map[string]string
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &key) != nil {
		t.Fatal("fixture application Key failed", w.Code)
	}
	s.activeRevision = "rev_test"
	return key["key"]
}

func TestInferenceRejectsExecutionHeadersAndFieldsBeforeCore(t *testing.T) {
	var calls atomic.Int32
	s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(200) }))
	key := protocolApplication(t, s)
	for _, header := range []string{"X-XRouter-Context", "X-XRouter-Target", "X-XRouter-Provider-Key", "X-XRouter-Provider-API-Key-p", "X-XRouter-Route", "X-XRouter-Shadow-Targets", "X-XRouter-Listener-Targets"} {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"service","messages":[]}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set(header, "client-override")
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("client execution header not rejected", header, w.Code)
		}
	}
	for _, extra := range []map[string]any{
		{"xrouter": map[string]any{"target": "target"}}, {"_xrouter_internal_provider_api_keys": map[string]any{"p": "unused"}},
		{"extra_body": map[string]any{"xrouter": map[string]any{"shadow_targets": []any{"outside"}}}},
		{"extra_body": map[string]any{"_xrouter_internal_provider_api_keys": map[string]any{"p": "unused"}}},
	} {
		extra["model"], extra["messages"] = "service", []any{}
		b, _ := json.Marshal(extra)
		r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("client execution fields not rejected", w.Code)
		}
	}
	if calls.Load() != 0 || len(s.inflight) != 0 {
		t.Fatal("rejected control reached Core or reserved capacity")
	}
}

func TestInferenceSignedContextAndProtocolFidelity(t *testing.T) {
	for _, tc := range []struct {
		name, path, input, response string
		status                      int
		stream                      bool
	}{
		{"chat tools vision JSON", "/v1/chat/completions", `{"model":"service","user":"not-an-identity","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/image.png","detail":"low"}}]}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":"auto","response_format":{"type":"json_object"}}`, `{"choices":[{"message":{"role":"assistant","content":null,"refusal":"refused","tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}],"usage":{"total_tokens":7}}`, 200, false},
		{"native state", "/v1/responses", `{"model":"service","input":"hello","previous_response_id":"resp_prior","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"text":{"format":{"type":"json_object"}}}`, `{"id":"resp_next","status":"completed","output":[]}`, 200, false},
		{"chat SSE missing usage", "/v1/chat/completions", `{"model":"service","messages":[],"stream":true}`, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: [DONE]\n\n", 200, true},
		{"native failed SSE", "/v1/responses", `{"model":"service","input":"hello","stream":true}`, "event: response.failed\r\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"fixture\"}}}\r\n\r\n", 200, true},
		{"native SSE error", "/v1/responses", `{"model":"service","input":"hello","stream":true}`, "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"fixture\",\"sequence_number\":1}\n\n", 200, true},
		{"rate limited", "/v1/chat/completions", `{"model":"service","messages":[]}`, `{"error":{"message":"rate limited","type":"rate_limit_error"}}`, 429, false},
		{"Core failure", "/v1/responses", `{"model":"service","input":"hello"}`, `{"error":{"message":"temporarily unavailable"}}`, 503, false},
		{"revision conflict", "/v1/chat/completions", `{"model":"service","messages":[]}`, `{"error":{"code":"revision_conflict","message":"runtime changed"}}`, 409, false},
		{"no redirects", "/v1/chat/completions", `{"model":"service","messages":[]}`, `{"error":{"message":"redirect not followed"}}`, 307, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type observed struct {
				path string
				raw  []byte
				head http.Header
			}
			seen := make(chan observed, 1)
			var calls atomic.Int32
			s := testPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				b, _ := io.ReadAll(r.Body)
				select {
				case seen <- observed{r.URL.Path, b, r.Header.Clone()}:
				default:
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "3")
				w.Header().Set("Location", "/must-not-replay")
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.WriteHeader(tc.status)
				for i := 0; i < len(tc.response); i += 5 {
					w.Write([]byte(tc.response[i:min(i+5, len(tc.response))]))
					w.(http.Flusher).Flush()
				}
			}))
			key := protocolApplication(t, s)
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.input))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+key)
			r.Header.Set("X-Request-ID", "client-request-not-trusted")
			r.Header.Set("X-Session-ID", "client-session")
			w := httptest.NewRecorder()
			s.Routes().ServeHTTP(w, r)
			if w.Code != tc.status || w.Body.String() != tc.response || w.Header().Get("Retry-After") != "3" || calls.Load() != 1 || len(s.inflight) != 0 {
				t.Fatal("inference changed response, replayed, or leaked capacity", w.Code, calls.Load())
			}
			got := <-seen
			var wantBody, gotBody map[string]any
			json.Unmarshal([]byte(tc.input), &wantBody)
			json.Unmarshal(got.raw, &gotBody)
			wantBody["model"] = "route"
			if !reflect.DeepEqual(gotBody, wantBody) || got.path != tc.path || got.head.Get("Authorization") != "Bearer test-data-key" || got.head.Get("X-Request-ID") != "" || got.head.Get("X-Session-ID") != "client-session" {
				t.Fatal("thin proxy changed content or forwarded client identity")
			}
			parts := strings.Split(got.head.Get("X-XRouter-Context"), ".")
			if len(parts) != 2 {
				t.Fatal("missing signed context")
			}
			mac := hmac.New(sha256.New, []byte(s.cfg.SigningKey))
			mac.Write([]byte(parts[0]))
			signature, _ := base64.RawURLEncoding.DecodeString(parts[1])
			b, _ := base64.RawURLEncoding.DecodeString(parts[0])
			var execution map[string]any
			json.Unmarshal(b, &execution)
			digest := sha256.Sum256(got.raw)
			if !hmac.Equal(signature, mac.Sum(nil)) || execution["body_sha256"] != hex.EncodeToString(digest[:]) || execution["app_id"] != "app" || execution["service_id"] != "service" || execution["revision"] != "rev_test" || execution["path"] != tc.path || execution["version"] != "xrouter.context.v1" {
				t.Fatal("incorrect trusted context")
			}
			id, _ := execution["request_id"].(string)
			expires, _ := execution["expires_at"].(float64)
			if !strings.HasPrefix(id, "req_") || w.Header().Get("X-Request-ID") != id || expires <= float64(time.Now().Unix()) || expires > float64(time.Now().Add(5*time.Minute).Unix()) {
				t.Fatal("incorrect request attribution or context lifetime")
			}
		})
	}
}

func TestCollectorPreservesResponseOutcomeWithoutRecounting(t *testing.T) {
	core := &collectorCore{}
	for i, status := range []string{"completed", "failed", "incomplete"} {
		start, end := collectorRecord(2*i+1, status, "started"), collectorRecord(2*i+2, status, "completed")
		end["response_status"] = status
		core.records = append(core.records, start, end)
	}
	s := testPlatform(t, core)
	for i := 0; i < 2; i++ {
		if err := s.collect(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	assertIngestion(t, s, 6, 3, 6, 24)
	for _, status := range []string{"completed", "failed", "incomplete"} {
		var raw string
		if err := s.db.QueryRow("SELECT record FROM attempts WHERE attempt_id=?", status).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var record callRecord
		if json.Unmarshal([]byte(raw), &record) != nil || record.ResponseStatus != status || record.Phase != "completed" || record.Status != 200 {
			t.Fatal("transport and generation outcome were conflated")
		}
	}
}
