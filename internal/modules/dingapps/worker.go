package dingapps

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func (s *Service) Work(ctx context.Context, log *slog.Logger) {
	var workers sync.WaitGroup
	defer workers.Wait()
	active := map[uint64]bool{}
	done := make(chan uint64)
	for ctx.Err() == nil {
		var ids []uint64
		e := s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
			return q.SelectContext(ctx, &ids, "SELECT app_id FROM dingtalk_app_bot WHERE enabled=1 ORDER BY app_id")
		})
		if e == nil {
			for _, id := range ids {
				if active[id] {
					continue
				}
				active[id] = true
				workers.Go(func() {
					s.own(ctx, id, log)
					select {
					case done <- id:
					case <-ctx.Done():
					}
				})
			}
		}
		t := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case id := <-done:
			delete(active, id)
		case <-t.C:
		}
		t.Stop()
	}
}
func (s *Service) own(ctx context.Context, id uint64, log *slog.Logger) {
	token := cryptox.ID()
	var b bot
	e := s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
		var e error
		b, e = lockBot(ctx, q, id)
		if e != nil {
			return e
		}
		if !b.Enabled {
			return revoked()
		}
		r, e := q.ExecContext(ctx, "UPDATE dingtalk_app_bot SET lease_token=?,lease_until=UTC_TIMESTAMP(3)+INTERVAL 30 SECOND,connection_status='connecting' WHERE app_id=? AND (lease_until IS NULL OR lease_until<UTC_TIMESTAMP(3))", token, id)
		if e != nil {
			return e
		}
		n, e := r.RowsAffected()
		if e == nil && n != 1 {
			return revoked()
		}
		b.Token = token
		return e
	})
	if e != nil {
		pause(ctx, 3*time.Second)
		return
	}
	run, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { s.connect(run, b, log) })
	wg.Go(func() {
		for run.Err() == nil {
			busy, e := s.step(run, b)
			if e != nil && run.Err() == nil {
				log.Warn("DingTalk work deferred", "app", id, "code", safeCode(e))
			}
			if !busy || e != nil {
				pause(run, time.Second)
			}
		}
	})
	for pause(ctx, 5*time.Second) {
		e = s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
			fresh, e := lockBot(ctx, q, id)
			if e != nil {
				return e
			}
			if !fresh.Enabled || fresh.Token != token || fresh.Binding != b.Binding || fresh.Credentials != b.Credentials {
				return revoked()
			}
			_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_bot SET lease_until=UTC_TIMESTAMP(3)+INTERVAL 30 SECOND WHERE app_id=? AND lease_token=?", id, token)
			return e
		})
		if e != nil {
			break
		}
	}
	cancel()
	wg.Wait()
	end, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	_ = s.work(end, func(_ identity.Tx, q *sqlx.Tx) error {
		_, e := q.ExecContext(end, "UPDATE dingtalk_app_bot SET lease_token=NULL,lease_until=NULL,connection_status='offline' WHERE app_id=? AND lease_token=?", id, token)
		return e
	})
}
func (s *Service) connect(ctx context.Context, b bot, log *slog.Logger) {
	status := func(value string, code *string) error {
		return s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
			_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_bot SET connection_status=?,last_error_code=?,last_connected_at=IF(?='online',UTC_TIMESTAMP(3),last_connected_at) WHERE app_id=? AND lease_token=?", value, code, value, b.ID, b.Token)
			return e
		})
	}
	for ctx.Err() == nil {
		c, e := s.credential(b)
		if e == nil {
			e = s.Transport.stream(ctx, c, func() error { return status("online", nil) }, func(m message) error {
				err := s.receive(ctx, b, m)
				if err != nil {
					log.Warn("DingTalk callback not accepted", "app", b.ID, "code", safeCode(err))
				}
				return err
			})
		}
		if ctx.Err() != nil {
			return
		}
		code := "STREAM_DISCONNECTED"
		if e != nil {
			code = "STREAM_CONNECT_FAILED"
		}
		_ = status("reconnecting", &code)
		pause(ctx, 5*time.Second)
	}
}
func safeCode(e error) string {
	var h *httpx.Error
	if errors.As(e, &h) {
		return h.Code
	}
	return "CHANNEL_UNAVAILABLE"
}
func (s *Service) step(ctx context.Context, b bot) (bool, error) {
	var i incoming
	var commits []agentcore.CommitReceipt
	var img *imagePart
	var send *outgoing
	err := s.work(ctx, func(tx identity.Tx, q *sqlx.Tx) error {
		img = nil
		send = nil
		commits = nil
		i = incoming{}
		fresh, e := lockBot(ctx, q, b.ID)
		if e != nil {
			return e
		}
		if fresh.Token != b.Token || !fresh.Enabled || fresh.Binding != b.Binding || fresh.Credentials != b.Credentials {
			return revoked()
		}
		// An interrupted submission may already have reached the provider.
		_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_reply r JOIN dingtalk_app_inbox i ON i.id=r.inbox_id SET r.status='unknown',r.error_code='SEND_UNCONFIRMED' WHERE i.app_id=? AND r.status='sending' AND r.lease_until<UTC_TIMESTAMP(3)", b.ID)
		if e != nil {
			return e
		}
		var reply outgoing
		e = q.GetContext(ctx, &reply, `SELECT r.id,r.inbox_id,r.body_text,r.attempt_count
    FROM dingtalk_app_reply r JOIN dingtalk_app_inbox i ON i.id=r.inbox_id
    WHERE i.app_id=? AND r.status='pending' AND r.next_attempt_at<=UTC_TIMESTAMP(3)
      AND NOT EXISTS(SELECT 1 FROM dingtalk_app_reply p WHERE p.inbox_id=r.inbox_id AND p.part_no<r.part_no AND p.status<>'accepted')
    ORDER BY r.id LIMIT 1`, b.ID)
		if e == nil {
			if e = q.GetContext(ctx, &i, inboxSelect+" WHERE id=? FOR UPDATE", reply.Inbox); e != nil {
				return e
			}
			if e = verifyRoute(ctx, q, fresh, i); e != nil {
				return discardRevoked(ctx, q, i, e)
			}
			reply.Token = cryptox.ID()
			_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='sending',lease_token=?,lease_until=UTC_TIMESTAMP(3)+INTERVAL 90 SECOND,attempt_count=attempt_count+1 WHERE id=?", reply.Token, reply.ID)
			send = &reply
			return e
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		e = q.GetContext(ctx, &i, inboxSelect+` WHERE app_id=? AND (
    (status IN ('received','waiting') AND next_check_at<=UTC_TIMESTAMP(3))
    OR (status='replying' AND (
      EXISTS(SELECT 1 FROM dingtalk_app_reply r WHERE r.inbox_id=dingtalk_app_inbox.id AND r.status IN ('unknown','failed'))
      OR NOT EXISTS(SELECT 1 FROM dingtalk_app_reply r WHERE r.inbox_id=dingtalk_app_inbox.id AND r.status IN ('pending','sending'))
    )))
    AND (status<>'received' OR NOT EXISTS(
      SELECT 1 FROM dingtalk_app_inbox p WHERE p.session_mapping_id=dingtalk_app_inbox.session_mapping_id
        AND p.session_generation=dingtalk_app_inbox.session_generation AND p.id<dingtalk_app_inbox.id AND p.status='received'
    ))
    ORDER BY COALESCE(next_check_at,received_at),id LIMIT 1 FOR UPDATE`, b.ID)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		if e = verifyRoute(ctx, q, fresh, i); e != nil {
			return discardRevoked(ctx, q, i, e)
		}
		if i.Status == "replying" {
			_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='skipped' WHERE inbox_id=? AND status='pending'", i.ID)
			if e != nil {
				return e
			}
			return finish(ctx, q, i, "done")
		}
		if i.Status == "waiting" {
			body, event, e := agents.ChannelReply(tx, i.ID, i.Session, i.Input)
			if e != nil {
				return e
			}
			if event != 0 {
				return queueReply(ctx, q, i.ID, "answer", body, &event)
			}
			return delay(ctx, q, i.ID)
		}
		var sid uint64
		e = q.GetContext(ctx, &sid, "SELECT COALESCE(agent_session_id,0) FROM dingtalk_app_session WHERE id=?", i.Mapping)
		if e != nil {
			return e
		}
		v, e := s.Agents.ChannelSession(tx, fresh.Agent, sid, b.ID)
		if e != nil {
			return e
		}
		i.Session = v.ID
		if sid == 0 {
			if _, e = q.ExecContext(ctx, "UPDATE dingtalk_app_session SET agent_session_id=? WHERE id=?", v.ID, i.Mapping); e != nil {
				return e
			}
		}
		parts := []imagePart{}
		e = q.SelectContext(ctx, &parts, "SELECT id,ordinal,COALESCE(download_code_ciphertext,'') code,status,COALESCE(agent_attachment_id,0) attachment FROM dingtalk_app_inbox_attachment WHERE inbox_id=? ORDER BY ordinal", i.ID)
		if e != nil {
			return e
		}
		var refs []agentcore.FileRef
		var keys []string
		for _, p := range parts {
			if p.Status == "pending" {
				attachment, operation, err := agents.ChannelUploadReceipt(tx, v, p.ID, i.Mode == "workspace_upload")
				if err != nil {
					return err
				}
				if attachment != nil || operation != nil {
					return markImageReady(ctx, q, p.ID, attachment, operation)
				}
				img = &p
				return delay(ctx, q, i.ID)
			}
			if i.Mode == "workspace_upload" {
				keys = append(keys, (agents.ChannelUpload{PartID: p.ID}).Key())
			} else {
				refs = append(refs, agentcore.FileRef{Kind: "attachment", ID: agentcore.ID(p.Attachment)})
			}
		}
		input, c, e := s.Agents.ChannelInput(tx, v, b.ID, i.ID, i.Body, refs, keys)
		if e != nil {
			return e
		}
		commits = c
		_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET agent_session_id=?,agent_input_id=?,status='waiting',next_check_at=UTC_TIMESTAMP(3) WHERE id=?", v.ID, input, i.ID)
		return e
	})
	if err != nil {
		var h *httpx.Error
		if i.ID != 0 && errors.As(err, &h) {
			return true, s.failure(ctx, b, i, h.Code)
		}
		return false, err
	}
	for _, c := range commits {
		if s.Agents.Committed != nil {
			s.Agents.Committed(ctx, c)
		}
	}
	if send != nil {
		return true, s.submit(ctx, b, i, *send)
	}
	if img != nil {
		return true, s.importImage(ctx, b, i, *img)
	}
	return i.ID != 0, nil
}
func delay(ctx context.Context, q *sqlx.Tx, id uint64) error {
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET next_check_at=UTC_TIMESTAMP(3)+INTERVAL 1 SECOND WHERE id=?", id)
	return e
}
func finish(ctx context.Context, q *sqlx.Tx, i incoming, state string) error {
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET status=?,next_check_at=NULL WHERE id=?", state, i.ID)
	if e != nil {
		return e
	}
	_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_session SET idle_since_at=UTC_TIMESTAMP(3) WHERE id=? AND session_generation=? AND NOT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE session_mapping_id=? AND session_generation=? AND status IN ('received','waiting','replying'))", i.Mapping, i.Generation, i.Mapping, i.Generation)
	return e
}
func discardRevoked(ctx context.Context, q *sqlx.Tx, i incoming, e error) error {
	if safeCode(e) != "CHANNEL_REVOKED" {
		return e
	}
	if _, e = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='skipped' WHERE inbox_id=? AND status='pending'", i.ID); e != nil {
		return e
	}
	if _, e = q.ExecContext(ctx, "UPDATE dingtalk_app_inbox_attachment SET download_code_ciphertext=NULL,status='skipped' WHERE inbox_id=? AND status='pending'", i.ID); e != nil {
		return e
	}
	return finish(ctx, q, i, "skipped")
}
func (s *Service) failure(ctx context.Context, b bot, i incoming, code string) error {
	return s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
		fresh, e := lockBot(ctx, q, b.ID)
		if e != nil {
			return e
		}
		if fresh.Token != b.Token {
			return revoked()
		}
		if e = verifyRoute(ctx, q, fresh, i); e != nil {
			return discardRevoked(ctx, q, i, e)
		}
		var state string
		if e = q.GetContext(ctx, &state, "SELECT status FROM dingtalk_app_inbox WHERE id=? FOR UPDATE", i.ID); e != nil {
			return e
		}
		if state != "received" && state != "waiting" {
			return nil
		}
		if _, e = q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET error_code=? WHERE id=?", code, i.ID); e != nil {
			return e
		}
		if _, e = q.ExecContext(ctx, "UPDATE dingtalk_app_inbox_attachment SET status='failed',download_code_ciphertext=NULL,error_code=? WHERE inbox_id=? AND status='pending'", code, i.ID); e != nil {
			return e
		}
		body := "助手未能完成本次请求，请联系应用管理员。"
		switch code {
		case "MODEL_CAPABILITY_UNSUPPORTED":
			body = "当前助手的模型不支持图片。"
		case "IMAGE_IMPORT_FAILED":
			body = "图片导入失败，请重新发送。"
		case "SANDBOX_NOT_CONFIGURED", "CLOUD_SPEC_NOT_CONFIGURED", "CLOUD_COMPUTER_BUSY":
			body = "当前会话的沙箱不可用，请稍后重试。"
		}
		return queueReply(ctx, q, i.ID, "notice", body, nil)
	})
}

type imagePart struct {
	ID, Ordinal, Attachment uint64
	Code, Status            string
}

func (s *Service) importImage(ctx context.Context, b bot, i incoming, p imagePart) error {
	guard := func(tx identity.Tx) error {
		q, e := db(tx)
		if e != nil {
			return e
		}
		fresh, e := lockBot(ctx, q, b.ID)
		if e != nil {
			return e
		}
		if fresh.Token != b.Token {
			return revoked()
		}
		return verifyRoute(ctx, q, fresh, i)
	}
	w := agents.ChannelUpload{AppID: b.ID, AgentID: b.Agent, SessionID: i.Session, PartID: p.ID, Guard: guard}
	if i.Mode == "workspace_upload" {
		if s.Cloud == nil {
			return s.failure(ctx, b, i, "SANDBOX_NOT_CONFIGURED")
		}
		ready, e := s.Cloud.PrepareChannelWorkspace(ctx, w)
		if e != nil {
			return s.failure(ctx, b, i, safeCode(e))
		}
		if !ready {
			return nil
		}
	}
	code, e := s.Cipher(fmt.Sprintf("dingtalk/app/%d/message/%d/%d", b.ID, i.ID, p.Ordinal), p.Code, false)
	if e != nil {
		return s.failure(ctx, b, i, "IMAGE_IMPORT_FAILED")
	}
	c, e := s.credential(b)
	if e != nil {
		return e
	}
	stream, e := s.Transport.download(ctx, c, code)
	if e != nil {
		return s.failure(ctx, b, i, "IMAGE_IMPORT_FAILED")
	}
	defer func() { _ = stream.Close() }()
	src := bufio.NewReader(stream)
	head, _ := src.Peek(512)
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}[http.DetectContentType(head)]
	if ext == "" {
		return s.failure(ctx, b, i, "IMAGE_IMPORT_FAILED")
	}
	name := fmt.Sprintf("dingtalk-%d-%d%s", i.ID, p.Ordinal+1, ext)
	var attachment, operation *uint64
	if i.Mode == "workspace_upload" {
		f, err := s.Cloud.ChannelWorkspace(ctx, w, name, src)
		e = err
		id := uint64(f.OperationID)
		operation = &id
	} else {
		id, err := s.Agents.ChannelImage(ctx, w, name, src)
		e = err
		attachment = &id
	}
	if e != nil {
		return s.failure(ctx, b, i, safeCode(e))
	}
	return s.work(ctx, func(tx identity.Tx, q *sqlx.Tx) error {
		if e := guard(tx); e != nil {
			return e
		}
		return markImageReady(ctx, q, p.ID, attachment, operation)
	})
}

func markImageReady(ctx context.Context, q *sqlx.Tx, id uint64, attachment, operation *uint64) error {
	_, e := q.ExecContext(ctx, `UPDATE dingtalk_app_inbox_attachment
    SET status='ready',download_code_ciphertext=NULL,agent_attachment_id=?,workspace_operation_id=?
    WHERE id=? AND status='pending'`, attachment, operation, id)
	return e
}

type outgoing struct {
	ID       uint64
	Inbox    uint64 `db:"inbox_id"`
	Body     string `db:"body_text"`
	Attempts int    `db:"attempt_count"`
	Token    string
}

func (s *Service) submit(ctx context.Context, b bot, i incoming, r outgoing) error {
	c, e := s.credential(b)
	if e != nil {
		return e
	}
	target := i.Sender
	if i.Chat == "group" {
		target = i.Conversation
	}
	status, detail := "retry", "TOKEN_FAILED"
	token, tokenErr := s.Transport.token(ctx, c)
	if tokenErr == nil {
		var permitted bool
		e = s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
			permitted = false
			fresh, err := lockBot(ctx, q, b.ID)
			if err != nil {
				return err
			}
			if fresh.Token != b.Token || fresh.Credentials != b.Credentials {
				return revoked()
			}
			if err = verifyRoute(ctx, q, fresh, i); err != nil {
				if safeCode(err) != "CHANNEL_REVOKED" {
					return err
				}
				if _, err = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='skipped',lease_until=NULL,lease_token=NULL WHERE id=? AND lease_token=? AND status='sending'", r.ID, r.Token); err != nil {
					return err
				}
				return discardRevoked(ctx, q, i, revoked())
			}
			return q.GetContext(ctx, &permitted, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_reply WHERE id=? AND lease_token=? AND status='sending' AND lease_until>=UTC_TIMESTAMP(3))", r.ID, r.Token)
		})
		if e != nil || !permitted {
			return e
		}
		status, detail = s.Transport.send(ctx, c, token, i.Chat, target, r.Body)
	}
	var receipt, code *string
	if status == "accepted" {
		receipt = &detail
	} else {
		code = &detail
	}
	if status == "retry" {
		status = "pending"
		if r.Attempts >= 5 {
			status = "failed"
		}
	}
	return s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
		_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status=?,provider_receipt=?,error_code=?,accepted_at=IF(?='accepted',UTC_TIMESTAMP(3),NULL),lease_until=NULL,lease_token=NULL,next_attempt_at=TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(3)) WHERE id=? AND lease_token=? AND status='sending'", status, receipt, code, status, 1<<min(r.Attempts+1, 6), r.ID, r.Token)
		return e
	})
}
