package execution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/chanrpc"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

// Handler implements task and step operations.
type Handler struct {
	store  *storage.Store
	submit func(context.Context, any) error
}

func NewHandler(store *storage.Store) *Handler {
	return &Handler{store: store, submit: chanrpc.Submit}
}

func (h *Handler) RegisterRPC(router *wsrpc.Router) error {
	for _, route := range []struct {
		method  string
		handler wsrpc.Handler
	}{
		{api.RPCMethodTaskList, h.rpcListTasks},
		{api.RPCMethodTaskGet, h.rpcGetTask},
		{api.RPCMethodTaskCreate, h.callCreateTask},
		{api.RPCMethodTaskManage, h.callManageTask},
		{api.RPCMethodTaskDelete, h.callDeleteTask},
		{api.RPCMethodTaskDump, h.callDumpTask},
		{api.RPCMethodStepList, h.rpcListSteps},
		{api.RPCMethodStepGet, h.rpcGetStep},
		{api.RPCMethodStepManage, h.callManageStep},
		{api.RPCMethodStepLog, h.rpcStepLog},
	} {
		if err := router.Handle(route.method, route.handler); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) rpcListTasks(ctx *wsrpc.Context) (any, error) {
	req := iproto.SPageReq{Page: 1, Size: 15}
	if err := ctx.Bind(&req); err != nil {
		return nil, err
	}
	return h.listTasks(ctx, &req)
}

func (h *Handler) rpcGetTask(ctx *wsrpc.Context) (any, error) {
	target, err := h.rpcTarget(ctx, false)
	if err != nil {
		return nil, err
	}
	return api.NewResult(h.queryTask(ctx, target.Task)), nil
}

func (h *Handler) rpcListSteps(ctx *wsrpc.Context) (any, error) {
	target, err := h.rpcTarget(ctx, false)
	if err != nil {
		return nil, err
	}
	code, list, err := h.querySteps(ctx, target.Task)
	if list == nil {
		return api.NewResult[any](code, nil, err), nil
	}
	return api.NewResult(code, list, err), nil
}

func (h *Handler) rpcGetStep(ctx *wsrpc.Context) (any, error) {
	target, err := h.rpcTarget(ctx, true)
	if err != nil {
		return nil, err
	}
	return api.NewResult(h.queryStep(ctx, target.Task, target.Step)), nil
}

func (h *Handler) rpcStepLog(ctx *wsrpc.Context) (any, error) {
	target, err := h.rpcTarget(ctx, true)
	if err != nil {
		return nil, err
	}
	if target.Offset != nil && *target.Offset < -1 {
		return nil, wsrpc.InvalidParamsError(errors.New("offset must not be less than -1"))
	}
	return h.readStepLog(ctx, target.Task, target.Step, target.Offset)
}

func (h *Handler) rpcTarget(ctx *wsrpc.Context, requireStep bool) (streamTarget, error) {
	var target streamTarget
	if err := ctx.Bind(&target); err != nil {
		return target, err
	}
	if target.Task == "" {
		return target, wsrpc.InvalidParamsError(errors.New("task is required"))
	}
	if requireStep && target.Step == "" {
		return target, wsrpc.InvalidParamsError(errors.New("step is required"))
	}
	return target, nil
}

func (h *Handler) convertState(state models.State) api.Code {
	switch state {
	case models.StateStopped:
		return api.CodeSuccess
	case models.StateRunning:
		return api.CodeRunning
	case models.StatePending:
		return api.CodePending
	case models.StatePaused:
		return api.CodePaused
	case models.StateFailed:
		return api.CodeFailed
	case models.StateSkipped:
		return api.CodeSkipped
	default:
		return api.CodeNoData
	}
}

func (h *Handler) generateStateMessage(baseMessage string, groups map[models.State]int64) string {
	var keys []models.State
	for k := range groups {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var messages []string
	if baseMessage != "" {
		messages = append(messages, baseMessage)
	}
	for _, key := range keys {
		count := groups[key]
		messages = append(messages, fmt.Sprintf("%d %s", count, models.StateMap[key]))
	}
	return strings.Join(messages, "; ")
}
