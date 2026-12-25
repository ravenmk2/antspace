package mysql

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	core "github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modelcore"
	a "github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
	"github.com/ravenmk2/antspace/internal/platform/workqueue"
	sb "github.com/ravenmk2/antspace/internal/sandboxcore"
)

func init() {
	agentIntegrationCases = append(agentIntegrationCases, struct {
		Name string
		Run  func(*testing.T, *agentIntegrationFixture)
	}{"sandbox_commands", sandboxCommandsIntegration})
}

type commandMemoryProvider struct {
	*sandboxMemoryProvider
	executions        map[string]sb.ExecResult
	launches, cancels int
	outputReads       int
	unknownNext       bool
	afterStarted      func(sb.ExecutionHandle)
}

func (p *commandMemoryProvider) Exec(ctx context.Context, ref sb.ResourceRef, spec sb.ExecSpec, callbacks sb.ExecCallbacks) (sb.ExecResult, error) {
	p.launches++
	if spec.Timeout != 0 && len(spec.Env) == 0 {
		return sb.ExecResult{}, fmt.Errorf("unexpected command runtime limit %s", spec.Timeout)
	}
	if p.unknownNext {
		p.unknownNext = false
		return sb.ExecResult{}, &sb.Error{Code: "SANDBOX_TRANSPORT_UNKNOWN", Unknown: true}
	}
	if spec.UID != nil || spec.GID != nil {
		return sb.ExecResult{}, fmt.Errorf("workload identity missing")
	}
	h := sb.ExecutionHandle{Resource: ref, ID: fmt.Sprintf("command-%d", p.launches)}
	if err := callbacks.Started(ctx, h); err != nil {
		return sb.ExecResult{Handle: &h}, err
	}
	if p.afterStarted != nil {
		p.afterStarted(h)
	}
	if len(spec.Env) > 0 {
		if spec.Background || spec.Timeout <= 0 || spec.Env["REPO_TOKEN"] != "fixture-credential" || spec.Command != "repo-cli list" {
			return sb.ExecResult{}, fmt.Errorf("invalid credential command")
		}
		if callbacks.Output != nil {
			for _, frame := range []string{"token: fixture-", "credential\nready"} {
				if err := callbacks.Output(ctx, sb.Output{Stream: "stdout", Text: frame}); err != nil {
					return sb.ExecResult{}, err
				}
			}
		}
		result := sb.ExecResult{Handle: &h, ExitCode: new(int32)}
		p.executions[h.ID] = result
		return result, nil
	}
	result := sb.ExecResult{Handle: &h, Running: true}
	p.executions[h.ID] = result
	return result, nil
}
func (p *commandMemoryProvider) InspectExecution(_ context.Context, h sb.ExecutionHandle) (sb.ExecResult, error) {
	result, ok := p.executions[h.ID]
	if !ok {
		return sb.ExecResult{}, &sb.Error{Code: "SANDBOX_EXECUTION_UNCONFIRMED", Unknown: true}
	}
	return result, nil
}
func (p *commandMemoryProvider) CancelExecution(context.Context, sb.ExecutionHandle) error {
	p.cancels++
	return nil // acceptance deliberately does not change the observed process state
}
func (p *commandMemoryProvider) ReadExecutionOutput(_ context.Context, _ sb.ExecutionHandle, cursor int64, maxBytes int) (sb.ExecutionOutput, error) {
	if cursor == sb.PreviewCursor {
		return sb.ExecutionOutput{}, nil
	}
	p.outputReads++
	const output = "first\nsecond\n"
	start := min(cursor, int64(len(output)))
	end := min(start+int64(maxBytes), int64(len(output)))
	return sb.ExecutionOutput{Stdout: output[start:end], Cursor: end, Truncated: end < int64(len(output))}, nil
}

type commandMemoryFactory struct{ provider *commandMemoryProvider }

func (f commandMemoryFactory) Open(context.Context, sb.Connection) (sb.Provider, error) {
	return f.provider, nil
}

func sandboxCommandsIntegration(t *testing.T, f *agentIntegrationFixture) {
	ctx, host := f.Context, f.Agents
	oldCatalog, oldEpoch, oldSandboxes := host.Catalog, host.Epoch, host.Sandboxes
	t.Cleanup(func() { host.Catalog, host.Epoch, host.Sandboxes = oldCatalog, oldEpoch, oldSandboxes })
	host.Epoch = "sandbox-command-test"
	host.Catalog = a.ResourceCatalog{Tool: func(_ context.Context, _ identity.Tx, key string) (*a.ToolDescriptor, error) {
		class := "side_effect"
		if key == "task_output" || key == "task_list" {
			class = "read_only"
		}
		return &a.ToolDescriptor{Key: key, Name: key, Source: a.ToolSource{Kind: "builtin"}, ExecutionClass: class, RequiresSandbox: true, ParallelSafe: true, SupportedPolicies: []string{"allow", "deny", "confirm"}, Availability: a.Availability{Available: true}, Definition: modelcore.Tool{Name: key, Description: "Controlled command fixture", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil
	}, AuthorizeTool: func(context.Context, identity.Tx, core.ExecutionContext, a.ToolDescriptor, json.RawMessage, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"authorized":true}`), nil
	}}
	remote := &commandMemoryProvider{sandboxMemoryProvider: &sandboxMemoryProvider{resources: map[string]sb.Observation{}}, executions: map[string]sb.ExecResult{}}
	svc := &a.CloudService{Host: host, Epoch: host.Epoch, InstallationID: func() (string, error) { return f.Installation, nil }, Factory: commandMemoryFactory{remote}, Connection: fixtureConnection,
		PrepareWorkspace: func(context.Context, *a.SandboxAccess, uint64) error { return nil },
		VerifyEnvironment: func(context.Context, *a.SandboxAccess) (a.SandboxCapabilities, []a.DiagnosticCheck, error) {
			return a.SandboxCapabilities{Execution: "supported"}, []a.DiagnosticCheck{{Name: "controlled_test_fixture", Status: "succeeded"}}, nil
		}}
	svc.EndpointTargets = func(string) ([]string, error) { return []string{"192.0.2.18"}, nil }
	host.Sandboxes = svc
	configureTestCloud(t, f, svc)
	var e error
	agent := sandboxRobotChatAgent(t, f, "per_run")
	commandSetPolicies(t, f, agent.ID, "allow")
	x := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "background process lifecycle")
	binding, e := svc.Acquire(ctx, x)
	if e != nil || binding == nil {
		t.Fatal("acquire command binding", e)
	}
	if _, e = host.ActivateBinding(ctx, x.Ref, *binding); e != nil {
		t.Fatal(e)
	}
	x.Binding = binding
	request := a.CommandRequest{Description: "Print background message", Workdir: "/tmp/研发", Command: "printf background", WaitMS: new(25)}
	args, _ := json.Marshal(request)
	call := commandDeclare(t, f, x, 1, "exec", string(args))
	remote.afterStarted = func(h sb.ExecutionHandle) {
		var persisted string
		if e := f.Store.db.GetContext(ctx, &persisted, "SELECT e.remote_execution_id FROM sandbox_execution e JOIN agent_sandbox_execution a ON a.sandbox_execution_id=e.id WHERE a.tool_call_id=?", uint64(call.ID)); e != nil || persisted != h.ID {
			t.Fatal("execution ID not durable before output", e)
		}
	}
	launched, e := svc.ExecuteCommand(ctx, x.Ref, uint64(call.ID), request)
	if e != nil || launched.Execution.State != "running" || launched.Execution.CWD != "/tmp/研发" || !launched.Execution.Background || launched.Executed == nil || !*launched.Executed {
		t.Fatal("background launch", e)
	}
	remote.afterStarted = nil
	executionID := launched.Execution.ExecutionID
	commandAssertHeld(t, f, executionID, true)
	commandComplete(t, f, x, call, launched)
	readTask := func() a.CommandTask {
		t.Helper()
		res, err := svc.SessionTaskStatus(ctx, f.AdminToken, uint64(x.Ref.SessionID), uint64(call.ID))
		if err != nil {
			t.Fatal(err)
		}
		return res.Data.(a.CommandTask)
	}
	if task := readTask(); task.ID != executionID || task.State != "running" || task.ExitCode != nil {
		t.Fatalf("live task: %+v", task)
	}
	commandAssertHeld(t, f, executionID, true) // tool success is not process exit
	if _, e = svc.ExecuteCommand(ctx, x.Ref, uint64(call.ID), request); e == nil || remote.launches != 1 {
		t.Fatal("duplicate launch replayed", e)
	}
	listCall := commandDeclare(t, f, x, 2, "task_list", "{}")
	tasks, e := svc.TaskList(ctx, x.Ref, uint64(listCall.ID))
	if e != nil || len(tasks) != 1 || tasks[0].ID != executionID {
		t.Fatal("task listing", tasks, e)
	}
	yes := true
	if _, e = host.CompleteTool(ctx, x.Ref, core.ToolResult{Call: listCall, Observation: core.DispatchObservation{Status: "succeeded", Executed: &yes, Content: "task list"}}); e != nil {
		t.Fatal(e)
	}
	outputCall := commandDeclare(t, f, x, 3, "task_output", fmt.Sprintf(`{"task_id":"%d","cursor":"0"}`, executionID))
	for _, changed := range []struct {
		cursor string
		limit  int
	}{{"1", 0}, {"0", 1}} {
		_, e = svc.TaskOutput(ctx, x.Ref, uint64(outputCall.ID), executionID, changed.cursor, changed.limit)
		modelsExpectCode(t, e, "DATA_INTEGRITY_ERROR")
	}
	if remote.outputReads != 0 {
		t.Fatal("changed frozen output parameters reached provider")
	}
	output, e := svc.TaskOutput(ctx, x.Ref, uint64(outputCall.ID), executionID, "0", 0)
	if e != nil || output.Cursor != "13" || output.Execution.Stdout != "first\nsecond\n" || remote.outputReads != 1 {
		t.Fatal("background output cursor", output.Cursor, e)
	}
	commandComplete(t, f, x, outputCall, output)
	cancelCall := commandDeclare(t, f, x, 4, "task_kill", fmt.Sprintf(`{"task_id":"%d"}`, executionID))
	cancelled, e := svc.TaskKill(ctx, x.Ref, uint64(cancelCall.ID), executionID)
	if e != nil || cancelled.Execution.State != "cancel_requested" || remote.cancels != 1 {
		t.Fatal("cancel acceptance", e)
	}
	commandAssertHeld(t, f, executionID, true)
	commandComplete(t, f, x, cancelCall, cancelled)
	if e = svc.ReconcileExecutions(ctx, uint64(binding.ID)); e != nil {
		t.Fatal(e)
	}
	commandAssertHeld(t, f, executionID, true)
	if remote.cancels != 1 {
		t.Fatal("cancel was automatically repeated")
	}
	retryCall := commandDeclare(t, f, x, 5, "task_kill", fmt.Sprintf(`{"task_id":"%d"}`, executionID))
	retried, e := svc.TaskKill(ctx, x.Ref, uint64(retryCall.ID), executionID)
	if e != nil || retried.Execution.State != "cancel_requested" || remote.cancels != 2 {
		t.Fatal("explicit retry did not interrupt the still-running command", e)
	}
	commandComplete(t, f, x, retryCall, retried)
	for id, result := range remote.executions {
		code := int32(143)
		result.Running = false
		result.ExitCode = &code
		remote.executions[id] = result
	}
	if e = svc.ReconcileExecutions(ctx, uint64(binding.ID)); e != nil {
		t.Fatal(e)
	}
	commandAssertHeld(t, f, executionID, false)
	// Stop can win the race with a foreground command's result. Its immutable
	// unknown result must be reconciled before releasing the root lease.
	credentialCommandIntegration(t, f, x, svc, remote)
	stoppedCall := commandDeclare(t, f, x, 9, "exec", string(args))
	stopped, e := svc.ExecuteCommand(ctx, x.Ref, uint64(stoppedCall.ID), request)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = host.EndRoot(ctx, x.Ref, core.RunEnd{Status: core.Cancelled}); e != nil {
		t.Fatal(e)
	}
	if e = svc.ReconcileExecutions(ctx, uint64(binding.ID)); e != nil {
		t.Fatal(e)
	}
	commandAssertHeld(t, f, stopped.Execution.ExecutionID, true)
	for id, result := range remote.executions {
		result.Running, result.ExitCode = false, new(int32(143))
		remote.executions[id] = result
	}
	if e = svc.ReconcileExecutions(ctx, uint64(binding.ID)); e != nil {
		t.Fatal(e)
	}
	if e = svc.ProcessPending(ctx, 50); e != nil {
		t.Fatal(e)
	}
	if _, e = host.ConvergeDue(ctx, time.Now().UTC(), 100); e != nil {
		t.Fatal(e)
	}
	var settled int
	if e = f.Store.db.GetContext(ctx, &settled, "SELECT COUNT(*) FROM agent_run WHERE id=? AND settled_at IS NOT NULL", uint64(x.Ref.RunID)); e != nil || settled != 1 {
		t.Fatal("verified command exit did not release stopped turn", e)
	}
	if task := readTask(); task.State != "completed" || task.ExitCode == nil || *task.ExitCode != 143 {
		t.Fatalf("replayed task: %+v", task)
	}
	for _, order := range []string{"read_first", "stop_first", "restart", "task_list"} {
		t.Run(order, func(t *testing.T) {
			stoppedObservationIntegration(t, f, agent.ID, svc, remote, order)
		})
	}
	// Unknown-without-ID survives root termination and process restart without
	// repeating the POST. Only physical instance termination frees occupancy.
	y := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "uncertain command")
	yBinding, e := svc.Acquire(ctx, y)
	if e != nil || yBinding == nil {
		t.Fatal(e)
	}
	if _, e = host.ActivateBinding(ctx, y.Ref, *yBinding); e != nil {
		t.Fatal(e)
	}
	y.Binding = yBinding
	_, e = svc.SessionTaskStatus(ctx, f.AdminToken, uint64(y.Ref.SessionID), uint64(call.ID))
	modelsExpectCode(t, e, "NOT_FOUND")
	// Another root cannot observe that execution by guessing its local ID.
	foreignCall := commandDeclare(t, f, y, 1, "task_output", fmt.Sprintf(`{"task_id":"%d"}`, executionID))
	_, e = svc.TaskOutput(ctx, y.Ref, uint64(foreignCall.ID), executionID, "", 0)
	modelsExpectCode(t, e, "NOT_FOUND")
	no := false
	if _, e = host.CompleteTool(ctx, y.Ref, core.ToolResult{Call: foreignCall, Observation: core.DispatchObservation{Status: "failed", Executed: &no, Content: "not found"}}); e != nil {
		t.Fatal(e)
	}
	unknownCall := commandDeclare(t, f, y, 2, "exec", string(args))
	remote.unknownNext = true
	unknown, e := svc.ExecuteCommand(ctx, y.Ref, uint64(unknownCall.ID), request)
	if e == nil || unknown.Execution.State != "outcome_unknown" || unknown.Executed != nil {
		t.Fatal("unknown launch collapsed", e)
	}
	commandAssertHeld(t, f, unknown.Execution.ExecutionID, true)
	metadata, e := a.EncodeSandboxExecutionMetadata(unknown.Execution)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = host.CompleteTool(ctx, y.Ref, core.ToolResult{Call: unknownCall, Observation: core.DispatchObservation{Status: "outcome_unknown", Metadata: metadata, Content: "execution unconfirmed"}}); e != nil {
		t.Fatal(e)
	}
	runtimeEnd(t, f, y)
	commandAssertHeld(t, f, unknown.Execution.ExecutionID, true)
	before := remote.launches
	svc.Epoch = "sandbox-command-restarted"
	if e = svc.ReconcileExecutions(ctx, uint64(yBinding.ID)); e != nil {
		t.Fatal(e)
	}
	if remote.launches != before {
		t.Fatal("uncertain launch repeated after restart")
	}
	commandAssertHeld(t, f, unknown.Execution.ExecutionID, true)
	// Losing the actual runtime must settle an unknown command even though
	// the logical computer remains bound and cannot be deleted while busy.
	for id, resource := range remote.resources {
		if resource.Ref.Ownership.InstanceID == uint64(yBinding.ComputerID) {
			delete(remote.resources, id)
		}
	}
	if e = svc.ReconcileExecutions(ctx, uint64(yBinding.ID)); e != nil {
		t.Fatal(e)
	}
	commandAssertHeld(t, f, unknown.Execution.ExecutionID, false)
	var reconciled string
	if e = f.Store.db.GetContext(ctx, &reconciled, "SELECT reconciled_outcome FROM agent_tool_call WHERE id=?", uint64(unknownCall.ID)); e != nil || reconciled != "cancelled" {
		t.Fatal("verified runtime absence left tool result unreconciled", e)
	}
	var unavailable int
	if e = f.Store.db.GetContext(ctx, &unavailable, "SELECT COUNT(*) FROM cloud_computer WHERE id=? AND state='unavailable' AND deleted_at IS NULL", uint64(yBinding.ComputerID)); e != nil || unavailable != 1 {
		t.Fatal("runtime absence changed the logical computer identity", e)
	}
}

func stoppedObservationIntegration(t *testing.T, f *agentIntegrationFixture, agent uint64, svc *a.CloudService, remote *commandMemoryProvider, order string) {
	t.Helper()
	ctx, host := f.Context, f.Agents
	session := runtimeSession(t, f, agent).Configuration.ID
	x := runtimeClaim(t, f, session, "stop during output")
	binding, err := svc.Acquire(ctx, x)
	if err != nil || binding == nil {
		t.Fatal("acquire", err)
	}
	if _, err = host.ActivateBinding(ctx, x.Ref, *binding); err != nil {
		t.Fatal(err)
	}
	x.Binding = binding
	req := a.CommandRequest{Description: "Background task", Command: "printf output", WaitMS: new(int)}
	args, _ := json.Marshal(req)
	launch := commandDeclare(t, f, x, 1, "exec", string(args))
	result, err := svc.ExecuteCommand(ctx, x.Ref, uint64(launch.ID), req)
	if err != nil {
		t.Fatal(err)
	}
	commandComplete(t, f, x, launch, result)
	id := result.Execution.ExecutionID
	key, input := "task_output", fmt.Sprintf(`{"task_id":"%d"}`, id)
	if order == "task_list" {
		key, input = "task_list", "{}"
	}
	read := commandDeclare(t, f, x, 2, key, input)
	var access *a.SandboxAccess
	switch order {
	case "task_list":
		if _, err = svc.TaskList(ctx, x.Ref, uint64(read.ID)); err != nil {
			t.Fatal(err)
		}
	case "read_first":
		// Stop fences the callback between releasing the references and
		// committing the tool result.
		if _, err = svc.TaskOutput(ctx, x.Ref, uint64(read.ID), id, "", 0); err != nil {
			t.Fatal(err)
		}
	default:
		// Hold the same references as TaskOutput during its remote read.
		access, err = svc.AcquireExecutionComputer(ctx, x.Ref, uint64(read.ID), "tool_call", fmt.Sprint(uint64(read.ID)))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = host.StopRun(ctx, f.AdminToken, uint64(x.Ref.RunID), cryptox.ID(), a.StopRunWrite{}); err != nil {
		t.Fatal(err)
	}
	if _, err = host.EndRoot(ctx, x.Ref, core.RunEnd{Status: core.Cancelled}); err != nil {
		t.Fatal(err)
	}
	if access != nil {
		if err = svc.ReconcileExecutions(ctx, uint64(binding.ID)); err != nil {
			t.Fatal(err)
		}
		var active bool
		if err = f.Store.db.GetContext(ctx, &active, `SELECT reconciled_outcome IS NULL AND EXISTS(
			SELECT 1 FROM agent_resource_reference WHERE id=? AND released_at IS NULL)
			FROM agent_tool_call WHERE id=?`, access.ReferenceIDs[0], read.ID); err != nil || !active {
			t.Fatal("stop inferred the end of an active read", err)
		}
		wake := f.Store.WorkSignal(workqueue.Cloud)
		takeWake(wake)
		if order == "restart" {
			old := svc.Epoch
			svc.Epoch = "replacement-observer"
			defer func() { svc.Epoch = old }()
			if _, err = host.Recover(ctx, svc.Epoch, 100); err != nil {
				t.Fatal(err)
			}
		} else if err = svc.ReleaseReferences(ctx, access, json.RawMessage(`{"observation_finished":true}`)); err != nil {
			t.Fatal(err)
		}
		if !takeWake(wake) {
			t.Fatal("missing lease notification")
		}
	}
	assertObservation := func() {
		t.Helper()
		var n int
		if err := f.Store.db.GetContext(ctx, &n, `SELECT COUNT(*) FROM agent_tool_call c
			JOIN agent_event e ON e.run_id=c.run_id AND e.event_type='tool/reconciled'
			WHERE c.id=? AND c.status='outcome_unknown' AND c.reconciled_outcome='cancelled'
			AND c.result_event_seq<c.last_reconciled_seq`, read.ID); err != nil || n != 1 {
			t.Fatal("missing cancelled observation after stop", n, err)
		}
	}
	assertObservation()
	if _, err = host.RecordReconciliation(ctx, core.ReconciliationEvidence{Ref: x.Ref, CallID: read.ID, ObservedStatus: "failed", Executed: new(false), ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	assertObservation()
	next, err := host.SubmitInput(ctx, f.AdminToken, session, cryptox.ID(), a.InputCreate{Content: []core.TextBlock{{Type: "text", Text: "after stop"}}})
	if err != nil {
		t.Fatal(err)
	}
	launches := remote.launches
	drain := func() {
		t.Helper()
		if err := svc.ReconcileExecutions(ctx, uint64(binding.ID)); err != nil {
			t.Fatal(err)
		}
		if err := svc.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		if _, err := host.ConvergeDue(ctx, time.Now().UTC(), 100); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	commandAssertHeld(t, f, id, true)
	var held bool
	if err = f.Store.db.GetContext(ctx, &held, "SELECT active_run_id=? FROM agent_session WHERE id=?", x.Ref.RunID, session); err != nil || !held {
		t.Fatal("a running process lost its session", err)
	}
	for key, proc := range remote.executions {
		if proc.Running {
			proc.Running, proc.ExitCode = false, new(int32(143))
			remote.executions[key] = proc
		}
	}
	drain()
	commandAssertHeld(t, f, id, false)
	claim, err := claimCloudRoot(t, f, svc, core.ClaimRequest{Candidate: core.Candidate{SessionID: x.Ref.SessionID, InputID: core.ID(next.Data.(a.InputAccepted).InputID)}, Epoch: host.Epoch})
	if err != nil || !claim.Claimed || remote.launches != launches {
		t.Fatal("follow-up was blocked or command was replayed", err)
	}
	runtimeEnd(t, f, claim.Execution)
	drain()
}

func credentialCommandIntegration(t *testing.T, f *agentIntegrationFixture, x core.ExecutionContext, svc *a.CloudService, remote *commandMemoryProvider) {
	t.Helper()
	svc.CredentialCipher = f.Models.Cipher
	db, ctx := f.Store.db, f.Context
	res, err := db.ExecContext(ctx, "INSERT INTO credential(scope_kind,scope_id,code,name,kind,ciphertext,created_by_user_id,created_at,updated_at) VALUES('user',?,'repo','Test','secret','',?,UTC_TIMESTAMP(3),UTC_TIMESTAMP(3))", x.Principal.ID, x.Principal.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := svc.CredentialCipher(fmt.Sprintf("credential/%d/secret/v1", id), `{"value":"fixture-credential"}`, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "UPDATE credential SET ciphertext=? WHERE id=?", sealed, id); err != nil {
		t.Fatal(err)
	}
	request := a.CommandRequest{Description: "Read repositories", Command: "repo-cli list", Output: "redacted", Credentials: []a.CommandCredential{{Code: "repo", Env: map[string]string{"REPO_TOKEN": "value"}}}}
	args, _ := json.Marshal(request)
	call := commandDeclare(t, f, x, 6, "exec_cred", string(args))
	before := remote.launches
	result, err := svc.ExecuteCredentialCommand(ctx, x.Ref, uint64(call.ID), request)
	if err != nil || result.Execution.State != "completed" || result.Execution.Stdout != "token: [REDACTED]\nready" || remote.launches != before+1 {
		t.Fatal("credential dispatch or redaction failed", err)
	}
	commandComplete(t, f, x, call, result)
	commandAssertHeld(t, f, result.Execution.ExecutionID, false)
	var snapshot string
	if err = db.GetContext(ctx, &snapshot, "SELECT authorization_snapshot FROM agent_tool_call WHERE id=?", call.ID); err != nil || strings.Contains(snapshot, "fixture-credential") || !strings.Contains(snapshot, "material_version") {
		t.Fatal("invalid grant snapshot", err)
	}
	output := commandDeclare(t, f, x, 7, "task_output", fmt.Sprintf(`{"task_id":"%d"}`, result.Execution.ExecutionID))
	_, err = svc.TaskOutput(ctx, x.Ref, uint64(output.ID), result.Execution.ExecutionID, "", 0)
	modelsExpectCode(t, err, "COMMAND_OUTPUT_UNAVAILABLE")
	if _, err = f.Agents.CompleteTool(ctx, x.Ref, core.ToolResult{Call: output, Observation: core.DispatchObservation{Status: "failed", Executed: new(false), Content: "no journal"}}); err != nil {
		t.Fatal(err)
	}
	rotated := commandDeclare(t, f, x, 8, "exec_cred", string(args))
	if _, err = db.ExecContext(ctx, "UPDATE credential SET material_version=material_version+1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	result, err = svc.ExecuteCredentialCommand(ctx, x.Ref, uint64(rotated.ID), request)
	modelsExpectCode(t, err, "CREDENTIAL_CHANGED")
	if remote.launches != before+1 || result.Executed == nil || *result.Executed {
		t.Fatal("rotated material reached command")
	}
	if _, err = f.Agents.CompleteTool(ctx, x.Ref, core.ToolResult{Call: rotated, Observation: core.DispatchObservation{Status: "failed", Executed: new(false), Content: "changed"}}); err != nil {
		t.Fatal(err)
	}
}

func commandSetPolicies(t *testing.T, f *agentIntegrationFixture, agentID uint64, policy string) {
	t.Helper()
	current, e := f.Agents.GetToolBindings(f.Context, f.AdminToken, agentID)
	if e != nil {
		t.Fatal(e)
	}
	items := []a.ToolBindingWrite{}
	for _, key := range []string{"exec", "exec_cred", "task_list", "task_output", "task_kill"} {
		items = append(items, a.ToolBindingWrite{ToolKey: key, Policy: policy, Constraints: json.RawMessage(`{}`)})
	}
	if _, e = f.Agents.PutToolBindings(f.Context, f.AdminToken, agentID, current.Tag, a.ToolBindingsWrite{Items: items}); e != nil {
		t.Fatal(e)
	}
}
func commandDeclare(t *testing.T, f *agentIntegrationFixture, x core.ExecutionContext, step uint32, key, args string) core.PreparedToolCall {
	t.Helper()
	commit := runtimeAttempt(t, f, x, step, modelcore.Message{Role: "assistant", ToolCalls: []modelcore.ToolCall{{ID: fmt.Sprintf("cmd-step-%d", step), Name: key, Arguments: args}}})
	if len(commit.Calls) != 1 {
		t.Fatal("missing command declaration")
	}
	call := commit.Calls[0]
	permit, e := f.Agents.PrepareDispatch(f.Context, x.Ref, call.ID)
	if e != nil || permit.Kind != "execute" {
		t.Fatal("command dispatch", e, permit.Kind)
	}
	return call
}
func commandComplete(t *testing.T, f *agentIntegrationFixture, x core.ExecutionContext, call core.PreparedToolCall, result a.CommandResult) {
	t.Helper()
	if result.Executed == nil {
		t.Fatal("successful command/observation omitted its execution fact")
	}
	metadata, e := a.EncodeSandboxExecutionMetadata(result.Execution)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.Agents.CompleteTool(f.Context, x.Ref, core.ToolResult{Call: call, Observation: core.DispatchObservation{Status: "succeeded", Content: "Process observation", Executed: result.Executed, Metadata: metadata}}); e != nil {
		t.Fatal("process tool result", e)
	}
}
func commandAssertHeld(t *testing.T, f *agentIntegrationFixture, id uint64, held bool) {
	t.Helper()
	var count int
	if e := f.Store.db.GetContext(f.Context, &count, "SELECT COUNT(*) FROM agent_resource_reference WHERE holder_kind='cloud_execution' AND holder_id=? AND state<>'released'", strconv.FormatUint(id, 10)); e != nil {
		t.Fatal(e)
	}
	if (count > 0) != held {
		t.Fatalf("execution occupancy: got %d, expected held=%v", count, held)
	}
}
