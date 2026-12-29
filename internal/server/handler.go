package server

import (
	"fmt"
	"net/http"
	_ "net/http/pprof"
	"runtime"

	"github.com/coder/websocket"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/httpx"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/config"
	"github.com/xmapst/taskflow/internal/server/handler/callback"
	"github.com/xmapst/taskflow/internal/server/handler/event"
	"github.com/xmapst/taskflow/internal/server/handler/execution"
	"github.com/xmapst/taskflow/internal/server/handler/system"
	"github.com/xmapst/taskflow/internal/server/handler/terminal"
	"github.com/xmapst/taskflow/internal/server/handler/workspace"
	"github.com/xmapst/taskflow/internal/server/middleware"
	"github.com/xmapst/taskflow/internal/server/rpc"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/pkg/utility"
)

// newHandler registers HTTP routes.
// @title			TaskFlow API
// @version			1.0
// @Description		An `API` for cross-platform custom orchestration of execution steps
// @Description		without any third-party dependencies. Based on `DAG`, it implements the scheduling
// @Description		function of sequential execution of dependent steps and concurrent execution of
// @Description		non-dependent steps. <br /><br /> It provides `API` remote operation mode, batch
// @Description		execution of `Shell` , `Powershell` , `Python` and other commands, and easily
// @Description		completes common management tasks such as running automated operation and maintenance
// @Description		scripts, polling processes, installing or uninstalling software, updating applications,
// @Description		and installing patches.
// @contact.name	TaskFlow
// @contact.url		https://github.com/xmapst/taskflow/issues
// @license.name	GPL-3.0
// @license.url		https://github.com/xmapst/taskflow/blob/main/LICENSE
func (p *Server) newHandler() (http.Handler, error) {
	allow, err := middleware.NewIPAllowlist(config.App.AllowIPs, config.App.TrustedProxies)
	if err != nil {
		return nil, err
	}
	auth, err := middleware.NewAPIAuth(p.ctx, config.App.Token, allow)
	if err != nil {
		return nil, err
	}
	terminals, err := terminal.NewHandler(config.App.ReplayDir(), config.App.AuditURL, config.App.AuditTimeout)
	if err != nil {
		return nil, err
	}
	r := &routes{
		mux:        http.NewServeMux(),
		events:     &event.Handler{},
		systems:    &system.Handler{},
		tasks:      execution.NewHandler(storage.Default()),
		workspaces: &workspace.Handler{WorkspaceDir: config.App.WorkspaceDir()},
		terminals:  terminals,
	}
	mounts := []func(*routes) error{
		p.mountFiles,
		p.mountRPC,
		p.mountSystem,
		p.mountCallbacks,
		p.mountTasks,
		p.mountWorkspace,
		p.mountTerminal,
	}
	for _, mount := range mounts {
		if err := mount(r); err != nil {
			return nil, err
		}
	}
	mux := http.NewServeMux()
	if err := p.mountFrontend(mux); err != nil {
		return nil, err
	}
	p.mountProbes(mux)
	mux.Handle("/debug/pprof/", auth.Require(http.DefaultServeMux))
	mux.Handle("/api/v1/", auth.Require(r.mux))
	mux.HandleFunc("GET /api/v1/session", auth.SessionStatus)
	if auth != nil {
		mux.HandleFunc("POST /api/v1/session", auth.Login)
		mux.Handle("DELETE /api/v1/session", auth.Require(http.HandlerFunc(auth.Logout)))
	}
	allow.Log()
	return middleware.Wrap(mux, allow), nil
}

// routes is what the API mount functions share: the single mux each API route lands
// on, plus the handler instances those routes delegate to. Mounting one route
// group in several places must not construct a second handler, so they are
// built once here.
type routes struct {
	mux        *http.ServeMux
	events     *event.Handler
	systems    *system.Handler
	tasks      *execution.Handler
	workspaces *workspace.Handler
	terminals  *terminal.Handler
}

// mountFrontend serves the embedded web UI. HashRouter handles page paths in
// the browser; the fragment never reaches Go.
func (p *Server) mountFrontend(mux *http.ServeMux) error {
	ui, err := newFrontend()
	if err != nil {
		return err
	}
	mux.Handle("GET /{$}", ui)
	mux.Handle("GET /assets/", ui)
	return nil
}

// mountProbes registers service metadata and health probes.
func (p *Server) mountProbes(mux *http.ServeMux) {
	mux.HandleFunc("GET /version", p.version)
	mux.HandleFunc("GET /healthyz", p.healthyz)
	mux.HandleFunc("GET /heartbeat", p.heartbeat)
}

// mountFiles registers the tusd upload endpoints.
func (p *Server) mountFiles(r *routes) error {
	if err := p.newTusSvr("/api/v1/files/"); err != nil {
		return err
	}
	r.mux.Handle("/api/v1/files", http.StripPrefix("/api/v1/files", p.tusd))
	r.mux.Handle("/api/v1/files/", http.StripPrefix("/api/v1/files/", p.tusd))
	return nil
}

// mountRPC registers the unified JSON-RPC WebSocket. The server never pushes
// task, step or log data: those are plain calls, and the step log is read
// incrementally through an offset. Only the event and system feeds are
// subscriptions. Terminals are not part of it; see mountTerminal.
func (p *Server) mountRPC(r *routes) error {
	router := wsrpc.NewRouter()
	if err := rpc.Register(router, r.events, r.systems, r.tasks, r.workspaces); err != nil {
		return err
	}
	p.rpc = wsrpc.NewServer(router)
	p.rpc.AcceptOptions = &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		Subprotocols:       []string{httpx.BrowserSessionProtocol},
	}
	r.mux.Handle("GET /api/v1/ws", p.rpc)
	return nil
}

func (p *Server) mountSystem(r *routes) error {
	r.mux.HandleFunc("GET /api/v1/system", r.systems.GetSystemConfig)
	return nil
}

func (p *Server) mountTasks(r *routes) error {
	r.mux.HandleFunc("GET /api/v1/task", r.tasks.ListTasks)
	r.mux.HandleFunc("POST /api/v1/task", r.tasks.CreateTask)
	r.mux.HandleFunc("GET /api/v1/task/{task}", r.tasks.GetTask)
	r.mux.HandleFunc("PUT /api/v1/task/{task}", r.tasks.ManageTask)
	r.mux.HandleFunc("DELETE /api/v1/task/{task}", r.tasks.DeleteTask)
	r.mux.HandleFunc("GET /api/v1/task/{task}/dump", r.tasks.DumpTask)

	r.mux.HandleFunc("GET /api/v1/task/{task}/step", r.tasks.ListSteps)
	r.mux.HandleFunc("GET /api/v1/task/{task}/step/{step}", r.tasks.GetStep)
	r.mux.HandleFunc("PUT /api/v1/task/{task}/step/{step}", r.tasks.ManageStep)
	r.mux.HandleFunc("GET /api/v1/task/{task}/step/{step}/log", r.tasks.GetStepLog)
	return nil
}

func (p *Server) mountWorkspace(r *routes) error {
	r.mux.HandleFunc("GET /api/v1/task/{task}/workspace", r.workspaces.GetWorkspace)
	r.mux.HandleFunc("DELETE /api/v1/task/{task}/workspace", r.workspaces.DeleteWorkspace)
	return nil
}

// mountTerminal registers the interactive shell WebSocket (raw PTY frames), the
// terminal HTTP surface and indexes the recordings. The session list and the
// recording index are one-shot JSON; watch and replay are NDJSON line streams.
func (p *Server) mountTerminal(r *routes) error {
	if err := r.terminals.ImportReplays(); err != nil {
		return fmt.Errorf("import terminal recordings: %w", err)
	}
	r.mux.HandleFunc("GET /api/v1/terminal", r.terminals.OpenTerminal)
	r.mux.HandleFunc("GET /api/v1/terminal/sessions", r.terminals.ListWebShellSessions)
	r.mux.HandleFunc("DELETE /api/v1/terminal/sessions/{id}", r.terminals.DisconnectWebShell)
	r.mux.HandleFunc("GET /api/v1/terminal/sessions/{id}/watch", r.terminals.WatchWebShell)
	r.mux.HandleFunc("GET /api/v1/terminal/replays", r.terminals.ListTerminalReplays)
	r.mux.HandleFunc("GET /api/v1/terminal/replays/{id}", r.terminals.GetTerminalReplay)
	return nil
}

// healthyz 返回服务运行状态和连接信息。
// @Summary		健康
// @Description 用于检测服务是否正常
// @Tags		默认
// @Produce		application/json,application/yaml
// @Success		200 {object} api.Response[iproto.SHealthyz]
// @Router		/healthyz [get]
func (p *Server) healthyz(w http.ResponseWriter, r *http.Request) {
	httpx.Send(w, r, api.WithData(&iproto.SHealthyz{
		Server: r.Host,
		Client: r.RemoteAddr,
		State:  "Running",
	}))
}

// heartbeat 返回无响应体的 HTTP 200 心跳。
// @Summary		心跳
// @Description	用于判断服务是否正常
// @Tags		默认
// @Success		200 "服务可用，无响应体"
// @Router		/heartbeat [get]
// @Router		/heartbeat [head]
func (p *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// version 返回当前程序版本和构建信息。
// @Summary		版本
// @Description	获取版本信息
// @Tags		默认
// @Produce		application/json,application/yaml
// @Success		200 {object} api.Response[iproto.SVersion]
// @Router		/version [get]
func (p *Server) version(w http.ResponseWriter, r *http.Request) {
	httpx.Send(w, r, api.WithData(&iproto.SVersion{
		Version:   utility.Version,
		BuildTime: utility.BuildTime,
		Git: &iproto.SVersionGit{
			URL:    utility.GitUrl,
			Branch: utility.GitBranch,
			Commit: utility.GitCommit,
		},
		Go: &iproto.SVersionGO{
			Version: runtime.Version(),
			OS:      runtime.GOOS,
			Arch:    runtime.GOARCH,
		},
		User: &iproto.SVersionUser{
			Name:  utility.UserName,
			Email: utility.UserEmail,
		},
	}))
}

// mountCallbacks registers the common callback endpoint and its built-in
// callback types. Both verbs are accepted because callback producers may use
// either method.
func (p *Server) mountCallbacks(r *routes) error {
	handler := callback.Handler{iproto.CallbackKindApproval: callback.Approval}
	r.mux.Handle("POST /api/v1/callback", handler)
	r.mux.Handle("PUT /api/v1/callback", handler)
	return nil
}
