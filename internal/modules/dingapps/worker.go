package dingapps

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ravenmk2/antspace/internal/platform/workqueue"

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
		changed := s.configSignal()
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
		wait := workqueue.AuditInterval
		if e != nil {
			wait = 2 * time.Second
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-changed:
			t.Stop()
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
	worker := s.attachWorker(id)
	defer s.detachWorker(id, worker)
	wg.Go(func() { s.runBotQueue(run, b, worker, log) })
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
	status := func(value, code string) error {
		if code != "" {
			log.Warn("DingTalk stream reconnecting", "app", b.ID, "code", code)
		}
		err := s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
			_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_bot SET connection_status=?,last_error_code=NULLIF(?,''),last_connected_at=IF(?='online',UTC_TIMESTAMP(3),last_connected_at) WHERE app_id=? AND lease_token=?", value, code, value, b.ID, b.Token)
			return e
		})
		if err != nil && ctx.Err() == nil {
			log.Warn("DingTalk stream status unavailable", "app", b.ID, "code", safeCode(err))
		}
		return err
	}
	c, err := s.credential(b)
	if err != nil {
		_ = status("offline", "STREAM_CREDENTIAL_FAILED")
		return
	}
	stream := s.Transport.newStream(c, status, func(ctx context.Context, m message) error {
		err := s.receive(ctx, b, m)
		if err != nil {
			log.Warn("DingTalk callback not accepted", "app", b.ID, "code", safeCode(err))
		}
		return err
	})
	stream.run(ctx)
}
func safeCode(e error) string {
	var h *httpx.Error
	if errors.As(e, &h) {
		return h.Code
	}
	return "CHANNEL_UNAVAILABLE"
}
func (s *Service) step(ctx context.Context, b bot, log *slog.Logger) (bool, error) {
	var i incoming
	var commits []agentcore.CommitReceipt
	var pending *attachmentPart
	var send *outgoing
	err := s.work(ctx, func(tx identity.Tx, q *sqlx.Tx) error {
		pending = nil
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
		_, e = q.ExecContext(ctx, `UPDATE dingtalk_app_reply r JOIN dingtalk_app_inbox i ON i.id=r.inbox_id
			SET r.status='unknown',r.error_code='SEND_UNCONFIRMED',
				i.status=IF(r.reply_kind='stopping' OR i.status='skipped',i.status,'replying'),
				i.next_check_at=IF(r.reply_kind='stopping',i.next_check_at,NULL)
			WHERE i.app_id=? AND r.status='sending' AND r.lease_until<UTC_TIMESTAMP(3)`, b.ID)
		if e != nil {
			return e
		}
		var reply outgoing
		e = q.GetContext(ctx, &reply, `SELECT r.id,r.inbox_id,r.reply_kind,r.body_text,r.attempt_count
    FROM dingtalk_app_reply r JOIN dingtalk_app_inbox i ON i.id=r.inbox_id
    WHERE i.app_id=? AND r.status='pending' AND r.next_attempt_at<=UTC_TIMESTAMP(3)
      AND NOT EXISTS(SELECT 1 FROM dingtalk_app_reply p WHERE p.inbox_id=r.inbox_id AND p.part_no<r.part_no AND p.status<>'accepted' AND p.reply_kind<>'stopping')
    ORDER BY r.id LIMIT 1`, b.ID)
		if e == nil {
			if e = q.GetContext(ctx, &i, inboxSelect+" WHERE id=? FOR UPDATE", reply.Inbox); e != nil {
				return e
			}
			if i.Status == "skipped" {
				_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='skipped' WHERE id=?", reply.ID)
				return e
			}
			if e = verifyRoute(ctx, tx, q, fresh, i); e != nil {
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
      EXISTS(SELECT 1 FROM dingtalk_app_reply r WHERE r.inbox_id=dingtalk_app_inbox.id AND r.status IN ('unknown','failed') AND r.reply_kind<>'stopping')
      OR NOT EXISTS(SELECT 1 FROM dingtalk_app_reply r WHERE r.inbox_id=dingtalk_app_inbox.id AND r.status IN ('pending','sending'))
    )))
    AND `+inboxReady+`
    ORDER BY COALESCE(next_check_at,received_at),id LIMIT 1 FOR UPDATE`, b.ID)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		if e = verifyRoute(ctx, tx, q, fresh, i); e != nil {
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
			if i.Command == "stop" {
				_, err := advanceStop(ctx, tx, q, i)
				return err
			}
			if i.ReplyMode == "per_step" {
				return queueNextStep(ctx, tx, q, i)
			}
			body, event, e := agents.ChannelReply(tx, i.ID, i.Session, i.Input)
			if e != nil {
				return e
			}
			if event != 0 {
				return queueReply(ctx, tx, q, i.ID, "answer", body, &event)
			}
			return delay(ctx, q, i.ID, workqueue.AuditInterval)
		}
		var sid uint64
		e = q.GetContext(ctx, &sid, "SELECT COALESCE(agent_session_id,0) FROM dingtalk_app_session WHERE id=?", i.Mapping)
		if e != nil {
			return e
		}
		v, e := s.Agents.ChannelSession(tx, i.Agent, sid, b.ID, i.ChatUser)
		if e != nil {
			return e
		}
		if v.ActiveRunID != nil {
			state, _, err := agents.ChannelRunState(tx, v.ID, *v.ActiveRunID)
			if err != nil {
				return err
			}
			if state == agentcore.Stopping {
				return httpx.E(409, "STOP_UNCONFIRMED", "任务仍在停止中")
			}
		}
		i.Session = v.ID
		if sid == 0 {
			if _, e = q.ExecContext(ctx, "UPDATE dingtalk_app_session SET agent_session_id=? WHERE id=?", v.ID, i.Mapping); e != nil {
				return e
			}
		}
		parts := []attachmentPart{}
		e = q.SelectContext(ctx, &parts, "SELECT id,ordinal,attachment_meta,COALESCE(download_code_ciphertext,'') code,status,COALESCE(agent_attachment_id,0) attachment FROM dingtalk_app_inbox_attachment WHERE inbox_id=? ORDER BY ordinal", i.ID)
		if e != nil {
			return e
		}
		var refs []agentcore.FileRef
		var keys []string
		for _, p := range parts {
			if err := p.resolveMeta(i.Mode); err != nil {
				return httpx.E(500, "INVALID_ATTACHMENT_META", "附件信息无效")
			}
			if p.Status == "pending" {
				attachment, operation, err := agents.ChannelUploadReceipt(tx, v, p.ID, p.meta.Mode == "workspace_upload")
				if err != nil {
					return err
				}
				if attachment != nil || operation != nil {
					return markAttachmentReady(ctx, q, p.ID, attachment, operation)
				}
				pending = &p
				return delay(ctx, q, i.ID, time.Second)
			}
			if p.meta.Mode == "workspace_upload" {
				keys = append(keys, (agents.ChannelUpload{PartID: p.ID}).Key())
			} else {
				refs = append(refs, agentcore.FileRef{Kind: "attachment", ID: agentcore.ID(p.Attachment)})
			}
		}
		var fields []agentcore.ContextField
		if len(i.MessageContext) > 0 && json.Unmarshal(i.MessageContext, &fields) != nil {
			return httpx.E(500, "INVALID_MESSAGE_CONTEXT", "消息上下文无效")
		}
		input, c, e := s.Agents.ChannelInput(tx, v, b.ID, i.ID, i.Body, fields, refs, keys)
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
			return true, s.failure(ctx, b, i, h.Code, h.Code, 0)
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
	if pending != nil {
		return true, s.importAttachment(ctx, b, i, *pending, log)
	}
	return i.ID != 0, nil
}
func queueNextStep(ctx context.Context, tx identity.Tx, q *sqlx.Tx, i incoming) error {
	step, err := agents.NextChannelStep(tx, i.ID, i.Session, i.Input, i.LastScannedSeq)
	if err != nil {
		return err
	}
	if step.Done {
		return closeReplies(ctx, q, i.ID)
	}
	if step.Seq == 0 {
		return delay(ctx, q, i.ID, workqueue.AuditInterval)
	}
	if strings.TrimSpace(step.Text) != "" {
		if err := appendReply(ctx, tx, q, i.ID, "answer", step.Text, &step.EventID); err != nil {
			return err
		}
	}
	_, err = q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET last_scanned_seq=? WHERE id=?", step.Seq, i.ID)
	return err
}
func delay(ctx context.Context, q *sqlx.Tx, id uint64, wait time.Duration) error {
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET next_check_at=TIMESTAMPADD(MICROSECOND,?,UTC_TIMESTAMP(3)) WHERE id=?", wait.Microseconds(), id)
	return e
}
func finish(ctx context.Context, q *sqlx.Tx, i incoming, state string) error {
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET status=?,next_check_at=NULL WHERE id=?", state, i.ID)
	if e != nil {
		return e
	}
	return markIdle(ctx, q, i)
}
func markIdle(ctx context.Context, q *sqlx.Tx, i incoming) error {
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app_session SET idle_since_at=COALESCE(idle_since_at,UTC_TIMESTAMP(3)) WHERE id=? AND session_generation=? AND NOT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE session_mapping_id=? AND session_generation=? AND status IN ('received','waiting','replying'))", i.Mapping, i.Generation, i.Mapping, i.Generation)
	return e
}
func discardRevoked(ctx context.Context, q *sqlx.Tx, i incoming, e error) error {
	if safeCode(e) != "CHANNEL_REVOKED" {
		return e
	}
	if e = skipInbox(ctx, q, i.ID); e != nil {
		return e
	}
	return markIdle(ctx, q, i)
}
func skipInbox(ctx context.Context, q *sqlx.Tx, ids ...uint64) error {
	if len(ids) == 0 {
		return nil
	}
	query, args, err := sqlx.In(`UPDATE dingtalk_app_inbox i
		LEFT JOIN dingtalk_app_reply r ON r.inbox_id=i.id AND r.status='pending'
		LEFT JOIN dingtalk_app_inbox_attachment a ON a.inbox_id=i.id AND a.status='pending'
		SET i.status='skipped',i.next_check_at=NULL,r.status='skipped',
			a.status='skipped',a.download_code_ciphertext=NULL
		WHERE i.id IN (?)`, ids)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, query, args...)
	return err
}
func (s *Service) failure(ctx context.Context, b bot, i incoming, code, noticeCode string, partID uint64) error {
	return s.work(ctx, func(tx identity.Tx, q *sqlx.Tx) error {
		fresh, e := lockBot(ctx, q, b.ID)
		if e != nil {
			return e
		}
		if fresh.Token != b.Token {
			return revoked()
		}
		if e = verifyRoute(ctx, tx, q, fresh, i); e != nil {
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
		if _, e = q.ExecContext(ctx, `UPDATE dingtalk_app_inbox_attachment SET status=IF(?=0 OR id=?,'failed','skipped'),
            download_code_ciphertext=NULL,error_code=IF(?=0 OR id=?, ?, NULL) WHERE inbox_id=? AND status='pending'`, partID, partID, partID, partID, code, i.ID); e != nil {
			return e
		}
		body := "助手未能完成本次请求，请联系应用管理员。"
		switch noticeCode {
		case "STOP_UNCONFIRMED":
			body = "⚠️ 上一任务仍在停止中，本条消息未处理，请稍后重发。"
		case "UPLOAD_TOO_LARGE":
			body = agents.WorkspaceUploadTooLarge().Message
		case "MODEL_CAPABILITY_UNSUPPORTED":
			body = "当前助手的模型不支持图片。"
		case "SANDBOX_NOT_CONFIGURED", "CLOUD_SPEC_NOT_CONFIGURED", "CLOUD_COMPUTER_BUSY":
			body = "当前会话的沙箱不可用，请稍后重试。"
		default:
			if partID != 0 {
				body = "图片导入失败，请重新发送。"
				if strings.HasPrefix(code, "FILE_") {
					body = "文件导入失败，请重新发送。"
				}
			}
		}
		return queueReply(ctx, tx, q, i.ID, "notice", body, nil)
	})
}

type attachmentPart struct {
	RawMeta                 []byte `db:"attachment_meta"`
	meta                    attachmentMeta
	ID, Ordinal, Attachment uint64
	Code, Status            string
}

func (s *Service) importAttachment(ctx context.Context, b bot, i incoming, p attachmentPart, log *slog.Logger) error {
	start := time.Now()
	var trace attachmentTrace
	fail := func(stage string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p.meta.Kind != "picture" {
			stage = "FILE_" + strings.TrimPrefix(stage, "IMAGE_")
		}
		trace.stage = stage
		trace.warn(log, b, i, p, start, err)
		return s.failure(ctx, b, i, stage, safeCode(err), p.ID)
	}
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
		var current bool
		if e = q.GetContext(ctx, &current, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE id=? AND status='received')", i.ID); e != nil {
			return e
		}
		if !current {
			return revoked()
		}
		return verifyRoute(ctx, tx, q, fresh, i)
	}
	w := agents.ChannelUpload{ChatUserID: i.ChatUser, AppID: b.ID, AgentID: i.Agent, SessionID: i.Session, PartID: p.ID, Guard: guard}
	if p.meta.Mode == "workspace_upload" {
		if s.Cloud == nil {
			return fail("IMAGE_WORKSPACE_PREPARE_FAILED", httpx.E(503, "SANDBOX_NOT_CONFIGURED", "沙箱不可用"))
		}
		ready, e := s.Cloud.PrepareChannelWorkspace(ctx, w)
		if e != nil {
			return fail("IMAGE_WORKSPACE_PREPARE_FAILED", e)
		}
		if !ready {
			return nil
		}
	}
	code, e := s.Cipher(fmt.Sprintf("dingtalk/app/%d/message/%d/%d", b.ID, i.ID, p.Ordinal), p.Code, false)
	if e != nil {
		return fail("IMAGE_CODE_DECRYPT_FAILED", e)
	}
	c, e := s.credential(b)
	if e != nil {
		return fail("IMAGE_CREDENTIAL_FAILED", e)
	}
	resp, e := s.Transport.download(ctx, c, code, &trace)
	if e != nil {
		return fail(trace.stage, e)
	}
	defer func() { _ = resp.Body.Close() }()
	if p.meta.Mode == "workspace_upload" && resp.ContentLength > agents.WorkspaceUploadMaxBytes {
		return fail("IMAGE_TOO_LARGE", agents.WorkspaceUploadTooLarge())
	}
	body := &attachmentBodyReader{Reader: resp.Body}
	src := bufio.NewReader(body)
	head, e := src.Peek(512)
	if e != nil && (!errors.Is(e, io.EOF) || len(head) == 0) {
		return fail("IMAGE_READ_FAILED", e)
	}
	trace.detected = mediaTypeForLog(http.DetectContentType(head))
	name := p.filename(i.ID, head, resp.Header.Get("Content-Type"))
	if name == "" {
		return fail("IMAGE_FORMAT_UNSUPPORTED", nil)
	}

	var attachment, operation *uint64
	trace.stage = "IMAGE_ATTACHMENT_WRITE_FAILED"
	if p.meta.Mode == "workspace_upload" {
		trace.stage = "IMAGE_WORKSPACE_WRITE_FAILED"
		f, err := s.Cloud.ChannelWorkspace(ctx, w, name, src)
		e = err
		id := uint64(f.OperationID)
		operation = &id
		trace.operation = id
	} else {
		id, err := s.Agents.ChannelImage(ctx, w, name, src)
		e = err
		attachment = &id
	}
	if readErr := body.failure.Load(); readErr != nil {
		return fail("IMAGE_READ_FAILED", *readErr)
	}
	if e != nil {
		return fail(trace.stage, e)
	}
	e = s.work(ctx, func(tx identity.Tx, q *sqlx.Tx) error {
		if e := guard(tx); e != nil {
			return e
		}
		return markAttachmentReady(ctx, q, p.ID, attachment, operation)
	})
	if e != nil && ctx.Err() == nil {
		trace.stage = "IMAGE_RECEIPT_FAILED"
		trace.warn(log, b, i, p, start, e)
	}
	return e
}

func markAttachmentReady(ctx context.Context, q *sqlx.Tx, id uint64, attachment, operation *uint64) error {
	_, e := q.ExecContext(ctx, `UPDATE dingtalk_app_inbox_attachment
    SET status='ready',download_code_ciphertext=NULL,agent_attachment_id=?,workspace_operation_id=?
    WHERE id=? AND status='pending'`, attachment, operation, id)
	return e
}

type outgoing struct {
	ID       uint64
	Inbox    uint64 `db:"inbox_id"`
	Kind     string `db:"reply_kind"`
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
	token, _, tokenErr := s.Transport.token(ctx, c)
	if tokenErr == nil {
		var permitted bool
		e = s.work(ctx, func(tx identity.Tx, q *sqlx.Tx) error {
			permitted = false
			fresh, err := lockBot(ctx, q, b.ID)
			if err != nil {
				return err
			}
			if fresh.Token != b.Token || fresh.Credentials != b.Credentials {
				return revoked()
			}
			if err = verifyRoute(ctx, tx, q, fresh, i); err != nil {
				if safeCode(err) != "CHANNEL_REVOKED" {
					return err
				}
				if _, err = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='skipped',lease_until=NULL,lease_token=NULL WHERE id=? AND lease_token=? AND status='sending'", r.ID, r.Token); err != nil {
					return err
				}
				return discardRevoked(ctx, q, i, revoked())
			}
			// Token acquisition can outlast a quick cancellation. Recheck the
			// exact target just before sending the provisional notice.
			var skipped bool
			if err = q.GetContext(ctx, &skipped, "SELECT status='skipped' FROM dingtalk_app_inbox WHERE id=?", i.ID); err != nil {
				return err
			}
			if !skipped && r.Kind == "stopping" {
				skipped, err = advanceStop(ctx, tx, q, i)
				if err != nil {
					return err
				}
			}
			if skipped {
				_, err = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='skipped',lease_until=NULL,lease_token=NULL WHERE id=? AND lease_token=? AND status='sending'", r.ID, r.Token)
				return err
			}
			return q.GetContext(ctx, &permitted, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_reply WHERE id=? AND lease_token=? AND status='sending' AND lease_until>=UTC_TIMESTAMP(3))", r.ID, r.Token)
		})
		if e != nil || !permitted {
			return e
		}
		status, detail = s.Transport.send(ctx, c, token, i.Chat, target, r)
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
		result, e := q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status=?,provider_receipt=?,error_code=?,accepted_at=IF(?='accepted',UTC_TIMESTAMP(3),NULL),lease_until=NULL,lease_token=NULL,next_attempt_at=TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(3)) WHERE id=? AND lease_token=? AND status='sending'", status, receipt, code, status, 1<<min(r.Attempts+1, 6), r.ID, r.Token)
		if e != nil || r.Kind == "stopping" || status != "failed" && status != "unknown" {
			return e
		}
		changed, e := result.RowsAffected()
		if e != nil || changed == 0 {
			return e
		}
		return closeReplies(ctx, q, i.ID)
	})
}
