package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/platform/resourcecode"
)

type AutomationChat struct {
	JobRun                                      bool
	ProjectID, ActorID, CallerID, ConsumptionID uint64
	Path                                        resourcecode.Locator
	Message, Title, RequestKey                  string
}
type ChatReceipt struct {
	SessionID uint64 `json:"sessionId,string"`
	InputID   uint64 `json:"inputId,string"`
	Status    string `json:"status"`
	Replayed  bool   `json:"replayed"`
}

var automationKey = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// ChatAutomation atomically creates a new service session, its first input and
// an acceptance receipt. It never grants the initiator session-content access.
func (s *Service) ChatAutomation(ctx context.Context, w AutomationChat) (ChatReceipt, error) {
	var accepted ChatReceipt
	if w.CallerID == 0 || !automationKey.MatchString(w.RequestKey) {
		return accepted, httpx.Invalid("requestKey", "invalid")
	}
	keySum := sha256.Sum256([]byte("chat:" + w.RequestKey))
	key := hex.EncodeToString(keySum[:])
	out := &Result{}
	err := s.background(ctx, func(tx identity.Tx, r Repository, st StateRepository) error {
		// Store transactions may retry after a deadlock. Publish only the final
		// attempt's committed session events, never a rolled-back admission.
		out = &Result{}
		accepted = ChatReceipt{}
		agent, err := r.DefinitionByPath(w.ProjectID, w.Path)
		if err != nil {
			return err
		}
		if agent == nil || agent.Mode != "service" {
			return missing()
		}
		if agent.ScopeKind == "project" && (agent.ScopeID == nil || *agent.ScopeID != w.ProjectID) {
			return missing()
		}
		callerKind := "event_subscription"
		originKind, originID := "event_consumption", w.ConsumptionID
		creatorKind, creatorID := "user", idString(w.ActorID)
		if w.JobRun {
			callerKind, originKind, originID = "job_run", "job_run", w.CallerID
			creatorKind, creatorID = "job_run", idString(w.CallerID)
		}
		if err = authorizeAutomation(tx, r, agent, w); err != nil {
			return err
		}
		if err = s.definition(agent); err != nil {
			return err
		}
		if agent.ExecutorKind == "chat_user" {
			return httpx.E(409, "CHAT_USER_REQUIRED", "该服务型助手需要已认证的对话用户")
		}
		caller, scope := strconv.FormatUint(w.CallerID, 10), strconv.FormatUint(w.ProjectID, 10)
		old, err := r.AutomationReceipt(callerKind, caller, scope, key)
		if err != nil {
			return err
		}
		rec := &Receipt{ActorKind: callerKind, ActorID: caller, ScopeKind: "project", ScopeID: scope, Command: "automation.chat", Key: key}
		source := &agentcore.SourceRef{Kind: originKind, ID: agentcore.ID(originID)}
		input := serviceChatInput{ActorID: w.ActorID, CreatorKind: creatorKind, CreatorID: creatorID, Message: w.Message, Title: w.Title, Source: source}
		return s.acceptServiceChat(tx, r, st, agent, input, old, rec, out, &accepted)
	})
	if err == nil && !accepted.Replayed {
		if s.SessionChanged != nil {
			s.SessionChanged(agentcore.SessionChange{SessionID: agentcore.ID(accepted.SessionID)})
		}
		if s.Committed != nil {
			for _, receipt := range out.Commits {
				s.Committed(ctx, receipt)
			}
		}
	}
	return accepted, err
}

func authorizeAutomation(tx identity.Tx, r Repository, agent *Definition, w AutomationChat) error {
	actor := w.ActorID
	accounts := []uint64{actor}
	if agent.RobotUserID != nil {
		accounts = append(accounts, *agent.RobotUserID)
	}
	users, err := tx.LockUsers(accounts)
	if err != nil {
		return err
	}
	if _, err = collaboration.AutomationProject(tx, w.ProjectID, actor); err != nil {
		return err
	}
	if w.JobRun {
		id, err := r.JobRunAccount(w.CallerID, w.ProjectID, agent.ID)
		if err != nil {
			return err
		}
		if id == 0 || id != actor {
			return missing()
		}
	}
	allowed, err := r.CanUseAgent(agent.ID, actor, users[actor].Role == "admin")
	if err != nil {
		return err
	}
	if !allowed {
		return missing()
	}
	return nil
}
