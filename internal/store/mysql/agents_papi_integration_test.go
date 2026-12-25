package mysql

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/modelcore"
	a "github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/papi"
)

func init() {
	agentIntegrationCases = append(agentIntegrationCases, struct {
		Name string
		Run  func(*testing.T, *agentIntegrationFixture)
	}{"platform_api", agentPAPIIntegration})
}

func agentPAPIIntegration(t *testing.T, f *agentIntegrationFixture) {
	svc := f.Agents
	oldCatalog, oldEpoch, oldPAPI := svc.Catalog, svc.Epoch, svc.PAPI
	t.Cleanup(func() { svc.Catalog, svc.Epoch, svc.PAPI = oldCatalog, oldEpoch, oldPAPI })
	registry, err := papi.New()
	if err != nil {
		t.Fatal(err)
	}
	svc.PAPI, svc.Epoch = registry, "platform-api-integration"
	svc.Catalog.Tool = func(_ context.Context, _ identity.Tx, key string) (*a.ToolDescriptor, error) {
		schema := json.RawMessage(`{"type":"object"}`)
		if key == papi.CallTool {
			schema = json.RawMessage(`{"type":"object","properties":{"api":{"type":"string"},"args":{"type":"object"}},"required":["api","args"],"additionalProperties":false}`)
		}
		return &a.ToolDescriptor{Key: key, Source: a.ToolSource{Kind: "builtin"}, ExecutionClass: "read_only", SupportedPolicies: []string{"allow", "deny", "confirm"}, Availability: a.Availability{Available: true}, Definition: modelcore.Tool{Name: key, InputSchema: schema}}, nil
	}
	agent := runtimeTestAgent(t, f)
	setTool := func(key string) {
		t.Helper()
		bindings, err := svc.GetToolBindings(f.Context, f.AdminToken, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.PutToolBindings(f.Context, f.AdminToken, agent.ID, bindings.Tag, a.ToolBindingsWrite{Items: []a.ToolBindingWrite{{ToolKey: key, Policy: "allow", Constraints: json.RawMessage(`{}`)}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	setTool(papi.CallTool)
	initial, err := svc.GetPAPIGrants(f.Context, f.AdminToken, agent.ID, a.Query{})
	if err != nil || initial.Pagination.Total != len(registry.Codes()) {
		t.Fatalf("catalog: %v (%v)", initial, err)
	}
	issues, err := svc.GetPAPIGrants(f.Context, f.AdminToken, agent.ID, a.Query{Q: "gitlab.issue.", Enabled: new(false)})
	if err != nil || issues.Pagination.Total != 6 {
		t.Fatalf("available Issue operations before granting access: %v (%v)", issues, err)
	}
	const constraints = `{"args_schema":{"properties":{"n":{"minimum":9007199254740993,"maximum":9007199254740993}},"required":["n"]}}`
	granted, err := svc.PutPAPIGrant(f.Context, f.AdminToken, agent.ID, "echo", initial.Tag, a.PAPIGrantWrite{Constraints: json.RawMessage(constraints)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.DeletePAPIGrant(f.Context, f.AdminToken, agent.ID, "echo", initial.Tag)
	modelsExpectCode(t, err, "VERSION_CONFLICT")
	var audits int
	err = f.Store.db.GetContext(f.Context, &audits, `SELECT COUNT(*) FROM audit_event WHERE action='agent.papi_grant.grant' AND target_id=? AND JSON_UNQUOTE(JSON_EXTRACT(detail,'$.api_code'))='echo'`, agent.ID)
	if err != nil || audits != 1 {
		t.Fatalf("grant audit count=%d: %v", audits, err)
	}
	session := runtimeSession(t, f, agent.ID)
	x := runtimeClaim(t, f, session.Configuration.ID, "Echo precise JSON")
	if _, err = svc.DeletePAPIGrant(f.Context, f.AdminToken, agent.ID, "echo", granted.Tag); err != nil {
		t.Fatal(err)
	}
	step, err := svc.PrepareStep(f.Context, x, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range step.Tools {
		if tool.Key == papi.ListTool || tool.Key == papi.DescTool {
			t.Fatalf("unbound tool exposed: %s", tool.Key)
		}
	}
	const echo = `{ "n":9007199254740993, "d":0.1234567890123456789, "nested":[null,true,{"locale":"你好"}] }`
	const args = `{"api":"echo","args":` + echo + `}`
	const invalid = `{"api":"echo","args":"invalid-value"}`
	committed := runtimePreparedAttempt(t, f, x, step, modelcore.Message{Role: "assistant", ToolCalls: []modelcore.ToolCall{
		{ID: "papi-echo", Name: papi.CallTool, Arguments: args},
		{ID: "bad-args", Name: papi.CallTool, Arguments: invalid},
	}})
	blocked, err := svc.PrepareDispatch(f.Context, x.Ref, committed.Calls[1].ID)
	if err != nil || blocked.Kind != "already_completed" || blocked.Completion == nil || blocked.Completion.Status != "blocked" || blocked.Completion.Executed == nil || *blocked.Completion.Executed {
		t.Fatal("invalid call must already have a durable unexecuted result", blocked, err)
	}
	admission, err := svc.PrepareDispatch(f.Context, x.Ref, committed.Calls[0].ID)
	if err != nil || admission.Kind != "execute" || admission.Permit.Call.Call.Arguments != args {
		t.Fatalf("frozen arguments or grant changed: %v (%s)", err, admission.Kind)
	}
	execution, err := svc.AuthorizeExecution(f.Context, x.Ref)
	if err != nil || len(execution.PAPIGrants) != 1 {
		t.Fatalf("run lost frozen grant: %v", err)
	}
	var authority struct {
		Resource papi.Authorization `json:"resource"`
	}
	if err = json.Unmarshal(admission.Permit.Authorization, &authority); err != nil {
		t.Fatal(err)
	}
	result, err := registry.Dispatch(f.Context, execution, papi.CallTool, admission.Permit.Call.Call.Arguments, authority.Resource, admission.Permit.Call.ID)
	if err != nil || string(result) != echo {
		t.Fatalf("exact echo after SQL round trip: %s (%v)", result, err)
	}
	yes := true
	settled, err := svc.CompleteTool(f.Context, x.Ref, agentcore.ToolResult{Call: admission.Permit.Call, Observation: agentcore.DispatchObservation{Status: "succeeded", Executed: &yes, Content: string(result)}})
	if err != nil || settled.Result.Content != echo || settled.Result.Truncated {
		t.Fatal("echo settlement", err)
	}
	history, err := svc.History(f.Context, f.AdminToken, session.Configuration.ID, a.HistoryQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, record := range history.Data.(a.HistoryPage).Records {
		if record.Type == "tool/call" {
			var call struct {
				ProviderCallID string `json:"provider_call_id"`
				ArgumentsText  string `json:"arguments_text"`
			}
			raw, err := json.Marshal(record.Data)
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &call); err != nil {
				t.Fatal(err)
			}
			if call.ProviderCallID == "bad-args" && call.ArgumentsText == invalid {
				continue
			}
			if call.ProviderCallID != "papi-echo" || call.ArgumentsText != args {
				t.Fatal("history lost exact parameters", err)
			}
			seen = true
		}
	}
	if !seen {
		t.Fatal("missing tool intent in history")
	}
	correction, err := svc.PrepareStep(f.Context, x, 2)
	if err != nil {
		t.Fatal(err)
	}
	var feedback string
	for _, message := range correction.Request.Messages {
		if message.Role == "tool" && message.ToolCallID == "bad-args" {
			feedback = message.Content
		}
	}
	if !strings.Contains(feedback, "/args") || !strings.Contains(feedback, "retry") || strings.Contains(feedback, "invalid-value") {
		t.Fatal("missing safe correction details", feedback)
	}
	repaired := runtimePreparedAttempt(t, f, x, correction, modelcore.Message{Role: "assistant", ToolCalls: []modelcore.ToolCall{{ID: "corrected", Name: papi.CallTool, Arguments: args}}})
	fixed, err := svc.PrepareDispatch(f.Context, x.Ref, repaired.Calls[0].ID)
	if err != nil || fixed.Kind != "execute" {
		t.Fatal("corrected call did not pass admission", err, fixed.Kind)
	}
	if _, err = svc.CompleteTool(f.Context, x.Ref, agentcore.ToolResult{Call: fixed.Permit.Call, Observation: agentcore.DispatchObservation{Status: "succeeded", Executed: &yes, Content: "ok"}}); err != nil {
		t.Fatal(err)
	}
	runtimeEnd(t, f, x)
	setTool(papi.ListTool)
	next := runtimeClaim(t, f, session.Configuration.ID, "List preauthorized operations")
	current, err := svc.AuthorizeExecution(f.Context, next.Ref)
	if err != nil || len(current.PAPIGrants) != 0 {
		t.Fatalf("revoked grant was available in next turn: %v", err)
	}
	step, err = svc.PrepareStep(f.Context, next, 1)
	if err != nil {
		t.Fatal(err)
	}
	var listEnabled bool
	for _, tool := range step.Tools {
		listEnabled = listEnabled || tool.Key == papi.ListTool
		if tool.Key == papi.CallTool || tool.Key == papi.DescTool {
			t.Fatalf("unbound tool exposed: %s", tool.Key)
		}
	}
	if !listEnabled {
		t.Fatal("list did not enable independently of grants and call")
	}
	runtimeEnd(t, f, next)
	setTool(papi.CallTool)
	jenkinsReadSettlement(t, f, agent.ID, registry)
}

func jenkinsReadSettlement(t *testing.T, f *agentIntegrationFixture, agentID uint64, registry *papi.Registry) {
	ctx, svc := f.Context, f.Agents
	_, err := f.Store.db.ExecContext(ctx, "INSERT INTO service_connection(service_type,ownership_type,code,name,config,created_by_user_id,created_at,updated_at) SELECT 'jenkins','platform','ci_test','CI Test','{}',id,UTC_TIMESTAMP(3),UTC_TIMESTAMP(3) FROM `user` ORDER BY id LIMIT 1")
	if err != nil {
		t.Fatal(err)
	}
	grants, err := svc.GetPAPIGrants(ctx, f.AdminToken, agentID, a.Query{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.PutPAPIGrant(ctx, f.AdminToken, agentID, "jenkins.queue.get", grants.Tag, a.PAPIGrantWrite{Constraints: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := runtimeSession(t, f, agentID).Configuration.ID
	const args = `{"api":"jenkins.queue.get","args":{"conn":"platform/ci_test","job":"apps/release","queue_id":"731"}}`
	const code = "QUEUE_ITEM_NOT_FOUND"
	failRead := func(status, source string, executed *bool) agentcore.PreparedToolCall {
		t.Helper()
		x := runtimeClaim(t, f, sessionID, "Check queue")
		call := commandDeclare(t, f, x, 1, papi.CallTool, args)
		observation := agentcore.DispatchObservation{Status: status, Executed: executed, Reason: code, Content: "Queue item missing", Diagnostic: &diagnostic.Detail{Source: source, Stage: "execute", Code: code}}
		if _, err := svc.CompleteTool(ctx, x.Ref, agentcore.ToolResult{Call: call, Observation: observation}); err != nil {
			t.Fatal(err)
		}
		runtimeEnd(t, f, x)
		return call
	}
	call := failRead("outcome_unknown", "sandbox", nil)
	repair := func(tx identity.Tx) (agentcore.CommitReceipt, error) {
		return a.ReconcileFailedJenkinsRead(tx, registry, sessionID, uint64(call.ID))
	}
	err = f.Store.Transact(ctx, func(tx identity.Tx) error {
		if _, err := tx.(*identityTx).tx.ExecContext(ctx, "UPDATE agent_tool_call SET authorization_snapshot=JSON_SET(authorization_snapshot,'$.resource.definition_fingerprint','mismatch') WHERE id=?", call.ID); err != nil {
			return err
		}
		_, err := repair(tx)
		return err
	})
	modelsExpectCode(t, err, "JENKINS_READ_NOT_VERIFIED")
	for _, want := range []int{1, 0} {
		var receipt agentcore.CommitReceipt
		err = f.Store.Transact(ctx, func(tx identity.Tx) error {
			var e error
			receipt, e = repair(tx)
			return e
		})
		if err != nil || len(receipt.Ranges) != want {
			t.Fatalf("repair expected %d events, got %v: %v", want, receipt, err)
		}
	}
	if _, err := svc.ConvergeDue(ctx, time.Now().UTC(), 100); err != nil {
		t.Fatal(err)
	}
	var count int
	err = f.Store.db.GetContext(ctx, &count, `SELECT COUNT(*) FROM agent_tool_call c JOIN agent_run r ON r.id=c.run_id
		JOIN agent_event e ON e.session_id=c.session_id AND e.seq=c.last_reconciled_seq
		WHERE c.id=? AND c.status='outcome_unknown' AND c.reconciled_outcome='failed'
		AND e.event_type='tool/reconciled' AND r.settled_at IS NOT NULL`, call.ID)
	if err != nil || count != 1 {
		t.Fatal("missing reconciliation or settlement", count, err)
	}
	failRead("failed", "jenkins", new(true))
	runtimeEnd(t, f, runtimeClaim(t, f, sessionID, "Continue after failed GET"))
}
