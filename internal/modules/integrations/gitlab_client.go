package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ravenmk2/antspace/internal/agentcore"
	c "github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type GitLabResource string

const (
	GitLabMergeRequests GitLabResource = "/merge_requests"
	GitLabIssues        GitLabResource = "/issues"
	GitLabBranches      GitLabResource = "/repository/branches"
	GitLabTags          GitLabResource = "/repository/tags"
	GitLabUploads       GitLabResource = "/uploads"
)

type GitLabClient struct {
	resource  GitLabResource
	client    *http.Client
	endpoint  string
	projectID string
	token     string
}

func (s *Service) AgentGitLabClient(ctx context.Context, auth agentcore.Authorization, connID uint64, projectRef string, resource GitLabResource) (*GitLabClient, error) {
	var client *GitLabClient
	err := s.agentAccess(ctx, auth, func(tx identity.Tx, user *identity.User, r Repository) error {
		scope := CredentialOwnership{Type: auth.AgentScopeKind, Owner: uint64(auth.AgentScopeID)}
		switch scope.Type {
		case "team", "project":
			if err := agentCollaborationAccess(tx, user, auth, c.Kind(scope.Type), scope.Owner); err != nil {
				return err
			}
		case "platform":
			if scope.Owner != 0 {
				return fail()
			}
		default:
			return fail()
		}
		conn, err := r.Connection(connID)
		if err != nil {
			return err
		}
		if conn == nil || conn.Type != "gitlab" {
			return fail()
		}
		allowed, err := ConnectionAllowed(r, conn, scope)
		if err != nil {
			return err
		}
		if !allowed {
			return fail()
		}
		// A platform assistant still acts with its execution account's connection access.
		if scope.Type == "platform" {
			allowed, err = userConnectionAllowed(r, conn, user.ID)
			if err != nil {
				return err
			}
			if !allowed {
				return fail()
			}
		}
		if !conn.Enabled {
			return httpx.E(409, "RESOURCE_DISABLED", "服务连接已停用")
		}
		snap, err := s.preferredRepoSnapshot(r, conn, true, CredentialOwnership{Type: "user", Owner: user.ID})
		if err != nil {
			return err
		}
		cfg := &snap.Connection.Config
		base, err := secureGitBase(cfg)
		if err != nil {
			return err
		}
		if validateToken(snap.Token) != nil {
			return unavailable()
		}
		client = &GitLabClient{
			resource: resource,
			client: &http.Client{
				Transport:     transport(cfg),
				Timeout:       10 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
			endpoint: strings.TrimRight(base.String(), "/") + "/api/v4/projects",
			token:    snap.Token,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Resolve outside the transaction. All subsequent operations use the pinned numeric ID.
	if err := client.selectProject(ctx, projectRef); err != nil {
		return nil, err
	}
	return client, nil
}

func validGitLabProjectPath(path string) bool {
	if !validRepoText(path, 2048) || !strings.Contains(path, "/") || strings.ContainsAny(path, "%?#:\\") || strings.ContainsFunc(path, unicode.IsSpace) {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (g *GitLabClient) selectProject(ctx context.Context, projectRef string) error {
	id := projectRef
	if _, err := c.ID(id); err != nil {
		if !validGitLabProjectPath(projectRef) {
			return g.failure("INVALID_ARGUMENTS", "project 需要是 GitLab 数字项目 ID 或未编码的完整命名空间路径。")
		}
		var project gitLabRepo
		if _, err := g.request(ctx, http.MethodGet, "/"+url.PathEscape(projectRef), nil, http.StatusOK, nil, &project); err != nil {
			return err
		}
		id = project.ID.String()
		if _, err := c.ID(id); err != nil || !strings.EqualFold(project.Path, projectRef) {
			return g.invalidResponse()
		}
	}
	g.projectID = id
	g.endpoint += "/" + id + string(g.resource)
	return nil
}

type GitLabFailure struct {
	Code    string
	Message string
	Unknown bool
}

func (e *GitLabFailure) Error() string { return e.Code }

func (g *GitLabClient) requestFailed(ctx context.Context, err error, write bool) error {
	if write {
		return g.unknown()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return g.failure("TIMEOUT", "GitLab 请求超时。")
	}
	if ctx.Err() != nil {
		return g.failure("CANCELLED", "GitLab 请求已取消。")
	}
	return g.failure("UNAVAILABLE", "无法访问 GitLab API。")
}

func (g *GitLabClient) request(ctx context.Context, method, suffix string, query url.Values, status int, input, output any) (http.Header, error) {
	write := method != http.MethodGet
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	endpoint := g.endpoint + suffix
	if len(query) != 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, g.failure("UNAVAILABLE", "GitLab 请求地址无效。")
	}
	if err = ctx.Err(); err != nil {
		return nil, g.requestFailed(ctx, err, false)
	}
	req.Header.Set("PRIVATE-TOKEN", g.token)
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := g.client.Do(req)
	if err != nil {
		return nil, g.requestFailed(ctx, err, write)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != status {
		if g.resource == GitLabMergeRequests {
			return nil, mrStatusError(res.StatusCode, write, strings.HasSuffix(suffix, "/merge"))
		}
		return nil, g.statusError(res.StatusCode, write)
	}
	if status == http.StatusNoContent {
		return res.Header, nil
	}
	const maxBodyBytes = 16 << 20
	limited := &io.LimitedReader{R: res.Body, N: maxBodyBytes + 1}
	decoder := json.NewDecoder(limited)
	err = decoder.Decode(output)
	if err == nil {
		var extra json.RawMessage
		err = decoder.Decode(&extra)
		if errors.Is(err, io.EOF) && limited.N > 0 {
			return res.Header, nil
		}
	}
	if write {
		return nil, g.unknown()
	}
	return nil, g.invalidResponse()
}

func (g *GitLabClient) nextPage(header http.Header, current int) (*int, error) {
	raw := strings.TrimSpace(header.Get("X-Next-Page"))
	if raw == "" {
		for _, link := range strings.Split(strings.Join(header.Values("Link"), ","), ",") {
			address, relation, ok := strings.Cut(strings.TrimSpace(link), ">;")
			if !ok || !strings.HasPrefix(address, "<") || strings.TrimSpace(relation) != `rel="next"` {
				continue
			}
			next, err := url.Parse(address[1:])
			if err != nil || next.Query().Get("page") == "" {
				return nil, g.invalidResponse()
			}
			raw = next.Query().Get("page")
			break
		}
	}
	if raw == "" {
		return nil, nil
	}
	page, err := strconv.Atoi(raw)
	if err != nil || page != current+1 {
		return nil, g.invalidResponse()
	}
	return &page, nil
}

func (g *GitLabClient) failure(code, message string) *GitLabFailure {
	if g.resource == GitLabUploads {
		return &GitLabFailure{Code: "GITLAB_UPLOAD_" + code, Message: message}
	}
	if g.resource == GitLabMergeRequests {
		return mrError(code, message)
	}
	if g.resource == GitLabIssues {
		return &GitLabFailure{Code: "GITLAB_ISSUE_" + code, Message: message}
	}
	return &GitLabFailure{Code: "GITLAB_REF_" + code, Message: message}
}

func (g *GitLabClient) unknown() *GitLabFailure {
	if g.resource == GitLabUploads {
		return &GitLabFailure{Code: "GITLAB_UPLOAD_OUTCOME_UNKNOWN", Message: "无法确认附件是否已上传，请勿自动重试。", Unknown: true}
	}
	if g.resource == GitLabMergeRequests {
		return mrUnknown()
	}
	if g.resource == GitLabIssues {
		return &GitLabFailure{Code: "GITLAB_ISSUE_OUTCOME_UNKNOWN", Message: "GitLab 写入结果未确认。请查询 Issue 或评论列表，核对结果后再决定是否重试。", Unknown: true}
	}
	return &GitLabFailure{Code: "GITLAB_REF_OUTCOME_UNKNOWN", Message: "GitLab 写入结果未确认。请按名称查询分支或 Tag，再决定是否重试。", Unknown: true}
}

func (g *GitLabClient) invalidResponse() error {
	if g.resource == GitLabUploads {
		return g.failure("INVALID_RESPONSE", "GitLab 返回了无效的附件响应。")
	}
	if g.resource == GitLabMergeRequests {
		return mrInvalidResponse()
	}
	if g.resource == GitLabIssues {
		return g.failure("INVALID_RESPONSE", "GitLab 返回了无效或过大的 Issue 或评论响应。")
	}
	return g.failure("INVALID_RESPONSE", "GitLab 返回了无效或过大的分支或 Tag 响应。")
}

func (g *GitLabClient) statusError(status int, write bool) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return g.failure("ACCESS_DENIED", "GitLab 拒绝访问。请检查执行账号的凭证、项目权限及保护规则。")
	case http.StatusNotFound:
		return g.failure("NOT_FOUND", "GitLab 项目或目标资源不存在，或当前凭证不可见。")
	case http.StatusConflict, http.StatusPreconditionFailed:
		return g.failure("CONFLICT", "GitLab 报告写入冲突。请查询目标资源的当前状态。")
	case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusUnprocessableEntity:
		return g.failure("REJECTED", "GitLab 拒绝了参数或当前状态下的操作。")
	case http.StatusTooManyRequests:
		return g.failure("RATE_LIMITED", "GitLab API 请求频率受限，请稍后重试。")
	}
	if write && (status < 400 || status >= 500 || status == http.StatusRequestTimeout) {
		return g.unknown()
	}
	return g.failure("UNAVAILABLE", "GitLab 请求失败。")
}

// GitLab interprets quick actions in issue and MR descriptions and notes.
var gitLabQuickAction = regexp.MustCompile(`(?im)^[\t ]*/[a-z][a-z0-9_+-]*(?:[\t \r]|$)`)

func hasGitLabQuickAction(text string) bool {
	return gitLabQuickAction.MatchString(strings.ReplaceAll(text, "\r", "\n"))
}
