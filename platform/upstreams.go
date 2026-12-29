package main

import (
	"net/http"
	"net/url"
)

func (s *Server) capabilities(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	out, code, err := s.core(r.Context(), "GET", "/admin/v1/capabilities", nil)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, code, out)
}

func (s *Server) upstreamResources(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	path := "/admin/v1/" + r.PathValue("resource")
	if r.PathValue("resource") != "accounts" && r.PathValue("resource") != "targets" {
		fail(w, 404, "资源不存在")
		return
	}
	out, status, err := s.core(r.Context(), "GET", path, nil)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, status, out)
}
func (s *Server) discoverModels(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	s.auditedCoreAction(w, r, "discover_models", r.PathValue("id"), "POST", "/admin/v1/accounts/"+url.PathEscape(r.PathValue("id"))+"/discover-models", map[string]any{})
}
func (s *Server) testTarget(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var input struct {
		Confirm bool   `json:"confirm"`
		Kind    string `json:"kind"`
	}
	if decode(w, r, &input) != nil || !input.Confirm {
		fail(w, 400, "请明确确认测试会产生真实模型调用")
		return
	}
	s.auditedCoreAction(w, r, "test_target", r.PathValue("id"), "POST", "/admin/v1/targets/"+url.PathEscape(r.PathValue("id"))+"/test", input)
}
