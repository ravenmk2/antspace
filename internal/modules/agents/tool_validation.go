package agents

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modelcore"
	"github.com/ravenmk2/antspace/internal/papi"
)

type declarationIssue struct {
	index int
	code  string
}

// A malformed tool group cannot be replayed in native provider history. Reject
// the entire group before dispatch and describe the correction on the next step.
type rejectedToolBatch []declarationIssue

func (b rejectedToolBatch) Error() string { return "invalid tool declarations" }
func (b rejectedToolBatch) Unwrap() error { return invalidToolResponse(b[0].code) }

func (b rejectedToolBatch) feedback(calls []modelcore.ToolCall, tools []agentcore.ToolSpec, grants []agentcore.PAPIGrant) string {
	var msg strings.Builder
	msg.WriteString("No tool in your last batch was executed. Resubmit the needed calls, correcting these errors. Use only tools declared in this request and pass arguments as a JSON object matching the tool schema.")
	hasCall := slices.ContainsFunc(tools, func(t agentcore.ToolSpec) bool {
		return t.MCP == nil && t.Key == papi.CallTool && t.Definition.Name == papi.CallTool
	})
	for _, issue := range b {
		if msg.Len() > 4096 {
			msg.WriteString("\nAdditional invalid calls omitted. Review the remaining declarations.")
			break
		}
		c := calls[issue.index]
		name, _ := json.Marshal(c.Name)
		fmt.Fprintf(&msg, "\nCall %d (%s): ", issue.index+1, name)
		if issue.code == "MODEL_TOOL_ARGUMENTS_NOT_OBJECT" {
			msg.WriteString("Invalid arguments. Supply a JSON object with quoted field names and valid JSON values.")
			continue
		}
		msg.WriteString("Unknown tool name.")
		if hasCall && slices.ContainsFunc(grants, func(g agentcore.PAPIGrant) bool { return g.Code == c.Name }) {
			args := "{}"
			if len(c.Arguments) <= 512 && c.HasObjectArguments() {
				raw, _ := json.Marshal(json.RawMessage(c.Arguments))
				args = string(raw)
			}
			fmt.Fprintf(&msg, " Call papi_call with {\"api\":%s,\"args\":%s}, using the API's required fields inside args.", name, args)
		}
	}
	return msg.String()
}

type rejectedTool struct {
	Name          string `json:"name"`
	ArgumentsText string `json:"arguments_text"`
	Truncated     bool   `json:"truncated"`
}

func rejectedTools(calls []modelcore.ToolCall) []rejectedTool {
	result := make([]rejectedTool, 0, len(calls))
	// Keep rows, but bound preview bytes independently of executable arguments.
	for _, call := range calls {
		raw := call.Arguments
		if len(raw) > 512 {
			raw = raw[:512]
		}
		result = append(result, rejectedTool{Name: call.Name, ArgumentsText: strings.ToValidUTF8(raw, ""), Truncated: len(raw) < len(call.Arguments)})
	}
	return result
}
