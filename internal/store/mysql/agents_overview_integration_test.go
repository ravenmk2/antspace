package mysql

import (
	"testing"
	"time"

	core "github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modelcore"
	a "github.com/ravenmk2/antspace/internal/modules/agents"
)

func runtimeOverview(t *testing.T, f *agentIntegrationFixture, agent uint64) {
	ctx, svc, raw := f.Context, f.Agents, f.AdminToken
	stats := func() a.OverviewStats {
		t.Helper()
		res, err := svc.OverviewStats(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		return res.Data.(a.OverviewStats)
	}
	sessions := func(failed bool) a.OverviewSessions {
		t.Helper()
		res, err := svc.OverviewSessions(ctx, raw, a.OverviewQuery{ActivePage: 1, RecentPage: 1, FailedOnly: failed})
		if err != nil {
			t.Fatal(err)
		}
		return res.Data.(a.OverviewSessions)
	}
	before := stats()
	id := runtimeSession(t, f, agent).Configuration.ID
	first := runtimeClaim(t, f, id, "private overview title")
	if stats().Today.Calls != before.Today.Calls {
		t.Fatal("counted a model request before the first attempt")
	}
	live := sessions(false)
	if live.ActiveTotal < 1 || len(live.Active) == 0 || live.Active[0].SessionID != id || live.Active[0].Title == nil || live.Active[0].AgentName == "" {
		t.Fatalf("active session: %+v", live)
	}
	runtimeAttempt(t, f, first, 1, modelcore.Message{Role: "assistant", Content: "ok"})
	if _, err := svc.EndRoot(ctx, first.Ref, core.RunEnd{Status: core.Failed, Reason: "EXECUTION_FAILED"}); err != nil {
		t.Fatal(err)
	}
	failed := sessions(true)
	if len(failed.Recent) == 0 || failed.Recent[0].SessionID != id || failed.Recent[0].Status != "failed" {
		t.Fatalf("failed session: %+v", failed)
	}
	second := runtimeClaim(t, f, id, "follow up")
	for _, row := range sessions(true).Recent {
		if row.SessionID == id {
			t.Fatal("stale failure shown while another turn is running")
		}
	}
	runtimeAttempt(t, f, second, 1, modelcore.Message{Role: "assistant", Content: "done"})
	runtimeEnd(t, f, second)
	recent := sessions(false)
	if len(recent.Recent) == 0 || recent.Recent[0].RunID != uint64(second.Ref.RunID) || recent.Recent[0].Status != "succeeded" {
		t.Fatalf("latest run: %+v", recent)
	}
	for _, row := range recent.Recent[1:] {
		if row.SessionID == id {
			t.Fatal("duplicate session")
		}
	}
	after := stats()
	if after.Today.Calls != before.Today.Calls+2 || after.Week.Calls != before.Week.Calls+2 || after.Month.Calls != before.Month.Calls+2 {
		t.Fatal("expected both model requests in the same session", before, after)
	}
	tx, err := f.Store.db.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	repo := &agentsTx{ctx: ctx, tx: tx}
	masked, err := repo.OverviewSessions(999999, a.OverviewQuery{ActivePage: 1, RecentPage: 1})
	if err != nil || len(masked.Recent) == 0 || masked.Recent[0].SessionID != id || masked.Recent[0].Title != nil {
		t.Fatal("private title exposed", masked, err)
	}
	// Move just this fixture into a controlled week spanning a month boundary.
	start := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err = tx.ExecContext(ctx, "UPDATE agent_model_call SET created_at=? WHERE run_id=?", start.Add(-time.Hour), uint64(first.Ref.RunID)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "UPDATE agent_model_call SET created_at=? WHERE run_id=?", start, uint64(second.Ref.RunID)); err != nil {
		t.Fatal(err)
	}
	totals, err := repo.OverviewUsage(start, start.AddDate(0, 0, -2), start, start.Add(time.Hour))
	if err != nil || totals.Today.Calls != 1 || totals.Week.Calls != 2 || totals.Month.Calls != 1 ||
		totals.Today.Input == nil || *totals.Today.Input != "20" || totals.Week.Output == nil || *totals.Week.Output != "20" {
		t.Fatal("boundary totals", totals, err)
	}
}
