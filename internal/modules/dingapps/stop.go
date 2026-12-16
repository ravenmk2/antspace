package dingapps

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
)

// Stop commands store their own correlation data in message_context. They
// never reach ChannelInput, even when recovered by a different worker.
type stopContext struct {
	RunID     uint64 `json:"run_id"`
	English   bool   `json:"english"`
	Cancelled int    `json:"cancelled"`
}

func stopText(english bool, zh, en string) string {
	if english {
		return en
	}
	return zh
}

func idleStop(english bool) string {
	return stopText(english, "ℹ️ 当前没有可停止的任务。", "ℹ️ No active task to stop.")
}

func (c stopContext) result(status agentcore.RunStatus) string {
	var text string
	switch status {
	case agentcore.Cancelled:
		text = stopText(c.English, "✅ 已停止当前任务。", "✅ The current task has stopped.")
	case agentcore.Succeeded, agentcore.WaitingInput:
		text = stopText(c.English, "ℹ️ 当前任务已结束。", "ℹ️ The task has already finished.")
	case agentcore.Interrupted:
		text = stopText(c.English, "⚠️ 当前任务已中断。", "⚠️ The task was interrupted.")
	case agentcore.Failed:
		text = stopText(c.English, "⚠️ 当前任务执行失败，已结束。", "⚠️ The task ended with an error.")
	case "":
		if c.Cancelled == 0 {
			return idleStop(c.English)
		}
		text = "✅ "
	default:
		text = stopText(c.English, "⚠️ 暂时无法确认任务是否已停止。", "⚠️ Unable to confirm whether the task has stopped.")
	}
	if c.Cancelled > 0 {
		if c.English {
			if status != "" {
				text += " "
			}
			if c.Cancelled == 1 {
				return text + "1 pending message cancelled."
			}
			return text + fmt.Sprintf("%d pending messages cancelled.", c.Cancelled)
		}
		text += fmt.Sprintf("已取消 %d 条待处理消息。", c.Cancelled)
	}
	return text
}

func (s *Service) stop(ctx context.Context, tx identity.Tx, q *sqlx.Tx, b bot, r route, agent, chatUser, id uint64, english bool) (agents.ChannelStopResult, error) {
	var result agents.ChannelStopResult
	var err error
	if r.Session != nil {
		result, err = s.Agents.ChannelStop(tx, agent, *r.Session, b.ID, chatUser)
		if err != nil {
			return result, err
		}
		if result.AlreadyStopping {
			return result, queueReply(ctx, tx, q, id, "notice", stopText(english, "⏳ 当前任务正在停止，请稍候。", "⏳ The task is already stopping. Please wait."), nil)
		}
	}
	c := stopContext{RunID: result.RunID, English: english}
	// Keep unrelated completed answers intact. The bot and session locks
	// serialize receipt, admission, and cancellation at this command's ID.
	var prior []struct {
		ID     uint64
		Queued bool
	}
	err = q.SelectContext(ctx, &prior, `SELECT i.id, (i.status='received' OR a.status='cancelled') queued
		FROM dingtalk_app_inbox i LEFT JOIN agent_input a ON a.id=i.agent_input_id AND a.session_id=i.agent_session_id
		WHERE i.session_mapping_id=? AND i.session_generation=? AND i.id<? AND
		(i.status='received' OR (i.status='waiting' AND
			(a.claimed_run_id=? OR (a.status='cancelled' AND a.end_reason='user_stopped')))) FOR UPDATE`, r.ID, r.Generation, id, c.RunID)
	if err != nil {
		return result, err
	}
	ids := make([]uint64, 0, len(prior))
	for _, p := range prior {
		if p.Queued {
			c.Cancelled++
		}
		ids = append(ids, p.ID)
	}
	if err = skipInbox(ctx, q, ids...); err != nil {
		return result, err
	}
	if c.RunID == 0 {
		return result, queueReply(ctx, tx, q, id, "notice", c.result(""), nil)
	}
	data, err := json.Marshal(c)
	if err != nil {
		return result, err
	}
	_, err = q.ExecContext(ctx, `UPDATE dingtalk_app_inbox SET message_context=?,agent_session_id=?,status='waiting' WHERE id=?`, data, *r.Session, id)
	if err != nil {
		return result, err
	}
	progress := stopText(english, "⏳ 正在停止当前任务……", "⏳ Stopping the current task…")
	_, err = q.ExecContext(ctx, `INSERT INTO dingtalk_app_reply(inbox_id,part_no,reply_kind,body_text,status,next_attempt_at)
		VALUES(?,1,'stopping',?,'pending',UTC_TIMESTAMP(3)+INTERVAL 1 SECOND)`, id, progress)
	return result, err
}

// The original run's deadline survives retries and restarts. Allow the
// runtime five seconds to publish its terminal event after the stop grace.
func advanceStop(ctx context.Context, tx identity.Tx, q *sqlx.Tx, i incoming) (bool, error) {
	var c stopContext
	if err := json.Unmarshal(i.MessageContext, &c); err != nil {
		return false, err
	}
	status, deadline, err := agents.ChannelRunState(tx, i.Session, c.RunID)
	if err != nil {
		return false, err
	}
	if status.Active() && deadline != nil && time.Now().Before(deadline.Add(5*time.Second)) {
		_, err = q.ExecContext(ctx, "UPDATE dingtalk_app_inbox SET next_check_at=? WHERE id=?", deadline.Add(5*time.Second), i.ID)
		return false, err
	}
	if _, err = q.ExecContext(ctx, "UPDATE dingtalk_app_reply SET status='skipped' WHERE inbox_id=? AND reply_kind='stopping' AND status='pending'", i.ID); err != nil {
		return false, err
	}
	return true, queueReply(ctx, tx, q, i.ID, "notice", c.result(status), nil)
}
