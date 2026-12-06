// Package workqueue describes when durable queue workers should scan again.
package workqueue

import "time"

const ActiveInterval = 250 * time.Millisecond

// IdleInterval bounds discovery latency for writes from a different store instance.
const IdleInterval = 3 * time.Second

// Poll contains runnable IDs and the triggers for the next discovery pass.
type Poll struct {
	IDs     []uint64
	Changed <-chan struct{}
	After   time.Duration
}

// Signal coalesces committed changes for a single worker. A nil signal disables notifications.
type Signal chan struct{}

func (s Signal) Notify() {
	select {
	case s <- struct{}{}:
	default:
	}
}
