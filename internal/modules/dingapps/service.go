package dingapps

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/platform/workqueue"

	"github.com/jmoiron/sqlx"
	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type Service struct {
	workerMu      sync.Mutex
	workers       map[uint64]*botWorker
	configOnce    sync.Once
	configChanged workqueue.Signal
	Identity      *identity.Service
	Store         identity.Provider
	Agents        *agents.Service
	Cloud         *agents.CloudService
	Cipher        func(string, string, bool) (string, error)
	Transport     *Transport
}

type Scope struct {
	Kind string
	ID   uint64
}
type App struct {
	ID         uint64  `json:"id,string" db:"id"`
	Name       string  `json:"name"`
	Corp       string  `json:"corp_id" db:"corp_id"`
	Client     string  `json:"client_id" db:"client_id"`
	Robot      string  `json:"robot_code" db:"robot_code"`
	Agent      *uint64 `json:"agent_id,string" db:"agent_id"`
	Enabled    bool    `json:"enabled"`
	ReplyMode  string  `json:"reply_mode" db:"reply_mode"`
	Mode       string  `json:"image_input_mode" db:"image_input_mode"`
	Timeout    *uint32 `json:"followup_timeout_minutes" db:"followup_timeout_minutes"`
	Version    uint64  `json:"version,string" db:"row_version"`
	HasSecret  bool    `json:"has_secret" db:"has_secret"`
	Connection string  `json:"connection_status" db:"connection_status"`
	Error      *string `json:"last_error_code" db:"last_error_code"`
}
type AgentOption struct {
	ExecutorKind string `json:"executor_kind" db:"executor_kind"`
	ID           uint64 `json:"id,string"`
	Name         string `json:"name"`
}

const (
	sessionPerUser = "per_user"
	sessionShared  = "shared"
)

func validSessionMode(mode, executor string) bool {
	return mode == sessionPerUser || mode == sessionShared && executor == "robot"
}

type Group struct {
	ID           uint64  `json:"id,string"`
	Name         string  `json:"name" db:"display_name"`
	Conversation string  `json:"conversation_id" db:"conversation_id"`
	SessionMode  string  `json:"session_mode" db:"session_mode"`
	Enabled      bool    `json:"enabled"`
	Agent        *uint64 `json:"agent_id,string" db:"agent_id"`
	ReplyMode    string  `json:"reply_mode" db:"reply_mode"`
	Mode         string  `json:"image_input_mode" db:"image_input_mode"`
	Timeout      *uint32 `json:"followup_timeout_minutes" db:"followup_timeout_minutes"`
	Version      uint64  `json:"version,string" db:"row_version"`
}
type Delivery struct {
	ID       uint64    `json:"id,string"`
	Received time.Time `json:"received_at" db:"received_at"`
	Status   string    `json:"status"`
	Reply    string    `json:"reply_status" db:"reply_status"`
	Error    string    `json:"error_code" db:"error_code"`
}
type AdminView struct {
	Apps     []App         `json:"apps"`
	Agents   []AgentOption `json:"agents"`
	Groups   []Group       `json:"groups"`
	Messages []Delivery    `json:"messages"`
}
type Write struct {
	Name      string  `json:"name"`
	Corp      string  `json:"corp_id"`
	Client    string  `json:"client_id"`
	Secret    string  `json:"client_secret"`
	Robot     string  `json:"robot_code"`
	Enabled   bool    `json:"enabled"`
	Agent     *uint64 `json:"agent_id,string"`
	ReplyMode *string `json:"reply_mode"`
	Mode      string  `json:"image_input_mode"`
	Timeout   *uint32 `json:"followup_timeout_minutes"`
	Version   uint64  `json:"version,string"`
}
type GroupWrite struct {
	SessionMode *string `json:"session_mode"`
	Enabled     bool    `json:"enabled"`
	Agent       *uint64 `json:"agent_id,string"`
	ReplyMode   *string `json:"reply_mode"`
	Mode        string  `json:"image_input_mode"`
	Timeout     *uint32 `json:"followup_timeout_minutes"`
	Version     uint64  `json:"version,string"`
}

func db(tx identity.Tx) (*sqlx.Tx, error) {
	p, ok := tx.(interface{ DingTalkAppTx() *sqlx.Tx })
	if !ok {
		return nil, httpx.E(503, "INSTANCE_NOT_READY", "数据库尚未就绪")
	}
	return p.DingTalkAppTx(), nil
}
func (s *Service) work(ctx context.Context, fn func(identity.Tx, *sqlx.Tx) error) error {
	store, e := s.Store()
	if e != nil {
		return e
	}
	return store.Transact(ctx, func(tx identity.Tx) error {
		q, e := db(tx)
		if e != nil {
			return e
		}
		return fn(tx, q)
	})
}

const appSelect = "SELECT a.id,a.name,a.corp_id,a.client_id,a.row_version,a.secret_ciphertext IS NOT NULL AS has_secret,b.robot_code,b.enabled,b.agent_id,b.image_input_mode,b.reply_mode,b.followup_timeout_minutes,IF(b.connection_status='online' AND (b.lease_until IS NULL OR b.lease_until<UTC_TIMESTAMP(3)),'offline',b.connection_status) AS connection_status,b.last_error_code FROM dingtalk_app a JOIN dingtalk_app_bot b ON b.app_id=a.id"

func notFound() error { return httpx.E(404, "NOT_FOUND", "资源不存在") }
func conflict() error {
	return httpx.E(409, "VERSION_CONFLICT", "配置已变化，请刷新后重试")
}
func (s *Service) Admin(ctx context.Context, raw string, scope Scope, id, group uint64, w *Write, d *GroupWrite) (view AdminView, auth *identity.Auth, err error) {
	auth, err = s.Identity.BusinessAccess(ctx, raw, nil, func(tx identity.Tx, a *identity.Auth) error {
		if scope.Kind == "platform" {
			if a.User.Role != "admin" {
				return httpx.E(403, "FORBIDDEN", "需要平台管理员权限")
			}
		} else {
			r, ok := tx.(collaboration.Repository)
			if !ok {
				return notFound()
			}
			p, e := r.Resource(collaboration.Project, scope.ID, a.User.ID)
			if e != nil {
				return e
			}
			if p == nil || !p.IsMember || p.EndedAt != nil || p.Role != "admin" && a.User.Role != "admin" {
				return httpx.E(403, "FORBIDDEN", "需要有效的项目管理权限")
			}
		}
		q, e := db(tx)
		if e != nil {
			return e
		}
		view = AdminView{Apps: []App{}, Agents: []AgentOption{}, Groups: []Group{}, Messages: []Delivery{}}
		var current App
		if id != 0 {
			e = q.GetContext(ctx, &current, appSelect+" WHERE a.id=? AND a.scope_kind=? AND a.scope_id=? FOR UPDATE", id, scope.Kind, scope.ID)
			if errors.Is(e, sql.ErrNoRows) {
				return notFound()
			}
			if e != nil {
				return e
			}
		}
		if w != nil {
			return s.save(ctx, q, scope, current, *w)
		}
		if d != nil {
			if d.Enabled && d.Agent == nil {
				return httpx.Invalid("agent_id", "required")
			}
			var sessionMode string
			if d.SessionMode != nil {
				sessionMode = *d.SessionMode
			} else {
				// Older clients omit the mode when editing other group settings.
				e = q.GetContext(ctx, &sessionMode, "SELECT session_mode FROM dingtalk_app_group WHERE id=? AND app_id=? AND row_version=? FOR UPDATE", group, id, d.Version)
				if errors.Is(e, sql.ErrNoRows) {
					return conflict()
				}
				if e != nil {
					return e
				}
			}
			if err := validateSettings(ctx, q, scope, d.Agent, d.Mode, d.ReplyMode, d.Timeout, d.Enabled, sessionMode); err != nil {
				return err
			}
			res, e := q.ExecContext(ctx, `UPDATE dingtalk_app_group SET
				route_version=route_version+((NOT(agent_id<=>?)) OR enabled<>? OR session_mode<>?),
				agent_id=?,enabled=?,session_mode=?,image_input_mode=?,reply_mode=COALESCE(?,reply_mode),
				followup_timeout_minutes=?,row_version=row_version+1,decided_at=UTC_TIMESTAMP(3),decided_by_user_id=?
				WHERE id=? AND app_id=? AND row_version=?`, d.Agent, d.Enabled, sessionMode,
				d.Agent, d.Enabled, sessionMode, d.Mode, d.ReplyMode, d.Timeout, a.User.ID, group, id, d.Version)
			if e != nil {
				return e
			}
			n, e := res.RowsAffected()
			if e == nil && n == 0 {
				return conflict()
			}
			return e
		}
		if id == 0 {
			if e = q.SelectContext(ctx, &view.Apps, appSelect+" WHERE a.scope_kind=? AND a.scope_id=? ORDER BY a.name", scope.Kind, scope.ID); e != nil {
				return e
			}
		} else {
			view.Apps = append(view.Apps, current)
			if e = q.SelectContext(ctx, &view.Groups, "SELECT id,display_name,conversation_id,enabled,agent_id,session_mode,image_input_mode,reply_mode,followup_timeout_minutes,row_version FROM dingtalk_app_group WHERE app_id=? ORDER BY last_seen_at DESC,id", id); e != nil {
				return e
			}
			if e = q.SelectContext(ctx, &view.Messages, "SELECT i.id,i.received_at,i.status,COALESCE((SELECT r.status FROM dingtalk_app_reply r WHERE r.inbox_id=i.id ORDER BY part_no DESC LIMIT 1),'') reply_status,COALESCE(i.error_code,(SELECT r.error_code FROM dingtalk_app_reply r WHERE r.inbox_id=i.id AND r.error_code IS NOT NULL ORDER BY part_no DESC LIMIT 1),'') error_code FROM dingtalk_app_inbox i WHERE app_id=? ORDER BY id DESC LIMIT 30", id); e != nil {
				return e
			}
		}
		return q.SelectContext(ctx, &view.Agents, "SELECT id,name,executor_kind FROM agent WHERE scope_kind=? AND scope_key=? AND agent_type='service' AND deleted_at IS NULL AND enabled=1 ORDER BY name,id", scope.Kind, scope.ID)
	})
	if err == nil && (w != nil || d != nil) {
		s.configSignal().Notify()
		s.wakeInbox(id, true)
	}
	return
}
func opaque(s string, limit int) bool {
	if len(s) == 0 || len(s) > limit {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}
func secretPurpose(id uint64) string { return fmt.Sprintf("dingtalk/app/%d/credentials", id) }
func (s *Service) save(ctx context.Context, q *sqlx.Tx, scope Scope, old App, w Write) error {
	w.Name = strings.TrimSpace(w.Name)
	if w.Name == "" || utf8.RuneCountInString(w.Name) > 100 || !opaque(w.Client, 128) || !opaque(w.Corp, 128) || w.Robot != "" && !opaque(w.Robot, 128) || w.Secret != "" && !opaque(w.Secret, 512) {
		return httpx.Invalid("app", "invalid")
	}
	if w.Enabled && (w.Robot == "" || !old.HasSecret && w.Secret == "") {
		return httpx.Invalid("bot", "incomplete")
	}
	if err := validateSettings(ctx, q, scope, w.Agent, w.Mode, w.ReplyMode, w.Timeout, w.Enabled, sessionPerUser); err != nil {
		return err
	}
	id := old.ID
	if id == 0 {
		r, e := q.ExecContext(ctx, "INSERT INTO dingtalk_app(scope_kind,scope_id,name,corp_id,client_id,created_at,updated_at) VALUES(?,?,?,?,?,UTC_TIMESTAMP(3),UTC_TIMESTAMP(3))", scope.Kind, scope.ID, w.Name, w.Corp, w.Client)
		if e != nil {
			return e
		}
		v, e := r.LastInsertId()
		if e != nil {
			return e
		}
		id = uint64(v)
		if _, e = q.ExecContext(ctx, "INSERT INTO dingtalk_app_bot(app_id,robot_code) VALUES(?,'')", id); e != nil {
			return e
		}
	} else {
		if w.Version != old.Version {
			return conflict()
		}
		if old.Client != w.Client || old.Corp != w.Corp {
			return httpx.Invalid("client_id", "immutable")
		}
	}
	var sealed *string
	if w.Secret != "" {
		v, e := s.Cipher(secretPurpose(id), w.Secret, true)
		if e != nil {
			return e
		}
		sealed = &v
	}
	_, e := q.ExecContext(ctx, "UPDATE dingtalk_app SET name=?,row_version=row_version+1,credentials_version=credentials_version+(? IS NOT NULL),secret_key_version=IF(? IS NULL,secret_key_version,'v1'),secret_ciphertext=COALESCE(?,secret_ciphertext),updated_at=UTC_TIMESTAMP(3) WHERE id=?", w.Name, sealed, sealed, sealed, id)
	if e != nil {
		return e
	}
	_, e = q.ExecContext(ctx, "UPDATE dingtalk_app_bot SET direct_version=direct_version+(NOT(agent_id<=>?)),binding_version=binding_version+(robot_code<>? OR (enabled=1 AND ?=0)),row_version=row_version+1,agent_id=?,robot_code=?,enabled=?,followup_timeout_minutes=?,image_input_mode=?,reply_mode=COALESCE(?,reply_mode) WHERE app_id=?", w.Agent, w.Robot, w.Enabled, w.Agent, w.Robot, w.Enabled, w.Timeout, w.Mode, w.ReplyMode, id)
	return e
}

func validateSettings(ctx context.Context, q *sqlx.Tx, scope Scope, agent *uint64, mode string, replyMode *string, timeout *uint32, enabled bool, sessionMode string) error {
	if replyMode != nil && *replyMode != "final_only" && *replyMode != "per_step" {
		return httpx.Invalid("reply_mode", "invalid")
	}
	if mode != "workspace_upload" && mode != "image_attachment" || timeout != nil && *timeout == 0 {
		return httpx.Invalid("bot", "invalid")
	}
	var kind string
	if agent != nil {
		var err error
		kind, err = availableExecutor(ctx, q, scope, *agent, enabled)
		if err != nil {
			return err
		}
		if kind == "" {
			return httpx.Invalid("agent_id", "unavailable")
		}
	}
	if !validSessionMode(sessionMode, kind) {
		return httpx.Invalid("session_mode", "invalid")
	}
	return nil
}

func availableExecutor(ctx context.Context, q *sqlx.Tx, scope Scope, id uint64, active bool) (string, error) {
	var kind string
	err := q.GetContext(ctx, &kind, `SELECT a.executor_kind FROM agent a LEFT JOIN user u ON u.id=a.robot_user_id
       WHERE a.scope_kind=? AND a.scope_key=? AND a.id=? AND a.agent_type='service' AND a.deleted_at IS NULL
       AND (?=0 OR (a.enabled=1 AND a.default_model_binding_id IS NOT NULL))
       AND (a.executor_kind='chat_user' OR (a.executor_kind='robot' AND (?=0 OR (u.status='active' AND u.deleted_at IS NULL))))`, scope.Kind, scope.ID, id, active, active)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return kind, err
}
