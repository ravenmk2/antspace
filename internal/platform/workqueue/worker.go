package workqueue

import (
	"context"
	"sync"
	"time"
)

// Kind identifies a durable queue with a single discovery worker per installation.
type Kind uint8

const (
	Titles Kind = iota
	Compactions
	Sandbox
	Cloud
	Workspace
	Files
	Candidates
	Deadlines
	queueCount
)

const AuditInterval = 5 * time.Minute

// Signals belongs to a store. The zero value is ready for use.
type Signals struct {
	once     sync.Once
	channels [queueCount]Signal
}

func (s *Signals) WorkSignal(k Kind) Signal {
	s.once.Do(func() {
		for i := range s.channels {
			s.channels[i] = make(Signal, 1)
		}
	})
	return s.channels[k]
}

func Watch(store any, k Kind) Signal {
	if s, ok := store.(interface{ WorkSignal(Kind) Signal }); ok {
		return s.WorkSignal(k)
	}
	return nil
}

type processingKey struct{}

// Processing prevents a worker from waking itself on its own maintenance writes.
func Processing(ctx context.Context, k Kind) context.Context {
	return context.WithValue(ctx, processingKey{}, k)
}
func IsProcessing(ctx context.Context, k Kind) bool {
	current, ok := ctx.Value(processingKey{}).(Kind)
	return ok && current == k
}

// Run scans at startup, after committed changes, and at the earliest persisted deadline.
// A buffered signal survives a commit racing discovery or the transition to sleep.
func Run(ctx context.Context, signal func() Signal, scan func(context.Context) (time.Duration, error), report func(error)) {
	for ctx.Err() == nil {
		changed := signal()
		delay, err := scan(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			report(err)
			delay = time.Second
		}
		timer := time.NewTimer(min(delay, AuditInterval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}
