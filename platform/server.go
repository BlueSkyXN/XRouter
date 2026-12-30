package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

type Settings struct {
	Listen, DBPath, PublicURL, CoreURL, AdminURL, AdminKey, DataKey, SigningKey, AdminUser, AdminPassword string
	Timezone                                                                                              string
	MaxInflight                                                                                           int
	RequestTimeout                                                                                        time.Duration
}
type Server struct {
	loginSlots                               chan struct{}
	db                                       *sql.DB
	cfg                                      Settings
	client                                   *http.Client
	streamClient                             *http.Client
	mu                                       sync.Mutex
	activeRevision, collectorError, lastSync string
	inflight                                 map[string]int
	publishMu                                sync.Mutex
	location                                 *time.Location
	collectMu                                sync.Mutex
	observedJournal                          journalObservation
	observedAt                               string
	evalCancels                              sync.Map // 运行 ID -> context.CancelFunc
}
type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}
type userKey struct{}

func NewServer(cfg Settings) (*Server, error) {
	if cfg.MaxInflight == 0 {
		cfg.MaxInflight = 200
	}
	if cfg.MaxInflight < 1 {
		return nil, fmt.Errorf("global concurrency must be positive")
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 120 * time.Second
	}
	if cfg.RequestTimeout < 0 {
		return nil, fmt.Errorf("request timeout must be positive")
	}
	for _, raw := range []string{cfg.CoreURL, cfg.AdminURL, cfg.PublicURL} {
		u, e := url.Parse(raw)
		if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("configured URLs must be HTTP(S) origins without credentials")
		}
	}
	if cfg.AdminKey == "" || cfg.DataKey == "" || len(cfg.SigningKey) < 32 {
		return nil, fmt.Errorf("Core administrative, inference and signing credentials are required")
	}
	if cfg.Timezone != "" {
		if _, err := loadOrganizationTimezone(cfg.Timezone); err != nil {
			return nil, err
		}
	}
	db, err := openDB(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	loc, err := organizationLocation(db, cfg.Timezone)
	if err != nil {
		db.Close()
		return nil, err
	}
	cfg.Timezone = loc.String()
	if err = bootstrapAdmin(db, cfg.AdminUser, cfg.AdminPassword); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.Exec("UPDATE releases SET status='unconfirmed' WHERE status='publishing'"); err != nil {
		db.Close()
		return nil, err
	}
	if err = interruptEvalRuns(db); err != nil {
		db.Close()
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Server{loginSlots: make(chan struct{}, 4), db: db, cfg: cfg, client: &http.Client{Timeout: 20 * time.Second, Transport: transport, CheckRedirect: noRedirect}, streamClient: &http.Client{Transport: transport, CheckRedirect: noRedirect}, inflight: map[string]int{}, location: loc}, nil
}
func (s *Server) Close() error {
	s.client.CloseIdleConnections()
	s.streamClient.CloseIdleConnections()
	return s.db.Close()
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": message}})
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	deadline, ok := r.Context().Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(deadline); err == nil {
		// 先关闭（必要时排空）body，再清 deadline，避免慢 body 在 Close 时无限等待。
		defer controller.SetReadDeadline(time.Time{})
	} else if !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	defer r.Body.Close()
	if err := r.Context().Err(); err != nil {
		return err
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return fmt.Errorf("Content-Type must be application/json")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("expected one JSON document")
	}
	return r.Context().Err()
}
func currentUser(r *http.Request) User { u, _ := r.Context().Value(userKey{}).(User); return u }
func (s *Server) Routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]bool{"ok": true}) })
	m.HandleFunc("POST /api/login", s.login)
	m.HandleFunc("POST /api/logout", s.withSession(func(w http.ResponseWriter, r *http.Request) {
		tx, r := s.beginMutation(w, r)
		if tx == nil {
			return
		}
		defer tx.Rollback()
		c, _ := r.Cookie("xrouter_session")
		if _, err := tx.Exec("DELETE FROM sessions WHERE digest=?", digest(c.Value)); err != nil {
			fail(w, 500, "无法结束会话")
			return
		}
		if !commitMutation(w, tx, currentUser(r), "logout", currentUser(r).ID, AuditDetails{}) {
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "xrouter_session", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.WriteHeader(204)
	}))
	m.HandleFunc("GET /api/me", s.withSession(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, currentUser(r)) }))
	m.HandleFunc("GET /api/audit", s.withSession(s.auditLog))
	for _, name := range []string{"users", "teams", "projects", "apps", "services"} {
		name := name
		m.HandleFunc("GET /api/"+name, s.withSession(func(w http.ResponseWriter, r *http.Request) { s.listResource(w, r, name) }))
		m.HandleFunc("POST /api/"+name, s.withSession(func(w http.ResponseWriter, r *http.Request) { s.createResource(w, r, name) }))
		m.HandleFunc("PATCH /api/"+name+"/{id}", s.withSession(func(w http.ResponseWriter, r *http.Request) { s.updateResource(w, r, name) }))
	}
	m.HandleFunc("GET /api/memberships", s.withSession(s.listMemberships))
	m.HandleFunc("POST /api/memberships", s.withSession(s.membership))
	m.HandleFunc("GET /api/grants", s.withSession(s.listGrants))
	m.HandleFunc("POST /api/grants", s.withSession(s.grant))
	m.HandleFunc("GET /api/keys", s.withSession(s.listKeys))
	m.HandleFunc("POST /api/keys", s.withSession(s.createKey))
	m.HandleFunc("PATCH /api/keys/{id}", s.withSession(s.updateKey))
	m.HandleFunc("GET /api/usage", s.withSession(s.usage))
	m.HandleFunc("GET /api/runtime", s.withSession(s.runtimeStatus))
	m.HandleFunc("GET /api/runtime/export", s.withSession(s.runtimeExport))
	m.HandleFunc("POST /api/publish", s.withSession(s.publish))
	m.HandleFunc("POST /api/rollback", s.withSession(s.rollback))
	m.HandleFunc("GET /api/releases", s.withSession(s.releases))
	m.HandleFunc("POST /api/releases/{id}/resolve", s.withSession(s.resolveRelease))
	m.HandleFunc("GET /api/capabilities", s.withSession(s.capabilities))
	m.HandleFunc("GET /api/drafts", s.withSession(s.drafts))
	m.HandleFunc("GET /api/drafts/{id}", s.withSession(s.drafts))
	m.HandleFunc("POST /api/drafts", s.withSession(s.drafts))
	m.HandleFunc("POST /api/drafts/{id}/validate", s.withSession(s.validateManifest))
	m.HandleFunc("DELETE /api/keys/{id}", s.withSession(s.deleteKey))
	m.HandleFunc("GET /api/upstreams/{resource}", s.withSession(s.upstreamResources))
	m.HandleFunc("POST /api/accounts/{id}/discover-models", s.withSession(s.discoverModels))
	m.HandleFunc("POST /api/targets/{id}/test", s.withSession(s.testTarget))
	m.HandleFunc("GET /api/secrets", s.withSession(s.secrets))
	m.HandleFunc("GET /api/evaluations", s.withSession(s.evaluations))
	m.HandleFunc("POST /api/evaluations", s.withSession(s.evaluations))
	m.HandleFunc("GET /api/evaluations/{id}", s.withSession(s.evaluations))
	m.HandleFunc("DELETE /api/evaluations/{id}", s.withSession(s.evaluations))
	m.HandleFunc("POST /api/evaluations/{id}/runs", s.withSession(s.evalRunCreate))
	m.HandleFunc("POST /api/evaluations/{id}/preview", s.withSession(s.evalPreview))
	m.HandleFunc("POST /api/evaluations/{id}/execute", s.withSession(s.evalExecute))
	m.HandleFunc("POST /api/eval_runs/{runid}/cancel", s.withSession(s.evalCancel))
	m.HandleFunc("GET /api/eval_runs/{runid}", s.withSession(s.evalRunGet))
	m.HandleFunc("POST /api/eval_runs/{runid}", s.withSession(s.evalRunPost))
	m.HandleFunc("GET /api/retention", s.withSession(s.handleRetention))
	m.HandleFunc("POST /api/retention", s.withSession(s.handleRetention))
	m.HandleFunc("POST /api/secrets", s.withSession(s.secrets))
	m.HandleFunc("DELETE /api/secrets/{id}", s.withSession(s.deleteSecret))
	m.HandleFunc("POST /api/plan", s.withSession(s.plan))
	m.HandleFunc("POST /api/validate", s.withSession(s.validateManifest))
	m.HandleFunc("GET /v1/models", s.models)
	m.HandleFunc("POST /v1/chat/completions", s.inference)
	m.HandleFunc("POST /v1/responses", s.inference)
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "API endpoint not found") })
	m.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "API endpoint not supported") })
	m.Handle("/", webHandler())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Method != "GET" && r.Method != "HEAD" {
			if origin := r.Header.Get("Origin"); origin != "" && origin != strings.TrimRight(s.cfg.PublicURL, "/") {
				fail(w, 403, "不允许跨站管理请求")
				return
			}
		}
		m.ServeHTTP(w, r)
	})
}
func (s *Server) withSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := sessionUser(s.db, r)
		if err != nil {
			fail(w, 401, "登录已失效")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	}
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	select {
	case s.loginSlots <- struct{}{}:
		defer func() { <-s.loginSlots }()
	default:
		fail(w, 429, "登录请求繁忙，请稍后重试")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if decode(w, r, &input) != nil || len(input.Password) > 1024 {
		fail(w, 400, "登录参数无效")
		return
	}
	var u User
	var hash string
	err := s.db.QueryRow("SELECT id,username,role,password_hash FROM users WHERE username=? AND enabled=1", input.Username).Scan(&u.ID, &u.Username, &u.Role, &hash)
	valid := false
	parts := strings.Split(hash, ".")
	if err == nil && len(parts) == 2 {
		salt, e1 := base64.RawStdEncoding.DecodeString(parts[0])
		expected, e2 := base64.RawStdEncoding.DecodeString(parts[1])
		if e1 == nil && e2 == nil && len(salt) == 16 && len(expected) == 32 {
			actual := argon2.IDKey([]byte(input.Password), salt, 2, 32*1024, 1, 32)
			valid = subtle.ConstantTimeCompare(actual, expected) == 1
		}
	}
	if !valid {
		fail(w, 401, "用户名或密码错误")
		return
	}
	token := randomToken("ses_")
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, 500, "无法创建会话")
		return
	}
	defer tx.Rollback()
	if err = tx.QueryRow("SELECT role FROM users WHERE id=? AND enabled=1 AND password_hash=?", u.ID, hash).Scan(&u.Role); err != nil {
		fail(w, 401, "账号状态已变化，请重新登录")
		return
	}
	_, err = tx.Exec("INSERT INTO sessions(digest,user_id,expires_at) VALUES(?,?,?)", digest(token), u.ID, time.Now().Add(12*time.Hour).Unix())
	if err != nil {
		fail(w, 500, "无法创建会话")
		return
	}
	if !commitMutation(w, tx, u, "login", u.ID, AuditDetails{}) {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "xrouter_session", Value: token, Path: "/", HttpOnly: true, Secure: strings.HasPrefix(s.cfg.PublicURL, "https://"), SameSite: http.SameSiteStrictMode, MaxAge: 43200})
	writeJSON(w, 200, u)
}
func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if currentUser(r).Role != "admin" {
		fail(w, 403, "需要平台管理员权限")
		return false
	}
	return true
}
func (s *Server) teamAccess(u User, team string, manage bool) bool {
	return teamAccess(s.db, u, team, manage)
}
func teamAccess(db sqlReader, u User, team string, manage bool) bool {
	if u.Role == "admin" {
		return true
	}
	if manage && u.Role != "team_admin" {
		return false
	}
	var n int
	return db.QueryRow("SELECT count(*) FROM memberships WHERE user_id=? AND team_id=?", u.ID, team).Scan(&n) == nil && n > 0
}
func (s *Server) appAccess(u User, app string) bool {
	return appAccess(s.db, u, app)
}
func appAccess(db sqlReader, u User, app string) bool {
	if u.Role == "admin" {
		return true
	}
	var team, owner string
	if db.QueryRow("SELECT p.team_id,a.owner_id FROM apps a JOIN projects p ON p.id=a.project_id WHERE a.id=?", app).Scan(&team, &owner) != nil {
		return false
	}
	return teamAccess(db, u, team, u.ID != owner)
}
func sqlError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "资源不存在")
	} else {
		fail(w, 400, "数据约束不满足，请检查关联资源和重复名称")
	}
}
