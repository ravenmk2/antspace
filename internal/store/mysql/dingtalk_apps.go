package mysql

import "github.com/jmoiron/sqlx"

// DingTalkAppTx shares the transaction with agent admission and identity checks.
func (t *identityTx) DingTalkAppTx() *sqlx.Tx { return t.tx }
