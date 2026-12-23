package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/ravenmk2/antspace/internal/agentadapters/eino"
	"github.com/ravenmk2/antspace/internal/agentadapters/mcp"
	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modeladapters"
	"github.com/ravenmk2/antspace/internal/modelcore"
	"github.com/ravenmk2/antspace/internal/modules/agentresources"
	"github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/dingtalk"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/modules/install"
	"github.com/ravenmk2/antspace/internal/modules/integrations"
	"github.com/ravenmk2/antspace/internal/modules/models"
	webservice "github.com/ravenmk2/antspace/internal/modules/webaccess"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/platform/netguard"
	"github.com/ravenmk2/antspace/internal/platform/workqueue"
	"github.com/ravenmk2/antspace/internal/sandboxadapters/opensandbox"
	"github.com/ravenmk2/antspace/internal/webaccess"
)

type agentApplication struct {
	streams   opensandbox.Factory
	Service   *agents.Service
	Resources *agentresources.Service
	Runtime   *agentcore.Runtime
	Hub       *agentcore.Hub
	Sandboxes *agents.CloudService
}

func newAgentApplication(dataDir string, installer *install.Service, accounts *identity.Service, modelsService *models.Service, webService *webservice.Service) (*agentApplication, error) {
	files, err := agents.NewByteStore(filepath.Join(dataDir, "agents", "files"))
	if err != nil {
		return nil, err
	}
	store := modelsService.Store
	epoch := cryptox.ID()
	hub := agentcore.NewHub(epoch)
	service := &agents.Service{FileCleanup: make(workqueue.Signal, 1), Identity: accounts, Store: store, ETag: installer.AgentETag, Models: modelsService, Files: files, Epoch: epoch}
	resources := &agentresources.Service{
		DebugChanged: make(workqueue.Signal, 1), SkillCleanup: make(workqueue.Signal, 1),
		Identity: accounts, Store: store, Cipher: installer.AgentResourceSecret, ETag: installer.AgentETag, Files: files, Epoch: epoch,
		MCPFactory: func(_ context.Context, config mcp.Config) (agentresources.MCPClient, error) {
			hosts, err := installer.OutboundProtectedHosts()
			if err != nil {
				return nil, err
			}
			return mcp.New(config, hosts)
		}}
	resources.MCPOpen = func(ctx context.Context, config mcp.Config) (agentresources.MCPSession, error) {
		hosts, err := installer.OutboundProtectedHosts()
		if err != nil {
			return nil, err
		}
		client, err := mcp.New(config, hosts)
		if err != nil {
			return nil, err
		}
		return client.Open(ctx)
	}
	streams := opensandbox.NewFactory(filepath.Join(dataDir, "agents", "command-logs"))
	recovery := agents.NewCloudRecovery()
	streams.OnContainerExit = recovery.Notify
	sandboxes := &agents.CloudService{Recovery: recovery, Host: service, CredentialCipher: installer.CredentialSecret, Connection: installer.SandboxConnection, ControlKey: installer.SandboxControlKey, InstallationID: installer.SandboxInstallationID, Epoch: epoch, ReadSavedOutput: streams.ReadSavedOutput, Factory: streams, ProtectedTargets: func() ([]string, error) { return agentSandboxProtectedTargets(installer) }}
	sandboxes.PrepareWorkspace = sandboxes.InitializeComputer
	sandboxes.VerifyEnvironment = sandboxes.VerifyWorkspaceEnvironment
	sandboxes.ExecutionReconciler = sandboxes.ReconcileExecutions
	service.Sandboxes = sandboxes
	gitAPIs := &gitPlatformAPI{sandbox: sandboxes, integrations: &integrations.Service{Store: store, CredentialCipher: installer.CredentialSecret, Cipher: installer.IntegrationSecret}}
	robotAPI := &agentDingTalk{service: &dingtalk.Service{Store: store, Cipher: installer.DingTalkSecret}}
	service.PAPI, err = papi.NewWithOperations(papi.GitOperations{
		List: gitAPIs.list, Init: gitAPIs.initRepo, Ensure: gitAPIs.ensure,
		PostUploads: gitAPIs.postUploads, GetUploads: gitAPIs.getUploads,
		Branches:      gitLabRefOperations(gitAPIs.integrations, integrations.GitLabBranches),
		Tags:          gitLabRefOperations(gitAPIs.integrations, integrations.GitLabTags),
		MergeRequests: gitLabMROperations(gitAPIs.integrations),
		Issues:        gitLabIssueOperations(gitAPIs.integrations),
	}, papi.DingTalkOperations{List: robotAPI.list, Send: robotAPI.send}, publishProjectActivity(store), gitAPIs.integrations.AgentJenkins)
	if err != nil {
		return nil, err
	}
	service.Skills = agents.FrozenSkillSource{Host: service}
	service.ManagementOperation = func(ctx context.Context, raw string, id uint64) (*agents.Result, error) {
		result, err := resources.ResourceOperation(ctx, raw, id)
		if result == nil {
			return nil, err
		}
		return &agents.Result{Data: result.Data, Tag: result.Tag, Location: result.Location, Status: result.Status, Replayed: result.Replayed, Pagination: result.Pagination, Auth: result.Auth}, err
	}
	service.RuntimeModels = agentModelFactory{modelsService}
	service.Tokens = modelcore.RequestTokenCounter{}
	service.Compactor = &agentcore.Compactor{Store: service, Models: service, Tokens: service.Tokens, Hub: hub}
	catalog := &agentToolCatalog{resources: resources, web: webService}
	service.Catalog = agents.ResourceCatalog{Skill: resources.ReadSkillSnapshot, Tools: catalog.list, Tool: catalog.get, ValidateToolConstraints: catalog.validateConstraints, MCPArguments: mcp.ValidateArguments, MCPServer: resources.ValidateMCPServer, MCPIdentity: resources.ReadMCPIdentity, DiscoverMCP: resources.DiscoverMCP, AuthorizeTool: catalog.authorize}
	modelsService.ReferenceCheck = service.ModelReferenceCheck
	runtime := &agentcore.Runtime{Epoch: epoch, Store: service, Recovery: service, Engine: &eino.Engine{}, Hub: hub, Environment: sandboxes, WorkSignal: service.WorkSignal, WorkerDelay: service.WorkerDelay}
	router := &webaccess.Router{Source: webService, ClassifyURL: func(ctx context.Context, raw string, allowed []string) (bool, error) {
		hosts, err := installer.OutboundProtectedHosts()
		if err != nil {
			return false, err
		}
		return (netguard.Policy{AllowedInternalHosts: allowed, ProtectedHosts: hosts}).Classify(ctx, raw)
	}}
	dispatcher := &agentToolDispatcher{service: service, resources: resources, runtime: runtime, web: router}
	runner, err := agentcore.NewToolRunner(service, dispatcher, 32)
	if err != nil {
		return nil, err
	}
	runner.Hub = hub
	runtime.Hooks = func(_ context.Context, execution agentcore.ExecutionContext) (agentcore.EngineHooks, error) {
		return &agentcore.PersistentHooks{WaitChildren: runtime.AwaitChildReports, Execution: execution, Prepare: service.PrepareStep, RepairImages: service.RepairImageFiles, CompactOverflow: service.CompactOverflow, Models: agentModelFactory{modelsService}, Store: service, Tools: runner, Hub: hub, Estimate: estimateAgentRequest}, nil
	}
	service.Committed = hub.Committed
	service.ResumeRoot = runtime.StartRoot
	service.CancelRun = runtime.Cancel
	service.SessionChanged = hub.SessionChanged
	return &agentApplication{streams: streams, Service: service, Resources: resources, Runtime: runtime, Hub: hub, Sandboxes: sandboxes}, nil
}

type agentModelFactory struct{ service *models.Service }

func (f agentModelFactory) Open(ctx context.Context, frozen agentcore.LockedModel) (modelcore.Client, error) {
	var route models.RuntimeRoute
	if json.Unmarshal(frozen.Connection, &route) != nil || route.ProviderID != uint64(frozen.ProviderID) || route.DefinitionID != uint64(frozen.DefinitionID) || route.RemoteModelID != frozen.RemoteModelID || route.Protocol != string(frozen.Protocol) || route.ProviderType != string(frozen.ProviderType) {
		return nil, httpx.E(409, "MODEL_STATE_INVALID", "会话模型配置不完整")
	}
	return f.service.OpenRuntimeClient(ctx, route, func(route models.RuntimeRoute, secret string) (modelcore.Client, error) {
		config := modeladapters.Config{Provider: frozen.ProviderType, Protocol: frozen.Protocol, BaseURL: route.Config.BaseURL, APIKey: secret, ConnectTimeout: time.Duration(route.Config.ConnectTimeout) * time.Second, RequestTimeout: time.Duration(route.Config.RequestTimeout) * time.Second}
		if route.Config.CustomCA != nil {
			config.CustomCAPEM = *route.Config.CustomCA
		}
		return modeladapters.NewClient(config, nil)
	})
}

// Reservations use the same content estimator as context pressure. Actual
// provider usage settles the reservation and is never replaced by estimates.
func estimateAgentRequest(request modelcore.Request) (agentcore.Budget, error) {
	input, err := modelcore.EstimateRequestTokens(request)
	if err != nil {
		return agentcore.Budget{}, err
	}
	var output uint64
	if raw := request.Parameters["max_output_tokens"]; len(raw) > 0 {
		if err = json.Unmarshal(raw, &output); err != nil {
			return agentcore.Budget{}, err
		}
	}
	return agentcore.Budget{ModelCalls: 1, InputTokens: input, OutputTokens: output}, nil
}

func runAgents(ctx context.Context, installer *install.Service, app *agentApplication, logger *slog.Logger) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for installer.Status(ctx).State != install.Ready {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
	app.Runtime.OnError = func(error) {
		if ctx.Err() == nil {
			logger.Error("agent runtime operation failed")
		}
	}
	titleCtx, stopTitles := context.WithCancel(ctx)
	titlesDone := make(chan struct{})
	go func() {
		defer close(titlesDone)
		app.Service.RunSessionTitles(titleCtx, app.Runtime.OnError)
	}()
	defer func() { stopTitles(); <-titlesDone }()
	if err := app.Runtime.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("agent runtime stopped")
	}
}

func maintainAgentResources(ctx context.Context, installer *install.Service, app *agentApplication, logger *slog.Logger) {
	defer app.Resources.CloseMCPDebug()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	recovered := false
	for {
		if ctx.Err() != nil {
			return
		}
		if installer.Status(ctx).State == install.Ready {
			if !recovered {
				err := app.Resources.RecoverSkills(ctx)
				if err == nil {
					recovered = true
				} else if ctx.Err() == nil {
					logger.Error("agent resource recovery failed")
				}
			}
			if recovered {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
	// Slow MCP endpoints cannot delay skill validation, file cleanup or timed
	// interactions. Each queue has one bounded worker, never overlapping itself.
	var workers sync.WaitGroup
	for _, queue := range []struct {
		changed workqueue.Signal
		idle    time.Duration
		scan    func(context.Context) (bool, error)
	}{
		{app.Resources.SkillCleanup, 15 * time.Minute, func(c context.Context) (bool, error) { return app.Resources.CleanupSkills(c, 20) }},
		{app.Service.FileCleanup, 15 * time.Minute, func(c context.Context) (bool, error) { return app.Service.ProcessFileMaintenance(c, 20) }},
	} {
		workers.Go(func() {
			runMaintenanceQueue(ctx, queue.changed, queue.idle, func(c context.Context) bool {
				if installer.Status(c).State != install.Ready {
					return true
				}
				found, err := queue.scan(c)
				if err != nil && c.Err() == nil {
					logger.Error("agent resource maintenance failed", "error", err)
				}
				return found || err != nil
			})
		})
	}
	workers.Go(func() {
		app.Resources.RunSkillValidation(ctx, func(err error) { logger.Error("skill validation failed", "error", err) })
	})
	workers.Go(func() {
		app.Service.RunCompactions(ctx, func(err error) { logger.Error("agent compaction maintenance failed", "error", err) })
	})
	for _, q := range []struct {
		kind    workqueue.Kind
		limit   int
		process func(context.Context, int) error
	}{
		{workqueue.Sandbox, 32, app.Sandboxes.ReconcileResources}, {workqueue.Cloud, 8, app.Sandboxes.ProcessPending},
		{workqueue.Workspace, 8, app.Sandboxes.ProcessWorkspaceOperations}, {workqueue.Files, 8, app.Sandboxes.ProcessFileOperations},
	} {
		workers.Go(func() {
			workqueue.Run(ctx, func() workqueue.Signal { return app.Service.WorkSignal(q.kind) }, func(ctx context.Context) (time.Duration, error) {
				if installer.Status(ctx).State != install.Ready {
					return time.Second, nil
				}
				connection, err := installer.SandboxConnection()
				if err != nil {
					return 0, err
				}
				if connection.MaintenanceState != "normal" {
					return workqueue.IdleInterval, nil
				}
				if err := q.process(workqueue.Processing(ctx, q.kind), q.limit); err != nil {
					return 0, err
				}
				return app.Service.WorkerDelay(ctx, q.kind)
			}, func(err error) { logger.Error("sandbox maintenance failed", "error", err) })
		})
	}
	workers.Go(func() {
		app.Sandboxes.RunCloudRecovery(ctx, func(err error) {
			logger.Error("cloud computer recovery failed", "error", err)
		})
	})
	workers.Go(func() { app.Resources.RunMCPDebugCleanup(ctx) })
	workers.Wait()
}

// A committed change can arrive during discovery. The buffered signal makes the
// next pass immediate; busy batches and failed scans otherwise retry in one second.
func runMaintenanceQueue(ctx context.Context, changed <-chan struct{}, idle time.Duration, scan func(context.Context) bool) {
	for ctx.Err() == nil {
		delay := idle
		if scan(ctx) {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(delay):
		}
	}
}
