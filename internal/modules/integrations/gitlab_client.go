package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ravenmk2/antspace/internal/agentcore"
	c "github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
)

type GitLabResource string

const (
	GitLabMergeRequests GitLabResource = "/merge_requests"
	GitLabBranches      GitLabResource = "/repository/branches"
	GitLabTags          GitLabResource = "/repository/tags"
)

type GitLabClient struct {
	resource    GitLabResource
	reviewToken func(uint64, string, string) string
	client      *http.Client
	endpoint    string
	projectID   string
	token       string
}

func (s *Service) AgentGitLabClient(ctx context.Context, auth agentcore.Authorization, id uint64, resource GitLabResource) (*GitLabClient, error) {
	var client *GitLabClient
	err := s.agentAccess(ctx, auth, func(tx identity.Tx, user *identity.User, r Repository) error {
		row, conn, err := agentRepoConnection(tx, user, r, auth, id)
		if err != nil {
			return err
		}
		if _, err = c.ID(row.RepoID); err != nil {
			return integrity()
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
			endpoint:  strings.TrimRight(base.String(), "/") + "/api/v4/projects/" + row.RepoID + string(resource),
			projectID: row.RepoID,
			token:     snap.Token,
		}
		return nil
	})
	return client, err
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
		return nil, g.refStatusError(res.StatusCode, write)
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
	if g.resource == GitLabMergeRequests {
		return mrError(code, message)
	}
	return &GitLabFailure{Code: "GITLAB_REF_" + code, Message: message}
}

func (g *GitLabClient) unknown() *GitLabFailure {
	if g.resource == GitLabMergeRequests {
		return mrUnknown()
	}
	return &GitLabFailure{Code: "GITLAB_REF_OUTCOME_UNKNOWN", Message: "GitLab 写入结果未确认。请按名称查询分支或 Tag，再决定是否重试。", Unknown: true}
}

func (g *GitLabClient) invalidResponse() error {
	if g.resource == GitLabMergeRequests {
		return mrInvalidResponse()
	}
	return g.failure("INVALID_RESPONSE", "GitLab 返回了无效或过大的分支或 Tag 响应。")
}
