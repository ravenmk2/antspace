package app

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/ravenmk2/antspace/internal/modules/integrations"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
)

// Exercise the same filesystem commands as the provider, including competing
// publishers. Git for Windows supplies the GNU tools on the development host.
func TestGitLabTransferFiles(t *testing.T) {
	root := t.TempDir()
	stage := t.TempDir()
	sh := "sh"
	if runtime.GOOS == "windows" {
		git, err := exec.LookPath("git")
		if err != nil {
			t.Skip("Git for Windows unavailable")
		}
		bin := filepath.Join(filepath.Dir(filepath.Dir(git)), "usr", "bin")
		sh = filepath.Join(bin, "sh.exe")
		if _, err = os.Stat(sh); err != nil {
			t.Skip("Git for Windows shell unavailable")
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	// The transfer script expects physical paths even when the host's temp
	// directory is reached through a junction, short name, or symbolic link.
	physicalPath := func(dir string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), sh, "-c", "pwd -P")
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("resolve physical path for %q: %v", dir, err)
		}
		return strings.TrimRight(string(out), "\r\n")
	}
	data, staging := physicalPath(root), physicalPath(stage)
	run := func(action, dir, name string, args ...string) (string, error) {
		argv := []string{"-c", gitLabTransferScript, "transfer", action, dir, staging, name, data}
		out, err := exec.CommandContext(t.Context(), sh, append(argv, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	payload := []byte{1, 0, 9, 255}
	name := "report $1.zip"
	if err := os.WriteFile(filepath.Join(root, name), payload, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("snapshot", data, name, "4"); err != nil || out != "4" {
		t.Fatalf("snapshot: %q %v", out, err)
	}
	if _, err := run("snapshot", data, name, "3"); err == nil {
		t.Fatal("accepted oversized source")
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(payload))
	dest := data + "/new/reports"
	stem, ext := collisionParts(name)
	results := make(chan string, 3)
	for range 3 {
		go func() {
			saved, err := run("publish", dest, name, stem, ext, hash)
			if err != nil {
				saved = fmt.Sprintf("%s: %v", saved, err)
			}
			results <- saved
		}()
	}
	names := []string{<-results, <-results, <-results}
	sort.Strings(names)
	want := []string{"report $1 (1).zip", "report $1 (2).zip", name}
	for i, saved := range names {
		if saved != want[i] {
			t.Fatalf("unexpected names: %q", names)
		}
		b, err := os.ReadFile(filepath.Join(root, "new", "reports", saved))
		if err != nil || string(b) != string(payload) {
			t.Fatalf("invalid %q: %v", saved, err)
		}
	}
	if _, err := run("publish", dest, "partial", "partial", "", "wrong digest"); err == nil {
		t.Fatal("published incomplete file")
	}
	files, err := os.ReadDir(filepath.Join(root, "new", "reports"))
	if err != nil || len(files) != 3 {
		t.Fatalf("incomplete download left files: %d %v", len(files), err)
	}
}

func TestTransferBatchPreservesPartialResults(t *testing.T) {
	var failure *platformOperationFailure
	items := []transferResult{{FilePath: "missing"}, {FilePath: "lost-response"}, {FilePath: "ok"}}
	raw, err := processTransfers(t.Context(), items, func(item *transferResult) error {
		switch item.FilePath {
		case "missing":
			return errors.New("source read failed")
		case "lost-response":
			return &integrations.GitLabFailure{Code: "GITLAB_UPLOAD_OUTCOME_UNKNOWN", Unknown: true}
		}
		item.UploadPath = "/uploads/0123456789abcdef0123456789abcdef/ok"
		return nil
	})
	if !errors.As(err, &failure) || failure.observation.Status != "outcome_unknown" || failure.observation.Content != string(raw) {
		t.Fatal("unconfirmed upload lost its batch result", err)
	}
	var result struct{ Items []transferResult }
	if err = json.Unmarshal(raw, &result); err != nil || len(result.Items) != 3 || result.Items[0].Status != "failed" || result.Items[1].Status != "outcome_unknown" || result.Items[2].UploadPath != items[2].UploadPath {
		t.Fatalf("partial results: %s %v", raw, err)
	}
	items = make([]transferResult, 3)
	calls := 0
	_, err = processTransfers(t.Context(), items, func(item *transferResult) error {
		calls++
		if calls == 2 {
			return &sandboxcore.Error{Code: "IO_UNKNOWN", Unknown: true}
		}
		item.savedDownload = &savedDownload{OriginalName: "a", SavedName: "a (1)", SavedPath: "/data/a (1)"}
		return nil
	})
	if !uncertainTransfer(err) || calls != 2 || items[0].SavedName != "a (1)" || items[2].Status != "not_attempted" {
		t.Fatal("unknown physical write must stop subsequent operations", items, err)
	}
}
