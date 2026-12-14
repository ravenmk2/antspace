package eino

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modelcore"
)

// Engine leaves lifecycle and retries visible to core hooks. Eino alone chooses
// when to advance from a committed assistant through its tools to the next step.
// A fresh instance of the framework is built for each Run, never a checkpoint.
type Engine struct {
	MaxSteps int
}

func (e Engine) Execute(ctx context.Context, ref agentcore.ExecutionRef, hooks agentcore.EngineHooks) error {
	if hooks == nil {
		return errors.New("missing execution hooks")
	}
	steps := e.MaxSteps
	// Production limits are checked by PrepareStep against the frozen run policy.
	// Eino substitutes its own small default for non-positive MaxIterations.
	if steps == 0 || steps == agentcore.Unlimited {
		steps = math.MaxInt
	} else if steps < 1 || steps > agentcore.MaxSteps {
		return errors.New("invalid execution limits")
	}
	var completed uint32
	if resumed, ok := hooks.(interface{ CompletedSteps() uint32 }); ok {
		completed = resumed.CompletedSteps()
	}
	first, err := hooks.PrepareStep(ctx, ref, completed+1)
	if err != nil {
		return err
	}
	if first.Ref != ref || first.Step != completed+1 {
		return errors.New("invalid prepared step")
	}
	b := &executionModel{completed: completed, ref: ref, hooks: hooks, prepared: first, maxSteps: steps}
	initial := make([]tool.BaseTool, 0, len(first.Tools))
	for _, spec := range first.Tools {
		info, err := toolInfo(spec.Definition)
		if err != nil {
			return err
		}
		initial = append(initial, &executionTool{info: info, bridge: b})
	}
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{Name: "controlled_execution", Model: b, MaxIterations: steps, Handlers: []adk.ChatModelAgentMiddleware{&stepMiddleware{bridge: b}}, ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: initial, UnknownToolsHandler: b.invoke}}})
	if err != nil {
		return fmt.Errorf("initialize execution adapter: %w", err)
	}
	for {
		iterator := agent.Run(ctx, &adk.AgentInput{Messages: []*schema.Message{}})
		for {
			event, ok := iterator.Next()
			if !ok {
				break
			}
			if event.Err != nil {
				return event.Err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.completed == 0 {
			return errors.New("execution produced no model call")
		}
		waiter, ok := hooks.(interface {
			AwaitChildReports(context.Context, agentcore.ExecutionRef) (bool, error)
		})
		if !ok {
			return nil
		}
		again, err := waiter.AwaitChildReports(ctx, ref)
		if err != nil || !again {
			return err
		}
	}
}

type executionModel struct {
	ref       agentcore.ExecutionRef
	hooks     agentcore.EngineHooks
	prepared  agentcore.PreparedStep
	completed uint32
	maxSteps  int
	batch     *agentcore.ToolBatch
}
type stepMiddleware struct {
	adk.BaseChatModelAgentMiddleware
	bridge *executionModel
}

func (m *stepMiddleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	b := m.bridge
	if b.completed >= b.prepared.Step {
		if int(b.completed) >= b.maxSteps {
			return ctx, nil, &agentcore.Error{Code: "STEP_LIMIT_EXCEEDED"}
		}
		step, err := b.hooks.PrepareStep(ctx, b.ref, b.completed+1)
		if err != nil {
			return ctx, nil, err
		}
		b.prepared = step
	}
	if b.prepared.Ref != b.ref || b.prepared.Step != b.completed+1 {
		return ctx, nil, errors.New("invalid prepared step")
	}
	state.Messages = make([]*schema.Message, 0, len(b.prepared.Request.Messages))
	for _, message := range b.prepared.Request.Messages {
		converted, err := toFramework(message)
		if err != nil {
			return ctx, nil, err
		}
		state.Messages = append(state.Messages, converted)
	}
	state.ToolInfos = make([]*schema.ToolInfo, 0, len(b.prepared.Tools))
	state.DeferredToolInfos = nil
	for _, spec := range b.prepared.Tools {
		info, err := toolInfo(spec.Definition)
		if err != nil {
			return ctx, nil, err
		}
		state.ToolInfos = append(state.ToolInfos, info)
	}
	return ctx, state, nil
}

func toolInfo(spec modelcore.Tool) (*schema.ToolInfo, error) {
	if spec.Name == "" || !json.Valid(spec.InputSchema) {
		return nil, modelcore.ErrInvalidRequest
	}
	raw, err := json.Marshal(map[string]any{"name": spec.Name, "desc": spec.Description, "has_params_one_of": true, "json_schema": spec.InputSchema})
	if err != nil {
		return nil, err
	}
	var info schema.ToolInfo
	if err = json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (m *executionModel) Generate(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	// The prepared request is the source of truth. Framework message conversion
	// and dynamic middleware must never replace native history or reorder tools.
	step := m.prepared
	imageRepaired := false
	for attempt := uint32(1); ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		permit, err := m.hooks.BeginAttempt(ctx, step, attempt)
		if err != nil {
			return nil, err
		}
		if permit.Ref != m.ref || permit.Step != step.Step || permit.Attempt != attempt || permit.Client == nil || permit.Deadline.IsZero() {
			return nil, errors.New("invalid attempt permit")
		}
		callCtx, cancel := context.WithDeadline(ctx, permit.Deadline)
		streamStarted := false
		var emitErr error
		response, callErr := permit.Client.Generate(callCtx, step.Request, func(d modelcore.Delta) error {
			streamStarted = true
			emitErr = m.hooks.Emit(callCtx, permit, d)
			return emitErr
		})
		if emitErr != nil {
			// A host observation/authorization failure is not a provider failure.
			callErr = &agentcore.Error{Code: "MODEL_STREAM_DELIVERY_FAILED"}
		}
		if callErr == nil {
			callErr = callCtx.Err()
		}
		if ctx.Err() != nil {
			callErr = ctx.Err()
		}
		if errors.Is(callErr, context.DeadlineExceeded) && ctx.Err() == nil {
			callErr = &agentcore.Error{Code: "MODEL_ATTEMPT_TIMEOUT"}
		}
		cancel()
		// Commit even a failed/partial response. A cancelled parent does not
		// cancel the bounded transaction that records its truthful outcome.
		commitCtx, commitCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		commit, commitErr := m.hooks.CompleteAttempt(commitCtx, permit, agentcore.AttemptOutcome{Response: response, Err: callErr, Cancelled: errors.Is(callErr, context.Canceled), StreamStarted: streamStarted})
		commitCancel()
		if commitErr != nil {
			return nil, commitErr
		}
		if commit.Failure != nil {
			return nil, commit.Failure
		}
		if commit.CorrectTools {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if int(step.Step) >= m.maxSteps {
				return nil, &agentcore.Error{Code: "STEP_LIMIT_EXCEEDED"}
			}
			step, err = m.hooks.PrepareStep(ctx, m.ref, step.Step+1)
			if err != nil {
				return nil, err
			}
			m.prepared = step
			attempt = 0
			continue
		}
		if callErr != nil {
			if commit.RecoverContext && ctx.Err() == nil {
				if recovery, ok := m.hooks.(interface {
					RecoverContext(context.Context, agentcore.PreparedStep) (agentcore.PreparedStep, bool, error)
				}); ok {
					rebuilt, changed, err := recovery.RecoverContext(ctx, step)
					if err != nil {
						return nil, err
					}
					if changed {
						step, m.prepared = rebuilt, rebuilt
						continue
					}
				}
			}
			if errors.Is(callErr, modelcore.ErrImageFileRejected) && !streamStarted && !imageRepaired && int(step.Step) < m.maxSteps {
				if repair, ok := m.hooks.(interface {
					RepairImageFiles(context.Context, agentcore.PreparedStep) (bool, error)
				}); ok {
					repaired, err := repair.RepairImageFiles(ctx, step)
					if err != nil {
						return nil, err
					}
					if repaired {
						step, err = m.hooks.PrepareStep(ctx, m.ref, step.Step+1)
						if err != nil {
							return nil, err
						}
						m.prepared = step
						imageRepaired = true
						attempt = 0
						continue
					}
				}
			}
			if !commit.Retry {
				return nil, callErr
			}
			if commit.RetryAfter < 0 || commit.RetryAfter > time.Minute {
				return nil, errors.New("invalid retry delay")
			}
			timer := time.NewTimer(commit.RetryAfter)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if commit.Retry || commit.RecoverContext {
			return nil, errors.New("successful attempt cannot retry")
		}
		if err := validateCommit(response, commit, permit); err != nil {
			return nil, err
		}
		batch, err := agentcore.NewToolBatch(commit.Calls, step.MaxParallelTools)
		if err != nil {
			return nil, err
		}
		m.batch = batch
		m.completed = step.Step
		return toFramework(commit.Response.Message)
	}
}

func validateCommit(response modelcore.Response, commit agentcore.AttemptCommit, p agentcore.AttemptPermit) error {
	before, err := json.Marshal(response.Message)
	if err != nil {
		return err
	}
	after, err := json.Marshal(commit.Response.Message)
	if err != nil {
		return err
	}
	if string(before) != string(after) || len(commit.Calls) != len(response.Message.ToolCalls) {
		return errors.New("committed assistant mismatch")
	}
	for n, c := range commit.Calls {
		if c.Ref != p.Ref || c.ModelCallID != p.CallID || c.Step != p.Step || c.Call != response.Message.ToolCalls[n] {
			return errors.New("committed tool mismatch")
		}
	}
	return nil
}
func (m *executionModel) Stream(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	v, e := m.Generate(ctx, in, opts...)
	if e != nil {
		return nil, e
	}
	return schema.StreamReaderFromArray([]*schema.Message{v}), nil
}
func (m *executionModel) invoke(ctx context.Context, name, arguments string) (string, error) {
	if m.batch == nil {
		return "", errors.New("tool declaration not committed")
	}
	call, release, err := m.batch.Acquire(ctx, compose.GetToolCallID(ctx), name, arguments)
	if err != nil {
		return "", err
	}
	defer release()
	result, err := m.hooks.InvokeTool(ctx, call)
	if err != nil {
		m.batch.Abort(err)
		return "", err
	}
	if err = result.Receipt.ValidateTool(call.ID, call.Ref.SessionID); err != nil {
		m.batch.Abort(err)
		return "", err
	}
	return result.Content, nil
}

type executionTool struct {
	info   *schema.ToolInfo
	bridge *executionModel
}

func (t *executionTool) Info(context.Context) (*schema.ToolInfo, error) { return t.info, nil }
func (t *executionTool) InvokableRun(ctx context.Context, args string, _ ...tool.Option) (string, error) {
	return t.bridge.invoke(ctx, t.info.Name, args)
}

var _ agentcore.AgentEngine = Engine{}
