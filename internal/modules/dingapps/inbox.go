package dingapps

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type bot struct {
	ID          uint64
	Scope       string  `db:"scope_kind"`
	ScopeID     uint64  `db:"scope_id"`
	Corp        string  `db:"corp_id"`
	Client      string  `db:"client_id"`
	Secret      string  `db:"secret"`
	Robot       string  `db:"robot_code"`
	Agent       uint64  `db:"agent"`
	Binding     uint64  `db:"binding_version"`
	Credentials uint64  `db:"credentials_version"`
	Mode        string  `db:"image_input_mode"`
	Timeout     *uint32 `db:"followup_timeout_minutes"`
	Enabled     bool
	Token       string `db:"token"`
}

const botSelect = "SELECT a.id,a.scope_kind,a.scope_id,a.corp_id,a.client_id,COALESCE(a.secret_ciphertext,'') secret,a.credentials_version,b.robot_code,COALESCE(b.agent_id,0) agent,b.binding_version,b.image_input_mode,b.followup_timeout_minutes,(b.enabled AND (a.scope_kind='platform' OR EXISTS(SELECT 1 FROM project p WHERE p.id=a.scope_id AND p.archived_at IS NULL)) AND EXISTS(SELECT 1 FROM agent g JOIN user u ON u.id=g.robot_user_id WHERE g.id=b.agent_id AND g.scope_kind=a.scope_kind AND g.scope_key=a.scope_id AND g.enabled AND g.deleted_at IS NULL AND g.agent_type='service' AND u.status='active' AND u.deleted_at IS NULL)) enabled,IF(b.lease_until>=UTC_TIMESTAMP(3),COALESCE(b.lease_token,''),'') token FROM dingtalk_app a JOIN dingtalk_app_bot b ON b.app_id=a.id"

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
	ID           uint64
	App          uint64 `db:"app_id"`
	Chat         string `db:"chat_type"`
	Conversation string `db:"conversation_id"`
	Sender       string `db:"sender_staff_id"`
	Binding      uint64 `db:"binding_version"`
	Access       uint64 `db:"group_access_version"`
	Mapping      uint64 `db:"mapping"`
	Generation   uint64 `db:"generation"`
	Session      uint64 `db:"session"`
	Input        uint64 `db:"input"`
	Body         string `db:"body"`
	Status       string
	Mode         string `db:"image_input_mode"`
}

const inboxSelect = "SELECT id,app_id,chat_type,conversation_id,sender_staff_id,binding_version,group_access_version,COALESCE(session_mapping_id,0) mapping,COALESCE(session_generation,0) generation,COALESCE(agent_session_id,0) session,COALESCE(agent_input_id,0) input,COALESCE(body_text,'') body,status,image_input_mode FROM dingtalk_app_inbox"

func verifyRoute(ctx context.Context, q *sqlx.Tx, b bot, i incoming) error {
	if !b.Enabled || b.Binding != i.Binding {
		return revoked()
	}
	var gen uint64
	if e := q.GetContext(ctx, &gen, "SELECT session_generation FROM dingtalk_app_session WHERE id=? AND app_id=? FOR UPDATE", i.Mapping, b.ID); e != nil {
		return e
	}
	if gen != i.Generation {
		return revoked()
	}
	if i.Chat == "group" {
		var allowed bool
		if e := q.GetContext(ctx, &allowed, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_group WHERE app_id=? AND conversation_id=? AND access_status='allowed' AND access_version=?)", b.ID, i.Conversation, i.Access); e != nil {
			return e
		}
		if !allowed {
			return revoked()
		}
	}
	return nil
}
func revoked() error { return httpx.E(409, "CHANNEL_REVOKED", "应用或会话授权已变更") }
func (s *Service) receive(ctx context.Context, held bot, m message) error {
	return s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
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
		allowed := true
		var access uint64
		if m.ConversationType == "2" {
			chat = "group"
			_, e = q.ExecContext(ctx, "INSERT INTO dingtalk_app_group(app_id,conversation_id,display_name,first_seen_at,last_seen_at) VALUES(?,?,LEFT(?,255),UTC_TIMESTAMP(3),UTC_TIMESTAMP(3)) ON DUPLICATE KEY UPDATE display_name=LEFT(?,255),last_seen_at=UTC_TIMESTAMP(3)", b.ID, m.ConversationID, m.ConversationTitle, m.ConversationTitle)
			if e != nil {
				return e
			}
			e = q.QueryRowxContext(ctx, "SELECT access_status='allowed',access_version FROM dingtalk_app_group WHERE app_id=? AND conversation_id=?", b.ID, m.ConversationID).Scan(&allowed, &access)
			if e != nil {
				return e
			}
		} else if m.ConversationType != "1" {
			return nil
		}
		body, pics, supported := m.content()
		action := parseCommand(body, len(pics) > 0)
		if !supported {
			action = commandAction{Notice: "请发送文字或最多 10 张图片。"}
			pics = nil
		}
		status := "received"
		var mapping, generation *uint64
		if allowed {
			r, e := currentRoute(ctx, q, b, chat, m, access, action.ResetSession)
			if e != nil {
				return e
			}
			mapping, generation = &r.ID, &r.Generation
		} else {
			status = "ignored"
			pics = nil
			action = commandAction{}
		}
		var text *string
		if allowed {
			text = &action.Input
		}
		res, e := q.ExecContext(ctx, "INSERT INTO dingtalk_app_inbox(app_id,msg_id,chat_type,conversation_id,sender_staff_id,received_at,binding_version,group_access_version,body_text,command_name,image_input_mode,status,session_mapping_id,session_generation,next_check_at) VALUES(?,?,?,?,?,UTC_TIMESTAMP(3),?,?,?,?,?,?,?,?,UTC_TIMESTAMP(3))", b.ID, m.MsgID, chat, m.ConversationID, m.SenderStaffID, b.Binding, access, text, action.Name, b.Mode, status, mapping, generation)
		if e != nil {
			return e
		}
		id, e := res.LastInsertId()
		if e != nil || !allowed {
			return e
		}
		if action.Notice != "" {
			return queueReply(ctx, q, uint64(id), "notice", action.Notice, nil)
		}
		for n, code := range pics {
			sealed, e := s.Cipher(fmt.Sprintf("dingtalk/app/%d/message/%d/%d", b.ID, id, n), code, true)
			if e != nil {
				return e
			}
			_, e = q.ExecContext(ctx, "INSERT INTO dingtalk_app_inbox_attachment(inbox_id,ordinal,download_code_ciphertext,status) VALUES(?,?,?,'pending')", id, n, sealed)
			if e != nil {
				return e
			}
		}
		return nil
	})
}
func currentRoute(ctx context.Context, q *sqlx.Tx, b bot, chat string, m message, access uint64, reset bool) (route, error) {
	var r route
	args := []any{b.ID, b.Binding, chat, m.ConversationID, m.SenderStaffID, access}
	e := q.GetContext(ctx, &r, "SELECT id,session_generation,agent_session_id,idle_since_at FROM dingtalk_app_session WHERE app_id=? AND binding_version=? AND chat_type=? AND conversation_id=? AND sender_staff_id=? AND group_access_version=? FOR UPDATE", args...)
	if errors.Is(e, sql.ErrNoRows) {
		res, e := q.ExecContext(ctx, "INSERT INTO dingtalk_app_session(app_id,binding_version,chat_type,conversation_id,sender_staff_id,group_access_version) VALUES(?,?,?,?,?,?)", args...)
		if e != nil {
			return r, e
		}
		id, e := res.LastInsertId()
		return route{ID: uint64(id), Generation: 1}, e
	}
	if e != nil {
		return r, e
	}
	if reset || r.Idle != nil && b.Timeout != nil && time.Now().UnixMilli()-r.Idle.UnixMilli() >= int64(*b.Timeout)*60_000 {
		r.Generation++
		r.Session = nil
	}
	_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_session SET idle_since_at=NULL,session_generation=?,agent_session_id=? WHERE id=?", r.Generation, r.Session, r.ID)
	return r, e
}
func queueReply(ctx context.Context, q *sqlx.Tx, id uint64, kind, body string, event *uint64) error {
	// Limit UTF-8 bytes per send and preserve rune boundaries.
	start, n := 0, 1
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
	if e := insert(body[start:]); e != nil {
		return e
	}
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET status='replying',next_check_at=NULL WHERE id=?", id)
	return e
}
