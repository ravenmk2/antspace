package mysql

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	a "github.com/ravenmk2/antspace/internal/modules/agents"
)

func init() {
	agentIntegrationCases = append(agentIntegrationCases, struct {
		Name string
		Run  func(*testing.T, *agentIntegrationFixture)
	}{"observations and usage", agentObservationQueries})
}

func agentObservationQueries(t *testing.T, f *agentIntegrationFixture) {
	ctx, raw, svc := f.Context, f.AdminToken, f.Agents
	var session, run uint64
	if e := f.Store.db.QueryRowContext(ctx, "SELECT session_id,id FROM agent_run WHERE status='succeeded' ORDER BY id LIMIT 1").Scan(&session, &run); e != nil {
		t.Fatal(e)
	}
	if out, e := svc.ListRuns(ctx, raw, session, a.ObservationQuery{}); e != nil || out.Pagination.Total < 1 {
		t.Fatal("runs", e)
	}
	if _, e := svc.GetRun(ctx, raw, run); e != nil {
		t.Fatal("run detail", e)
	}
	if _, e := svc.ListChildren(ctx, raw, run, a.ObservationQuery{}); e != nil {
		t.Fatal("children", e)
	}
	if _, e := svc.ListToolCalls(ctx, raw, run, a.ObservationQuery{}); e != nil {
		t.Fatal("tools", e)
	}
	if _, e := svc.ListInteractions(ctx, raw, session, a.ObservationQuery{}); e != nil {
		t.Fatal("interactions", e)
	}
	if _, e := svc.History(ctx, raw, session, a.HistoryQuery{Limit: 1}); e != nil {
		t.Fatal("history", e)
	}
	if _, e := svc.Snapshot(ctx, raw, session, 20); e != nil {
		t.Fatal("snapshot", e)
	}
	if _, e := svc.WorkspaceAttentionSummary(ctx, raw); e != nil {
		t.Fatal("attention summary", e)
	}
	for _, kind := range []string{"response_required", "result_unviewed"} {
		if _, e := svc.WorkspaceAttention(ctx, raw, kind, a.ObservationQuery{}); e != nil {
			t.Fatal(kind, e)
		}
	}
	usage, e := svc.SessionUsage(ctx, raw, session)
	if e != nil {
		t.Fatal("session usage", e)
	}
	report := usage.Data.(a.SessionUsageReport)
	totals := report.UsageTotals
	if totals.Calls < 1 || totals.Completed < 1 || totals.Input == nil || totals.Output == nil || totals.CacheRead != nil {
		t.Fatalf("nullable usage: %+v", totals)
	}
	if report.Context.Window == 0 || report.Context.Input == nil || report.Cache.Calls == 0 || report.Cache.Covered != 0 || report.Cache.Read != nil {
		t.Fatalf("session context and unknown cache: %+v", report)
	}
	t.Run("weighted output speed", func(t *testing.T) { agentSpeedCoverage(t, f, session, run) })
	t.Run("paired cache coverage", func(t *testing.T) { agentCacheCoverage(t, f, session) })
	from, to := time.Now().UTC().Add(-24*time.Hour), time.Now().UTC().Add(time.Minute)
	for _, group := range []string{"day", "agent", "model", "provider", "agent_type"} {
		if _, e = svc.UsageReport(ctx, raw, a.UsageQuery{From: &from, To: &to, GroupBy: group}); e != nil {
			t.Fatal(group, e)
		}
	}
	for _, admin := range []bool{false, true} {
		out, e := svc.ModelCalls(ctx, raw, a.UsageQuery{RunID: run, Status: "succeeded"}, admin)
		if e != nil {
			t.Fatal("model metadata", e)
		}
		if out.Pagination.Total < 1 {
			t.Fatal("public succeeded filter lost completed call")
		}
		for _, row := range out.Data.([]map[string]any) {
			if row["status"] != "succeeded" {
				t.Fatal("internal model status leaked")
			}
		}
		encoded, e := json.Marshal(out.Data)
		if e != nil {
			t.Fatal(e)
		}
		for _, secret := range []string{"native", "执行完成", "connection_snapshot", "secret_ciphertext", "parameters"} {
			if strings.Contains(string(encoded), secret) {
				t.Fatal("metadata exposes model content", secret)
			}
		}
	}
	if _, e = svc.RunMetadata(ctx, raw, a.UsageQuery{}); e != nil {
		t.Fatal("run metadata", e)
	}
}

func agentCacheCoverage(t *testing.T, f *agentIntegrationFixture, session uint64) {
	tx, err := f.Store.db.BeginTxx(f.Context, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	repo := &agentsTx{ctx: f.Context, tx: tx}
	if _, err = tx.ExecContext(f.Context, "UPDATE agent_model_call SET input_tokens=NULL,cache_read_tokens=NULL WHERE session_id=?", session); err != nil {
		t.Fatal(err)
	}
	base, latest, _, err := repo.SessionUsageMetrics(session)
	if err != nil || latest == nil || base.Covered != 0 || base.Read != nil {
		t.Fatal(base, latest, err)
	}
	for _, test := range []struct {
		name                        string
		input, read                 any
		covered                     uint64
		expectedInput, expectedRead string
	}{
		{"reported zero hit", "100", "0", 1, "100", "0"},
		{"reported hit", "100", "80", 1, "100", "80"},
		{"missing cache", "100", nil, 0, "", ""},
		{"missing input", nil, "80", 0, "", ""},
		{"invalid pair", "10", "80", 0, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err = tx.ExecContext(f.Context, "UPDATE agent_model_call SET input_tokens=?,cache_read_tokens=? WHERE id=?", test.input, test.read, latest.ID); err != nil {
				t.Fatal(err)
			}
			cache, _, _, err := repo.SessionUsageMetrics(session)
			if err != nil || cache.Calls != base.Calls || cache.Covered != test.covered {
				t.Fatal(cache, err)
			}
			if test.covered == 0 {
				if cache.Input != nil || cache.Read != nil {
					t.Fatal("unpaired counters leaked", cache)
				}
			} else if cache.Input == nil || cache.Read == nil || *cache.Input != test.expectedInput || *cache.Read != test.expectedRead {
				t.Fatal("paired totals", cache)
			}
		})
	}
	if _, err = tx.ExecContext(f.Context, "UPDATE agent_model_call SET purpose='title' WHERE id=?", latest.ID); err != nil {
		t.Fatal(err)
	}
	cache, _, _, err := repo.SessionUsageMetrics(session)
	if err != nil || cache.Calls+1 != base.Calls {
		t.Fatal("title included in cache metrics", cache, err)
	}
}

func agentSpeedCoverage(t *testing.T, f *agentIntegrationFixture, session, run uint64) {
	tx, err := f.Store.db.BeginTxx(f.Context, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	repo := (&identityTx{ctx: f.Context, tx: tx}).Agents().(*agentsTx)
	// Give existing rows historical (unknown) timing, including the source call.
	if _, err = tx.ExecContext(f.Context, "UPDATE agent_model_call SET decode_duration_us=NULL WHERE session_id=?", session); err != nil {
		t.Fatal(err)
	}
	assertSpeed := func(runID uint64, covered uint64, want *float64) uint64 {
		t.Helper()
		got, err := repo.GenerationOutputSpeed(session, runID)
		if err != nil || got.Covered != covered || (got.TokensPerSecond == nil) != (want == nil) || (want != nil && *got.TokensPerSecond != *want) {
			t.Fatal("speed", got, err)
		}
		return got.Calls
	}
	base := assertSpeed(run, 0, nil)
	sessionBase := assertSpeed(0, 0, nil)
	calls, err := repo.RunModelCalls(run)
	if err != nil || len(calls) == 0 {
		t.Fatal("fixture calls", err)
	}
	call := calls[0]
	call.Purpose = "generation"
	call.Status = "completed"
	us := uint64(2_000_000)
	tokens := uint64(100)
	call.DecodeDurationUS, call.OutputTokens = &us, &tokens
	insert := func() {
		t.Helper()
		call.AttemptNo++
		if err := repo.InsertModelCall(&call); err != nil {
			t.Fatal(err)
		}
	}
	call.StepNo = 11000
	insert()
	us, tokens = 6_000_000, 180
	insert()
	call.OutputTokens = nil
	for range 101 {
		insert()
	}
	call.Status = "running"
	insert()
	call.Status, call.Purpose = "completed", "compaction"
	insert()
	want := 35.0
	if assertSpeed(run, 2, &want) != base+103 || assertSpeed(0, 2, &want) != sessionBase+103 {
		t.Fatal("generation coverage includes another purpose or live call")
	}
}
