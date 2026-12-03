package collaboration

import (
	"context"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

// WithAgentProject locks and checks the execution account and project before the write.
func WithAgentProject(ctx context.Context, provider identity.Provider, auth agentcore.Authorization, work func(identity.Tx, *Resource, *identity.User) error) error {
	pid := uint64(auth.AgentScopeID)
	denied := httpx.E(403, "RESOURCE_ACCESS_DENIED", "运行账号没有此项目的访问权限")
	if auth.AgentScopeKind != "project" || pid == 0 || !auth.Allows("project", auth.AgentScopeID, "member") {
		return denied
	}
	store, err := provider()
	if err != nil {
		return err
	}
	return store.Transact(ctx, func(tx identity.Tx) error {
		uid := uint64(auth.AccountID)
		users, err := tx.LockUsers([]uint64{uid})
		if err != nil {
			return err
		}
		user := users[uid]
		if user == nil || user.DeletedAt != nil || user.Status != "active" || user.AuthVersion != uint64(auth.AccountVersion) {
			return denied
		}
		r, err := repo(tx)
		if err != nil {
			return err
		}
		if err = r.LockCollaboration(Project, pid, 0); err != nil {
			return err
		}
		p, err := r.Resource(Project, pid, uid)
		if err != nil {
			return err
		}
		if p == nil || p.EndedAt != nil || (!p.IsMember && user.Role != "admin") {
			return denied
		}
		return work(tx, p, user)
	})
}
