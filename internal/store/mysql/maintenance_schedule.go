package mysql

import (
	"context"
	"fmt"
	"time"

	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/platform/workqueue"
)

// WorkerDelay reads only the earliest future deadline. When work is already due,
// a bounded retry interval allows a remote observer or an earlier batch to make progress.
func (s *Store) WorkerDelay(ctx context.Context, k workqueue.Kind, epoch string) (time.Duration, error) {
	var query string
	var args []any
	switch k {
	case workqueue.Sandbox:
		args = []any{epoch, epoch}
		query = `SELECT MIN(due) FROM (
   SELECT MIN(IF(executor_epoch<>? OR status IN ('prepared','cancel_pending'),UTC_TIMESTAMP(3),deadline_at)) due FROM sandbox_execution WHERE finished_at IS NULL
   UNION ALL SELECT MIN(IF(executor_epoch<>? OR status='outcome_unknown',UTC_TIMESTAMP(3),deadline_at)) FROM sandbox_operation WHERE finished_at IS NULL
   UNION ALL SELECT MIN(lease_expires_at) FROM sandbox_lease WHERE released_at IS NULL) pending`
	case workqueue.Cloud:
		args = []any{epoch}
		query = `SELECT MIN(due) FROM (
   SELECT MIN(IF(executor_epoch<>? OR status IN ('queued','outcome_unknown'),UTC_TIMESTAMP(3),deadline_at)) due FROM cloud_computer_operation WHERE finished_at IS NULL AND kind IN ` + cloudMaintenanceKinds + `
   UNION ALL SELECT UTC_TIMESTAMP(3) WHERE EXISTS(SELECT 1 FROM agent_cloud_computer_lease WHERE released_at IS NULL)) pending`
	case workqueue.Workspace:
		args = []any{epoch, epoch}
		query = `SELECT MIN(due) FROM (
    SELECT MIN(IF(executor_epoch<>? OR status IN ('queued','outcome_unknown'),UTC_TIMESTAMP(3),deadline_at)) due FROM cloud_computer_operation WHERE finished_at IS NULL AND kind LIKE 'workspace!_%' ESCAPE '!'
    UNION ALL SELECT UTC_TIMESTAMP(3) WHERE EXISTS(SELECT 1 FROM cloud_computer_operation WHERE kind='workspace_download'
      AND JSON_UNQUOTE(JSON_EXTRACT(observation,'$.local_storage_key'))<>'' AND (executor_epoch<>? OR JSON_EXTRACT(observation,'$.local_cleanup_pending')=true))) pending`
	case workqueue.Skills:
		query = `SELECT MIN(deadline_at) FROM agent_operation WHERE kind='skill_validate' AND status='running'`
	case workqueue.Files:
		args = []any{epoch}
		query = `SELECT MIN(IF(executor_epoch<>? OR status IN ('outcome_unknown','cancelled'),UTC_TIMESTAMP(3),deadline_at)) FROM agent_file_operation WHERE finished_at IS NULL`
	case workqueue.Candidates:
		var ready bool
		if err := s.db.GetContext(ctx, &ready, "SELECT EXISTS(SELECT 1 "+pendingCandidateSource+")"); err != nil {
			return 0, err
		}
		if ready {
			return time.Second, nil
		}
		return workqueue.AuditInterval, nil
	case workqueue.Deadlines:
		args = []any{int64(agents.GitLabVerificationTimeout / time.Second)}
		// Finished runs wait for a committed release or reconciliation. They
		// have no deadline of their own. Startup and idle audits also discover them.
		query = `SELECT MIN(due) FROM (
   SELECT MIN(LEAST(COALESCE(deadline_at,stop_deadline_at),COALESCE(stop_deadline_at,deadline_at))) due FROM agent_run WHERE root_run_id IS NULL AND finished_at IS NULL
   UNION ALL SELECT MIN(c.deadline_at)+INTERVAL 15 SECOND FROM agent_model_call c JOIN agent_run r ON r.id=c.root_run_id WHERE r.finished_at IS NULL AND c.status='running'
   UNION ALL SELECT MIN(c.finished_at)+INTERVAL ? SECOND FROM agent_tool_call c WHERE ` + pendingGitLabWrite + `
   UNION ALL SELECT MIN(queue_deadline_at) FROM agent_input WHERE status='pending'
   UNION ALL SELECT MIN(wait_deadline_at) FROM agent_interaction WHERE (kind='question' AND status='waiting') OR (kind='approval' AND status='pending')) pending`
	default:
		return 0, fmt.Errorf("unsupported maintenance queue %d", k)
	}
	var deadline *time.Time
	if err := s.db.QueryRowxContext(ctx, query, args...).Scan(&deadline); err != nil {
		return 0, err
	}
	if deadline == nil {
		return workqueue.AuditInterval, nil
	}
	delay := time.Until(*deadline)
	if delay <= 0 {
		delay = time.Second
	}
	return min(workqueue.AuditInterval, delay), nil
}
