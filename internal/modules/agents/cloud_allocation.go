package agents

import (
	"context"
	"encoding/json"
	"time"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/modules/agents/workspace"
	"github.com/ravenmk2/antspace/internal/modules/cloudcomputers"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/modules/sandboxes"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

const (
	cloudPersonal   = "personal"
	cloudDedicated  = "user_dedicated"
	cloudSharedPool = "shared_pool"
	cloudLegacyPool = "robot_pool"
)

func exclusiveComputer(v *CloudComputerRow) bool {
	return v.AllocationKind == cloudSharedPool || v.AllocationKind == cloudLegacyPool
}

func workspaceUser(session *SessionRow) uint64 {
	if session.ChatUserID != nil {
		return *session.ChatUserID
	}
	return session.RunAsUserID
}

func sessionCWD(session *SessionRow) (string, error) {
	if session == nil || session.ID == 0 {
		return "", integrity()
	}
	id := session.ID
	if session.RootSessionID != nil {
		id = *session.RootSessionID
	}
	if id == 0 {
		return "", integrity()
	}
	return workspace.SessionCWD(id), nil
}
func newComputer(cr CloudRepository, connection *SandboxConnection, owner uint64, kind string, poolAgent, chatUser *uint64, now time.Time) (*CloudComputerRow, error) {
	v := &CloudComputerRow{OwnerUserID: owner, AllocationKind: kind, PoolAgentID: poolAgent, WorkspaceUserID: chatUser, State: "uninitialized", BackendGeneration: connection.BackendGeneration, StorageGeneration: 1, VolumeState: "absent", VolumeCleanupState: "not_requested", EffectiveEnvironment: json.RawMessage(`null`), Capabilities: json.RawMessage(`null`), IdleSince: now, LastActivityAt: now, FenceVersion: 1, RowVersion: 1, CreatedAt: now, UpdatedAt: now}
	if e := cr.InsertComputer(v); e != nil {
		return nil, e
	}
	return v, nil
}

// Allocation runs under the owner and Agent locks. A full
// robot pool leaves the input queued, without reserving a root worker or budget.
func (s *CloudService) allocateSession(cr CloudRepository, st StateRepository, c *SandboxConnection, agent *Definition, session *SessionRow, now time.Time) (*CloudComputerRow, error) {
	var computer *CloudComputerRow
	var e error
	if session.CloudComputerID != nil {
		computer, e = cr.Computer(*session.CloudComputerID, true)
		if e != nil {
			return nil, e
		}
		if computer == nil || computer.DeletedAt != nil || computer.State == "deleting" {
			return nil, httpx.E(409, "CLOUD_COMPUTER_DELETED", "原云电脑已删除或正在删除，不能继续此会话")
		}
		if !sessionMatchesComputer(session, computer) {
			return nil, integrity()
		}
	} else if session.ExecutorKind == "chat_user" {
		computer, e = cr.PersonalComputer(session.RunAsUserID, true)
		if e != nil {
			return nil, e
		}
		if computer == nil {
			computer, e = newComputer(cr, c, session.RunAsUserID, "personal", nil, nil, now)
			if e != nil {
				return nil, e
			}
		}
	} else {
		if agent.RobotUserID == nil || *agent.RobotUserID != session.RunAsUserID {
			return nil, integrity()
		}
		switch agent.CloudComputerMode {
		case cloudDedicated:
			user := workspaceUser(session)
			computer, e = cr.DedicatedComputer(agent.ID, user)
			if e == nil && computer == nil {
				computer, e = newComputer(cr, c, session.RunAsUserID, cloudDedicated, &agent.ID, &user, now)
			}
		case cloudSharedPool:
			computer, e = s.sharedPoolComputer(cr, c, agent, session, now)
		default:
			return nil, integrity()
		}
		if e != nil || computer == nil {
			return nil, e
		}
		if computer.State == "deleting" {
			return nil, nil
		}
		if !sessionMatchesComputer(session, computer) {
			return nil, integrity()
		}
	}
	if session.CloudComputerID == nil {
		session.CloudComputerID = &computer.ID
		session.RowVersion++
		session.UpdatedAt = now
		if _, e = appendEvent(st, session, nil, "session/computer_bound", "", map[string]any{"cloud_computer_id": idString(computer.ID)}, nil, now); e != nil {
			return nil, e
		}
		if e = st.SaveSession(session); e != nil {
			return nil, e
		}
	}
	return computer, nil
}
func (s *CloudService) sharedPoolComputer(cr CloudRepository, c *SandboxConnection, agent *Definition, session *SessionRow, now time.Time) (*CloudComputerRow, error) {
	if agent.PoolCapacity == nil {
		return nil, integrity()
	}
	pool, err := cr.PoolComputers(agent.ID, true)
	if err != nil {
		return nil, err
	}
	for i := range pool {
		v := &pool[i]
		if !sessionMatchesComputer(session, v) {
			return nil, integrity()
		}
		if v.State != "ready" && v.State != "paused" && v.State != "uninitialized" {
			continue
		}
		activity, err := cr.CloudActivity(v.ID)
		if err != nil {
			return nil, err
		}
		if activity.Leases == 0 && activity.Operations == 0 && activity.References == 0 && activity.Transfers == 0 && activity.Unknown == 0 {
			return v, nil
		}
	}
	if len(pool) >= *agent.PoolCapacity {
		return nil, nil
	}
	return newComputer(cr, c, session.RunAsUserID, cloudSharedPool, &agent.ID, nil, now)
}

func (s *CloudService) requiresEnvironment(ctx context.Context, tx identity.Tx, r Repository, agentID uint64) (bool, error) {
	tools, e := r.ToolBindings(agentID, false)
	if e != nil {
		return false, e
	}
	for _, b := range tools {
		if b.Policy == "deny" {
			continue
		}
		if s.Host.Catalog.Tool == nil {
			return false, unavailable()
		}
		d, e := s.Host.Catalog.Tool(ctx, tx, b.ToolKey)
		if e != nil {
			return false, e
		}
		if d != nil && d.Availability.Available && b.ToolKey == papi.CallTool && s.Host.PAPI != nil {
			grants, err := r.PAPIGrants(agentID)
			if err != nil {
				return false, err
			}
			for _, grant := range grants {
				if op := s.Host.PAPI.Operation(grant.Code); op != nil && op.RequiresSandbox() {
					return true, nil
				}
			}
		}
		if d != nil && d.Availability.Available && d.RequiresSandbox {
			return true, nil
		}
	}
	return false, nil
}
func (s *CloudService) prepareCloudAdmission(ctx context.Context, tx identity.Tx, r Repository, st StateRepository, agent *Definition, session *SessionRow) (*CloudComputerRow, bool, error) {
	skills, e := s.Host.freezeSkills(tx, r, agent.ID)
	if e != nil {
		return nil, false, e
	}
	needed, e := s.requiresEnvironment(ctx, tx, r, agent.ID)
	if e != nil {
		return nil, false, e
	}
	// Pure API calls (including GitLab review) need no private workspace.
	if session.ExecutorKind == "robot" && session.ExecutionMode == "chat" && session.CloudComputerID == nil && !needed && len(skills) == 0 {
		return nil, true, nil
	}
	cr, e := CloudStateFor(tx)
	if e != nil {
		return nil, false, e
	}
	c, e := s.Connection()
	if e != nil {
		return nil, false, e
	}
	if c == nil {
		return nil, false, integrity()
	}
	if c.MaintenanceState != "normal" {
		return nil, false, nil
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	v, e := s.allocateSession(cr, st, c, agent, session, now)
	if e != nil || v == nil {
		return v, false, e
	}
	if v.BackendGeneration != c.BackendGeneration {
		return nil, false, integrity()
	}
	activity, e := cr.CloudActivity(v.ID)
	if e != nil {
		return nil, false, e
	}
	if exclusiveComputer(v) && (activity.Leases > 0 || activity.References > 0 || activity.Transfers > 0 || activity.Unknown > 0) {
		return v, false, nil
	}
	lifecycle, e := cr.ActiveCloudOperation(v.ID)
	if e != nil {
		return v, false, e
	}
	if lifecycle != nil || v.State == "provisioning" || exclusiveComputer(v) && activity.Operations > 0 {
		return v, false, nil
	}
	if v.State == "unavailable" {
		cause := httpx.E(409, "CLOUD_UNAVAILABLE", "原云电脑需要管理员处理后才能继续")
		detail := &diagnostic.Detail{Source: "sandbox", Stage: "admission", Code: "CLOUD_UNAVAILABLE", InstanceID: idString(v.InstanceID)}
		op, err := cr.LatestCloudOperation(v.ID)
		if err != nil {
			return v, false, err
		}
		if op != nil && op.InstanceID == v.InstanceID && op.BackendGeneration == v.BackendGeneration && op.StorageGeneration == v.StorageGeneration && op.Status == "failed" && op.ErrorCode != nil && v.ErrorCode != nil && *op.ErrorCode == *v.ErrorCode {
			detail = &diagnostic.Detail{}
			if saved := diagnostic.Read(op.Observation); saved != nil {
				detail = saved
			}
			detail.Source = "sandbox"
			if detail.Code == "" {
				detail.Code = *op.ErrorCode
			}
			if detail.Stage == "" {
				detail.Stage = op.Kind
			}
			detail.OperationID, detail.InstanceID = idString(op.ID), idString(op.InstanceID)
		} else if v.ErrorCode != nil {
			detail.Code = *v.ErrorCode
		}
		// Keep the admission control code; the cause is explanatory only.
		return v, false, diagnostic.Attach(cause, detail)
	}
	hash, e := skillSetHash(skills)
	if e != nil {
		return v, false, e
	}
	installed, e := cr.SkillState(v.ID, agent.ID, false)
	if e != nil {
		return v, false, e
	}
	if installed != nil && installed.State == "preparing" {
		operation, e := cr.CloudOperationByToken(installed.SyncToken, false)
		if e != nil {
			return v, false, e
		}
		if operation != nil && operation.FinishedAt == nil {
			return v, false, nil
		}
	}
	leases, e := cr.ComputerLeases(v.ID)
	if e != nil {
		return v, false, e
	}
	for _, lease := range leases {
		if lease.Mode == "exclusive" {
			return v, false, nil
		}
		frozen, e := st.RunContext(lease.RootRunID)
		if e != nil {
			return v, false, e
		}
		if frozen == nil {
			return v, false, integrity()
		}
		if frozen.AgentID == agent.ID && lease.SkillSetHash != hash {
			return v, false, nil
		}
	}
	if !needed && len(skills) == 0 {
		return v, true, nil
	}
	if v.State == "ready" {
		return v, true, nil
	}
	kind := "create"
	if v.State == "paused" {
		kind = "resume"
	}
	_, e = s.queueCloudOperation(cr, c, v, kind, "system", "system", nil, nil, now)
	return v, false, e
}
func (s *CloudService) createCloudLease(tx identity.Tx, computer *CloudComputerRow, root *RunRow, cwd string) (*agentcore.BindingRef, error) {
	cr, e := CloudStateFor(tx)
	if e != nil {
		return nil, e
	}
	mode := "shared"
	if exclusiveComputer(computer) {
		mode = "exclusive"
	}
	st, e := StateFor(tx)
	if e != nil {
		return nil, e
	}
	frozen, e := st.RunContext(root.ID)
	if e != nil {
		return nil, e
	}
	if frozen == nil {
		return nil, integrity()
	}
	skills, e := frozenSkills(frozen)
	if e != nil {
		return nil, e
	}
	hash, e := skillSetHash(skills)
	if e != nil {
		return nil, e
	}
	lease := &CloudLeaseRow{RootRunID: root.ID, ComputerID: computer.ID, Mode: mode, State: "active", BackendGeneration: computer.BackendGeneration, StorageGeneration: computer.StorageGeneration, SkillSetHash: "", ExecutorEpoch: root.ExecutorEpoch, FenceVersion: 1, AcquiredAt: root.CreatedAt, LeaseExpiresAt: root.DeadlineAt, UpdatedAt: root.CreatedAt}
	lease.SkillSetHash = hash
	if computer.State == "ready" {
		lease.InstanceID = &computer.InstanceID
	}
	if e = cr.InsertLease(lease); e != nil {
		return nil, e
	}
	computer.LastActivityAt = root.CreatedAt
	computer.UpdatedAt = root.CreatedAt
	if e = cr.SaveComputer(computer); e != nil {
		return nil, e
	}
	return cloudBinding(lease, cwd), nil
}

type cloudOperationIntent = cloudcomputers.OperationIntent

func (s *CloudService) queueCloudOperation(cr CloudRepository, connection *SandboxConnection, v *CloudComputerRow, kind, actorKind, actorID string, receipt *uint64, recovery *cloudcomputers.Environment, now time.Time) (*CloudOperationRow, error) {
	if connection.Endpoint == nil && (kind != "delete" || v.RuntimeID != nil || v.VolumeID != nil) {
		return nil, httpx.E(409, "SANDBOX_NOT_CONFIGURED", "请管理员配置沙箱服务连接")
	}
	if kind == "create" && v.RuntimeID != nil {
		return nil, httpx.E(409, "CLOUD_STATE_CONFLICT", "云电脑已有运行实例，请使用重建操作")
	}
	if connection.MaintenanceState != "normal" {
		return nil, httpx.E(409, "CLOUD_MAINTENANCE", "沙箱连接正在维护")
	}
	active, e := cr.ActiveCloudOperation(v.ID)
	if e != nil {
		return nil, e
	}
	if active != nil {
		return active, nil
	}
	intent := cloudOperationIntent{Phase: "start"}
	if v.RuntimeID != nil {
		ref, e := s.resource(v)
		if e != nil {
			return nil, e
		}
		intent.OriginalRuntime = &ref
	}
	op := &CloudOperationRow{ComputerID: v.ID, Kind: kind, Status: "queued", OperationToken: cryptox.ID(), CommandReceiptID: receipt, BackendGeneration: v.BackendGeneration, InstanceID: v.InstanceID, StorageGeneration: v.StorageGeneration, Intent: json.RawMessage(`{}`), Observation: json.RawMessage(`{}`), ActorKind: actorKind, ActorID: actorID, ExecutorEpoch: s.Epoch, FenceVersion: 1, CreatedAt: now, UpdatedAt: now, DeadlineAt: now.Add(5 * time.Minute)}
	switch kind {
	case "create", "rebuild":
		var frozen cloudcomputers.Environment
		if recovery != nil {
			frozen = *recovery
			op.TargetSpecID, op.TargetSpecVersion = v.AppliedSpecID, v.AppliedSpecVersion
			intent.ExitRecovery = true
		} else {
			spec, err := cr.BoundSandboxSpec(v.PoolAgentID)
			if err != nil {
				return nil, err
			}
			if spec == nil {
				return nil, httpx.E(409, "CLOUD_SPEC_NOT_CONFIGURED", "尚未选择云电脑沙箱规格，请联系管理员")
			}
			frozen, e = spec.snapshot()
			if e != nil {
				return nil, e
			}
			op.TargetSpecID, op.TargetSpecVersion = &spec.ID, &spec.ConfigVersion
		}
		op.TargetEnvironment, e = json.Marshal(frozen)
		if e != nil {
			return nil, e
		}
		v.EffectiveEnvironment, e = json.Marshal(CloudEnvironment{Image: frozen.Image, CPU: frozen.CPU, Memory: frozen.Memory, Network: NetworkPolicy(frozen.Network.NetworkPolicy)})
		if e != nil {
			return nil, e
		}
		if kind == "rebuild" && v.VolumeID == nil {
			return nil, httpx.E(409, "CLOUD_VOLUME_MISSING", "原数据卷身份缺失，不能自动建立空卷")
		}
		if v.VolumeID == nil {
			installation, e := s.InstallationID()
			if e != nil {
				return nil, e
			}
			if len(installation) != 32 {
				return nil, integrity()
			}
			volume := cryptox.ID()
			name := "antspace-" + installation[:8] + "-" + volume
			v.VolumeID, v.VolumeName = &volume, &name
			v.VolumeState = "creating"
			intent.VolumeNew = true
		} else {
			intent.VolumeNew = kind == "create" && v.AppliedSpecVersion == nil && v.VolumeState != "ready"
		}
		token := cryptox.ID()
		instance := &sandboxes.Instance{BackendGeneration: v.BackendGeneration, CreationToken: token, State: "reserved", EffectiveConfig: v.EffectiveEnvironment, Capabilities: json.RawMessage(`{}`), ExecutorEpoch: s.Epoch, FenceVersion: 1, RowVersion: 1, CreatedAt: now, UpdatedAt: now}
		if e = cr.Sandbox().InsertInstance(instance); e != nil {
			return nil, e
		}
		v.InstanceID = instance.ID
		v.RuntimeCreationToken = &token
		v.RuntimeID = nil
		v.RuntimeExpiresAt = nil
		v.State = "provisioning"
		op.InstanceID = v.InstanceID
	case "delete":
		v.State = "deleting"
		v.VolumeCleanupState = "pending"
	}
	op.Intent, e = json.Marshal(intent)
	if e != nil {
		return nil, e
	}
	v.FenceVersion++
	v.RowVersion++
	v.UpdatedAt = now
	if e = cr.SaveComputer(v); e != nil {
		return nil, e
	}
	if e = cr.InsertCloudOperation(op); e != nil {
		return nil, e
	}
	return op, nil
}
