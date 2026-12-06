package app

import (
	"context"
	"sync/atomic"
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
		var calls atomic.Int32
		go runMaintenanceQueue(ctx, signal, time.Minute, func(context.Context) bool {
			n := calls.Add(1)
			if n == 2 {
				// A second commit races the in-progress discovery.
				signal.Notify()
				signal.Notify()
			}
			return n == 3
		})
		check := func(want int32) {
			t.Helper()
			synctest.Wait()
			if got := calls.Load(); got != want {
				t.Fatalf("got %d scans, want %d", got, want)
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
