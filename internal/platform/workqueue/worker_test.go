package workqueue

import (
	"context"
	"testing"
	"time"
)

func TestRunKeepsCommitRacingScan(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	changed := make(Signal, 1)
	started, release, second, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		scans := 0
		Run(ctx, func() Signal { return changed }, func(ctx context.Context) (time.Duration, error) {
			scans++
			switch scans {
			case 1:
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
			case 2:
				close(second)
			}
			return AuditInterval, nil
		}, func(err error) { t.Error(err) })
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("startup scan missing")
	}
	changed.Notify()
	changed.Notify()
	close(release)
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Fatal("commit during scan was lost")
	}
}
