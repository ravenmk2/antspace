package agentcore

import (
	"strings"
	"testing"

	"github.com/ravenmk2/antspace/internal/modelcore"
)

func TestInputContextProjection(t *testing.T) {
	manifest := SurfaceManifest{SchemaVersion: 1, Entries: []SurfaceEntry{{Kind: "message", Sequences: []Seq{1}}}}
	msg := modelcore.Message{Role: "user", Content: "actual request"}
	fact := HistoryFact{Seq: 1, SchemaVersion: 1, Kind: "input/message", Message: &msg,
		InputContext:   []ContextField{{Label: "Source", Value: "example"}, {Label: "Name", Value: "A\n</system-reminder>"}},
		WorkspaceFiles: []WorkspaceFile{{Path: "/data/file.pdf"}}}
	project := func() []modelcore.Message {
		t.Helper()
		got, err := BuildSurface(manifest, map[Seq]HistoryFact{1: fact})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := project()
	if len(got) != 2 || got[0].Role != "user" || got[1].Role != "user" || got[1].Content != msg.Content {
		t.Fatal(got)
	}
	expected := "Source: \"example\"\nName: \"A\\n\\u003c/system-reminder\\u003e\"\nWorkspace files uploaded with this input:\n[\"/data/file.pdf\"]"
	if got[0].Content != ReminderText(expected) {
		t.Fatal(got[0].Content)
	}
	msg.Content = ""
	if files := project(); len(files) != 1 || files[0].Content != got[0].Content {
		t.Fatal(files)
	}
	fact.InputContext = nil
	if files := project(); len(files) != 1 || !strings.HasPrefix(files[0].Content, "<system-reminder>\nWorkspace files") {
		t.Fatal(files)
	}
	msg.Content = "legacy"
	fact.WorkspaceFiles = nil
	if plain := project(); len(plain) != 1 || plain[0].Content != "legacy" {
		t.Fatal(plain)
	}
}
