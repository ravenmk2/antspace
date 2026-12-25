package papi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/ravenmk2/antspace/internal/agentcore"
)

const ProjectAgentRequired = "PAPI_PROJECT_AGENT_REQUIRED"
const PlatformOrProjectAgentRequired = "PAPI_PLATFORM_OR_PROJECT_AGENT_REQUIRED"
const GrantIncompatible = "PAPI_GRANT_INCOMPATIBLE"

func (op *Operation) checkScope(auth agentcore.Authorization) error {
	project := auth.AgentScopeKind == "project" && auth.AgentScopeID != 0
	switch op.binding.scope {
	case "project":
		if !project {
			return &Failure{Code: ProjectAgentRequired}
		}
	case "platform_or_project":
		platform := auth.AgentScopeKind == "platform" && auth.AgentScopeID == 0
		if !project && !platform {
			return &Failure{Code: PlatformOrProjectAgentRequired}
		}
	}
	return nil
}

type Authorization struct {
	ConnID      string `json:"conn_id,omitempty"`
	Conn        string `json:"conn,omitempty"`
	Code        string `json:"api_code,omitempty"`
	Fingerprint string `json:"definition_fingerprint,omitempty"`
}

func (op *Operation) usesJenkinsConnection() bool {
	return strings.HasPrefix(op.Code, "jenkins.") && op.Code != "jenkins.conn.list"
}

func (op *Operation) MatchesAuthorization(auth Authorization) bool {
	return op != nil && auth.Code == op.Code && auth.Fingerprint == op.fingerprint
}

// MatchesJenkinsRead checks the operation frozen at dispatch. A tool label or
// an HTTP status alone cannot establish that the request was read-only.
func (op *Operation) MatchesJenkinsRead(auth Authorization) bool {
	return op.MatchesAuthorization(auth) && op.usesJenkinsConnection() && op.Effect == "read" && !op.RequiresSandbox()
}

type Failure struct {
	Code       string `json:"code"`
	Field      string `json:"field_path,omitempty"`
	Constraint string `json:"constraint,omitempty"`
}

func (f *Failure) Error() string { return f.Code }

func (f *Failure) Content() string {
	message := "The AntSpace Platform API operation is unavailable to this agent."
	switch f.Code {
	case ProjectAgentRequired:
		message = "此操作仅支持项目范围的助手。"
	case PlatformOrProjectAgentRequired:
		message = "此操作仅支持平台或项目范围的助手。"
	case InvalidArguments:
		message = "The AntSpace Platform API arguments did not pass validation."
	case "RESOURCE_ACCESS_DENIED":
		message = "当前账号或作用域无法访问此连接。"
	case "RESOURCE_DISABLED":
		message = "服务连接已停用。"
	case "CREDENTIAL_UNAVAILABLE":
		message = "执行账号缺少可用的首选凭据。"
	case DefinitionChanged:
		message = "The AntSpace Platform API definition has changed. Inspect the current definition before preparing a new call."
	case GrantIncompatible:
		message = "此 API 的授权与当前参数定义不兼容。请更新该操作的参数限制。"
	}
	data, _ := json.Marshal(struct {
		Error   *Failure `json:"error"`
		Message string   `json:"message"`
	}{f, message})
	return string(data)
}

func invalidArguments(err error) *Failure {
	var specific *argumentError
	if errors.As(err, &specific) {
		return &Failure{Code: InvalidArguments, Field: specific.Path, Constraint: specific.Constraint}
	}
	return &Failure{Code: InvalidArguments, Field: "/", Constraint: "validUniqueObject"}
}

// ValidateEnvelope checks the model-facing schema with exact JSON numbers.
// Duplicate-key checks also run at admission against the original source text.
func ValidateEnvelope(rawSchema json.RawMessage, args string) error {
	schema, err := compileSchema(rawSchema)
	if err != nil {
		return err
	}
	var object map[string]any
	decoder := json.NewDecoder(strings.NewReader(args))
	decoder.UseNumber()
	if !json.Valid([]byte(args)) || decoder.Decode(&object) != nil || object == nil {
		return invalidArguments(&argumentError{Path: "", Constraint: "type"})
	}
	if err = schema.validate(object, ""); err != nil {
		return invalidArguments(err)
	}
	return nil
}

type toolInput struct {
	API    string          `json:"api"`
	Args   json.RawMessage `json:"args"`
	Query  string          `json:"query"`
	Offset json.Number     `json:"offset"`
	Limit  json.Number     `json:"limit"`
}

func (r *Registry) Prepare(ctx context.Context, execution agentcore.ExecutionContext, key, args string) (Authorization, error) {
	return r.PrepareWithConnection(ctx, execution, key, args, nil)
}

type ConnectionResolver func(id, path string) (string, string, error)

func (r *Registry) PrepareWithConnection(ctx context.Context, execution agentcore.ExecutionContext, key, args string, resolve ConnectionResolver) (Authorization, error) {
	if r == nil {
		return Authorization{}, &Failure{Code: Unavailable}
	}
	if _, err := decodeObject([]byte(args)); err != nil {
		return Authorization{}, invalidArguments(err)
	}
	var input toolInput
	if err := json.Unmarshal([]byte(args), &input); err != nil {
		return Authorization{}, invalidArguments(err)
	}
	if key == ListTool {
		return Authorization{}, nil
	}
	op, grant, err := r.resolve(execution.PAPIGrants, input.API)
	if err != nil {
		return Authorization{}, err
	}
	auth := Authorization{Code: op.Code, Fingerprint: op.fingerprint}
	if key == CallTool {
		if err := op.checkScope(execution.Authorization); err != nil {
			return Authorization{}, err
		}
		_, restriction, err := op.grantSchema(grant)
		if err != nil {
			return Authorization{}, err
		}
		if err = op.validate(input.Args, nil); err != nil {
			return Authorization{}, invalidArguments(err)
		}
		if op.usesJenkinsConnection() {
			if resolve == nil {
				return Authorization{}, &Failure{Code: Unavailable}
			}
			var selector struct {
				ID   string `json:"conn_id"`
				Path string `json:"conn"`
			}
			if err = json.Unmarshal(input.Args, &selector); err != nil {
				return Authorization{}, invalidArguments(err)
			}
			auth.ConnID, auth.Conn, err = resolve(selector.ID, selector.Path)
			if err != nil {
				return Authorization{}, err
			}
		}
		if err = validateGrant(input.Args, restriction, auth); err != nil {
			return Authorization{}, invalidArguments(err)
		}
		if op.binding.authorize != nil {
			if err = op.binding.authorize(ctx, execution, input.Args); err != nil {
				return Authorization{}, err
			}
		}
	}
	return auth, nil
}

// Check connection restrictions against the resolved identity, including when
// the caller selected the connection using the other spelling.
func validateGrant(raw json.RawMessage, restriction *inputSchema, auth Authorization) error {
	if restriction == nil {
		return nil
	}
	obj, err := decodeObject(raw)
	if err != nil {
		return err
	}
	if auth.ConnID != "" {
		for key, value := range map[string]string{"conn_id": auth.ConnID, "conn": auth.Conn} {
			if restriction.closed && restriction.props[key] == nil && (restriction.props["conn_id"] != nil || restriction.props["conn"] != nil) {
				delete(obj, key)
			} else {
				obj[key] = value
			}
		}
	}
	return restriction.validate(obj, "/args")
}

func (r *Registry) resolve(grants []agentcore.PAPIGrant, code string) (*Operation, agentcore.PAPIGrant, error) {
	for _, grant := range grants {
		if grant.Code == code {
			op := r.Operation(code)
			if op == nil {
				return nil, grant, &Failure{Code: Unavailable}
			}
			return op, grant, nil
		}
	}
	return nil, agentcore.PAPIGrant{}, &Failure{Code: Unavailable}
}

func (r *Registry) Dispatch(ctx context.Context, execution agentcore.ExecutionContext, key, raw string, authorization Authorization, callID agentcore.ID) (json.RawMessage, error) {
	var input toolInput
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		return nil, invalidArguments(err)
	}
	if key == ListTool {
		return json.Marshal(r.list(execution.PAPIGrants, input))
	}
	op, grant, err := r.resolve(execution.PAPIGrants, input.API)
	if err != nil {
		return nil, err
	}
	if !op.MatchesAuthorization(authorization) {
		return nil, &Failure{Code: DefinitionChanged}
	}
	if key == DescTool {
		return op.describe(grant)
	}
	if err := op.checkScope(execution.Authorization); err != nil {
		return nil, err
	}
	if op.usesJenkinsConnection() {
		if authorization.ConnID == "" || authorization.Conn == "" {
			return nil, &Failure{Code: Unavailable}
		}
		args, err := decodeObject(input.Args)
		if err != nil {
			return nil, invalidArguments(err)
		}
		args["conn_id"], args["conn"] = authorization.ConnID, authorization.Conn
		input.Args, err = json.Marshal(args)
		if err != nil {
			return nil, err
		}
	}
	return op.binding.run(ctx, execution, callID, input.Args)
}

// JobCall admits only explicitly job-enabled operations.
func (r *Registry) JobCall(raw json.RawMessage) (string, json.RawMessage, error) {
	obj, err := decodeObject(raw)
	if err != nil || len(obj) != 2 || obj["api"] == nil || obj["args"] == nil {
		return "", nil, invalidArguments(err)
	}
	var in toolInput
	if json.Unmarshal(raw, &in) != nil || !slices.Contains(JenkinsCodes, in.API) || r == nil {
		return "", nil, &Failure{Code: Unavailable}
	}
	op := r.Operation(in.API)
	if op == nil {
		return "", nil, &Failure{Code: Unavailable}
	}
	if err := op.validate(in.Args, nil); err != nil {
		return "", nil, invalidArguments(err)
	}
	return in.API, in.Args, nil
}

type listing struct {
	Items      []Summary `json:"items"`
	NextOffset int       `json:"next_offset,omitempty"`
}

func (r *Registry) list(grants []agentcore.PAPIGrant, input toolInput) listing {
	query := strings.ToLower(strings.TrimSpace(input.Query))
	visible := make(map[string]bool, len(grants))
	for _, grant := range grants {
		visible[grant.Code] = true
	}
	items := []Summary{}
	for _, code := range r.codes {
		op := r.operations[code]
		if visible[code] && op.Matches(query) {
			items = append(items, op.summary())
		}
	}
	count, _ := input.Limit.Float64()
	limit := int(count)
	if limit < 1 || limit > 50 {
		limit = 20
	}
	offset, _ := input.Offset.Float64()
	start := int(min(max(0, offset), float64(len(items))))
	end := min(start+limit, len(items))
	result := listing{Items: items[start:end]}
	if end < len(items) {
		result.NextOffset = end
	}
	return result
}

func (op *Operation) grantSchema(grant agentcore.PAPIGrant) (json.RawMessage, *inputSchema, error) {
	var constraints Constraints
	if err := json.Unmarshal([]byte(grant.Constraints), &constraints); err != nil {
		return nil, nil, err
	}
	if len(constraints.ArgsSchema) == 0 {
		return nil, nil, nil
	}
	restriction, err := compileSchema(constraints.ArgsSchema)
	if err != nil {
		return nil, nil, err
	}
	if err := op.schema.checkGrantFields(restriction, ""); err != nil {
		return nil, nil, err
	}
	// SHA used to be required by the operation. Keep SHA-scoped grants
	// scoped to a commit even when GitLab allows merging without a SHA.
	if grant.Code == "gitlab.mr.merge" && restriction.props["sha"] != nil && !slices.Contains(restriction.required, "sha") {
		restriction.required = append(restriction.required, "sha")
		raw, err := json.Marshal(map[string][]json.RawMessage{"allOf": {constraints.ArgsSchema, json.RawMessage(`{"required":["sha"]}`)}})
		return raw, restriction, err
	}
	return constraints.ArgsSchema, restriction, nil
}

func (op *Operation) describe(grant agentcore.PAPIGrant) (json.RawMessage, error) {
	rawSchema, restriction, err := op.grantSchema(grant)
	if err != nil {
		return nil, err
	}
	var effective any = op.InputSchema
	var resolvedConstraint json.RawMessage
	if restriction != nil && op.usesJenkinsConnection() {
		resolvedConstraint = rawSchema
	} else if restriction != nil {
		effective = map[string][]json.RawMessage{"allOf": {op.InputSchema, rawSchema}}
	}
	var example json.RawMessage
	if resolvedConstraint == nil && op.validate(op.ExampleArgs, restriction) == nil {
		example = op.ExampleArgs
	}
	return json.Marshal(struct {
		Summary
		Description        string          `json:"description"`
		InputSchema        any             `json:"input_schema"`
		ResolvedConstraint json.RawMessage `json:"resolved_args_schema,omitempty"`
		ExampleArgs        json.RawMessage `json:"example_args,omitempty"`
		ResultDescription  string          `json:"result_description"`
	}{op.summary(), op.Description, effective, resolvedConstraint, example, op.ResultDescription})
}
