package agents

import (
	"encoding/json"
	"testing"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/papi"
)

func TestCommandReadReconciliationScope(t *testing.T) {
	token := "issued"
	cases := []struct {
		key, class string
		mcp        *uint64
		want       bool
	}{
		{"task_list", "read_only", nil, true},
		{"task_output", "read_only", nil, true},
		{"task_output", "side_effect", nil, false},
		{"task_output", "read_only", new(uint64(1)), false},
		{"task_kill", "side_effect", nil, false},
		{"exec", "side_effect", nil, false},
		{"exec_cred", "side_effect", nil, false},
		{papi.CallTool, "read_only", nil, false},
		{papi.CallTool, "side_effect", nil, false},
	}
	for _, tc := range cases {
		call := ToolCallRow{ToolKey: tc.key, ExecutionClass: tc.class, MCPBindingID: tc.mcp, DispatchToken: &token}
		if got := isCommandRead(&call); got != tc.want {
			t.Errorf("command observer %s/%s (MCP=%t): got %v", tc.key, tc.class, tc.mcp != nil, got)
		}
	}
}

func TestUnresolvedToolLeaseRequirement(t *testing.T) {
	registry, err := papi.New()
	if err != nil {
		t.Fatal(err)
	}
	legacy := func(code string) json.RawMessage {
		t.Helper()
		grant, ok := registry.Freeze(code, nil)
		if !ok {
			t.Fatal("missing operation", code)
		}
		permit, err := registry.Prepare(t.Context(), agentcore.ExecutionContext{PAPIGrants: []agentcore.PAPIGrant{grant}}, papi.DescTool, `{"api":"`+code+`"}`)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]papi.Authorization{"resource": permit})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, tc := range []struct {
		name string
		auth json.RawMessage
		busy bool
	}{
		{"external dispatch", json.RawMessage(`{"requires_sandbox":false}`), false},
		{"sandbox dispatch", json.RawMessage(`{"requires_sandbox":true}`), true},
		{"legacy comment", legacy("gitlab.issue.note.create"), false},
		{"legacy notification", legacy("dingtalk_robot.send"), false},
		{"legacy repository setup", legacy("git_repo.init"), true},
		{"changed definition", json.RawMessage(`{"resource":{"api_code":"gitlab.issue.note.create","definition_fingerprint":"old"}}`), true},
		{"missing dispatch", json.RawMessage(`{}`), true},
		{"invalid flag", json.RawMessage(`{"requires_sandbox":"false"}`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := ToolCallRow{ToolKey: papi.CallTool, AuthorizationSnapshot: tc.auth}
			if got := callHoldsLease(call, registry); got != tc.busy {
				t.Fatalf("holds lease = %v, want %v", got, tc.busy)
			}
		})
	}
}
