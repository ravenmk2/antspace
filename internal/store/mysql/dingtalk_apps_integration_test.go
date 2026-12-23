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
	"github.com/ravenmk2/antspace/internal/modules/identity"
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
	ctx, cancel := context.WithTimeout(f.Context, 120*time.Second)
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
		if r.RequestURI == "/report" {
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, "%PDF-1.7")
			return
		}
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
		if strings.Contains(fmt.Sprint(m["msgParam"]), "⏳ Stopping the current task") {
			// An unsuccessful progress notice must not suppress the result.
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"processQueryKey":"receipt"}`)
	}
	mux.HandleFunc("/v1.0/robot/groupMessages/send", deliver)
	mux.HandleFunc("/v1.0/robot/oToMessages/batchSend", deliver)
	transport := dingapps.NewTransport()
	transport.Base = api.URL
	transport.HTTP = cdn.Client()
	downloading, resume := make(chan struct{}), make(chan struct{})
	mux.HandleFunc("/v1.0/robot/messageFiles/download", func(w http.ResponseWriter, r *http.Request) {
		var args map[string]string
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil || r.Header.Get("x-acs-dingtalk-access-token") != "test" {
			t.Error("download credentials")
			w.WriteHeader(400)
			return
		}
		if args["downloadCode"] == "hold" {
			close(downloading)
			select {
			case <-resume:
			case <-ctx.Done():
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if args["downloadCode"] == "expired-code" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"invalidParameter.robotCode.downloadCode"}`)
			return
		}
		if args["downloadCode"] == "report-code" {
			_ = json.NewEncoder(w).Encode(map[string]string{"downloadUrl": cdn.URL + "/report"})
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
	committed := make(chan struct{}, 1)
	cancelled := make(chan agentcore.ID, 4)
	oldCommitted, oldCancel := f.Agents.Committed, f.Agents.CancelRun
	defer func() { f.Agents.Committed, f.Agents.CancelRun = oldCommitted, oldCancel }()
	f.Agents.Committed = func(_ context.Context, receipt agentcore.CommitReceipt) {
		s.AgentCommitted(receipt)
		select {
		case committed <- struct{}{}:
		default:
		}
	}
	f.Agents.CancelRun = func(run agentcore.ID) { cancelled <- run }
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
	sender := "employee"
	chat := "2"
	conversation := "cid-test"
	emit := func(key, body string) {
		t.Helper()
		payload := map[string]any{"msgId": key, "msgtype": "text", "robotCode": "robot", "chatbotCorpId": "corp", "senderCorpId": "corp", "senderStaffId": sender, "conversationId": conversation, "conversationType": chat, "conversationTitle": "测试群", "text": map[string]string{"content": body}}
		payload["senderNick"] = "张三"
		payload["createAt"] = 1708327204136
		if body == "<file>" {
			delete(payload, "text")
			payload["msgtype"] = "file"
			payload["content"] = map[string]string{"downloadCode": "report-code", "fileName": "报告.pdf"}
		}
		if body == "<hold>" {
			payload["msgtype"] = "picture"
			payload["content"] = map[string]string{"downloadCode": "hold"}
		}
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
			if m["openConversationId"] != conversation || m["msgKey"] != "sampleText" || fmt.Sprint(m["msgParam"]) != fmt.Sprintf(`{"content":%q}`, body) {
				t.Fatal("notice", m)
			}
		case <-ctx.Done():
			t.Fatal("no notice", body)
		}
	}
	// Binding is a bot command even before a direct assistant is selected.
	chat = "1"
	member, memberToken := favoriteTestUser(t, f, "ding_bound_member")
	f.Identity.IdentificationHash = func(code string) ([]byte, error) { return cryptox.Digest(code), nil }
	directNotice := func(fragment string) {
		t.Helper()
		select {
		case m := <-sent:
			if fmt.Sprint(m["userIds"]) != "[employee]" || !strings.Contains(fmt.Sprint(m["msgParam"]), fragment) {
				t.Fatalf("unexpected direct notice, wanted %q", fragment)
			}
		case <-ctx.Done():
			t.Fatal("no direct notice", fragment)
		}
	}
	emit("no-direct-agent", "hello")
	directNotice("尚未绑定 助手测试")
	issue := func() string {
		t.Helper()
		c, _, err := f.Identity.RefreshIdentification(ctx, memberToken, "")
		if err != nil {
			t.Fatal(err)
		}
		return c.Code
	}
	expired := issue()
	if _, err := f.Store.db.ExecContext(ctx, "UPDATE user_identification_code SET expires_at=UTC_TIMESTAMP(3)-INTERVAL 1 SECOND WHERE user_id=?", member.ID); err != nil {
		t.Fatal(err)
	}
	emit("expired-code", "/绑定 "+expired)
	directNotice("已过期")
	oldCode, code := issue(), issue()
	emit("stale-code", "/bind "+oldCode)
	directNotice("已过期")
	chat = "2"
	emit("code-in-group", "/绑定 "+code)
	expectNotice("请刷新识别码，再私聊机器人完成绑定。")
	chat = "1"
	emit("invalid-bind", "/bind one two")
	directNotice("请单独发送 /绑定")
	emit("bind-member", "/绑定 "+code)
	emit("bind-member", "/绑定 "+code)
	directNotice("已绑定 助手测试")
	// A second application can see the corporate binding without having a direct assistant.
	peer := dingapps.Write{Name: "Peer bot", Client: "peer-client", Corp: w.Corp, Secret: "peer-secret", Robot: w.Robot, Enabled: true, Mode: w.Mode}
	if _, _, err := s.Admin(ctx, f.AdminToken, scope, 0, 0, &peer, nil); err != nil {
		t.Fatal(err)
	}
	originalSocket := ws
	select {
	case ws = <-sockets:
	case <-ctx.Done():
		t.Fatal("peer stream unavailable")
	}
	defer func(c *websocket.Conn) { _ = c.Close() }(ws)
	emit("peer-status", "/bind")
	directNotice("已绑定 助手测试")
	ws = originalSocket
	emit("used-code", "/bind "+code)
	directNotice("已过期")
	list, _, err := s.MyBindings(ctx, memberToken)
	if err != nil || len(list) != 1 || list[0].Staff != "employee" || list[0].Corp != "corp" {
		t.Fatal("enterprise binding", err)
	}
	var leaked bool
	if err = f.Store.db.GetContext(ctx, &leaked, "SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE msg_id IN ('bind-member','code-in-group') AND (body_text IS NOT NULL OR session_mapping_id IS NOT NULL))"); err != nil || leaked {
		t.Fatal("binding command entered a conversation", err)
	}
	if _, err = s.Unbind(ctx, memberToken, list[0].ID); err != nil {
		t.Fatal(err)
	}
	chat = "2"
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
	if v.Groups[0].ReplyMode != "final_only" || v.Apps[0].ReplyMode != "final_only" {
		t.Fatal("unexpected default reply mode")
	}
	g := v.Groups[0]
	if g.SessionMode != "per_user" {
		t.Fatal("group registration must isolate users by default")
	}
	settings := dingapps.GroupWrite{ReplyMode: new("per_step"), Agent: &agent.ID, Enabled: true, Mode: "workspace_upload", Timeout: new(uint32(120)), Version: g.Version}
	invalid := settings
	invalid.SessionMode = new("unknown")
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &invalid); e == nil {
		t.Fatal("unknown session mode accepted")
	}
	invalid.SessionMode, invalid.Agent, invalid.Enabled = new("shared"), nil, false
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &invalid); e == nil {
		t.Fatal("shared session without a robot accepted")
	}
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); e == nil {
		t.Fatal("stale group write")
	}
	settings.Version++
	emit("register-again", "/登记群")
	expectNotice("本群已登记")
	emit("invalid-register", "/登记群　多余参数")
	expectNotice("请单独发送 /登记群 或 /register。")
	// A direct-chat binding can be added without reconnecting or resetting group routes.
	w.Agent = &agent.ID
	w.Secret = ""
	w.Version = v.Apps[0].Version
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, 0, &w, nil); e != nil {
		t.Fatal(e)
	}
	emit("unauthorized", "private")
	input := func(key string) (uint64, uint64) {
		t.Helper()
		for ctx.Err() == nil {
			var session, input uint64
			e := f.Store.db.QueryRowContext(ctx, "SELECT agent_session_id,agent_input_id FROM dingtalk_app_inbox WHERE msg_id=? AND agent_input_id IS NOT NULL", key).Scan(&session, &input)
			if e == nil {
				return session, input
			}
			select {
			case <-committed:
			case <-ctx.Done():
			}
		}
		t.Fatal("admission timeout", key)
		return 0, 0
	}
	claimMessage := func(key string) agentcore.ExecutionContext {
		t.Helper()
		sid, iid := input(key)
		x, err := f.Agents.ClaimRoot(ctx, agentcore.ClaimRequest{Candidate: agentcore.Candidate{SessionID: agentcore.ID(sid), InputID: agentcore.ID(iid)}, Epoch: "stream-test"})
		if err != nil || !x.Claimed {
			t.Fatal("claim stop target", key, err)
		}
		return x.Execution
	}
	endStopped := func(x agentcore.ExecutionContext) {
		t.Helper()
		select {
		case got := <-cancelled:
			if got != x.Ref.RunID {
				t.Fatal("wrong stop target", got)
			}
		default:
			t.Fatal("missing cancellation")
		}
		r, err := f.Agents.EndRoot(ctx, x.Ref, agentcore.RunEnd{Status: agentcore.Cancelled, Reason: "cancelled"})
		if err != nil {
			t.Fatal(err)
		}
		s.AgentCommitted(r)
	}
	sender = "stop-user"
	emit("no-task", "/stop")
	expectNotice("ℹ️ No active task to stop.")
	emit("target", "start")
	target := claimMessage("target")
	sender = "employee"
	emit("wrong-user", "/停止")
	expectNotice("ℹ️ 当前没有可停止的任务。")
	sender = "stop-user"
	emit("queued", "next")
	_, queued := input("queued")
	emit("stop", "/停止")
	emit("stop", "/停止")
	expectNotice("⏳ 正在停止当前任务……")
	emit("after-stop", "follow up")
	emit("repeat", "/stop")
	expectNotice("⏳ The task is already stopping. Please wait.")
	var ok bool
	if err := f.Store.db.GetContext(ctx, &ok, `SELECT EXISTS(SELECT 1 FROM agent_run r JOIN agent_input a ON a.id=?
	WHERE r.id=? AND r.status='stopping' AND r.stop_actor_kind='dingtalk_app' AND a.status='cancelled'
	AND EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE msg_id='after-stop' AND agent_input_id IS NULL))`, queued, target.Ref.RunID); err != nil || !ok {
		t.Fatal("stop admission", err)
	}
	endStopped(target)
	expectNotice("✅ 已停止当前任务。已取消 1 条待处理消息。")
	sid, _ := input("after-stop")
	if sid != uint64(target.Ref.SessionID) {
		t.Fatal("stop reset the conversation")
	}
	emit("queue-only", "/stop")
	expectNotice("✅ 1 pending message cancelled.")
	emit("slow", "start")
	slow := claimMessage("slow")
	emit("slow-stop", "/stop")
	expectNotice("⏳ Stopping the current task…")
	// Advance the durable deadline, then wake the same subscriber that
	// handles completion. A timeout cannot be reported as a successful stop.
	if _, err := f.Store.db.ExecContext(ctx, "UPDATE agent_run SET stop_deadline_at=UTC_TIMESTAMP(3)-INTERVAL 6 SECOND WHERE id=?", slow.Ref.RunID); err != nil {
		t.Fatal(err)
	}
	s.AgentCommitted(agentcore.CommitReceipt{Ranges: []agentcore.EventRange{{SessionID: slow.Ref.SessionID}}})
	expectNotice("⚠️ Unable to confirm whether the task has stopped.")
	endStopped(slow)
	sender = "employee"
	const question = "/new/config.yaml 有什么作用？\n  请说明  \n"
	emit("question", question)
	emit("question", question)
	session, first := input("question")
	var received string
	if e = f.Store.db.GetContext(ctx, &received, `SELECT JSON_UNQUOTE(JSON_EXTRACT(e.payload,'$.public.input.content[0].text'))
		FROM agent_input i JOIN agent_event e ON e.session_id=i.session_id AND e.seq=i.accepted_seq WHERE i.id=?`, first); e != nil || received != question {
		t.Fatalf("assistant input = %q, want %q (error %v)", received, question, e)
	}
	claim, e := f.Agents.ClaimRoot(ctx, agentcore.ClaimRequest{Candidate: agentcore.Candidate{SessionID: agentcore.ID(session), InputID: agentcore.ID(first)}, Epoch: "stream-test"})
	if e != nil || !claim.Claimed {
		t.Fatal("claim", e, claim)
	}
	prepared, err := f.Agents.PrepareStep(ctx, claim.Execution, 1)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for i, msg := range prepared.Request.Messages {
		if msg.Role == "user" && msg.Content == question && i > 0 {
			prior := prepared.Request.Messages[i-1]
			found = prior.Role == "user" && strings.Contains(prior.Content, `Sender name: "张三"`) && strings.Contains(prior.Content, `Group name: "测试群"`) && strings.Contains(prior.Content, `Channel: "DingTalk"`)
		}
	}
	if !found {
		t.Fatal("missing channel context before unmodified user message")
	}
	progress := runtimePreparedAttempt(t, f, claim.Execution, prepared, modelcore.Message{Role: "assistant", Content: "正在检查", Reasoning: "hidden"})
	s.AgentCommitted(progress.Receipt)
	expectNotice("正在检查")
	// The committed step was delivered before the root ended. A quiet run sleeps until its audit deadline.
	for {
		var sleeping bool
		err := f.Store.db.GetContext(ctx, &sleeping, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox WHERE msg_id='question' AND last_scanned_seq=? AND status='waiting' AND next_check_at>UTC_TIMESTAMP(3)+INTERVAL 4 MINUTE)`, uint64(progress.AssistantSeq))
		if err != nil {
			t.Fatal(err)
		}
		if sleeping {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	settings.ReplyMode = new("final_only")
	if _, _, e = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); e != nil {
		t.Fatal(e)
	}
	settings.Version++
	s.AgentCommitted(progress.Receipt)
	const answer = "### 进展\n\n**已完成**"
	runtimeAttempt(t, f, claim.Execution, 2, modelcore.Message{Role: "assistant", Content: answer, Reasoning: "private reasoning"})
	// Publish the committed receipt exactly as the runtime does after a root ends.
	receipt, err := f.Agents.EndRoot(ctx, claim.Execution.Ref, agentcore.RunEnd{Status: agentcore.Succeeded})
	if err != nil {
		t.Fatal(err)
	}
	hub := agentcore.NewHub("stream-test")
	hub.OnCommit = s.AgentCommitted
	hub.Committed(ctx, receipt)
	select {
	case m := <-sent:
		var param struct{ Title, Text string }
		raw, ok := m["msgParam"].(string)
		if m["openConversationId"] != "cid-test" || m["msgKey"] != "sampleMarkdown" || !ok || json.Unmarshal([]byte(raw), &param) != nil || param.Title == "" || param.Text != answer {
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
	var delivered int
	if err := f.Store.db.GetContext(ctx, &delivered, `SELECT COUNT(*) FROM dingtalk_app_reply r JOIN dingtalk_app_inbox i ON i.id=r.inbox_id WHERE i.msg_id='question' AND r.status='accepted' AND i.reply_mode='per_step'`); err != nil || delivered != 2 {
		t.Fatal("step delivery", delivered, err)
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
	secondCfg := dingapps.GroupWrite{Agent: &other.ID, Enabled: true, SessionMode: new("shared"), Mode: "image_attachment", Timeout: new(uint32(10)), Version: 1}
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
	sender = "colleague"
	emit("second-text", "hello")
	otherSession, _ := input("second-text")
	sender = "employee"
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
	// The same assistant serves both groups. Only the group being edited
	// should change routes, and no previous private session may be resumed.
	setMode := func(mode *string) {
		t.Helper()
		settings.SessionMode = mode
		if _, _, err := s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); err != nil {
			t.Fatal(err)
		}
		settings.Version++
	}
	setMode(new("shared"))
	emit("shared-first", "start")
	shared, _ := input("shared-first")
	if shared == switched || shared == otherSession {
		t.Fatal("shared route reused private or unrelated group history")
	}
	setMode(nil) // A client unaware of session modes edits the same group.
	sender = "colleague"
	emit("shared-next", "continue")
	if resumed, _ := input("shared-next"); resumed != shared {
		t.Fatal("group members did not share the same session")
	}
	if e = f.Store.db.GetContext(ctx, &matched, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox
		WHERE msg_id='shared-next' AND sender_staff_id='colleague' AND JSON_SEARCH(message_context,'one','colleague') IS NOT NULL)`); e != nil || !matched {
		t.Fatal("shared input lost sender identity", e)
	}
	emit("shared-stop", "/stop")
	expectNotice("✅ 2 pending messages cancelled.")
	emit("shared-reset", "/new")
	expectNotice("已开始新会话。")
	sender = "employee"
	emit("shared-after-reset", "new topic")
	reset, _ := input("shared-after-reset")
	if reset == shared {
		t.Fatal("new session did not reset the entire group")
	}
	setMode(new("per_user"))
	emit("private-again", "private")
	private, _ := input("private-again")
	sender = "colleague"
	emit("private-colleague", "private")
	if colleague, _ := input("private-colleague"); private == switched || private == reset || colleague == private || colleague == reset {
		t.Fatal("changing back to private mode must start fresh, isolated sessions")
	}
	sender = "employee"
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

	// A non-image goes to the session directory even in attachment mode.
	emit("direct-file", "<file>")
	for {
		if err := cloud.ProcessPending(ctx, 50); err != nil {
			t.Fatal(err)
		}
		var fileReady bool
		err := f.Store.db.GetContext(ctx, &fileReady, `SELECT EXISTS(
 SELECT 1 FROM dingtalk_app_inbox i JOIN dingtalk_app_inbox_attachment p ON p.inbox_id=i.id
 JOIN agent_input x ON x.id=i.agent_input_id JOIN agent_event e ON e.session_id=x.session_id AND e.seq=x.accepted_seq
 WHERE i.msg_id='direct-file' AND p.status='ready' AND p.download_code_ciphertext IS NULL
 AND p.workspace_operation_id IS NOT NULL AND p.agent_attachment_id IS NULL
 AND e.payload->>'$.public.input.workspace_files[0].filename'='报告.pdf'
 AND e.payload->>'$.input_context[1].value'='direct'
 AND JSON_EXTRACT(e.payload,'$.public.input.input_context') IS NULL)`)
		if err != nil {
			t.Fatal(err)
		}
		if fileReady {
			break
		}
		var failure string
		if err := f.Store.db.GetContext(ctx, &failure, "SELECT COALESCE(error_code,'') FROM dingtalk_app_inbox WHERE msg_id='direct-file'"); err != nil || failure != "" {
			t.Fatal("workspace file", failure, err)
		}
		time.Sleep(50 * time.Millisecond)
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
	directNotice("已开始新会话")
	emit("vision-image", "<image>")
	_, visionInput := input("vision-image")
	if e = f.Store.db.GetContext(ctx, &ready, "SELECT EXISTS(SELECT 1 FROM agent_attachment WHERE bound_input_id=? AND state='bound')", visionInput); e != nil || !ready {
		t.Fatal("image binding", e)
	}

	// Both delivery modes use the same binding, but have separate conversations.
	service, err := f.Agents.CreateDefinition(ctx, f.AdminToken, cryptox.ID(), a.DefinitionCreate{Code: "stream_personal", Name: "Personal", Mode: "service", ExecutorKind: "chat_user", ScopeKind: "platform"})
	if err != nil {
		t.Fatal(err)
	}
	personal := service.Data.(*a.Definition)
	enableChatTestAgent(t, f, personal)
	v, _, err = s.Admin(ctx, f.AdminToken, scope, id, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Version = v.Apps[0].Version
	w.Agent = &personal.ID
	if _, _, err = s.Admin(ctx, f.AdminToken, scope, id, 0, &w, nil); err != nil {
		t.Fatal(err)
	}
	for _, item := range v.Groups {
		if item.ID == g.ID {
			settings.Version = item.Version
		}
	}
	settings.Enabled = true
	settings.Agent = &personal.ID
	invalid = settings
	invalid.SessionMode = new("shared")
	if _, _, err = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &invalid); err == nil {
		t.Fatal("chat user assistant accepted shared sessions")
	}
	if _, _, err = s.Admin(ctx, f.AdminToken, scope, id, g.ID, nil, &settings); err != nil {
		t.Fatal(err)
	}
	emit("direct-needs-bind", "first")
	directNotice("尚未绑定")
	emit("bind-personal", "/bind "+issue())
	directNotice("已绑定")
	emit("personal-direct", "hello")
	personalDirect, _ := input("personal-direct")
	// Hold the worker outside its transaction. The stop must bypass the
	// attachment and coalesce its two notifications once the run ends.
	directTarget := claimMessage("personal-direct")
	emit("held-image", "<hold>")
	select {
	case <-downloading:
	case <-ctx.Done():
		t.Fatal("no attachment download")
	}
	emit("direct-stop", "/stop")
	endStopped(directTarget)
	close(resume)
	directNotice("✅ The current task has stopped. 1 pending message cancelled.")
	if err := f.Store.db.GetContext(ctx, &ok, `SELECT EXISTS(SELECT 1 FROM dingtalk_app_inbox i JOIN dingtalk_app_inbox_attachment a ON a.inbox_id=i.id WHERE i.msg_id='held-image' AND i.status='skipped' AND a.status='skipped' AND a.download_code_ciphertext IS NULL)`); err != nil || !ok {
		t.Fatal("attachment not skipped", err)
	}
	chat = "2"
	conversation = "cid-test"
	emit("personal-group", "hello")
	groupSession, _ := input("personal-group")
	var correct int
	if err = f.Store.db.GetContext(ctx, &correct, "SELECT COUNT(*) FROM agent_session WHERE id IN (?,?) AND executor_kind='chat_user' AND chat_user_id=? AND run_as_user_id=?", personalDirect, groupSession, member.ID, member.ID); err != nil || correct != 2 {
		t.Fatal("incorrect chat principal", err)
	}
	list, _, err = s.MyBindings(ctx, memberToken)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	if _, err = s.Unbind(ctx, memberToken, list[0].ID); err != nil {
		t.Fatal(err)
	}
	err = f.Store.Transact(ctx, func(tx identity.Tx) error {
		repo, e := a.RepositoryFor(tx)
		if e != nil {
			return e
		}
		active, e := repo.ChannelStaffActive(groupSession, member.ID)
		if active {
			t.Fatal("revoked queue can start a personal run")
		}
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	emit("unbound-stop", "/stop")
	expectNotice("⚠️ Send /bind in a direct chat with the bot to link your account first.")
	emit("group-needs-bind", "hello")
	expectNotice("请先私聊同企业的机器人，发送 /绑定 查看绑定方法。")
	chat = "1"
	emit("rebind-personal", "/bind "+issue())
	directNotice("已绑定")
	chat = "2"
	emit("rebound-group", "hello")
	again, _ := input("rebound-group")
	if again == groupSession {
		t.Fatal("rebound employee resumed revoked session")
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
