package app

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/integrations"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
)

//go:embed gitlab_transfer.sh
var gitLabTransferScript string

type transferArgs struct {
	Connection string                              `json:"conn_id"`
	Project    string                              `json:"project"`
	Files      []string                            `json:"file_paths"`
	Directory  string                              `json:"dest_dir"`
	Items      []integrations.GitLabUploadSelector `json:"items"`
}

type transferResult struct {
	integrations.GitLabUploadSelector
	FilePath string `json:"file_path,omitempty"`
	FullPath string `json:"full_path,omitempty"`
	Markdown string `json:"markdown,omitempty"`
	*savedDownload
	Status  string `json:"status"`
	Code    string `json:"error_code,omitempty"`
	Message string `json:"message,omitempty"`
}
type savedDownload struct {
	OriginalName string `json:"original_name"`
	SavedName    string `json:"saved_name"`
	SavedPath    string `json:"saved_path"`
	Size         int64  `json:"size_bytes"`
	SHA256       string `json:"sha256"`
}

type gitLabTransfer struct {
	*gitSandbox
	client *integrations.GitLabClient
	stage  string
}

func (g *gitPlatformAPI) postUploads(ctx context.Context, x agentcore.ExecutionContext, call agentcore.ID, raw json.RawMessage) (json.RawMessage, error) {
	return g.uploadBatch(ctx, x, call, raw, true)
}
func (g *gitPlatformAPI) getUploads(ctx context.Context, x agentcore.ExecutionContext, call agentcore.ID, raw json.RawMessage) (json.RawMessage, error) {
	return g.uploadBatch(ctx, x, call, raw, false)
}
func (g *gitPlatformAPI) uploadBatch(ctx context.Context, x agentcore.ExecutionContext, call agentcore.ID, raw json.RawMessage, post bool) (json.RawMessage, error) {
	var args transferArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, httpx.Invalid("args", "invalid_format")
	}
	id, err := collaboration.ID(args.Connection)
	if err != nil {
		return nil, err
	}
	client, err := g.integrations.AgentGitLabClient(ctx, x.Authorization, id, args.Project, integrations.GitLabUploads)
	if err != nil {
		return nil, err
	}
	result, err := g.withComputer(ctx, x, call, func(a *gitSandbox) (json.RawMessage, error) {
		t := gitLabTransfer{gitSandbox: a, client: client, stage: "/tmp/antspace-uploads-" + agents.NewStorageKey()}
		return t.run(ctx, args, post)
	})
	// withComputer records uncertain physical IO before releasing the batch result.
	if result != nil && uncertainTransfer(err) {
		return nil, &platformOperationFailure{toolObservation("outcome_unknown", "FILE_TRANSFER_OUTCOME_UNKNOWN", string(result), nil)}
	}
	return result, err
}

func uncertainTransfer(err error) bool {
	var remote *sandboxcore.Error
	return errors.As(err, &remote) && remote.Unknown
}

func (t *gitLabTransfer) run(ctx context.Context, args transferArgs, post bool) (result json.RawMessage, cause error) {
	directory := ""
	items := make([]transferResult, 0, len(args.Files)+len(args.Items))
	if post {
		for _, file := range args.Files {
			items = append(items, transferResult{FilePath: file})
		}
	} else {
		var err error
		directory, err = agents.ResolveWorkspaceFilePath(t.CWD, args.Directory, true)
		if err != nil {
			return nil, err
		}
		for _, sel := range args.Items {
			items = append(items, transferResult{GitLabUploadSelector: sel})
		}
	}
	status, _, err := gitProcess(ctx, t.gitSandbox, false, "mkdir", "-m", "700", "--", t.stage)
	if err != nil {
		return nil, err
	}
	if status != 0 {
		return nil, httpx.E(409, "WORKSPACE_STAGING_FAILED", "无法准备文件传输目录")
	}
	defer func() {
		if uncertainTransfer(cause) {
			return
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		// Only the generated stage and its single known file belong to this call.
		status, _, cleanupErr := gitProcess(finish, t.gitSandbox, false, "/bin/sh", "-c", `rm -f -- "$1/file" && rmdir -- "$1"`, "cleanup", t.stage)
		if cleanupErr == nil && status != 0 {
			cleanupErr = httpx.E(409, "WORKSPACE_STAGING_CLEANUP_FAILED", "文件传输临时目录未能清理")
		}
		if cleanupErr != nil {
			if cause == nil && !uncertainTransfer(cleanupErr) {
				executed := true
				cause = &platformOperationFailure{toolObservation("failed", "WORKSPACE_STAGING_CLEANUP_FAILED", string(result), &executed)}
			} else {
				cause = errors.Join(cleanupErr, cause)
			}
		}
	}()
	return processTransfers(ctx, items, func(item *transferResult) error {
		if post {
			uploaded, err := t.upload(ctx, item.FilePath)
			if err == nil {
				item.UploadPath, item.UploadID = uploaded.UploadPath, uploaded.UploadID
				item.FullPath, item.Markdown = uploaded.FullPath, uploaded.Markdown
			}
			return err
		}
		var err error
		item.savedDownload, err = t.download(ctx, directory, item.GitLabUploadSelector)
		return err
	})
}

func processTransfers(ctx context.Context, items []transferResult, transfer func(*transferResult) error) (json.RawMessage, error) {
	var physicalError error
	var unknownCode string
	var succeeded bool
	for i := range items {
		item := &items[i]
		if physicalError != nil || ctx.Err() != nil {
			item.Status, item.Code = "not_attempted", "BATCH_INTERRUPTED"
			continue
		}
		if err := transfer(item); err != nil {
			item.fail(err)
			if item.Status == "outcome_unknown" {
				unknownCode = item.Code
			}
			if uncertainTransfer(err) {
				physicalError = err
			}
			continue
		}
		item.Status, succeeded = "succeeded", true
	}
	result, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return nil, err
	}
	if physicalError != nil {
		return result, physicalError
	}
	if unknownCode != "" {
		return result, &platformOperationFailure{toolObservation("outcome_unknown", unknownCode, string(result), nil)}
	}
	if !succeeded {
		executed := true
		return result, &platformOperationFailure{toolObservation("failed", "FILE_TRANSFER_FAILED", string(result), &executed)}
	}
	return result, nil
}

func (item *transferResult) fail(err error) {
	item.Status = "failed"
	var git *integrations.GitLabFailure
	var local *httpx.Error
	var remote *sandboxcore.Error
	switch {
	case errors.As(err, &git):
		item.Code, item.Message = git.Code, git.Message
		if git.Unknown {
			item.Status = "outcome_unknown"
		}
	case errors.As(err, &remote):
		item.Code = remote.Code
		if remote.Unknown {
			item.Status = "outcome_unknown"
		}
	case errors.As(err, &local):
		item.Code, item.Message = local.Code, local.Message
	default:
		item.Code = "FILE_TRANSFER_FAILED"
	}
}

func (t *gitLabTransfer) fileCommand(ctx context.Context, action, dir, name string, args ...string) (string, error) {
	argv := []string{"/bin/sh", "-c", gitLabTransferScript, "gitlab-transfer", action, dir, t.stage, name, "/data"}
	status, out, err := gitProcess(ctx, t.gitSandbox, false, append(argv, args...)...)
	if err != nil {
		return "", err
	}
	switch status {
	case 0:
		return out, nil
	case 61:
		return "", httpx.E(409, "WORKSPACE_DIRECTORY_UNAVAILABLE", "工作目录无效或无法访问")
	case 62:
		return "", httpx.E(409, "WORKSPACE_FILE_UNAVAILABLE", "源文件不可读或不是常规文件")
	case 63:
		return "", agents.WorkspaceUploadTooLarge()
	case 64:
		return "", httpx.E(502, "DOWNLOAD_INCOMPLETE", "下载文件校验失败")
	default:
		return "", httpx.E(409, "WORKSPACE_TRANSFER_FAILED", "无法完成工作文件传输")
	}
}

func (t *gitLabTransfer) upload(ctx context.Context, file string) (*integrations.GitLabUploadedFile, error) {
	source, err := agents.ResolveWorkspaceFilePath(t.CWD, file, false)
	if err != nil {
		return nil, err
	}
	name := path.Base(source)
	sizeText, err := t.fileCommand(ctx, "snapshot", path.Dir(source), name, strconv.Itoa(agents.WorkspaceUploadMaxBytes))
	if err != nil {
		return nil, err
	}
	size, err := strconv.ParseInt(strings.TrimSpace(sizeText), 10, 64)
	if err != nil || size < 0 || size > agents.WorkspaceUploadMaxBytes {
		return nil, httpx.E(409, "WORKSPACE_FILE_INVALID", "无法确认源文件大小")
	}
	if err = t.checkpoint(ctx, ""); err != nil {
		return nil, err
	}
	src, err := t.Provider.OpenFile(ctx, t.Resource, sandboxcore.FileRequest{Path: t.stage + "/file", MaxBytes: agents.WorkspaceUploadMaxBytes + 1})
	if err != nil {
		return nil, err
	}
	defer func() { _ = src.Close() }()
	uploaded, err := t.client.PostUpload(ctx, name, size, src)
	if err != nil {
		return nil, err
	}
	return &uploaded, nil
}

type downloadReader struct {
	io.Reader
	complete atomic.Bool
}

func (r *downloadReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.complete.Store(true)
	}
	return n, err
}

func (t *gitLabTransfer) download(ctx context.Context, dir string, item integrations.GitLabUploadSelector) (*savedDownload, error) {
	file, err := t.client.GetUpload(ctx, item)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if file.Size > agents.WorkspaceUploadMaxBytes {
		return nil, agents.WorkspaceUploadTooLarge()
	}
	target := path.Join(dir, file.Name)
	if _, err = agents.ResolveWorkspaceFilePath(t.CWD, target, true); err != nil {
		return nil, err
	}
	if err = t.checkpoint(ctx, ""); err != nil {
		return nil, err
	}
	hash := sha256.New()
	limit := &io.LimitedReader{R: io.TeeReader(file, hash), N: agents.WorkspaceUploadMaxBytes + 1}
	reader := &downloadReader{Reader: limit}
	err = t.Provider.PutFile(ctx, t.Resource, sandboxcore.FileRequest{Path: t.stage + "/file", MaxBytes: agents.WorkspaceUploadMaxBytes + 1}, reader)
	if err != nil {
		return nil, err
	}
	// The provider may read on a separate goroutine. Observe its terminal
	// read before consuming the count and digest.
	if !reader.complete.Load() {
		return nil, httpx.E(502, "DOWNLOAD_INCOMPLETE", "文件传输未完成")
	}
	size := agents.WorkspaceUploadMaxBytes + 1 - limit.N
	if size > agents.WorkspaceUploadMaxBytes {
		return nil, agents.WorkspaceUploadTooLarge()
	}
	if file.Size >= 0 && size != file.Size {
		return nil, httpx.E(502, "DOWNLOAD_INCOMPLETE", "文件传输未完成")
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	stem, ext := collisionParts(file.Name)
	name, err := t.fileCommand(ctx, "publish", dir, file.Name, stem, ext, digest)
	if err != nil {
		return nil, err
	}
	if name == "" || path.Base(name) != name {
		return nil, &sandboxcore.Error{Code: "DOWNLOAD_OUTCOME_UNKNOWN", Unknown: true}
	}
	return &savedDownload{OriginalName: file.Name, SavedName: name, SavedPath: path.Join(dir, name), Size: size, SHA256: digest}, nil
}

// Leave room for the sequence number on filesystems with a 255-byte name limit.
func collisionParts(name string) (string, string) {
	ext := path.Ext(name)
	const maxBase = 255 - 12
	if ext == name || len(ext) >= maxBase {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	end := min(len(stem), maxBase-len(ext))
	for end < len(stem) && !utf8.RuneStart(stem[end]) {
		end--
	}
	return stem[:end], ext
}
