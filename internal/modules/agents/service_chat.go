package agents

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type serviceChatInput struct {
	ChatUserID             *uint64
	ActorID                uint64
	CreatorKind, CreatorID string
	Message, Title         string
	Source                 *agentcore.SourceRef
}

// ChatServiceAsUser starts a service turn using the authenticated conversation user's account.
// It returns an admission receipt. Service-session content retains its own access rules.
func (s *Service) ChatServiceAsUser(ctx context.Context, raw string, agentID uint64, key, message, title string) (ChatReceipt, error) {
	var accepted ChatReceipt
	if !keyPattern.MatchString(key) {
		return accepted, httpx.Invalid("Idempotency-Key", "invalid_format")
	}
	_, err := s.access(ctx, raw, false, func(tx identity.Tx, r Repository, a *identity.Auth, out *Result) error {
		accepted = ChatReceipt{}
		st, err := StateFor(tx)
		if err != nil {
			return err
		}
		agent, err := r.Definition(agentID, false)
		if err != nil {
			return err
		}
		if agent == nil || agent.DeletedAt != nil || agent.Mode != "service" || agent.ExecutorKind != "chat_user" || a.User.AccountType != "human" {
			return missing()
		}
		if err = s.definition(agent); err != nil {
			return err
		}
		if err = requireSessionAgent(r, agent, a.User); err != nil {
			return err
		}
		rec := &Receipt{ActorKind: "user", ActorID: idString(a.User.ID), ScopeKind: "agent", ScopeID: idString(agent.ID), Command: "service.chat", Key: key}
		old, err := r.Receipt(rec.ActorID, rec.ScopeKind, rec.ScopeID, rec.Command, key)
		if err != nil {
			return err
		}
		input := serviceChatInput{ChatUserID: &a.User.ID, ActorID: a.User.ID, CreatorKind: "user", CreatorID: rec.ActorID, Message: message, Title: title}
		if err = s.acceptServiceChat(tx, r, st, agent, input, old, rec, out, &accepted); err != nil {
			return err
		}
		if !accepted.Replayed {
			out.SessionChanges = append(out.SessionChanges, agentcore.SessionChange{SessionID: agentcore.ID(accepted.SessionID)})
		}
		return nil
	})
	if err != nil {
		return ChatReceipt{}, err
	}
	return accepted, nil
}

func (s *Service) acceptServiceChat(tx identity.Tx, r Repository, st StateRepository, agent *Definition, w serviceChatInput, old, rec *Receipt, out *Result, accepted *ChatReceipt) error {
	content := []agentcore.TextBlock{{Type: "text", Text: w.Message}}
	if err := agentcore.ValidateInput(content, nil, nil); err != nil {
		return coreError(err)
	}
	title := strings.TrimSpace(w.Title)
	if title == "" {
		title = "新会话"
	}
	if utf8.RuneCountInString(title) > 200 {
		return httpx.Invalid("title", "invalid_length")
	}
	payload, err := agentcore.CanonicalJSON(struct {
		Agent          uint64
		Message, Title string
	}{agent.ID, w.Message, title})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(payload)
	if old != nil {
		if !hmac.Equal(old.Hash, digest[:]) {
			return httpx.E(409, "REQUEST_CONFLICT", "同一请求标识的内容不同")
		}
		if json.Unmarshal(old.Result, accepted) != nil {
			return integrity()
		}
		accepted.Replayed = true
		return nil
	}
	if !agent.Enabled || agent.DefaultModelBindingID == nil {
		return httpx.E(409, "AGENT_UNAVAILABLE", "助手当前不可用")
	}
	v := &SessionRow{
		AgentID: agent.ID, ExecutionMode: "service", ExecutorKind: agent.ExecutorKind,
		ChatUserID: w.ChatUserID, RunAsUserID: w.ActorID, SessionKind: "root",
		CreatedByActorKind: w.CreatorKind, CreatedByActorID: w.CreatorID,
		Title: title, NextInputOrder: 1, RowVersion: 1,
		LockedModelConfig: json.RawMessage(`null`), SelectedModelBindingID: *agent.DefaultModelBindingID,
	}
	if agent.ExecutorKind == "robot" {
		v.RunAsUserID = *agent.RobotUserID
	}
	executor, err := executionAccount(tx, v, true)
	if err != nil {
		return err
	}
	bindings, err := r.ModelBindings(agent.ID, false)
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		if binding.ID == v.SelectedModelBindingID {
			v.SelectedThinkingOptionKey = binding.DefaultThinking
		}
	}
	model, selection, err := s.selection(tx, r, v)
	if err != nil {
		return err
	}
	current, err := r.Definition(agent.ID, true)
	if err != nil {
		return err
	}
	if current == nil || current.DeletedAt != nil || current.RowVersion != agent.RowVersion || !current.Enabled {
		return httpx.E(409, "AGENT_UNAVAILABLE", "助手配置已变化")
	}
	if !selection.Availability.Available {
		return httpx.E(409, "MODEL_UNAVAILABLE", "所选模型当前不可用")
	}
	if err = requireSessionAgent(r, current, executor); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	rec.Hash, rec.Status, rec.Result, rec.CreatedAt = digest[:], "pending", json.RawMessage(`{}`), now
	if err = r.InsertReceipt(rec); err != nil {
		return err
	}
	v.CreatedAt = now
	v.UpdatedAt = now
	v.LastActivityAt = now
	if err = st.InsertSession(v); err != nil {
		return err
	}
	titleSource := "default"
	if w.Title != "" {
		titleSource = "user"
	}
	if err = s.pinSessionTitle(st, v, titleSource, now); err != nil {
		return err
	}
	origin := "human"
	if w.Source != nil {
		origin = "trigger"
	}
	if err = s.admitInput(st, out, rec, v, agent, model, selection, w.ActorID, origin, w.Source, nil, InputCreate{Content: content, ExpectedHash: model.SelectionHash}); err != nil {
		return err
	}
	input := out.Data.(InputAccepted)
	*accepted = ChatReceipt{SessionID: v.ID, InputID: input.InputID, Status: "accepted"}
	rec.Result, err = json.Marshal(accepted)
	if err != nil {
		return err
	}
	rec.Status = "completed"
	rec.ResponseStatus = 202
	rec.CompletedAt = &now
	return r.SaveReceipt(rec)
}
