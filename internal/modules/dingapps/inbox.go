package dingapps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/modules/settings"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type bot struct {
	ReplyMode     string `db:"reply_mode"`
	ID            uint64
	Scope         string  `db:"scope_kind"`
	ScopeID       uint64  `db:"scope_id"`
	Corp          string  `db:"corp_id"`
	Client        string  `db:"client_id"`
	Secret        string  `db:"secret"`
	Robot         string  `db:"robot_code"`
	Agent         uint64  `db:"agent"`
	Binding       uint64  `db:"binding_version"`
	DirectVersion uint64  `db:"direct_version"`
	Credentials   uint64  `db:"credentials_version"`
	Mode          string  `db:"image_input_mode"`
	Timeout       *uint32 `db:"followup_timeout_minutes"`
	Enabled       bool
	Token         string `db:"token"`
}

const botSelect = "SELECT a.id,a.scope_kind,a.scope_id,a.corp_id,a.client_id,COALESCE(a.secret_ciphertext,'') secret,a.credentials_version,b.robot_code,COALESCE(b.agent_id,0) agent,b.binding_version,b.direct_version,b.image_input_mode,b.reply_mode,b.followup_timeout_minutes,(b.enabled AND (a.scope_kind='platform' OR EXISTS(SELECT 1 FROM project p WHERE p.id=a.scope_id AND p.archived_at IS NULL))) enabled,IF(b.lease_until>=UTC_TIMESTAMP(3),COALESCE(b.lease_token,''),'') token FROM dingtalk_app a JOIN dingtalk_app_bot b ON b.app_id=a.id"

func lockBot(ctx context.Context, q *sqlx.Tx, id uint64) (b bot, e error) {
	e = q.GetContext(ctx, &b, botSelect+" WHERE a.id=? FOR UPDATE", id)
	return
}
func (s *Service) credential(b bot) (credential, error) {
	v, e := s.Cipher(secretPurpose(b.ID), b.Secret, false)
	return credential{b.Client, v, b.Robot}, e
}

type route struct {
	ID         uint64
	Generation uint64     `db:"session_generation"`
	Session    *uint64    `db:"agent_session_id"`
	Idle       *time.Time `db:"idle_since_at"`
}
type incoming struct {
	Command        string
	MessageContext []byte `db:"message_context"`
	ReplyMode      string `db:"reply_mode"`
	LastScannedSeq uint64 `db:"last_scanned_seq"`
	ChatUser       uint64 `db:"chat_user"`
	Agent          uint64
	ID             uint64
	App            uint64 `db:"app_id"`
	Chat           string `db:"chat_type"`
	Conversation   string `db:"conversation_id"`
	Sender         string `db:"sender_staff_id"`
	Binding        uint64 `db:"binding_version"`
	RouteVersion   uint64 `db:"route_version"`
	Mapping        uint64 `db:"mapping"`
	Generation     uint64 `db:"generation"`
	Session        uint64 `db:"session"`
	Input          uint64 `db:"input"`
	Body           string `db:"body"`
	Status         string
	Mode           string `db:"image_input_mode"`
}

const inboxSelect = "SELECT COALESCE(command_name,'') command,message_context,COALESCE((SELECT cs.user_id FROM dingtalk_app_session ds JOIN dingtalk_corp_staff cs ON cs.id=ds.staff_binding_id WHERE ds.id=dingtalk_app_inbox.session_mapping_id),0) chat_user,id,COALESCE(agent_id,0) agent,app_id,chat_type,conversation_id,sender_staff_id,binding_version,route_version,COALESCE(session_mapping_id,0) mapping,COALESCE(session_generation,0) generation,COALESCE(agent_session_id,0) session,COALESCE(agent_input_id,0) input,COALESCE(body_text,'') body,status,image_input_mode,reply_mode,last_scanned_seq FROM dingtalk_app_inbox"

func verifyRoute(ctx context.Context, tx identity.Tx, q *sqlx.Tx, b bot, i incoming) error {
	if !b.Enabled || b.Binding != i.Binding {
		return revoked()
	}
	// Bot commands and admission notices have no assistant session.
	if i.Mapping == 0 {
		if i.Agent == 0 && i.Status == "replying" {
			return nil
		}
		return revoked()
	}
	settings, err := conversationSettings(ctx, q, b, i.Chat, i.Conversation)
	if err != nil {
		return err
	}
	if !settings.Enabled || settings.Agent != i.Agent || settings.Version != i.RouteVersion {
		return revoked()
	}
	kind, err := availableExecutor(ctx, q, Scope{Kind: b.Scope, ID: b.ScopeID}, i.Agent, true)
	if err != nil {
		return err
	}
	if kind == "" || !validSessionMode(settings.SessionMode, kind) {
		return revoked()
	}
	var gen, bindingID uint64
	var sender string
	if err = q.QueryRowxContext(ctx, "SELECT session_generation,staff_binding_id,sender_staff_id FROM dingtalk_app_session WHERE id=? AND app_id=? FOR UPDATE", i.Mapping, b.ID).Scan(&gen, &bindingID, &sender); err != nil {
		return err
	}
	if gen != i.Generation || sender != settings.routeSender(i.Sender) || (kind == "chat_user") != (bindingID != 0) {
		return revoked()
	}
	if bindingID != 0 {
		bound, err := staffBinding(ctx, q, b.Corp, i.Sender)
		if err != nil {
			return err
		}
		if bound.ID != bindingID || bound.User != i.ChatUser {
			return revoked()
		}
		allowed, err := staffMayUse(tx, i.Agent, bound.User)
		if err != nil {
			return err
		}
		if !allowed {
			return revoked()
		}
	}
	return nil
}
func revoked() error { return httpx.E(409, "CHANNEL_REVOKED", "应用或会话授权已变更") }

type conversationConfig struct {
	SessionMode string
	ReplyMode   string
	Agent       uint64
	Enabled     bool
	Mode        string
	Timeout     *uint32
	Version     uint64
}

func (cfg conversationConfig) routeSender(sender string) string {
	if cfg.SessionMode == sessionShared {
		// Incoming staff IDs are nonempty. Only the route uses this shared key.
		return ""
	}
	return sender
}

func conversationSettings(ctx context.Context, q *sqlx.Tx, b bot, chat, conversation string) (conversationConfig, error) {
	if chat == "direct" {
		return conversationConfig{Agent: b.Agent, Enabled: b.Agent != 0, SessionMode: sessionPerUser, Mode: b.Mode, ReplyMode: b.ReplyMode, Timeout: b.Timeout, Version: b.DirectVersion}, nil
	}
	var cfg conversationConfig
	err := q.QueryRowxContext(ctx, `SELECT COALESCE(agent_id,0),enabled,session_mode,image_input_mode,reply_mode,followup_timeout_minutes,route_version FROM dingtalk_app_group WHERE app_id=? AND conversation_id=?`, b.ID, conversation).Scan(&cfg.Agent, &cfg.Enabled, &cfg.SessionMode, &cfg.Mode, &cfg.ReplyMode, &cfg.Timeout, &cfg.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return conversationConfig{Mode: "workspace_upload", ReplyMode: "final_only"}, nil
	}
	return cfg, err
}

func registerConversation(ctx context.Context, q *sqlx.Tx, b bot, m message, existing bool) (string, error) {
	if existing {
		_, err := q.ExecContext(ctx, "UPDATE dingtalk_app_group SET display_name=LEFT(?,255),last_seen_at=UTC_TIMESTAMP(3) WHERE app_id=? AND conversation_id=?", m.ConversationTitle, b.ID, m.ConversationID)
		return "本群已登记", err
	}
	_, err := q.ExecContext(ctx, "INSERT INTO dingtalk_app_group(app_id,conversation_id,display_name,first_seen_at,last_seen_at) VALUES(?,?,LEFT(?,255),UTC_TIMESTAMP(3),UTC_TIMESTAMP(3))", b.ID, m.ConversationID, m.ConversationTitle)
	return "本群已登记，请联系管理员绑定助手", err
}

func (s *Service) receive(ctx context.Context, held bot, m message) error {
	var queued, routesChanged bool
	var stopped agents.ChannelStopResult
	err := s.work(ctx, func(tx identity.Tx, q *sqlx.Tx) error {
		queued, routesChanged = false, false
		stopped = agents.ChannelStopResult{}
		b, e := lockBot(ctx, q, held.ID)
		if e != nil {
			return e
		}
		if !b.Enabled || b.Token != held.Token || b.Credentials != held.Credentials || b.Binding != held.Binding {
			return revoked()
		}
		if m.RobotCode != b.Robot || m.ChatbotCorpID != b.Corp || m.SenderCorpID != "" && m.SenderCorpID != b.Corp || !opaque(m.MsgID, 320) || !opaque(m.ConversationID, 256) || !opaque(m.SenderStaffID, 256) {
			return nil
		}
		var exists bool
		if e = q.GetContext(ctx, &exists, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE app_id=? AND msg_id=?)", b.ID, m.MsgID); e != nil || exists {
			return e
		}
		chat := "direct"
		if m.ConversationType == "2" {
			chat = "group"
		} else if m.ConversationType != "1" {
			return nil
		}
		cfg, e := conversationSettings(ctx, q, b, chat, m.ConversationID)
		if e != nil {
			return e
		}
		body, codes, supported := m.content()
		action := commandAction{Input: body}
		if m.MsgType == "text" || m.MsgType == "richText" {
			action = parseCommand(body, len(codes) > 0)
		}
		if !supported {
			action = commandAction{Notice: "请发送文字或最多 10 张图片。文件、语音和视频请单聊发送。"}
			codes = nil
		}
		status := "received"
		var mapping, generation *uint64
		var target route
		var chatUser uint64
		var text *string
		var agent *uint64
		switch {
		case action.Name == "bind":
			action.Notice, e = s.bindingCommand(ctx, tx, q, b, m, action)
			if e != nil {
				return e
			}
			if chat == "direct" && action.Code != "" {
				action.Name = "bind_attempt"
			}
		case chat == "group" && action.Name == "register":
			if action.Notice == "" {
				action.Notice, e = registerConversation(ctx, q, b, m, cfg.Version != 0)
				if e != nil {
					return e
				}
			}
		case action.Name == "stop" && cfg.Agent == 0:
			action.Notice = stopText(action.English, "⚠️ 当前对话未配置助手。", "⚠️ No assistant is configured for this chat.")
		case chat == "group" && cfg.Agent == 0:
			action = commandAction{Notice: "本群未绑定助手"}
		case chat == "direct" && cfg.Agent == 0:
			bound, err := staffBinding(ctx, q, b.Corp, m.SenderStaffID)
			if err != nil {
				return err
			}
			action = commandAction{Notice: bindingStatus(bound)}
			if bound.ID != 0 {
				action.Notice += " 当前机器人尚未配置单聊助手。"
			}
		case !cfg.Enabled:
			status = "ignored"
			action = commandAction{}
		default:
			if action.Name == "register" {
				action.Notice = "请在群聊中发送 /登记群 或 /register。"
			}
			var bindingID uint64
			kind, err := availableExecutor(ctx, q, Scope{Kind: b.Scope, ID: b.ScopeID}, cfg.Agent, true)
			if err != nil {
				return err
			}
			if kind == "" || !validSessionMode(cfg.SessionMode, kind) {
				action = action.denied("当前助手不可用。", "The assistant is unavailable.")
				break
			}
			if kind == "chat_user" {
				bound, err := staffBinding(ctx, q, b.Corp, m.SenderStaffID)
				if err != nil {
					return err
				}
				if bound.ID == 0 {
					notice := bindingHelp
					if chat == "group" {
						notice = groupBindingHelp
					}
					action = action.denied(notice, "Send /bind in a direct chat with the bot to link your account first.")
					break
				}
				allowed, err := staffMayUse(tx, cfg.Agent, bound.User)
				if err != nil {
					return err
				}
				if !allowed {
					action = action.denied("当前账号无法使用此助手。", "Your account cannot use this assistant.")
					break
				}
				bindingID = bound.ID
				chatUser = bound.User
			}
			if action.Name == "stop" {
				if action.Notice != "" {
					break
				}
				target, err = findRoute(ctx, q, b, chat, m, cfg, bindingID)
				if errors.Is(err, sql.ErrNoRows) || err == nil && expiredRoute(target, cfg) {
					action.Notice = idleStop(action.English)
					break
				}
				if err != nil {
					return err
				}
				mapping, generation, agent = &target.ID, &target.Generation, &cfg.Agent
				break
			}
			r, err := currentRoute(ctx, q, b, chat, m, cfg, bindingID, action.ResetSession)
			if err != nil {
				return err
			}
			routesChanged = action.ResetSession
			mapping, generation = &r.ID, &r.Generation
			agent = &cfg.Agent
			text = &action.Input
		}
		var snapshot []byte
		if text != nil && action.Notice == "" {
			snapshot, e = json.Marshal(m.inputContext(chat))
			if e != nil {
				return e
			}
		}
		res, e := q.ExecContext(ctx, `INSERT INTO dingtalk_app_inbox(message_context,app_id,msg_id,chat_type,conversation_id,sender_staff_id,received_at,binding_version,route_version,agent_id,body_text,command_name,image_input_mode,reply_mode,status,session_mapping_id,session_generation,next_check_at) VALUES(?,?,?,?,?,?,UTC_TIMESTAMP(3),?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP(3))`, snapshot, b.ID, m.MsgID, chat, m.ConversationID, m.SenderStaffID, b.Binding, cfg.Version, agent, text, action.Name, cfg.Mode, cfg.ReplyMode, status, mapping, generation)
		if e != nil {
			return e
		}
		id, e := res.LastInsertId()
		if e != nil || status == "ignored" {
			return e
		}
		queued = true
		if action.Notice != "" {
			return queueReply(ctx, tx, q, uint64(id), "notice", action.Notice, nil)
		}
		if action.Name == "stop" {
			stopped, e = s.stop(ctx, tx, q, b, target, cfg.Agent, chatUser, uint64(id), action.English)
			return e
		}
		for n, code := range codes {
			meta, err := json.Marshal(m.attachmentMeta(cfg.Mode))
			if err != nil {
				return err
			}
			sealed, e := s.Cipher(fmt.Sprintf("dingtalk/app/%d/message/%d/%d", b.ID, id, n), code, true)
			if e != nil {
				return e
			}
			_, e = q.ExecContext(ctx, "INSERT INTO dingtalk_app_inbox_attachment(inbox_id,ordinal,download_code_ciphertext,attachment_meta,status) VALUES(?,?,?,?,'pending')", id, n, sealed, meta)
			if e != nil {
				return e
			}
		}
		return nil
	})
	if err == nil && queued {
		if stopped.RunID != 0 && !stopped.AlreadyStopping && s.Agents.CancelRun != nil {
			s.Agents.CancelRun(agentcore.ID(stopped.RunID))
		}
		for _, commit := range stopped.Commits {
			if s.Agents.Committed != nil {
				s.Agents.Committed(ctx, commit)
			}
		}
		s.wakeInbox(held.ID, routesChanged)
	}
	return err
}
func findRoute(ctx context.Context, q *sqlx.Tx, b bot, chat string, m message, cfg conversationConfig, bindingID uint64) (route, error) {
	var r route
	args := []any{b.ID, b.Binding, chat, m.ConversationID, cfg.routeSender(m.SenderStaffID), cfg.Version, bindingID}
	e := q.GetContext(ctx, &r, "SELECT id,session_generation,agent_session_id,idle_since_at FROM dingtalk_app_session WHERE app_id=? AND binding_version=? AND chat_type=? AND conversation_id=? AND sender_staff_id=? AND route_version=? AND staff_binding_id=? FOR UPDATE", args...)
	return r, e
}
func expiredRoute(r route, cfg conversationConfig) bool {
	return r.Idle != nil && cfg.Timeout != nil && time.Now().UnixMilli()-r.Idle.UnixMilli() >= int64(*cfg.Timeout)*60_000
}
func currentRoute(ctx context.Context, q *sqlx.Tx, b bot, chat string, m message, cfg conversationConfig, bindingID uint64, reset bool) (route, error) {
	r, e := findRoute(ctx, q, b, chat, m, cfg, bindingID)
	if errors.Is(e, sql.ErrNoRows) {
		args := []any{b.ID, b.Binding, chat, m.ConversationID, cfg.routeSender(m.SenderStaffID), cfg.Version, bindingID}
		res, e := q.ExecContext(ctx, "INSERT INTO dingtalk_app_session(app_id,binding_version,chat_type,conversation_id,sender_staff_id,route_version,staff_binding_id) VALUES(?,?,?,?,?,?,?)", args...)
		if e != nil {
			return r, e
		}
		id, e := res.LastInsertId()
		return route{ID: uint64(id), Generation: 1}, e
	}
	if e != nil {
		return r, e
	}
	if reset || expiredRoute(r, cfg) {
		r.Generation++
		r.Session = nil
	}
	_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_session SET idle_since_at=NULL,session_generation=?,agent_session_id=? WHERE id=?", r.Generation, r.Session, r.ID)
	return r, e
}
func queueReply(ctx context.Context, tx identity.Tx, q *sqlx.Tx, id uint64, kind, body string, event *uint64) error {
	if e := appendReply(ctx, tx, q, id, kind, body, event); e != nil {
		return e
	}
	return closeReplies(ctx, q, id)
}
func closeReplies(ctx context.Context, q *sqlx.Tx, id uint64) error {
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET status='replying',next_check_at=NULL WHERE id=?", id)
	return e
}

// The caller holds the inbox lock or has just inserted it.
func appendReply(ctx context.Context, tx identity.Tx, q *sqlx.Tx, id uint64, kind, body string, event *uint64) error {
	if strings.Contains(body, "AntSpace") {
		entries, err := tx.Settings(false)
		if err != nil {
			return err
		}
		snapshot, err := settings.Parse(entries)
		if err != nil {
			return err
		}
		body = strings.ReplaceAll(body, "AntSpace", snapshot.Values.Name)
	}
	// Limit UTF-8 bytes per send and preserve rune boundaries.
	start := 0
	var n int
	if err := q.GetContext(ctx, &n, "SELECT COALESCE(MAX(part_no),0)+1 FROM dingtalk_app_reply WHERE inbox_id=?", id); err != nil {
		return err
	}
	insert := func(part string) error {
		_, e := q.ExecContext(ctx, "INSERT INTO dingtalk_app_reply(inbox_id,part_no,reply_kind,agent_event_id,body_text,status,next_attempt_at) VALUES(?,?,?,?,?,'pending',UTC_TIMESTAMP(3))", id, n, kind, event, part)
		n++
		return e
	}
	for j := range body {
		if j-start >= 3500 {
			if e := insert(body[start:j]); e != nil {
				return e
			}
			start = j
		}
	}
	return insert(body[start:])
}
