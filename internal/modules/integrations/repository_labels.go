package integrations

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/platform/resourcecode"

	c "github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type ProjectLabel struct {
	ID    uint64 `db:"id" json:"id,string"`
	Code  string `db:"code" json:"code"`
	Name  string `db:"name" json:"name"`
	Color string `db:"color" json:"color"`
}

const RepositoryObjectType = "project_repository"

type ProjectLabelDefinition struct {
	ProjectLabel
	TargetMode      string         `db:"target_mode" json:"target_mode"`
	TargetTypes     []string       `db:"-" json:"target_types"`
	ObjectCount     int            `db:"-" json:"object_count"`
	Counts          map[string]int `db:"-" json:"-"`
	RepositoryCount int            `db:"repository_count" json:"repository_count"`
}
type ProjectLabelWrite struct {
	TargetMode  Field[string]   `json:"target_mode"`
	TargetTypes Field[[]string] `json:"target_types"`
	Code        Field[string]   `json:"code"`
	Name        Field[string]   `json:"name"`
	Color       Field[string]   `json:"color"`
}
type RepositoryLabelsWrite struct {
	IDs Field[[]string] `json:"label_ids"`
}
type ProjectLabelStore interface {
	LabelsVersion(uint64) (uint64, error)
	BumpLabels(uint64) error
	ProjectLabels(uint64) ([]ProjectLabelDefinition, error)
	SaveProjectLabel(uint64, uint64, *ProjectLabelDefinition, bool, bool) error
	DeleteProjectLabel(uint64, uint64) error
	SetRepositoryLabels(uint64, uint64, []uint64) error
}

var labelCodePattern = resourcecode.Pattern
var labelColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func normalizeProjectLabel(w ProjectLabelWrite, current ProjectLabel, create bool) (ProjectLabel, error) {
	if !create && w.Code.Set {
		return current, httpx.Invalid("code", "immutable")
	}
	if create && (!w.Code.Set || w.Code.Null || !labelCodePattern.MatchString(w.Code.Value)) {
		return current, httpx.Invalid("code", "invalid_format")
	}
	if create {
		current.Code = w.Code.Value
	}
	if w.Name.Null || create && !w.Name.Set {
		return current, httpx.Invalid("name", "required")
	}
	if w.Name.Set {
		current.Name = strings.TrimSpace(w.Name.Value)
	}
	if !utf8.ValidString(current.Name) || current.Name == "" || utf8.RuneCountInString(current.Name) > 100 || strings.ContainsFunc(current.Name, unicode.IsControl) {
		return current, httpx.Invalid("name", "invalid_value")
	}
	if w.Color.Null || create && !w.Color.Set {
		return current, httpx.Invalid("color", "required")
	}
	if w.Color.Set {
		current.Color = strings.ToUpper(w.Color.Value)
	}
	if !labelColorPattern.MatchString(current.Color) {
		return current, httpx.Invalid("color", "invalid_format")
	}
	return current, nil
}

func (l ProjectLabelDefinition) applies(kind string) bool {
	return l.TargetMode == "all" || (l.TargetMode == "selected" && slices.Contains(l.TargetTypes, kind))
}

func normalizeLabelScope(w ProjectLabelWrite, current ProjectLabelDefinition, legacy bool) (ProjectLabelDefinition, error) {
	next := current
	if legacy {
		if w.TargetMode.Set || w.TargetTypes.Set {
			return current, httpx.Invalid("target_mode", "unsupported")
		}
		if current.ID == 0 {
			next.TargetMode = "selected"
			next.TargetTypes = []string{RepositoryObjectType}
		}
		return next, nil
	}
	if w.TargetMode.Set {
		next.TargetMode = w.TargetMode.Value
	}
	if w.TargetTypes.Null {
		return current, httpx.Invalid("target_types", "invalid_value")
	}
	if w.TargetTypes.Set {
		next.TargetTypes = slices.Clone(w.TargetTypes.Value)
	} else if next.TargetMode == "all" {
		next.TargetTypes = []string{}
	}
	switch next.TargetMode {
	case "all":
		if len(next.TargetTypes) > 0 {
			return current, httpx.Invalid("target_types", "must_be_empty")
		}
		next.TargetTypes = []string{}
	case "selected":
		if len(next.TargetTypes) == 0 {
			return current, httpx.Invalid("target_types", "required")
		}
		// Only object kinds with a project ownership and lifecycle implementation can be selected.
		if w.TargetTypes.Set {
			slices.Sort(next.TargetTypes)
			for n, kind := range next.TargetTypes {
				if kind != RepositoryObjectType || n > 0 && kind == next.TargetTypes[n-1] {
					return current, httpx.Invalid("target_types", "invalid_or_duplicate")
				}
			}
		}
	default:
		return current, httpx.Invalid("target_mode", "invalid_value")
	}
	return next, nil
}

func (s *Service) ProjectLabels(ctx context.Context, raw string, pid uint64, kind string) (Result, *identity.Auth, error) {
	var out Result
	if kind != "" && kind != RepositoryObjectType {
		return out, nil, httpx.Invalid("object_type", "unsupported")
	}
	a, e := s.projectAccess(ctx, raw, pid, false, func(tx identity.Tx, _ *identity.Auth, _ *c.Resource) error {
		store, ok := tx.(ProjectLabelStore)
		if !ok {
			return integrity()
		}
		rows, err := store.ProjectLabels(pid)
		if err != nil {
			return err
		}
		if kind != "" {
			rows = slices.DeleteFunc(rows, func(v ProjectLabelDefinition) bool { return !v.applies(kind) })
		}
		version, err := store.LabelsVersion(pid)
		if err != nil {
			return err
		}
		tag := s.tag("project-labels", pid, "/", version)
		out = Result{Data: map[string]any{"items": rows, "mutation_version": tag}, CollectionTag: tag}
		return nil
	})
	return out, a, e
}

func (s *Service) WriteProjectLabel(ctx context.Context, raw string, pid, id uint64, w ProjectLabelWrite, remove, legacy bool, tag string, meta identity.Metadata) (Result, *identity.Auth, error) {
	var out Result
	a, e := s.projectAccess(ctx, raw, pid, true, func(tx identity.Tx, a *identity.Auth, _ *c.Resource) error {
		store, ok := tx.(ProjectLabelStore)
		if !ok {
			return integrity()
		}
		version, err := store.LabelsVersion(pid)
		if err != nil {
			return err
		}
		if err = check(tag, s.tag("project-labels", pid, "/", version)); err != nil {
			return err
		}
		rows, err := store.ProjectLabels(pid)
		if err != nil {
			return err
		}
		var current ProjectLabelDefinition
		for _, v := range rows {
			if v.ID == id {
				current = v
				break
			}
		}
		if id != 0 && (current.ID == 0 || legacy && !current.applies(RepositoryObjectType)) {
			return fail()
		}
		next := current
		action := "deleted"
		changed := remove
		displayChanged := false
		if remove {
			if err = store.DeleteProjectLabel(pid, id); err != nil {
				return err
			}
		} else {
			next, err = normalizeLabelScope(w, current, legacy)
			if err != nil {
				return err
			}
			next.ProjectLabel, err = normalizeProjectLabel(w, current.ProjectLabel, id == 0)
			if err != nil {
				return err
			}
			for _, v := range rows {
				if v.Code == next.Code && v.ID != id {
					return httpx.E(409, "LABEL_CODE_EXISTS", "标签编码已存在")
				}
			}
			conflict := httpx.E(409, "LABEL_SCOPE_IN_USE", "请先解除超出适用范围的标签绑定")
			for kind, count := range current.Counts {
				if !next.applies(kind) {
					conflict.Details = append(conflict.Details, httpx.Detail{Field: "target_types", Code: "in_use", Context: map[string]any{"object_type": kind, "count": count}})
				}
			}
			if len(conflict.Details) > 0 {
				return conflict
			}
			displayChanged = next.ProjectLabel != current.ProjectLabel
			changed = displayChanged || next.TargetMode != current.TargetMode || !slices.Equal(next.TargetTypes, current.TargetTypes)
			if changed {
				if err = store.SaveProjectLabel(pid, a.User.ID, &next, id == 0, displayChanged); err != nil {
					return err
				}
			}
			action = "updated"
			if id == 0 {
				action = "created"
			}
		}
		if changed {
			if err = store.BumpLabels(pid); err != nil {
				return err
			}
			version++
			if err = audit(tx, a, "project_label", next.ID, next.Name, action, map[string]any{"project_id": fmt.Sprint(pid), "code": next.Code, "name": next.Name, "color": next.Color, "target_mode": next.TargetMode, "target_types": next.TargetTypes}, meta); err != nil {
				return err
			}
		}
		resultTag := s.tag("project-labels", pid, "/", version)
		out = Result{Data: map[string]any{"item": next, "removed": remove, "mutation_version": resultTag}, CollectionTag: resultTag}
		return nil
	})
	return out, a, e
}

func (s *Service) SetRepositoryLabels(ctx context.Context, raw string, pid, rid uint64, w RepositoryLabelsWrite, tag string, meta identity.Metadata) (Result, *identity.Auth, error) {
	var out Result
	if !w.IDs.Set || w.IDs.Null {
		return out, nil, httpx.Invalid("label_ids", "required")
	}
	ids := make([]uint64, 0, len(w.IDs.Value))
	seen := map[uint64]bool{}
	for _, rawID := range w.IDs.Value {
		id, e := c.ID(rawID)
		if e != nil || seen[id] {
			return out, nil, httpx.Invalid("label_ids", "invalid_or_duplicate")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	a, e := s.projectRepoAccess(ctx, raw, pid, true, func(tx identity.Tx, _ Repository, r ProjectRepoStore, a *identity.Auth, _ *c.Resource) error {
		store, ok := r.(ProjectLabelStore)
		if !ok {
			return integrity()
		}
		row, err := r.ProjectRepo(pid, rid)
		if err != nil {
			return err
		}
		if row == nil {
			return fail()
		}
		s.decorateRepo(row)
		if err = check(tag, row.ETag); err != nil {
			return err
		}
		labels, err := store.ProjectLabels(pid)
		if err != nil {
			return err
		}
		valid := map[uint64]bool{}
		for _, v := range labels {
			valid[v.ID] = v.applies(RepositoryObjectType)
		}
		for _, id := range ids {
			if !valid[id] {
				return httpx.Invalid("label_ids", "unavailable")
			}
		}
		old := make([]uint64, 0, len(row.Labels))
		for _, v := range row.Labels {
			old = append(old, v.ID)
		}
		slices.Sort(old)
		if !slices.Equal(old, ids) {
			if err = store.SetRepositoryLabels(pid, rid, ids); err != nil {
				return err
			}
			if err = store.BumpLabels(pid); err != nil {
				return err
			}
			if err = r.BumpRepos(pid); err != nil {
				return err
			}
			if err = audit(tx, a, "project_repository", rid, row.FullPath, "labels_updated", map[string]any{"project_id": fmt.Sprint(pid), "label_ids": w.IDs.Value}, meta); err != nil {
				return err
			}
			row, err = r.ProjectRepo(pid, rid)
			if err != nil {
				return err
			}
			s.decorateRepo(row)
		}
		version, err := r.RepoVersion(pid)
		if err != nil {
			return err
		}
		out = Result{Data: row, Tag: row.ETag, CollectionTag: s.repoTag(pid, version)}
		return nil
	})
	return out, a, e
}
