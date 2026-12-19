package agents

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/credentials"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/platform/resourcecode"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
	"golang.org/x/crypto/ssh"
)

type CommandCredential struct {
	Code string            `json:"code"`
	Env  map[string]string `json:"env"`
}

type commandCredentialReader interface {
	credentials.Reader
	CredentialByCode(credentials.Scope, string) (*credentials.Entry, error)
}

// Only references are approved and persisted. Lease IDs change between turns.
type commandGrant struct {
	Owner    uint64                  `json:"owner"`
	Computer agentcore.ID            `json:"computer"`
	Instance uint64                  `json:"instance"`
	Storage  uint64                  `json:"storage"`
	CWD      string                  `json:"cwd"`
	Entries  map[string]commandEntry `json:"entries"`
}
type commandEntry struct {
	ID              uint64 `json:"id"`
	Version         uint64 `json:"version"`
	MaterialVersion uint64 `json:"material_version"`
}

var envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

func validCredentialVariable(name string) bool {
	if !envName.MatchString(name) {
		return false
	}
	switch name {
	case "PATH", "HOME", "SHELL", "ENV", "BASH_ENV", "BASHOPTS", "SHELLOPTS", "CDPATH", "IFS", "PS4", "PWD", "OLDPWD", "USER", "LOGNAME", "TMPDIR", "GCONV_PATH", "LOCPATH", "NODE_OPTIONS", "RUBYOPT", "PERL5OPT", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "SSH_ASKPASS", "GIT_ASKPASS", "GIT_SSH", "GIT_SSH_COMMAND", "SANDBOX_REQUEST_ID":
		return false
	}
	for _, prefix := range []string{"LD_", "DYLD_", "BASH_FUNC_", "EXECD_", "OPENSANDBOX_", "PYTHON", "ANTSPACE_", "GIT_CONFIG_"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

func validCredentialField(kind, field string) bool {
	switch field {
	case "identifier":
		return kind == credentials.Password || kind == credentials.AccessKey || kind == credentials.SSHKey
	case "value":
		return kind == credentials.Secret || kind == credentials.Password || kind == credentials.AccessKey || kind == credentials.SSHKey
	case "passphrase", "key_file":
		return kind == credentials.SSHKey
	case "file_path":
		return kind == credentials.SecretFile
	}
	return false
}

func credentialRequest(w CommandRequest) error {
	if w.WaitMS != nil || len(w.Credentials) < 1 || len(w.Credentials) > 8 || w.Output != "" && w.Output != "status_only" && w.Output != "redacted" {
		return httpx.Invalid("credentials", "invalid")
	}
	names, codes := map[string]bool{}, map[string]bool{}
	for _, item := range w.Credentials {
		if !resourcecode.Valid(item.Code) || codes[item.Code] || len(item.Env) == 0 || len(item.Env) > 4 {
			return httpx.Invalid("credentials", "invalid")
		}
		codes[item.Code] = true
		for name := range item.Env {
			if names[name] || !validCredentialVariable(name) {
				return httpx.E(422, "CREDENTIAL_ENV_INVALID", "环境变量名重复、保留或无效")
			}
			names[name] = true
		}
	}
	return nil
}

func commandCredentials(r commandCredentialReader, x agentcore.ExecutionContext, w CommandRequest) (commandGrant, map[string]*credentials.Entry, error) {
	var grant commandGrant
	if x.Binding == nil || x.Binding.InstanceID == 0 || x.Principal.Kind != "user" || x.Principal.ID == 0 || x.Principal.ID != x.Authorization.AccountID {
		return grant, nil, integrity()
	}
	cwd, err := commandDirectory(x.Binding.CWD, w.Workdir)
	if err != nil {
		return grant, nil, err
	}
	grant = commandGrant{Owner: uint64(x.Principal.ID), Computer: x.Binding.ComputerID, Instance: x.Binding.InstanceID, Storage: x.Binding.StorageGeneration, CWD: cwd, Entries: make(map[string]commandEntry)}
	scope := credentials.Scope{Type: credentials.User, Owner: grant.Owner}
	entries := make(map[string]*credentials.Entry)
	// Lock in a consistent order even if two runs request credentials in opposite order.
	items := slices.Clone(w.Credentials)
	slices.SortFunc(items, func(a, b CommandCredential) int { return strings.Compare(a.Code, b.Code) })
	for _, item := range items {
		entry, err := r.CredentialByCode(scope, item.Code)
		if err != nil {
			return grant, nil, err
		}
		if !entry.Owned(scope) || !entry.Usable() || entry.Code != item.Code {
			return grant, nil, httpx.E(409, "CREDENTIAL_UNAVAILABLE", "运行账号没有匹配的可用个人凭据")
		}
		for _, field := range item.Env {
			if !validCredentialField(entry.Kind, field) {
				return grant, nil, httpx.E(422, "CREDENTIAL_FIELD_INVALID", "凭据类型不支持所选字段")
			}
		}
		grant.Entries[item.Code] = commandEntry{ID: entry.ID, Version: entry.Version, MaterialVersion: entry.MaterialVersion}
		entries[item.Code] = entry
	}
	return grant, entries, nil
}

func authorizeCredentialCommand(tx identity.Tx, x agentcore.ExecutionContext, raw string) (json.RawMessage, error) {
	r, ok := tx.(commandCredentialReader)
	if !ok {
		return nil, unavailable()
	}
	var w CommandRequest
	if json.Unmarshal([]byte(raw), &w) != nil || !semanticSame(json.RawMessage(raw), w) {
		return nil, httpx.Invalid("arguments", "invalid")
	}
	if err := credentialRequest(w); err != nil {
		return nil, err
	}
	if _, err := normalizeCommandRequest(w); err != nil {
		return nil, err
	}
	grant, _, err := commandCredentials(r, x, w)
	if err != nil {
		return nil, err
	}
	return json.Marshal(grant)
}

//go:embed credential_command.py
var fileLauncher string

func credentialSpec(spec *sandboxcore.ExecSpec, w CommandRequest, deadline time.Time) error {
	spec.Background = false
	spec.Timeout = min(10*time.Minute, time.Until(deadline)-time.Second).Truncate(time.Millisecond)
	if spec.Timeout <= 0 {
		return httpx.E(409, "DEADLINE_EXCEEDED", "执行期限已到")
	}
	var names []string
	for _, item := range w.Credentials {
		for name, field := range item.Env {
			switch field {
			case "key_file":
				names = append(names, name)
			case "file_path":
				names = append(names, "base64:"+name)
			}
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		spec.Argv = append([]string{"/usr/bin/env", "python3", "-I", "-S", "-c", fileLauncher, w.Command}, names...)
		spec.Command = ""
	}
	return nil
}

func unlockedIdentity(m credentials.Material) (string, error) {
	if m.Passphrase == "" {
		return m.Value, nil
	}
	key, err := ssh.ParseRawPrivateKeyWithPassphrase([]byte(m.Value), []byte(m.Passphrase))
	if err == nil {
		block, e := ssh.MarshalPrivateKey(key, "")
		if e == nil {
			return string(pem.EncodeToMemory(block)), nil
		}
	}
	return "", httpx.E(409, "CREDENTIAL_KEY_UNAVAILABLE", "无法解锁 SSH 私钥")
}

func (s *CloudService) credentialEnv(tx identity.Tx, x agentcore.ExecutionContext, call *ToolCallRow, w CommandRequest) (map[string]string, error) {
	r, ok := tx.(commandCredentialReader)
	if !ok || s.CredentialCipher == nil {
		return nil, unavailable()
	}
	grant, entries, err := commandCredentials(r, x, w)
	if err != nil {
		return nil, err
	}
	var approved struct {
		Resource commandGrant `json:"resource"`
	}
	if json.Unmarshal(call.AuthorizationSnapshot, &approved) != nil || !same(approved.Resource, grant) {
		return nil, httpx.E(409, "CREDENTIAL_CHANGED", "凭据或执行环境已变化，请重新申请")
	}
	env := make(map[string]string)
	for _, item := range w.Credentials {
		entry := entries[item.Code]
		material, err := credentials.Open(r, s.CredentialCipher, entry)
		if err != nil {
			return nil, httpx.E(409, "CREDENTIAL_UNAVAILABLE", "运行账号的凭据无法读取")
		}
		var unlocked string
		for name, field := range item.Env {
			switch field {
			case "identifier":
				env[name] = entry.Identifier
			case "value":
				env[name] = material.Value
			case "passphrase":
				env[name] = material.Passphrase
			case "file_path":
				if material.Validate(entry.Kind, entry.Identifier) != nil ||
					entry.FileSize == nil || *entry.FileSize != len(material.File) ||
					entry.FileName == nil || *entry.FileName != material.FileName {
					return nil, integrity()
				}
				env[name] = base64.StdEncoding.EncodeToString(material.File)
			case "key_file":
				if unlocked == "" {
					unlocked, err = unlockedIdentity(material)
					if err != nil {
						return nil, err
					}
				}
				env[name] = unlocked
			default:
				return nil, integrity()
			}
			if strings.ContainsRune(env[name], 0) {
				return nil, httpx.Invalid("credentials", "invalid")
			}
		}
	}
	return env, nil
}

// Collect bounded foreground frames only in memory. Filter complete streams
// before any projection or truncation. Discard partial streams on failure.
type commandCapture struct{ stdout, stderr strings.Builder }

func (c *commandCapture) collect(_ context.Context, frame sandboxcore.Output) error {
	if c.stdout.Len()+c.stderr.Len()+len(frame.Text) > 32<<10 {
		return httpx.Invalid("output", "too_large")
	}
	if frame.Stream == "stdout" {
		c.stdout.WriteString(frame.Text)
	} else {
		c.stderr.WriteString(frame.Text)
	}
	return nil
}

func (c *commandCapture) filtered(meta *SandboxExecutionMetadata, env map[string]string, items []CommandCredential) {
	if meta.State != "completed" || meta.Truncated {
		return
	}
	var secrets []string
	addLines := func(v string) {
		for _, line := range strings.Split(v, "\n") {
			if line = strings.TrimSuffix(line, "\r"); line != "" {
				secrets = append(secrets, line)
			}
		}
	}
	for _, item := range items {
		for name, field := range item.Env {
			addLines(env[name])
			if field == "file_path" {
				data, err := base64.StdEncoding.DecodeString(env[name])
				if err != nil {
					return
				}
				// JSON streams replace undecodable bytes when a binary file is printed.
				if !utf8.Valid(data) {
					addLines(string([]rune(string(data))))
				} else {
					addLines(string(data))
				}
			}
		}
	}
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, len(secrets)*2)
	for _, secret := range secrets {
		pairs = append(pairs, secret, "[REDACTED]")
	}
	filter := strings.NewReplacer(pairs...)
	stdout, stderr := filter.Replace(c.stdout.String()), filter.Replace(c.stderr.String())
	if len(stdout)+len(stderr) > 64<<10 {
		meta.Truncated = true
		return
	}
	meta.Stdout, meta.Stderr = stdout, stderr
}
