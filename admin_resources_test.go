package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAdminResourceDiscoveryAndExplicitTest(t *testing.T) {
	var models, calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-upstream-key" {
			t.Error("upstream credential not used")
		}
		if r.Method == "GET" && r.URL.Path == "/v1/models" {
			models.Add(1)
			w.Write([]byte(`{"data":[{"id":"z"},{"id":"a"},{"id":"a"}]}`))
			return
		}
		calls.Add(1)
		w.Write([]byte(`{"id":"test","choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"total_tokens":2}}`))
	}))
	defer up.Close()
	t.Setenv("RESOURCE_ADMIN", "fake-admin-key")
	t.Setenv("RESOURCE_UPSTREAM", "fake-upstream-key")
	cfg := testConfigWithTarget("t")
	cfg.Admin.APIKeysEnv = "RESOURCE_ADMIN"
	cfg.Server.StateDir = t.TempDir()
	cfg.Journal.Enabled = true
	acc := cfg.Accounts["p-main"]
	acc.BaseURL = up.URL + "/v1"
	acc.Credential = CredentialRef{Env: "RESOURCE_UPSTREAM"}
	cfg.Accounts["p-main"] = acc
	s := NewServer(cfg)
	handler := s.adminRoutes()
	request := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fake-admin-key")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	w := request("/admin/v1/accounts/p-main/discover-models", `{}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var list struct {
		Models []string `json:"models"`
	}
	json.Unmarshal(w.Body.Bytes(), &list)
	if strings.Join(list.Models, ",") != "a,z" {
		t.Fatal(list)
	}
	w = request("/admin/v1/targets/t/test", `{}`)
	if w.Code != 400 || calls.Load() != 0 {
		t.Fatal("test ran without confirmation")
	}
	w = request("/admin/v1/targets/t/test", `{"confirm":true}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if calls.Load() != 1 || models.Load() != 1 {
		t.Fatal("unexpected upstream calls")
	}
	p, err := s.journal.Read(0, 10)
	if err != nil || len(p.Records) != 2 {
		t.Fatal(p, err)
	}
}
