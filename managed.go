package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

type ManagedConfig struct {
	SigningKeyEnv string `json:"signing_key_env"`
}
type ServiceSpec struct {
	Route    string   `json:"route"`
	Targets  []string `json:"targets"`
	MaxCalls int      `json:"max_calls"`

	// 请求预算（xrouter/v1 契约的一部分）。缺省值取 Core 全局默认；
	// 0 表示沿用缺省，不表示无限；signed request 不能扩大服务定义。
	MaxParallel          int   `json:"max_parallel,omitempty"`
	MaxProbeCalls        int   `json:"max_probe_calls,omitempty"`
	MaxBackgroundCalls   int   `json:"max_background_calls,omitempty"`
	DeadlineMS           int   `json:"deadline_ms,omitempty"`
	MaxIntermediateBytes int64 `json:"max_intermediate_bytes,omitempty"`

	// 单请求成本上限，单位为价率货币的毫单位（milli-units）。0 表示不设上限。
	// 价率未知或币种不一致按保守处理：配置上限时拒绝派发，不当作免费。
	MaxRequestCostMilli int64 `json:"max_request_cost_milli,omitempty"`
}

// 签名绑定协议、有效期、版本和请求正文；身份不从普通客户端头推断。
type ManagedContext struct {
	Version    string `json:"version"`
	RequestID  string `json:"request_id"`
	AppID      string `json:"app_id"`
	ServiceID  string `json:"service_id"`
	Revision   string `json:"revision"`
	ExpiresAt  int64  `json:"expires_at"`
	Path       string `json:"path"`
	BodySHA256 string `json:"body_sha256"`
}

func (c Config) validateManaged() []string {
	p := c.servicePublicationProblems()
	if c.Mode != "" && c.Mode != "standalone" && c.Mode != "managed" {
		p = append(p, "mode must be standalone or managed")
	}
	if c.Mode == "managed" {
		if c.Managed.SigningKeyEnv == "" || c.Auth.APIKeysEnv == "" || c.Admin.PlatformKeysEnv == "" || c.Server.StateDir == "" {
			p = append(p, "managed mode requires signing_key_env, auth.api_keys_env, admin.platform_keys_env and server.state_dir")
		}
		if c.Admin.PlatformKeysEnv == c.Auth.APIKeysEnv || c.Admin.PlatformKeysEnv == c.Admin.APIKeysEnv {
			p = append(p, "platform admin identity must use a separate key environment variable")
		}
		data, admin, platform := configuredAPIKeys(c.Auth), configuredAdminKeys(c.Admin), configuredPlatformKeys(c.Admin)
		if keysOverlap(data, platform) || keysOverlap(admin, platform) || keysOverlap(data, admin) {
			p = append(p, "managed inference, admin and platform identities must use distinct key values")
		}
	}
	for id, svc := range c.Services {
		if id == "" {
			p = append(p, "service ID must not be empty")
		}
		if _, ok := c.Routes[svc.Route]; !ok {
			p = append(p, fmt.Sprintf("service %q references missing route", id))
		}
		if len(svc.Targets) == 0 || svc.MaxCalls <= 0 || svc.MaxCalls > 1024 {
			p = append(p, fmt.Sprintf("service %q requires explicit targets and max_calls in 1..1024", id))
		}
		if svc.MaxParallel < 0 || svc.MaxParallel > svc.MaxCalls {
			p = append(p, fmt.Sprintf("service %q max_parallel must be within 0..max_calls", id))
		}
		if svc.MaxProbeCalls < 0 || svc.MaxBackgroundCalls < 0 || svc.MaxProbeCalls > svc.MaxCalls || svc.MaxBackgroundCalls > svc.MaxCalls {
			p = append(p, fmt.Sprintf("service %q probe/background budgets must be within 0..max_calls", id))
		}
		if svc.DeadlineMS > 600000 || svc.DeadlineMS < 0 {
			p = append(p, fmt.Sprintf("service %q deadline_ms must be within 0..600000", id))
		}
		if svc.MaxIntermediateBytes < 0 || svc.MaxIntermediateBytes > 1<<30 {
			p = append(p, fmt.Sprintf("service %q max_intermediate_bytes must be within 0..1GiB", id))
		}
		if svc.MaxRequestCostMilli < 0 {
			p = append(p, fmt.Sprintf("service %q max_request_cost_milli must be non-negative", id))
		}
		for _, target := range svc.Targets {
			if _, ok := c.Targets[target]; !ok {
				p = append(p, fmt.Sprintf("service %q references missing target %q", id, target))
			}
		}
	}
	return p
}

func keysOverlap(a, b map[string]struct{}) bool {
	for key := range a {
		if _, exists := b[key]; exists {
			return true
		}
	}
	return false
}

func (s *Server) authenticateManaged(w http.ResponseWriter, r *http.Request, body map[string]any) (*http.Request, bool) {
	if s.cfg.Mode != "managed" {
		return r, true
	}
	parts := strings.Split(r.Header.Get("X-XRouter-Context"), ".")
	if len(parts) != 2 || len(parts[0]) > 8192 {
		writeError(w, 401, "invalid_context", "signed execution context required")
		return r, false
	}
	key := s.managedKey
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(parts[0]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if len(key) < 32 || err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		writeError(w, 401, "invalid_context", "invalid execution signature")
		return r, false
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	var c ManagedContext
	if err != nil || decodeAdminJSON(data, &c) != nil || c.Version != "xrouter.context.v1" || c.RequestID == "" || c.AppID == "" || c.ServiceID == "" || c.Path != r.URL.Path || c.ExpiresAt <= time.Now().Unix() || c.ExpiresAt > time.Now().Add(5*time.Minute).Unix() {
		writeError(w, 401, "invalid_context", "invalid or expired execution context")
		return r, false
	}
	if c.Revision != s.runtime().RevisionID {
		writeError(w, 409, "revision_conflict", "runtime revision changed before execution")
		return r, false
	}
	b, err := json.Marshal(body)
	sum := sha256.Sum256(b)
	if err != nil || c.BodySHA256 != hex.EncodeToString(sum[:]) {
		writeError(w, 401, "invalid_context", "execution body mismatch")
		return r, false
	}
	svc, ok := s.cfg.Services[c.ServiceID]
	if !ok || getString(body, "model") != svc.Route {
		writeError(w, 403, "service_forbidden", "service does not authorize this route")
		return r, false
	}
	for k := range body {
		if k == "xrouter" || strings.HasPrefix(k, "_xrouter") {
			writeError(w, 403, "override_forbidden", "managed requests cannot override execution resources")
			return r, false
		}
	}
	if extra, ok := body["extra_body"].(map[string]any); ok {
		for k := range extra {
			if k == "xrouter" || strings.HasPrefix(k, "_xrouter") {
				writeError(w, 403, "override_forbidden", "managed requests cannot override execution resources")
				return r, false
			}
		}
	}
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-xrouter-") && !strings.EqualFold(k, "X-XRouter-Context") {
			writeError(w, 403, "override_forbidden", "managed execution header is not allowed")
			return r, false
		}
	}
	s.access = &c
	s.allowedTargets = make(map[string]bool, len(svc.Targets))
	for _, target := range svc.Targets {
		s.allowedTargets[target] = true
	}
	return withRequestID(r, c.RequestID), true
}

func configuredPlatformKeys(c AdminConfig) map[string]struct{} {
	return configuredAPIKeys(AuthConfig{APIKeysEnv: c.PlatformKeysEnv})
}

func managedSigningKey(c Config) ([]byte, error) {
	if c.Mode != "managed" {
		return nil, nil
	}
	key := []byte(os.Getenv(c.Managed.SigningKeyEnv))
	if len(key) < 32 {
		return nil, fmt.Errorf("managed signing key must contain at least 32 bytes")
	}
	if len(configuredAPIKeys(c.Auth)) == 0 || len(configuredPlatformKeys(c.Admin)) == 0 {
		return nil, fmt.Errorf("managed data and platform admin keys must be configured")
	}
	return key, nil
}
