package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const statusPath = "/v0/management/plugins/" + pluginID + "/status"

type pluginRuntime struct {
	host    authHost
	mu      sync.Mutex
	active  atomic.Pointer[engine]
	cancel  context.CancelFunc
	done    chan struct{}
	fetcher *httpQuotaFetcher
}

func success(value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		return failure("response_encode_failed")
	}
	out, _ := json.Marshal(pluginabi.Envelope{OK: true, Result: raw})
	return out
}

func failure(code string) []byte {
	raw, _ := json.Marshal(pluginabi.Envelope{Error: &pluginabi.Error{Code: code, Message: code}})
	return raw
}

func (p *pluginRuntime) handle(method string, raw []byte) []byte {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req struct {
			ConfigYAML []byte `json:"config_yaml"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return failure("invalid_lifecycle_request")
			}
		}
		cfg, err := decodeConfig(req.ConfigYAML)
		if err != nil {
			return failure("invalid_configuration")
		}
		if p.host == nil {
			return failure("host_unavailable")
		}
		p.configure(cfg)
		return success(registration())
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		p.stop()
		return success(struct{}{})
	case pluginabi.MethodSchedulerPick:
		var req struct {
			pluginapi.SchedulerPickRequest
			HostCallbackID string `json:"host_callback_id"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return success(pluginapi.SchedulerPickResponse{})
		}
		if e := p.active.Load(); e != nil {
			pick := e.pick(req.SchedulerPickRequest)
			if providerOnly(req.SchedulerPickRequest, "codex") || providerOnly(req.SchedulerPickRequest, claudeProvider) {
				p.logPick(req.HostCallbackID, req.SchedulerPickRequest, pick)
			}
			return success(pick)
		}
		return success(pluginapi.SchedulerPickResponse{})
	case pluginabi.MethodUsageHandle:
		p.logUsage(raw)
		return success(struct{}{})
	case "routing.delivery":
		if e := p.active.Load(); e != nil {
			e.handleDelivery(raw)
		}
		return success(struct{}{})
	case pluginabi.MethodManagementRegister:
		return success(pluginapi.ManagementRegistrationResponse{
			Routes: []pluginapi.ManagementRoute{{Method: http.MethodGet, Path: statusPath}, {Method: http.MethodGet, Path: monitorPath}, {Method: http.MethodGet, Path: historyPath},
				{Method: http.MethodPost, Path: manualPriorityPath},
				{Method: http.MethodGet, Path: resetCreditsPath}, {Method: http.MethodPost, Path: resetCreditsPath}},
			Resources: []pluginapi.ResourceRoute{{Path: resourcePath, Menu: "Quota First Router", Description: "Smart routing, quota health and routing history"}, {Path: resourcePath + ".css"}, {Path: resourcePath + ".js"}},
		})
	case pluginabi.MethodManagementHandle:
		var req pluginapi.ManagementRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return success(pluginapi.ManagementResponse{StatusCode: http.StatusNotFound})
		}
		return success(p.management(req))
	default:
		return failure("unsupported_method")
	}
}

func (p *pluginRuntime) configure(cfg config) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked()
	p.fetcher = newHTTPFetcher()
	e := newEngine(p.host, p.fetcher, cfg)
	if cfg.WarmupEnabled {
		var err error
		e.warmup, err = openWarmupWorker(cfg)
		if err != nil {
			e.warmupError = err.Error() // fixed, non-secret error codes only
		}
	}
	e.claude.fetcher = &httpClaudeFetcher{client: p.fetcher.client, endpoint: claudeUsageURL}
	ctx, cancel := context.WithCancel(context.Background())
	e.resetCtx = ctx
	e.resetProvider = &resetProvider{client: p.fetcher.client, endpoint: codexResetCreditsURL}
	e.resetCPA = openCPAConnection(cfg)
	if e.resetCPA != nil {
		e.openPriority()
		e.claude.openPriority()
		e.loadProfiles()
		e.loadRestrictions()
	}
	p.cancel = cancel
	p.done = make(chan struct{})
	done := p.done
	e.archive.open(e.manual.root, e.now())
	p.active.Store(e)
	var warmupDone <-chan struct{}
	if e.warmup != nil {
		finished := make(chan struct{})
		warmupDone = finished
		go func() {
			defer close(finished)
			defer func() {
				if recover() != nil {
					e.mu.Lock()
					e.warmupError = "worker_failed"
					e.mu.Unlock()
				}
			}()
			e.warmup.run(ctx, e)
		}()
	}
	claudeDone := make(chan struct{})
	go func() {
		defer close(claudeDone)
		e.claude.run(ctx) // recovers its own panics
	}()
	go func() {
		defer close(done)
		defer e.closePriority()
		defer e.claude.closePriority()
		historyDone := make(chan struct{})
		go func() { defer close(historyDone); e.archive.run(ctx, e.now) }()
		defer func() { cancel(); <-historyDone }()
		if e.resetCPA != nil {
			defer e.resetCPA.client.CloseIdleConnections()
		}
		defer func() {
			cancel()
			if warmupDone != nil {
				<-warmupDone
			}
		}()
		defer func() {
			cancel()
			<-claudeDone
		}()
		defer func() {
			if recover() != nil {
				e.markFailed()
			}
		}()
		e.run(ctx)
	}()
}

func (p *pluginRuntime) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked()
}

func (p *pluginRuntime) stopLocked() {
	p.active.Store(nil)
	if p.cancel != nil {
		p.cancel()
		<-p.done
		p.cancel, p.done = nil, nil
	}
	if p.fetcher != nil {
		p.fetcher.client.CloseIdleConnections()
		p.fetcher = nil
	}
}

func registration() any {
	return struct {
		SchemaVersion uint32             `json:"schema_version"`
		Metadata      pluginapi.Metadata `json:"metadata"`
		Capabilities  map[string]bool    `json:"capabilities"`
	}{
		pluginabi.SchemaVersion,
		pluginapi.Metadata{Name: pluginID, Version: buildVersion, Author: "kazimshah39", GitHubRepository: "https://github.com/kazimshah39/quota-first-router",
			ConfigFields: []pluginapi.ConfigField{
				{Name: "routing_strategy", Type: pluginapi.ConfigFieldTypeEnum, Default: smartMode, EnumValues: []string{smartMode, earliestResetMode}, Description: "Codex only. Smart Routing (recommended for shared accounts) considers estimated usage and resets. Earliest Reset uses confirmed reset times without forecasts."},
				// Expert and setup keys are edited in JSON or YAML.
				{Name: "warmup_after_reset", Type: pluginapi.ConfigFieldTypeBoolean, Default: false, Description: "Start idle five-hour Codex windows with a small request. Default model: GPT-6 Luna. Uses a little quota."},
			}},
		map[string]bool{"scheduler": true, "scheduler_across_priorities": true, "management_api": true, "usage_plugin": true},
	}
}
