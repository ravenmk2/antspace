package agents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{16,128}$`)
var tagPattern = regexp.MustCompile(`^"[a-f0-9]{64}"$`)
var domainLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func missing() error     { return httpx.E(404, "NOT_FOUND", "助手资源不存在") }
func integrity() error   { return httpx.E(500, "DATA_INTEGRITY_ERROR", "助手数据完整性异常") }
func unavailable() error { return httpx.E(503, "SERVICE_UNAVAILABLE", "助手服务暂不可用") }
func inUse() error {
	return httpx.E(409, "RESOURCE_IN_USE", "资源仍被引用，请先停用或解除引用")
}
func same(a, b any) bool { x, _ := json.Marshal(a); y, _ := json.Marshal(b); return bytes.Equal(x, y) }
func semanticSame(a, b any) bool {
	x, e := agentcore.ContentHash(a)
	if e != nil {
		return false
	}
	y, e := agentcore.ContentHash(b)
	return e == nil && x == y
}
func idValue(value, field string) (uint64, error) {
	id, e := strconv.ParseUint(value, 10, 64)
	if e != nil || id == 0 || strconv.FormatUint(id, 10) != value {
		return 0, httpx.Invalid(field, "invalid_format")
	}
	return id, nil
}
func checkTag(got, want string) error {
	if got == "" {
		return httpx.E(428, "PRECONDITION_REQUIRED", "请先加载当前配置")
	}
	if !tagPattern.MatchString(got) {
		return httpx.Invalid("If-Match", "invalid_format")
	}
	if got != want {
		return httpx.E(412, "VERSION_CONFLICT", "配置已变化，请重新加载")
	}
	return nil
}
func (s *Service) tag(kind string, id, revision uint64) string {
	return `"` + s.ETag(fmt.Sprintf("agents/%s/%d/%d", kind, id, revision)) + `"`
}

const legacyChatType = "interactive"

func normalizeAgentType(mode string) string {
	if mode == legacyChatType {
		return "chat"
	}
	return mode
}

func validateQuery(q *Query) error {
	if q.Page == 0 {
		q.Page = 1
	}
	if q.PageSize == 0 {
		q.PageSize = 20
	}
	if q.Page < 1 || q.PageSize < 1 || q.PageSize > 100 || q.Page > 1000000 {
		return httpx.Invalid("page", "invalid_range")
	}
	q.Q = strings.TrimSpace(q.Q)
	if utf8.RuneCountInString(q.Q) > 64 {
		return httpx.Invalid("q", "invalid_length")
	}
	q.Mode = normalizeAgentType(q.Mode)
	if q.Mode != "" && q.Mode != "chat" && q.Mode != "service" {
		return httpx.Invalid("agent_type", "unsupported")
	}
	if q.ScopeKind != "" && q.ScopeKind != "team" && q.ScopeKind != "project" && q.ScopeKind != "platform" {
		return httpx.Invalid("scope_kind", "unsupported")
	}
	return nil
}
func defaultRuntimePolicy() RuntimePolicy {
	return RuntimePolicy{
		MaxSteps: agentcore.Unlimited, MaxModelCalls: agentcore.Unlimited, MaxModelRetries: agentcore.DefaultModelRetries,
		MaxToolCalls: agentcore.Unlimited, MaxChildren: agentcore.Unlimited, MaxParallelChildren: 5, MaxParallelTools: 5,
		RunTimeout: agentcore.Unlimited, QueueTimeout: agentcore.Unlimited, QuestionTimeout: agentcore.Unlimited, ApprovalTimeout: agentcore.Unlimited,
		MaxInputTokens: agentcore.Unlimited, MaxOutputTokens: agentcore.Unlimited,
	}
}
func validatePolicy(p RuntimePolicy) error {
	if field := p.executionPolicy("ask").InvalidLimit(); field != "" {
		return httpx.Invalid("runtime_policy."+field, "invalid_range")
	}
	return nil
}
func normalizeTarget(value string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(value))
	if len(v) == 0 || len(v) > 253 {
		return "", httpx.Invalid("sandbox_policy.network_override", "invalid_target")
	}
	if addr, e := netip.ParseAddr(v); e == nil {
		if addr.Zone() != "" || addr.Is4In6() {
			return "", httpx.Invalid("sandbox_policy.network_override", "invalid_target")
		}
		if addr.IsLoopback() {
			return "", httpx.E(422, "NETWORK_TARGET_UNSUPPORTED", "沙箱本地回环目标不支持网络名单控制")
		}
		return addr.String(), nil
	}
	if prefix, e := netip.ParsePrefix(v); e == nil {
		if prefix.Addr().Is4In6() || prefix.Bits() == 0 {
			return "", httpx.Invalid("sandbox_policy.network_override", "invalid_target")
		}
		prefix = prefix.Masked()
		if prefix.Addr().Is4() && prefix.Bits() >= 8 && netip.MustParsePrefix("127.0.0.0/8").Contains(prefix.Addr()) || prefix == netip.MustParsePrefix("::1/128") {
			return "", httpx.E(422, "NETWORK_TARGET_UNSUPPORTED", "沙箱本地回环目标不支持网络名单控制")
		}
		return prefix.String(), nil
	}
	v = strings.TrimSuffix(v, ".")
	suffix := strings.TrimPrefix(v, "*.")
	parts := strings.Split(suffix, ".")
	if len(parts) < 2 {
		return "", httpx.Invalid("sandbox_policy.network_override", "invalid_target")
	}
	for _, part := range parts {
		if !domainLabel.MatchString(part) {
			return "", httpx.Invalid("sandbox_policy.network_override", "invalid_target")
		}
	}
	// A malformed dotted IP is not a DNS authorization.
	allDigits := true
	for _, c := range suffix {
		if c != '.' && (c < '0' || c > '9') {
			allDigits = false
		}
	}
	if allDigits {
		return "", httpx.Invalid("sandbox_policy.network_override", "invalid_target")
	}
	return v, nil
}
func validateDefinition(v *Definition) error {
	v.Name = strings.TrimSpace(v.Name)
	if v.Name == "" || utf8.RuneCountInString(v.Name) > 100 {
		return httpx.Invalid("name", "invalid_length")
	}
	if utf8.RuneCountInString(v.Description) > 1000 {
		return httpx.Invalid("description", "invalid_length")
	}
	v.Greeting = strings.TrimSpace(v.Greeting)
	if utf8.RuneCountInString(v.Greeting) > 1000 {
		return httpx.Invalid("greeting", "invalid_length")
	}
	if len(v.SystemPrompt) > 128*1024 {
		return httpx.Invalid("system_prompt", "invalid_length")
	}
	if v.Mode != "chat" && v.Mode != "service" {
		return httpx.Invalid("agent_type", "unsupported")
	}
	if v.Mode == "service" && v.Greeting != "" {
		return httpx.Invalid("greeting", "chat_agent_required")
	}
	if v.ScopeKind != "platform" && v.ScopeKind != "team" && v.ScopeKind != "project" {
		return httpx.Invalid("scope_kind", "unsupported")
	}
	if (v.ScopeKind == "platform") != (v.ScopeID == nil) || v.ScopeID != nil && *v.ScopeID == 0 {
		return httpx.Invalid("scope_id", "invalid_scope")
	}
	if v.UsePolicy != "scope" && v.UsePolicy != "allowlist" {
		return httpx.Invalid("use_policy", "unsupported")
	}
	if v.ExecutorKind != "robot" && v.ExecutorKind != "chat_user" {
		return httpx.Invalid("executor_kind", "invalid_identity")
	}
	switch v.CloudComputerMode {
	case cloudPersonal:
		if v.ExecutorKind != "chat_user" {
			return httpx.Invalid("cloud_computer_mode", "chat_user_required")
		}
	case cloudDedicated, cloudSharedPool:
		if v.ExecutorKind != "robot" {
			return httpx.Invalid("cloud_computer_mode", "robot_executor_required")
		}
	default:
		return httpx.Invalid("cloud_computer_mode", "unsupported")
	}
	if v.CloudComputerMode == cloudSharedPool {
		if v.PoolCapacity == nil || *v.PoolCapacity < 1 || *v.PoolCapacity > 100 {
			return httpx.Invalid("pool_capacity", "invalid_range")
		}
	} else if v.PoolCapacity != nil {
		return httpx.Invalid("pool_capacity", "shared_pool_required")
	}
	if e := validatePolicy(v.RuntimePolicy); e != nil {
		return e
	}
	return nil
}
func objectJSON(raw json.RawMessage, field string) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var v map[string]json.RawMessage
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return nil, httpx.Invalid(field, "expected_object")
	}
	return v, nil
}
