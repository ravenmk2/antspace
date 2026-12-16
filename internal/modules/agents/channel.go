package agents

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

// ChannelSession is called in the channel's authorized, locked admission transaction.
func (s *Service) ChannelSession(tx identity.Tx, agentID, sessionID, appID, chatUser uint64) (*SessionRow, error) {
	r, e := RepositoryFor(tx)
	if e != nil {
		return nil, e
	}
	st, e := StateFor(tx)
	if e != nil {
		return nil, e
	}
	a, e := r.Definition(agentID, true)
	if e != nil {
		return nil, e
	}
	if a == nil || !a.Enabled || a.DeletedAt != nil || a.Mode != "service" || a.DefaultModelBindingID == nil {
		return nil, httpx.E(409, "AGENT_UNAVAILABLE", "助手不可用")
	}
	runAs := a.RobotUserID
	var chatID *uint64
	if a.ExecutorKind == "chat_user" && chatUser != 0 {
		chatID = &chatUser
		runAs = chatID
	} else if a.ExecutorKind != "robot" || chatUser != 0 || runAs == nil {
		return nil, httpx.E(409, "AGENT_UNAVAILABLE", "助手运行身份已变化")
	}
	if sessionID != 0 {
		v, e := st.Session(sessionID, true)
		if e != nil {
			return nil, e
		}
		if v == nil || v.CreatedByActorKind != "dingtalk_app" || v.CreatedByActorID != idString(appID) || v.AgentID != a.ID || v.ExecutionMode != "service" || v.ArchivedAt != nil || v.RunAsUserID != *runAs || v.ExecutorKind != a.ExecutorKind {
			return nil, missing()
		}
		e = authorizeChannelSession(tx, r, a, v)
		return v, e
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	v := &SessionRow{AgentID: a.ID, RunAsUserID: *runAs, ChatUserID: chatID, ExecutionMode: "service", ExecutorKind: a.ExecutorKind, SessionKind: "root", Title: "钉钉会话", CreatedByActorKind: "dingtalk_app", CreatedByActorID: idString(appID), LockedModelConfig: json.RawMessage("null"), SelectedModelBindingID: *a.DefaultModelBindingID, NextInputOrder: 1, RowVersion: 1, CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
	if e = authorizeChannelSession(tx, r, a, v); e != nil {
		return nil, e
	}
	bs, e := r.ModelBindings(a.ID, false)
	if e != nil {
		return nil, e
	}
	for _, b := range bs {
		if b.ID == v.SelectedModelBindingID {
			v.SelectedThinkingOptionKey = b.DefaultThinking
		}
	}
	if e = st.InsertSession(v); e != nil {
		return nil, e
	}
	return v, s.pinSessionTitle(st, v, "default", now)
}
func authorizeChannelSession(tx identity.Tx, r Repository, a *Definition, v *SessionRow) error {
	user, err := executionAccount(tx, v, true)
	if err != nil {
		return err
	}
	return requireSessionAgent(r, a, user)
}

func (s *Service) ChannelInput(tx identity.Tx, v *SessionRow, appID, inboxID uint64, body string, fields []agentcore.ContextField, refs []agentcore.FileRef, uploadKeys []string) (uint64, []agentcore.CommitReceipt, error) {
	r, e := RepositoryFor(tx)
	if e != nil {
		return 0, nil, e
	}
	st, e := StateFor(tx)
	if e != nil {
		return 0, nil, e
	}
	a, e := r.Definition(v.AgentID, true)
	if e != nil {
		return 0, nil, e
	}
	if e = s.definition(a); e != nil {
		return 0, nil, e
	}
	model, selection, e := s.selection(tx, r, v)
	if e != nil {
		return 0, nil, e
	}
	if !selection.Availability.Available {
		return 0, nil, httpx.E(409, "MODEL_UNAVAILABLE", "模型不可用")
	}
	uploads, e := resolveWorkspaceUploads(tx, v, v.RunAsUserID, uploadKeys)
	if e != nil {
		return 0, nil, e
	}
	key := idString(inboxID)
	hash := sha256.Sum256([]byte(key))
	now := time.Now().UTC()
	rec := &Receipt{ActorKind: "dingtalk_app", ActorID: idString(appID), ScopeKind: "session", ScopeID: idString(v.ID), Command: "dingtalk.input", Key: key, Hash: hash[:], Status: "pending", Result: json.RawMessage("{}"), CreatedAt: now}
	if e = r.InsertReceipt(rec); e != nil {
		return 0, nil, e
	}
	var blocks []agentcore.TextBlock
	if body != "" {
		blocks = []agentcore.TextBlock{{Type: "text", Text: body}}
	}
	out := &Result{}
	e = s.admitInput(st, out, rec, v, a, model, selection, v.RunAsUserID, "trigger", &agentcore.SourceRef{Kind: "dingtalk_app_message", ID: agentcore.ID(inboxID)}, uploads, InputCreate{inputContext: fields, Content: blocks, Files: refs, ExpectedHash: model.SelectionHash})
	if e != nil {
		return 0, nil, e
	}
	input := out.Data.(InputAccepted)
	rec.Result, e = json.Marshal(input)
	if e != nil {
		return 0, nil, e
	}
	rec.Status = "completed"
	rec.ResponseStatus = 202
	rec.CompletedAt = &now
	return input.InputID, out.Commits, r.SaveReceipt(rec)
}

type ChannelStopResult struct {
	RunID           uint64
	AlreadyStopping bool
	Commits         []agentcore.CommitReceipt
}

// ChannelStop runs inside the same transaction as the channel's deduplicated
// command. Only the first request owns the completion notification.
func (s *Service) ChannelStop(tx identity.Tx, agentID, sessionID, appID, chatUser uint64) (ChannelStopResult, error) {
	var result ChannelStopResult
	if sessionID == 0 {
		return result, missing()
	}
	v, err := s.ChannelSession(tx, agentID, sessionID, appID, chatUser)
	if err != nil {
		return result, err
	}
	st, err := StateFor(tx)
	if err != nil {
		return result, err
	}
	var row *RunRow
	if v.ActiveRunID != nil {
		row, err = st.Run(*v.ActiveRunID, true)
		if err != nil {
			return result, err
		}
		if row == nil || row.SessionID != v.ID || row.ParentRunID != nil || !agentcore.RunStatus(row.Status).Active() {
			return result, integrity()
		}
		result.RunID = row.ID
		if row.Status == "stopping" {
			result.AlreadyStopping = true
			return result, nil
		}
	}
	result.Commits, err = stopLocked(st, v, row, "dingtalk_app", idString(appID), "")
	return result, err
}

func ChannelRunState(tx identity.Tx, session, run uint64) (agentcore.RunStatus, *time.Time, error) {
	st, err := StateFor(tx)
	if err != nil {
		return "", nil, err
	}
	row, err := st.Run(run, false)
	if err != nil {
		return "", nil, err
	}
	if row == nil || row.SessionID != session || row.ParentRunID != nil {
		return "", nil, integrity()
	}
	return agentcore.RunStatus(row.Status), row.StopDeadlineAt, nil
}

func ChannelReply(tx identity.Tx, inbox, session, input uint64) (string, uint64, error) {
	st, e := StateFor(tx)
	if e != nil {
		return "", 0, e
	}
	receipt := ChatReceipt{SessionID: session, InputID: input}
	run, e := completedSourceRun(st, receipt, "dingtalk_app_message", inbox)
	if e != nil || run == nil {
		return "", 0, e
	}
	reply, e := finalJobReply(st, receipt, run)
	if e != nil {
		return "", 0, e
	}
	return reply.Text, reply.eventID, nil
}

// ChannelStep returns one committed assistant message or the state at the end of the cursor.
type ChannelStep struct {
	Seq, EventID uint64
	Text         string
	Done         bool
}

func NextChannelStep(tx identity.Tx, inbox, session, input, after uint64) (ChannelStep, error) {
	var step ChannelStep
	st, err := StateFor(tx)
	if err != nil {
		return step, err
	}
	run, err := sourceRun(st, ChatReceipt{SessionID: session, InputID: input}, "dingtalk_app_message", inbox)
	if err != nil || run == nil {
		return step, err
	}
	event, err := st.NextAssistantMessage(run.ID, after)
	if err != nil {
		return step, err
	}
	if event != nil {
		if event.SessionID != session || run.EndedSeq != nil && event.Seq >= *run.EndedSeq {
			return step, integrity()
		}
		facts, err := decodeEvent(*event)
		if err != nil {
			return step, err
		}
		if facts.Message == nil || facts.Message.Role != "assistant" {
			return step, integrity()
		}
		return ChannelStep{Seq: event.Seq, EventID: event.ID, Text: facts.Message.Content}, nil
	}
	status := agentcore.RunStatus(run.Status)
	if status.Active() {
		return step, nil
	}
	if !status.Terminal() || run.EndedSeq == nil {
		return step, integrity()
	}
	if status != agentcore.Succeeded {
		return step, jobChatError("AGENT_RUN_", run.Status, run.EndReason)
	}
	step.Done = true
	return step, nil
}

// ChannelGuard verifies the live application binding, group authorization and session generation.
type ChannelGuard func(identity.Tx) error
type ChannelUpload struct {
	AppID, AgentID, SessionID, PartID, ChatUserID uint64
	Guard                                         ChannelGuard
}

func (w ChannelUpload) Key() string { return fmt.Sprintf("dingtalk-app-image-%d", w.PartID) }

// Recover a published upload when the worker stopped before recording the channel reference.
func ChannelUploadReceipt(tx identity.Tx, session *SessionRow, partID uint64, workspace bool) (attachment, operation *uint64, err error) {
	key := (ChannelUpload{PartID: partID}).Key()
	if workspace {
		cr, err := CloudStateFor(tx)
		if err != nil {
			return nil, nil, err
		}
		rec, err := cr.CloudReceipt(idString(session.RunAsUserID), "session", idString(session.ID), sessionWorkspaceUploadCommand, key)
		if err != nil || rec == nil {
			return nil, nil, err
		}
		files, err := resolveWorkspaceUploads(tx, session, session.RunAsUserID, []string{key})
		if err != nil {
			return nil, nil, err
		}
		id := uint64(files[0].OperationID)
		return nil, &id, nil
	}
	r, err := RepositoryFor(tx)
	if err != nil {
		return nil, nil, err
	}
	rec, err := r.Receipt(idString(session.RunAsUserID), "session", idString(session.ID), "attachment.upload", key)
	if err != nil || rec == nil {
		return nil, nil, err
	}
	var saved savedResult
	var view AttachmentView
	if rec.Status != "completed" || rec.TargetID == nil || *rec.TargetID != session.ID || json.Unmarshal(rec.Result, &saved) != nil || json.Unmarshal(saved.Data, &view) != nil || view.ID == 0 {
		return nil, nil, integrity()
	}
	return &view.ID, nil, nil
}

func (s *Service) ChannelImage(ctx context.Context, w ChannelUpload, name string, src io.Reader) (uint64, error) {
	out, e := s.importAttachment(ctx, w.SessionID, w.Key(), name, src, true, func(fn attachmentTx) (*Result, error) {
		out := &Result{}
		err := s.background(ctx, func(tx identity.Tx, r Repository, _ StateRepository) error {
			*out = Result{Status: 200}
			if e := w.Guard(tx); e != nil {
				return e
			}
			v, e := s.ChannelSession(tx, w.AgentID, w.SessionID, w.AppID, w.ChatUserID)
			if e != nil {
				return e
			}
			actor, e := executionAccount(tx, v, true)
			if e != nil {
				return e
			}
			return fn(tx, r, &identity.Auth{User: actor}, out)
		})
		return out, err
	}, func(st StateRepository, a *identity.Auth, lock bool) (*SessionRow, error) {
		v, e := st.Session(w.SessionID, lock)
		if e != nil {
			return nil, e
		}
		if v == nil || v.RunAsUserID != a.User.ID || v.AgentID != w.AgentID {
			return nil, missing()
		}
		return v, nil
	})
	if e != nil {
		return 0, e
	}
	b, e := json.Marshal(out.Data)
	if e != nil {
		return 0, e
	}
	var view AttachmentView
	e = json.Unmarshal(b, &view)
	return view.ID, e
}
func (s *CloudService) PrepareChannelWorkspace(ctx context.Context, w ChannelUpload) (bool, error) {
	var ready bool
	var commits []agentcore.CommitReceipt
	err := s.cloudBackground(ctx, func(tx identity.Tx, r Repository, st StateRepository, cr CloudRepository) error {
		commits = nil
		ready = false
		if e := w.Guard(tx); e != nil {
			return e
		}
		v, e := s.Host.ChannelSession(tx, w.AgentID, w.SessionID, w.AppID, w.ChatUserID)
		if e != nil {
			return e
		}
		a, e := r.Definition(v.AgentID, true)
		if e != nil {
			return e
		}
		c, e := s.Connection()
		if e != nil {
			return e
		}
		if c == nil || c.Endpoint == nil || c.MaintenanceState != "normal" {
			return httpx.E(409, "SANDBOX_NOT_CONFIGURED", "沙箱不可用")
		}
		now := time.Now().UTC()
		before := v.LastSeq
		pc, e := s.allocateSession(cr, st, c, a, v, now)
		if e != nil {
			return e
		}
		if pc == nil || pc.BackendGeneration != c.BackendGeneration {
			return httpx.E(409, "CLOUD_COMPUTER_BUSY", "沙箱不可用")
		}
		if v.LastSeq > before {
			commits = append(commits, eventReceipt(v.ID, before+1, v.LastSeq))
		}
		out := &Result{Status: 200}
		if e = s.prepareWorkspaceComputer(cr, c, pc, v.RunAsUserID, now, out); e != nil {
			return e
		}
		ready = out.Status != 202
		return nil
	})
	if err == nil && s.Host.Committed != nil {
		for _, c := range commits {
			s.Host.Committed(ctx, c)
		}
	}
	return ready, err
}

func (s *CloudService) ChannelWorkspace(ctx context.Context, w ChannelUpload, name string, src io.Reader) (agentcore.WorkspaceFile, error) {
	var file agentcore.WorkspaceFile
	if !validWorkspaceUploadName(name) {
		return file, httpx.Invalid("file", "invalid_filename")
	}
	var claim *workspaceClaim
	e := s.cloudBackground(ctx, func(tx identity.Tx, _ Repository, st StateRepository, cr CloudRepository) error {
		claim = nil
		if e := w.Guard(tx); e != nil {
			return e
		}
		v, e := s.Host.ChannelSession(tx, w.AgentID, w.SessionID, w.AppID, w.ChatUserID)
		if e != nil {
			return e
		}
		c, e := s.Connection()
		if e != nil {
			return e
		}
		if c == nil || c.Endpoint == nil || c.MaintenanceState != "normal" {
			return httpx.E(409, "SANDBOX_NOT_CONFIGURED", "沙箱不可用")
		}
		out := &Result{Status: 200}
		user, e := executionAccount(tx, v, true)
		if e != nil {
			return e
		}
		auth := &identity.Auth{User: user}
		return s.cloudReceipt(ctx, tx, cr, auth, out, w.Key(), sessionWorkspaceUploadCommand, "session:"+idString(v.ID), name, func(rec *Receipt) error {
			var err error
			claim, err = s.reserveSessionUpload(st, cr, v, c, auth, rec, name)
			if err == nil {
				out.Status = 202
				out.Data = operationView(cloudPublicOperation(claim.op))
			}
			return err
		})
	})
	if e != nil {
		return file, e
	}
	if claim != nil {
		// The operation is committed even when transferring the file fails.
		file.OperationID = agentcore.ID(claim.op.ID)
		if _, e = s.executeWorkspaceUpload(ctx, claim, src, true); e != nil {
			return file, e
		}
	}
	e = s.Host.background(ctx, func(tx identity.Tx, _ Repository, st StateRepository) error {
		if e := w.Guard(tx); e != nil {
			return e
		}
		v, e := st.Session(w.SessionID, false)
		if e != nil {
			return e
		}
		if v == nil {
			return missing()
		}
		fs, e := resolveWorkspaceUploads(tx, v, v.RunAsUserID, []string{w.Key()})
		if e == nil {
			file = fs[0]
		}
		return e
	})
	return file, e
}
