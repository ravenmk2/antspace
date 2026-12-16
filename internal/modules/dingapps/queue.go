package dingapps

import (
	"context"
	"log/slog"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/workqueue"
)

type botWorker struct {
	changed workqueue.Signal
	// waiting and dirty are protected by Service.workerMu.
	waiting map[uint64]bool
	dirty   map[uint64]bool
}

func (s *Service) configSignal() workqueue.Signal {
	s.configOnce.Do(func() { s.configChanged = make(workqueue.Signal, 1) })
	return s.configChanged
}
func (s *Service) attachWorker(id uint64) *botWorker {
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	w := &botWorker{changed: make(workqueue.Signal, 1), dirty: make(map[uint64]bool)}
	if s.workers == nil {
		s.workers = make(map[uint64]*botWorker)
	}
	s.workers[id] = w
	return w
}
func (s *Service) detachWorker(id uint64, w *botWorker) {
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	if s.workers[id] == w {
		delete(s.workers, id)
	}
}
func (s *Service) wakeInbox(appID uint64, routesChanged bool) {
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	for id, w := range s.workers {
		if appID != 0 && id != appID {
			continue
		}
		if routesChanged {
			for session := range w.waiting {
				w.dirty[session] = true
			}
		}
		w.changed.Notify()
	}
}

func (s *Service) AgentCommitted(r agentcore.CommitReceipt) {
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	for _, v := range r.Ranges {
		id := uint64(v.SessionID)
		for _, w := range s.workers {
			if w.waiting[id] {
				w.dirty[id] = true
				w.changed.Notify()
			}
		}
	}
}
func (s *Service) runBotQueue(ctx context.Context, b bot, w *botWorker, log *slog.Logger) {
	workqueue.Run(ctx, func() workqueue.Signal { return w.changed }, func(ctx context.Context) (time.Duration, error) {
		if err := s.refreshReplies(ctx, b, w); err != nil {
			return 0, err
		}
		busy, err := s.step(ctx, b, log)
		if busy || err != nil {
			return 0, err
		}
		return s.nextBotWork(ctx, b, w)
	}, func(err error) { log.Warn("DingTalk work deferred", "app", b.ID, "code", safeCode(err)) })
}
func (s *Service) refreshReplies(ctx context.Context, b bot, w *botWorker) error {
	s.workerMu.Lock()
	dirty := w.dirty
	w.dirty = make(map[uint64]bool)
	s.workerMu.Unlock()
	if len(dirty) == 0 {
		return nil
	}
	err := s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
		for session := range dirty {
			_, err := q.ExecContext(ctx, `UPDATE dingtalk_app_inbox i JOIN dingtalk_app_bot b ON b.app_id=i.app_id
    SET i.next_check_at=UTC_TIMESTAMP(3) WHERE i.app_id=? AND b.lease_token=? AND i.agent_session_id=? AND i.status='waiting'`, b.ID, b.Token, session)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.workerMu.Lock()
		for id := range dirty {
			w.dirty[id] = true
		}
		s.workerMu.Unlock()
	}
	return err
}

// Ordinary input must not enter the assistant queue until the previous
// stop settles. Run termination cancels all pending assistant inputs.
const inboxReady = `(status<>'received' OR NOT EXISTS(
      SELECT 1 FROM dingtalk_app_inbox p WHERE p.session_mapping_id=dingtalk_app_inbox.session_mapping_id
        AND p.session_generation=dingtalk_app_inbox.session_generation AND p.id<dingtalk_app_inbox.id
        AND (p.status='received' OR (p.status='waiting' AND p.command_name='stop'))
    ))`

func (s *Service) nextBotWork(ctx context.Context, b bot, w *botWorker) (time.Duration, error) {
	var ids []uint64
	var next *time.Time
	err := s.work(ctx, func(_ identity.Tx, q *sqlx.Tx) error {
		if err := q.SelectContext(ctx, &ids, "SELECT DISTINCT agent_session_id FROM dingtalk_app_inbox WHERE app_id=? AND status='waiting' AND agent_session_id IS NOT NULL", b.ID); err != nil {
			return err
		}
		return q.QueryRowxContext(ctx, `SELECT MIN(due) FROM (
   SELECT MIN(next_check_at) due FROM dingtalk_app_inbox WHERE app_id=? AND status IN ('waiting','received') AND `+inboxReady+`
   UNION ALL SELECT MIN(IF(r.status='pending',r.next_attempt_at,r.lease_until)) FROM dingtalk_app_reply r
   JOIN dingtalk_app_inbox i ON i.id=r.inbox_id WHERE i.app_id=? AND r.status IN ('pending','sending')
     AND NOT EXISTS(SELECT 1 FROM dingtalk_app_reply p WHERE p.inbox_id=r.inbox_id AND p.part_no<r.part_no AND p.status<>'accepted' AND p.reply_kind<>'stopping')) pending`, b.ID, b.ID).Scan(&next)
	})
	if err != nil {
		return 0, err
	}
	s.workerMu.Lock()
	waiting := make(map[uint64]bool, len(ids))
	for _, id := range ids {
		waiting[id] = true
		// Recheck after subscribing. A final answer may have raced the discovery query.
		if !w.waiting[id] {
			w.dirty[id] = true
			w.changed.Notify()
		}
	}
	w.waiting = waiting
	s.workerMu.Unlock()
	if next == nil {
		return workqueue.AuditInterval, nil
	}
	return max(time.Second, time.Until(*next)), nil
}
