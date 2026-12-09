package agents

import (
	"encoding/json"
	"testing"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/papi"
)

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
