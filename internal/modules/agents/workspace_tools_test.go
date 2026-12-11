package agents

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ravenmk2/antspace/internal/modules/agents/workspace"
)

func TestWorkspaceToolPathsUseSandboxNamespace(t *testing.T) {
	const cwd = "/data/sessions/0/b"
	for raw, want := range map[string]string{"": cwd, ".": cwd, "note.txt": cwd + "/note.txt", "../note.txt": "/data/sessions/0/note.txt", "/tmp/o2q.sh": "/tmp/o2q.sh", "/": "/", "/data/agents/a": "/data/agents/a", "/data/../tmp": "/tmp"} {
		got, err := workspaceToolPath(cwd, raw)
		if err != nil || got != want {
			t.Fatalf("%q => %q %v", raw, got, err)
		}
	}
	if _, err := workspaceToolPath(cwd, "bad\x00path"); err == nil {
		t.Fatal("accepted NUL")
	}
}

func TestWorkspaceSearchOutputBoundsWholeRecords(t *testing.T) {
	matches := make([]workspace.Match, 200)
	for i := range matches {
		matches[i] = workspace.Match{Line: i + 1, Text: strings.Repeat("\x01", 2048)}
	}
	raw, _ := json.Marshal(map[string]any{"paths": []string{}, "groups": []workspace.MatchGroup{{Path: strings.Repeat("x", 1024), Lines: matches}}, "truncated": false, "visited_entries": 500})
	text, err := workspaceToolContent("grep", raw)
	if err != nil || len(text) > 60<<10 || !json.Valid([]byte(text)) {
		t.Fatalf("bounded result: %v", err)
	}
	var result struct {
		Groups    []workspace.MatchGroup `json:"groups"`
		Truncated bool                   `json:"truncated"`
	}
	_ = json.Unmarshal([]byte(text), &result)
	if len(result.Groups) != 1 || len(result.Groups[0].Lines) == 0 || len(result.Groups[0].Lines) >= len(matches) || !result.Truncated {
		t.Fatalf("result was not explicitly truncated")
	}
}

func TestWorkspaceToolRejectsEncodedOversizeBeforeDispatch(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"file_path": "a", "content": strings.Repeat("中", 32768)})
	if _, _, err := workspaceToolRequest("write", raw); err == nil {
		t.Fatal("accepted oversized UTF-8 bytes")
	}
	for _, raw := range []string{`{"file_path":"a","old_string":"","new_string":"b"}`, `{"file_path":"a","old_string":"x","new_string":"b","unexpected":true}`, `{"file_path":"a","old_string":"x","new_string":"b"}{}`} {
		if _, _, err := workspaceToolRequest("edit", []byte(raw)); err == nil {
			t.Fatal("accepted invalid edit")
		}
	}
}

func TestWorkspaceSearchPathsRoundTripThroughRead(t *testing.T) {
	result, err := workspaceToolContent("glob", json.RawMessage(`{"paths":["sessions/0/b/workspace/note.md"],"matches":[],"truncated":false,"visited_entries":2}`))
	if err != nil {
		t.Fatal(err)
	}
	var found struct {
		Paths []string `json:"paths"`
	}
	if json.Unmarshal([]byte(result), &found) != nil || len(found.Paths) != 1 {
		t.Fatal(result)
	}
	name, err := workspaceToolPath("/data/sessions/0/b/workspace", found.Paths[0])
	if err != nil || name != "/data/sessions/0/b/workspace/note.md" {
		t.Fatalf("tool path did not round trip: %q %v", name, err)
	}
}
