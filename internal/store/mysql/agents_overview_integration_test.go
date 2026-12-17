package mysql

import (
	"testing"
	"time"

	core "github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modelcore"
	a "github.com/ravenmk2/antspace/internal/modules/agents"
	m "github.com/ravenmk2/antspace/internal/modules/models"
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
	modelID := uint64(first.Model.DefinitionID)
	changePrice := func(price m.Field[m.Pricing]) {
		t.Helper()
		current, err := f.Models.GetDefinition(ctx, raw, modelID)
		if err != nil {
			t.Fatal(err)
		}
		updated, err := f.Models.PatchDefinition(ctx, raw, modelID, current.Tag, m.DefinitionPatch{Pricing: price})
		if err != nil {
			t.Fatal(err)
		}
		if updated.Tag == current.Tag || updated.Data.(*m.Definition).ConfigVersion != current.Data.(*m.Definition).ConfigVersion {
			t.Fatal("price must change the edit version without invalidating the route")
		}
	}
	changePrice(m.Field[m.Pricing]{Set: true, Value: m.Pricing{Currency: "CNY", Timezone: "UTC", Base: m.Rates{Input: "2", Output: "6"}}})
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
	changePrice(m.Field[m.Pricing]{Set: true, Null: true})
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
	if after.Today.Priced != before.Today.Priced+1 || after.Today.Cost == nil || after.Today.Cost.Amount != "0.00010000" || after.Today.Cost.Currency != "CNY" {
		t.Fatalf("unexpected cost after removing price: %+v", after.Today)
	}
	from, to := time.Now().Add(-time.Hour).UTC(), time.Now().Add(time.Hour).UTC()
	report, err := svc.UsageReport(ctx, raw, a.UsageQuery{SessionID: id, GroupBy: "model", From: &from, To: &to})
	if err != nil {
		t.Fatal(err)
	}
	data := report.Data.(map[string]any)
	buckets := data["items"].([]a.UsageBucket)
	if len(buckets) != 1 {
		t.Fatalf("unexpected model buckets: %+v", buckets)
	}
	for _, totals := range []a.UsageTotals{data["totals"].(a.UsageTotals), buckets[0].Totals} {
		if totals.Calls != 2 || totals.Priced != 1 || totals.Cost == nil || totals.Cost.Amount != "0.00010000" {
			t.Fatalf("unexpected cost summary: %+v", totals)
		}
	}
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
	if err != nil || totals.Today.CNY != nil || totals.Week.CNY == nil || *totals.Week.CNY != "0.00010000" || totals.Month.Priced != 0 ||
		totals.Today.Calls != 1 || totals.Week.Calls != 2 || totals.Month.Calls != 1 ||
		totals.Today.Input == nil || *totals.Today.Input != "20" || totals.Week.Output == nil || *totals.Week.Output != "20" {
		t.Fatal("boundary totals", totals, err)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_model_call c
 JOIN agent_event e ON e.session_id=c.session_id AND e.seq=c.response_event_seq
 SET c.status='failed',c.error_code='MODEL_REMOTE_SERVICE_ERROR',c.usage_completeness='unknown',
 c.input_tokens=NULL,c.output_tokens=NULL,c.estimated_cost=NULL,
 e.payload=JSON_SET(e.payload,'$.public.diagnostic',JSON_OBJECT('http_status',504))
 WHERE c.run_id=?`, uint64(first.Ref.RunID)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_model_call SET status='running',finished_at=NULL,
 usage_completeness='unknown',input_tokens=NULL,output_tokens=NULL WHERE run_id=?`, uint64(second.Ref.RunID)); err != nil {
		t.Fatal(err)
	}
	totals, err = repo.OverviewUsage(start, start.AddDate(0, 0, -2), start, start.Add(time.Hour))
	want := a.UsageReason{Code: "MODEL_REMOTE_SERVICE_ERROR", HTTPStatus: 504, Count: 1}
	if err != nil || totals.Week.Incomplete != 2 || totals.Week.Pending != 1 || len(totals.Week.Reasons) != 1 || totals.Week.Reasons[0] != want ||
		totals.Today.Pending != 1 || len(totals.Today.Reasons) != 0 || totals.Month.Input != nil {
		t.Fatal("usage breakdown", totals, err)
	}
	for state, run := range map[string]uint64{"missing": uint64(first.Ref.RunID), "pending": uint64(second.Ref.RunID)} {
		rows, total, err := repo.ModelCallPage(a.UsageQuery{SessionID: id, UsageState: state, Page: 1, PageSize: 20})
		if err != nil || total != 1 || len(rows) != 1 || *rows[0].RunID != run {
			t.Fatal("call filter", state, total, err)
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_model_call SET status='completed',usage_completeness='partial',input_tokens=0 WHERE run_id=?`, uint64(second.Ref.RunID)); err != nil {
		t.Fatal(err)
	}
	totals, err = repo.OverviewUsage(start, start, start, start.Add(time.Hour))
	if err != nil || totals.Today.Pending != 0 || len(totals.Today.Reasons) != 1 || totals.Today.Reasons[0].Code != "partial" || totals.Today.Input == nil || *totals.Today.Input != "0" {
		t.Fatal("partial usage without errors", totals, err)
	}
}
