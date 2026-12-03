package mysql

import (
	"database/sql"
	"errors"

	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

func (t *identityTx) ExistingActivity(project, run uint64, w collaboration.PublishActivity) (uint64, error) {
	// WithAgentProject serializes publications for the same project. Lock the idempotency
	// record explicitly for a current read even if this transaction has an older snapshot.
	var prev collaboration.Activity
	err := t.tx.GetContext(t.ctx, &prev, `SELECT id,title,COALESCE(details,'') AS details,level,COALESCE(target,'') AS target
 FROM activity WHERE scope_kind='project' AND scope_id=? AND source_kind='agent_run' AND source_id=? AND idempotency_key=? FOR UPDATE`, project, run, w.Key)
	if err == nil {
		if prev.Title != w.Title || prev.Details != w.Details || prev.Level != w.Level || prev.Target != w.Target {
			return 0, httpx.E(409, "IDEMPOTENCY_CONFLICT", "同一幂等键已用于不同的动态内容")
		}
		return prev.ID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return 0, nil
}

func (t *identityTx) InsertActivity(project, run uint64, w collaboration.PublishActivity) (uint64, error) {
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO activity(scope_kind,scope_id,source_kind,source_id,title,details,level,target,idempotency_key,created_at)
 VALUES('project',?,'agent_run',?,?,NULLIF(?,''),?,NULLIF(?,''),?,UTC_TIMESTAMP(3))`, project, run, w.Title, w.Details, w.Level, w.Target, w.Key)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return uint64(id), err
}

func (t *identityTx) ProjectActivities(project, before uint64, level int) ([]collaboration.Activity, error) {
	items := []collaboration.Activity{}
	query := `SELECT f.id,f.title,COALESCE(f.details,'') AS details,f.level,COALESCE(f.target,'') AS target,
 COALESCE(f.icon_key,'') AS icon_key,f.created_at,COALESCE(a.name,'助手') AS source_name
 FROM activity f LEFT JOIN agent_run r ON f.source_kind='agent_run' AND r.id=f.source_id
 LEFT JOIN agent_session s ON s.id=r.session_id LEFT JOIN agent a ON a.id=s.agent_id
 WHERE f.scope_kind='project' AND f.scope_id=? AND f.level>=?`
	args := []any{project, level}
	if before != 0 {
		query += " AND f.id<?"
		args = append(args, before)
	}
	args = append(args, collaboration.ActivityPageSize+1)
	err := t.tx.SelectContext(t.ctx, &items, query+" ORDER BY f.id DESC LIMIT ?", args...)
	return items, err
}

func (t *identityTx) ActivityDestination(kind string, id uint64, p *collaboration.Resource, u *identity.User, current uint64) (*collaboration.ActivityDestination, error) {
	var dest collaboration.ActivityDestination
	var err error
	switch kind {
	case "projects":
		if id != p.ID {
			return nil, nil
		}
	case "job-runs":
		if !p.IsMember {
			return nil, nil
		}
		err = t.tx.GetContext(t.ctx, &dest.ParentID, `SELECT j.id FROM job_run r JOIN job j ON j.id=r.job_id
  WHERE r.id=? AND j.scope_kind='project' AND j.scope_id=?`, id, p.ID)
	case "agent-sessions":
		err = t.tx.GetContext(t.ctx, &dest, `SELECT a.id AS parent_id,s.agent_type AS session_type FROM agent_session s JOIN agent a ON a.id=s.agent_id
  WHERE s.id=? AND a.scope_kind='project' AND a.scope_id=? AND
  (s.id=? OR (s.agent_type='chat' AND s.chat_user_id=?) OR (s.agent_type='service' AND ?))`, id, p.ID, current, u.ID, u.Role == "admin")
	default:
		return nil, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &dest, nil
}
