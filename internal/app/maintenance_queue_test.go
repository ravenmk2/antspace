package app

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ravenmk2/antspace/internal/platform/workqueue"
)

func TestMaintenanceQueueWakesAndDrainsBeforeIdling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		signal := make(workqueue.Signal, 1)
		var calls int
		go runMaintenanceQueue(ctx, signal, time.Minute, func(context.Context) bool {
			calls++
			if calls == 2 {
				// A second commit races the in-progress discovery.
				signal.Notify()
				signal.Notify()
			}
			return calls == 3
		})
		check := func(want int) {
			t.Helper()
			synctest.Wait()
			if calls != want {
				t.Fatalf("got %d scans, want %d", calls, want)
			}
		}
		check(1)
		time.Sleep(30 * time.Second)
		check(1)
		signal.Notify()
		check(3)
		time.Sleep(time.Second)
		check(4)
		time.Sleep(time.Minute)
		check(5)
		cancel()
		time.Sleep(time.Minute)
		check(5)
	})
}
