package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// 草稿也不能成为明文凭据的旁路存储。
func validatePersistableManifest(manifest map[string]any) error {
	if manifest["schema_version"] != "xrouter/v1" {
		return fmt.Errorf("配置必须声明 schema_version=xrouter/v1")
	}
	if auth, ok := manifest["auth"].(map[string]any); ok {
		if keys, ok := auth["api_keys"].([]any); ok && len(keys) > 0 {
			return fmt.Errorf("数据面 Key 必须使用环境变量引用")
		}
	}
	if accounts, ok := manifest["accounts"].(map[string]any); ok {
		for _, raw := range accounts {
			a, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("账号配置格式无效")
			}
			c, _ := a["credential_ref"].(map[string]any)
			if value, ok := c["value"]; ok && value != nil && value != "" {
				return fmt.Errorf("上游凭据必须使用 env 或 secret 引用")
			}
			if headers, ok := a["headers"].(map[string]any); ok {
				for name := range headers {
					n := strings.ToLower(name)
					if strings.Contains(n, "authorization") || strings.Contains(n, "token") || strings.Contains(n, "secret") || strings.Contains(n, "cookie") || strings.Contains(n, "api-key") || strings.Contains(n, "apikey") {
						return fmt.Errorf("草稿不允许内联认证头")
					}
				}
			}
		}
	}
	return nil
}

func (s *Server) serviceManifest(manifest map[string]any) error {
	services, err := queryMaps(s.db, `SELECT id,route_id,targets,max_calls,max_parallel,max_probe_calls,
		max_background_calls,deadline_ms,max_intermediate_bytes,max_request_cost_milli
		FROM services WHERE enabled=1`)
	if err != nil {
		return err
	}
	compiled := map[string]any{}
	for _, svc := range services {
		var targets []string
		if json.Unmarshal([]byte(svc["targets"].(string)), &targets) != nil {
			return fmt.Errorf("服务目标格式无效")
		}
		spec := map[string]any{"route": svc["route_id"], "targets": targets, "max_calls": svc["max_calls"]}
		for _, key := range []string{"max_parallel", "max_probe_calls", "max_background_calls", "deadline_ms", "max_intermediate_bytes", "max_request_cost_milli"} {
			value, ok := svc[key].(int64)
			if !ok || value < 0 {
				return fmt.Errorf("服务预算 %s 格式无效", key)
			}
			if value > 0 {
				spec[key] = value
			}
		}
		compiled[svc["id"].(string)] = spec
	}
	manifest["services"] = compiled
	return nil
}

func (s *Server) drafts(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if r.Method == "GET" {
		if id := r.PathValue("id"); id != "" {
			var raw, base string
			var version int
			if err := s.db.QueryRow("SELECT manifest,base_revision,version FROM drafts WHERE id=?", id).Scan(&raw, &base, &version); err != nil {
				sqlError(w, err)
				return
			}
			writeJSON(w, 200, map[string]any{"id": id, "version": version, "base_revision": base, "manifest": json.RawMessage(raw)})
			return
		}
		data, err := queryMaps(s.db, "SELECT id,version,base_revision,updated_at FROM drafts ORDER BY updated_at DESC LIMIT 100")
		if err != nil {
			fail(w, 500, "草稿读取失败")
			return
		}
		writeJSON(w, 200, map[string]any{"data": data})
		return
	}
	var in struct {
		ID       string         `json:"id"`
		Version  int            `json:"expected_version"`
		Base     string         `json:"base_revision"`
		Manifest map[string]any `json:"manifest"`
	}
	if decode(w, r, &in) != nil || in.Manifest == nil || in.Base == "" || in.Version < 0 {
		fail(w, 400, "需要草稿、基线版本和预期草稿版本")
		return
	}
	if err := validatePersistableManifest(in.Manifest); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := s.serviceManifest(in.Manifest); err != nil {
		fail(w, 500, "无法固定服务定义")
		return
	}
	b, err := json.Marshal(in.Manifest)
	if err != nil {
		fail(w, 400, "配置无法序列化")
		return
	}
	tx, r := s.beginMutation(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if !requireAdmin(w, r) {
		return
	}
	if in.ID == "" {
		if in.Version != 0 {
			fail(w, 400, "新草稿 expected_version 必须为 0")
			return
		}
		in.ID = randomToken("draft_")
		_, err = tx.Exec("INSERT INTO drafts(id,manifest,updated_at,version,base_revision) VALUES(?,?,?,1,?)", in.ID, string(b), now(), in.Base)
	} else {
		var result sql.Result
		result, err = tx.Exec("UPDATE drafts SET manifest=?,updated_at=?,base_revision=?,version=version+1 WHERE id=? AND version=?", string(b), now(), in.Base, in.ID, in.Version)
		if err == nil {
			n, _ := result.RowsAffected()
			if n != 1 {
				fail(w, 409, "草稿已被其他操作修改，请重新读取")
				return
			}
		}
	}
	if err != nil {
		sqlError(w, err)
		return
	}
	version := in.Version + 1
	if _, err = tx.Exec("INSERT INTO draft_versions(draft_id,version,manifest,base_revision,created_at) VALUES(?,?,?,?,?)", in.ID, version, string(b), in.Base, now()); err != nil {
		sqlError(w, err)
		return
	}
	if !commitMutation(w, tx, currentUser(r), "save_draft", in.ID, AuditDetails{}) {
		return
	}
	writeJSON(w, 200, map[string]any{"id": in.ID, "version": version, "base_revision": in.Base})
}

// 校验和发布使用同一份已保存的服务定义，不重新拼接当前目录。
func (s *Server) loadDraft(id string, version int, expectedBase string) (map[string]any, error) {
	var raw, base string
	var current int
	if err := s.db.QueryRow("SELECT manifest,base_revision,version FROM drafts WHERE id=?", id).Scan(&raw, &base, &current); err != nil {
		return nil, err
	}
	if current != version || base != expectedBase {
		return nil, fmt.Errorf("草稿或运行基线冲突")
	}
	var manifest map[string]any
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}
