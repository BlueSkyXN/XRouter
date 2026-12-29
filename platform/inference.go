package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type Service struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Route string `json:"route"`
}
type applicationKey struct {
	ID, AppID, TeamID, ProjectID               string
	Services                                   []string
	MaxInflight                                int
	TeamInflight, ProjectInflight, KeyInflight int
	AppQuota, ProjectQuota, TeamQuota          sql.NullInt64
}

func (s *Server) authorizedServices(ctx context.Context, app string) (map[string]Service, error) {
	return authorizedServices(ctx, s.db, app)
}
func authorizedServices(ctx context.Context, db sqlReader, app string) (map[string]Service, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT s.id,s.name,s.route_id FROM services s JOIN app_services a ON a.service_id=s.id JOIN apps app ON app.id=a.app_id JOIN projects p ON p.id=app.project_id JOIN team_services t ON t.team_id=p.team_id AND t.service_id=s.id WHERE app.id=? AND s.enabled=1`, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Service{}
	for rows.Next() {
		var svc Service
		if err := rows.Scan(&svc.ID, &svc.Name, &svc.Route); err != nil {
			return nil, err
		}
		out[svc.ID] = svc
	}
	return out, rows.Err()
}
func (s *Server) authenticateKey(r *http.Request) (applicationKey, error) {
	return authenticateApplicationKey(s.db, r)
}

func authenticateApplicationKey(db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, r *http.Request) (applicationKey, error) {
	var k applicationKey
	auth := strings.Fields(r.Header.Get("Authorization"))
	if len(auth) != 2 || !strings.EqualFold(auth[0], "Bearer") {
		return k, fmt.Errorf("API Key required")
	}
	var raw string
	err := db.QueryRowContext(r.Context(), `SELECT k.id,k.app_id,p.team_id,p.id,k.services,a.max_inflight,a.quota,p.quota,t.quota,t.max_inflight,p.max_inflight,k.max_inflight FROM api_keys k JOIN apps a ON a.id=k.app_id JOIN projects p ON p.id=a.project_id JOIN teams t ON t.id=p.team_id WHERE k.digest=? AND k.enabled=1 AND a.enabled=1 AND p.enabled=1 AND t.enabled=1`, digest(auth[1])).Scan(&k.ID, &k.AppID, &k.TeamID, &k.ProjectID, &raw, &k.MaxInflight, &k.AppQuota, &k.ProjectQuota, &k.TeamQuota, &k.TeamInflight, &k.ProjectInflight, &k.KeyInflight)
	if err != nil {
		return k, fmt.Errorf("API Key invalid or application disabled")
	}
	if json.Unmarshal([]byte(raw), &k.Services) != nil {
		return k, fmt.Errorf("invalid key scope")
	}
	return k, nil
}
func keyAllows(k applicationKey, service string) bool {
	if len(k.Services) == 0 {
		return true
	}
	for _, x := range k.Services {
		if x == service {
			return true
		}
	}
	return false
}
func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	k, err := s.authenticateKey(r)
	if err != nil {
		fail(w, 401, err.Error())
		return
	}
	services, err := s.authorizedServices(r.Context(), k.AppID)
	if err != nil {
		fail(w, 500, "读取服务失败")
		return
	}
	data := []any{}
	for id := range services {
		if keyAllows(k, id) {
			data = append(data, map[string]any{"id": id, "object": "model", "owned_by": "xrouter-platform"})
		}
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}
func (s *Server) acquire(ctx context.Context, k applicationKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, limit := range s.concurrencyLimits(k) {
		if limit.max > 0 && s.inflight[limit.key] >= limit.max {
			return fmt.Errorf("%s concurrency limit reached", limit.level)
		}
	}
	period := time.Now().In(s.location).Format("2006-01")
	for _, v := range []struct {
		quota         sql.NullInt64
		condition, id string
	}{{k.AppQuota, "a.id=?", k.AppID}, {k.ProjectQuota, "p.id=?", k.ProjectID}, {k.TeamQuota, "p.team_id=?", k.TeamID}} {
		if !v.quota.Valid {
			continue
		}
		var used int64
		if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(SUM(x.total_tokens),0) FROM attempts x JOIN apps a ON a.id=x.app_id JOIN projects p ON p.id=a.project_id WHERE x.usage_state='known' AND x.total_tokens>=0 AND x.period=? AND "+v.condition, period, v.id).Scan(&used); err != nil {
			return fmt.Errorf("usage store unavailable")
		}
		if used >= v.quota.Int64 {
			return fmt.Errorf("known-token monthly soft quota reached")
		}
	}
	for _, limit := range s.concurrencyLimits(k) {
		s.inflight[limit.key]++
	}
	return nil
}

type concurrencyLimit struct {
	key, level string
	max        int
}

func (s *Server) concurrencyLimits(k applicationKey) []concurrencyLimit {
	return []concurrencyLimit{
		{"__global", "global", s.cfg.MaxInflight}, {"team:" + k.TeamID, "team", k.TeamInflight}, {"project:" + k.ProjectID, "project", k.ProjectInflight}, {"app:" + k.AppID, "application", k.MaxInflight}, {"key:" + k.ID, "key", k.KeyInflight},
	}
}
func (s *Server) release(k applicationKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, limit := range s.concurrencyLimits(k) {
		if s.inflight[limit.key] <= 1 {
			delete(s.inflight, limit.key)
		} else {
			s.inflight[limit.key]--
		}
	}
}
func (s *Server) inference(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.RequestTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	controller := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	if err := controller.SetReadDeadline(deadline); err == nil {
		defer func() {
			r.Body.Close()
			controller.SetReadDeadline(time.Time{})
		}()
	}
	k, err := s.authenticateKey(r)
	if err != nil {
		fail(w, 401, err.Error())
		return
	}
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-xrouter-") {
			fail(w, 403, "client execution headers are not allowed")
			return
		}
	}
	var body map[string]any
	if err = decode(w, r, &body); err != nil {
		inferenceBodyError(w, err)
		return
	}
	id, _ := body["model"].(string)
	services, err := s.authorizedServices(ctx, k.AppID)
	if err != nil {
		fail(w, 500, "service authorization unavailable")
		return
	}
	svc, ok := services[id]
	if !ok || !keyAllows(k, id) {
		fail(w, 403, "model service not authorized")
		return
	}
	for key := range body {
		if key == "xrouter" || strings.HasPrefix(key, "_xrouter") {
			fail(w, 403, "execution overrides are not allowed")
			return
		}
	}
	if extra, ok := body["extra_body"].(map[string]any); ok {
		for key := range extra {
			if key == "xrouter" || strings.HasPrefix(key, "_xrouter") {
				fail(w, 403, "execution overrides are not allowed")
				return
			}
		}
	}
	s.mu.Lock()
	revision := s.activeRevision
	s.mu.Unlock()
	if revision == "" {
		fail(w, 503, "Core runtime has not been reconciled")
		return
	}
	if err = s.acquire(ctx, k); err != nil {
		fail(w, 429, err.Error())
		return
	}
	defer s.release(k)
	body["model"] = svc.Route
	payload, err := json.Marshal(body)
	if err != nil {
		fail(w, 400, "invalid request payload")
		return
	}
	requestID := randomToken("req_")
	req, err := s.managedRequest(ctx, managedCall{requestID, k.AppID, id, revision, r.URL.Path}, payload)
	if err != nil {
		fail(w, 502, "Core request creation failed")
		return
	}
	if session := r.Header.Get("X-Session-ID"); len(session) <= 256 {
		req.Header.Set("X-Session-ID", session)
	}
	res, err := s.streamClient.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fail(w, 504, "inference deadline exceeded; request was not retried")
			return
		}
		fail(w, 502, "Core inference unavailable; request was not retried")
		return
	}
	defer res.Body.Close()
	for _, name := range []string{"Content-Type", "X-Request-ID", "X-XRouter-Route", "X-XRouter-Target", "Retry-After"} {
		if v := res.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	w.Header().Set("X-Request-ID", requestID)
	if deadline, ok := ctx.Deadline(); ok {
		if err := controller.SetWriteDeadline(deadline); err == nil {
			defer controller.SetWriteDeadline(time.Time{})
		}
	}
	w.WriteHeader(res.StatusCode)
	// 不缓冲整个 SSE，也不在输出首字节后切换或重放上游。
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := res.Body.Read(buffer)
		if n > 0 {
			if _, err = w.Write(buffer[:n]); err != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if readErr != nil {
			return
		}
	}
}

// 普通代理和显式评测共用同一份签名与 Core 推理身份，不能转发调用者的凭据。
type managedCall struct {
	requestID, appID, serviceID, revision, path string
}

func (s *Server) managedRequest(ctx context.Context, call managedCall, payload []byte) (*http.Request, error) {
	sum := sha256.Sum256(payload)
	execution := map[string]any{"version": "xrouter.context.v1", "request_id": call.requestID, "app_id": call.appID, "service_id": call.serviceID, "revision": call.revision, "expires_at": time.Now().Add(3 * time.Minute).Unix(), "path": call.path, "body_sha256": hex.EncodeToString(sum[:])}
	c, _ := json.Marshal(execution)
	encoded := base64.RawURLEncoding.EncodeToString(c)
	mac := hmac.New(sha256.New, []byte(s.cfg.SigningKey))
	mac.Write([]byte(encoded))
	signature := encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(s.cfg.CoreURL, "/")+call.path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.DataKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-XRouter-Context", signature)
	return req, nil
}
