package collaboration

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type PublishActivity struct {
	Title   string `json:"title"`
	Details string `json:"details"`
	Level   int    `json:"level"`
	Target  string `json:"target"`
	Key     string `json:"idempotency_key"`
}

type Activity struct {
	ID          uint64               `db:"id" json:"id,string"`
	SourceName  string               `db:"source_name" json:"source_name"`
	Title       string               `db:"title" json:"title"`
	Details     string               `db:"details" json:"details,omitempty"`
	Level       int                  `db:"level" json:"level"`
	IconKey     string               `db:"icon_key" json:"icon_key,omitempty"`
	Target      string               `db:"target" json:"-"`
	Destination *ActivityDestination `json:"destination,omitempty"`
	HasTarget   bool                 `json:"has_target"`
	CreatedAt   time.Time            `db:"created_at" json:"created_at"`
}

// ParentID supplies routing context for job runs and service sessions.
type ActivityDestination struct {
	Ref         string `json:"ref"`
	ParentID    uint64 `db:"parent_id" json:"parent_id,string,omitempty"`
	SessionType string `db:"session_type" json:"session_type,omitempty"`
}
type ActivityPage struct {
	Items []Activity `json:"items"`
	Next  uint64     `json:"next_before_id,string,omitempty"`
}
type ActivityRepository interface {
	ExistingActivity(project, run uint64, input PublishActivity) (uint64, error)
	InsertActivity(project, run uint64, input PublishActivity) (uint64, error)
	ProjectActivities(project, before uint64, level int) ([]Activity, error)
	ActivityDestination(kind string, id uint64, project *Resource, user *identity.User, current uint64) (*ActivityDestination, error)
}

var activityKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

func (w *PublishActivity) prepare(x agentcore.ExecutionContext, call agentcore.ID) error {
	w.Title = strings.TrimSpace(w.Title)
	if w.Title == "" || utf8.RuneCountInString(w.Title) > 200 || strings.ContainsAny(w.Title, "\r\n") {
		return httpx.Invalid("title", "invalid_title")
	}
	if len(w.Details) > 16<<10 {
		return httpx.Invalid("details", "too_long")
	}
	if w.Level == 0 {
		w.Level = 20
	}
	if w.Level != 10 && w.Level != 20 && w.Level != 30 {
		return httpx.Invalid("level", "invalid_level")
	}
	if w.Key == "" {
		w.Key = fmt.Sprintf(":call/%d", call)
	} else if !activityKey.MatchString(w.Key) {
		return httpx.Invalid("idempotency_key", "invalid_key")
	}
	if w.Target == "agent-sessions/current" {
		w.Target = fmt.Sprintf("agent-sessions/%d", x.Ref.SessionID)
	}
	return nil
}

func resolveActivity(r ActivityRepository, ref string, project *Resource, user *identity.User, current uint64) (*ActivityDestination, error) {
	kind, raw, ok := strings.Cut(ref, "/")
	id, err := ID(raw)
	if !ok || err != nil {
		return nil, nil
	}
	dest, err := r.ActivityDestination(kind, id, project, user, current)
	if dest != nil {
		dest.Ref = ref
	}
	return dest, err
}

func PublishProjectActivity(ctx context.Context, provider identity.Provider, x agentcore.ExecutionContext, call agentcore.ID, w PublishActivity) (uint64, error) {
	if err := w.prepare(x, call); err != nil {
		return 0, err
	}
	var id uint64
	err := WithAgentProject(ctx, provider, x.Authorization, func(tx identity.Tx, p *Resource, user *identity.User) error {
		r, err := repo(tx)
		if err != nil {
			return err
		}
		id, err = r.ExistingActivity(p.ID, uint64(x.Ref.RunID), w)
		if err != nil || id != 0 {
			return err
		}
		if w.Target != "" {
			dest, err := resolveActivity(r, w.Target, p, user, uint64(x.Ref.SessionID))
			if err != nil {
				return err
			}
			if dest == nil {
				return httpx.Invalid("target", "unavailable")
			}
		}
		id, err = r.InsertActivity(p.ID, uint64(x.Ref.RunID), w)
		return err
	})
	return id, err
}

const ActivityPageSize = 20

func (s *Service) Activities(ctx context.Context, raw string, project, before uint64, level int) (ActivityPage, *identity.Auth, error) {
	out := ActivityPage{}
	if level != 10 && level != 20 && level != 30 {
		return out, nil, httpx.Invalid("min_level", "invalid_level")
	}
	a, err := s.read(ctx, raw, func(r Repository, a *identity.Auth) error {
		p, err := r.Resource(Project, project, a.User.ID)
		if err != nil {
			return err
		}
		if err = access(p, a, false); err != nil {
			return err
		}
		out.Items, err = r.ProjectActivities(project, before, level)
		if err != nil {
			return err
		}
		if len(out.Items) > ActivityPageSize {
			out.Items = out.Items[:ActivityPageSize]
			out.Next = out.Items[len(out.Items)-1].ID
		}
		for i := range out.Items {
			item := &out.Items[i]
			item.HasTarget = item.Target != ""
			if item.HasTarget {
				item.Destination, err = resolveActivity(r, item.Target, p, a.User, 0)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	return out, a, err
}
