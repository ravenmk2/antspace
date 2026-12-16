package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/modelcore"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/platform/jsonvalue"
)

type attemptImage struct {
	Message int                   `json:"message"`
	Parts   []modelcore.ImagePart `json:"parts"`
}

type attemptSnapshot struct {
	InputEstimate *uint64                    `json:"input_estimate_tokens,omitempty"`
	Images        []attemptImage             `json:"images,omitempty"`
	SchemaVersion int                        `json:"schema_version"`
	Model         string                     `json:"model"`
	Protocol      modelcore.Protocol         `json:"protocol"`
	Connection    json.RawMessage            `json:"connection"`
	System        []modelcore.Message        `json:"system"`
	Suffix        []modelcore.Message        `json:"suffix"`
	ModelTools    []modelcore.Tool           `json:"model_tools"`
	Tools         []agentcore.ToolSpec       `json:"tools"`
	Parameters    map[string]json.RawMessage `json:"parameters"`
	SystemHash    string                     `json:"system_hash"`
}

// The manifest remains the sole source of conversation messages. The request
// snapshot retains every other deterministic input, including the exact prompt
// and actual model tools. Connection is the non-secret locked runtime route;
// ImagePart's JSON contract excludes hydrated bytes even from message fields.
func snapshotRequest(request modelcore.Request, model agentcore.LockedModel, tools []agentcore.ToolSpec, suffix int) (attemptSnapshot, error) {
	config := attemptSnapshot{SchemaVersion: 1, Model: request.Model, Protocol: request.Protocol, Connection: model.Connection, System: []modelcore.Message{}, Suffix: []modelcore.Message{}, ModelTools: slices.Clone(request.Tools), Tools: append([]agentcore.ToolSpec{}, tools...), Parameters: request.Parameters}
	if suffix < 0 || suffix > len(request.Messages) {
		return config, integrity()
	}
	for _, message := range request.Messages[:len(request.Messages)-suffix] {
		if message.Role != "system" {
			break
		}
		config.System = append(config.System, message)
	}
	config.Suffix = append(config.Suffix, request.Messages[len(request.Messages)-suffix:]...)
	for i, message := range request.Messages {
		if len(message.Images) > 0 {
			config.Images = append(config.Images, attemptImage{Message: i, Parts: slices.Clone(message.Images)})
		}
	}
	var e error
	estimate, e := modelcore.EstimateRequestTokens(request)
	if e != nil {
		return config, e
	}
	config.InputEstimate = &estimate
	config.SystemHash, e = agentcore.ContentHash(config.System)
	return config, e
}

func (s *Service) FreezeAttempt(ctx context.Context, ref agentcore.ExecutionRef, d agentcore.AttemptDraft) (agentcore.AttemptRecord, error) {
	var out agentcore.AttemptRecord
	e := s.background(ctx, func(tx identity.Tx, r Repository, st StateRepository) error {
		x, e := s.lockExecution(tx, r, st, ref, true)
		if e != nil {
			return e
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		if d.Step.Ref != ref || d.Attempt == 0 || d.Purpose != "generation" || d.CompactionID != nil || uint64(d.Step.Step) != x.Run.CurrentStepNo || d.Step.Manifest.Revision != agentcore.Version(x.Session.SurfaceRevision) {
			return httpx.E(409, "SURFACE_CHANGED", "模型请求源已变化")
		}
		if !now.Before(d.Deadline) || x.Run.DeadlineAt != nil && d.Deadline.After(*x.Run.DeadlineAt) {
			return httpx.E(409, "DEADLINE_EXCEEDED", "模型调用期限无效")
		}
		hash, e := agentcore.ContentHash(d.Step.Request)
		if e != nil {
			return e
		}
		if hash != d.RequestHash {
			return integrity()
		}
		m, facts, e := loadSurface(st, x.Session)
		if e != nil {
			return e
		}
		if !same(m, d.Step.Manifest) {
			return httpx.E(409, "SURFACE_CHANGED", "模型请求源已变化")
		}
		if _, e = agentcore.BuildSurface(m, facts); e != nil {
			return coreError(e)
		}
		previous, e := st.AttemptForStep(x.Run.ID, uint64(d.Step.Step), uint64(d.Attempt))
		if e != nil {
			return e
		}
		if previous != nil {
			return httpx.E(409, "ATTEMPT_ALREADY_STARTED", "模型尝试已经登记，不允许再次外发")
		}
		var prior *ModelCallRow
		if d.Attempt > 1 {
			if !agentcore.CanRetryModelAttempt(uint64(d.Attempt-1), x.Execution.Policy.MaxModelRetries) {
				return httpx.E(409, "RETRY_NOT_ADMITTED", "已达到模型重试次数")
			}
			var err error
			prior, err = st.AttemptForStep(x.Run.ID, uint64(d.Step.Step), uint64(d.Attempt-1))
			if err != nil {
				return err
			}
			if prior == nil || prior.ResponseEventSeq == nil {
				return integrity()
			}
			row, err := st.EventAt(x.Session.ID, *prior.ResponseEventSeq)
			if err != nil {
				return err
			}
			if row == nil {
				return integrity()
			}
			stored, err := decodeEvent(*row)
			if err != nil {
				return err
			}
			admitted := stored.Retry != nil && !now.Before(stored.Retry.RetryAt) && hex.EncodeToString(prior.RequestHash) == d.RequestHash
			if stored.ContextRecovery {
				admitted, err = contextRecoveryReduced(prior, d.Step)
				if err != nil {
					return err
				}
			}
			if !admitted {
				return httpx.E(409, "RETRY_NOT_ADMITTED", "模型重试尚未获准")
			}
		}
		d.Reservation.ModelCalls = 1
		reserved, e := reserveModelAttempt(st, x.Run, prior, d.Reservation)
		if e != nil {
			return e
		}
		config, e := snapshotRequest(d.Step.Request, x.Execution.Model, d.Step.Tools, 0)
		if e != nil {
			return e
		}
		requestConfig, e := json.Marshal(config)
		if e != nil {
			return e
		}
		manifest, e := surfaceBytes(m)
		if e != nil {
			return e
		}
		capabilities, e := json.Marshal(x.Execution.Model.Capabilities)
		if e != nil {
			return e
		}
		thinking, e := json.Marshal(map[string]string{"option_key": x.Execution.Model.ThinkingKey})
		if e != nil {
			return e
		}
		digest, e := hex.DecodeString(hash)
		if e != nil {
			return e
		}
		runID, rootID := x.Run.ID, x.Root.ID
		call := &ModelCallRow{SessionID: x.Session.ID, RunID: &runID, RootRunID: &rootID, StepNo: uint64(d.Step.Step), AttemptNo: uint64(d.Attempt), Purpose: "generation", Status: "running", ProviderID: uint64(x.Execution.Model.ProviderID), ModelDefinitionID: uint64(x.Execution.Model.DefinitionID), Protocol: string(x.Execution.Model.Protocol), RequestedModelID: x.Execution.Model.RemoteModelID, Thinking: thinking, RequestConfig: requestConfig, SurfaceManifest: manifest, RequestHash: digest, CapabilitySnapshot: capabilities, BudgetReservation: reserved, ExecutorEpoch: ref.Epoch, FenceVersion: ref.Fence, UsageCompleteness: "unknown", CreatedAt: now, StartedAt: &now, DeadlineAt: d.Deadline.UTC().Truncate(time.Millisecond)}
		if e = st.InsertModelCall(call); e != nil {
			return e
		}
		out.Permit = agentcore.AttemptPermit{Ref: ref, CallID: agentcore.ID(call.ID), Step: d.Step.Step, Attempt: d.Attempt, Deadline: call.DeadlineAt}
		if d.Attempt > 1 {
			seq, err := appendEvent(st, x.Session, &runID, "model/retry-started", "", map[string]any{"attempt_id": agentcore.ID(call.ID), "step_no": call.StepNo, "attempt_no": call.AttemptNo}, nil, now)
			if err != nil {
				return err
			}
			if err = st.SaveSession(x.Session); err != nil {
				return err
			}
			out.Receipt = eventReceipt(x.Session.ID, seq, seq)
		}
		return nil
	})
	return out, e
}

// A complete tool declaration can carry a schema error back to the model.
// An invalid declaration or tool definition cannot be replayed as a tool group.
func validateToolArguments(spec agentcore.ToolSpec, call modelcore.ToolCall) (*diagnostic.Detail, error) {
	if spec.MCP == nil && papi.IsTool(spec.Key) {
		err := papi.ValidateEnvelope(spec.Definition.InputSchema, call.Arguments)
		if err == nil {
			return nil, nil
		}
		var failure *papi.Failure
		if errors.As(err, &failure) {
			return &diagnostic.Detail{FieldPath: failure.Field, Constraint: failure.Constraint}, nil
		}
		return nil, invalidToolResponse("MODEL_TOOL_SCHEMA_INVALID")
	}
	var object map[string]any
	if json.Unmarshal([]byte(call.Arguments), &object) != nil || object == nil {
		return nil, invalidToolResponse("MODEL_TOOL_ARGUMENTS_NOT_OBJECT")
	}
	var schema jsonschema.Schema
	if json.Unmarshal(spec.Definition.InputSchema, &schema) != nil {
		return nil, invalidToolResponse("MODEL_TOOL_SCHEMA_INVALID")
	}
	resolved, e := schema.Resolve(nil)
	if e != nil {
		return nil, invalidToolResponse("MODEL_TOOL_SCHEMA_INVALID")
	}
	if validationErr := resolved.Validate(object); validationErr != nil {
		detail := jsonvalue.SchemaMismatch(&schema, object, validationErr, "")
		return &detail, nil
	}
	return nil, nil
}

func invalidToolResponse(code string) error {
	return diagnostic.With(modelcore.ErrInvalidResponse, diagnostic.Detail{Source: "model", Stage: "response_validation", Code: code})
}

func modelOutcomeReason(out agentcore.AttemptOutcome) string {
	if out.Cancelled || errors.Is(out.Err, context.Canceled) {
		return "CANCELLED"
	}
	if errors.Is(out.Err, modelcore.ErrTransportTimeout) {
		return "MODEL_REQUEST_TIMEOUT"
	}
	var executionError *agentcore.Error
	if errors.As(out.Err, &executionError) && (executionError.Code == "MODEL_ATTEMPT_TIMEOUT" || executionError.Code == "MODEL_STREAM_DELIVERY_FAILED") {
		return executionError.Code
	}
	if errors.Is(out.Err, context.DeadlineExceeded) {
		return "DEADLINE_EXCEEDED"
	}
	if errors.Is(out.Err, modelcore.ErrOutputLimit) {
		return "OUTPUT_LIMIT_EXCEEDED"
	}
	if errors.Is(out.Err, modelcore.ErrGenerationLimit) {
		return "MODEL_GENERATION_LIMIT"
	}
	if errors.Is(out.Err, modelcore.ErrEmptyResponse) {
		return "MODEL_RESPONSE_EMPTY"
	}
	if errors.Is(out.Err, modelcore.ErrInvalidResponse) {
		return "MODEL_RESPONSE_INVALID"
	}
	if errors.Is(out.Err, modelcore.ErrIncompleteStream) {
		return "MODEL_STREAM_INCOMPLETE"
	}
	if errors.Is(out.Err, modelcore.ErrRateLimited) {
		return "MODEL_RATE_LIMITED"
	}
	if errors.Is(out.Err, modelcore.ErrAuthenticationFailed) {
		return "MODEL_AUTHENTICATION_FAILED"
	}
	if errors.Is(out.Err, modelcore.ErrImageFileRejected) {
		return "MODEL_IMAGE_FILE_REJECTED"
	}
	if errors.Is(out.Err, modelcore.ErrContextWindowExceeded) {
		return "CONTEXT_BUDGET_EXCEEDED"
	}
	if errors.Is(out.Err, modelcore.ErrRequestRejected) {
		return "MODEL_REQUEST_REJECTED"
	}
	if errors.Is(out.Err, modelcore.ErrRemoteService) {
		return "MODEL_REMOTE_SERVICE_ERROR"
	}
	if errors.Is(out.Err, modelcore.ErrTransport) {
		return "MODEL_CONNECTION_FAILED"
	}
	if out.Err != nil {
		return "MODEL_REQUEST_FAILED"
	}
	return ""
}
func boundedPartial(text string) string {
	const n = 48 << 10
	if len(text) <= n {
		return text
	}
	text = text[:n]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}
func uiAssistant(message modelcore.Message, ids []agentcore.ID, duration ...*int64) []agentcore.ContentBlock {
	blocks := []agentcore.ContentBlock{}
	if message.Reasoning != "" {
		blocks = append(blocks, agentcore.ContentBlock{Type: "reasoning", Text: message.Reasoning})
		if len(duration) > 0 {
			blocks[0].DurationMS = duration[0]
		}
	}
	if message.Content != "" {
		blocks = append(blocks, agentcore.ContentBlock{Type: "text", Text: message.Content})
	}
	for _, id := range ids {
		value := id
		blocks = append(blocks, agentcore.ContentBlock{Type: "tool_reference", ToolCallID: &value})
	}
	return blocks
}

type checkedTool struct {
	spec          agentcore.ToolSpec
	argumentError *diagnostic.Detail
}

func attemptValidation(snapshot attemptSnapshot, response modelcore.Response) ([]checkedTool, error) {
	if response.Message.Role != "assistant" {
		return nil, invalidToolResponse("MODEL_RESPONSE_ROLE_INVALID")
	}
	checked := make([]checkedTool, len(response.Message.ToolCalls))
	known := map[string]agentcore.ToolSpec{}
	for _, t := range snapshot.Tools {
		known[t.Definition.Name] = t
	}
	seen := map[string]bool{}
	ids := []agentcore.ID{}
	var rejected rejectedToolBatch
	for i, call := range response.Message.ToolCalls {
		if call.ID == "" || len(call.ID) > 255 || call.Name == "" || len(call.Name) > 64 || len(call.Arguments) > modelcore.MaxToolArgumentsBytes {
			return nil, invalidToolResponse("MODEL_TOOL_CALL_INVALID")
		}
		if seen[call.ID] {
			return nil, invalidToolResponse("MODEL_TOOL_CALL_ID_DUPLICATE")
		}
		seen[call.ID] = true
		ids = append(ids, agentcore.ID(^uint64(0)))
		spec, ok := known[call.Name]
		if !ok {
			rejected = append(rejected, declarationIssue{i, "MODEL_TOOL_NAME_UNKNOWN"})
			continue
		}
		if !call.HasObjectArguments() {
			rejected = append(rejected, declarationIssue{i, "MODEL_TOOL_ARGUMENTS_NOT_OBJECT"})
			continue
		}
		mismatch, e := validateToolArguments(spec, call)
		if e != nil {
			detail := diagnostic.From(e)
			detail.ToolName = spec.Definition.Name
			detail.ToolIndex = i + 1
			return nil, diagnostic.Attach(e, detail)
		}
		if mismatch != nil {
			mismatch.Source, mismatch.Stage, mismatch.Code = "model", "response_validation", "MODEL_TOOL_ARGUMENTS_SCHEMA_MISMATCH"
			mismatch.ToolName, mismatch.ToolIndex = spec.Definition.Name, i+1
		}
		checked[i] = checkedTool{spec: spec, argumentError: diagnostic.Copy(mismatch)}
	}
	public, _ := json.Marshal(map[string]any{"attempt_id": agentcore.ID(^uint64(0)), "model_call_id": agentcore.ID(^uint64(0)), "content": uiAssistant(response.Message, ids), "finish_reason": response.FinishReason})
	envelope, _ := json.Marshal(preservePAPINative(StoredEvent{Public: public, Message: &response.Message, ModelCallID: agentcore.ID(^uint64(0))}))
	if len(envelope) > agentcore.MaxEventBytes {
		return nil, modelcore.ErrOutputLimit
	}
	group := len(envelope)
	for _, call := range response.Message.ToolCalls {
		group += len(call.Arguments) + 2048
	}
	if group > agentcore.MaxHistoryBytes {
		return nil, modelcore.ErrOutputLimit
	}
	if len(rejected) != 0 {
		return nil, rejected
	}
	return checked, nil
}

func usageNumber(v *int64) *uint64 {
	if v == nil || *v < 0 {
		return nil
	}
	n := uint64(*v)
	return &n
}
func recordModelUsage(run *RunRow, call *ModelCallRow, usage modelcore.Usage) {
	call.InputTokens = usageNumber(usage.InputTokens)
	call.OutputTokens = usageNumber(usage.OutputTokens)
	call.CacheReadTokens = usageNumber(usage.CacheReadTokens)
	call.CacheWriteTokens = usageNumber(usage.CacheWriteTokens)
	if usage.NormalizationVersion != "" {
		version := usage.NormalizationVersion
		call.UsageSemanticsVersion = &version
	}
	call.UsageRaw, _ = json.Marshal(modelcore.FilterRawUsage(modelcore.Protocol(call.Protocol), usage.RawNumericFields))
	call.UsageCompleteness = "unknown"
	if call.InputTokens != nil && call.OutputTokens != nil {
		call.UsageCompleteness = "complete"
	} else if call.InputTokens != nil || call.OutputTokens != nil {
		call.UsageCompleteness = "partial"
	}
	recordModelCost(call, usage.RawNumericFields)
	if run != nil && call.UsageCompleteness != "complete" {
		run.UsageCompleteness = call.UsageCompleteness
	}
}

func hasModelReservation(call *ModelCallRow) bool {
	return len(call.BudgetReservation) > 0 && string(call.BudgetReservation) != "null" &&
		(len(call.BudgetSettlement) == 0 || string(call.BudgetSettlement) == "null")
}

// The reservation follows the most recent attempt for the step. A changed
// request can resize it under the same run lock before the new call is sent.
func reserveModelAttempt(st StateRepository, run *RunRow, prior *ModelCallRow, amount agentcore.Budget) (json.RawMessage, error) {
	var previous agentcore.Reservation
	if prior != nil {
		if !hasModelReservation(prior) || json.Unmarshal(prior.BudgetReservation, &previous) != nil {
			return nil, integrity()
		}
		prior.BudgetSettlement = json.RawMessage(`{"transferred_to_next_attempt":true}`)
		if err := st.SaveModelCall(prior); err != nil {
			return nil, err
		}
		if previous.Amount == amount {
			return prior.BudgetReservation, nil
		}
	}
	budget, err := ledger(run)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		budget, _, err = budget.Settle(previous, &agentcore.Budget{})
		if err != nil {
			return nil, coreError(err)
		}
	}
	budget, reservation, err := budget.Reserve(amount)
	if err != nil {
		return nil, coreError(err)
	}
	if err = saveLedger(st, run, budget); err != nil {
		return nil, err
	}
	return json.Marshal(reservation)
}

func settleModelBudget(st StateRepository, run *RunRow, call *ModelCallRow, usage modelcore.Usage) error {
	recordModelUsage(run, call, usage)
	return settleModelReservation(st, run, call, true)
}

func settleModelReservation(st StateRepository, run *RunRow, call *ModelCallRow, includeTokens bool) error {
	var reservation agentcore.Reservation
	if json.Unmarshal(call.BudgetReservation, &reservation) != nil {
		return integrity()
	}
	l, e := ledger(run)
	if e != nil {
		return e
	}
	// Successful generation and compaction retain any unknown token dimensions.
	// Terminal generation failures release all token reservations.
	actual := agentcore.Budget{ModelCalls: 1}
	release := reservation.Amount
	if includeTokens {
		if call.InputTokens != nil {
			actual.InputTokens = *call.InputTokens
		} else {
			release.InputTokens = 0
		}
		if call.OutputTokens != nil {
			actual.OutputTokens = *call.OutputTokens
		} else {
			release.OutputTokens = 0
		}
	}
	l, _, e = l.Settle(agentcore.Reservation{Amount: release}, &actual)
	if e != nil {
		return coreError(e)
	}
	settlement := struct {
		Actual   agentcore.Budget `json:"actual"`
		Released agentcore.Budget `json:"released"`
	}{actual, release}
	call.BudgetSettlement, e = json.Marshal(settlement)
	if e != nil {
		return e
	}
	return saveLedger(st, run, l)
}

func (s *Service) CompleteAttempt(ctx context.Context, ref agentcore.ExecutionRef, result agentcore.AttemptResult) (agentcore.AttemptCommit, error) {
	var out agentcore.AttemptCommit
	e := s.background(ctx, func(tx identity.Tx, r Repository, st StateRepository) error {
		out = agentcore.AttemptCommit{}
		x, e := s.lockExecution(tx, r, st, ref, false)
		if e != nil {
			return e
		}
		call, e := st.ModelCall(uint64(result.Permit.CallID), true)
		if e != nil {
			return e
		}
		if call == nil || call.RunID == nil || *call.RunID != x.Run.ID || call.ExecutorEpoch != ref.Epoch || call.FenceVersion != ref.Fence {
			return httpx.E(409, "EXECUTION_FENCED", "模型结果所属执行已经失效")
		}
		if call.ResponseEventSeq != nil {
			return s.replayAttempt(st, ref, call, &out)
		}
		if call.Status != "running" {
			return httpx.E(409, "ATTEMPT_ALREADY_SETTLED", "模型尝试已经结算")
		}
		var snapshot attemptSnapshot
		if json.Unmarshal(call.RequestConfig, &snapshot) != nil || snapshot.SchemaVersion != 1 {
			return integrity()
		}
		outcome := result.Outcome
		var checked []checkedTool
		var rejected rejectedToolBatch
		if !outcome.Cancelled && (outcome.Err == nil || errors.Is(outcome.Err, modelcore.ErrToolArguments)) {
			checked, e = attemptValidation(snapshot, outcome.Response)
			if e != nil {
				outcome.Err = e
				if !errors.As(e, &rejected) {
					out.Failure = e
				}
			}
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		from := x.Session.LastSeq + 1
		reason := modelOutcomeReason(outcome)
		message := outcome.Response.Message
		call.DecodeDurationUS = outcome.Response.DecodeDurationUS
		recordModelUsage(x.Run, call, outcome.Response.Usage)
		if reason != "" {
			observed := outcome.Response.Message.ToolCalls
			if len(result.ObservedTools) > len(observed) {
				observed = result.ObservedTools
			}
			message = modelcore.Message{Role: "assistant", Content: boundedPartial(message.Content), Reasoning: boundedPartial(message.Reasoning)}
			partial := message.Content != "" || message.Reasoning != ""
			status := "failed"
			if outcome.Cancelled || reason == "CANCELLED" || reason == "DEADLINE_EXCEEDED" {
				status = "interrupted"
			}
			var retry *modelRetry
			var recovery bool
			limit := x.Execution.Policy.MaxModelRetries
			if x.Run.Status == "running" && x.Root.Status == "running" && beforeDeadline(now, x.Run.DeadlineAt) {
				if delay, allowed := agentcore.ModelRetryDelay(outcome, call.AttemptNo, limit, rand.Float64()); allowed && beforeDeadline(now.Add(delay), x.Run.DeadlineAt) {
					stage := "request"
					if outcome.StreamStarted || partial || len(outcome.Response.Message.ToolCalls) > 0 {
						stage = "stream"
					}
					retry = &modelRetry{Number: call.AttemptNo, MaxRetries: limit, DelayMS: delay.Milliseconds(), RetryAt: now.Add(delay).Truncate(time.Millisecond), Stage: stage}
				}
				recovery, e = contextRecoveryEligible(st, call, outcome, len(observed) > 0, limit)
				if e != nil {
					return e
				}
			}
			// A generation limit ends this attempt without a retry, but valid text
			// already shown to the user must remain available to "continue".
			// Never replay its native thinking signatures or unfinished tool calls.
			keepPartial := status == "interrupted" || reason == "MODEL_GENERATION_LIMIT" && message.Content != ""
			out.CorrectTools = len(rejected) > 0
			seq, e := appendEvent(st, x.Session, &x.Run.ID, "assistant/attempt", "model-result:"+strconv.FormatUint(call.ID, 10), map[string]any{"attempt_id": agentcore.ID(call.ID), "model_call_id": agentcore.ID(call.ID), "step_no": call.StepNo, "attempt_no": call.AttemptNo, "status": status, "rejected_tools": rejectedTools(observed), "content": uiAssistant(message, nil, result.ReasoningDurationMS), "partial": partial, "reason_code": reason, "diagnostic": diagnostic.From(diagnostic.With(outcome.Err, diagnostic.Detail{Source: "model", Stage: "response", Code: reason})), "retry": retry}, &StoredEvent{Message: &message, ModelCallID: agentcore.ID(call.ID), Interrupted: partial, PartialReason: reason, ExcludeFromContext: !keepPartial, Retry: retry, ContextRecovery: recovery, CorrectTools: out.CorrectTools}, now)
			if e != nil {
				return e
			}
			call.ResponseEventSeq = &seq
			if out.CorrectTools {
				fact := agentcore.ContextFact{Kind: "tool-correction", Form: "notice", SourceEventSeq: agentcore.Seq(seq), Summary: "Invalid tool declarations"}
				if e := appendContextMessage(st, x.Session, x.Run.ID, "", fact, rejected.feedback(outcome.Response.Message.ToolCalls, snapshot.Tools, x.Execution.PAPIGrants), now); e != nil {
					return e
				}
			}
			call.Status = status
			call.ErrorCode = &reason
			out.AssistantSeq = agentcore.Seq(seq)
			restoreRetry(&out, retry)
			out.RecoverContext = recovery
		} else {
			bindingIDs := map[string]uint64{}
			for _, frozen := range x.Context.Tools {
				bindingIDs[frozen.Binding.ToolKey] = frozen.Binding.ID
			}
			ids := []agentcore.ID{}
			rows := make([]*ToolCallRow, len(message.ToolCalls))
			zero, _ := json.Marshal(agentcore.Reservation{})
			for i, c := range message.ToolCalls {
				spec := s.papiCallSpec(checked[i].spec, c.Arguments, x.Execution.PAPIGrants)
				checked[i].spec = spec
				specJSON, e := json.Marshal(spec)
				if e != nil {
					return e
				}
				canonical, e := agentcore.CanonicalJSON(json.RawMessage(c.Arguments))
				if e != nil {
					return e
				}
				digest := sha256.Sum256(canonical)
				row := &ToolCallRow{SessionID: x.Session.ID, RunID: x.Run.ID, RootRunID: x.Root.ID, ModelCallID: call.ID, StepNo: call.StepNo, CallOrdinal: uint64(i), ProviderCallID: c.ID, ToolKey: spec.Key, ExecutionClass: spec.ExecutionClass, Status: "prepared", ArgumentsHash: digest[:], ToolDefinitionSnapshot: specJSON, AuthorizationSnapshot: json.RawMessage(`{}`), BudgetReservation: zero, AgentConfigVersion: x.Agent.RowVersion, ResourceConfigVersion: x.Agent.RowVersion, ExecutorEpoch: ref.Epoch, FenceVersion: ref.Fence, CreatedAt: now, DeadlineAt: x.Run.DeadlineAt, UpdatedAt: now}
				if id, ok := bindingIDs[spec.Key]; ok {
					row.ToolBindingID = &id
				}
				if spec.MCP != nil {
					row.MCPBindingID = &spec.MCP.BindingID
					row.MCPServerID = &spec.MCP.ServerID
					row.MCPToolName = &spec.MCP.RemoteName
				}
				if e = st.InsertToolCall(row); e != nil {
					return e
				}
				rows[i] = row
				ids = append(ids, agentcore.ID(row.ID))
			}
			seq, e := appendEvent(st, x.Session, &x.Run.ID, "assistant/message", "model-result:"+strconv.FormatUint(call.ID, 10), map[string]any{"attempt_id": agentcore.ID(call.ID), "model_call_id": agentcore.ID(call.ID), "step_no": call.StepNo, "attempt_no": call.AttemptNo, "content": uiAssistant(message, ids, result.ReasoningDurationMS), "finish_reason": outcome.Response.FinishReason}, &StoredEvent{Message: &message, ModelCallID: agentcore.ID(call.ID)}, now)
			if e != nil {
				return e
			}
			call.ResponseEventSeq = &seq
			call.Status = "completed"
			out.AssistantSeq = agentcore.Seq(seq)
			out.Calls = []agentcore.PreparedToolCall{}
			for i, row := range rows {
				c := message.ToolCalls[i]
				spec := checked[i].spec
				public := map[string]any{"tool_call_id": agentcore.ID(row.ID), "model_call_id": agentcore.ID(call.ID), "step_no": row.StepNo, "call_ordinal": row.CallOrdinal, "provider_call_id": row.ProviderCallID, "status": row.Status, "tool_key": row.ToolKey, "mcp_server_id": coreID(row.MCPServerID), "mcp_binding_id": coreID(row.MCPBindingID), "mcp_tool_name": row.MCPToolName, "arguments_hash": hexHash(row.ArgumentsHash), "execution_class": row.ExecutionClass, "policy": spec.Policy}
				var facts *StoredEvent
				if papi.IsTool(spec.Key) {
					facts = &StoredEvent{ExactToolArguments: c.Arguments}
				} else {
					public["arguments"] = json.RawMessage(c.Arguments)
				}
				seq, e := appendEvent(st, x.Session, &x.Run.ID, "tool/call", "", public, facts, now)
				if e != nil {
					return e
				}
				row.ArgumentsEventSeq = seq
				if e = st.SaveToolCall(row); e != nil {
					return e
				}
				out.Calls = append(out.Calls, agentcore.PreparedToolCall{Ref: ref, ID: agentcore.ID(row.ID), ModelCallID: agentcore.ID(call.ID), Step: uint32(call.StepNo), Ordinal: uint32(i), Call: c, Spec: spec})
			}
			// Keep the declaration group contiguous. Commit rejected results before
			// any call can acquire a dispatch permit, including on replay.
			for i, tool := range checked {
				if detail := tool.argumentError; detail != nil {
					description, err := json.Marshal(detail)
					if err != nil {
						return err
					}
					content := "Tool was not executed. Correct its arguments using the tool schema and retry this call. " + string(description)
					executed := false
					if err = settleToolBudget(st, x.Run, rows[i], &executed); err != nil {
						return err
					}
					if _, err = settleToolEvent(st, x.Session, rows[i], "blocked", &executed, content, detail.Code, map[string]any{"diagnostic": detail}, now); err != nil {
						return err
					}
				}
			}
		}
		if out.Retry || out.RecoverContext {
			if e = st.SaveRun(x.Run); e != nil {
				return e
			}
		} else if e = settleModelReservation(st, x.Run, call, reason == "" || out.CorrectTools); e != nil {
			return e
		}
		if outcome.Response.ReturnedModel != "" {
			model := outcome.Response.ReturnedModel
			call.ResponseModelID = &model
		}
		call.FinishedAt = &now
		if e = st.SaveModelCall(call); e != nil {
			return e
		}
		if e = st.SaveSession(x.Session); e != nil {
			return e
		}
		out.Response = outcome.Response
		if reason != "" {
			out.Response.Message = message
		}
		out.Receipt = eventReceipt(x.Session.ID, from, x.Session.LastSeq)
		return nil
	})
	return out, e
}

func (s *Service) replayAttempt(st StateRepository, ref agentcore.ExecutionRef, call *ModelCallRow, out *agentcore.AttemptCommit) error {
	event, e := st.EventAt(call.SessionID, *call.ResponseEventSeq)
	if e != nil {
		return e
	}
	if event == nil {
		return integrity()
	}
	stored, e := decodeEvent(*event)
	if e != nil {
		return e
	}
	if stored.Message == nil {
		return integrity()
	}
	out.Response.Message = *stored.Message
	out.AssistantSeq = agentcore.Seq(*call.ResponseEventSeq)
	out.Receipt = eventReceipt(call.SessionID, *call.ResponseEventSeq, *call.ResponseEventSeq)
	if call.Status != "completed" {
		if stored.CorrectTools {
			out.CorrectTools = true
			out.Receipt = eventReceipt(call.SessionID, *call.ResponseEventSeq, *call.ResponseEventSeq+1)
			return nil
		}
		if stored.Retry != nil {
			restoreRetry(out, stored.Retry)
			return nil
		}
		if stored.ContextRecovery {
			out.RecoverContext = true
			return nil
		}
		out.Failure = modelcore.ErrInvalidResponse
		return nil
	}
	rows, e := st.RunTools(*call.RunID)
	if e != nil {
		return e
	}
	out.Calls = []agentcore.PreparedToolCall{}
	for _, row := range rows {
		if row.ModelCallID != call.ID {
			continue
		}
		if int(row.CallOrdinal) >= len(stored.Message.ToolCalls) {
			return integrity()
		}
		var spec agentcore.ToolSpec
		if json.Unmarshal(row.ToolDefinitionSnapshot, &spec) != nil {
			return integrity()
		}
		out.Calls = append(out.Calls, agentcore.PreparedToolCall{Ref: ref, ID: agentcore.ID(row.ID), ModelCallID: agentcore.ID(call.ID), Step: uint32(call.StepNo), Ordinal: uint32(row.CallOrdinal), Call: stored.Message.ToolCalls[row.CallOrdinal], Spec: spec})
	}
	return nil
}
