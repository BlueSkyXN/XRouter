package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

func (s *Server) core(ctx context.Context, method, path string, input any) (map[string]any, int, error) {
	var body io.Reader
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			return nil, 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.cfg.AdminURL, "/")+path, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.AdminKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("Core 管理请求未获得确定结果")
	}
	defer res.Body.Close()
	if res.StatusCode == 204 {
		return map[string]any{}, 204, nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if err != nil || len(b) > 4<<20 {
		return nil, res.StatusCode, fmt.Errorf("Core 响应超过限制或读取失败")
	}
	var result map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&result) != nil {
		return nil, res.StatusCode, fmt.Errorf("Core 返回非 JSON 响应")
	}
	return result, res.StatusCode, nil
}
func (s *Server) runtimeStatus(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	out, status, err := s.core(r.Context(), "GET", "/admin/v1/runtime/status", nil)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, status, out)
}
func (s *Server) runtimeExport(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	out, status, err := s.core(r.Context(), "GET", "/admin/v1/runtime/export", nil)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, status, out)
}
func (s *Server) secrets(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in any
	if r.Method == "POST" {
		var input struct {
			Value string `json:"value"`
		}
		if decode(w, r, &input) != nil {
			fail(w, 400, "凭据格式错误")
			return
		}
		in = input
		s.auditedCoreAction(w, r, "create_secret", "new", http.MethodPost, "/admin/v1/secrets", in)
		return
	}
	out, status, err := s.core(r.Context(), r.Method, "/admin/v1/secrets", in)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, status, out)
}
func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id := r.PathValue("id")
	s.auditedCoreAction(w, r, "delete_secret", id, http.MethodDelete, "/admin/v1/secrets/"+url.PathEscape(id), nil)
}
func (s *Server) plan(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var input map[string]any
	if decode(w, r, &input) != nil {
		fail(w, 400, "计划请求格式错误")
		return
	}
	out, status, err := s.core(r.Context(), "POST", "/admin/v1/plan", input)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, status, out)
}
func (s *Server) validateManifest(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var manifest map[string]any
	id := r.PathValue("id")
	if id != "" {
		var in struct {
			Version int    `json:"draft_version"`
			Base    string `json:"expected_revision"`
		}
		if decode(w, r, &in) != nil || in.Version <= 0 || in.Base == "" {
			fail(w, 400, "需要草稿版本和预期运行版本")
			return
		}
		var err error
		manifest, err = s.loadDraft(id, in.Version, in.Base)
		if err != nil {
			fail(w, 409, "草稿或运行基线冲突，请重新读取草稿")
			return
		}
	} else if decode(w, r, &manifest) != nil || manifest == nil {
		fail(w, 400, "需要完整 manifest")
		return
	}
	if err := validatePersistableManifest(manifest); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if id == "" {
		if err := s.serviceManifest(manifest); err != nil {
			fail(w, 500, "无法读取服务定义")
			return
		}
	}
	out, status, err := s.core(r.Context(), "POST", "/admin/v1/validate", manifest)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, status, out)
}
func (s *Server) publish(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		Manifest     map[string]any `json:"manifest"`
		Expected     string         `json:"expected_revision"`
		DraftID      string         `json:"draft_id"`
		DraftVersion int            `json:"draft_version"`
	}
	if decode(w, r, &in) != nil || in.Expected == "" {
		fail(w, 400, "需要发布内容和预期运行版本")
		return
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	if !s.allowPublication(w) {
		return
	}
	if in.DraftID != "" {
		if in.Manifest != nil {
			fail(w, 400, "草稿发布不能同时指定另一份 manifest")
			return
		}
		manifest, err := s.loadDraft(in.DraftID, in.DraftVersion, in.Expected)
		if err != nil {
			fail(w, 409, "草稿或运行基线冲突，请重新读取草稿")
			return
		}
		in.Manifest = manifest
	} else {
		if in.Manifest == nil {
			fail(w, 400, "需要完整 manifest")
			return
		}
		if err := s.serviceManifest(in.Manifest); err != nil {
			fail(w, 500, "无法固定服务定义")
			return
		}
	}
	if err := validatePersistableManifest(in.Manifest); err != nil {
		fail(w, 400, err.Error())
		return
	}
	validation, status, err := s.core(r.Context(), "POST", "/admin/v1/validate", in.Manifest)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	if status != 200 || validation["valid"] != true {
		writeJSON(w, 400, validation)
		return
	}
	dgst, _ := validation["revision_digest"].(string)
	if len(dgst) != 64 {
		fail(w, 502, "Core 未返回有效配置摘要")
		return
	}
	manifest := make(map[string]any, len(in.Manifest))
	for k, v := range in.Manifest {
		manifest[k] = v
	}
	delete(manifest, "server")
	delete(manifest, "admin")
	s.executePublication(w, r, "apply", in.Expected, "rev_"+dgst[:12], in.Manifest, in.DraftID, in.DraftVersion,
		map[string]any{"manifest": manifest, "expected_active_revision": in.Expected})
}
func (s *Server) rollback(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		Expected string `json:"expected_revision"`
	}
	if decode(w, r, &in) != nil || in.Expected == "" {
		fail(w, 400, "需要预期运行版本")
		return
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	if !s.allowPublication(w) {
		return
	}
	status, code, err := s.core(r.Context(), "GET", "/admin/v1/runtime/status", nil)
	if err != nil || code != 200 {
		fail(w, 502, "无法读取回滚前驱")
		return
	}
	previous, _ := status["previous_revision"].(string)
	if previous == "" || status["revision_id"] != in.Expected {
		fail(w, 409, "没有有效前驱或运行版本已变化")
		return
	}
	s.executePublication(w, r, "rollback", in.Expected, previous, nil, "", 0, map[string]any{"expected_active_revision": in.Expected})
}
func (s *Server) releases(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	rows, err := queryMaps(s.db, "SELECT * FROM releases ORDER BY created_at DESC LIMIT 100")
	if err != nil {
		fail(w, 500, "读取发布记录失败")
		return
	}
	writeJSON(w, 200, map[string]any{"data": rows})
}
