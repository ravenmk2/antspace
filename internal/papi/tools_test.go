package papi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ravenmk2/antspace/internal/agentcore"
)

func TestPlatformAPIsUseGrantedOperationAndOriginalCall(t *testing.T) {
	var received agentcore.ID
	handler := func(_ context.Context, _ agentcore.ExecutionContext, id agentcore.ID, args json.RawMessage) (json.RawMessage, error) {
		received = id
		return args, nil
	}
	refs := GitLabRefOperations{List: handler, Get: handler, Create: handler, Delete: handler}
	r, err := NewWithOperations(GitOperations{
		Branches: refs, Tags: refs,
		List: handler, Init: handler, Ensure: handler,
		MergeRequests: GitLabMROperations{Create: handler, List: handler, Get: handler, Diff: handler, Update: handler, Merge: handler},
	}, DingTalkOperations{List: handler, Send: handler})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		code, args, effect string
		sandbox            bool
	}{
		{"git_repo.list", `{"project_code":"123"}`, "read", false},
		{"git_repo.init", `{"project_repo_id":"1","path":"repo one"}`, "write", true},
		{"svc_cred.ensure", `{"conn_id":"1"}`, "write", true},
		{"dingtalk_robot.list", `{}`, "read", false},
		{"dingtalk_robot.send", `{"robot_code":"notify","format":"text","body":"完成"}`, "write", false},
		{"gitlab.branch.list", `{"project_repo_id":"1"}`, "read", false},
		{"gitlab.branch.get", `{"project_repo_id":"1","name":"release/candidate"}`, "read", false},
		{"gitlab.branch.create", `{"project_repo_id":"1","name":"release/candidate","ref":"main"}`, "write", false},
		{"gitlab.branch.delete", `{"project_repo_id":"1","name":"release/candidate"}`, "write", false},
		{"gitlab.tag.list", `{"project_repo_id":"1"}`, "read", false},
		{"gitlab.tag.get", `{"project_repo_id":"1","name":"release/candidate"}`, "read", false},
		{"gitlab.tag.create", `{"project_repo_id":"1","name":"release/candidate","ref":"main"}`, "write", false},
		{"gitlab.tag.delete", `{"project_repo_id":"1","name":"release/candidate"}`, "write", false},
		{"gitlab.mr.create", `{"project_repo_id":"1","source_branch":"feature","target_branch":"main","title":"Test"}`, "write", false},
		{"gitlab.mr.list", `{"project_repo_id":"1"}`, "read", false},
		{"gitlab.mr.get", `{"project_repo_id":"1","iid":2}`, "read", false},
		{"gitlab.mr.update", `{"project_repo_id":"1","iid":2,"description":""}`, "write", false},
		{"gitlab.mr.merge", `{"project_repo_id":"1","iid":2,"sha":"0123456789abcdef0123456789abcdef01234567"}`, "write", false},
	} {
		op := r.Operation(test.code)
		if op == nil || op.Effect != test.effect || op.RequiresSandbox() != test.sandbox {
			t.Fatal("incorrect execution contract", test.code)
		}
		grant, ok := r.Freeze(test.code, json.RawMessage(`{}`))
		if !ok {
			t.Fatal(test.code)
		}
		x := agentcore.ExecutionContext{PAPIGrants: []agentcore.PAPIGrant{grant}, Authorization: agentcore.Authorization{AgentScopeKind: "project", AgentScopeID: 7}}
		raw := `{"api":"` + test.code + `","args":` + test.args + `}`
		permit, err := r.Prepare(t.Context(), x, CallTool, raw)
		if err != nil {
			t.Fatal(err)
		}
		received = 0
		out, err := r.Dispatch(t.Context(), x, CallTool, raw, permit, 71)
		if err != nil || received != 71 || string(out) != test.args {
			t.Fatalf("%s: dispatch returned %s, call %d, %v", test.code, out, received, err)
		}
	}
	g, _ := r.Freeze("svc_cred.ensure", json.RawMessage(`{}`))
	x := agentcore.ExecutionContext{PAPIGrants: []agentcore.PAPIGrant{g}}
	for _, args := range []string{`{"conn_id":"1","credential_id":"2"}`, `{"conn_id":"1","user_id":"2"}`, `{"conn_id":"1","path":"/data"}`} {
		if _, err := r.Prepare(t.Context(), x, CallTool, `{"api":"svc_cred.ensure","args":`+args+`}`); err == nil {
			t.Fatal("caller-controlled credential options accepted", args)
		}
	}
}

func TestDingTalkDiscoveryAndScope(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"dingtalk_robot.list", "dingtalk_robot.send"} {
		op := r.Operation(code)
		grant, ok := r.Freeze(code, json.RawMessage(`{}`))
		if !ok || op.RequiresSandbox() || (op.Effect == "write") != (code == "dingtalk_robot.send") {
			t.Fatal(code)
		}
		args := `{"api":"` + code + `","args":` + string(op.ExampleArgs) + `}`
		for _, scope := range []string{"platform", "team", "", "project"} {
			x := agentcore.ExecutionContext{PAPIGrants: []agentcore.PAPIGrant{grant}, Authorization: agentcore.Authorization{AgentScopeKind: scope, AgentScopeID: 7}}
			list, err := r.Dispatch(t.Context(), x, ListTool, `{}`, Authorization{}, 1)
			if err != nil || !strings.Contains(string(list), code) {
				t.Fatalf("discovery %s: %s %v", scope, list, err)
			}
			permit, err := r.Prepare(t.Context(), x, DescTool, args)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.Dispatch(t.Context(), x, DescTool, args, permit, 1); err != nil {
				t.Fatal(err)
			}
			if scope == "project" {
				if _, err = r.Prepare(t.Context(), x, CallTool, args); err != nil {
					t.Fatal(err)
				}
				x.Authorization.AgentScopeID = 0
			}
			bad := `{"api":"` + code + `","args":{"project_id":"7"}}`
			_, err = r.Prepare(t.Context(), x, CallTool, bad)
			var failure *Failure
			if !errors.As(err, &failure) || failure.Code != ProjectAgentRequired {
				t.Fatalf("scope must precede argument validation: %s %v", scope, err)
			}
			if _, err = r.Dispatch(t.Context(), x, CallTool, args, permit, 1); !errors.As(err, &failure) || failure.Code != ProjectAgentRequired {
				t.Fatalf("dispatch scope: %s %v", scope, err)
			}
		}
	}
}

func TestEchoReturnsExactArguments(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	grant, ok := r.Freeze("echo", json.RawMessage(`{}`))
	if !ok {
		t.Fatal("missing echo")
	}
	x := agentcore.ExecutionContext{PAPIGrants: []agentcore.PAPIGrant{grant}}
	for _, args := range []string{`{}`, `{ "n":9007199254740993, "precision": 0.1234567890123456789, "a":[null,true,{"message":"\u4f60好"}] }`, `{"s":"` + strings.Repeat("a", (8<<10)-8) + `"}`} {
		raw := `{"api":"echo","args":` + args + `}`
		permit, err := r.Prepare(t.Context(), x, CallTool, raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.Dispatch(t.Context(), x, CallTool, raw, permit, 1)
		if err != nil || string(got) != args {
			t.Fatalf("echo changed input, length=%d: %v", len(args), err)
		}
	}
	for _, args := range []string{`null`, `[]`, `"string"`, `{"a":[{"x":1,"\u0078":2}]}`, `{"s":"` + strings.Repeat("a", (8<<10)-7) + `"}`} {
		_, err := r.Prepare(t.Context(), x, CallTool, `{"api":"echo","args":`+args+`}`)
		var failure *Failure
		if !errors.As(err, &failure) || failure.Code != InvalidArguments || failure.Field == "" {
			t.Fatalf("invalid arguments accepted or not explained: %v", err)
		}
	}
}

func TestDiscoveryAndExecutionShareFrozenAuthorization(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	const constraints = `{"args_schema":{"properties":{"n":{"type":"integer","minimum":9007199254740993,"enum":[9007199254740993,9007199254740994]}},"required":["n"],"additionalProperties":false}}`
	if _, err = ParseConstraints(json.RawMessage(constraints)); err != nil {
		t.Fatal(err)
	}
	grant, _ := r.Freeze("echo", json.RawMessage(constraints))
	x := agentcore.ExecutionContext{PAPIGrants: []agentcore.PAPIGrant{grant}}
	description, err := r.Prepare(t.Context(), x, DescTool, `{"api":"echo"}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Dispatch(t.Context(), x, DescTool, `{"api":"echo"}`, description, 1)
	if err != nil || !strings.Contains(string(got), `"allOf"`) || !strings.Contains(string(got), `9007199254740993`) || strings.Contains(string(got), `"example_args"`) {
		t.Fatalf("description did not apply the same restriction: %s (%v)", got, err)
	}
	if _, err := r.Prepare(t.Context(), x, CallTool, `{"api":"echo","args":{"n":9007199254740993}}`); err != nil {
		t.Fatal(err)
	}
	_, err = r.Prepare(t.Context(), x, CallTool, `{"api":"echo","args":{"n":9007199254740992}}`)
	var failure *Failure
	if !errors.As(err, &failure) || failure.Field != "/args/n" || failure.Code != InvalidArguments {
		t.Fatalf("numeric constraint error: %v", err)
	}
	empty := agentcore.ExecutionContext{}
	for _, key := range []string{DescTool, CallTool} {
		_, err = r.Prepare(t.Context(), empty, key, `{"api":"echo","args":{}}`)
		if !errors.As(err, &failure) || failure.Code != Unavailable {
			t.Fatalf("missing grant not enforced by %s: %v", key, err)
		}
	}
	x.PAPIGrants[0].Fingerprint = "old"
	_, err = r.Prepare(t.Context(), x, DescTool, `{"api":"echo"}`)
	if !errors.As(err, &failure) || failure.Code != DefinitionChanged {
		t.Fatalf("wrong error after definition change: %v", err)
	}
}

func TestOffsetListingFiltersBeforePaging(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	original := r.Operation("echo")
	for _, code := range []string{"a.unauthorized", "b.echo", "c.echo"} {
		op := *original
		op.Code = code
		r.operations[code] = &op
	}
	r.codes = []string{"a.unauthorized", "b.echo", "c.echo", "echo"}
	grants := make([]agentcore.PAPIGrant, 0, 2)
	for _, code := range []string{"b.echo", "c.echo"} {
		grant, _ := r.Freeze(code, json.RawMessage(`{}`))
		grants = append(grants, grant)
	}
	first := r.list(grants, toolInput{Query: "ECHO", Limit: "1"})
	if len(first.Items) != 1 || first.Items[0].API != "b.echo" || first.NextOffset != 1 {
		t.Fatalf("first page: %#v", first)
	}
	last := r.list(grants, toolInput{Offset: "1.0", Limit: "1"})
	if len(last.Items) != 1 || last.Items[0].API != "c.echo" || last.NextOffset != 0 {
		t.Fatalf("last page: %#v", last)
	}
	if got := r.list(grants, toolInput{Offset: "1000000000000000000000"}); len(got.Items) != 0 || got.Items == nil {
		t.Fatalf("out of range: %#v", got)
	}
}

func TestUnsupportedParameterSchemas(t *testing.T) {
	for _, schema := range []string{`null`, `{"$ref":"https://example.test"}`, `{"type":"string"}`, `{"Minimum":0}`, `{"enum":[]}`, `{"properties":{"value":{"minimum":"7"}}}`} {
		if _, err := ParseConstraints(json.RawMessage(`{"args_schema":` + schema + `}`)); err == nil {
			t.Fatalf("accepted invalid schema: %s", schema)
		}
	}
}
