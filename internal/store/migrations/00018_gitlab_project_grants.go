package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/pressly/goose/v3"
	"github.com/ravenmk2/antspace/internal/papi"
)

func GitLabProjectGrants() *goose.Migration {
	return goose.NewGoMigration(18, &goose.GoFunc{RunTx: migrateGitLabProjectGrants}, nil)
}

func migrateGitLabProjectGrants(ctx context.Context, tx *sql.Tx) error {
	// The inner schema is stored as text so that MySQL cannot round numeric bounds.
	rows, err := tx.QueryContext(ctx, `SELECT agent_id, api_code, parameter_constraints->>'$.args_schema_json' AS args_schema
		FROM agent_papi_grant WHERE api_code IN (
		'gitlab.branch.list','gitlab.branch.get','gitlab.branch.create','gitlab.branch.delete',
		'gitlab.tag.list','gitlab.tag.get','gitlab.tag.create','gitlab.tag.delete',
		'gitlab.mr.list','gitlab.mr.get','gitlab.mr.create','gitlab.mr.diff','gitlab.mr.update','gitlab.mr.merge')
		AND JSON_CONTAINS_PATH(parameter_constraints, 'one', '$.args_schema_json') FOR UPDATE`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var grants []struct {
		AgentID uint64 `db:"agent_id"`
		Code    string `db:"api_code"`
		Schema  string `db:"args_schema"`
	}
	if err := sqlx.StructScan(rows, &grants); err != nil {
		return err
	}
	changed := make(map[uint64]bool)
	for _, grant := range grants {
		updated, ok, err := papi.MigrateGitLabProjectSchema(json.RawMessage(grant.Schema))
		if err != nil {
			return fmt.Errorf("agent %d grant %s: %w", grant.AgentID, grant.Code, err)
		}
		if !ok {
			continue
		}
		if _, err = tx.ExecContext(ctx, `UPDATE agent_papi_grant SET parameter_constraints=JSON_SET(parameter_constraints,'$.args_schema_json',?), updated_at=UTC_TIMESTAMP(3) WHERE agent_id=? AND api_code=?`, string(updated), grant.AgentID, grant.Code); err != nil {
			return err
		}
		changed[grant.AgentID] = true
	}
	for id := range changed {
		if _, err := tx.ExecContext(ctx, "UPDATE agent SET row_version=row_version+1 WHERE id=?", id); err != nil {
			return err
		}
	}
	return nil
}
