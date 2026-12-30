package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type ConsoleConfig struct {
	Enabled     bool   `json:"enabled"`
	PasswordEnv string `json:"password_env"`
}

// Console 会话只保存短期随机 cookie；浏览器不接触 Core Admin bearer。
func (s *Server) consoleHandler(admin *AdminAPI) http.Handler {
	var mu sync.Mutex
	sessions := map[string]time.Time{}
	password := sha256.Sum256([]byte(os.Getenv(s.cfg.Console.PasswordEnv)))
	available := os.Getenv(s.cfg.Console.PasswordEnv) != "" && len(admin.adminKeys) > 0
	adminKey := ""
	for key := range admin.adminKeys {
		adminKey = key
		break
	}
	routes := admin.Routes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/console/api/") {
			w.Header().Set("Cache-Control", "no-store")
			if r.Method != "GET" {
				if origin := r.Header.Get("Origin"); origin != "" {
					u, err := url.Parse(origin)
					if err != nil || u.Host != r.Host {
						writeError(w, 403, "origin_forbidden", "cross-origin console request denied")
						return
					}
				}
			}
			if r.URL.Path == "/console/api/login" {
				if r.Method != "POST" || !available {
					writeError(w, 403, "console_unavailable", "console authentication is not configured")
					return
				}
				var input struct {
					Password string `json:"password"`
				}
				b, err := readLimitedResponseBody(r.Body, 4096)
				if err != nil || decodeAdminJSON(b, &input) != nil {
					writeError(w, 400, "invalid_login", "invalid login request")
					return
				}
				sum := sha256.Sum256([]byte(input.Password))
				if subtle.ConstantTimeCompare(sum[:], password[:]) != 1 {
					writeError(w, 401, "unauthorized", "invalid console password")
					return
				}
				token := randomID("console_")
				mu.Lock()
				for k, expiry := range sessions {
					if time.Now().After(expiry) {
						delete(sessions, k)
					}
				}
				if len(sessions) >= 128 {
					mu.Unlock()
					writeError(w, 429, "session_limit", "too many console sessions")
					return
				}
				sessions[token] = time.Now().Add(time.Hour)
				mu.Unlock()
				http.SetCookie(w, &http.Cookie{Name: "xrouter_console", Value: token, Path: "/console", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil, MaxAge: 3600})
				writeJSON(w, 200, map[string]bool{"ok": true})
				return
			}
			cookie, err := r.Cookie("xrouter_console")
			if err != nil {
				writeError(w, 401, "unauthorized", "console login required")
				return
			}
			mu.Lock()
			expiry, ok := sessions[cookie.Value]
			mu.Unlock()
			if !ok || time.Now().After(expiry) {
				writeError(w, 401, "unauthorized", "console session expired")
				return
			}
			if r.URL.Path == "/console/api/logout" {
				if r.Method != http.MethodPost {
					writeError(w, 405, "method_not_allowed", "use POST")
					return
				}
				mu.Lock()
				delete(sessions, cookie.Value)
				mu.Unlock()
				w.WriteHeader(204)
				return
			}
			// Console 会话始终是技术管理身份，不能因部署时误用相同 Key 而升级为 Platform writer。
			if s.runtime().Config.Mode == "managed" && r.Method != http.MethodGet &&
				!(r.Method == http.MethodPost && (r.URL.Path == "/console/api/plan" || r.URL.Path == "/console/api/validate")) {
				writeError(w, 403, "managed_read_only", "managed Console is read-only; publish and probe through Platform")
				return
			}
			clone := r.Clone(r.Context())
			u := *r.URL
			u.Path = "/admin/v1/" + strings.TrimPrefix(r.URL.Path, "/console/api/")
			clone.URL = &u
			clone.Header.Set("Authorization", "Bearer "+adminKey)
			routes.ServeHTTP(w, clone)
			return
		}
		consoleAssets().ServeHTTP(w, r)
	})
}
