package mysql

import (
	"strings"
	"time"

	a "github.com/ravenmk2/antspace/internal/modules/agents"
)

// Scan each source once. In the first days of a month the week may start earlier.
func (t *agentsTx) OverviewUsage(today, week, month, until time.Time) (a.OverviewStats, error) {
	var out a.OverviewStats
	from := month
	if week.Before(from) {
		from = week
	}
	var calls, inputs []string
	var callArgs, inputArgs []any
	for _, p := range []struct {
		name  string
		start time.Time
	}{{"today", today}, {"week", week}, {"month", month}} {
		calls = append(calls,
			"COUNT(IF(created_at>=?,1,NULL)) AS `"+p.name+".calls`",
			"COUNT(IF(created_at>=? AND usage_completeness<>'complete',1,NULL)) AS `"+p.name+".incomplete`",
			"CAST(SUM(IF(created_at>=?,input_tokens,NULL)) AS CHAR) AS `"+p.name+".input_tokens`",
			"CAST(SUM(IF(created_at>=?,output_tokens,NULL)) AS CHAR) AS `"+p.name+".output_tokens`")
		callArgs = append(callArgs, p.start, p.start, p.start, p.start)
		inputs = append(inputs, "COUNT(IF(i.created_at>=?,1,NULL)) AS `"+p.name+".sessions`")
		inputArgs = append(inputArgs, p.start)
	}
	// Queue position one is unique within a session. Later turns and retries never count again.
	query := "SELECT * FROM (SELECT " + strings.Join(calls, ",") + `
 FROM agent_model_call WHERE created_at>=? AND created_at<?) usage_totals
 CROSS JOIN (SELECT ` + strings.Join(inputs, ",") + `
 FROM agent_input i JOIN agent_session s ON s.id=i.session_id
 WHERE i.queue_order=1 AND i.input_kind='message' AND s.session_kind='root'
 AND i.created_at>=? AND i.created_at<?) session_totals`
	args := append(append(callArgs, from, until), inputArgs...)
	err := t.tx.GetContext(t.ctx, &out, query, append(args, from, until)...)
	return out, err
}

func (t *agentsTx) OverviewSessions(userID uint64, q a.OverviewQuery) (a.OverviewSessions, error) {
	// Use one statement at READ COMMITTED so a finishing run cannot appear on both sides.
	// A logically finished run may still hold active_run_id while resources settle.
	const size = a.OverviewPageSize
	const columns = `r.id AS run_id,r.session_id,r.status,r.end_reason,r.created_at,r.started_at,r.finished_at`
	filter := ""
	if q.FailedOnly {
		filter = " AND r.status='failed'"
	}
	query := `SELECT page.*,s.agent_id,s.agent_type,ag.name AS agent_name,
 CASE WHEN s.agent_type='service' OR (s.agent_type='chat' AND s.chat_user_id=?) THEN s.title END AS title
 FROM (
 (SELECT ` + columns + `,COUNT(*) OVER() AS active_total
 FROM agent_run r WHERE r.root_run_id IS NULL AND r.finished_at IS NULL
 ORDER BY COALESCE(r.started_at,r.created_at),r.id LIMIT ? OFFSET ?)
 UNION ALL
 (SELECT ` + columns + `,0 AS active_total
 FROM agent_run r WHERE r.root_run_id IS NULL AND r.finished_at IS NOT NULL` + filter + `
 AND NOT EXISTS (SELECT 1 FROM agent_run later WHERE later.session_id=r.session_id AND later.id>r.id)
 ORDER BY r.finished_at DESC,r.root_run_id DESC,r.id DESC LIMIT ? OFFSET ?)
 ) page JOIN agent_session s ON s.id=page.session_id JOIN agent ag ON ag.id=s.agent_id
 ORDER BY page.finished_at DESC,IF(page.finished_at IS NULL,COALESCE(page.started_at,page.created_at),NULL),
 IF(page.finished_at IS NULL,page.run_id,NULL),page.run_id DESC`
	var rows []struct {
		a.OverviewSession
		ActiveTotal int `db:"active_total"`
	}
	out := a.OverviewSessions{Active: []a.OverviewSession{}, Recent: []a.OverviewSession{}}
	err := t.tx.SelectContext(t.ctx, &rows, query, userID, size, (q.ActivePage-1)*size, size+1, (q.RecentPage-1)*size)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		if row.FinishedAt == nil {
			out.ActiveTotal = row.ActiveTotal
			out.Active = append(out.Active, row.OverviewSession)
		} else if len(out.Recent) < size {
			out.Recent = append(out.Recent, row.OverviewSession)
		} else {
			out.MoreRecent = true
		}
	}
	// The active page can disappear between polls. No row then carries the window count.
	if q.ActivePage > 1 && len(out.Active) == 0 {
		err = t.tx.GetContext(t.ctx, &out.ActiveTotal, "SELECT COUNT(*) FROM agent_run WHERE root_run_id IS NULL AND finished_at IS NULL")
		return out, err
	}
	return out, nil
}
