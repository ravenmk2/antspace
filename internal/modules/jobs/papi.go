package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ravenmk2/antspace/internal/jobcore"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/modules/integrations"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

func jobPAPIError(err error) (*jobcore.Error, bool) {
	var jenkins *integrations.JenkinsFailure
	if errors.As(err, &jenkins) {
		return &jobcore.Error{Code: jenkins.Code, Message: "Jenkins 请求未成功"}, true
	}
	var failure *papi.Failure
	if errors.As(err, &failure) {
		return &jobcore.Error{Code: failure.Code, Message: failure.Content()}, true
	}
	var api *httpx.Error
	if errors.As(err, &api) {
		return &jobcore.Error{Code: api.Code, Message: api.Message}, true
	}
	return nil, false
}
func (h *runHost) papiCall(ctx context.Context, args []json.RawMessage) (any, error) {
	if len(args) != 1 {
		return nil, jobcore.Failure(papi.InvalidArguments, "ctx.papi.call 需要一个包含 api 和 args 的对象")
	}
	code, raw, err := h.s.PAPI.JobCall(args[0])
	if err != nil {
		if failure, ok := jobPAPIError(err); ok {
			return nil, failure
		}
		return nil, err
	}
	input, err := integrations.DecodeJenkinsArgs(raw)
	if err != nil {
		if failure, ok := jobPAPIError(err); ok {
			return nil, failure
		}
		return nil, err
	}
	call := Call{RunID: h.run.ID, Kind: "service_connection", Authorization: "account", Operation: code, Target: input.Job, Outcome: "denied", Snapshot: json.RawMessage(`{}`), CreatedAt: now()}
	var prepared *integrations.JenkinsCall
	var denied *jobcore.Error
	err = h.withResource(ctx, &call, func(tx identity.Tx, r Repository, v *Run, project *collaboration.Resource) error {
		var err error
		prepared, err = h.s.Jenkins.PrepareJobJenkins(tx, project.ID, v.RunAsUserID, code, input)
		if prepared != nil && prepared.ConnectionID != 0 {
			call.ConnectionID = &prepared.ConnectionID
			call.ResourceID = call.ConnectionID
			call.Snapshot = safeJSON(map[string]string{"path": prepared.Path})
			if prepared.CredentialID != 0 {
				call.ConfiguredCredential = &prepared.CredentialID
			}
		}
		if err != nil {
			var ok bool
			denied, ok = jobPAPIError(err)
			if !ok {
				return err
			}
			call.ErrorCode = denied.Code
			call.FinishedAt = ptr(now())
		} else {
			denied = nil
			call.Outcome = "pending"
			if prepared.MaterialVersion != 0 {
				call.Credential = call.ConfiguredCredential
				call.CredentialVersion = &prepared.MaterialVersion
			}
		}
		return callLog(r, v, &call)
	})
	if err != nil {
		return nil, err
	}
	if call.Outcome != "pending" {
		if denied != nil {
			denied.CallID = fmt.Sprint(call.ID)
			return nil, denied
		}
		return nil, callError(call)
	}
	result, err := prepared.Execute(ctx)
	call.Outcome = "succeeded"
	if err != nil {
		call.Outcome = "failed"
		call.ErrorCode = "JENKINS_REQUEST_FAILED"
		if failure, ok := jobPAPIError(err); ok {
			call.ErrorCode = failure.Code
		}
		var failure *integrations.JenkinsFailure
		if errors.As(err, &failure) && failure.Unknown {
			call.Outcome = "unknown"
		}
	} else if queued, ok := result.(map[string]string); ok && queued["queue_id"] != "" {
		ref := queued["queue_id"]
		call.ExternalRef = &ref
	}
	if err := h.finishCall(call); err != nil {
		return nil, &jobcore.Error{Code: "RESOURCE_RESULT_UNKNOWN", Message: "调用结果未能保存", CallID: fmt.Sprint(call.ID)}
	}
	if call.Outcome != "succeeded" {
		return nil, callError(call)
	}
	return result, nil
}
