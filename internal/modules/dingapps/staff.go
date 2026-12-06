package dingapps

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
)

const StaffBindingPurpose = "dingtalk_corp_staff"

const bindingHelp = "尚未绑定 AntSpace。请在「个人设置 → 用户识别码」选择「钉钉企业绑定」并刷新识别码，再在这里发送 /绑定 <识别码>。"
const groupBindingHelp = "请先私聊同企业的机器人，发送 /绑定 查看绑定方法。"

type StaffBinding struct {
	ID    uint64    `json:"id,string"`
	Corp  string    `db:"corp_id" json:"corp_id"`
	Staff string    `db:"staff_id" json:"staff_id"`
	User  uint64    `db:"user_id" json:"-"`
	Bound time.Time `db:"bound_at" json:"bound_at"`
}

func staffBinding(ctx context.Context, q *sqlx.Tx, corp, staff string) (StaffBinding, error) {
	var b StaffBinding
	err := q.GetContext(ctx, &b, "SELECT id,corp_id,staff_id,user_id,bound_at FROM dingtalk_corp_staff WHERE corp_id=? AND staff_id=? FOR UPDATE", corp, staff)
	if errors.Is(err, sql.ErrNoRows) {
		return b, nil
	}
	return b, err
}

func (s *Service) MyBindings(ctx context.Context, raw string) ([]StaffBinding, *identity.Auth, error) {
	items := []StaffBinding{}
	auth, err := s.Identity.BusinessAccess(ctx, raw, nil, func(tx identity.Tx, a *identity.Auth) error {
		q, err := db(tx)
		if err != nil {
			return err
		}
		return q.SelectContext(ctx, &items, "SELECT id,corp_id,staff_id,user_id,bound_at FROM dingtalk_corp_staff WHERE user_id=? ORDER BY bound_at DESC,id DESC", a.User.ID)
	})
	return items, auth, err
}

func (s *Service) Unbind(ctx context.Context, raw string, id uint64) (*identity.Auth, error) {
	auth, err := s.Identity.BusinessAccess(ctx, raw, nil, func(tx identity.Tx, a *identity.Auth) error {
		q, err := db(tx)
		if err != nil {
			return err
		}
		r, err := q.ExecContext(ctx, "DELETE FROM dingtalk_corp_staff WHERE user_id=? AND id=?", a.User.ID, id)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return notFound()
		}
		return staffAudit(tx, a.User, "dingtalk.staff.unbind", id)
	})
	// A staff binding is shared by all bots in a corporation.
	if err == nil {
		s.wakeInbox(0, true)
	}
	return auth, err
}

func staffAudit(tx identity.Tx, u *identity.User, action string, id uint64) error {
	key := strconv.FormatUint(id, 10)
	return tx.Audit(identity.Event{ActorID: &u.ID, ActorType: "user", ActorName: u.DisplayName, ActorUsername: &u.Username, Action: action, TargetType: "dingtalk_corp_staff", TargetID: &key, OccurredAt: time.Now().UTC()})
}

func staffMayUse(tx identity.Tx, agent, user uint64) (bool, error) {
	users, err := tx.LockUsers([]uint64{user})
	if err != nil {
		return false, err
	}
	u := users[user]
	if u == nil || u.Status != "active" || u.AccountType != "human" || u.DeletedAt != nil {
		return false, nil
	}
	r, err := agents.RepositoryFor(tx)
	if err != nil {
		return false, err
	}
	return r.CanUseAgent(agent, user, u.Role == "admin")
}

func bindingStatus(b StaffBinding) string {
	if b.ID == 0 {
		return bindingHelp
	}
	return "已绑定 AntSpace。本企业的其他机器人也可以使用此绑定。"
}

func (s *Service) bindingCommand(ctx context.Context, tx identity.Tx, q *sqlx.Tx, b bot, m message, action commandAction) (string, error) {
	if m.ConversationType != "1" {
		if action.Code != "" {
			return "请刷新识别码，再私聊机器人完成绑定。", nil
		}
		return groupBindingHelp, nil
	}
	if action.Notice != "" {
		return action.Notice, nil
	}
	if action.Code == "" {
		bound, err := staffBinding(ctx, q, b.Corp, m.SenderStaffID)
		return bindingStatus(bound), err
	}
	var limited bool
	err := q.GetContext(ctx, &limited, `SELECT COUNT(*)>=100 OR COALESCE(SUM(i.sender_staff_id=?),0)>=8 FROM dingtalk_app_inbox i
       JOIN dingtalk_app a ON a.id=i.app_id WHERE a.corp_id=? AND i.command_name='bind_attempt' AND i.received_at>UTC_TIMESTAMP(3)-INTERVAL 10 MINUTE`, m.SenderStaffID, b.Corp)
	if err != nil {
		return "", err
	}
	if limited {
		return "识别码尝试过于频繁，请稍后重试。", nil
	}
	notice := "识别码无效或已过期，请刷新后重试。"
	ok, err := s.Identity.RedeemIdentification(tx, StaffBindingPurpose, action.Code, func(u *identity.User) (bool, error) {
		res, err := q.ExecContext(ctx, `INSERT INTO dingtalk_corp_staff(corp_id,staff_id,user_id,bound_at) VALUES(?,?,?,UTC_TIMESTAMP(3))
            ON DUPLICATE KEY UPDATE id=id`, b.Corp, m.SenderStaffID, u.ID)
		if err != nil {
			return false, err
		}
		bound, err := staffBinding(ctx, q, b.Corp, m.SenderStaffID)
		if err != nil {
			return false, err
		}
		if bound.User != u.ID {
			notice = "已有其他绑定。请先在原账号的「个人设置 → 外部账号」解除绑定。"
			return false, nil
		}
		inserted, err := res.LastInsertId()
		if err != nil {
			return false, err
		}
		if inserted != 0 {
			err = staffAudit(tx, u, "dingtalk.staff.bind", bound.ID)
		}
		return true, err
	})
	if ok {
		return "已绑定 AntSpace。现在可以在本企业单聊或群聊中使用，请重新发送你的问题。", nil
	}
	return notice, err
}
