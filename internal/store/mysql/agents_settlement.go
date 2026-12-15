package mysql

import (
	"time"

	a "github.com/ravenmk2/antspace/internal/modules/agents"
)

// Exclude already settled history. The frozen permission identifies the
// operation. For uploads only a GitLab failure qualifies, never uncertain I/O.
const pendingGitLabWrite = `c.status='outcome_unknown' AND c.reconciled_outcome IS NULL
    AND EXISTS(SELECT 1 FROM agent_run r WHERE r.id=c.root_run_id AND r.settled_at IS NULL)
    AND c.tool_key='papi_call' AND c.execution_class='side_effect' AND c.mcp_binding_id IS NULL
    AND c.dispatch_token IS NOT NULL AND c.result_event_seq IS NOT NULL AND c.finished_at IS NOT NULL
    AND c.authorization_snapshot->>'$.resource.api_code' LIKE 'gitlab.%'
    AND (c.authorization_snapshot->'$.requires_sandbox'=CAST('false' AS JSON)
         OR (c.authorization_snapshot->>'$.resource.api_code'='gitlab.uploads.post' AND c.error_code='GITLAB_UPLOAD_OUTCOME_UNKNOWN'))`

func (t *agentsTx) DueGitLabVerifications(cutoff time.Time, limit int) ([]a.ToolCallRow, error) {
	var rows []a.ToolCallRow
	err := t.tx.SelectContext(t.ctx, &rows, `SELECT c.id,c.session_id FROM agent_tool_call c WHERE `+pendingGitLabWrite+`
        AND c.finished_at<=? ORDER BY c.finished_at,c.id LIMIT ?`, cutoff, limit)
	return rows, err
}

// Discovery and the check under the family locks must agree. Keep the two
// tool checks separate so idx_agent_tool_reconcile can answer an unresolved
// outcome before the unindexed missing-result check. The root recorded on
// the tool remains authoritative even if its child run cannot be loaded.
const rootPhysicalPending = `(
    EXISTS(SELECT 1 FROM agent_run WHERE root_run_id=r.id AND finished_at IS NULL)
    OR EXISTS(SELECT 1 FROM agent_tool_call WHERE root_run_id=r.id AND status='outcome_unknown' AND reconciled_outcome IS NULL)
    OR EXISTS(SELECT 1 FROM agent_file_operation WHERE root_run_id=r.id AND finished_at IS NULL)
    OR EXISTS(SELECT 1 FROM agent_cloud_computer_lease WHERE root_run_id=r.id AND released_at IS NULL)
    OR EXISTS(SELECT 1 FROM agent_resource_reference WHERE resource_kind='local_worker' AND resource_id=r.id AND released_at IS NULL)
    OR EXISTS(SELECT 1 FROM agent_tool_call WHERE root_run_id=r.id AND result_event_seq IS NULL)
)`

func (t *agentsTx) SettlementCandidates(limit int) ([]a.RunRow, error) {
	rows := []a.RunRow{}
	// Exclude blocked families before LIMIT so they cannot starve ready ones.
	err := t.tx.SelectContext(t.ctx, &rows, `SELECT r.id,r.session_id FROM agent_run r
        WHERE r.root_run_id IS NULL AND r.settled_at IS NULL AND r.finished_at IS NOT NULL
          AND `+rootPhysicalPending+` = 0 ORDER BY r.updated_at,r.id LIMIT ?`, limit)
	return rows, err
}

func (t *agentsTx) RootPhysicalPending(root uint64) (bool, error) {
	var pending bool
	err := t.tx.GetContext(t.ctx, &pending, "SELECT "+rootPhysicalPending+" FROM agent_run r WHERE r.id=?", root)
	return pending, err
}
