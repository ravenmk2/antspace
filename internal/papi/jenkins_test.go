package papi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ravenmk2/antspace/internal/agentcore"
)

func TestJenkinsJobContract(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args  string
		valid bool
	}{
		{`{"conn_id":"42","job":"x"}`, true},
		{`{"conn":"platform/ci","job":"x","params":null}`, true},
		{`{"conn_id":"42","conn":"platform/ci","job":"x","params":{}}`, true},
		{`{"conn":"platform/ci","job":"x","params":{"FLAG":"false","TEXT":""}}`, true},
		{`{"job":"x"}`, false}, {`{"job":"x","conn":null}`, false}, {`{"job":"x","conn":""}`, false},
		{`{"job":"x","conn_id":"42","params":{"FLAG":false}}`, false}, {`{"job":"x","conn_id":"42","params":{"FLAG":null}}`, false},
		{`{"job":"x","conn_id":"42","params":{"FLAG":1}}`, false}, {`{"job":"x","conn_id":"42","params":[]}`, false},
	} {
		_, _, err := r.JobCall(json.RawMessage(`{"api":"jenkins.job.build","args":` + tc.args + `}`))
		if (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.args, err)
		}
	}
	if _, _, err := r.JobCall(json.RawMessage(`{"api":"gitlab.tag.delete","args":{}}`)); err == nil {
		t.Error("unexpected job operation")
	}
}
func TestJenkinsConnectionGrantUsesResolvedIdentity(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"conn_id", "conn"} {
		allowed, other := "17", "platform/ci"
		if name == "conn" {
			allowed, other = other, allowed
		}
		grant, ok := r.Freeze("jenkins.job.get", json.RawMessage(`{"args_schema":{"properties":{"job":{},"`+name+`":{"enum":["`+allowed+`"]}},"required":["`+name+`"],"additionalProperties":false}}`))
		if !ok {
			t.Fatal("freeze")
		}
		alias := "conn"
		if name == "conn" {
			alias = "conn_id"
		}
		raw := `{"api":"jenkins.job.get","args":{"job":"x","` + alias + `":"` + other + `"}}`
		exec := agentcore.ExecutionContext{PAPIGrants: []agentcore.PAPIGrant{grant}}
		auth, err := r.PrepareWithConnection(t.Context(), exec, CallTool, raw, func(id, path string) (string, string, error) { return "17", "platform/ci", nil })
		if err != nil || auth.ConnID != "17" || auth.Conn != "platform/ci" {
			t.Fatal(auth, err)
		}
		_, err = r.PrepareWithConnection(t.Context(), exec, CallTool, raw, func(id, path string) (string, string, error) { return "18", "platform/other", nil })
		if err == nil || !strings.Contains(err.Error(), InvalidArguments) {
			t.Fatal("wrong connection passed", err)
		}
	}
}
