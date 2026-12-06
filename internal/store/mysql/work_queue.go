package mysql

import (
	"time"

	"github.com/ravenmk2/antspace/internal/platform/workqueue"
)

// A committed enqueue that races discovery remains buffered until the worker waits.
// Each queue has a single worker and rescans the database after any notification.
func notifyWorker(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (t *identityTx) pollWork(ch <-chan struct{}, query string) (workqueue.Poll, error) {
	var rows []struct {
		ID     uint64
		WaitUS int64 `db:"wait_us"`
	}
	start := time.Now()
	err := t.tx.SelectContext(t.ctx, &rows, query, workqueue.IdleInterval.Microseconds())
	if err != nil {
		return workqueue.Poll{}, err
	}
	delay := workqueue.IdleInterval
	poll := workqueue.Poll{Changed: ch}
	for _, row := range rows {
		if row.WaitUS == 0 {
			poll.IDs = append(poll.IDs, row.ID)
		} else {
			delay = min(delay, time.Duration(row.WaitUS)*time.Microsecond)
		}
	}
	poll.After = max(workqueue.ActiveInterval, delay-time.Since(start))
	if len(poll.IDs) > 0 {
		poll.After = workqueue.ActiveInterval
	}
	return poll, nil
}
