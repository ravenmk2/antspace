package agentcore

import (
	"context"
	"errors"
	"time"

	"github.com/ravenmk2/antspace/internal/diagnostic"
)

var ErrWaitingInput = errors.New("turn ended awaiting human input")

// ToolRunner is shared by all Runs. Its small worker pool is held only across
// dispatch, never while waiting for an interaction, child, or durable result.
// Child/control tools may use their own dispatcher path without this pool.
type ToolRunner struct {
	Store        ToolStore
	Dispatcher   ToolDispatcher
	Hub          *Hub
	Workers      chan struct{}
	PollInterval time.Duration
}

func NewToolRunner(store ToolStore, dispatcher ToolDispatcher, workers int) (*ToolRunner, error) {
	if store == nil || dispatcher == nil || workers < 1 || workers > 256 {
		return nil, invalid("tool_runner")
	}
	return &ToolRunner{Store: store, Dispatcher: dispatcher, Workers: make(chan struct{}, workers), PollInterval: 100 * time.Millisecond}, nil
}
func (r *ToolRunner) Invoke(ctx context.Context, execution ExecutionContext, call PreparedToolCall) (ToolCompletion, error) {
	if call.Ref != execution.Ref {
		return ToolCompletion{}, reject("EXECUTION_FENCED")
	}
	interval := r.PollInterval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	// Subscribe before reading durable state so even a very fast answer
	// wakes us. Keep a slow fallback for missed notifications.
	var question *Subscription
	if r.Hub != nil && call.Spec.ExecutionClass == "question" {
		question, _ = r.Hub.Subscribe(call.Ref.SessionID)
		defer question.Close()
	}
	for {
		// A control dispatcher can block on a child/question but must not hold
		// a shared execution worker. The per-Run ToolBatch still holds its slot.
		pooled := call.Spec.ExecutionClass != "child" && call.Spec.ExecutionClass != "question"
		if pooled {
			select {
			case <-ctx.Done():
				return ToolCompletion{}, ctx.Err()
			case r.Workers <- struct{}{}:
			}
		}
		admission, err := r.Store.PrepareDispatch(ctx, execution.Ref, call.ID)
		if err != nil {
			if pooled {
				<-r.Workers
			}
			return ToolCompletion{}, err
		}
		if admission.Kind == "execute" {
			if admission.Permit.Call.ID != call.ID || admission.Permit.Call.Ref != call.Ref || admission.Permit.Token == "" || admission.Permit.Deadline.IsZero() && (call.Spec.ExecutionClass != "child" || execution.Policy.RunTimeoutSeconds != Unlimited) {
				if pooled {
					<-r.Workers
				}
				return ToolCompletion{}, reject("DISPATCH_PERMIT_INVALID")
			}
			dispatchCtx, cancel := runContext(ctx, admission.Permit.Deadline)
			observation, dispatchErr := r.dispatch(dispatchCtx, execution, admission.Permit)
			cancel()
			if observation.Diagnostic == nil {
				observation.Diagnostic = diagnostic.From(diagnostic.With(dispatchErr, diagnostic.Detail{Source: "tool", Stage: "execute", Code: observation.Reason}))
			}
			if pooled {
				<-r.Workers
			}
			if dispatchErr != nil && observation.Status == "" {
				observation.Status = "outcome_unknown"
				observation.Executed = nil
				observation.Reason = "TOOL_RESULT_UNCONFIRMED"
				if errors.Is(dispatchErr, context.DeadlineExceeded) {
					observation.Reason = "TOOL_DEADLINE_EXCEEDED"
				}
			}
			if observation.Status == "outcome_unknown" && observation.Content == "" {
				observation.Content = call.Spec.Key + ": " + observation.Reason + ". Execution could not be confirmed. Check its effects before repeating the operation."
			}
			if observation.Committed != nil && observation.Committed.ValidateTool(call.ID, call.Ref.SessionID) != nil {
				// Ignore an unusable receipt. CompleteTool resolves by the original call ID.
				observation = DispatchObservation{Status: "outcome_unknown", Reason: "TOOL_RECEIPT_INVALID", Content: "The tool returned an invalid receipt. Verify its effects before repeating the operation."}
			}
			if observation.Committed != nil {
				if r.Hub != nil {
					r.Hub.Committed(ctx, *observation.Committed)
				}
				// Re-read the uniquely committed projection, never trust a
				// dispatcher's ad-hoc string after a transactional operation.
				lookupCtx, lookupCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				commit, err := r.Store.LookupCompletion(lookupCtx, call.ID)
				if err != nil && lookupCtx.Err() == nil {
					commit, err = r.Store.LookupCompletion(lookupCtx, call.ID)
				}
				lookupCancel()
				if err != nil {
					return ToolCompletion{}, err
				}
				return checkedCompletion(call, commit.Result)
			}
			finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			commit, err := r.Store.CompleteTool(finishCtx, call.Ref, ToolResult{Call: call, Observation: observation})
			if err != nil && finishCtx.Err() == nil {
				// A lost commit acknowledgement can hide an already durable result.
				// CompleteTool is idempotent by call ID; never dispatch a second time.
				if existing, lookupErr := r.Store.LookupCompletion(finishCtx, call.ID); lookupErr == nil {
					if existing.Result.Status != "outcome_unknown" || observation.Executed == nil {
						commit, err = existing, nil
					}
				} else {
					commit, err = r.Store.CompleteTool(finishCtx, call.Ref, ToolResult{Call: call, Observation: observation})
				}
			}
			if err != nil {
				// A stopped turn may already contain an immutable unknown result.
				// Preserve it and append the late, verified observation instead of
				// reviving the turn or discarding evidence that the work ended.
				if observation.Executed != nil && (observation.Status == "succeeded" || observation.Status == "failed" || observation.Status == "cancelled") {
					receipt, reconcileErr := r.Store.RecordReconciliation(finishCtx, ReconciliationEvidence{Ref: call.Ref, CallID: call.ID, ObservedStatus: observation.Status, Executed: observation.Executed, Reason: observation.Reason, ObservedAt: time.Now().UTC()})
					if reconcileErr == nil && r.Hub != nil {
						r.Hub.Committed(finishCtx, receipt)
					}
				}
				finishCancel()
				return ToolCompletion{}, err
			}
			finishCancel()
			if r.Hub != nil {
				r.Hub.Committed(ctx, commit.Receipt)
			}
			return checkedCompletion(call, commit.Result)
		}
		if pooled {
			<-r.Workers
		}
		switch admission.Kind {
		case "blocked", "already_completed":
			if admission.Completion == nil {
				return ToolCompletion{}, reject("TOOL_RESULT_MISSING")
			}
			return checkedCompletion(call, *admission.Completion)
		case "await_interaction":
			if call.Spec.ExecutionClass != "question" {
				return ToolCompletion{}, ErrWaitingInput
			}
			if question != nil {
				var slot *rootSlot
				if !call.Spec.ParallelSafe && call.Ref.RunID == call.Ref.RootRunID {
					slot, _ = ctx.Value(rootSlotKey{}).(*rootSlot)
				}
				if err := slot.wait(ctx, question.wake, time.After(30*time.Second)); err != nil {
					return ToolCompletion{}, err
				}
				question.Resync()
				continue
			}
			fallthrough
		case "await_result":
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ToolCompletion{}, ctx.Err()
			case <-timer.C:
			}
		default:
			return ToolCompletion{}, reject("DISPATCH_STATE_INVALID")
		}
	}
}

// A tool implementation can panic after dispatch. Its physical outcome is unknown.
func (r *ToolRunner) dispatch(ctx context.Context, execution ExecutionContext, permit DispatchPermit) (obs DispatchObservation, err error) {
	defer func() {
		if recover() != nil {
			obs = DispatchObservation{Status: "outcome_unknown", Reason: "TOOL_DISPATCH_PANIC"}
			err = errors.New("tool dispatcher panicked")
		}
	}()
	return r.Dispatcher.Dispatch(ctx, execution, permit)
}

func checkedCompletion(call PreparedToolCall, result ToolCompletion) (ToolCompletion, error) {
	if err := result.Receipt.ValidateTool(call.ID, call.Ref.SessionID); err != nil {
		return ToolCompletion{}, err
	}
	switch result.Status {
	case "succeeded", "failed", "blocked", "cancelled", "outcome_unknown":
		return result, nil
	default:
		return ToolCompletion{}, errors.New("invalid terminal tool result")
	}
}
