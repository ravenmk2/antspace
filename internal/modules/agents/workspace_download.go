package agents

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/ravenmk2/antspace/internal/modules/agents/workspace"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
)

func (s *CloudService) OpenWorkspaceFile(ctx context.Context, raw string, id uint64, name, byteRange string) (*Result, *WorkspaceFileContent, error) {
	name, err := workspacePath(name, false)
	if err != nil {
		return nil, nil, err
	}
	if !sandboxcore.ValidFileRange(byteRange) {
		return nil, nil, httpx.E(416, "FILE_RANGE_INVALID", "文件范围无效")
	}
	var access *SandboxAccess
	var connection CloudConnection
	result, err := s.cloudAccess(ctx, raw, false, func(_ identity.Tx, _ Repository, _ StateRepository, repo CloudRepository, auth *identity.Auth, out *Result) error {
		computer, e := repo.Computer(id, false)
		if e != nil {
			return e
		}
		if e = workspaceContentAccess(computer, auth); e != nil {
			return e
		}
		provider, e := repo.Connection(false)
		if e != nil {
			return e
		}
		access, connection, e = s.accessFromRows(provider, computer)
		if e == nil {
			out.Tag = s.tag("computer", id, computer.RowVersion)
		}
		return e
	})
	if err != nil {
		return result, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	access.Provider, err = s.openProvider(ctx, connection)
	if err != nil {
		cancel()
		return result, nil, err
	}
	provider, ok := access.Provider.(sandboxcore.FileStreamer)
	if !ok {
		cancel()
		return result, nil, unavailable()
	}
	remote, err := nativePath(name)
	if err != nil {
		cancel()
		return result, nil, err
	}
	stream, err := provider.StreamFile(ctx, access.Resource, sandboxcore.FileRequest{Path: remote, MaxBytes: workspace.MaxFileBytes}, byteRange)
	if err != nil {
		cancel()
		return result, nil, err
	}
	stream.Reader = &workspaceDownloadReader{ReadCloser: stream.Reader, cancel: cancel}
	return result, &WorkspaceFileContent{FileStream: stream, Filename: downloadFilename(name)}, nil
}

type workspaceDownloadReader struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (r *workspaceDownloadReader) Close() error {
	r.cancel()
	return r.ReadCloser.Close()
}

func (s *CloudService) deleteWorkspaceDownload(ctx context.Context, id uint64, key string) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.Host.Files.Delete(key); err != nil {
		return err
	}
	return s.cloudBackground(cleanup, func(_ identity.Tx, _ Repository, _ StateRepository, repo CloudRepository) error {
		op, err := repo.CloudOperation(id, true)
		if err != nil {
			return err
		}
		if op == nil {
			return nil
		}
		var observation workspaceOperationObservation
		if json.Unmarshal(op.Observation, &observation) != nil {
			return integrity()
		}
		if observation.LocalStorageKey != key {
			return integrity()
		}
		observation.LocalStorageKey = ""
		observation.LocalCleanupPending = false
		op.Observation, err = json.Marshal(observation)
		if err != nil {
			return err
		}
		return repo.SaveCloudOperation(op)
	})
}

// copyWorkspaceSnapshot stores the bytes actually downloaded, once. Metadata
// checks detect observed concurrent changes; the provider does not promise a
// point-in-time filesystem snapshot.
func (s *CloudService) copyWorkspaceSnapshot(ctx context.Context, access *SandboxAccess, operationID uint64, name string) (string, ByteFacts, error) {
	key := NewStorageKey()
	var facts ByteFacts
	_, err := s.recordNativeRequest(ctx, access, operationID, workspace.Request{Operation: "download", Path: name}, func() (workspace.Response, error) {
		f, e := nativeFiles(access)
		if e != nil {
			return workspace.Response{}, e
		}
		remote, e := nativePath(name)
		if e != nil {
			return workspace.Response{}, e
		}
		before, e := f.StatFile(ctx, access.Resource, remote)
		if e != nil {
			return workspace.Response{}, e
		}
		if !nativeFile(before) || before.Size > workspace.MaxFileBytes {
			return workspace.Response{}, nativeError("WORKSPACE_SOURCE_INVALID")
		}
		e = s.updateWorkspaceObservation(ctx, operationID, access.WorkspaceOperationFence, func(_ *CloudOperationRow, o *workspaceOperationObservation) error {
			o.LocalStorageKey = key
			return nil
		})
		if e != nil {
			return workspace.Response{}, e
		}
		reader, e := f.OpenFile(ctx, access.Resource, sandboxcore.FileRequest{Path: remote, MaxBytes: workspace.MaxFileBytes + 1})
		if e != nil {
			return workspace.Response{}, e
		}
		facts, e = s.Host.Files.Write(ctx, key, reader, workspace.MaxFileBytes)
		closeErr := reader.Close()
		if e == nil {
			e = closeErr
		}
		if e != nil {
			return workspace.Response{}, e
		}
		after, e := f.StatFile(ctx, access.Resource, remote)
		if e != nil {
			return workspace.Response{}, e
		}
		if facts.Size != uint64(before.Size) || nativeIdentity(before) != nativeIdentity(after) {
			return workspace.Response{}, nativeError("FILE_STATE_CHANGED")
		}
		return workspace.Result(map[string]any{"size_bytes": facts.Size, "sha256": hexHash(facts.SHA256)}, false, nil), nil
	})
	if err != nil {
		_ = s.deleteWorkspaceDownload(context.WithoutCancel(ctx), operationID, key)
	}
	return key, facts, err
}
