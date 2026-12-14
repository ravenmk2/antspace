package agentcore

import "time"

type Budget struct {
	ModelCalls   uint64 `json:"model_calls"`
	ToolCalls    uint64 `json:"tool_calls"`
	Children     uint64 `json:"children"`
	InputTokens  uint64 `json:"input_tokens"`
	OutputTokens uint64 `json:"output_tokens"`
}

// Limits are signed so -1 never aliases a usage count or a disabled capability.
type BudgetLimit struct {
	ModelCalls   int `json:"model_calls"`
	ToolCalls    int `json:"tool_calls"`
	Children     int `json:"children"`
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}
type BudgetLedger struct {
	Limit    BudgetLimit `json:"limit"`
	Reserved Budget      `json:"reserved"`
	Used     Budget      `json:"used"`
	Version  Version     `json:"version"`
}
type Reservation struct {
	Amount  Budget
	Settled bool
}

func budgetFields(v *Budget) []*uint64 {
	return []*uint64{&v.ModelCalls, &v.ToolCalls, &v.Children, &v.InputTokens, &v.OutputTokens}
}

// Reserve charges the run that owns the call. The store holds its run lock.
func (v BudgetLedger) Reserve(amount Budget) (BudgetLedger, Reservation, error) {
	limits := [...]int{v.Limit.ModelCalls, v.Limit.ToolCalls, v.Limit.Children, v.Limit.InputTokens, v.Limit.OutputTokens}
	used, reserved, amounts := budgetFields(&v.Used), budgetFields(&v.Reserved), budgetFields(&amount)
	for i, n := range limits {
		if n == Unlimited {
			if ^uint64(0)-*reserved[i] < *amounts[i] {
				return v, Reservation{}, reject("BUDGET_INTEGRITY_ERROR")
			}
			continue
		}
		limit := uint64(n)
		if n < 0 || *used[i] > limit || *reserved[i] > limit-*used[i] || *amounts[i] > limit-*used[i]-*reserved[i] {
			return v, Reservation{}, reject("BUDGET_EXCEEDED")
		}
	}
	for i := range reserved {
		*reserved[i] += *amounts[i]
	}
	v.Version++
	return v, Reservation{Amount: amount}, nil
}

// A nil actual preserves the reservation for an unknown external outcome.
// Settlement exceeding a reserved estimate still records known actual use;
// subsequent reservations fail rather than silently discarding billed usage.
func (v BudgetLedger) Settle(r Reservation, actual *Budget) (BudgetLedger, Reservation, error) {
	if r.Settled || actual == nil {
		return v, r, nil
	}
	reserved, amounts, used, values := budgetFields(&v.Reserved), budgetFields(&r.Amount), budgetFields(&v.Used), budgetFields(actual)
	for i := range reserved {
		if *reserved[i] < *amounts[i] || ^uint64(0)-*used[i] < *values[i] {
			return v, r, reject("BUDGET_INTEGRITY_ERROR")
		}
	}
	for i := range reserved {
		*reserved[i] -= *amounts[i]
		*used[i] += *values[i]
	}
	v.Version++
	r.Settled = true
	return v, r, nil
}

const (
	Unlimited   = -1
	MaxParallel = 20
	MaxSteps    = 1000
)

// InvalidLimit is shared by the definition API and the execution boundary.
func (p Policy) InvalidLimit() string {
	for _, field := range []struct {
		name            string
		value, min, max int
	}{
		{"max_steps", p.MaxSteps, 1, MaxSteps},
		{"max_model_calls", p.MaxModelCalls, 1, 10_000},
		{"max_tool_calls", p.MaxToolCalls, 1, 10_000},
		{"max_children", p.MaxChildren, 0, 100},
		{"max_input_tokens", p.MaxInputTokens, 1, 1_000_000_000},
		{"max_output_tokens", p.MaxOutputTokens, 1, 10_000_000},
		{"run_timeout_seconds", p.RunTimeoutSeconds, 60, 86400},
		{"queue_timeout_seconds", p.QueueTimeoutSeconds, 60, 86400},
		{"question_timeout_seconds", p.QuestionTimeoutSeconds, 5, 600},
		{"approval_timeout_seconds", p.ApprovalTimeoutSeconds, 15, 900},
	} {
		if field.value != Unlimited && (field.value < field.min || field.value > field.max) {
			return field.name
		}
	}
	if p.MaxModelRetries < UnlimitedModelRetries {
		return "max_model_retries"
	}
	if p.MaxParallelTools < 1 || p.MaxParallelTools > MaxParallel {
		return "max_parallel_tools"
	}
	if p.MaxParallelChildren < 1 || p.MaxParallelChildren > MaxParallel {
		return "max_parallel_children"
	}
	return ""
}

func (p Policy) AllowsStep(step uint32) bool {
	return step > 0 && (p.MaxSteps == Unlimited || int64(step) <= int64(p.MaxSteps))
}

func ValidatePolicy(p Policy) error {
	if field := p.InvalidLimit(); field != "" {
		return invalid(field)
	}
	if p.ApprovalPolicy != "ask" && p.ApprovalPolicy != "preauthorized_only" {
		return invalid("approval_policy")
	}
	return nil
}

func LimitFromPolicy(p Policy) BudgetLimit {
	return BudgetLimit{ModelCalls: p.MaxModelCalls, ToolCalls: p.MaxToolCalls, Children: p.MaxChildren, InputTokens: p.MaxInputTokens, OutputTokens: p.MaxOutputTokens}
}

// A zero runtime deadline represents an absent deadline in storage.
func BeforeDeadline(now, deadline time.Time) bool { return deadline.IsZero() || now.Before(deadline) }

func BoundedDeadline(now time.Time, seconds int, root time.Time) time.Time {
	if seconds == Unlimited {
		return root
	}
	deadline := now.Add(time.Duration(seconds) * time.Second)
	if !root.IsZero() && root.Before(deadline) {
		return root
	}
	return deadline
}

func CheckExecution(run Run, ref ExecutionRef, now time.Time) error {
	if run.Ref != ref {
		return reject("EXECUTION_FENCED")
	}
	if !run.Status.Active() || run.Status == Stopping {
		return reject("RUN_NOT_EXECUTABLE")
	}
	if !BeforeDeadline(now, run.Deadline) {
		return reject("DEADLINE_EXCEEDED")
	}
	return nil
}
