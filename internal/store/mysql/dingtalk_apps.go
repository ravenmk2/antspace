package mysql

import "github.com/jmoiron/sqlx"

// DingTalkAppTx shares the transaction with agent admission and identity checks.
func (t *identityTx) DingTalkAppTx() *sqlx.Tx { return t.tx }

func (t *agentsTx) ChannelStaffActive(sessionID, userID uint64) (bool, error) {
	var active bool
	err := t.tx.GetContext(t.ctx, &active, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_session s
        JOIN dingtalk_corp_staff b ON b.id=s.staff_binding_id
        WHERE s.agent_session_id=? AND b.user_id=?)`, sessionID, userID)
	return active, err
}
