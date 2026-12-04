// Package papi maintains the embedded contracts for agent platform APIs.
package papi

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/ravenmk2/antspace/internal/agentcore"
)

const (
	ListTool = "papi_list"
	DescTool = "papi_desc"
	CallTool = "papi_call"

	Unavailable       = "PAPI_UNAVAILABLE"
	InvalidArguments  = "PAPI_INVALID_ARGUMENTS"
	DefinitionChanged = "PAPI_DEFINITION_CHANGED"
	MaxSchemaBytes    = 8 << 10
)

var codePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

//go:embed operations/*.json
var definitions embed.FS

func IsTool(key string) bool { return key == ListTool || key == DescTool || key == CallTool }

func ValidCode(code string) bool { return len(code) <= 96 && codePattern.MatchString(code) }

type Operation struct {
	Code              string          `json:"api_code"`
	Title             string          `json:"title"`
	Summary           string          `json:"summary"`
	Description       string          `json:"description"`
	Effect            string          `json:"effect"`
	InputSchema       json.RawMessage `json:"input_schema"`
	ExampleArgs       json.RawMessage `json:"example_args"`
	ResultDescription string          `json:"result_description"`

	fingerprint string
	schema      *inputSchema
	binding     binding
}

func (op *Operation) RequiresSandbox() bool { return op.binding.requiresSandbox }

type binding struct {
	requiresSandbox bool
	projectOnly     bool
	revision        string
	maxArgsBytes    int
	authorize       func(context.Context, agentcore.ExecutionContext, json.RawMessage) error
	run             OperationHandler
}

type Registry struct {
	operations map[string]*Operation
	codes      []string
}

type OperationHandler func(context.Context, agentcore.ExecutionContext, agentcore.ID, json.RawMessage) (json.RawMessage, error)

type GitOperations struct {
	List, Init, Ensure      OperationHandler
	PostUploads, GetUploads OperationHandler
	MergeRequests           GitLabMROperations
	Issues                  GitLabIssueOperations
	Branches, Tags          GitLabRefOperations
}

type GitLabRefOperations struct {
	List, Get, Create, Delete OperationHandler
}

type GitLabMROperations struct {
	Create, List, Get, Diff, Update, Merge OperationHandler
}

type GitLabIssueOperations struct {
	List, Get, Create, Update, ListNotes, CreateNote OperationHandler
}

type DingTalkOperations struct {
	List, Send OperationHandler
}

func New() (*Registry, error) {
	unavailable := func(context.Context, agentcore.ExecutionContext, agentcore.ID, json.RawMessage) (json.RawMessage, error) {
		return nil, &Failure{Code: Unavailable}
	}
	refs := GitLabRefOperations{List: unavailable, Get: unavailable, Create: unavailable, Delete: unavailable}
	return NewWithOperations(GitOperations{
		PostUploads: unavailable, GetUploads: unavailable,
		Branches: refs, Tags: refs,
		Issues: GitLabIssueOperations{List: unavailable, Get: unavailable, Create: unavailable, Update: unavailable, ListNotes: unavailable, CreateNote: unavailable},
		List:   unavailable, Init: unavailable, Ensure: unavailable,
		MergeRequests: GitLabMROperations{Create: unavailable, List: unavailable, Get: unavailable, Diff: unavailable, Update: unavailable, Merge: unavailable},
	}, DingTalkOperations{List: unavailable, Send: unavailable}, unavailable, nil)
}

type JenkinsHandler func(context.Context, agentcore.ExecutionContext, string, json.RawMessage) (json.RawMessage, error)

var JenkinsCodes = []string{"jenkins.conn.list", "jenkins.job.list", "jenkins.job.get", "jenkins.job.build", "jenkins.queue.get", "jenkins.build.get"}

func NewWithOperations(git GitOperations, ding DingTalkOperations, publishActivity OperationHandler, jenkins JenkinsHandler) (*Registry, error) {
	bindings := map[string]binding{
		"operations/gitlab_uploads_post.json":      {revision: "1", maxArgsBytes: 128 << 10, requiresSandbox: true, run: git.PostUploads},
		"operations/gitlab_uploads_get.json":       {revision: "1", maxArgsBytes: 128 << 10, requiresSandbox: true, run: git.GetUploads},
		"operations/gitlab_issue_list.json":        {revision: "1", maxArgsBytes: 32 << 10, run: git.Issues.List},
		"operations/gitlab_issue_get.json":         {revision: "1", maxArgsBytes: 32 << 10, run: git.Issues.Get},
		"operations/gitlab_issue_create.json":      {revision: "1", maxArgsBytes: 128 << 10, run: git.Issues.Create},
		"operations/gitlab_issue_update.json":      {revision: "1", maxArgsBytes: 128 << 10, run: git.Issues.Update},
		"operations/gitlab_issue_note_list.json":   {revision: "1", maxArgsBytes: 32 << 10, run: git.Issues.ListNotes},
		"operations/gitlab_issue_note_create.json": {revision: "1", maxArgsBytes: 128 << 10, run: git.Issues.CreateNote},
		"operations/activity_publish.json":         {revision: "1", maxArgsBytes: 128 << 10, projectOnly: true, run: publishActivity},
		"operations/dingtalk_robot_list.json":      {revision: "1", maxArgsBytes: 1024, projectOnly: true, run: ding.List},
		"operations/dingtalk_robot_send.json":      {revision: "1", maxArgsBytes: 128 << 10, projectOnly: true, run: ding.Send},
		"operations/git_repo_list.json":            {revision: "1", maxArgsBytes: 1024, run: git.List},
		"operations/git_repo_init.json":            {revision: "2", maxArgsBytes: 32 << 10, requiresSandbox: true, run: git.Init},
		"operations/svc_cred_ensure.json":          {revision: "1", maxArgsBytes: 128, requiresSandbox: true, run: git.Ensure},
		"operations/gitlab_mr_create.json":         {revision: "1", maxArgsBytes: 128 << 10, run: git.MergeRequests.Create},
		"operations/gitlab_mr_list.json":           {revision: "1", maxArgsBytes: 16 << 10, run: git.MergeRequests.List},
		"operations/gitlab_mr_get.json":            {revision: "1", maxArgsBytes: 32 << 10, run: git.MergeRequests.Get},
		"operations/gitlab_mr_diff.json":           {revision: "2", maxArgsBytes: 32 << 10, run: git.MergeRequests.Diff},
		"operations/gitlab_mr_update.json":         {revision: "1", maxArgsBytes: 128 << 10, run: git.MergeRequests.Update},
		"operations/gitlab_mr_merge.json":          {revision: "2", maxArgsBytes: 32 << 10, run: git.MergeRequests.Merge},
		"operations/gitlab_branch_list.json":       {revision: "1", maxArgsBytes: 16 << 10, run: git.Branches.List},
		"operations/gitlab_branch_get.json":        {revision: "1", maxArgsBytes: 16 << 10, run: git.Branches.Get},
		"operations/gitlab_branch_create.json":     {revision: "1", maxArgsBytes: 128 << 10, run: git.Branches.Create},
		"operations/gitlab_branch_delete.json":     {revision: "1", maxArgsBytes: 16 << 10, run: git.Branches.Delete},
		"operations/gitlab_tag_list.json":          {revision: "1", maxArgsBytes: 16 << 10, run: git.Tags.List},
		"operations/gitlab_tag_get.json":           {revision: "1", maxArgsBytes: 16 << 10, run: git.Tags.Get},
		"operations/gitlab_tag_create.json":        {revision: "1", maxArgsBytes: 128 << 10, run: git.Tags.Create},
		"operations/gitlab_tag_delete.json":        {revision: "1", maxArgsBytes: 16 << 10, run: git.Tags.Delete},
		"operations/echo.json": {revision: "1", maxArgsBytes: 8 << 10,
			run: func(_ context.Context, _ agentcore.ExecutionContext, _ agentcore.ID, args json.RawMessage) (json.RawMessage, error) {
				return args, nil
			}},
	}
	for _, code := range JenkinsCodes {
		bindings["operations/"+strings.ReplaceAll(code, ".", "_")+".json"] = binding{revision: "1", maxArgsBytes: 64 << 10, run: func(ctx context.Context, x agentcore.ExecutionContext, _ agentcore.ID, args json.RawMessage) (json.RawMessage, error) {
			if jenkins == nil {
				return nil, &Failure{Code: Unavailable}
			}
			return jenkins(ctx, x, code, args)
		}}
	}
	return loadRegistry(definitions, bindings)
}

func loadRegistry(files fs.FS, bindings map[string]binding) (*Registry, error) {
	paths, err := fs.Glob(files, "operations/*.json")
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 || len(paths) != len(bindings) {
		return nil, errors.New("platform API definitions and handlers must be paired")
	}
	r := &Registry{operations: make(map[string]*Operation, len(paths))}
	for _, path := range paths {
		bound := bindings[path]
		op, err := loadOperation(files, path, bound)
		if err != nil {
			return nil, fmt.Errorf("platform API %s: %w", path, err)
		}
		if _, exists := r.operations[op.Code]; exists {
			return nil, fmt.Errorf("duplicate platform API %q", op.Code)
		}
		r.operations[op.Code] = op
		r.codes = append(r.codes, op.Code)
	}
	slices.Sort(r.codes)
	return r, nil
}

func loadOperation(files fs.FS, path string, bound binding) (*Operation, error) {
	data, err := fs.ReadFile(files, path)
	if err != nil {
		return nil, err
	}
	if _, err = decodeObject(data); err != nil {
		return nil, err
	}
	var op Operation
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&op); err != nil {
		return nil, err
	}
	if !ValidCode(op.Code) || op.Title == "" || len(op.Title) > 128 || op.Summary == "" || len(op.Summary) > 512 || op.Description == "" || len(op.Description) > 4096 || op.ResultDescription == "" || len(op.ResultDescription) > 4096 || (op.Effect != "read" && op.Effect != "write") || bound.run == nil || bound.revision == "" || bound.maxArgsBytes <= 0 {
		return nil, errors.New("invalid operation definition or handler")
	}
	op.binding = bound
	op.schema, err = compileSchema(op.InputSchema)
	if err != nil {
		return nil, err
	}
	if err = op.validate(op.ExampleArgs, nil); err != nil {
		return nil, fmt.Errorf("example arguments: %w", err)
	}
	op.fingerprint, err = agentcore.ContentHash([]any{json.RawMessage(data), bound.revision, bound.maxArgsBytes})
	return &op, err
}

func (r *Registry) Operation(code string) *Operation {
	if r == nil {
		return nil
	}
	return r.operations[code]
}

func (r *Registry) Codes() []string { return slices.Clone(r.codes) }

func (r *Registry) Freeze(code string, constraints json.RawMessage) (agentcore.PAPIGrant, bool) {
	op := r.Operation(code)
	if op == nil {
		return agentcore.PAPIGrant{}, false
	}
	return agentcore.PAPIGrant{Code: code, Fingerprint: op.fingerprint, Constraints: string(constraints)}, true
}

type Summary struct {
	API     string `json:"api"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Effect  string `json:"effect"`
}

func (op *Operation) summary() Summary {
	return Summary{API: op.Code, Title: op.Title, Summary: op.Summary, Effect: op.Effect}
}

func (op *Operation) Matches(query string) bool {
	return query == "" || strings.Contains(strings.ToLower(op.Code+" "+op.Title+" "+op.Summary), query)
}
