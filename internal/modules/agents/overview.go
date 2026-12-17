package agents

import (
	"context"
	"time"

	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/modules/settings"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type UsageReason struct {
	Code       string `json:"code"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Count      uint64 `json:"count"`
}

type OverviewPeriod struct {
	CostSummary
	Start      string        `json:"start"`
	End        string        `json:"end"`
	Input      *string       `db:"input_tokens" json:"input_tokens"`
	Output     *string       `db:"output_tokens" json:"output_tokens"`
	Calls      uint64        `db:"calls" json:"model_call_count"`
	Incomplete uint64        `db:"incomplete" json:"incomplete_call_count"`
	Pending    uint64        `db:"-" json:"pending_call_count"`
	Reasons    []UsageReason `db:"-" json:"missing_usage_reasons"`
}

type OverviewStats struct {
	GeneratedAt time.Time      `json:"generated_at"`
	Timezone    string         `json:"timezone"`
	Today       OverviewPeriod `db:"today" json:"today"`
	Week        OverviewPeriod `db:"week" json:"week"`
	Month       OverviewPeriod `db:"month" json:"month"`
}

type OverviewSession struct {
	SessionID  uint64     `db:"session_id" json:"session_id,string"`
	Title      *string    `db:"title" json:"title"`
	AgentID    uint64     `db:"agent_id" json:"agent_id,string"`
	AgentName  string     `db:"agent_name" json:"agent_name"`
	AgentType  string     `db:"agent_type" json:"agent_type"`
	RunID      uint64     `db:"run_id" json:"run_id,string"`
	Status     string     `db:"status" json:"status"`
	Reason     *string    `db:"end_reason" json:"reason_code"`
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
	StartedAt  *time.Time `db:"started_at" json:"started_at"`
	FinishedAt *time.Time `db:"finished_at" json:"finished_at"`
}

const OverviewPageSize = 10

type OverviewQuery struct {
	ActivePage, RecentPage int
	FailedOnly             bool
}

type OverviewSessions struct {
	GeneratedAt time.Time         `json:"generated_at"`
	Active      []OverviewSession `json:"active"`
	ActiveTotal int               `json:"active_total"`
	MoreActive  bool              `json:"more_active"`
	Recent      []OverviewSession `json:"recent"`
	MoreRecent  bool              `json:"more_recent"`
}

type overviewRepository interface {
	OverviewUsage(today, week, month, until time.Time) (OverviewStats, error)
	OverviewSessions(userID uint64, q OverviewQuery) (OverviewSessions, error)
}

func overviewFor(tx identity.Tx) (overviewRepository, error) {
	r, err := observationsFor(tx)
	if err != nil {
		return nil, err
	}
	v, ok := r.(overviewRepository)
	if !ok {
		return nil, unavailable()
	}
	return v, nil
}

// Derive calendar boundaries in site time before converting query bounds to UTC.
func overviewStarts(now time.Time) (today, week, month time.Time) {
	y, m, d := now.Date()
	today = time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	week = today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	month = time.Date(y, m, 1, 0, 0, 0, 0, now.Location())
	return
}

func (s *Service) OverviewStats(ctx context.Context, raw string) (*Result, error) {
	return s.access(ctx, raw, true, func(tx identity.Tx, _ Repository, _ *identity.Auth, out *Result) error {
		repo, err := overviewFor(tx)
		if err != nil {
			return err
		}
		entries, err := tx.Settings(false)
		if err != nil {
			return err
		}
		snap, err := settings.Parse(entries)
		if err != nil {
			return err
		}
		loc, err := time.LoadLocation(snap.Values.Timezone)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		today, week, month := overviewStarts(now.In(loc))
		// Persisted timestamps have millisecond precision. Include the current millisecond.
		stats, err := repo.OverviewUsage(today.UTC(), week.UTC(), month.UTC(), now.Truncate(time.Millisecond).Add(time.Millisecond))
		if err != nil {
			return err
		}
		stats.Today.normalizeCost()
		stats.Week.normalizeCost()
		stats.Month.normalizeCost()
		stats.GeneratedAt, stats.Timezone = now, snap.Values.Timezone
		stats.Today.Start = today.Format(time.DateOnly)
		stats.Today.End = stats.Today.Start
		stats.Week.Start, stats.Week.End = week.Format(time.DateOnly), week.AddDate(0, 0, 6).Format(time.DateOnly)
		stats.Month.Start, stats.Month.End = month.Format(time.DateOnly), month.AddDate(0, 1, -1).Format(time.DateOnly)
		out.Data = stats
		return nil
	})
}

func (s *Service) OverviewSessions(ctx context.Context, raw string, q OverviewQuery) (*Result, error) {
	if q.ActivePage < 1 || q.ActivePage > 1000000 {
		return nil, httpx.Invalid("active_page", "out_of_range")
	}
	if q.RecentPage < 1 || q.RecentPage > 1000000 {
		return nil, httpx.Invalid("recent_page", "out_of_range")
	}
	return s.access(ctx, raw, true, func(tx identity.Tx, _ Repository, auth *identity.Auth, out *Result) error {
		repo, err := overviewFor(tx)
		if err != nil {
			return err
		}
		sessions, err := repo.OverviewSessions(auth.User.ID, q)
		if err != nil {
			return err
		}
		sessions.GeneratedAt = time.Now().UTC()
		sessions.MoreActive = sessions.ActiveTotal > q.ActivePage*OverviewPageSize
		out.Data = sessions
		return nil
	})
}
