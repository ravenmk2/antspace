package agents

import (
	"testing"
	"time"
)

func TestOverviewStarts(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ instant, day, week, month string }{
		{"2025-12-31T16:00:00Z", "2026-01-01", "2025-12-29", "2026-01-01"},
		{"2026-11-01T15:59:59Z", "2026-11-01", "2026-10-26", "2026-11-01"},
		{"2026-11-01T16:00:00Z", "2026-11-02", "2026-11-02", "2026-11-01"},
	} {
		now, err := time.Parse(time.RFC3339, tc.instant)
		if err != nil {
			t.Fatal(err)
		}
		day, week, month := overviewStarts(now.In(loc))
		for i, got := range []time.Time{day, week, month} {
			wantDate := []string{tc.day, tc.week, tc.month}[i]
			if got.Format(time.DateTime) != wantDate+" 00:00:00" || got.Location() != loc {
				t.Errorf("%s: got %v, want %s at local midnight", tc.instant, got, wantDate)
			}
		}
	}
}
