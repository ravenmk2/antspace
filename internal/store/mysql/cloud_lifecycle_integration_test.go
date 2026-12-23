package mysql

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	core "github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/modelcore"
	a "github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
	"github.com/ravenmk2/antspace/internal/platform/workqueue"
	sb "github.com/ravenmk2/antspace/internal/sandboxcore"
)

func (p *sandboxMemoryProvider) TerminateExited(ctx context.Context, ref sb.ResourceRef, volume string) error {
	actual, err := p.Inspect(ctx, ref)
	if err != nil || actual.ExitedVolumeID != volume {
		return &sb.Error{Code: "SANDBOX_STATE_CONFLICT"}
	}
	return p.Terminate(ctx, ref)
}

func fixtureConnection() (*a.SandboxConnection, error) {
	return &a.SandboxConnection{BackendType: "opensandbox", Endpoint: new("https://cloud.invalid"), AccessMode: "direct", APIKey: "fixture", ConnectTimeout: 10, OperationTimeout: 300, BackendGeneration: 1, MaintenanceState: "normal"}, nil
}
func configureTestCloud(t *testing.T, f *agentIntegrationFixture, svc *a.CloudService) {
	t.Helper()
	binding, err := svc.GetBinding(f.Context, f.AdminToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := svc.SaveSpec(f.Context, f.AdminToken, "", cryptox.ID(), 0, a.SpecWrite{Name: cryptox.ID(), CloudEnvironment: a.CloudEnvironment{Image: "test/runtime:fixed", CPU: 2000, Memory: 4096, Network: a.NetworkPolicy{DefaultAction: "allow"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.SaveBinding(f.Context, f.AdminToken, binding.Tag, cryptox.ID(), nil, a.BindingWrite{SpecID: a.Field[string]{Set: true, Value: strconv.FormatUint(spec.Data.(*a.SandboxSpec).ID, 10)}})
	if err != nil {
		t.Fatal(err)
	}
}

func claimCloudRoot(t *testing.T, f *agentIntegrationFixture, svc *a.CloudService, request core.ClaimRequest) (core.ClaimResult, error) {
	t.Helper()
	for attempt := 0; attempt < 6; attempt++ {
		claim, err := f.Agents.ClaimRoot(f.Context, request)
		if err != nil || claim.Claimed || svc == nil {
			return claim, err
		}
		if err = svc.ProcessPending(f.Context, 50); err != nil {
			return claim, err
		}
	}
	return core.ClaimResult{}, nil
}

func cloudLifecycleIntegration(t *testing.T, f *agentIntegrationFixture) {
	ctx, host := f.Context, f.Agents
	oldCatalog, oldEpoch, oldCloud := host.Catalog, host.Epoch, host.Sandboxes
	t.Cleanup(func() { host.Catalog, host.Epoch, host.Sandboxes = oldCatalog, oldEpoch, oldCloud })
	host.Epoch = "cloud-lifecycle-test"
	host.Catalog = a.ResourceCatalog{Tool: func(_ context.Context, _ identity.Tx, key string) (*a.ToolDescriptor, error) {
		return &a.ToolDescriptor{Key: key, Name: key, Source: a.ToolSource{Kind: "builtin"}, ExecutionClass: "sandbox", RequiresSandbox: true, SupportedPolicies: []string{"allow", "deny", "confirm"}, Availability: a.Availability{Available: true}, Definition: modelcore.Tool{Name: key, Description: "Cloud fixture", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil
	}}
	remote := &sandboxMemoryProvider{resources: map[string]sb.Observation{}}
	svc := &a.CloudService{Host: host, Epoch: host.Epoch, Connection: fixtureConnection, InstallationID: func() (string, error) { return f.Installation, nil }, Factory: sandboxMemoryFactory{remote}, EndpointTargets: func(string) ([]string, error) { return []string{"192.0.2.20"}, nil }, PrepareWorkspace: func(context.Context, *a.SandboxAccess, uint64) error { return nil }, VerifyEnvironment: func(context.Context, *a.SandboxAccess) (a.SandboxCapabilities, []a.DiagnosticCheck, error) {
		return a.SandboxCapabilities{Execution: "supported"}, nil, nil
	}}
	host.Sandboxes = svc
	configureTestCloud(t, f, svc)
	readComputer := func(id core.ID) a.CloudView {
		t.Helper()
		out, err := svc.GetComputer(ctx, f.AdminToken, uint64(id))
		if err != nil {
			t.Fatal(err)
		}
		return out.Data.(a.CloudView)
	}
	finish := func(x core.ExecutionContext) {
		t.Helper()
		if _, err := host.EndRoot(ctx, x.Ref, core.RunEnd{Status: core.Succeeded}); err != nil {
			t.Fatal(err)
		}
		if err := svc.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		if _, err := host.ConvergeDue(ctx, time.Now().UTC(), 100); err != nil {
			t.Fatal(err)
		}
	}
	maintain := func(id core.ID, action string) {
		t.Helper()
		current, err := svc.GetComputer(ctx, f.AdminToken, uint64(id))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = svc.MaintainComputer(ctx, f.AdminToken, uint64(id), current.Tag, cryptox.ID(), a.CloudMaintenanceWrite{Action: action, ConfirmDelete: action == "delete"}); err != nil {
			t.Fatal(action, err)
		}
		if err = svc.ProcessPending(ctx, 50); err != nil {
			t.Fatal(action, err)
		}
	}
	t.Run("service_chat_user", func(t *testing.T) {
		catalog := host.Catalog
		host.Catalog = runtimeTestCatalog()
		t.Cleanup(func() { host.Catalog = catalog })
		member, token := favoriteTestUser(t, f, "service_chat_member")
		created, err := host.CreateDefinition(ctx, f.AdminToken, cryptox.ID(), a.DefinitionCreate{Code: "service_chat_member", Name: "Service chat", Mode: "service", ExecutorKind: "chat_user", ScopeKind: "platform"})
		if err != nil {
			t.Fatal(err)
		}
		agent := created.Data.(*a.Definition)
		if agent.RobotUserID != nil || agent.PoolCapacity != nil {
			t.Fatal("unexpected robot configuration")
		}
		tools, err := host.GetToolBindings(ctx, f.AdminToken, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = host.PutToolBindings(ctx, f.AdminToken, agent.ID, tools.Tag, a.ToolBindingsWrite{Items: []a.ToolBindingWrite{{ToolKey: "subagent", Policy: "allow", Constraints: json.RawMessage(`{}`)}}})
		if err != nil {
			t.Fatal(err)
		}
		enableChatTestAgent(t, f, agent)
		key := cryptox.ID()
		start := func() (a.ChatReceipt, error) {
			return host.ChatServiceAsUser(ctx, token, agent.ID, key, "Delegate review", "")
		}
		receipt, err := start()
		if err != nil {
			t.Fatal(err)
		}
		replay, err := start()
		if err != nil || !replay.Replayed || replay.SessionID != receipt.SessionID || replay.InputID != receipt.InputID {
			t.Fatal("replayed admission", replay, err)
		}
		_, err = host.ChatServiceAsUser(ctx, token, agent.ID, key, "Changed", "")
		modelsExpectCode(t, err, "REQUEST_CONFLICT")
		_, err = host.GetSession(ctx, token, receipt.SessionID)
		modelsExpectCode(t, err, "FORBIDDEN")
		request := core.ClaimRequest{Candidate: core.Candidate{SessionID: core.ID(receipt.SessionID), InputID: core.ID(receipt.InputID)}, Epoch: host.Epoch}
		claim, err := claimCloudRoot(t, f, svc, request)
		if err != nil || !claim.Claimed {
			t.Fatal("claim service chat", claim, err)
		}
		x := claim.Execution
		if x.Authorization.AccountID != core.ID(member.ID) || x.Principal.ID != core.ID(member.ID) || x.Authorization.AccountType != "human" || x.Policy.ApprovalPolicy != "preauthorized_only" || x.Binding == nil {
			t.Fatal("service principal or policy", x)
		}
		computer := readComputer(x.Binding.ComputerID)
		if computer.OwnerUserID != member.ID || computer.AllocationKind != "personal" {
			t.Fatal("personal workspace", computer)
		}
		call := runtimeAttempt(t, f, x, 1, modelcore.Message{Role: "assistant", ToolCalls: []modelcore.ToolCall{{ID: "service-child", Name: "subagent", Arguments: `{"task":"review"}`}}}).Calls[0]
		permit, err := host.PrepareDispatch(ctx, x.Ref, call.ID)
		if err != nil || permit.Kind != "execute" {
			t.Fatal(permit.Kind, err)
		}
		child, err := host.CreateChild(ctx, core.ChildRequest{Parent: call, Content: []core.TextBlock{{Type: "text", Text: "review"}}})
		if err != nil || !child.Created || child.Execution.Principal != x.Principal {
			t.Fatal("child principal", err)
		}
		runtimeAttempt(t, f, child.Execution, 1, modelcore.Message{Role: "assistant", Content: "Reviewed"})
		if _, err := host.EndChild(ctx, child.Execution.Ref, core.ChildEnd{End: core.RunEnd{Status: core.Succeeded}}); err != nil {
			t.Fatal(err)
		}
		runtimeAttempt(t, f, x, 2, modelcore.Message{Role: "assistant", Content: "Completed"})
		finish(x)
		key = cryptox.ID()
		pending, err := start()
		if err != nil {
			t.Fatal(err)
		}
		disabled, disabledToken := favoriteTestUser(t, f, "service_disabled")
		beforeDisable, err := host.ChatServiceAsUser(ctx, disabledToken, agent.ID, cryptox.ID(), "Queued", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Store.db.ExecContext(ctx, "UPDATE `user` SET status='disabled' WHERE id=?", disabled.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = host.ChatServiceAsUser(ctx, disabledToken, agent.ID, cryptox.ID(), "Disabled", ""); err == nil {
			t.Fatal("disabled account admitted")
		}
		request.Candidate = core.Candidate{SessionID: core.ID(beforeDisable.SessionID), InputID: core.ID(beforeDisable.InputID)}
		if claim, err = host.ClaimRoot(ctx, request); err != nil || claim.Claimed {
			t.Fatal("disabled queued turn", claim, err)
		}
		current, err := host.GetDefinition(ctx, f.AdminToken, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = host.PatchDefinition(ctx, f.AdminToken, agent.ID, current.Tag, a.DefinitionPatch{UsePolicy: a.Field[string]{Set: true, Value: "allowlist"}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = start()
		modelsExpectCode(t, err, "AGENT_ACCESS_REVOKED")
		request.Candidate = core.Candidate{SessionID: core.ID(pending.SessionID), InputID: core.ID(pending.InputID)}
		claim, err = host.ClaimRoot(ctx, request)
		if err != nil || claim.Claimed {
			t.Fatal("revoked queued turn", claim, err)
		}
	})
	t.Run("personal_parallel_and_rebuild", func(t *testing.T) {
		agent := runtimeTestAgent(t, f)
		first := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "first personal session")
		second := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "second personal session")
		if first.Binding == nil || second.Binding == nil || first.Binding.ComputerID != second.Binding.ComputerID || first.Binding.ID == second.Binding.ID {
			t.Fatal("personal sessions must share a computer with distinct root leases")
		}
		before := readComputer(first.Binding.ComputerID)
		if before.ActiveLeases != 2 || before.State != "ready" {
			t.Fatalf("parallel personal leases: %+v", before)
		}
		current, err := svc.GetComputer(ctx, f.AdminToken, before.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.MaintainComputer(ctx, f.AdminToken, before.ID, current.Tag, cryptox.ID(), a.CloudMaintenanceWrite{Action: "rebuild"})
		modelsExpectCode(t, err, "CLOUD_COMPUTER_BUSY")
		original := remote.resources[*before.RuntimeID]
		exited := original
		exited.State, exited.ExitedVolumeID = "unhealthy", *before.VolumeID
		recoverExit := func(id uint64) {
			t.Helper()
			if e := svc.RecoverExited(ctx, id); e != nil {
				t.Fatal(e)
			}
		}
		remote.resources[*before.RuntimeID] = exited
		recoverExit(before.InstanceID)
		if v := readComputer(first.Binding.ComputerID); v.InstanceID != before.InstanceID || v.State != "ready" {
			t.Fatal("replaced busy computer")
		}
		remote.resources[*before.RuntimeID] = original
		finish(first)
		finish(second)
		detail, err := host.GetSession(ctx, f.AdminToken, uint64(first.Ref.SessionID))
		if err != nil {
			t.Fatal(err)
		}
		workspace := detail.Data.(a.SessionDetail).State.Workspace
		if workspace.ComputerID == nil || *workspace.ComputerID != before.ID || workspace.BindingID != nil || workspace.Availability != "available" {
			t.Fatalf("settled session lost its permanent computer: %+v", workspace)
		}
		binding, err := svc.GetBinding(ctx, f.AdminToken, nil)
		if err != nil {
			t.Fatal(err)
		}
		spec := binding.Data.(*a.SpecBinding).Spec
		_, err = svc.SaveSpec(ctx, f.AdminToken, `"`+spec.Version+`"`, cryptox.ID(), spec.ID, a.SpecWrite{Name: spec.Name, CloudEnvironment: a.CloudEnvironment{Image: "test/runtime:updated", CPU: 3000, Memory: 4096, Network: a.NetworkPolicy{DefaultAction: "allow"}}})
		if err != nil {
			t.Fatal(err)
		}
		unchanged := readComputer(first.Binding.ComputerID)
		if string(unchanged.Environment) != string(before.Environment) {
			t.Fatal("template edit changed an existing computer")
		}
		remote.resources[*before.RuntimeID] = exited
		recoverExit(0)
		queued := readComputer(first.Binding.ComputerID)
		if queued.InstanceID == before.InstanceID || queued.State != "provisioning" {
			t.Fatal("missing recovery", queued.State)
		}
		// Host recovered after inspection. Do not delete a healthy container.
		remote.resources[*before.RuntimeID] = original
		if err = svc.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		if v := readComputer(first.Binding.ComputerID); v.InstanceID != before.InstanceID || v.State != "ready" || *v.RuntimeID != *before.RuntimeID {
			t.Fatal("lost recovered instance", v.State)
		}
		remote.resources[*before.RuntimeID] = exited
		count := len(remote.specs)
		recoverExit(before.InstanceID)
		recoverExit(before.InstanceID)
		if err = svc.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		restored := readComputer(first.Binding.ComputerID)
		if restored.State != "ready" || restored.InstanceID == before.InstanceID || restored.StorageGeneration != before.StorageGeneration || len(remote.specs) != count+1 {
			t.Fatal("recovery did not complete exactly once", restored.State)
		}
		specUsed := remote.specs[count]
		if specUsed.Mount.CreateIfMissing || specUsed.Mount.VolumeName != *before.VolumeName || specUsed.Config.Environment.Image != "test/runtime:fixed" {
			t.Fatal("recovery changed volume or used an edited template")
		}
		before = restored
		maintain(first.Binding.ComputerID, "rebuild")
		after := readComputer(first.Binding.ComputerID)
		if after.State != "ready" || after.StorageGeneration != before.StorageGeneration || after.InstanceID != before.InstanceID+1 || after.VolumeName == nil || before.VolumeName == nil || *after.VolumeName != *before.VolumeName {
			t.Fatalf("ordinary rebuild lost storage identity: %+v -> %+v", before, after)
		}
		if remote.specs[len(remote.specs)-1].Mount.CreateIfMissing {
			t.Fatal("rebuild may not substitute an empty volume")
		}
	})
	t.Run("dedicated_parallel_and_mode_switch", func(t *testing.T) {
		agent := sandboxRobotChatAgent(t, f, "dedicated")
		setMode := func(mode string) {
			t.Helper()
			def, err := host.GetDefinition(ctx, f.AdminToken, agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = host.PatchDefinition(ctx, f.AdminToken, agent.ID, def.Tag, a.DefinitionPatch{CloudComputerMode: a.Field[string]{Set: true, Value: mode}})
			if err != nil {
				t.Fatal(err)
			}
		}
		setMode("user_dedicated")
		one := runtimeSession(t, f, agent.ID).Configuration.ID
		two := runtimeSession(t, f, agent.ID).Configuration.ID
		// Concurrent first admissions must agree on the same durable computer.
		results := make(chan error, 2)
		for _, id := range []uint64{one, two} {
			go func() { _, err := svc.PrepareSessionWorkspace(ctx, f.AdminToken, id); results <- err }()
		}
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		first := runtimeClaim(t, f, one, "first dedicated session")
		second := runtimeClaim(t, f, two, "second dedicated session")
		id := first.Binding.ComputerID
		if second.Binding.ComputerID != id || first.Binding.ID == second.Binding.ID || readComputer(id).ActiveLeases != 2 {
			t.Fatal("dedicated sessions did not run concurrently on one computer")
		}
		finish(first)
		finish(second)
		user, token := favoriteTestUser(t, f, "cloud_mode_member")
		prepare := func() core.ID {
			t.Helper()
			r, err := host.CreateSession(ctx, token, cryptox.ID(), a.SessionCreate{AgentID: strconv.FormatUint(agent.ID, 10)})
			if err != nil {
				t.Fatal(err)
			}
			session := r.Data.(a.SessionDetail).Configuration.ID
			if _, err = svc.PrepareSessionWorkspace(ctx, token, session); err != nil {
				t.Fatal(err)
			}
			var computer core.ID
			if err = f.Store.db.GetContext(ctx, &computer, "SELECT cloud_computer_id FROM agent_session WHERE id=?", session); err != nil {
				t.Fatal(err)
			}
			return computer
		}
		other := prepare()
		machine := readComputer(other)
		if other == id || machine.WorkspaceUserID == nil || *machine.WorkspaceUserID != user.ID {
			t.Fatal("second user reused private computer")
		}
		setMode("shared_pool")
		fresh := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "new shared session")
		if fresh.Binding.ComputerID == id || readComputer(fresh.Binding.ComputerID).AllocationKind != "shared_pool" {
			t.Fatal("dedicated computer exposed to pool")
		}
		finish(fresh)
		if prepare() != fresh.Binding.ComputerID {
			t.Fatal("shared pool did not reuse idle computer across users")
		}
		continued := runtimeClaim(t, f, one, "continue on original volume")
		if continued.Binding.ComputerID != id {
			t.Fatal("mode change moved bound session")
		}
		finish(continued)
	})
	t.Run("robot_pool_and_session_affinity", func(t *testing.T) {
		agent := sandboxRobotChatAgent(t, f, "pool")
		oneSession := runtimeSession(t, f, agent.ID).Configuration.ID
		first := runtimeClaim(t, f, oneSession, "task one")
		second := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "task two")
		if first.Binding.ComputerID == second.Binding.ComputerID {
			t.Fatal("service roots must be exclusive")
		}
		thirdSession := runtimeSession(t, f, agent.ID)
		accepted, err := host.SubmitInput(ctx, f.AdminToken, thirdSession.Configuration.ID, cryptox.ID(), a.InputCreate{Content: []core.TextBlock{{Type: "text", Text: "wait for capacity"}}, ExpectedHash: thirdSession.Selection.Hash})
		if err != nil {
			t.Fatal(err)
		}
		request := core.ClaimRequest{Candidate: core.Candidate{SessionID: core.ID(thirdSession.Configuration.ID), InputID: core.ID(accepted.Data.(a.InputAccepted).InputID)}, Epoch: host.Epoch}
		waiting, err := host.ClaimRoot(ctx, request)
		if err != nil || waiting.Claimed {
			t.Fatal("full pool must queue", err)
		}
		finish(first)
		third, err := host.ClaimRoot(ctx, request)
		if err != nil || !third.Claimed || third.Execution.Binding.ComputerID != first.Binding.ComputerID {
			t.Fatal("reuse oldest available computer", err)
		}
		finish(second)
		peer := sandboxChatAgentWithRobot(t, f, "shared", agent.RobotUserID)
		execution := runtimeClaim(t, f, runtimeSession(t, f, peer.ID).Configuration.ID, "use own pool")
		machine := readComputer(execution.Binding.ComputerID)
		if execution.Binding.ComputerID == second.Binding.ComputerID || machine.PoolAgentID == nil || *machine.PoolAgentID != peer.ID || machine.OwnerUserID != *agent.RobotUserID {
			t.Fatal("shared robot reused another assistant pool")
		}
		finish(execution)
		detail, err := host.GetSession(ctx, f.AdminToken, oneSession)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := host.SubmitInput(ctx, f.AdminToken, oneSession, cryptox.ID(), a.InputCreate{Content: []core.TextBlock{{Type: "text", Text: "continue on original"}}, ExpectedHash: detail.Data.(a.SessionDetail).Selection.Hash})
		if err != nil {
			t.Fatal(err)
		}
		continuation := core.ClaimRequest{Candidate: core.Candidate{SessionID: core.ID(oneSession), InputID: core.ID(reply.Data.(a.InputAccepted).InputID)}, Epoch: host.Epoch}
		waiting, err = host.ClaimRoot(ctx, continuation)
		if err != nil || waiting.Claimed {
			t.Fatal("bound conversation must wait even when another computer is idle", err)
		}
		finish(third.Execution)
		resumed, err := host.ClaimRoot(ctx, continuation)
		if err != nil || !resumed.Claimed || resumed.Execution.Binding.ComputerID != first.Binding.ComputerID {
			t.Fatal("session changed computers", err)
		}
		finish(resumed.Execution)
	})
	t.Run("unknown_create_is_observed_not_replayed", func(t *testing.T) {
		agent := sandboxRobotChatAgent(t, f, "unknown")
		session := runtimeSession(t, f, agent.ID)
		input, err := host.SubmitInput(ctx, f.AdminToken, session.Configuration.ID, cryptox.ID(), a.InputCreate{Content: []core.TextBlock{{Type: "text", Text: "unknown create"}}, ExpectedHash: session.Selection.Hash})
		if err != nil {
			t.Fatal(err)
		}
		request := core.ClaimRequest{Candidate: core.Candidate{SessionID: core.ID(session.Configuration.ID), InputID: core.ID(input.Data.(a.InputAccepted).InputID)}, Epoch: host.Epoch}
		claim, err := host.ClaimRoot(ctx, request)
		if err != nil || claim.Claimed {
			t.Fatal("activation should precede root", err)
		}
		remote.unknownNext, remote.hideFind = true, true
		count := len(remote.specs)
		for range 2 {
			if err = svc.ProcessPending(ctx, 50); err != nil {
				t.Fatal(err)
			}
		}
		if len(remote.specs) != count+1 {
			t.Fatal("unknown create repeated")
		}
		claim, err = host.ClaimRoot(ctx, request)
		if err != nil || claim.Claimed {
			t.Fatal("unknown computer became available", err)
		}
		remote.hideFind = false
		if err = svc.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		claim, err = host.ClaimRoot(ctx, request)
		if err != nil || !claim.Claimed {
			t.Fatal("observed created instance not adopted", err)
		}
		if len(remote.specs) != count+1 {
			t.Fatal("adoption created another instance")
		}
		finish(claim.Execution)
	})

	t.Run("creation_diagnostic_before_run", func(t *testing.T) {
		agent := sandboxRobotChatAgent(t, f, "diagnostic")
		session := runtimeSession(t, f, agent.ID)
		input, err := host.SubmitInput(ctx, f.AdminToken, session.Configuration.ID, cryptox.ID(), a.InputCreate{Content: []core.TextBlock{{Type: "text", Text: "creation rejected"}}, ExpectedHash: session.Selection.Hash})
		if err != nil {
			t.Fatal(err)
		}
		request := core.ClaimRequest{Candidate: core.Candidate{SessionID: core.ID(session.Configuration.ID), InputID: core.ID(input.Data.(a.InputAccepted).InputID)}, Epoch: host.Epoch}
		claim, err := host.ClaimRoot(ctx, request)
		if err != nil || claim.Claimed {
			t.Fatal("expected queued environment", err)
		}
		remote.createError = &sb.Error{Code: "SANDBOX_AUTHENTICATION_FAILED", Detail: &diagnostic.Detail{HTTPStatus: 403}}
		if err = svc.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		count := len(remote.specs)
		claim, err = host.ClaimRoot(ctx, request)
		if err != nil || claim.Claimed {
			t.Fatal("rejected environment admitted a run", err)
		}
		var seq core.Seq
		if err = f.Store.db.GetContext(ctx, &seq, "SELECT seq FROM agent_event WHERE session_id=? AND event_type='input/cancelled'", session.Configuration.ID); err != nil {
			t.Fatal(err)
		}
		assertDiagnosticEvent(t, f, core.ID(session.Configuration.ID), seq, 403)
		var runs int
		if err = f.Store.db.GetContext(ctx, &runs, "SELECT COUNT(*) FROM agent_run WHERE session_id=?", session.Configuration.ID); err != nil || runs != 0 {
			t.Fatal("created synthetic failed run", runs, err)
		}
		if _, err = host.ClaimRoot(ctx, request); err != nil {
			t.Fatal(err)
		}
		if len(remote.specs) != count {
			t.Fatal("diagnostic replay recreated sandbox")
		}
	})
	t.Run("pinned_skills_wait_for_old_turns", func(t *testing.T) { cloudSkillBindingsIntegration(t, f, svc, remote) })
	t.Run("unknown_comment_releases_exclusive_lease", func(t *testing.T) { cloudUnknownCommentIntegration(t, f, svc) })
}

func cloudUnknownCommentIntegration(t *testing.T, f *agentIntegrationFixture, cloud *a.CloudService) {
	host, ctx := f.Agents, f.Context
	registry, err := papi.New()
	if err != nil {
		t.Fatal(err)
	}
	oldTool, oldRegistry, oldEpoch := host.Catalog.Tool, host.PAPI, cloud.Epoch
	t.Cleanup(func() { host.Catalog.Tool, host.PAPI, cloud.Epoch = oldTool, oldRegistry, oldEpoch })
	host.PAPI = registry
	host.Catalog.Tool = func(ctx context.Context, tx identity.Tx, key string) (*a.ToolDescriptor, error) {
		d, err := oldTool(ctx, tx, key)
		if key == papi.CallTool {
			d.ExecutionClass, d.RequiresSandbox = "read_only", false
		}
		return d, err
	}
	agent := sandboxRobotChatAgent(t, f, "comment")
	tag, err := host.GetDefinition(ctx, f.AdminToken, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = host.PatchDefinition(ctx, f.AdminToken, agent.ID, tag.Tag, a.DefinitionPatch{PoolCapacity: a.Field[int]{Set: true, Value: 1}}); err != nil {
		t.Fatal(err)
	}
	bindings, err := host.GetToolBindings(ctx, f.AdminToken, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.PutToolBindings(ctx, f.AdminToken, agent.ID, bindings.Tag, a.ToolBindingsWrite{Items: []a.ToolBindingWrite{
		{ToolKey: papi.CallTool, Policy: "allow", Constraints: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	grants, err := host.GetPAPIGrants(ctx, f.AdminToken, agent.ID, a.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"gitlab.issue.note.create", "git_repo.init"} {
		grants, err = host.PutPAPIGrant(ctx, f.AdminToken, agent.ID, code, grants.Tag, a.PAPIGrantWrite{Constraints: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
	}
	x := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "review issue")
	call := commandDeclare(t, f, x, 1, papi.CallTool, `{"api":"gitlab.issue.note.create","args":{"conn_id":"17","project":"97","iid":2,"body":"Reviewed"}}`)
	_, err = host.CompleteTool(ctx, x.Ref, core.ToolResult{Call: call, Observation: core.DispatchObservation{Status: "outcome_unknown", Reason: "GITLAB_ISSUE_OUTCOME_UNKNOWN", Content: "comment unconfirmed"}})
	if err != nil {
		t.Fatal(err)
	}
	runtimeEnd(t, f, x)
	cloud.Epoch = "replacement-cloud-worker"
	due := f.Store.WorkSignal(workqueue.Deadlines)
	takeWake(due)
	for range 2 {
		if err = cloud.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
	}
	if !takeWake(due) {
		t.Fatal("cloud lease release did not wake settlement")
	}
	// Reuse the same computer with a finite run. Both types of lease must
	// release on reconciliation, independently of the configured deadline.
	tag, err = host.GetDefinition(ctx, f.AdminToken, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	policy := tag.Data.(*a.Definition).RuntimePolicy
	policy.RunTimeout = 3600
	if _, err = host.PatchDefinition(ctx, f.AdminToken, agent.ID, tag.Tag, a.DefinitionPatch{RuntimePolicy: a.Field[a.RuntimePolicy]{Set: true, Value: policy}}); err != nil {
		t.Fatal(err)
	}
	next := runtimeClaim(t, f, runtimeSession(t, f, agent.ID).Configuration.ID, "next review")
	if next.Deadline.IsZero() {
		t.Fatal("finite run lost its deadline")
	}
	if x.Binding == nil || next.Binding == nil || next.Binding.ComputerID != x.Binding.ComputerID || x.Binding.ID == next.Binding.ID {
		t.Fatal("next review did not acquire a new lease on the same computer")
	}
	if _, err = cloud.AcquireExecutionComputer(ctx, x.Ref, uint64(call.ID), "tool_call", strconv.FormatUint(uint64(call.ID), 10)); err == nil {
		t.Fatal("old worker regained access after reassignment")
	}
	var verified bool
	err = f.Store.db.GetContext(ctx, &verified, `SELECT c.status='outcome_unknown' AND c.reconciled_outcome IS NULL
 AND c.authorization_snapshot->'$.requires_sandbox'=CAST('false' AS JSON) AND r.settled_at IS NULL
 AND l.lease_expires_at IS NULL AND s.lease_expires_at IS NULL AND l.released_at IS NOT NULL AND s.released_at=l.released_at AND s.fence_version=2
 FROM agent_tool_call c JOIN agent_run r ON r.id=c.root_run_id
 JOIN agent_cloud_computer_lease l ON l.root_run_id=r.id JOIN sandbox_lease s ON s.id=l.sandbox_lease_id WHERE c.id=?`, call.ID)
	if err != nil || !verified {
		t.Fatal("expected early fenced release with the comment still unresolved", err)
	}
	// The very same papi_call tool can also dispatch work onto the computer.
	setup := commandDeclare(t, f, next, 1, papi.CallTool, `{"api":"git_repo.init","args":{"project_repo_id":"1","path":"repo"}}`)
	_, err = host.CompleteTool(ctx, next.Ref, core.ToolResult{Call: setup, Observation: core.DispatchObservation{Status: "outcome_unknown", Content: "repository setup interrupted"}})
	if err != nil {
		t.Fatal(err)
	}
	runtimeEnd(t, f, next)
	if err = cloud.ProcessPending(ctx, 50); err != nil {
		t.Fatal(err)
	}
	err = f.Store.db.GetContext(ctx, &verified, `SELECT l.state='reconciling' AND l.released_at IS NULL
 AND c.authorization_snapshot->'$.requires_sandbox'=CAST('true' AS JSON)
 FROM agent_cloud_computer_lease l JOIN agent_tool_call c ON c.root_run_id=l.root_run_id WHERE c.id=?`, setup.ID)
	if err != nil || !verified {
		t.Fatal("uncertain repository initialization lost its lease", err)
	}
	t.Run("gitlab_verification_deadline", func(t *testing.T) {
		verifyGitLabDeadline(t, f, x, call, setup)
	})
	if _, err = host.RecordReconciliation(ctx, core.ReconciliationEvidence{Ref: next.Ref, CallID: setup.ID, ObservedStatus: "failed", Executed: new(true), Reason: "physical_execution_ended", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err = cloud.ProcessPending(ctx, 50); err != nil {
		t.Fatal(err)
	}
	err = f.Store.db.GetContext(ctx, &verified, "SELECT released_at < lease_expires_at FROM agent_cloud_computer_lease WHERE root_run_id=?", next.Ref.RunID)
	if err != nil || !verified {
		t.Fatal("reconciled repository initialization still holds the computer", err)
	}
}

func verifyGitLabDeadline(t *testing.T, f *agentIntegrationFixture, x core.ExecutionContext, call, sandbox core.PreparedToolCall) {
	ctx := workqueue.Processing(f.Context, workqueue.Deadlines)
	var finished time.Time
	if err := f.Store.db.GetContext(ctx, &finished, "SELECT finished_at FROM agent_tool_call WHERE id=?", call.ID); err != nil {
		t.Fatal(err)
	}
	deadline := finished.Add(5 * time.Minute)
	until := time.Until(deadline)
	if delay, err := f.Agents.WorkerDelay(ctx, workqueue.Deadlines); err != nil || delay > until {
		t.Fatal("worker would sleep past the GitLab verification deadline", delay, until, err)
	}
	check := func(at time.Time, outcome string, settled bool, events int) {
		t.Helper()
		if _, err := f.Agents.ConvergeDue(ctx, at, 100); err != nil {
			t.Fatal(err)
		}
		var ok bool
		err := f.Store.db.GetContext(ctx, &ok, `SELECT c.status='outcome_unknown' AND c.executed IS NULL
			AND COALESCE(c.reconciled_outcome,'')=? AND r.status='succeeded' AND (r.settled_at IS NOT NULL)=?
			AND (s.active_run_id IS NULL)=?
			AND (SELECT COUNT(*) FROM agent_event WHERE run_id=r.id AND event_type='tool/reconciled')=?
			AND (SELECT COUNT(*) FROM agent_event WHERE run_id=r.id AND event_type='run/settled')=?
			FROM agent_tool_call c JOIN agent_run r ON r.id=c.root_run_id JOIN agent_session s ON s.id=r.session_id
			WHERE c.id=?`, outcome, settled, settled, events, settled, call.ID)
		if err != nil || !ok {
			t.Fatalf("unexpected GitLab state at %s, want outcome %q, settled %t, events %d: %v", at, outcome, settled, events, err)
		}
	}
	check(deadline.Add(-time.Millisecond), "", false, 0)
	t.Run("settled_history_is_untouched", func(t *testing.T) {
		// Simulate historical releases in a transaction isolated from the live case.
		tx, err := f.Store.db.BeginTxx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err = tx.ExecContext(ctx, "UPDATE agent_run SET settled_at=finished_at WHERE id=?", x.Ref.RunID); err != nil {
			t.Fatal(err)
		}
		st := &agentsTx{ctx: ctx, tx: tx}
		rows, err := st.DueGitLabVerifications(finished, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == uint64(call.ID) {
				t.Fatal("already settled run selected for verification timeout")
			}
		}
	})
	check(deadline, "verification_timeout", true, 1)
	check(deadline.Add(time.Hour), "verification_timeout", true, 1)
	var safe bool
	err := f.Store.db.GetContext(ctx, &safe, `SELECT c.reconciled_outcome IS NULL AND l.released_at IS NULL
		FROM agent_tool_call c JOIN agent_cloud_computer_lease l ON l.root_run_id=c.root_run_id WHERE c.id=?`, sandbox.ID)
	if err != nil || !safe {
		t.Fatal("GitLab timeout also expired an unresolved sandbox call", err)
	}
	evidence := core.ReconciliationEvidence{Ref: x.Ref, CallID: call.ID, ObservedStatus: "succeeded", Executed: new(true), ObservedAt: deadline.Add(time.Hour)}
	for range 2 {
		if _, err := f.Agents.RecordReconciliation(ctx, evidence); err != nil {
			t.Fatal(err)
		}
	}
	check(deadline.Add(2*time.Hour), "succeeded", true, 2)
}
