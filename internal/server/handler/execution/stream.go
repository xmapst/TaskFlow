package execution

import (
	"errors"
	"log/slog"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/config"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/pkg/tunny"
)

// streamTarget names the task and step a call addresses. Offset only applies to
// step.log: it is the last line the caller has read (-1 starts from the top).
type streamTarget struct {
	Task   string `json:"task"`
	Step   string `json:"step"`
	Offset *int64 `json:"offset,omitempty"`
}

// callCreateTask submits a task definition sent over the WebSocket. The
// definition travels as text so the client can send YAML or JSON without
// encoding it twice.
func (h *Handler) callCreateTask(ctx *wsrpc.Context) (any, error) {
	var req struct {
		Format  string `json:"format"`
		Content string `json:"content"`
	}
	if err := ctx.Bind(&req); err != nil {
		return nil, err
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "yaml"
	}
	task := new(iproto.STaskReq)
	if err := decodeTask("application/"+format, strings.NewReader(req.Content), task); err != nil {
		return nil, wsrpc.InvalidParamsError(err)
	}
	name, err := h.createTask(ctx, task, config.App.ExecTimeout)
	if err != nil {
		if errors.Is(err, tunny.ErrPoolBusy) {
			return nil, &wsrpc.CodeError{Code: wsrpc.ServerBusy, Msg: tunny.ErrPoolBusy.Error()}
		}
		return nil, err
	}
	return &iproto.STaskCreateRes{Name: name, Count: int64(len(task.Step))}, nil
}

// callManageTask sends a control action to a task over the WebSocket. Duration
// only matters for pause: it is a Go duration after which the task resumes by
// itself, and -1 means it waits for a manual resume.
func (h *Handler) callManageTask(ctx *wsrpc.Context) (any, error) {
	var req struct {
		Task     string `json:"task"`
		Action   string `json:"action"`
		Duration string `json:"duration"`
	}
	if err := ctx.Bind(&req); err != nil {
		return nil, err
	}
	if req.Task == "" {
		return nil, wsrpc.InvalidParamsError(errors.New("task is required"))
	}
	if req.Duration == "" {
		req.Duration = "-1"
	}
	if err := h.manageTask(ctx, req.Task, req.Action, req.Duration); err != nil {
		slog.Error("operation failed", slog.Any("error", err))
		return nil, err
	}
	return nil, nil
}

// callManageStep sends a control action to one step of a running task. Like
// callManageTask, duration only matters for pause.
func (h *Handler) callManageStep(ctx *wsrpc.Context) (any, error) {
	var req struct {
		Task     string `json:"task"`
		Step     string `json:"step"`
		Action   string `json:"action"`
		Duration string `json:"duration"`
	}
	if err := ctx.Bind(&req); err != nil {
		return nil, err
	}
	if req.Task == "" {
		return nil, wsrpc.InvalidParamsError(errors.New("task is required"))
	}
	if req.Step == "" {
		return nil, wsrpc.InvalidParamsError(errors.New("step is required"))
	}
	if req.Duration == "" {
		req.Duration = "-1"
	}
	if err := h.manageStep(ctx, req.Task, req.Step, req.Action, req.Duration); err != nil {
		slog.Error("operation failed", slog.Any("error", err))
		return nil, err
	}
	return nil, nil
}

// callDeleteTask removes a task and its records over the WebSocket.
func (h *Handler) callDeleteTask(ctx *wsrpc.Context) (any, error) {
	req, err := h.rpcTarget(ctx, false)
	if err != nil {
		return nil, err
	}
	if err := h.deleteTask(req.Task); err != nil {
		if errors.Is(err, storage.ErrTaskActive) || errors.Is(err, storage.ErrTaskNotFound) {
			return nil, wsrpc.UserError(err)
		}
		slog.Error("operation failed", slog.Any("error", err))
		return nil, err
	}
	return nil, nil
}

// callDumpTask returns the task definition as YAML for resubmission.
func (h *Handler) callDumpTask(ctx *wsrpc.Context) (any, error) {
	req, err := h.rpcTarget(ctx, false)
	if err != nil {
		return nil, err
	}
	task, err := h.dumpTask(req.Task)
	if err != nil {
		return nil, err
	}
	data, err := yaml.Marshal(task)
	if err != nil {
		return nil, err
	}
	return string(data), nil
}
