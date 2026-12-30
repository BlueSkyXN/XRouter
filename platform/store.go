package main

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
	_ "modernc.org/sqlite"
)

const migration = `
CREATE TABLE IF NOT EXISTS schema_migrations(version INTEGER PRIMARY KEY);
CREATE TABLE IF NOT EXISTS users(id TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, role TEXT NOT NULL CHECK(role IN ('admin','team_admin','member')), enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS sessions(digest TEXT PRIMARY KEY,user_id TEXT NOT NULL REFERENCES users(id),expires_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS teams(id TEXT PRIMARY KEY,name TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,quota INTEGER CHECK(quota>=0));
CREATE TABLE IF NOT EXISTS memberships(user_id TEXT REFERENCES users(id),team_id TEXT REFERENCES teams(id),PRIMARY KEY(user_id,team_id));
CREATE TABLE IF NOT EXISTS projects(id TEXT PRIMARY KEY,team_id TEXT NOT NULL REFERENCES teams(id),name TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,quota INTEGER CHECK(quota>=0));
CREATE TABLE IF NOT EXISTS apps(id TEXT PRIMARY KEY,project_id TEXT NOT NULL REFERENCES projects(id),owner_id TEXT NOT NULL REFERENCES users(id),name TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,quota INTEGER CHECK(quota>=0),max_inflight INTEGER NOT NULL DEFAULT 10 CHECK(max_inflight>0));
CREATE TABLE IF NOT EXISTS services(id TEXT PRIMARY KEY,name TEXT NOT NULL,route_id TEXT NOT NULL,targets TEXT NOT NULL,max_calls INTEGER NOT NULL CHECK(max_calls BETWEEN 1 AND 1024),enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS team_services(team_id TEXT REFERENCES teams(id),service_id TEXT REFERENCES services(id),PRIMARY KEY(team_id,service_id));
CREATE TABLE IF NOT EXISTS app_services(app_id TEXT REFERENCES apps(id),service_id TEXT REFERENCES services(id),PRIMARY KEY(app_id,service_id));
CREATE TABLE IF NOT EXISTS api_keys(id TEXT PRIMARY KEY,app_id TEXT NOT NULL REFERENCES apps(id),name TEXT NOT NULL,prefix TEXT NOT NULL,digest TEXT NOT NULL UNIQUE,enabled INTEGER NOT NULL DEFAULT 1,services TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS attempts(producer_id TEXT NOT NULL,attempt_id TEXT NOT NULL,app_id TEXT NOT NULL,service_id TEXT NOT NULL,request_id TEXT NOT NULL,phase TEXT NOT NULL,total_tokens INTEGER,usage_state TEXT NOT NULL,timestamp TEXT NOT NULL,period TEXT NOT NULL,record TEXT NOT NULL,PRIMARY KEY(producer_id,attempt_id));
CREATE INDEX IF NOT EXISTS attempts_app_period ON attempts(app_id,period);
CREATE TABLE IF NOT EXISTS call_events(producer_id TEXT NOT NULL,sequence INTEGER NOT NULL,record TEXT NOT NULL,PRIMARY KEY(producer_id,sequence));
CREATE TABLE IF NOT EXISTS cursors(producer_id TEXT PRIMARY KEY,sequence INTEGER NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS drafts(id TEXT PRIMARY KEY,manifest TEXT NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS releases(id TEXT PRIMARY KEY,status TEXT NOT NULL,expected_revision TEXT NOT NULL,revision TEXT NOT NULL DEFAULT '',message TEXT NOT NULL DEFAULT '',created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS audit(id INTEGER PRIMARY KEY AUTOINCREMENT,user_id TEXT NOT NULL,action TEXT NOT NULL,object_id TEXT NOT NULL,created_at TEXT NOT NULL);
INSERT OR IGNORE INTO schema_migrations(version) VALUES(1);`

const migration2 = `
ALTER TABLE teams ADD COLUMN max_inflight INTEGER NOT NULL DEFAULT 100 CHECK(max_inflight>0);
ALTER TABLE projects ADD COLUMN max_inflight INTEGER NOT NULL DEFAULT 50 CHECK(max_inflight>0);
ALTER TABLE api_keys ADD COLUMN max_inflight INTEGER NOT NULL DEFAULT 10 CHECK(max_inflight>0);
ALTER TABLE drafts ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE drafts ADD COLUMN base_revision TEXT NOT NULL DEFAULT '';
CREATE TABLE draft_versions(draft_id TEXT NOT NULL REFERENCES drafts(id), version INTEGER NOT NULL, manifest TEXT NOT NULL, base_revision TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY(draft_id,version));
INSERT INTO draft_versions SELECT id,version,manifest,base_revision,updated_at FROM drafts;
ALTER TABLE releases ADD COLUMN operation TEXT NOT NULL DEFAULT 'apply';
ALTER TABLE releases ADD COLUMN draft_id TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN draft_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE releases ADD COLUMN manifest TEXT NOT NULL DEFAULT '{}';
INSERT INTO schema_migrations(version) VALUES(2);`

const migration3 = `
ALTER TABLE releases ADD COLUMN core_operation_id TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN core_receipt TEXT NOT NULL DEFAULT '{}';
CREATE UNIQUE INDEX releases_operation_id ON releases(core_operation_id) WHERE core_operation_id<>'';
INSERT INTO schema_migrations(version) VALUES(3);`

const migration4 = `
ALTER TABLE audit ADD COLUMN outcome TEXT NOT NULL DEFAULT 'legacy';
ALTER TABLE audit ADD COLUMN operation_id TEXT NOT NULL DEFAULT '';
ALTER TABLE audit ADD COLUMN details TEXT NOT NULL DEFAULT '{}';
CREATE INDEX audit_operation_id ON audit(operation_id,id);
CREATE TABLE admin_operations(id TEXT PRIMARY KEY,user_id TEXT NOT NULL,action TEXT NOT NULL,object_id TEXT NOT NULL,status TEXT NOT NULL CHECK(status IN ('unconfirmed','completed','rejected')),http_status INTEGER NOT NULL DEFAULT 0,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);
INSERT INTO schema_migrations(version) VALUES(4);`

const migration5 = `
ALTER TABLE attempts RENAME TO attempts_v4;
CREATE TABLE attempts(id INTEGER PRIMARY KEY AUTOINCREMENT,producer_id TEXT NOT NULL,attempt_id TEXT NOT NULL,app_id TEXT NOT NULL,service_id TEXT NOT NULL,request_id TEXT NOT NULL,phase TEXT NOT NULL,total_tokens INTEGER,usage_state TEXT NOT NULL,timestamp TEXT NOT NULL,period TEXT NOT NULL,record TEXT NOT NULL,UNIQUE(producer_id,attempt_id));
INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) SELECT producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record FROM attempts_v4 ORDER BY rowid;
DROP TABLE attempts_v4;
CREATE INDEX attempts_app_period ON attempts(app_id,period,id);
CREATE INDEX attempts_period ON attempts(period,id);
CREATE INDEX attempts_request ON attempts(request_id,id);
ALTER TABLE cursors ADD COLUMN last_event_at TEXT NOT NULL DEFAULT '';
INSERT INTO schema_migrations(version) VALUES(5);`

const migration6 = `
CREATE TABLE organization_settings(id INTEGER PRIMARY KEY CHECK(id=1),timezone TEXT NOT NULL);
INSERT INTO organization_settings(id,timezone) SELECT 1,'Asia/Shanghai'
WHERE EXISTS(SELECT 1 FROM attempts) OR EXISTS(SELECT 1 FROM call_events) OR EXISTS(SELECT 1 FROM cursors);
INSERT INTO schema_migrations(version) VALUES(6);`

const migration7 = `
CREATE TABLE eval_datasets(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,name TEXT NOT NULL,created_by TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE TABLE eval_samples(id TEXT PRIMARY KEY,dataset_id TEXT NOT NULL,input TEXT NOT NULL,expected TEXT NOT NULL DEFAULT '');
CREATE TABLE eval_runs(id TEXT PRIMARY KEY,dataset_id TEXT NOT NULL,team_id TEXT NOT NULL,service_id TEXT NOT NULL,base_revision TEXT NOT NULL,target_revision TEXT NOT NULL,algorithm TEXT NOT NULL DEFAULT '',status TEXT NOT NULL CHECK(status IN ('running','completed','failed','canceled')),created_by TEXT NOT NULL,created_at TEXT NOT NULL,finished_at TEXT NOT NULL DEFAULT '');
CREATE TABLE eval_results(id TEXT PRIMARY KEY,run_id TEXT NOT NULL,sample_id TEXT NOT NULL,attempt_ids TEXT NOT NULL DEFAULT '[]',output TEXT NOT NULL DEFAULT '',verdict TEXT NOT NULL CHECK(verdict IN ('pending','pass','fail','error')),error TEXT NOT NULL DEFAULT '');
CREATE INDEX eval_runs_team ON eval_runs(team_id,id);
CREATE INDEX eval_results_run ON eval_results(run_id,id);
CREATE UNIQUE INDEX eval_results_run_sample ON eval_results(run_id,sample_id);
INSERT INTO schema_migrations(version) VALUES(7);`

const migration8 = `
CREATE TABLE IF NOT EXISTS usage_summary(period TEXT NOT NULL,team_id TEXT NOT NULL,service_id TEXT NOT NULL,app_id TEXT NOT NULL,attempts INTEGER NOT NULL,known_tokens INTEGER NOT NULL,estimated_tokens INTEGER NOT NULL,estimated_attempts INTEGER NOT NULL DEFAULT 0,unknown_attempts INTEGER NOT NULL,updated_at TEXT NOT NULL,PRIMARY KEY(period,team_id,service_id,app_id));
INSERT INTO schema_migrations(version) VALUES(8);`

// v8 的运行是外部登记，保留原样。只有执行器能写非空 app_id 和 request_id。
const migration9 = `
ALTER TABLE eval_runs ADD COLUMN app_id TEXT NOT NULL DEFAULT '';
ALTER TABLE eval_runs ADD COLUMN error TEXT NOT NULL DEFAULT '';
ALTER TABLE eval_results ADD COLUMN request_id TEXT NOT NULL DEFAULT '';
ALTER TABLE eval_results ADD COLUMN outcome TEXT NOT NULL DEFAULT 'external'
  CHECK(outcome IN ('external','running','answered','failed','canceled','interrupted'));
CREATE UNIQUE INDEX eval_result_request ON eval_results(request_id) WHERE request_id<>'';
CREATE INDEX eval_runs_dataset ON eval_runs(dataset_id,created_at);
CREATE INDEX eval_samples_dataset ON eval_samples(dataset_id);
CREATE TABLE eval_attempts(
  result_id TEXT NOT NULL REFERENCES eval_results(id),
  producer_id TEXT NOT NULL,attempt_id TEXT NOT NULL,work_class TEXT NOT NULL,
  phase TEXT NOT NULL,usage_state TEXT NOT NULL,total_tokens INTEGER,
  PRIMARY KEY(result_id,producer_id,attempt_id)
);
INSERT INTO schema_migrations(version) VALUES(9);`

// 旧服务只有 max_calls，其余限制保持原来的 Core 缺省行为。
const migration10 = `
ALTER TABLE services ADD COLUMN max_parallel INTEGER NOT NULL DEFAULT 0 CHECK(max_parallel BETWEEN 0 AND max_calls);
ALTER TABLE services ADD COLUMN max_probe_calls INTEGER NOT NULL DEFAULT 0 CHECK(max_probe_calls BETWEEN 0 AND max_calls);
ALTER TABLE services ADD COLUMN max_background_calls INTEGER NOT NULL DEFAULT 0 CHECK(max_background_calls BETWEEN 0 AND max_calls);
ALTER TABLE services ADD COLUMN deadline_ms INTEGER NOT NULL DEFAULT 0 CHECK(deadline_ms BETWEEN 0 AND 600000);
ALTER TABLE services ADD COLUMN max_intermediate_bytes INTEGER NOT NULL DEFAULT 0 CHECK(max_intermediate_bytes BETWEEN 0 AND 1073741824);
ALTER TABLE services ADD COLUMN max_request_cost_milli INTEGER NOT NULL DEFAULT 0 CHECK(max_request_cost_milli >= 0);
INSERT INTO schema_migrations(version) VALUES(10);`

func openDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA foreign_keys=ON", "PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000"} {
		if _, err = db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, err
	}
	if _, err = tx.Exec(migration); err != nil {
		tx.Rollback()
		db.Close()
		return nil, err
	}
	var version int
	if err = tx.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&version); err != nil {
		tx.Rollback()
		db.Close()
		return nil, err
	}
	if version > 10 {
		tx.Rollback()
		db.Close()
		return nil, fmt.Errorf("database schema is newer than this Platform")
	}
	if version < 2 {
		if _, err = tx.Exec(migration2); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 3 {
		if _, err = tx.Exec(migration3); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 4 {
		if _, err = tx.Exec(migration4); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 5 {
		if _, err = tx.Exec(migration5); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 6 {
		if _, err = tx.Exec(migration6); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 7 {
		if _, err = tx.Exec(migration7); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 8 {
		if _, err = tx.Exec(migration8); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 9 {
		if _, err = tx.Exec(migration9); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if version < 10 {
		if _, err = tx.Exec(migration10); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
func randomToken(prefix string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}
func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func passwordHash(password string) string {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		panic(err)
	}
	hash := argon2.IDKey([]byte(password), salt, 2, 32*1024, 1, 32)
	return base64.RawStdEncoding.EncodeToString(salt) + "." + base64.RawStdEncoding.EncodeToString(hash)
}
func bootstrapAdmin(db *sql.DB, username, password string) error {
	var n int
	if err := db.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if strings.TrimSpace(username) == "" || len(password) < 12 {
		return fmt.Errorf("initial administrator requires username and a password of at least 12 characters")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := randomToken("usr_")
	if _, err = tx.Exec("INSERT INTO users(id,username,password_hash,role) VALUES(?,?,?,'admin')", id, username, passwordHash(password)); err != nil {
		return err
	}
	if err = recordAudit(tx, User{ID: id}, "bootstrap_admin", id, "committed", "", AuditDetails{}); err != nil {
		return err
	}
	return tx.Commit()
}
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
