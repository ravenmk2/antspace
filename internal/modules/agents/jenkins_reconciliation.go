package agents

import (
	"encoding/json"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

// ReconcileFailedJenkinsRead is an explicit, transaction-scoped repair for
// historical GET failures classified as unknown by the sandbox error mapper.
// It never dispatches a request or releases a session directly.
func ReconcileFailedJenkinsRead(tx identity.Tx, registry *papi.Registry, sessionID, callID uint64) (agentcore.CommitReceipt, error) {
	var empty agentcore.CommitReceipt
	st, err := StateFor(tx)
	if err != nil {
		return empty, err
	}
	session, err := st.Session(sessionID, true)
	if err != nil {
		return empty, err
	}
	call, err := st.ToolCall(callID, true)
	if err != nil {
		return empty, err
	}
	if session == nil || call == nil || call.SessionID != sessionID {
		return empty, missing()
	}
	if call.ReconciledOutcome != nil {
		return empty, nil
	}
	reject := httpx.E(409, "JENKINS_READ_NOT_VERIFIED", "无法核实历史 Jenkins 查询失败记录")
	if session.ActiveRunID == nil || *session.ActiveRunID != call.RunID || call.RootRunID != call.RunID ||
		call.ToolKey != papi.CallTool || call.ExecutionClass != "read_only" || call.MCPBindingID != nil ||
		call.DispatchToken == nil || call.Status != "outcome_unknown" || call.ResultEventSeq == nil ||
		call.FinishedAt == nil || call.ErrorCode == nil || call.Executed != nil {
		return empty, reject
	}
	run, err := st.Run(call.RunID, true)
	if err != nil {
		return empty, err
	}
	if run == nil || run.SessionID != sessionID || run.FinishedAt == nil || run.SettledAt != nil || run.Status != "succeeded" {
		return empty, reject
	}
	var auth struct {
		Resource papi.Authorization `json:"resource"`
		Sandbox  *bool              `json:"requires_sandbox"`
	}
	if json.Unmarshal(call.AuthorizationSnapshot, &auth) != nil || auth.Sandbox == nil || *auth.Sandbox ||
		!registry.Operation(auth.Resource.Code).MatchesJenkinsRead(auth.Resource) {
		return empty, reject
	}
	code := *call.ErrorCode
	missingQueueItem := code == "QUEUE_ITEM_NOT_FOUND" && auth.Resource.Code == "jenkins.queue.get"
	if code != "JENKINS_UNAVAILABLE" && !missingQueueItem {
		return empty, reject
	}
	intent, err := preparedCall(st, agentcore.ExecutionRef{}, call)
	if err != nil {
		return empty, err
	}
	var args struct {
		API string `json:"api"`
	}
	if json.Unmarshal([]byte(intent.Call.Arguments), &args) != nil || args.API != auth.Resource.Code {
		return empty, reject
	}
	row, err := st.EventAt(sessionID, *call.ResultEventSeq)
	if err != nil {
		return empty, err
	}
	if row == nil || row.EventType != "tool/result" || row.RunID == nil || *row.RunID != call.RunID {
		return empty, reject
	}
	facts, err := decodeEvent(*row)
	if err != nil {
		return empty, err
	}
	var result struct {
		ID         agentcore.ID `json:"tool_call_id"`
		Status     string
		Outcome    struct{ Reason string }
		Diagnostic struct{ Source, Code string }
	}
	if json.Unmarshal(facts.Public, &result) != nil || uint64(result.ID) != call.ID ||
		result.Status != call.Status || result.Outcome.Reason != code ||
		result.Diagnostic.Source != "sandbox" || result.Diagnostic.Code != code {
		return empty, reject
	}
	return saveReconciliation(st, session, call, "failed", new(true), code, *call.FinishedAt)
}
