package integrations

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/ravenmk2/antspace/internal/agentcore"
)

type GitLabMRFields struct {
	Description        *string   `json:"description,omitempty"`
	AssigneeIDs        *[]uint64 `json:"assignee_ids,omitempty"`
	ReviewerIDs        *[]uint64 `json:"reviewer_ids,omitempty"`
	Squash             *bool     `json:"squash,omitempty"`
	RemoveSourceBranch *bool     `json:"remove_source_branch,omitempty"`
}

type GitLabMRCreate struct {
	GitLabMRFields
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	Title        string `json:"title"`
}

type GitLabMRUpdate struct {
	GitLabMRFields
	Title        *string `json:"title,omitempty"`
	TargetBranch *string `json:"target_branch,omitempty"`
	StateEvent   *string `json:"state_event,omitempty"`
}

type GitLabMRMerge struct {
	ReviewToken        string `json:"-"`
	SHA                string `json:"sha"`
	Squash             *bool  `json:"squash,omitempty"`
	RemoveSourceBranch *bool  `json:"should_remove_source_branch,omitempty"`
}

type GitLabMRQuery struct {
	State        string `json:"state"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	Search       string `json:"search"`
	Page         int    `json:"page"`
	Size         int    `json:"page_size"`
}

type GitLabMR struct {
	IID                 uint64  `json:"iid"`
	Title               string  `json:"title"`
	State               string  `json:"state"`
	Draft               bool    `json:"draft"`
	SourceBranch        string  `json:"source_branch"`
	TargetBranch        string  `json:"target_branch"`
	SHA                 string  `json:"sha"`
	WebURL              string  `json:"web_url"`
	DetailedMergeStatus string  `json:"detailed_merge_status"`
	Description         *string `json:"description,omitempty"`
	PipelineStatus      string  `json:"pipeline_status,omitempty"`
}

type GitLabMRPage struct {
	Items    []GitLabMR `json:"items"`
	Page     int        `json:"page"`
	Size     int        `json:"page_size"`
	NextPage *int       `json:"next_page"`
}

type gitLabMRResponse struct {
	GitLabMR
	SourceProject json.Number `json:"source_project_id"`
	TargetProject json.Number `json:"target_project_id"`
	HeadPipeline  *struct {
		Status string `json:"status"`
	} `json:"head_pipeline"`
}

func (v gitLabMRResponse) inProject(id string) bool {
	return v.SourceProject.String() == id && v.TargetProject.String() == id
}

func (v gitLabMRResponse) valid(iid uint64) bool {
	return v.IID > 0 && (iid == 0 || v.IID == iid) && v.State != "" && safeRepoURL(&v.WebURL, false)
}

func (v gitLabMRResponse) result(details bool) GitLabMR {
	out := v.GitLabMR
	if !details {
		out.Description = nil
	} else if v.HeadPipeline != nil {
		out.PipelineStatus = v.HeadPipeline.Status
	}
	return out
}

func mrError(code, message string) *GitLabFailure {
	return &GitLabFailure{Code: "GITLAB_MR_" + code, Message: message}
}

func mrUnknown() *GitLabFailure {
	return &GitLabFailure{
		Code:    "GITLAB_MR_OUTCOME_UNKNOWN",
		Message: "GitLab 写入结果未确认。请按 IID 查询 MR，创建请求则按源和目标分支查找，再决定是否重试。",
		Unknown: true,
	}
}

// GitLab interprets slash commands in MR descriptions, including /merge.
var mrQuickAction = regexp.MustCompile(`(?im)^[\t ]*/[a-z][a-z0-9_+-]*(?:[\t \r]|$)`)

func validateMRDescription(desc *string) error {
	if desc != nil && mrQuickAction.MatchString(strings.ReplaceAll(*desc, "\r", "\n")) {
		return mrError("QUICK_ACTION_NOT_ALLOWED", "MR 描述包含独立的斜杠指令行。请用行内代码引用指令，或使用对应的结构化参数。")
	}
	return nil
}

func (g *GitLabClient) Create(ctx context.Context, input GitLabMRCreate) (GitLabMR, error) {
	if err := validateMRDescription(input.Description); err != nil {
		return GitLabMR{}, err
	}
	return g.write(ctx, http.MethodPost, "", http.StatusCreated, 0, input)
}

func (g *GitLabClient) List(ctx context.Context, q GitLabMRQuery) (GitLabMRPage, error) {
	if q.Page == 0 {
		q.Page = 1
	}
	if q.Size == 0 {
		q.Size = 20
	}
	if q.State == "" {
		q.State = "all"
	}
	out := GitLabMRPage{Items: []GitLabMR{}, Page: q.Page, Size: q.Size}
	query := url.Values{"page": {strconv.Itoa(q.Page)}, "per_page": {strconv.Itoa(q.Size)}, "state": {q.State}, "scope": {"all"}}
	for key, value := range map[string]string{"source_branch": q.SourceBranch, "target_branch": q.TargetBranch, "search": q.Search} {
		if value != "" {
			query.Set(key, value)
		}
	}
	var rows []gitLabMRResponse
	header, err := g.request(ctx, http.MethodGet, "", query, http.StatusOK, nil, &rows)
	if err != nil {
		return out, err
	}
	if rows == nil {
		return out, mrInvalidResponse()
	}
	for _, row := range rows {
		if !row.inProject(g.projectID) {
			continue
		}
		if !row.valid(0) {
			return out, mrInvalidResponse()
		}
		out.Items = append(out.Items, row.result(false))
	}
	out.NextPage, err = g.nextPage(header, q.Page)
	return out, err
}

func (g *GitLabClient) Get(ctx context.Context, iid uint64) (GitLabMR, error) {
	var row gitLabMRResponse
	if _, err := g.request(ctx, http.MethodGet, mrPath(iid), nil, http.StatusOK, nil, &row); err != nil {
		return GitLabMR{}, err
	}
	if !row.valid(iid) {
		return GitLabMR{}, mrInvalidResponse()
	}
	if !row.inProject(g.projectID) {
		return GitLabMR{}, mrError("NOT_FOUND", "当前项目内没有可访问的此 IID 对应的 MR。")
	}
	return row.result(true), nil
}

type MRDiffFile struct {
	OldPath     string `json:"old_path"`
	NewPath     string `json:"new_path"`
	OldMode     string `json:"a_mode"`
	NewMode     string `json:"b_mode"`
	Diff        string `json:"diff"`
	NewFile     bool   `json:"new_file"`
	DeletedFile bool   `json:"deleted_file"`
	RenamedFile bool   `json:"renamed_file"`
	Collapsed   bool   `json:"collapsed"`
	TooLarge    bool   `json:"too_large"`
}

type MRDiff struct {
	SHA         string       `json:"head_commit_sha"`
	State       string       `json:"state"`
	RealSize    string       `json:"real_size"`
	ReviewToken string       `json:"review_token,omitempty"`
	Files       []MRDiffFile `json:"diffs"`
}

// BindReview ties a diff read to this execution's robot and conversation.
func (g *GitLabClient) BindReview(x agentcore.ExecutionContext, connID uint64, sign func(string) string) {
	g.reviewToken = func(iid uint64, sha, branch string) string {
		return sign(fmt.Sprintf("mr-review/v2/%d/%d/%d/%d/%s/%d/%s/%s", x.ContentSessionID, x.AgentID, x.Authorization.AccountID, connID, g.projectID, iid, sha, branch))
	}
}

func (g *GitLabClient) Diff(ctx context.Context, iid uint64) (MRDiff, error) {
	mr, err := g.Get(ctx, iid)
	if err != nil {
		return MRDiff{}, err
	}
	var versions []struct {
		ID  uint64 `json:"id"`
		SHA string `json:"head_commit_sha"`
	}
	suffix := mrPath(iid) + "/versions"
	if _, err = g.request(ctx, http.MethodGet, suffix, url.Values{"per_page": {"1"}}, http.StatusOK, nil, &versions); err != nil {
		return MRDiff{}, err
	}
	if len(versions) == 0 || versions[0].ID == 0 || mr.SHA == "" || versions[0].SHA != mr.SHA {
		return MRDiff{}, mrError("DIFF_NOT_READY", "MR 差异尚未对应当前提交，请稍后重新读取。")
	}
	var version struct {
		ID       uint64       `json:"id"`
		SHA      string       `json:"head_commit_sha"`
		State    string       `json:"state"`
		RealSize string       `json:"real_size"`
		Files    []MRDiffFile `json:"diffs"`
	}
	if _, err = g.request(ctx, http.MethodGet, suffix+"/"+strconv.FormatUint(versions[0].ID, 10), nil, http.StatusOK, nil, &version); err != nil {
		return MRDiff{}, err
	}
	if version.ID != versions[0].ID || version.SHA != mr.SHA {
		return MRDiff{}, mrError("DIFF_NOT_READY", "MR 差异尚未对应当前提交，请稍后重新读取。")
	}
	result := MRDiff{SHA: version.SHA, State: version.State, RealSize: version.RealSize, Files: version.Files}
	if g.reviewToken != nil {
		result.ReviewToken = g.reviewToken(iid, version.SHA, mr.TargetBranch)
	}
	return result, nil
}

func (g *GitLabClient) Update(ctx context.Context, iid uint64, input GitLabMRUpdate) (GitLabMR, error) {
	if input == (GitLabMRUpdate{}) {
		return GitLabMR{}, mrError("INVALID_ARGUMENTS", "请至少提供一个 MR 更新字段。")
	}
	if err := validateMRDescription(input.Description); err != nil {
		return GitLabMR{}, err
	}
	if _, err := g.Get(ctx, iid); err != nil {
		return GitLabMR{}, err
	}
	return g.write(ctx, http.MethodPut, mrPath(iid), http.StatusOK, iid, input)
}

func (g *GitLabClient) Merge(ctx context.Context, iid uint64, input GitLabMRMerge) (GitLabMR, error) {
	if _, err := hex.DecodeString(input.SHA); err != nil || (len(input.SHA) != 40 && len(input.SHA) != 64) {
		return GitLabMR{}, mrError("INVALID_ARGUMENTS", "请提供已确认的完整源分支提交 SHA。")
	}
	mr, err := g.Get(ctx, iid)
	if err != nil {
		return GitLabMR{}, err
	}
	if g.reviewToken != nil {
		expected := g.reviewToken(iid, input.SHA, mr.TargetBranch)
		if expected == "" || mr.SHA != input.SHA || !hmac.Equal([]byte(expected), []byte(input.ReviewToken)) {
			return GitLabMR{}, mrError("REVIEW_REQUIRED", "请在当前会话读取并审查此 MR 当前提交的差异。")
		}
	}
	out, err := g.write(ctx, http.MethodPut, mrPath(iid)+"/merge", http.StatusOK, iid, input)
	if err == nil && out.State != "merged" {
		return GitLabMR{}, mrUnknown()
	}
	return out, err
}

func mrPath(iid uint64) string { return "/" + strconv.FormatUint(iid, 10) }

func (g *GitLabClient) write(ctx context.Context, method, suffix string, status int, iid uint64, input any) (GitLabMR, error) {
	var row gitLabMRResponse
	if _, err := g.request(ctx, method, suffix, nil, status, input, &row); err != nil {
		return GitLabMR{}, err
	}
	if !row.valid(iid) || !row.inProject(g.projectID) {
		return GitLabMR{}, mrUnknown()
	}
	return row.result(false), nil
}

func mrInvalidResponse() error {
	return mrError("INVALID_RESPONSE", "GitLab 返回了无效或过大的 MR 响应。列表查询可使用更小的 page_size。")
}

func mrStatusError(status int, write, merge bool) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return mrError("ACCESS_DENIED", "GitLab 拒绝访问。请检查个人首选凭证的 API scope 和 GitLab 项目权限。")
	case status == http.StatusNotFound:
		return mrError("NOT_FOUND", "GitLab 项目或 MR 不存在，或当前凭证不可见。")
	case status == http.StatusConflict && merge:
		return mrError("SHA_MISMATCH", "源分支 HEAD 已变化。请重新读取 MR 并确认新 SHA 后再合并。")
	case status == http.StatusConflict:
		return mrError("CONFLICT", "GitLab 报告 MR 写入冲突。创建时可按源和目标分支查询已有 MR。")
	case merge && (status == http.StatusMethodNotAllowed || status == http.StatusUnprocessableEntity):
		return mrError("MERGE_BLOCKED", "GitLab 当前拒绝合并。请读取 MR 的合并状态和流水线状态。")
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return mrError("REJECTED", "GitLab 拒绝了 MR 参数或当前状态下的操作。")
	case status == http.StatusTooManyRequests:
		return mrError("RATE_LIMITED", "GitLab MR API 请求频率受限，请稍后重试。")
	case write && (status < 400 || status >= 500 || status == http.StatusRequestTimeout):
		return mrUnknown()
	default:
		return mrError("UNAVAILABLE", "GitLab MR 请求失败。")
	}
}
