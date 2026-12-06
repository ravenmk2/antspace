package integrations

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type GitLabIssueTarget struct {
	IID uint64 `json:"iid"`
}

func (t GitLabIssueTarget) path() string { return "/" + strconv.FormatUint(t.IID, 10) }

type gitLabPagination struct {
	Page int `json:"page"`
	Size int `json:"page_size"`
}

type GitLabIssueQuery struct {
	gitLabPagination
	State  string   `json:"state"`
	Search string   `json:"search"`
	Labels []string `json:"labels"`
}

type GitLabIssueNoteQuery struct {
	GitLabIssueTarget
	gitLabPagination
	ActivityFilter string `json:"activity_filter"`
	OrderBy        string `json:"order_by"`
	Sort           string `json:"sort"`
}

type GitLabIssueFields struct {
	Title       *string  `json:"title"`
	Description *string  `json:"description"`
	Labels      []string `json:"labels"`
}

type GitLabIssueUpdate struct {
	GitLabIssueTarget
	GitLabIssueFields
	StateEvent   string   `json:"state_event"`
	AddLabels    []string `json:"add_labels"`
	RemoveLabels []string `json:"remove_labels"`
}

type GitLabIssueNoteCreate struct {
	GitLabIssueTarget
	Body     string `json:"body"`
	Internal bool   `json:"internal"`
}

type GitLabIssueUser struct {
	Username string `json:"username"`
	Name     string `json:"name"`
}

type GitLabIssueSummary struct {
	IID       uint64   `json:"iid"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Labels    []string `json:"labels"`
	WebURL    string   `json:"web_url"`
	UpdatedAt string   `json:"updated_at"`
}

type GitLabIssue struct {
	GitLabIssueSummary
	Description    string            `json:"description"`
	Author         GitLabIssueUser   `json:"author"`
	Assignees      []GitLabIssueUser `json:"assignees"`
	CreatedAt      string            `json:"created_at"`
	ClosedAt       *string           `json:"closed_at"`
	UserNotesCount int               `json:"user_notes_count"`
}

type gitLabIssueResponse struct {
	GitLabIssue
	ID        uint64      `json:"id"`
	ProjectID json.Number `json:"project_id"`
}

func (v *gitLabIssueResponse) valid(project string, iid uint64) bool {
	return v.ProjectID.String() == project && v.IID > 0 && (iid == 0 || iid == v.IID) &&
		v.State != "" && v.Title != "" && v.WebURL != "" && safeRepoURL(&v.WebURL, false)
}

type GitLabIssueNote struct {
	ID        uint64          `json:"id"`
	Body      string          `json:"body"`
	Author    GitLabIssueUser `json:"author"`
	System    bool            `json:"system"`
	Internal  bool            `json:"internal"`
	CreatedAt string          `json:"created_at"`
	UpdatedAt string          `json:"updated_at"`
}

type gitLabIssueNoteResponse struct {
	GitLabIssueNote
	ProjectID    json.Number `json:"project_id"`
	NoteableID   uint64      `json:"noteable_id"`   //nolint:misspell // GitLab's wire spelling.
	NoteableIID  uint64      `json:"noteable_iid"`  //nolint:misspell // GitLab's wire spelling.
	NoteableType string      `json:"noteable_type"` //nolint:misspell // GitLab's wire spelling.
}

func (g *GitLabClient) issueNoteValidator(ctx context.Context, target GitLabIssueTarget) func(gitLabIssueNoteResponse) (GitLabIssueNote, error) {
	var issueID uint64
	return func(row gitLabIssueNoteResponse) (GitLabIssueNote, error) {
		if row.ID == 0 || row.NoteableIID != target.IID || row.NoteableType != "Issue" {
			return GitLabIssueNote{}, g.invalidResponse()
		}
		if row.ProjectID != "" {
			if row.ProjectID.String() != g.projectID {
				return GitLabIssueNote{}, g.invalidResponse()
			}
			return row.GitLabIssueNote, nil
		}
		// Some GitLab versions identify the parent by its global ID alone.
		if row.NoteableID == 0 {
			return GitLabIssueNote{}, g.invalidResponse()
		}
		if issueID == 0 {
			var issue gitLabIssueResponse
			if _, err := g.request(ctx, http.MethodGet, target.path(), nil, http.StatusOK, nil, &issue); err != nil {
				return GitLabIssueNote{}, err
			}
			if !issue.valid(g.projectID, target.IID) {
				return GitLabIssueNote{}, g.invalidResponse()
			}
			issueID = issue.ID
		}
		if issueID != row.NoteableID {
			return GitLabIssueNote{}, g.invalidResponse()
		}
		return row.GitLabIssueNote, nil
	}
}

type GitLabPage[T any] struct {
	Items    []T  `json:"items"`
	Page     int  `json:"page"`
	Size     int  `json:"page_size"`
	NextPage *int `json:"next_page"`
}

func gitLabListPage[Row, Item any](ctx context.Context, g *GitLabClient, suffix string, query url.Values, p gitLabPagination, projectRow func(Row) (Item, error)) (GitLabPage[Item], error) {
	if p.Page == 0 {
		p.Page = 1
	}
	if p.Size == 0 {
		p.Size = 20
	}
	query.Set("page", strconv.Itoa(p.Page))
	query.Set("per_page", strconv.Itoa(p.Size))
	var rows []Row
	header, err := g.request(ctx, http.MethodGet, suffix, query, http.StatusOK, nil, &rows)
	if err != nil {
		return GitLabPage[Item]{}, err
	}
	if rows == nil {
		return GitLabPage[Item]{}, g.invalidResponse()
	}
	next, err := g.nextPage(header, p.Page)
	if err != nil {
		return GitLabPage[Item]{}, err
	}
	page := GitLabPage[Item]{Items: make([]Item, 0, len(rows)), Page: p.Page, Size: p.Size, NextPage: next}
	for _, row := range rows {
		item, err := projectRow(row)
		if err != nil {
			return GitLabPage[Item]{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

// GitLab accepts label names as a comma-separated string. Each platform array
// element must correspond to exactly one label.
func (g *GitLabClient) issueLabelNames(labels []string) (string, error) {
	for _, label := range labels {
		if strings.TrimSpace(label) == "" || strings.Contains(label, ",") {
			return "", g.failure("INVALID_ARGUMENTS", "请为每个标签提供单独的非空名称，名称不能包含逗号。")
		}
	}
	return strings.Join(labels, ","), nil
}

func (g *GitLabClient) ListIssues(ctx context.Context, in GitLabIssueQuery) (GitLabPage[GitLabIssueSummary], error) {
	query := url.Values{"scope": {"all"}}
	if in.State != "" && in.State != "all" {
		query.Set("state", in.State)
	}
	if in.Search != "" {
		query.Set("search", in.Search)
	}
	if len(in.Labels) > 0 {
		names, err := g.issueLabelNames(in.Labels)
		if err != nil {
			return GitLabPage[GitLabIssueSummary]{}, err
		}
		query.Set("labels", names)
	}
	return gitLabListPage(ctx, g, "", query, in.gitLabPagination, func(row gitLabIssueResponse) (GitLabIssueSummary, error) {
		if !row.valid(g.projectID, 0) {
			return GitLabIssueSummary{}, g.invalidResponse()
		}
		return row.GitLabIssueSummary, nil
	})
}

func (g *GitLabClient) GetIssue(ctx context.Context, in GitLabIssueTarget) (GitLabIssue, error) {
	return g.issueRequest(ctx, http.MethodGet, in.path(), http.StatusOK, in.IID, nil)
}

func (g *GitLabClient) CreateIssue(ctx context.Context, in GitLabIssueFields) (GitLabIssue, error) {
	if in.Title == nil {
		return GitLabIssue{}, g.failure("INVALID_ARGUMENTS", "请提供 Issue 标题。")
	}
	body, err := g.issueWriteBody(in)
	if err != nil {
		return GitLabIssue{}, err
	}
	return g.issueRequest(ctx, http.MethodPost, "", http.StatusCreated, 0, body)
}

func (g *GitLabClient) issueWriteBody(in GitLabIssueFields) (map[string]string, error) {
	body := map[string]string{}
	if in.Title != nil {
		if strings.TrimSpace(*in.Title) == "" {
			return nil, g.failure("INVALID_ARGUMENTS", "Issue 标题需要包含文本。")
		}
		body["title"] = *in.Title
	}
	if in.Description != nil {
		if hasGitLabQuickAction(*in.Description) {
			return nil, g.failure("QUICK_ACTION_NOT_ALLOWED", "Issue 描述包含独立的斜杠指令行。请使用结构化参数。")
		}
		body["description"] = *in.Description
	}
	if in.Labels != nil {
		names, err := g.issueLabelNames(in.Labels)
		if err != nil {
			return nil, err
		}
		body["labels"] = names
	}
	return body, nil
}

func (g *GitLabClient) UpdateIssue(ctx context.Context, in GitLabIssueUpdate) (GitLabIssue, error) {
	body, err := g.issueWriteBody(in.GitLabIssueFields)
	if err != nil {
		return GitLabIssue{}, err
	}
	if in.StateEvent != "" {
		body["state_event"] = in.StateEvent
	}
	for key, labels := range map[string][]string{"add_labels": in.AddLabels, "remove_labels": in.RemoveLabels} {
		if labels != nil {
			names, err := g.issueLabelNames(labels)
			if err != nil {
				return GitLabIssue{}, err
			}
			body[key] = names
		}
	}
	if len(body) == 0 {
		return GitLabIssue{}, g.failure("INVALID_ARGUMENTS", "请至少提供一个 Issue 更新字段。")
	}
	return g.issueRequest(ctx, http.MethodPut, in.path(), http.StatusOK, in.IID, body)
}

func (g *GitLabClient) issueRequest(ctx context.Context, method, suffix string, status int, iid uint64, body any) (GitLabIssue, error) {
	var row gitLabIssueResponse
	_, err := g.request(ctx, method, suffix, nil, status, body, &row)
	if err != nil {
		return GitLabIssue{}, err
	}
	if !row.valid(g.projectID, iid) {
		if method == http.MethodGet {
			return GitLabIssue{}, g.invalidResponse()
		}
		return GitLabIssue{}, g.unknown()
	}
	if row.Assignees == nil {
		row.Assignees = []GitLabIssueUser{}
	}
	return row.GitLabIssue, nil
}

func (g *GitLabClient) ListIssueNotes(ctx context.Context, in GitLabIssueNoteQuery) (GitLabPage[GitLabIssueNote], error) {
	query := url.Values{}
	for key, value := range map[string]string{"sort": in.Sort, "order_by": in.OrderBy, "activity_filter": in.ActivityFilter} {
		if value != "" {
			query.Set(key, value)
		}
	}
	return gitLabListPage(ctx, g, in.path()+"/notes", query, in.gitLabPagination, g.issueNoteValidator(ctx, in.GitLabIssueTarget))
}

func (g *GitLabClient) CreateIssueNote(ctx context.Context, in GitLabIssueNoteCreate) (GitLabIssueNote, error) {
	if strings.TrimSpace(in.Body) == "" {
		return GitLabIssueNote{}, g.failure("INVALID_ARGUMENTS", "评论正文需要包含文本。")
	}
	if hasGitLabQuickAction(in.Body) {
		return GitLabIssueNote{}, g.failure("QUICK_ACTION_NOT_ALLOWED", "评论正文包含独立的斜杠指令行。")
	}
	body := struct {
		Body     string `json:"body"`
		Internal bool   `json:"internal,omitempty"`
	}{in.Body, in.Internal}
	var row gitLabIssueNoteResponse
	_, err := g.request(ctx, http.MethodPost, in.path()+"/notes", nil, http.StatusCreated, body, &row)
	if err != nil {
		return GitLabIssueNote{}, err
	}
	note, err := g.issueNoteValidator(ctx, in.GitLabIssueTarget)(row)
	if err != nil || in.Internal != row.Internal || row.System {
		return GitLabIssueNote{}, g.unknown()
	}
	return note, nil
}
