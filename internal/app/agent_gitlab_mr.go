package app

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/integrations"
	"github.com/ravenmk2/antspace/internal/papi"
)

func gitLabHandler[Args, Result any](s *integrations.Service, resource integrations.GitLabResource, run func(*integrations.GitLabClient, context.Context, Args) (Result, error)) papi.OperationHandler {
	return func(ctx context.Context, x agentcore.ExecutionContext, _ agentcore.ID, raw json.RawMessage) (json.RawMessage, error) {
		// The schemas bound integers to the exact JSON number range. Normalize
		// forms such as 42.0 and 4.2e1 before decoding the typed arguments.
		var input map[string]any
		if json.Unmarshal(raw, &input) != nil {
			return nil, &papi.Failure{Code: papi.InvalidArguments}
		}
		projectRepoID, _ := input["project_repo_id"].(string)
		id, err := collaboration.ID(projectRepoID)
		if err != nil {
			return nil, &papi.Failure{Code: papi.InvalidArguments, Field: "/project_repo_id", Constraint: "positiveDecimalID"}
		}
		normalized, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		var args Args
		if json.Unmarshal(normalized, &args) != nil {
			return nil, &papi.Failure{Code: papi.InvalidArguments}
		}
		client, err := s.AgentGitLabClient(ctx, x.Authorization, id, resource)
		if err != nil {
			return nil, err
		}
		if resource == integrations.GitLabMergeRequests && x.Authorization.AccountType == "robot" {
			client.BindReview(func(iid uint64, sha, branch string) string {
				return s.ETag(fmt.Sprintf("mr-review/%d/%d/%d/%d/%d/%s/%s", x.ContentSessionID, x.AgentID, x.Authorization.AccountID, id, iid, sha, branch))
			})
		}
		result, err := run(client, ctx, args)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	}
}

type gitLabMRTarget struct {
	IID uint64 `json:"iid"`
}

type gitLabMRUpdateArgs struct {
	gitLabMRTarget
	integrations.GitLabMRUpdate
}

type gitLabMRMergeArgs struct {
	ReviewToken string `json:"review_token"`
	gitLabMRTarget
	SHA                string `json:"sha"`
	Squash             *bool  `json:"squash"`
	RemoveSourceBranch *bool  `json:"remove_source_branch"`
}

func gitLabMROperations(s *integrations.Service) papi.GitLabMROperations {
	return papi.GitLabMROperations{
		Create: gitLabHandler(s, integrations.GitLabMergeRequests, (*integrations.GitLabClient).Create),
		List:   gitLabHandler(s, integrations.GitLabMergeRequests, (*integrations.GitLabClient).List),
		Get: gitLabHandler(s, integrations.GitLabMergeRequests, func(g *integrations.GitLabClient, ctx context.Context, in gitLabMRTarget) (integrations.GitLabMR, error) {
			return g.Get(ctx, in.IID)
		}),
		Diff: gitLabHandler(s, integrations.GitLabMergeRequests, func(g *integrations.GitLabClient, ctx context.Context, in gitLabMRTarget) (integrations.MRDiff, error) {
			return g.Diff(ctx, in.IID)
		}),
		Update: gitLabHandler(s, integrations.GitLabMergeRequests, func(g *integrations.GitLabClient, ctx context.Context, in gitLabMRUpdateArgs) (integrations.GitLabMR, error) {
			return g.Update(ctx, in.IID, in.GitLabMRUpdate)
		}),
		Merge: gitLabHandler(s, integrations.GitLabMergeRequests, func(g *integrations.GitLabClient, ctx context.Context, in gitLabMRMergeArgs) (integrations.GitLabMR, error) {
			return g.Merge(ctx, in.IID, integrations.GitLabMRMerge{
				ReviewToken: in.ReviewToken, SHA: in.SHA, Squash: in.Squash, RemoveSourceBranch: in.RemoveSourceBranch,
			})
		}),
	}
}

func gitLabRefOperations(s *integrations.Service, resource integrations.GitLabResource) papi.GitLabRefOperations {
	return papi.GitLabRefOperations{
		List:   gitLabHandler(s, resource, (*integrations.GitLabClient).ListRefs),
		Get:    gitLabHandler(s, resource, (*integrations.GitLabClient).GetRef),
		Create: gitLabHandler(s, resource, (*integrations.GitLabClient).CreateRef),
		Delete: gitLabHandler(s, resource, (*integrations.GitLabClient).DeleteRef),
	}
}
