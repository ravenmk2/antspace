package agents

import (
	"testing"
	"time"
)

func TestCloudRecoveryCoalescesWithoutMovingDeadline(t *testing.T) {
	r := NewCloudRecovery()
	before := time.Now()
	r.Notify(41)
	id, due, ready := r.next(before)
	if id != 41 || ready || due.Before(before.Add(hostRecoveryGrace)) {
		t.Fatal("missing host recovery grace")
	}
	r.Notify(41)
	if id2, due2, ok := r.next(due.Add(-time.Nanosecond)); id2 != id || !due2.Equal(due) || ok {
		t.Fatal("duplicate event changed deadline")
	}
	if id2, _, ok := r.next(due); !ok || id2 != id {
		t.Fatal("missed deadline")
	}
	if _, next, ok := r.next(due.Add(time.Hour)); ok || !next.IsZero() {
		t.Fatal("unexpected recurring wakeup")
	}
}
