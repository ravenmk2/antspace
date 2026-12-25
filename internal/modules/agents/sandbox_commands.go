package agents

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/modules/sandboxes"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
)

const maxCommandWaitMS = 600_000

type CommandRequest struct {
	Credentials []CommandCredential `json:"credentials,omitempty"`
	Output      string              `json:"output,omitempty"`
	Description string              `json:"description"`
	Workdir     string              `json:"workdir,omitempty"`
	Command     string              `json:"command"`
	WaitMS      *int                `json:"wait_ms,omitempty"`
}

type SandboxExecutionMetadata struct {
	Description   string `json:"description"`
	OutputPending bool   `json:"output_pending"`
	Incomplete    bool   `json:"output_incomplete"`
	ExecutionID   uint64 `json:"task_id,string"`
	ComputerID    uint64 `json:"cloud_computer_id,string"`
	Command       string `json:"command"`
	CWD           string `json:"cwd"`
	Background    bool   `json:"background"`
	State         string `json:"state"`
	ExitCode      *int   `json:"exit_code"`
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	Truncated     bool   `json:"truncated"`
}

type CommandResult struct {
	Execution SandboxExecutionMetadata `json:"cloud_execution"`
	Cursor    string                   `json:"cursor,omitempty"`
	Executed  *bool                    `json:"-"`
	Reason    string                   `json:"-"`
}
type processArguments struct {
	ExecutionID uint64 `json:"task_id,string"`
	Cursor      string `json:"cursor"`
	WaitMS      int    `json:"wait_ms,omitempty"`
}

func matchesProcessArguments(raw string, expected processArguments) bool {
	var frozen processArguments
	return json.Unmarshal([]byte(raw), &frozen) == nil && frozen == expected
}
func observedCommand(meta SandboxExecutionMetadata) CommandResult {
	yes := true
	return CommandResult{Execution: meta, Executed: &yes}
}

type commandClaim struct {
	Row        CloudExecutionRow
	Access     *SandboxAccess
	Connection CloudConnection
	Spec       sandboxcore.ExecSpec
	Metadata   SandboxExecutionMetadata
}

func normalizeCommandRequest(w CommandRequest) (CommandRequest, error) {
	if len(strings.TrimSpace(w.Command)) == 0 || len(w.Command) > 32<<10 || !utf8.ValidString(w.Command) || strings.ContainsRune(w.Command, 0) {
		return w, httpx.Invalid("command", "invalid")
	}
	encoded, _ := json.Marshal(w.Command)
	if len(encoded) > 32<<10 {
		return w, httpx.Invalid("command", "encoded_content_too_large")
	}
	if w.WaitMS == nil {
		w.WaitMS = new(60_000)
	}
	if strings.TrimSpace(w.Description) == "" || strings.ContainsAny(w.Description, "\r\n\x00") || utf8.RuneCountInString(w.Description) > 160 || !utf8.ValidString(w.Description) {
		return w, httpx.Invalid("description", "invalid")
	}
	if *w.WaitMS < 0 || *w.WaitMS > maxCommandWaitMS {
		return w, httpx.Invalid("wait_ms", "out_of_range")
	}
	return w, nil
}

func commandTool(st StateRepository, ref agentcore.ExecutionRef, id uint64, key string) (*ToolCallRow, error) {
	call, e := st.ToolCall(id, true)
	if e != nil {
		return nil, e
	}
	if call == nil || call.RunID != uint64(ref.RunID) || call.RootRunID != uint64(ref.RootRunID) || call.ToolKey != key || call.ResultEventSeq != nil || call.DispatchToken == nil || call.ExecutorEpoch != ref.Epoch || call.FenceVersion != ref.Fence || call.DeadlineAt == nil || !time.Now().Before(*call.DeadlineAt) {
		return nil, httpx.E(409, "TOOL_NOT_DISPATCHING", "工具尚未派发或已结束")
	}
	return call, nil
}

func currentCommandPermission(r Repository, st StateRepository, agentID uint64, call *ToolCallRow) error {
	frozen, e := readRunContext(st, call.RootRunID)
	if e != nil {
		return e
	}
	bindings := make([]ToolBinding, 0, len(frozen.Tools))
	for _, tool := range frozen.Tools {
		bindings = append(bindings, tool.Binding)
	}
	for _, binding := range bindings {
		if binding.ToolKey != call.ToolKey || call.ToolBindingID == nil || binding.ID != *call.ToolBindingID {
			continue
		}
		if binding.Policy == "allow" {
			return nil
		}
		if binding.Policy == "confirm" && call.InteractionID != nil {
			interaction, e := st.Interaction(*call.InteractionID, true)
			if e != nil {
				return e
			}
			if interaction != nil && interaction.Status == "approved_once" && interaction.ApprovalConsumedAt != nil {
				return nil
			}
		}
		break
	}
	return httpx.E(409, "TOOL_PERMISSION_REVOKED", "工具当前权限不允许派发")
}

func (s *CloudService) reserveCommand(ctx context.Context, ref agentcore.ExecutionRef, callID uint64, key string, w CommandRequest) (commandClaim, error) {
	var out commandClaim
	e := s.cloudBackground(ctx, func(tx identity.Tx, r Repository, st StateRepository, repo CloudRepository) error {
		x, e := s.Host.lockExecution(tx, r, st, ref, true)
		if e != nil {
			return e
		}
		call, e := commandTool(st, ref, callID, key)
		if e != nil {
			return e
		}
		if e = currentCommandPermission(r, st, x.Agent.ID, call); e != nil {
			return e
		}
		prepared, e := preparedCall(st, ref, call)
		if e != nil {
			return e
		}
		var frozen CommandRequest
		if json.Unmarshal([]byte(prepared.Call.Arguments), &frozen) != nil {
			return integrity()
		}
		frozen, e = normalizeCommandRequest(frozen)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(frozen, w) {
			return integrity()
		}
		binding, e := repo.Lease(x.Root.ID, false)
		if e != nil {
			return e
		}
		if binding == nil || binding.ComputerID == 0 {
			return httpx.E(409, "SANDBOX_NOT_READY", "当前执行没有可用沙箱")
		}
		out.Access, out.Connection, e = s.accessRows(repo, binding.ComputerID, binding)
		if e != nil {
			return e
		}
		out.Access.CWD, e = commandDirectory(x.Context.Row.CWD, w.Workdir)
		if e != nil {
			return e
		}
		locked, e := repo.Lease(binding.RootRunID, true)
		if e != nil {
			return e
		}
		if locked == nil || locked.FenceVersion != binding.FenceVersion || locked.State != "active" {
			return httpx.E(409, "BINDING_CHANGED", "运行绑定已变化")
		}
		computer, e := repo.Computer(out.Access.ComputerID, false)
		if e != nil {
			return e
		}
		if computer == nil || computerCapabilities(computer).Execution != "supported" {
			return httpx.E(409, "SANDBOX_EXECUTION_UNVERIFIED", "沙箱执行安全能力尚未验证")
		}
		declared, e := repo.CommandDeclared(callID)
		if e != nil {
			return e
		}
		if declared {
			return httpx.E(409, "SANDBOX_EXECUTION_ALREADY_EXISTS", "已有执行意图，不能重复派发")
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		deadline := agentcore.BoundedDeadline(now, 86400, deadlineValue(x.Root.DeadlineAt))
		if !deadline.After(now) {
			return httpx.E(409, "DEADLINE_EXCEEDED", "执行期限已到")
		}
		out.Spec = sandboxcore.ExecSpec{Command: w.Command, CWD: out.Access.CWD, Background: true, MaxOutputBytes: 32 << 10}
		if key == "exec_cred" {
			if e = credentialSpec(&out.Spec, w, deadline); e != nil {
				return e
			}
		}
		encoded, e := json.Marshal(out.Spec)
		if e != nil {
			return e
		}
		hash := sha256.Sum256(encoded)
		out.Row = CloudExecutionRow{ComputerID: out.Access.ComputerID, BackendGeneration: out.Access.BackendGeneration, InstanceID: out.Access.InstanceID, RootRunID: x.Root.ID, RunID: x.Run.ID, ToolCallID: callID, ExecutionOrdinal: 1, ExecutionToken: NewStorageKey(), IsBackground: *w.WaitMS == 0, Status: "prepared", CWD: out.Access.CWD, ExecutionSpecHash: hash[:], ExecutorEpoch: s.Epoch, FenceVersion: 1, CreatedAt: now, DeadlineAt: deadline, LastObservation: json.RawMessage(`{}`)}
		if e = repo.InsertCloudExecution(&out.Row); e != nil {
			return e
		}
		out.Metadata = SandboxExecutionMetadata{ExecutionID: out.Row.ID, ComputerID: out.Access.ComputerID, Description: w.Description, Command: w.Command, CWD: out.Row.CWD, Background: out.Row.IsBackground, State: "running"}
		out.Row.LastObservation, e = json.Marshal(out.Metadata)
		if e != nil {
			return e
		}
		if e = repo.SaveCloudExecution(&out.Row); e != nil {
			return e
		}
		out.Access.Execution = &ref
		return s.acquireReferences(st, repo, out.Access, "cloud_execution", strconv.FormatUint(out.Row.ID, 10))
	})
	return out, e
}

func (s *CloudService) ExecuteCommand(ctx context.Context, ref agentcore.ExecutionRef, callID uint64, w CommandRequest) (CommandResult, error) {
	if w.Credentials != nil || w.Output != "" {
		return CommandResult{Executed: new(false)}, httpx.Invalid("credentials", "unsupported")
	}
	return s.executeCommand(ctx, ref, callID, "exec", w)
}

func (s *CloudService) ExecuteCredentialCommand(ctx context.Context, ref agentcore.ExecutionRef, callID uint64, w CommandRequest) (CommandResult, error) {
	if err := credentialRequest(w); err != nil {
		return CommandResult{Executed: new(false)}, err
	}
	return s.executeCommand(ctx, ref, callID, "exec_cred", w)
}

func (s *CloudService) executeCommand(ctx context.Context, ref agentcore.ExecutionRef, callID uint64, key string, w CommandRequest) (CommandResult, error) {
	no := false
	out := CommandResult{Executed: &no}
	w, e := normalizeCommandRequest(w)
	if e != nil {
		return out, e
	}
	claim, e := s.reserveCommand(ctx, ref, callID, key, w)
	if e != nil {
		return out, e
	}
	out.Execution = claim.Metadata
	claim.Access.Provider, e = s.openProvider(ctx, claim.Connection)
	if e != nil {
		out.Execution.State = "completed"
		out.Reason = remoteSandboxError(e)
		if settle := s.settleCommand(ctx, claim.Row, claim.Access, out.Execution, sandboxcore.ExecResult{}, e, false); settle != nil {
			return out, settle
		}
		return out, e
	}
	var env map[string]string
	// A second short authorization transaction closes the preparation window.
	// Once dispatching is durable, a crash never authorizes replay.
	e = s.cloudBackground(ctx, func(tx identity.Tx, r Repository, st StateRepository, repo CloudRepository) error {
		x, err := s.Host.lockExecution(tx, r, st, ref, true)
		if err != nil {
			return err
		}
		call, err := commandTool(st, ref, callID, key)
		if err != nil {
			return err
		}
		if err = currentCommandPermission(r, st, x.Agent.ID, call); err != nil {
			return err
		}
		row, err := lockCommandRows(repo, claim.Row, claim.Access)
		if err != nil {
			return err
		}
		if row.Status != "prepared" {
			return httpx.E(409, "SANDBOX_EXECUTION_ALREADY_EXISTS", "已有执行意图，不能重复派发")
		}
		binding, err := repo.Lease(row.RootRunID, false)
		if err != nil {
			return err
		}
		if binding == nil || binding.FenceVersion != claim.Access.BindingFence || binding.State != "active" {
			return httpx.E(409, "BINDING_CHANGED", "运行绑定已变化")
		}
		computer, err := repo.Computer(claim.Access.ComputerID, false)
		if err != nil {
			return err
		}
		if computer == nil || computerCapabilities(computer).Execution != "supported" {
			return httpx.E(409, "SANDBOX_EXECUTION_UNVERIFIED", "沙箱执行安全能力尚未验证")
		}
		if key == "exec_cred" {
			env, err = s.credentialEnv(tx, x.Execution, call, w)
			return err
		}
		return nil
	})
	if e != nil {
		out.Execution.State = "completed"
		out.Reason = remoteSandboxError(e)
		if settle := s.settleCommand(ctx, claim.Row, claim.Access, out.Execution, sandboxcore.ExecResult{}, e, false); settle != nil {
			return out, settle
		}
		return out, e
	}
	callbacks := sandboxcore.ExecCallbacks{
		Started: func(callbackCtx context.Context, handle sandboxcore.ExecutionHandle) error {
			return s.recordCommandHandle(callbackCtx, claim, handle)
		}, Finished: func(c context.Context, r sandboxcore.ExecResult, cause error) {
			_ = s.settleCommand(c, claim.Row, claim.Access, claim.Metadata, r, cause, true)
		},
	}
	var capture commandCapture
	if w.Output == "redacted" {
		callbacks.Output = capture.collect
	}
	spec := claim.Spec
	spec.Env = env
	result, e := s.foundation().Dispatch(ctx, sandboxes.Execution{ID: claim.Row.ID, InstanceID: claim.Row.InstanceID, LeaseID: claim.Row.SandboxLeaseID, FenceVersion: claim.Row.FenceVersion}, spec, callbacks)
	out.Execution.Truncated = out.Execution.Truncated || result.OutputTruncated
	out.Execution.State, out.Execution.ExitCode = commandProjection(result, e, true)
	out.Reason = remoteSandboxError(e)
	if result.Handle != nil {
		yes := true
		out.Executed = &yes
	} else if mayHaveExecuted(e, true) {
		out.Executed = nil
	}
	if settle := s.settleCommand(ctx, claim.Row, claim.Access, out.Execution, result, e, true); settle != nil {
		out.Execution.State = "outcome_unknown"
		out.Execution.ExitCode = nil
		out.Reason = "SANDBOX_SETTLEMENT_FAILED"
		return out, settle
	}
	if key == "exec_cred" {
		if e != nil && result.Handle != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = s.reconcileCommand(cleanup, claim.Row, true)
		}
		if w.Output == "redacted" {
			capture.filtered(&out.Execution, env, w.Credentials)
		}
		return out, e
	}
	if e == nil && result.Handle != nil && result.Running && *w.WaitMS > 0 {
		row := claim.Row
		row.RemoteExecutionID = &result.Handle.ID
		waitErr := s.waitCommand(ctx, row, claim.Access, &out.Execution, time.Duration(*w.WaitMS)*time.Millisecond)
		if waitErr != nil {
			out.Execution.State = "outcome_unknown"
			out.Reason = remoteSandboxError(waitErr)
			return out, waitErr
		}
		if out.Execution.State != "completed" {
			if err := s.markBackground(ctx, claim, &out.Execution); err != nil {
				return out, err
			}
		}
	}
	if e == nil && result.Handle != nil {
		log, err := claim.Access.Provider.ReadExecutionOutput(ctx, *result.Handle, sandboxcore.PreviewCursor, 12<<10)
		if err == nil {
			applyTaskOutput(&out.Execution, log)
			out.Cursor = strconv.FormatInt(log.Cursor, 10)
		} else {
			out.Execution.Incomplete = true
		}
	}
	return out, e
}

func lockCommandRows(repo CloudRepository, expected CloudExecutionRow, access *SandboxAccess) (*CloudExecutionRow, error) {
	w, e := repo.Computer(access.ComputerID, true)
	if e != nil {
		return nil, e
	}
	if w == nil {
		return nil, integrity()
	}
	v, e := repo.Computer(access.ComputerID, true)
	if e != nil {
		return nil, e
	}
	if v == nil || v.ID != w.ID || v.BackendGeneration != access.BackendGeneration || v.InstanceID != access.InstanceID {
		return nil, integrity()
	}
	b, e := repo.Lease(access.BindingID, true)
	if e != nil {
		return nil, e
	}
	if b == nil || b.ComputerID == 0 || b.ComputerID != w.ID {
		return nil, integrity()
	}
	row, e := repo.CloudExecution(expected.ID, true)
	if e != nil {
		return nil, e
	}
	if row == nil || row.RootRunID != b.RootRunID || row.ExecutorEpoch != expected.ExecutorEpoch || row.FenceVersion != expected.FenceVersion || row.ExecutionToken != expected.ExecutionToken {
		return nil, httpx.E(409, "EXECUTION_FENCED", "执行观察已过期")
	}
	return row, nil
}

func (s *CloudService) recordCommandHandle(ctx context.Context, claim commandClaim, handle sandboxcore.ExecutionHandle) error {
	if handle.Resource != claim.Access.Resource || handle.ID == "" {
		return integrity()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, _ StateRepository, repo CloudRepository) error {
		row, e := lockCommandRows(repo, claim.Row, claim.Access)
		if e != nil {
			return e
		}
		if row.RemoteExecutionID != nil && *row.RemoteExecutionID != handle.ID {
			return integrity()
		}
		if row.FinishedAt != nil {
			return httpx.E(409, "EXECUTION_FENCED", "执行已结束")
		}
		row.RemoteExecutionID = &handle.ID
		now := time.Now().UTC().Truncate(time.Millisecond)
		row.StartedAt = &now
		row.LastObservedAt = &now
		if row.CancelRequestedAt == nil {
			row.Status = "running"
		}
		return repo.SaveCloudExecution(row)
	})
}

func mayHaveExecuted(cause error, dispatched bool) bool {
	if !dispatched {
		return false
	}
	if cause == nil {
		return true
	}
	var remote *sandboxcore.Error
	if errors.As(cause, &remote) {
		return remote.Unknown
	}
	return true
}

func commandProjection(result sandboxcore.ExecResult, cause error, dispatched bool) (string, *int) {
	if cause == nil && result.Handle != nil && !result.Running && result.ExitCode != nil {
		exit := int(*result.ExitCode)
		return "completed", &exit
	}
	if cause == nil && result.Handle != nil && result.Running {
		return "running", nil
	}
	if !mayHaveExecuted(cause, dispatched) && result.Handle == nil {
		return "completed", nil
	}
	return "outcome_unknown", nil
}

func (s *CloudService) settleCommand(ctx context.Context, expected CloudExecutionRow, access *SandboxAccess, meta SandboxExecutionMetadata, result sandboxcore.ExecResult, cause error, dispatched bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, st StateRepository, repo CloudRepository) error {
		row, e := lockCommandRows(repo, expected, access)
		if e != nil {
			return e
		}
		if row.FinishedAt != nil {
			return releaseCommandReferences(st, repo, row.ID, time.Now().UTC(), json.RawMessage(`{"terminal_execution":true}`))
		}
		if result.Handle != nil {
			if result.Handle.Resource != access.Resource || row.RemoteExecutionID != nil && *row.RemoteExecutionID != result.Handle.ID {
				return integrity()
			}
			row.RemoteExecutionID = &result.Handle.ID
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		row.LastObservedAt = &now
		state, exit := commandProjection(result, cause, dispatched)
		meta.State, meta.ExitCode = state, exit
		terminal := state == "completed"
		switch state {
		case "completed":
			row.Status = "exited"
			if exit == nil {
				row.Status = "failed"
			}
			row.ExitCode = exit
			row.FinishedAt = &now
		case "running":
			row.Status = "running"
			if row.CancelRequestedAt != nil {
				row.Status = "cancelling"
				meta.State = "cancel_requested"
			}
		default:
			row.Status = "outcome_unknown"
		}
		if cause != nil {
			code := remoteSandboxError(cause)
			row.ErrorCode = &code
		} else {
			row.ErrorCode = nil
		}
		row.LastObservation, e = json.Marshal(meta)
		if e != nil {
			return e
		}
		if e = repo.SaveCloudExecution(row); e != nil {
			return e
		}
		if terminal {
			return releaseCommandReferences(st, repo, row.ID, now, json.RawMessage(`{"terminal_execution":true}`))
		}
		if state == "outcome_unknown" {
			return unknownCommandReferences(st, repo, row.ID, now)
		}
		return nil
	})
}

func releaseCommandReferences(st StateRepository, repo CloudRepository, executionID uint64, now time.Time, evidence json.RawMessage) error {
	refs, e := repo.HolderReferences("cloud_execution", strconv.FormatUint(executionID, 10), true)
	if e != nil {
		return e
	}
	for i := range refs {
		ref := &refs[i]
		if ref.State == "released" {
			continue
		}
		ref.State = "released"
		ref.FenceVersion++
		ref.UpdatedAt = now
		ref.ReleasedAt = &now
		ref.LastVerifiedAt = &now
		reason := "execution_terminal_verified"
		ref.ReleaseReason = &reason
		ref.ReleaseEvidence = evidence
		if e = st.SaveResourceReference(ref); e != nil {
			return e
		}
	}
	return nil
}
func unknownCommandReferences(st StateRepository, repo CloudRepository, executionID uint64, now time.Time) error {
	refs, e := repo.HolderReferences("cloud_execution", strconv.FormatUint(executionID, 10), true)
	if e != nil {
		return e
	}
	for i := range refs {
		ref := &refs[i]
		if ref.State == "released" {
			continue
		}
		ref.State = "unknown"
		ref.FenceVersion++
		ref.UpdatedAt = now
		reason := "execution_result_unconfirmed"
		ref.ReleaseReason = &reason
		ref.ReleaseEvidence = json.RawMessage(`{"physical_completion_verified":false}`)
		if e = st.SaveResourceReference(ref); e != nil {
			return e
		}
	}
	return nil
}

func metadataFromCommand(row *CloudExecutionRow) (SandboxExecutionMetadata, error) {
	var meta SandboxExecutionMetadata
	if json.Unmarshal(row.LastObservation, &meta) != nil || meta.ExecutionID != row.ID {
		return meta, integrity()
	}
	meta.Background = row.IsBackground
	meta.ExitCode = row.ExitCode
	if row.FinishedAt != nil {
		meta.State = "completed"
		return meta, nil
	}
	switch row.Status {
	case "exited", "failed":
		meta.State = "completed"
	case "cancelling", "cancel_pending":
		meta.State = "cancel_requested"
		meta.ExitCode = nil
	case "outcome_unknown":
		meta.State = "outcome_unknown"
		meta.ExitCode = nil
	default:
		meta.State = "running"
		meta.ExitCode = nil
	}
	return meta, nil
}

// Access is intentionally root-family scoped. A model cannot inspect or cancel
// another Run's process by guessing a local execution ID, even for the same user.
func (s *CloudService) commandAccess(ctx context.Context, ref agentcore.ExecutionRef, callID, executionID uint64, key string, arguments processArguments) (*SandboxAccess, *CloudExecutionRow, error) {
	var row *CloudExecutionRow
	e := s.cloudBackground(ctx, func(tx identity.Tx, r Repository, st StateRepository, repo CloudRepository) error {
		x, err := s.Host.lockExecution(tx, r, st, ref, true)
		if err != nil {
			return err
		}
		call, err := commandTool(st, ref, callID, key)
		if err != nil {
			return err
		}
		if err = currentCommandPermission(r, st, x.Agent.ID, call); err != nil {
			return err
		}
		prepared, err := preparedCall(st, ref, call)
		if err != nil {
			return err
		}
		if !matchesProcessArguments(prepared.Call.Arguments, arguments) {
			return integrity()
		}
		row, err = repo.CloudExecution(executionID, false)
		if err != nil {
			return err
		}
		if row == nil || row.RootRunID != uint64(ref.RootRunID) {
			return missing()
		}
		if key == "task_output" {
			original, err := st.ToolCall(row.ToolCallID, false)
			if err != nil {
				return err
			}
			if original == nil || original.ToolKey != "exec" {
				return httpx.E(409, "COMMAND_OUTPUT_UNAVAILABLE", "此命令未保留原始输出")
			}
		}
		return nil
	})
	if e != nil {
		return nil, nil, e
	}
	access, e := s.AcquireExecutionComputer(ctx, ref, callID, "tool_call", strconv.FormatUint(callID, 10))
	if e != nil {
		return nil, nil, e
	}
	if row.RootRunID != access.BindingID {
		_ = s.ReleaseReferences(ctx, access, json.RawMessage(`{"physical_request_started":false}`))
		return nil, nil, missing()
	}
	return access, row, nil
}

func (s *CloudService) TaskKill(ctx context.Context, ref agentcore.ExecutionRef, callID, executionID uint64) (CommandResult, error) {
	access, row, e := s.commandAccess(ctx, ref, callID, executionID, "task_kill", processArguments{ExecutionID: executionID})
	if e != nil {
		return CommandResult{}, e
	}
	defer func() { _ = s.ReleaseReferences(ctx, access, json.RawMessage(`{"cancel_request_finished":true}`)) }()
	meta, e := metadataFromCommand(row)
	if e != nil {
		return CommandResult{}, e
	}
	if row.FinishedAt != nil {
		return observedCommand(meta), nil
	}
	if e = s.waitCommand(ctx, *row, access, &meta, 0); e != nil {
		return CommandResult{}, e
	}
	if meta.State == "completed" {
		return observedCommand(meta), nil
	}
	retry := row.CancelRequestedAt != nil && (meta.State == "running" || meta.State == "cancel_requested")
	e = s.cancelCommand(ctx, *row, access, retry)
	if e == nil {
		meta.State = "cancel_requested"
		return observedCommand(meta), nil
	}
	// The command may have exited between inspection and the interrupt.
	if observeErr := s.waitCommand(ctx, *row, access, &meta, 0); observeErr == nil && meta.State == "completed" {
		return observedCommand(meta), nil
	}
	meta.State = "outcome_unknown"
	return CommandResult{Execution: meta, Reason: remoteSandboxError(e)}, e
}

func (s *CloudService) cancelCommand(ctx context.Context, expected CloudExecutionRow, access *SandboxAccess, retry bool) error {
	var handle *sandboxcore.ExecutionHandle
	unknown := false
	e := s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, _ StateRepository, repo CloudRepository) error {
		row, err := lockCommandRows(repo, expected, access)
		if err != nil {
			return err
		}
		if row.FinishedAt != nil || row.CancelRequestedAt != nil && !retry {
			return nil
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		row.Status = "cancelling"
		if row.RemoteExecutionID != nil {
			if row.CancelRequestedAt == nil {
				row.CancelRequestedAt = &now
			}
			h := sandboxcore.ExecutionHandle{Resource: access.Resource, ID: *row.RemoteExecutionID}
			handle = &h
		} else {
			row.Status = "outcome_unknown"
			unknown = true
		}
		return repo.SaveCloudExecution(row)
	})
	if e != nil {
		return e
	}
	if unknown {
		return &sandboxcore.Error{Code: "SANDBOX_EXECUTION_UNCONFIRMED", Unknown: true}
	}
	if handle == nil {
		return nil
	}
	// A cancellation acknowledgment leaves occupancy held until exit is observed.
	return access.Provider.CancelExecution(ctx, *handle)
}

// ReconcileExecutions reads known remote handles, never repeats a launch. It
// runs without user credentials because it only observes/cancels already
// authorized physical work and releases proven-terminal resource references.
func (s *CloudService) ReconcileExecutions(ctx context.Context, bindingID uint64) error {
	var rows []CloudExecutionRow
	e := s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, _ StateRepository, repo CloudRepository) error {
		var err error
		rows, err = repo.LeaseExecutions(bindingID)
		return err
	})
	if e != nil {
		return e
	}
	var failures []error
	for _, row := range rows {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		if e = s.reconcileCommand(ctx, row); e != nil {
			failures = append(failures, e)
		} else if e = s.reconcileCommandTool(ctx, row.ID); e != nil {
			failures = append(failures, e)
		}
	}
	if err := s.reconcilePAPISteps(ctx, bindingID); err != nil {
		failures = append(failures, err)
	}
	if err := s.reconcileCommandReadReferences(ctx, bindingID); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// Command inspection is independent from the logical tool result. Reconcile
// an ended command even when Stop or a lost callback committed unknown first.
func (s *CloudService) reconcileCommandTool(ctx context.Context, executionID uint64) error {
	var evidence *agentcore.ReconciliationEvidence
	err := s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, st StateRepository, cr CloudRepository) error {
		row, err := cr.CloudExecution(executionID, false)
		if err != nil || row == nil || row.FinishedAt == nil {
			return err
		}
		call, err := st.ToolCall(row.ToolCallID, false)
		if err != nil || call == nil || call.ResultEventSeq == nil || call.Status != "outcome_unknown" || call.ReconciledOutcome != nil {
			return err
		}
		if call.RunID != row.RunID || call.RootRunID != row.RootRunID || (call.ToolKey != "exec" && call.ToolKey != "exec_cred") {
			return integrity()
		}
		status := "cancelled"
		var executed *bool
		if row.RemoteExecutionID != nil {
			executed = new(true)
			if row.ExitCode != nil && row.CancelRequestedAt == nil {
				status = "failed"
				if *row.ExitCode == 0 {
					status = "succeeded"
				}
			}
		} else if row.ErrorCode != nil && *row.ErrorCode == "EXECUTION_NOT_DISPATCHED" {
			executed = new(false)
		}
		evidence = &agentcore.ReconciliationEvidence{Ref: agentcore.ExecutionRef{SessionID: agentcore.ID(call.SessionID), RunID: agentcore.ID(call.RunID), RootRunID: agentcore.ID(call.RootRunID), Epoch: call.ExecutorEpoch, Fence: call.FenceVersion}, CallID: agentcore.ID(call.ID), ObservedStatus: status, Executed: executed, Reason: "physical_execution_ended", ObservedAt: *row.FinishedAt}
		return nil
	})
	if err != nil || evidence == nil {
		return err
	}
	receipt, err := s.Host.RecordReconciliation(ctx, *evidence)
	if err == nil && s.Host.Committed != nil {
		s.Host.Committed(ctx, receipt)
	}
	return err
}

func (s *CloudService) reconcileCommandReadReferences(ctx context.Context, bindingID uint64) error {
	return s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, st StateRepository, repo CloudRepository) error {
		binding, e := repo.Lease(bindingID, false)
		if e != nil {
			return e
		}
		if binding == nil || binding.ComputerID == 0 {
			return nil
		}
		if _, e = repo.Computer(binding.ComputerID, true); e != nil {
			return e
		}
		refs, e := repo.ActiveResourceReferences("cloud_lease", bindingID)
		if e != nil {
			return e
		}
		for _, ref := range refs {
			if ref.HolderKind != "tool_call" {
				continue
			}
			id, e := strconv.ParseUint(ref.HolderID, 10, 64)
			if e != nil {
				return integrity()
			}
			call, e := st.ToolCall(id, false)
			if e != nil {
				return e
			}
			if call == nil || call.ResultEventSeq == nil || call.RootRunID != binding.RootRunID {
				continue
			}
			if call.ToolKey != "task_list" && call.ToolKey != "task_output" && call.ToolKey != "task_kill" {
				continue
			}
			// A logical stop does not prove the current observer has returned.
			// Its own release callback will publish that evidence.
			if isCommandRead(call) && call.ExecutorEpoch == s.Epoch && call.Status == "outcome_unknown" && call.ReconciledOutcome == nil {
				continue
			}
			// These calls only observe or request cancellation. The actual process
			// keeps independent sandbox_execution references until its exit is known.
			held, e := repo.HolderReferences("tool_call", ref.HolderID, true)
			if e != nil {
				return e
			}
			now := time.Now().UTC().Truncate(time.Millisecond)
			for i := range held {
				v := &held[i]
				if v.State == "released" {
					continue
				}
				v.State = "released"
				v.FenceVersion++
				v.UpdatedAt = now
				v.ReleasedAt = &now
				v.LastVerifiedAt = &now
				reason := "observational_tool_terminal"
				v.ReleaseReason = &reason
				v.ReleaseEvidence = json.RawMessage(`{"observational_tool_terminal":true}`)
				if e = st.SaveResourceReference(v); e != nil {
					return e
				}
			}
		}
		return nil
	})
}

func (s *CloudService) reconcileCommand(ctx context.Context, initial CloudExecutionRow, forceCancel ...bool) error {
	var row *CloudExecutionRow
	var access *SandboxAccess
	var connection CloudConnection
	mustCancel := false
	observeRuntime := false
	e := s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, st StateRepository, repo CloudRepository) error {
		binding, err := repo.Lease(initial.RootRunID, false)
		if err != nil {
			return err
		}
		if binding == nil || binding.ComputerID == 0 || binding.InstanceID == nil {
			return integrity()
		}
		w, err := repo.Computer(binding.ComputerID, true)
		if err != nil {
			return err
		}
		if w == nil {
			return integrity()
		}
		instance, err := repo.Computer(binding.ComputerID, true)
		if err != nil {
			return err
		}
		if instance == nil {
			return integrity()
		}
		binding, err = repo.Lease(binding.RootRunID, true)
		if err != nil {
			return err
		}
		if binding == nil {
			return integrity()
		}
		row, err = repo.CloudExecution(initial.ID, true)
		if err != nil {
			return err
		}
		if row == nil {
			return integrity()
		}
		if row.ComputerID != instance.ID || row.BackendGeneration != instance.BackendGeneration || row.InstanceID != instance.InstanceID {
			return httpx.E(409, "CLOUD_EXECUTION_FENCED", "执行所属环境代次已变化")
		}
		access = &SandboxAccess{BindingID: binding.RootRunID, ComputerID: w.ID, BackendGeneration: instance.BackendGeneration, InstanceID: instance.InstanceID, StorageGeneration: instance.StorageGeneration, BindingFence: binding.FenceVersion, CWD: row.CWD}
		now := time.Now().UTC().Truncate(time.Millisecond)
		if row.FinishedAt != nil {
			return releaseCommandReferences(st, repo, row.ID, now, json.RawMessage(`{"terminal_execution":true}`))
		}
		if instance.DeletedAt != nil {
			row.Status = "failed"
			row.FinishedAt = &now
			row.LastObservedAt = &now
			reason := "SANDBOX_TERMINATED"
			row.ErrorCode = &reason
			if err = repo.SaveCloudExecution(row); err != nil {
				return err
			}
			return releaseCommandReferences(st, repo, row.ID, now, json.RawMessage(`{"sandbox_termination_verified":true}`))
		}
		root, err := st.Run(row.RootRunID, false)
		if err != nil {
			return err
		}
		if root == nil {
			return integrity()
		}
		mustCancel = len(forceCancel) > 0 && forceCancel[0] || agentcore.RunStatus(root.Status).Terminal() || root.Status == "stopping" || !now.Before(row.DeadlineAt) || !beforeDeadline(now, root.DeadlineAt)
		if row.Status == "prepared" && (row.ExecutorEpoch != s.Epoch || mustCancel) {
			row.Status = "failed"
			row.FinishedAt = &now
			reason := "EXECUTION_NOT_DISPATCHED"
			row.ErrorCode = &reason
			if err = repo.SaveCloudExecution(row); err != nil {
				return err
			}
			return releaseCommandReferences(st, repo, row.ID, now, json.RawMessage(`{"physical_request_started":false}`))
		}
		takeover := row.ExecutorEpoch != s.Epoch
		if takeover {
			row.ExecutorEpoch = s.Epoch
			row.FenceVersion++
			if err = repo.SaveCloudExecution(row); err != nil {
				return err
			}
		}
		if row.RemoteExecutionID == nil {
			if !takeover && (row.Status == "prepared" || row.Status == "dispatching" && !mustCancel) {
				return nil
			}
			row.Status = "outcome_unknown"
			if err = repo.SaveCloudExecution(row); err != nil {
				return err
			}
			if err = unknownCommandReferences(st, repo, row.ID, now); err != nil {
				return err
			}
		}
		observeRuntime = true
		provider, err := s.Connection()
		if err != nil {
			return err
		}
		if provider == nil {
			return integrity()
		}
		connection, err = s.runtimeConnection(provider)
		if err != nil {
			return err
		}
		access.Resource, err = s.resource(instance)
		return err
	})
	if e != nil || row == nil || row.FinishedAt != nil || !observeRuntime {
		return e
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	access.Provider, e = s.openProvider(bounded, connection)
	if e != nil {
		return e
	}
	actual, inspectErr := access.Provider.Inspect(bounded, access.Resource)
	if inspectErr == nil && (actual.State == "absent" || actual.State == "terminated") {
		return s.settleAbsentCommand(ctx, row, access)
	}
	// Losing an execution handle is not proof that the command stopped.
	// Runtime absence is sufficient proof, and can be verified without a handle.
	if row.RemoteExecutionID == nil {
		return inspectErr
	}
	if mustCancel {
		if e = s.cancelCommand(bounded, *row, access, false); e != nil {
			return e
		}
	}
	result, remoteErr := access.Provider.InspectExecution(bounded, sandboxcore.ExecutionHandle{Resource: access.Resource, ID: *row.RemoteExecutionID})
	meta, e := metadataFromCommand(row)
	if e != nil {
		return e
	}
	return s.settleCommand(ctx, *row, access, meta, result, remoteErr, true)
}

func (s *CloudService) settleAbsentCommand(ctx context.Context, observed *CloudExecutionRow, access *SandboxAccess) error {
	return s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, st StateRepository, cr CloudRepository) error {
		computer, err := cr.Computer(observed.ComputerID, true)
		if err != nil {
			return err
		}
		row, err := cr.CloudExecution(observed.ID, true)
		if err != nil {
			return err
		}
		if computer == nil || row == nil {
			return integrity()
		}
		ref, err := s.resource(computer)
		if err != nil {
			return err
		}
		if ref != access.Resource || computer.BackendGeneration != observed.BackendGeneration || computer.InstanceID != observed.InstanceID || row.FenceVersion != observed.FenceVersion || row.ExecutorEpoch != observed.ExecutorEpoch {
			return httpx.E(409, "CLOUD_EXECUTION_FENCED", "执行所属环境代次已变化")
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		if row.FinishedAt == nil {
			code := "CLOUD_RUNTIME_MISSING"
			row.Status, row.ErrorCode, row.FinishedAt, row.LastObservedAt = "failed", &code, &now, &now
			row.LastObservation = json.RawMessage(`{"runtime_absence_verified":true}`)
			if err = cr.SaveCloudExecution(row); err != nil {
				return err
			}
			computer.State, computer.ErrorCode, computer.LastObservedAt, computer.UpdatedAt = "unavailable", &code, &now, now
			computer.RowVersion++
			if err = cr.SaveComputer(computer); err != nil {
				return err
			}
		}
		return releaseCommandReferences(st, cr, row.ID, now, json.RawMessage(`{"runtime_absence_verified":true}`))
	})
}
