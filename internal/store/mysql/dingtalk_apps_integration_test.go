package mysql

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sb "github.com/ravenmk2/antspace/internal/sandboxcore"

	"github.com/gorilla/websocket"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modelcore"
	a "github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/dingapps"
	m "github.com/ravenmk2/antspace/internal/modules/models"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
)

func init() {
	agentIntegrationCases = append(agentIntegrationCases, struct {
		Name string
		Run  func(*testing.T, *agentIntegrationFixture)
	}{"dingtalk_apps", dingAppsRoundTrip})
}
func dingAppsRoundTrip(t *testing.T, f *agentIntegrationFixture) {
	ctx, cancel := context.WithTimeout(f.Context, 80*time.Second)
	defer cancel()
	created, e := f.Agents.CreateDefinition(ctx, f.AdminToken, cryptox.ID(), a.DefinitionCreate{Code: "stream_helper", Name: "Stream helper", Mode: "service", ScopeKind: "platform"})
	if e != nil {
		t.Fatal(e)
	}
	agent := created.Data.(*a.Definition)
	enableChatTestAgent(t, f, agent)
	priorEpoch := f.Agents.Epoch
	f.Agents.Epoch = "dingtalk-test"
	defer func() { f.Agents.Epoch = priorEpoch }()
	remote := &sandboxMemoryProvider{resources: map[string]sb.Observation{}}
	provider := &sessionUploadProvider{artifactMemoryProvider: &artifactMemoryProvider{sandboxMemoryProvider: remote, files: map[string][]byte{}}}
	cloud := &a.CloudService{Host: f.Agents, Epoch: f.Agents.Epoch, Connection: fixtureConnection, InstallationID: func() (string, error) { return f.Installation, nil }, Factory: sessionUploadFactory{provider}, EndpointTargets: func(string) ([]string, error) { return []string{"192.0.2.20"}, nil }, PrepareWorkspace: func(context.Context, *a.SandboxAccess, uint64) error { return nil }, VerifyEnvironment: func(context.Context, *a.SandboxAccess) (a.SandboxCapabilities, []a.DiagnosticCheck, error) {
		return a.SandboxCapabilities{Execution: "supported"}, nil, nil
	}}
	spec, e := cloud.SaveSpec(ctx, f.AdminToken, "", cryptox.ID(), 0, a.SpecWrite{Name: cryptox.ID(), CloudEnvironment: a.CloudEnvironment{Image: "test/runtime:fixed", CPU: 2000, Memory: 4096, Network: a.NetworkPolicy{DefaultAction: "allow"}}})
	if e != nil {
		t.Fatal(e)
	}
	binding, e := cloud.GetBinding(ctx, f.AdminToken, &agent.ID)
	if e != nil {
		t.Fatal(e)
	}
	_, e = cloud.SaveBinding(ctx, f.AdminToken, binding.Tag, cryptox.ID(), &agent.ID, a.BindingWrite{SpecID: a.Field[string]{Set: true, Value: fmt.Sprint(spec.Data.(*a.SandboxSpec).ID)}})
	if e != nil {
		t.Fatal(e)
	}
	const signedTarget = "/media/a%2Fb%2b.file?b=2&Signature=a%2Bb%2f%3D&b=1&part=+"
	var downloads atomic.Int32
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.RequestURI != signedTarget || r.Header.Get("x-acs-dingtalk-access-token") != "" {
			t.Error("signed HTTPS request changed or included API credentials")
		}
		downloads.Add(1)
		if err := png.Encode(w, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
			t.Error(err)
		}
	}))
	defer cdn.Close()
	sockets := make(chan *websocket.Conn, 1)
	sent := make(chan map[string]any, 10)
	mux := http.NewServeMux()
	api := httptest.NewServer(mux)
	defer api.Close()
	mux.HandleFunc("/v1.0/gateway/connections/open", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"endpoint": "ws" + strings.TrimPrefix(api.URL, "http") + "/socket", "ticket": "test"})
	})
	mux.HandleFunc("/socket", func(w http.ResponseWriter, r *http.Request) {
		u := websocket.Upgrader{}
		c, e := u.Upgrade(w, r, nil)
		if e == nil {
			sockets <- c
		}
	})
	mux.HandleFunc("/v1.0/oauth2/accessToken", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"accessToken":"test"}`) })
	deliver := func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		sent <- m
		_, _ = io.WriteString(w, `{"processQueryKey":"receipt"}`)
	}
	mux.HandleFunc("/v1.0/robot/groupMessages/send", deliver)
	mux.HandleFunc("/v1.0/robot/oToMessages/batchSend", deliver)
	transport := dingapps.NewTransport()
	transport.Base = api.URL
	transport.HTTP = cdn.Client()
	mux.HandleFunc("/v1.0/robot/messageFiles/download", func(w http.ResponseWriter, r *http.Request) {
		var args map[string]string
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil || r.Header.Get("x-acs-dingtalk-access-token") != "test" {
			t.Error("download credentials")
			w.WriteHeader(400)
			return
		}
		if args["downloadCode"] == "expired-code" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"invalidParameter.robotCode.downloadCode"}`)
			return
		}
		if args["downloadCode"] != "media-code" {
			t.Error("unexpected download code")
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"downloadUrl": "http" + strings.TrimPrefix(cdn.URL, "https") + signedTarget})
	})
	s := dingapps.Service{Agents: f.Agents, Cloud: cloud, Store: f.Agents.Store, Identity: f.Identity, Cipher: f.Models.Cipher, Transport: transport}
	scope := dingapps.Scope{Kind: "platform"}
	w := dingapps.Write{Name: "Stream test", Client: "client", Corp: "corp", Secret: "secret", Robot: "robot", Enabled: true, Mode: "workspace_upload", Timeout: new(uint32(30))}
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, 0, 0, &w, nil); e != nil {
		t.Fatal(e)
	}
	v, _, e := s.Admin(ctx, f.AdminToken, scope, 0, 0, nil, nil)
	if e != nil || len(v.Apps) != 1 {
		t.Fatal("list", e)
	}
	id := v.Apps[0].ID
	work, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.Work(work, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	defer func() { stop(); <-done }()
	var ws *websocket.Conn
	select {
	case ws = <-sockets:
	case <-ctx.Done():
		t.Fatal("stream unavailable")
	}
	defer func() { _ = ws.Close() }()
	chat := "2"
	conversation := "cid-test"
	emit := func(key, body string) {
		t.Helper()
		payload := map[string]any{"msgId": key, "msgtype": "text", "robotCode": "robot", "chatbotCorpId": "corp", "senderCorpId": "corp", "senderStaffId": "employee", "conversationId": conversation, "conversationType": chat, "conversationTitle": "测试群", "text": map[string]string{"content": body}}
		if body == "<image>" {
			payload["msgtype"] = "picture"
			payload["content"] = map[string]string{"downloadCode": "media-code"}
		}
		if body == "<expired-and-pending>" {
			payload["msgtype"] = "richText"
			payload["content"] = map[string]any{"richText": []map[string]string{{"type": "picture", "downloadCode": "expired-code"}, {"type": "picture", "downloadCode": "media-code"}}}
		}
		msg, _ := json.Marshal(payload)
		if e := ws.WriteJSON(map[string]any{"type": "CALLBACK", "headers": map[string]string{"topic": "/v1.0/im/bot/messages/get", "messageId": key}, "data": string(msg)}); e != nil {
			t.Fatal(e)
		}
		if e := ws.SetReadDeadline(time.Now().Add(5 * time.Second)); e != nil {
			t.Fatal(e)
		}
		var ack struct{ Code int }
		if e := ws.ReadJSON(&ack); e != nil || ack.Code != 200 {
			t.Fatal("ack", ack, e)
		}
	}
	expectNotice := func(body string) {
		t.Helper()
		select {
		case m := <-sent:
			if m["openConversationId"] != conversation || fmt.Sprint(m["msgParam"]) != fmt.Sprintf(`{"content":%q}`, body) {
				t.Fatal("notice", m)
			}
		case <-ctx.Done():
			t.Fatal("no notice", body)
		}
	}
	emit("unauthorized", "<image>")
	expectNotice("本群未绑定助手")
	v, _, e = s.Admin(ctx, f.AdminToken, scope, id, 0, nil, nil)
	if e != nil || len(v.Groups) != 0 || downloads.Load() != 0 {
		t.Fatal("unexpected discovery/download", e)
	}
	emit("register", "/register")
	expectNotice("本群已登记，请联系管理员绑定助手")
	emit("unbound", "/new")
	expectNotice("本群未绑定助手")
	v, _, e = s.Admin(ctx, f.AdminToken, scope, id, 0, nil, nil)
	if e != nil || len(v.Groups) != 1 || v.Groups[0].Enabled || v.Groups[0].Agent != nil {
		t.Fatal("registration", e)
	}
	g := v.Groups[0]
	settings := dingapps.GroupWrite{Agent: &agent.ID, Enabled: true, Mode: "workspace_upload", Timeout: new(uint32(120)), Version: g.Version}
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); e == nil {
		t.Fatal("stale group write")
	}
	settings.Version++
	emit("register-again", "/登记群")
	expectNotice("本群已登记")
	// A direct-chat binding can be added without reconnecting or resetting group routes.
	w.Agent = &agent.ID
	w.Secret = ""
	w.Version = v.Apps[0].Version
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, 0, &w, nil); e != nil {
		t.Fatal(e)
	}
	emit("unauthorized", "private")
	emit("question", "what changed?")
	emit("question", "what changed?")
	input := func(key string) (uint64, uint64) {
		t.Helper()
		for ctx.Err() == nil {
			var session, input uint64
			e := f.Store.db.QueryRowContext(ctx, "SELECT agent_session_id,agent_input_id FROM dingtalk_app_inbox WHERE msg_id=? AND agent_input_id IS NOT NULL", key).Scan(&session, &input)
			if e == nil {
				return session, input
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("admission timeout", key)
		return 0, 0
	}
	session, first := input("question")
	claim, e := f.Agents.ClaimRoot(ctx, agentcore.ClaimRequest{Candidate: agentcore.Candidate{SessionID: agentcore.ID(session), InputID: agentcore.ID(first)}, Epoch: "stream-test"})
	if e != nil || !claim.Claimed {
		t.Fatal("claim", e, claim)
	}
	runtimeAttempt(t, f, claim.Execution, 1, modelcore.Message{Role: "assistant", Content: "final answer", Reasoning: "private reasoning"})
	runtimeEnd(t, f, claim.Execution)
	select {
	case m := <-sent:
		if m["openConversationId"] != "cid-test" || fmt.Sprint(m["msgParam"]) != `{"content":"final answer"}` {
			t.Fatal("reply", m)
		}
	case <-ctx.Done():
		t.Fatal("reply timeout")
	}
	for {
		r, err := f.Store.db.ExecContext(ctx, "UPDATE dingtalk_app_session SET idle_since_at=UTC_TIMESTAMP(3)-INTERVAL 31 MINUTE WHERE agent_session_id=? AND idle_since_at IS NOT NULL", session)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := r.RowsAffected()
		if n == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	emit("follow", "<image>")
	for {
		if err := cloud.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		var received bool
		if err := f.Store.db.GetContext(ctx, &received, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox i JOIN dingtalk_app_inbox_attachment a ON a.inbox_id=i.id WHERE i.msg_id='follow' AND i.agent_input_id IS NOT NULL AND i.agent_id=? AND a.workspace_operation_id IS NOT NULL AND a.agent_attachment_id IS NULL)`, agent.ID); err != nil {
			t.Fatal(err)
		}
		if received {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	next, _ := input("follow")
	if next != session {
		t.Fatal("lost context")
	}
	emit("new", "/新会话 new topic")
	next, _ = input("new")
	if next == session {
		t.Fatal("failed to reset")
	}
	// A second group binds another assistant and expires the same sender's route earlier.
	second, e := f.Agents.CreateDefinition(ctx, f.AdminToken, cryptox.ID(), a.DefinitionCreate{Code: "second_stream_helper", Name: "Second helper", Mode: "service", ScopeKind: "platform"})
	if e != nil {
		t.Fatal(e)
	}
	other := second.Data.(*a.Definition)
	enableChatTestAgent(t, f, other)
	conversation = "cid-second"
	emit("register-second", "/登记群")
	expectNotice("本群已登记，请联系管理员绑定助手")
	v, _, e = s.Admin(ctx, f.AdminToken, scope, id, 0, nil, nil)
	if e != nil || len(v.Groups) != 2 {
		t.Fatal(e)
	}
	var gid uint64
	for _, group := range v.Groups {
		if group.Conversation == conversation {
			gid = group.ID
		}
	}
	secondCfg := dingapps.GroupWrite{Agent: &other.ID, Enabled: true, Mode: "image_attachment", Timeout: new(uint32(10)), Version: 1}
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, gid, nil, &secondCfg); e != nil {
		t.Fatal(e)
	}
	emit("exchange-failed", "<expired-and-pending>")
	expectNotice("图片导入失败，请重新发送。")
	var partStates []string
	if e = f.Store.db.SelectContext(ctx, &partStates, `SELECT CONCAT(i.error_code,':',a.status,':',COALESCE(a.error_code,'')) FROM dingtalk_app_inbox_attachment a JOIN dingtalk_app_inbox i ON i.id=a.inbox_id WHERE i.msg_id='exchange-failed' AND a.download_code_ciphertext IS NULL AND i.agent_input_id IS NULL ORDER BY a.ordinal`); e != nil || len(partStates) != 2 || partStates[0] != "IMAGE_LINK_EXCHANGE_FAILED:failed:IMAGE_LINK_EXCHANGE_FAILED" || partStates[1] != "IMAGE_LINK_EXCHANGE_FAILED:skipped:" {
		t.Fatal("image diagnostics", partStates, e)
	}
	emit("second-image", "<image>")
	expectNotice("当前助手的模型不支持图片。")
	for {
		r, err := f.Store.db.ExecContext(ctx, "UPDATE dingtalk_app_session SET idle_since_at=UTC_TIMESTAMP(3)-INTERVAL 31 MINUTE WHERE app_id=? AND conversation_id=? AND idle_since_at IS NOT NULL", id, conversation)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := r.RowsAffected()
		if n == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	emit("second-text", "hello")
	otherSession, _ := input("second-text")
	var matched bool
	if e = f.Store.db.GetContext(ctx, &matched, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox i JOIN agent_session s ON s.id=i.agent_session_id WHERE i.msg_id='second-text' AND i.session_generation=2 AND s.agent_id=? AND i.image_input_mode='image_attachment')`, other.ID); e != nil || !matched || otherSession == next {
		t.Fatal("second group route", e)
	}
	settings.Agent = &other.ID
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); e != nil {
		t.Fatal(e)
	}
	settings.Version++
	conversation = "cid-test"
	emit("switched", "hello")
	switched, _ := input("switched")
	if switched == next || switched == otherSession {
		t.Fatal("rebound group reused another route")
	}
	for {
		if e = f.Store.db.GetContext(ctx, &matched, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE msg_id='new' AND status='skipped')`); e != nil {
			t.Fatal(e)
		}
		if matched {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	settings.Enabled = false
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); e != nil {
		t.Fatal(e)
	}
	conversation = "cid-test"
	emit("after-revoke", "private")
	if e = f.Store.db.GetContext(ctx, &matched, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE msg_id='after-revoke' AND status='ignored' AND body_text IS NULL AND session_mapping_id IS NULL)`); e != nil || !matched {
		t.Fatal("disabled group", e)
	}
	chat = "1"
	emit("direct-reset", "/new")
	select {
	case m := <-sent:
		if fmt.Sprint(m["userIds"]) != "[employee]" || m["openConversationId"] != nil {
			t.Fatal("direct recipient", m)
		}
	case <-ctx.Done():
		t.Fatal("no direct reset acknowledgment")
	}
	// Finish the notice, then simulate 31 idle minutes without sleeping.
	for {
		result, err := f.Store.db.ExecContext(ctx, "UPDATE dingtalk_app_session SET idle_since_at=UTC_TIMESTAMP(3)-INTERVAL 31 MINUTE WHERE app_id=? AND chat_type='direct' AND idle_since_at IS NOT NULL", id)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := result.RowsAffected()
		if n == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	emit("workspace-image", "<image>")
	for {
		var ready bool
		if e = f.Store.db.GetContext(ctx, &ready, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE msg_id='workspace-image' AND agent_input_id IS NOT NULL AND session_generation=2)"); e != nil {
			t.Fatal(e)
		}
		if ready {
			break
		}
		var code string
		if e = f.Store.db.GetContext(ctx, &code, "SELECT COALESCE(error_code,'') FROM dingtalk_app_inbox WHERE msg_id='workspace-image'"); e != nil || code != "" {
			t.Fatal("workspace image", code, e)
		}
		if e = cloud.ProcessPending(ctx, 50); e != nil {
			t.Fatal(e)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var ready bool
	if e = f.Store.db.GetContext(ctx, &ready, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox_attachment WHERE workspace_operation_id IS NOT NULL AND agent_attachment_id IS NULL AND status='ready' AND download_code_ciphertext IS NULL)"); e != nil || !ready {
		t.Fatal("workspace reference", e)
	}
	v, _, e = s.Admin(ctx, f.AdminToken, scope, id, 0, nil, nil)
	if e != nil {
		t.Fatal(e)
	}
	w.Version = v.Apps[0].Version
	w.Secret = ""
	w.Mode = "image_attachment"
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, 0, &w, nil); e != nil {
		t.Fatal(e)
	}
	emit("attachment", "<image>")
	select {
	case m := <-sent:
		if !strings.Contains(fmt.Sprint(m["msgParam"]), "不支持图片") {
			t.Fatal("expected model capability feedback", m)
		}
	case <-ctx.Done():
		t.Fatal("image feedback timeout")
	}
	if e = f.Store.db.GetContext(ctx, &ready, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox_attachment WHERE agent_attachment_id IS NOT NULL AND workspace_operation_id IS NULL AND status='ready' AND download_code_ciphertext IS NULL)"); e != nil || !ready || downloads.Load() != 4 {
		t.Fatal("image attachment", downloads.Load(), e)
	}

	var providerID, previousID string
	if e = f.Store.db.QueryRowContext(ctx, "SELECT provider_id,id FROM model_definition WHERE model_id='agent-test' LIMIT 1").Scan(&providerID, &previousID); e != nil {
		t.Fatal(e)
	}
	model, e := f.Models.CreateDefinition(ctx, f.AdminToken, m.DefinitionCreate{ProviderID: providerID, RemoteModelID: "stream-vision", Name: "Stream vision", Protocol: "chat_completions", Capabilities: m.Capabilities{Text: "supported", Tools: "supported", Image: "supported", Thinking: "unsupported", Streaming: "supported"}, ContextWindow: 32768, MaxOutput: 4096})
	if e != nil {
		t.Fatal(e)
	}
	visionID := fmt.Sprint(model.Data.(*m.Definition).ID)
	bindings, e := f.Agents.GetModelBindings(ctx, f.AdminToken, agent.ID)
	if e != nil {
		t.Fatal(e)
	}
	_, e = f.Agents.PutModelBindings(ctx, f.AdminToken, agent.ID, bindings.Tag, a.ModelBindingsWrite{Items: []a.ModelBindingWrite{{ModelID: previousID, GenerationParameters: json.RawMessage(`{}`)}, {ModelID: visionID, GenerationParameters: json.RawMessage(`{}`)}}, DefaultModelID: visionID})
	if e != nil {
		t.Fatal(e)
	}
	emit("vision-reset", "/new")
	emit("vision-image", "<image>")
	_, visionInput := input("vision-image")
	if e = f.Store.db.GetContext(ctx, &ready, "SELECT EXISTS(SELECT 1 FROM agent_attachment WHERE bound_input_id=? AND state='bound')", visionInput); e != nil || !ready {
		t.Fatal("image binding", e)
	}

}

func verifyDingAppScopes(t *testing.T, admin, visitor *apiClient, adminID string) {
	t.Helper()
	project := testData(admin.call(t, "POST", "/projects", map[string]any{"code": "dingtalk-scope", "name": "应用测试", "admin_user_ids": []string{adminID}}, 201, nil))["id"].(string)
	const platform = "/admin/dingtalk/apps"
	base := "/projects/" + project + "/dingtalk/apps"
	visitor.call(t, "GET", base, nil, 403, nil)
	visitor.call(t, "GET", platform, nil, 403, nil)
	admin.call(t, "POST", base, map[string]any{"name": "草稿", "corp_id": "corp", "client_id": "draft-app", "client_secret": "test-secret", "image_input_mode": "workspace_upload", "followup_timeout_minutes": 30}, 200, nil)
	apps := testData(admin.call(t, "GET", base, nil, 200, nil))["apps"].([]any)
	if len(apps) != 1 {
		t.Fatal("project apps", len(apps))
	}
	draft := apps[0].(map[string]any)
	if draft["has_secret"] != true || draft["client_secret"] != nil || draft["enabled"] != false {
		t.Fatal("draft credential state")
	}
	admin.call(t, "GET", platform+"/"+draft["id"].(string), nil, 404, nil)
	if len(testData(admin.call(t, "GET", platform, nil, 200, nil))["apps"].([]any)) != 0 {
		t.Fatal("cross-scope list")
	}
}
