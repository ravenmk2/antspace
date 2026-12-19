package agents

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/credentials"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
	"golang.org/x/crypto/ssh"
)

type commandReaderFixture struct {
	identity.Tx
	credentials.Reader
	entry    credentials.Entry
	material credentials.Material
	reads    int
}

func (r *commandReaderFixture) CredentialByCode(scope credentials.Scope, code string) (*credentials.Entry, error) {
	if scope.Type != credentials.User || scope.Owner != 12 || code != "test" {
		return nil, nil
	}
	return &r.entry, nil
}
func (r *commandReaderFixture) MaterialCiphertext(id uint64) (string, error) {
	r.reads++
	raw, err := json.Marshal(r.material)
	return string(raw), err
}
func TestCommandCredentialAuthorization(t *testing.T) {
	r := &commandReaderFixture{entry: credentials.Entry{ID: 42, ScopeKind: credentials.User, ScopeID: 12, Code: "test", Kind: credentials.Password, Identifier: "account", Enabled: true, Version: 1, MaterialVersion: 2}, material: credentials.Material{Value: "sensitive ' $() \n text"}}
	x := agentcore.ExecutionContext{Principal: agentcore.PrincipalRef{Kind: "user", ID: 12}, Binding: &agentcore.BindingRef{ComputerID: 2, InstanceID: 3, CWD: "/data"}}
	x.Authorization.AccountID = 12
	w := CommandRequest{Description: "test", Command: "tool", Credentials: []CommandCredential{{Code: "test", Env: map[string]string{"DB_LOGIN": "identifier", "DB_PASS": "value"}}}}
	raw, _ := json.Marshal(w)
	grant, err := authorizeCredentialCommand(r, x, string(raw))
	if err != nil || r.reads != 0 || strings.Contains(string(grant), "account") {
		t.Fatal("authorization exposed material", err)
	}
	snapshot, _ := json.Marshal(map[string]json.RawMessage{"resource": grant})
	call := &ToolCallRow{AuthorizationSnapshot: snapshot}
	s := CloudService{CredentialCipher: func(_, value string, _ bool) (string, error) { return value, nil }}
	env, err := s.credentialEnv(r, x, call, w)
	if err != nil || len(env) != 2 || env["DB_LOGIN"] != "account" || env["DB_PASS"] != r.material.Value {
		t.Fatal("wrong mapping", err)
	}
	good := r.entry
	for _, change := range []func(){
		func() { r.entry.ScopeID++ }, func() { r.entry.ScopeKind = credentials.Project }, func() { r.entry.Enabled = false }, func() { r.entry.ExpiresAt = new(time.Now().Add(-time.Hour)) }, func() { r.entry.MaterialVersion++ }, func() { r.entry.ID++ }, func() { r.entry.Version++ }, func() { r.entry.Kind = credentials.Secret }, func() { x.Binding.CWD = "/other" },
	} {
		r.entry = good
		change()
		if _, err = s.credentialEnv(r, x, call, w); err == nil || r.reads != 1 {
			t.Fatal("changed grant opened material")
		}
	}
	if _, err = s.ExecuteCommand(t.Context(), x.Ref, 1, w); err == nil {
		t.Fatal("exec accepted credentials")
	}
}

func TestCommandCredentialValidation(t *testing.T) {
	for _, name := range []string{"", "bad", "A=B", "1NAME", "PATH", "LD_PRELOAD", "BASH_ENV", "EXECD_ACCESS_TOKEN", "PYTHONPATH", "GIT_SSH_COMMAND"} {
		if validCredentialVariable(name) {
			t.Error("unsafe environment name", name)
		}
	}
	item := CommandCredential{Code: "repo", Env: map[string]string{"API_TOKEN": "value"}}
	duplicate := CommandCredential{Code: "other", Env: item.Env}
	for _, w := range []CommandRequest{{}, {Credentials: []CommandCredential{item, duplicate}}, {Credentials: []CommandCredential{item}, WaitMS: new(0)}, {Credentials: []CommandCredential{item}, Output: "raw"}} {
		if credentialRequest(w) == nil {
			t.Error("accepted invalid credential request")
		}
	}
	for _, kind := range []string{credentials.Password, credentials.AccessKey, credentials.Secret, credentials.SSHKey} {
		if validCredentialField(kind, "file_path") {
			t.Error("non-file credential accepted as file", kind)
		}
		if !validCredentialField(kind, "value") || validCredentialField(kind, "identifier") != (kind != credentials.Secret) || validCredentialField(kind, "passphrase") != (kind == credentials.SSHKey) || validCredentialField(kind, "key_file") != (kind == credentials.SSHKey) || validCredentialField(kind, "unknown") {
			t.Error("invalid field support", kind)
		}
	}
}

func TestCommandSecretFile(t *testing.T) {
	data := []byte("private-content\r\n\x00\xff")
	name := "凭据.bin"
	r := &commandReaderFixture{
		entry:    credentials.Entry{ID: 42, ScopeKind: credentials.User, ScopeID: 12, Code: "test", Kind: credentials.SecretFile, FileName: &name, FileSize: new(len(data)), Enabled: true, Version: 1, MaterialVersion: 1},
		material: credentials.Material{FileName: name, File: data},
	}
	x := agentcore.ExecutionContext{Principal: agentcore.PrincipalRef{Kind: "user", ID: 12}, Binding: &agentcore.BindingRef{ComputerID: 2, InstanceID: 3, CWD: "/data"}}
	x.Authorization.AccountID = 12
	w := CommandRequest{Description: "inspect file", Command: `test "$(stat -Lc %a "$CONFIG")" = 600 && base64 "$CONFIG" && printf %s "$CONFIG"`, Credentials: []CommandCredential{{Code: "test", Env: map[string]string{"CONFIG": "file_path"}}}}
	for _, field := range []string{"identifier", "value", "passphrase", "key_file"} {
		if validCredentialField(credentials.SecretFile, field) {
			t.Fatal("file exposed via", field)
		}
	}
	raw, _ := json.Marshal(w)
	grant, err := authorizeCredentialCommand(r, x, string(raw))
	if err != nil || r.reads != 0 {
		t.Fatal("file authorization", err)
	}
	snapshot, _ := json.Marshal(map[string]json.RawMessage{"resource": grant})
	call := &ToolCallRow{AuthorizationSnapshot: snapshot}
	s := CloudService{CredentialCipher: func(_, value string, _ bool) (string, error) { return value, nil }}
	env, err := s.credentialEnv(r, x, call, w)
	encoded := base64.StdEncoding.EncodeToString(data)
	if err != nil || len(env) != 1 || env["CONFIG"] != encoded {
		t.Fatal("file injection", err)
	}
	spec := sandboxcore.ExecSpec{Command: w.Command, Env: env}
	if err = credentialSpec(&spec, w, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(spec)
	if !slices.Contains(spec.Argv, "base64:CONFIG") || bytes.Contains(wire, []byte(encoded)) || bytes.Contains(snapshot, []byte(encoded)) {
		t.Fatal("invalid file launch specification")
	}
	var capture commandCapture
	capture.stdout.WriteString("private-content\n" + encoded + "\n\x00\uFFFD")
	meta := SandboxExecutionMetadata{State: "completed"}
	capture.filtered(&meta, env, w.Credentials)
	if meta.Stdout != "[REDACTED]\n[REDACTED]\n[REDACTED]" {
		t.Fatal("file content exposed")
	}
	r.entry.MaterialVersion++
	if _, err = s.credentialEnv(r, x, call, w); err == nil || r.reads != 1 {
		t.Fatal("read rotated file")
	}
	if runtime.GOOS != "linux" {
		return
	}
	if _, err = exec.LookPath("python3"); err != nil {
		t.Skip("missing python3")
	}
	cmd := exec.CommandContext(t.Context(), spec.Argv[0], spec.Argv[1:]...)
	cmd.Env = append(os.Environ(), "CONFIG="+encoded)
	output, err := cmd.Output()
	got, path, ok := strings.Cut(string(output), "\n")
	if err != nil || !ok || got != encoded || !strings.HasPrefix(path, "/proc/") {
		t.Fatal("file launch failed", err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("file survived command")
	}
}

func TestCredentialCaptureFiltersBeforeProjection(t *testing.T) {
	var c commandCapture
	for _, frame := range []sandboxcore.Output{{Stream: "stdout", Text: "test-my-"}, {Stream: "stderr", Text: "private-line"}, {Stream: "stdout", Text: "secret"}} {
		if err := c.collect(t.Context(), frame); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{"TOKEN": "my-secret", "KEY": "header\nprivate-line\n"}
	items := []CommandCredential{{Env: map[string]string{"TOKEN": "value", "KEY": "key_file"}}}
	for _, meta := range []SandboxExecutionMetadata{{State: "outcome_unknown"}, {State: "completed", Truncated: true}} {
		c.filtered(&meta, env, items)
		if meta.Stdout != "" || meta.Stderr != "" {
			t.Error("partial output exposed")
		}
	}
	meta := SandboxExecutionMetadata{State: "completed"}
	c.filtered(&meta, env, items)
	if meta.Stdout != "test-[REDACTED]" || meta.Stderr != "[REDACTED]" {
		t.Error("unfiltered output")
	}
}

type commandApprovalStore struct {
	StateRepository
	q   InteractionRow
	old ToolCallRow
}

func (s *commandApprovalStore) Input(uint64, bool) (*InputRow, error) {
	return &InputRow{InputKind: "approval_reply", QuestionInteractionID: &s.q.ID}, nil
}
func (s *commandApprovalStore) Interaction(uint64, bool) (*InteractionRow, error) { return &s.q, nil }
func (s *commandApprovalStore) ToolCall(uint64, bool) (*ToolCallRow, error)       { return &s.old, nil }
func (s *commandApprovalStore) SaveInteraction(*InteractionRow) error             { return nil }

func TestCredentialCommandApprovalBoundToGrant(t *testing.T) {
	now := time.Now()
	run := &RunRow{ID: 3, TriggerInputID: new(uint64(8))}
	x := executionRows{Run: run, Root: run, Session: &SessionRow{ID: 1}}
	st := &commandApprovalStore{
		q:   InteractionRow{ID: 7, SessionID: 1, RunID: 2, Kind: "approval", Status: "approved_once", WaitDeadlineAt: new(now.Add(time.Minute))},
		old: ToolCallRow{ToolKey: "exec_cred", Executed: new(false), ResultEventSeq: new(uint64(4)), ArgumentsHash: []byte("same"), ToolDefinitionSnapshot: json.RawMessage(`{}`), AuthorizationSnapshot: json.RawMessage(`{"resource":{"version":1}}`)},
	}
	row := &ToolCallRow{ToolKey: "exec_cred", ArgumentsHash: st.old.ArgumentsHash, AuthorizationSnapshot: json.RawMessage(`{"resource":{"version":2}}`)}
	check := func(at time.Time, want bool) {
		t.Helper()
		if ok, err := consumeApprovalResponse(st, x, row, agentcore.PreparedToolCall{}, at); err != nil || ok != want {
			t.Fatal("unexpected approval decision", ok, err)
		}
	}
	check(now, false)
	row.AuthorizationSnapshot = st.old.AuthorizationSnapshot
	check(*st.q.WaitDeadlineAt, false)
	check(now, true)
	check(now, false)
}

func TestCredentialKeyFile(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte("testphrase"))
	if err != nil {
		t.Fatal(err)
	}
	unlocked, err := unlockedIdentity(credentials.Material{Value: string(pem.EncodeToMemory(block)), Passphrase: "testphrase"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ssh.ParsePrivateKey([]byte(unlocked)); err != nil {
		t.Fatal(err)
	}
	w := CommandRequest{Command: `test "$(stat -Lc %a "$KEY_FILE")" = 600 && ssh-keygen -y -f "$KEY_FILE" >/dev/null && printf %s "$KEY_FILE"`, Credentials: []CommandCredential{{Code: "test", Env: map[string]string{"KEY_FILE": "key_file"}}}}
	spec := sandboxcore.ExecSpec{Command: w.Command, Env: map[string]string{"KEY_FILE": unlocked}, Background: true}
	if err = credentialSpec(&spec, w, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil || strings.Contains(string(raw), "OPENSSH PRIVATE KEY") || spec.Background || spec.Command != "" || spec.Timeout <= 0 {
		t.Fatal("invalid key launch specification")
	}
	if runtime.GOOS != "linux" {
		return
	}
	for _, binary := range []string{"python3", "ssh-keygen"} {
		if _, err = exec.LookPath(binary); err != nil {
			t.Skip("Linux key launcher fixture missing " + binary)
		}
	}
	cmd := exec.CommandContext(t.Context(), spec.Argv[0], spec.Argv[1:]...)
	cmd.Env = append(os.Environ(), "KEY_FILE="+unlocked)
	path, err := cmd.Output()
	if err != nil || !strings.HasPrefix(string(path), "/proc/") {
		t.Fatal("anonymous SSH identity unavailable", err)
	}
	if _, err = os.Stat(string(path)); !os.IsNotExist(err) {
		t.Fatal("identity survived command")
	}
}
