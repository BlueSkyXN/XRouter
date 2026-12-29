package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (a *AdminAPI) handleSecrets(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Value string `json:"value"`
	}
	// 上传期间不持有配置锁；只有落盘和引用检查需要与发布串行化。
	if r.Method == http.MethodPost {
		b, err := a.readAdminBody(r)
		if err != nil || decodeAdminJSON(b, &input) != nil {
			writeError(w, 400, "invalid_secret", "expected a secret value")
			return
		}
	}
	a.server.cfgMu.Lock()
	defer a.server.cfgMu.Unlock()
	ss, err := openSecretStore(a.server.cfg)
	if err != nil {
		writeError(w, 400, "secret_store_unavailable", err.Error())
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, err := ss.List()
		if err != nil {
			writeError(w, 500, "secret_store_error", err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"data": items})
	case http.MethodPost:
		m, err := ss.Create(input.Value)
		if err != nil {
			writeError(w, 400, "secret_store_error", err.Error())
			return
		}
		writeJSON(w, 201, m)
	case http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/admin/v1/secrets/")
		if !secretIDPattern.MatchString(id) {
			writeError(w, 400, "invalid_secret", "invalid secret ID")
			return
		}
		// 所有保留 revision 都保护其引用，而不只保护当前版本。
		entries, err := filepath.Glob(filepath.Join(a.server.cfg.Server.StateDir, "revisions", "*.json"))
		if err != nil {
			writeError(w, 500, "secret_store_error", err.Error())
			return
		}
		for _, path := range entries {
			b, err := readConfigFile(path)
			if err != nil {
				writeError(w, 500, "secret_store_error", "cannot inspect retained revisions")
				return
			}
			saved, err := StrictDecodeConfig(b)
			if err != nil {
				writeError(w, 500, "secret_store_error", "cannot decode retained revision")
				return
			}
			// 只检查结构和不可变摘要，不为删除解密旧凭据或依赖旧环境变量。
			saved.applyDefaults()
			if "rev_"+configRevisionDigest(saved)[:12]+".json" != filepath.Base(path) {
				writeError(w, 500, "secret_store_error", "retained revision digest mismatch")
				return
			}
			for _, account := range saved.Accounts {
				if account.Credential.Secret == id {
					writeError(w, 409, "secret_in_use", "a retained revision references this secret")
					return
				}
			}
		}
		for _, account := range a.server.cfg.Accounts {
			if account.Credential.Secret == id {
				writeError(w, 409, "secret_in_use", "active runtime references this secret")
				return
			}
		}
		if err := os.Remove(filepath.Join(ss.dir, id+".json")); err != nil {
			writeError(w, 404, "secret_not_found", "secret not found")
			return
		}
		w.WriteHeader(204)
	default:
		writeError(w, 405, "method_not_allowed", "use GET, POST or DELETE")
	}
}
