package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"github.com/ravenmk2/antspace/internal/agentcore"
	a "github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/modules/install"
	m "github.com/ravenmk2/antspace/internal/modules/models"
	"github.com/ravenmk2/antspace/internal/platform/config"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
	"github.com/ravenmk2/antspace/internal/sandboxadapters/opensandbox"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
	"github.com/ravenmk2/antspace/internal/store/mysql"
)

// This opt-in test crosses the production application wiring, model HTTP/SSE,
// Eino, MySQL and real OpenSandbox boundaries. Only model responses are scripted.
// Supply an empty dedicated schema and a secured OpenSandbox workspace image.
func TestAgentApplicationIntegration(t *testing.T) {
	dsn := os.Getenv("ANTSPACE_TEST_APP_MYSQL_DSN")
	endpoint := os.Getenv("ANTSPACE_TEST_OPENSANDBOX_ENDPOINT")
	if dsn == "" || endpoint == "" {
		t.Skip("requires ANTSPACE_TEST_APP_MYSQL_DSN and OpenSandbox integration environment")
	}
	cfg, err := driver.ParseDSN(dsn)
	if err != nil || cfg.Net != "tcp" || !strings.HasPrefix(cfg.DBName, "antspace_test_") {
		t.Fatal("requires a dedicated empty antspace_test_ TCP schema")
	}
	host, port, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		t.Fatal(err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	runtimeConfig := config.Runtime{Database: config.Database{Host: host, Port: portNumber, Name: cfg.DBName, Username: cfg.User, Password: cfg.Passwd, TLSMode: "disabled"}, Sandbox: &config.Sandbox{Type: "opensandbox", Endpoint: endpoint, AccessMode: "server_proxy", APIKey: os.Getenv("ANTSPACE_TEST_OPENSANDBOX_API_KEY"), ConnectTimeout: 10, OperationTimeout: 300}, DataDir: t.TempDir(), Server: config.Server{Listen: "127.0.0.1:8080", PublicURL: "http://127.0.0.1:8080"}}
	runtimeConfig.Install.Password = new("fixture-install")
	installer, err := install.New(ctx, runtimeConfig, mysql.Open)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = installer.Close() })
	_, err = installer.Install(ctx, install.Request{InstallPassword: "fixture-install", Site: install.Site{Name: "Agent integration", Timezone: "Asia/Shanghai"}, Founder: install.Founder{Username: "founder", DisplayName: "Integration", Email: "founder@example.test", Password: "application-integration-password"}})
	if err != nil {
		t.Fatal("install:", err)
	}
	accounts := identity.New(func() (identity.Store, error) { return installer.Backend().(identity.Store), nil })
	login, err := accounts.Login(ctx, "founder", "application-integration-password", "", identity.Metadata{})
	if err != nil {
		t.Fatal(err)
	}
	raw := login.Token
	models := newModelService(installer, accounts)
	app, err := newAgentApplication(runtimeConfig.DataDir, installer, accounts, models, newWebAccessService(installer, accounts))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t.Cleanup(func() { cleanupApplicationSandboxes(t, db, installer, endpoint) })
	t.Cleanup(app.streams.Close)
	var calls atomic.Int32
	var currentTask string
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct{ Role, Content string }
			Stream   bool
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&request) != nil || !request.Stream {
			t.Error("invalid model HTTP request")
			http.Error(w, "invalid request", 400)
			return
		}
		step := calls.Add(1)
		if step > 1 {
			last := request.Messages[len(request.Messages)-1]
			if last.Role != "tool" || strings.Contains(last.Content, "Tool did not produce a confirmed successful result") {
				t.Errorf("step %d did not receive successful tool result: %s", step, last.Content)
			}
		}

		if step == 5 || step == 8 {
			var v struct {
				Execution a.SandboxExecutionMetadata `json:"sandbox_execution"`
			}
			if err := json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Content), &v); err != nil || v.Execution.ExecutionID == 0 || !v.Execution.Background {
				t.Errorf("expected background handoff at step %d: %s", step, request.Messages[len(request.Messages)-1].Content)
			}
			currentTask = strconv.FormatUint(v.Execution.ExecutionID, 10)
		}
		if step == 7 {
			var v struct {
				Execution a.SandboxExecutionMetadata `json:"sandbox_execution"`
			}
			last := request.Messages[len(request.Messages)-1].Content
			if err := json.Unmarshal([]byte(last), &v); err != nil || v.Execution.ExitCode == nil || *v.Execution.ExitCode != 7 || v.Execution.Stderr != "final diagnostic" || v.Execution.Stdout != "from subdirectory" || !strings.HasSuffix(v.Execution.CWD, "/subdir") {
				t.Errorf("waited split result: %s", last)
			}
		}
		if step == 9 || step == 11 {
			var v struct {
				Execution a.SandboxExecutionMetadata `json:"sandbox_execution"`
			}
			last := request.Messages[len(request.Messages)-1].Content
			if err := json.Unmarshal([]byte(last), &v); err != nil {
				t.Error(err)
			} else if step == 9 && (v.Execution.State != "running" || v.Execution.ExitCode != nil) {
				t.Errorf("expected a running task after a short wait: %s", last)
			} else if step == 11 && (v.Execution.State != "completed" || v.Execution.ExitCode == nil || *v.Execution.ExitCode == 0) {
				t.Errorf("expected interrupted command to have exited: %s", last)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		tools := []struct{ name, args string }{
			{"write", `{"file_path":"verification.txt","content":"application-chain-ok"}`},
			{"read", `{"file_path":"verification.txt"}`},
			{"exec", `{"description":"Read verification file","command":"mkdir subdir && cat verification.txt"}`},
			{"exec", `{"description":"Collect output after the default wait","command":"sleep 65; printf 'from subdirectory'; printf 'final diagnostic' >&2; exit 7","workdir":"subdir"}`},
			{"task_list", `{}`},
			{"task_output", fmt.Sprintf(`{"task_id":%q,"wait_ms":30000}`, currentTask)},
			{"exec", `{"description":"Start cancellable command","command":"sleep 60","wait_ms":0}`},
			{"task_output", fmt.Sprintf(`{"task_id":%q,"wait_ms":125}`, currentTask)},
			{"task_kill", fmt.Sprintf(`{"task_id":%q}`, currentTask)},
			{"task_output", fmt.Sprintf(`{"task_id":%q,"wait_ms":10000}`, currentTask)},
			{"save_artifacts", `{"files":[{"path":"verification.txt","description":"Integration result"}]}`},
		}
		if step <= int32(len(tools)) {
			tool := tools[step-1]
			arguments, _ := json.Marshal(tool.args)
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-%d\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", step, tool.name, arguments)
		} else {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"application-chain-ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelServer.Close)
	providerConfig := m.ProviderCreate{Name: "Application fixture", Type: "ollama", Config: &m.Config{BaseURL: modelServer.URL + "/v1"}, Authentication: &m.AuthenticationWrite{Method: "none", Secret: m.SecretWrite{Operation: "clear"}}}
	remoteModel := "application-fixture"
	levels := []string{}
	defaultThinking := ""
	realModel := os.Getenv("ANTSPACE_TEST_DEEPSEEK_API_KEY") != ""
	if realModel {
		providerConfig.Type = "deepseek"
		providerConfig.Config.BaseURL = "https://api.deepseek.com"
		providerConfig.Authentication = &m.AuthenticationWrite{Method: "api_key", Secret: m.SecretWrite{Operation: "replace", Value: new(os.Getenv("ANTSPACE_TEST_DEEPSEEK_API_KEY"))}}
		remoteModel = "deepseek-flash"
		levels = []string{"high"}
		defaultThinking = "high"
	}
	provider, err := models.CreateProvider(ctx, raw, providerConfig)
	if err != nil {
		t.Fatal("model provider:", err)
	}
	definition, err := models.CreateDefinition(ctx, raw, m.DefinitionCreate{ProviderID: strconv.FormatUint(provider.Data.(*m.Provider).ID, 10), RemoteModelID: remoteModel, Name: "Application fixture", Protocol: "chat_completions", Capabilities: m.Capabilities{Text: "supported", Tools: "supported", Image: "unsupported", Thinking: "supported", Streaming: "supported"}, ContextWindow: 131072, MaxOutput: 4096, ThinkingLevels: levels})
	if err != nil {
		t.Fatal("model:", err)
	}
	spec, err := app.Sandboxes.SaveSpec(ctx, raw, "", cryptox.ID(), 0, a.SpecWrite{Name: "Integration", CloudEnvironment: a.CloudEnvironment{Image: os.Getenv("ANTSPACE_TEST_OPENSANDBOX_IMAGE"), CPU: 1000, Memory: 1024, Network: a.NetworkPolicy{DefaultAction: "allow"}}})
	if err != nil {
		t.Fatal(err)
	}
	robot, _, err := accounts.CreateRobot(ctx, raw, identity.RobotCreate{Username: "application_robot", DisplayName: "Application robot"}, identity.Metadata{})
	if err != nil {
		t.Fatal("robot:", err)
	}
	created, err := app.Service.CreateDefinition(ctx, raw, cryptox.ID(), a.DefinitionCreate{Code: "application_agent", Name: "Application agent", Mode: "service", RobotUserID: new(strconv.FormatUint(robot.ID, 10)), ScopeKind: "platform", SandboxSpecID: &spec.Data.(*a.SandboxSpec).ID})
	if err != nil {
		t.Fatal("agent:", err)
	}
	agentID := created.Data.(*a.Definition).ID
	bindings, err := app.Service.GetModelBindings(ctx, raw, agentID)
	if err != nil {
		t.Fatal(err)
	}
	modelID := strconv.FormatUint(definition.Data.(*m.Definition).ID, 10)
	_, err = app.Service.PutModelBindings(ctx, raw, agentID, bindings.Tag, a.ModelBindingsWrite{Items: []a.ModelBindingWrite{{ModelID: modelID, ThinkingOptions: levels, DefaultThinking: defaultThinking, GenerationParameters: json.RawMessage(`{}`)}}, DefaultModelID: modelID, DefaultThinking: defaultThinking})
	if err != nil {
		t.Fatal("model bindings:", err)
	}
	bindings, err = app.Service.GetToolBindings(ctx, raw, agentID)
	if err != nil {
		t.Fatal(err)
	}
	items := []a.ToolBindingWrite{}
	for _, name := range []string{"write", "read", "exec", "task_list", "task_output", "task_kill", "save_artifacts"} {
		items = append(items, a.ToolBindingWrite{ToolKey: name, Policy: "allow", Constraints: json.RawMessage(`{}`)})
	}
	_, err = app.Service.PutToolBindings(ctx, raw, agentID, bindings.Tag, a.ToolBindingsWrite{Items: items})
	if err != nil {
		t.Fatal("tools:", err)
	}
	current, err := app.Service.GetDefinition(ctx, raw, agentID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = app.Service.PatchDefinition(ctx, raw, agentID, current.Tag, a.DefinitionPatch{Enabled: a.Field[bool]{Set: true, Value: true}})
	if err != nil {
		t.Fatal("enable:", err)
	}
	conversation, err := app.Service.CreateSession(ctx, raw, cryptox.ID(), a.SessionCreate{AgentID: strconv.FormatUint(agentID, 10)})
	if err != nil {
		t.Fatal("session:", err)
	}
	session := conversation.Data.(a.SessionDetail)
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- app.Runtime.Run(workerCtx) }()
	maintenanceDone := make(chan struct{})
	go func() {
		defer close(maintenanceDone)
		maintainAgentResources(workerCtx, installer, app, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	t.Cleanup(func() { stop(); <-done; <-maintenanceDone })
	_, err = app.Service.SubmitInput(ctx, raw, session.Configuration.ID, cryptox.ID(), a.InputCreate{Content: []agentcore.TextBlock{{Type: "text", Text: "Perform these steps using the provided tools, in order: 1. write verification.txt with exact content application-chain-ok. 2. read verification.txt and verify it. 3. exec cat verification.txt. 4. save_artifacts verification.txt as a retained artifact. Finally reply application-chain-ok. Do not ask questions or skip tools."}}, ExpectedHash: session.Selection.Hash})
	if err != nil {
		t.Fatal("submit:", err)
	}
	for {
		result, e := app.Service.GetSession(ctx, raw, session.Configuration.ID)
		if e != nil {
			t.Fatal("observe:", e)
		}
		view := result.Data.(a.SessionDetail).ViewState
		if view != nil && view.LatestResult != nil {
			if view.LatestResult.Status != "succeeded" {
				reason := ""
				if view.LatestResult.Reason != nil {
					reason = *view.LatestResult.Reason
				}
				t.Fatalf("run %s: %s", view.LatestResult.Status, reason)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("run timeout:", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !realModel && calls.Load() != 12 {
		t.Fatalf("expected twelve model steps, got %d", calls.Load())
	}
	var artifacts int
	if err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_artifact WHERE content_session_id=?", session.Configuration.ID).Scan(&artifacts); err != nil || artifacts != 1 {
		t.Fatalf("artifact count=%d: %v", artifacts, err)
	}
	var succeeded int
	if err = db.QueryRowContext(ctx, "SELECT COUNT(DISTINCT tool_key) FROM agent_tool_call WHERE session_id=? AND status='succeeded'", session.Configuration.ID).Scan(&succeeded); err != nil || (!realModel && succeeded != 7 || realModel && succeeded < 4) {
		t.Fatalf("successful tools=%d: %v", succeeded, err)
	}
}

func cleanupApplicationSandboxes(t *testing.T, db *sql.DB, installer *install.Service, endpoint string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	key, err := installer.SandboxControlKey()
	if err != nil {
		t.Error(err)
		return
	}
	installation, err := installer.SandboxInstallationID()
	if err != nil {
		t.Error(err)
		return
	}
	provider, err := (opensandbox.Factory{}).Open(ctx, sandboxcore.Connection{Endpoint: endpoint, APIKey: os.Getenv("ANTSPACE_TEST_OPENSANDBOX_API_KEY"), ControlKey: key, AccessMode: "server_proxy"})
	if err != nil {
		t.Error(err)
		return
	}
	rows, err := db.QueryContext(ctx, "SELECT i.backend_generation,i.id,i.creation_token,i.remote_id FROM sandbox_instance i JOIN cloud_computer c ON c.sandbox_instance_id=i.id WHERE i.remote_id IS NOT NULL")
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ref sandboxcore.ResourceRef
		ref.Ownership.InstallationID = installation
		if err = rows.Scan(&ref.BackendGeneration, &ref.Ownership.InstanceID, &ref.Ownership.CreationToken, &ref.RemoteID); err != nil {
			t.Error(err)
			continue
		}
		if ref.RemoteID == "" {
			continue
		}
		if err = provider.Terminate(ctx, ref); err != nil {
			t.Error("sandbox cleanup:", err)
			continue
		}
		observation, e := provider.Inspect(ctx, ref)
		if e != nil || observation.State != "absent" && observation.State != "terminated" {
			t.Error("sandbox cleanup unconfirmed", ref.RemoteID, e)
		}
	}
	if err = rows.Err(); err != nil {
		t.Error(err)
	}
}
