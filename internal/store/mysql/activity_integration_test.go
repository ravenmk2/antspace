package mysql

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/ravenmk2/antspace/internal/agentcore"
	c "github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
)

func verifyProjectActivity(t *testing.T, store *Store, admin, member, visitor *apiClient, adminID, memberID string) {
	ctx := t.Context()
	p := testData(admin.call(t, "POST", "/projects", map[string]any{"code": "activity-test", "name": "动态验收", "admin_user_ids": []string{adminID, memberID}}, 201, nil))
	pid, _ := strconv.ParseUint(p["id"].(string), 10, 64)
	uid, _ := strconv.ParseUint(adminID, 10, 64)
	path := fmt.Sprintf("/projects/%d/activities", pid)
	x := agentcore.ExecutionContext{Ref: agentcore.ExecutionRef{RunID: 99}, Authorization: agentcore.Authorization{AccountID: agentcore.ID(uid), AgentScopeKind: "project", AgentScopeID: agentcore.ID(pid), Grants: []agentcore.ResourceGrant{{Kind: "project", ID: agentcore.ID(pid), Role: "member"}}}}
	if err := store.db.GetContext(ctx, &x.Authorization.AccountVersion, "SELECT auth_version FROM user WHERE id=?", uid); err != nil {
		t.Fatal(err)
	}
	agent, err := store.db.ExecContext(ctx, `INSERT INTO agent(code,name,agent_type,executor_kind,use_policy,scope_kind,scope_id,system_prompt,runtime_policy,created_by_user_id,created_at,updated_at)
 VALUES('feed-test','记录助手','chat','chat_user','scope','project',?,'',JSON_OBJECT(),?,UTC_TIMESTAMP(3),UTC_TIMESTAMP(3))`, pid, uid)
	if err != nil {
		t.Fatal(err)
	}
	agentID, err := agent.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.db.ExecContext(ctx, `INSERT INTO agent_session(agent_id,agent_type,executor_kind,chat_user_id,session_kind,run_as_user_id,title,selected_model_binding_id,created_by_actor_kind,created_by_actor_id,created_at,updated_at,last_activity_at)
 VALUES(?,'chat','chat_user',?,'root',?,'记录',1,'user',?,UTC_TIMESTAMP(3),UTC_TIMESTAMP(3),UTC_TIMESTAMP(3))`, agentID, uid, uid, adminID)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := session.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	x.Ref.SessionID = agentcore.ID(sid)
	publish := func(call agentcore.ID, w c.PublishActivity) (uint64, error) {
		return c.PublishProjectActivity(ctx, func() (identity.Store, error) { return store, nil }, x, call, w)
	}
	w := c.PublishActivity{Title: "发布检查", Details: "**需要确认字段变更**", Level: 30, Target: "agent-sessions/current", Key: "release"}
	id, err := publish(1, w)
	if err != nil {
		t.Fatal(err)
	}
	again, err := publish(2, w)
	if err != nil || id != again {
		t.Fatalf("replay %d: %v", again, err)
	}
	w.Details = "changed"
	if _, err = publish(3, w); err == nil {
		t.Fatal("idempotency conflict accepted")
	}
	w = c.PublishActivity{Title: "构建完成", Target: fmt.Sprintf("projects/%d", pid)}
	id, err = publish(4, w)
	if err != nil {
		t.Fatal(err)
	}
	again, err = publish(4, w)
	if err != nil || id != again {
		t.Fatalf("call replay %d: %v", again, err)
	}
	for _, target := range []string{fmt.Sprintf("projects/%d", pid+1), "agentSessions/1", "job-runs/0", "https://example.com"} {
		if _, err := publish(5, c.PublishActivity{Title: "无效引用", Target: target}); err == nil {
			t.Fatalf("accepted %s", target)
		}
	}
	rows := testData(admin.call(t, "GET", path, nil, 200, nil))["items"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["level"] != float64(20) {
		t.Fatalf("default level or replay: %v", rows)
	}
	rows = testData(admin.call(t, "GET", path+"?min_level=30", nil, 200, nil))["items"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["destination"].(map[string]any)["ref"] != fmt.Sprintf("agent-sessions/%d", sid) {
		t.Fatal("current session not resolved", rows)
	}
	private := testData(member.call(t, "GET", path+"?min_level=30", nil, 200, nil))["items"].([]any)[0].(map[string]any)
	if private["has_target"] != true || private["destination"] != nil {
		t.Fatal("private session exposed", private)
	}
	visitor.call(t, "GET", path, nil, 404, nil)
	admin.call(t, "GET", path+"?min_level=15", nil, 422, nil)
	for i := 0; i < 20; i++ {
		if _, err = publish(agentcore.ID(10+i), c.PublishActivity{Title: "例行检查", Level: 10}); err != nil {
			t.Fatal(err)
		}
	}
	page := testData(admin.call(t, "GET", path, nil, 200, nil))
	rows = page["items"].([]any)
	if len(rows) != 20 || rows[19].(map[string]any)["id"] != page["next_before_id"] {
		t.Fatal("invalid cursor")
	}
	page = testData(admin.call(t, "GET", path+"?before_id="+page["next_before_id"].(string), nil, 200, nil))
	if len(page["items"].([]any)) != 2 || page["next_before_id"] != nil {
		t.Fatal("invalid final page")
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE project SET archived_at=UTC_TIMESTAMP(3) WHERE id=?", pid); err != nil {
		t.Fatal(err)
	}
	if _, err = publish(90, c.PublishActivity{Title: "归档后"}); err == nil {
		t.Fatal("archived project accepted a new activity")
	}
}
