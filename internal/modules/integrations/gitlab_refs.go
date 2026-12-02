package integrations

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type GitLabRefQuery struct {
	Search string `json:"search"`
	Page   int    `json:"page"`
	Size   int    `json:"page_size"`
}

type GitLabRefName struct {
	Name string `json:"name"`
}

type GitLabRefCreate struct {
	Name    string  `json:"name"`
	Ref     string  `json:"ref"`
	Message *string `json:"message,omitempty"`
}

type GitLabRef struct {
	Name      string  `json:"name"`
	CommitSHA string  `json:"commit_sha"`
	Protected bool    `json:"protected"`
	Default   *bool   `json:"default,omitempty"`
	CanPush   *bool   `json:"can_push,omitempty"`
	Message   *string `json:"message,omitempty"`
}

type GitLabRefPage struct {
	Items    []GitLabRef `json:"items"`
	Page     int         `json:"page"`
	Size     int         `json:"page_size"`
	NextPage *int        `json:"next_page"`
}

type gitLabRefResponse struct {
	Name      string  `json:"name"`
	Protected *bool   `json:"protected"`
	Default   *bool   `json:"default"`
	CanPush   *bool   `json:"can_push"`
	Message   *string `json:"message"`
	Commit    struct {
		ID string `json:"id"`
	} `json:"commit"`
}

func validGitLabRefName(name string) bool {
	if strings.ContainsAny(name, " ~^:?*[\\") || strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".") {
		return false
	}
	for _, c := range name {
		if c < 32 || c == 127 {
			return false
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func (row gitLabRefResponse) result(resource GitLabResource, name string) (GitLabRef, bool) {
	sha := row.Commit.ID
	if !validGitLabRefName(row.Name) || (name != "" && name != row.Name) || row.Protected == nil || (len(sha) != 40 && len(sha) != 64) {
		return GitLabRef{}, false
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return GitLabRef{}, false
	}
	out := GitLabRef{Name: row.Name, CommitSHA: sha, Protected: *row.Protected}
	if resource == GitLabBranches {
		if row.Default == nil || row.CanPush == nil {
			return GitLabRef{}, false
		}
		out.Default, out.CanPush = row.Default, row.CanPush
	} else if name != "" {
		out.Message = row.Message
	}
	return out, true
}

func (g *GitLabClient) ListRefs(ctx context.Context, q GitLabRefQuery) (GitLabRefPage, error) {
	if q.Page == 0 {
		q.Page = 1
	}
	if q.Size == 0 {
		q.Size = 20
	}
	query := url.Values{"page": {strconv.Itoa(q.Page)}, "per_page": {strconv.Itoa(q.Size)}}
	if q.Search != "" {
		query.Set("search", q.Search)
	}
	var rows []gitLabRefResponse
	header, err := g.request(ctx, http.MethodGet, "", query, http.StatusOK, nil, &rows)
	if err != nil {
		return GitLabRefPage{}, err
	}
	if rows == nil {
		return GitLabRefPage{}, g.invalidResponse()
	}
	next, err := g.nextPage(header, q.Page)
	if err != nil {
		return GitLabRefPage{}, err
	}
	page := GitLabRefPage{Items: make([]GitLabRef, 0, len(rows)), Page: q.Page, Size: q.Size, NextPage: next}
	for _, row := range rows {
		ref, ok := row.result(g.resource, "")
		if !ok {
			return GitLabRefPage{}, g.invalidResponse()
		}
		page.Items = append(page.Items, ref)
	}
	return page, nil
}

func (g *GitLabClient) GetRef(ctx context.Context, in GitLabRefName) (GitLabRef, error) {
	if !validGitLabRefName(in.Name) {
		return GitLabRef{}, g.failure("INVALID_ARGUMENTS", "请提供完整、有效的分支或 Tag 名称。")
	}
	var row gitLabRefResponse
	_, err := g.request(ctx, http.MethodGet, "/"+url.PathEscape(in.Name), nil, http.StatusOK, nil, &row)
	if err != nil {
		return GitLabRef{}, err
	}
	out, ok := row.result(g.resource, in.Name)
	if !ok {
		return GitLabRef{}, g.invalidResponse()
	}
	return out, nil
}

func (g *GitLabClient) CreateRef(ctx context.Context, in GitLabRefCreate) (GitLabRef, error) {
	if !validGitLabRefName(in.Name) || !validGitLabRefName(in.Ref) {
		return GitLabRef{}, g.failure("INVALID_ARGUMENTS", "请提供有效的名称和起始 ref。")
	}
	body := map[string]string{"ref": in.Ref}
	if g.resource == GitLabBranches {
		body["branch"] = in.Name
	} else {
		body["tag_name"] = in.Name
		if in.Message != nil {
			if strings.TrimSpace(*in.Message) == "" {
				return GitLabRef{}, g.failure("INVALID_ARGUMENTS", "附注 Tag 的 message 需要包含文本。")
			}
			body["message"] = *in.Message
		}
	}
	var row gitLabRefResponse
	_, err := g.request(ctx, http.MethodPost, "", nil, http.StatusCreated, body, &row)
	if err != nil {
		// GitLab versions can report an existing name as a generic rejection.
		var failure *GitLabFailure
		if errors.As(err, &failure) && failure.Code == "GITLAB_REF_REJECTED" {
			if _, getErr := g.GetRef(ctx, GitLabRefName{Name: in.Name}); getErr == nil {
				return GitLabRef{}, g.failure("CONFLICT", "此名称已存在。请查询并核对当前提交。")
			}
		}
		return GitLabRef{}, err
	}
	out, ok := row.result(g.resource, in.Name)
	if !ok {
		return GitLabRef{}, g.unknown()
	}
	return out, nil
}

func (g *GitLabClient) DeleteRef(ctx context.Context, in GitLabRefName) (GitLabRefName, error) {
	if !validGitLabRefName(in.Name) {
		return GitLabRefName{}, g.failure("INVALID_ARGUMENTS", "请提供完整、有效的分支或 Tag 名称。")
	}
	_, err := g.request(ctx, http.MethodDelete, "/"+url.PathEscape(in.Name), nil, http.StatusNoContent, nil, nil)
	if err != nil {
		return GitLabRefName{}, err
	}
	return in, nil
}

func (g *GitLabClient) refStatusError(status int, write bool) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return g.failure("ACCESS_DENIED", "GitLab 拒绝访问。请检查执行账号的凭证、项目权限及保护规则。")
	case http.StatusNotFound:
		return g.failure("NOT_FOUND", "GitLab 项目、分支或 Tag 不存在，或当前凭证不可见。")
	case http.StatusConflict, http.StatusPreconditionFailed:
		return g.failure("CONFLICT", "GitLab 报告引用冲突。请按名称查询当前状态。")
	case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusUnprocessableEntity:
		return g.failure("REJECTED", "GitLab 拒绝了参数或当前状态下的操作。")
	case http.StatusTooManyRequests:
		return g.failure("RATE_LIMITED", "GitLab API 请求频率受限，请稍后重试。")
	}
	if write && (status < 400 || status >= 500 || status == http.StatusRequestTimeout) {
		return g.unknown()
	}
	return g.failure("UNAVAILABLE", "GitLab 分支或 Tag 请求失败。")
}
