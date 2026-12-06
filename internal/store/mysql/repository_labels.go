package mysql

import (
	"github.com/jmoiron/sqlx"
	i "github.com/ravenmk2/antspace/internal/modules/integrations"
)

func (t *identityTx) LabelsVersion(pid uint64) (uint64, error) {
	var version uint64
	err := t.tx.GetContext(t.ctx, &version, "SELECT labels_version FROM project WHERE id=?", pid)
	return version, err
}

func (t *identityTx) BumpLabels(pid uint64) error {
	_, err := t.tx.ExecContext(t.ctx, "UPDATE project SET labels_version=labels_version+1 WHERE id=?", pid)
	return err
}

func (t *identityTx) ProjectLabels(pid uint64) ([]i.ProjectLabelDefinition, error) {
	rows := []i.ProjectLabelDefinition{}
	err := t.tx.SelectContext(t.ctx, &rows, "SELECT id,code,name,color,target_mode FROM project_label WHERE project_id=? ORDER BY code,id", pid)
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	byID := make(map[uint64]*i.ProjectLabelDefinition, len(rows))
	for n := range rows {
		rows[n].TargetTypes = []string{}
		byID[rows[n].ID] = &rows[n]
	}
	var targets []struct {
		LabelID    uint64 `db:"label_id"`
		ObjectType string `db:"object_type"`
	}
	if err = t.tx.SelectContext(t.ctx, &targets, "SELECT t.label_id,t.object_type FROM project_label_target_type t JOIN project_label l ON l.id=t.label_id WHERE l.project_id=? ORDER BY t.label_id,t.object_type", pid); err != nil {
		return nil, err
	}
	for _, target := range targets {
		label := byID[target.LabelID]
		label.TargetTypes = append(label.TargetTypes, target.ObjectType)
	}
	var counts []struct {
		LabelID    uint64 `db:"label_id"`
		ObjectType string `db:"object_type"`
		Count      int    `db:"n"`
	}
	if err = t.tx.SelectContext(t.ctx, &counts, "SELECT b.label_id,b.object_type,COUNT(*) AS n FROM project_label_binding b JOIN project_label l ON l.project_id=b.project_id AND l.id=b.label_id WHERE b.project_id=? GROUP BY b.label_id,b.object_type", pid); err != nil {
		return nil, err
	}
	for _, row := range counts {
		label := byID[row.LabelID]
		if label.Counts == nil {
			label.Counts = map[string]int{}
		}
		label.Counts[row.ObjectType] = row.Count
		label.ObjectCount += row.Count
		if row.ObjectType == i.RepositoryObjectType {
			label.RepositoryCount = row.Count
		}
	}
	return rows, nil
}
func (t *identityTx) loadRepositoryLabels(rows []i.ProjectRepo) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]uint64, len(rows))
	index := map[uint64]int{}
	for n := range rows {
		rows[n].Labels = []i.ProjectLabel{}
		ids[n] = rows[n].ID
		index[rows[n].ID] = n
	}
	var labels []struct {
		i.ProjectLabel
		RepositoryID uint64 `db:"project_repository_id"`
	}
	query, args, e := sqlx.In("SELECT b.object_id AS project_repository_id,l.id,l.code,l.name,l.color FROM project_label_binding b JOIN project_label l ON l.id=b.label_id AND l.project_id=b.project_id WHERE b.project_id=? AND b.object_type='project_repository' AND b.object_id IN (?) ORDER BY l.code,l.id", rows[0].ProjectID, ids)
	if e != nil {
		return e
	}
	if e = t.tx.SelectContext(t.ctx, &labels, query, args...); e != nil {
		return e
	}
	for _, label := range labels {
		n := index[label.RepositoryID]
		rows[n].Labels = append(rows[n].Labels, label.ProjectLabel)
	}
	return nil
}
func (t *identityTx) touchLabelRepositories(pid, id uint64) error {
	result, e := t.tx.ExecContext(t.ctx, "UPDATE project_repository r JOIN project_label_binding b ON b.object_id=r.id AND b.project_id=r.project_id AND b.object_type='project_repository' SET r.row_version=r.row_version+1,r.updated_at=UTC_TIMESTAMP(3) WHERE r.project_id=? AND b.label_id=?", pid, id)
	if e != nil {
		return e
	}
	count, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if count > 0 {
		return t.BumpRepos(pid)
	}
	return nil
}
func (t *identityTx) SaveProjectLabel(pid, actor uint64, v *i.ProjectLabelDefinition, create, displayChanged bool) error {
	if create {
		result, err := t.tx.ExecContext(t.ctx, "INSERT INTO project_label(project_id,code,name,color,target_mode,created_by_user_id,created_at,updated_at) VALUES(?,?,?,?,?,?,UTC_TIMESTAMP(3),UTC_TIMESTAMP(3))", pid, v.Code, v.Name, v.Color, v.TargetMode, actor)
		if err != nil {
			return err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return err
		}
		v.ID = uint64(id)
	} else {
		if displayChanged {
			if err := t.touchLabelRepositories(pid, v.ID); err != nil {
				return err
			}
		}
		if _, err := t.tx.ExecContext(t.ctx, "UPDATE project_label SET name=?,color=?,target_mode=?,updated_at=UTC_TIMESTAMP(3) WHERE project_id=? AND id=?", v.Name, v.Color, v.TargetMode, pid, v.ID); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, "DELETE FROM project_label_target_type WHERE label_id=?", v.ID); err != nil {
			return err
		}
	}
	for _, kind := range v.TargetTypes {
		if _, err := t.tx.ExecContext(t.ctx, "INSERT INTO project_label_target_type(label_id,object_type) VALUES(?,?)", v.ID, kind); err != nil {
			return err
		}
	}
	return nil
}
func (t *identityTx) DeleteProjectLabel(pid, id uint64) error {
	if e := t.touchLabelRepositories(pid, id); e != nil {
		return e
	}
	if _, e := t.tx.ExecContext(t.ctx, "DELETE FROM project_label_binding WHERE project_id=? AND label_id=?", pid, id); e != nil {
		return e
	}
	if _, e := t.tx.ExecContext(t.ctx, "DELETE t FROM project_label_target_type t JOIN project_label l ON l.id=t.label_id WHERE l.project_id=? AND l.id=?", pid, id); e != nil {
		return e
	}
	_, e := t.tx.ExecContext(t.ctx, "DELETE FROM project_label WHERE project_id=? AND id=?", pid, id)
	return e
}
func (t *identityTx) SetRepositoryLabels(pid, rid uint64, ids []uint64) error {
	if _, e := t.tx.ExecContext(t.ctx, "DELETE FROM project_label_binding WHERE project_id=? AND object_type='project_repository' AND object_id=?", pid, rid); e != nil {
		return e
	}
	for _, id := range ids {
		if _, e := t.tx.ExecContext(t.ctx, "INSERT INTO project_label_binding(project_id,object_type,object_id,label_id,created_at) VALUES(?,'project_repository',?,?,UTC_TIMESTAMP(3))", pid, rid, id); e != nil {
			return e
		}
	}
	_, e := t.tx.ExecContext(t.ctx, "UPDATE project_repository SET row_version=row_version+1,updated_at=UTC_TIMESTAMP(3) WHERE project_id=? AND id=?", pid, rid)
	return e
}
