package main

// evaluations_test.go 验证 U05：显式评测数据集、运行登记与版本对照边界、
// 角色权限（admin 全局 / team_admin 本团队 / member 只读）。
import (
	"net/http"
	"strings"
	"testing"
)

func TestEvaluationsLifecycleAndRoles(t *testing.T) {
	s := testPlatform(t, nil)
	admin := adminLogin(t, s)

	// 建团队 + 团队管理员 + 成员。
	if w := request(t, s, "POST", "/api/teams", map[string]any{"name": "eval-team"}, admin); w.Code != 201 && w.Code != 200 {
		t.Fatalf("team create: %d %s", w.Code, w.Body.String())
	}
	var teamID string
	if err := s.db.QueryRow(`SELECT id FROM teams WHERE name='eval-team'`).Scan(&teamID); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "POST", "/api/users", map[string]any{"username": "lead", "password": "lead-password-123", "role": "team_admin"}, admin); w.Code != 201 && w.Code != 200 {
		t.Fatalf("team_admin create: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, s, "POST", "/api/users", map[string]any{"username": "plain", "password": "plain-password-123", "role": "member"}, admin); w.Code != 201 && w.Code != 200 {
		t.Fatalf("member create: %d %s", w.Code, w.Body.String())
	}
	var leadID, memberID string
	if err := s.db.QueryRow(`SELECT id FROM users WHERE username='lead'`).Scan(&leadID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT id FROM users WHERE username='plain'`).Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "POST", "/api/memberships", map[string]any{"user_id": leadID, "team_id": teamID}, admin); w.Code >= 300 {
		t.Fatalf("lead membership: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, s, "POST", "/api/memberships", map[string]any{"user_id": memberID, "team_id": teamID}, admin); w.Code >= 300 {
		t.Fatalf("member membership: %d %s", w.Code, w.Body.String())
	}
	lead := loginAs(t, s, "lead", "lead-password-123")
	member := loginAs(t, s, "plain", "plain-password-123")

	// team_admin 创建数据集。
	w := request(t, s, "POST", "/api/evaluations", map[string]any{
		"team_id": teamID, "name": "smoke-set",
		"samples": []map[string]string{{"input": "2+2=?", "expected": "4"}, {"input": "capital of France", "expected": "Paris"}},
	}, lead)
	if w.Code != 201 {
		t.Fatalf("dataset create: %d %s", w.Code, w.Body.String())
	}
	var datasetID string
	if err := s.db.QueryRow(`SELECT id FROM eval_datasets WHERE name='smoke-set'`).Scan(&datasetID); err != nil {
		t.Fatal(err)
	}
	var sample1, sample2 string
	if err := s.db.QueryRow(`SELECT id FROM eval_samples WHERE dataset_id=? ORDER BY id LIMIT 1`, datasetID).Scan(&sample1); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT id FROM eval_samples WHERE dataset_id=? ORDER BY id DESC LIMIT 1`, datasetID).Scan(&sample2); err != nil {
		t.Fatal(err)
	}

	// member 读取列表：返回本团队数据集且不包含他团队数据集。
	// 回归：SQLite 连接池只有 1 个连接，旧实现迭代 rows 期间嵌套查询会永久死锁。
	if w := request(t, s, "POST", "/api/teams", map[string]any{"name": "other-team"}, admin); w.Code >= 300 {
		t.Fatalf("other team: %d %s", w.Code, w.Body.String())
	}
	var otherTeam string
	if err := s.db.QueryRow(`SELECT id FROM teams WHERE name='other-team'`).Scan(&otherTeam); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "POST", "/api/evaluations", map[string]any{
		"team_id": otherTeam, "name": "other-set", "samples": []map[string]string{{"input": "y"}},
	}, admin); w.Code != 201 {
		t.Fatalf("other dataset create: %d %s", w.Code, w.Body.String())
	}
	var otherDataset string
	if err := s.db.QueryRow(`SELECT id FROM eval_datasets WHERE name='other-set'`).Scan(&otherDataset); err != nil {
		t.Fatal(err)
	}
	w = request(t, s, "GET", "/api/evaluations", nil, member)
	if w.Code != 200 {
		t.Fatalf("member eval list: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), datasetID) || strings.Contains(w.Body.String(), otherDataset) {
		t.Fatalf("member list scoping wrong: %s", w.Body.String())
	}

	// member 不能创建；可读取本团队数据集。
	if w := request(t, s, "POST", "/api/evaluations", map[string]any{"team_id": teamID, "name": "nope", "samples": []map[string]string{{"input": "x"}}}, member); w.Code != 403 {
		t.Fatalf("member dataset create: %d", w.Code)
	}
	if w := request(t, s, "GET", "/api/evaluations/"+datasetID, nil, member); w.Code != 200 {
		t.Fatalf("member dataset read: %d %s", w.Code, w.Body.String())
	}

	// 运行必须引用真实存在服务和 active revision；伪造引用被拒绝。
	if _, err := s.db.Exec(`INSERT INTO services(id,name,route_id,targets,max_calls) VALUES('service','Svc','route-eval','[]',16)`); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "POST", "/api/evaluations/"+datasetID+"/runs", map[string]any{"service_id": "no_such_service", "target_revision": "rev_test_1"}, lead); w.Code != 400 {
		t.Fatalf("unknown service accepted: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, s, "POST", "/api/evaluations/"+datasetID+"/runs", map[string]any{"service_id": "service", "target_revision": "rev_does_not_exist"}, lead); w.Code != 400 {
		t.Fatalf("fake revision accepted: %d %s", w.Code, w.Body.String())
	}
	// 造一条 active release 记录。
	if _, err := s.db.Exec(`INSERT INTO releases(id,status,expected_revision,revision,created_at,operation,draft_id,draft_version,manifest,core_operation_id) VALUES('rel1','active','','rev_test_1',?, '', '', 0, '{}', '')`, nowRFC3339()); err != nil {
		t.Fatal(err)
	}
	w = request(t, s, "POST", "/api/evaluations/"+datasetID+"/runs", map[string]any{"service_id": "service", "target_revision": "rev_test_1", "algorithm": "two_stage_v1"}, lead)
	if w.Code != 201 {
		t.Fatalf("run create: %d %s", w.Code, w.Body.String())
	}
	var runID string
	if err := s.db.QueryRow(`SELECT id FROM eval_runs WHERE dataset_id=?`, datasetID).Scan(&runID); err != nil {
		t.Fatal(err)
	}

	// 结果录入必须关联真实样本与已归集尝试；同一样本只允许一条结果。
	if _, err := s.db.Exec("INSERT INTO projects(id,team_id,name) VALUES('eval_project',?,'evaluation')", teamID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO apps(id,project_id,owner_id,name) VALUES('app','eval_project',?,'evaluation')", memberID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"att_1", "att_2"} {
		if _, err := s.db.Exec(`INSERT INTO attempts(producer_id,attempt_id,app_id,service_id,request_id,phase,total_tokens,usage_state,timestamp,period,record) VALUES('p1',?,'app','service','req','completed',10,'known',?,?,'{"runtime_revision":"rev_test_1","work_class":"essential"}')`,
			id, nowRFC3339(), timeNowPeriod()); err != nil {
			t.Fatal(err)
		}
	}
	if w := request(t, s, "POST", "/api/eval_runs/"+runID, map[string]any{"sample_id": sample1, "attempt_ids": []string{"att_1", "att_2"}, "output": "4", "verdict": "pass"}, lead); w.Code != 201 {
		t.Fatalf("result record: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, s, "POST", "/api/eval_runs/"+runID, map[string]any{"sample_id": "s_missing", "verdict": "pass"}, lead); w.Code != 400 {
		t.Fatalf("foreign sample accepted: %d", w.Code)
	}
	if w := request(t, s, "POST", "/api/eval_runs/"+runID, map[string]any{"sample_id": sample2, "attempt_ids": []string{"att_missing"}, "verdict": "pass"}, lead); w.Code != 400 {
		t.Fatalf("unknown attempt accepted: %d", w.Code)
	}
	if w := request(t, s, "POST", "/api/eval_runs/"+runID, map[string]any{"sample_id": sample1, "verdict": "pass"}, lead); w.Code != 409 {
		t.Fatalf("duplicate result accepted: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, s, "POST", "/api/eval_runs/"+runID, map[string]any{"sample_id": "s2", "verdict": "bogus"}, lead); w.Code != 400 {
		t.Fatalf("bogus verdict accepted: %d", w.Code)
	}
	w = request(t, s, "GET", "/api/eval_runs/"+runID, nil, member)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "pass") || !strings.Contains(w.Body.String(), `"known_tokens":20`) || !strings.Contains(w.Body.String(), `"source":"external"`) {
		t.Fatalf("member run read: %d %s", w.Code, w.Body.String())
	}

	// 删除数据集：成员禁止，team_admin 允许。
	if w := request(t, s, "DELETE", "/api/evaluations/"+datasetID, nil, member); w.Code != 403 {
		t.Fatalf("member delete: %d", w.Code)
	}
	// 重新登录 admin 清理（team_admin 同团队允许删除）。
	if w := request(t, s, "DELETE", "/api/evaluations/"+datasetID, nil, lead); w.Code != 204 {
		t.Fatalf("lead delete: %d", w.Code)
	}
	if w := request(t, s, "GET", "/api/evaluations/"+datasetID, nil, lead); w.Code != 404 {
		t.Fatalf("deleted dataset still readable: %d", w.Code)
	}
	_ = http.StatusOK
}

func loginAs(t *testing.T, s *Server, username, password string) *http.Cookie {
	t.Helper()
	w := request(t, s, "POST", "/api/login", map[string]string{"username": username, "password": password}, nil)
	if w.Code != 200 {
		t.Fatalf("login %s: %d %s", username, w.Code, w.Body.String())
	}
	return w.Result().Cookies()[0]
}

// 已结束的评测运行不可再追加结果。
func TestEvalRunResultsImmutableAfterFinish(t *testing.T) {
	s := testPlatform(t, nil)
	admin := adminLogin(t, s)
	if w := request(t, s, "POST", "/api/teams", map[string]any{"name": "fin-team"}, admin); w.Code >= 300 {
		t.Fatalf("team: %d", w.Code)
	}
	var teamID string
	s.db.QueryRow(`SELECT id FROM teams WHERE name='fin-team'`).Scan(&teamID)
	if w := request(t, s, "POST", "/api/evaluations", map[string]any{
		"team_id": teamID, "name": "fin-set", "samples": []map[string]string{{"input": "x"}},
	}, admin); w.Code != 201 {
		t.Fatalf("dataset: %d %s", w.Code, w.Body.String())
	}
	var datasetID string
	s.db.QueryRow(`SELECT id FROM eval_datasets WHERE name='fin-set'`).Scan(&datasetID)
	if _, err := s.db.Exec(`INSERT INTO services(id,name,route_id,targets,max_calls) VALUES('service','Svc','route-fin','[]',16)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO releases(id,status,expected_revision,revision,created_at,operation,draft_id,draft_version,manifest,core_operation_id) VALUES('relf','active','','rev_fin',?, '', '', 0, '{}', '')`, nowRFC3339()); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "POST", "/api/evaluations/"+datasetID+"/runs", map[string]any{"service_id": "service", "target_revision": "rev_fin"}, admin); w.Code != 201 {
		t.Fatalf("run: %d %s", w.Code, w.Body.String())
	}
	var runID string
	s.db.QueryRow(`SELECT id FROM eval_runs WHERE dataset_id=?`, datasetID).Scan(&runID)
	if _, err := s.db.Exec(`UPDATE eval_runs SET status='completed' WHERE id=?`, runID); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "POST", "/api/eval_runs/"+runID, map[string]any{"sample_id": "s1", "verdict": "pass"}, admin); w.Code != 409 {
		t.Fatalf("finished run accepted results: %d", w.Code)
	}
}
