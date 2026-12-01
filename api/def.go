package api

import (
	"errors"
)

var ServiceName = "taskflow"

type ExecCode int64

const (
	ExecCodeSuccess   ExecCode = 0
	ExecCodeFailed    ExecCode = -1
	ExecCodeSkipped   ExecCode = -2
	ExecCodeKilled    ExecCode = -997
	ExecCodeTimeout   ExecCode = -998
	ExecCodeSystemErr ExecCode = -999
)

func (e ExecCode) Int64() int64 {
	return int64(e)
}

var (
	ErrExecTimeOut = errors.New("forced termination by timeout")
	ErrExecKilled  = errors.New("artificial force kill")
)

// These markers delimit console output in stored step logs.
const (
	ExecConsoleStart = "TASK_FLOW::CONSOLE::START"
	ExecConsoleDone  = "TASK_FLOW::CONSOLE::DONE"
)

type Code int

const (
	CodeSuccess Code = iota + 1000
	CodeRunning
	CodeFailed
	CodeNoData
	CodePending
	CodePaused
	CodeSkipped
)

// JSON-RPC method namespaces.
const (
	RPCReservedPrefix = "rpc."
)

// JSON-RPC methods.
const (
	RPCMethodPing        = "rpc.ping"
	RPCMethodNext        = "rpc.next"
	RPCMethodUnsubscribe = "rpc.unsubscribe"

	RPCMethodVersionGet   = "version.get"
	RPCMethodHealthGet    = "health.get"
	RPCMethodSystemGet    = "system.get"
	RPCMethodSystemUpdate = "system.update"

	RPCMethodTaskList   = "task.list"
	RPCMethodTaskGet    = "task.get"
	RPCMethodTaskCreate = "task.create"
	RPCMethodTaskManage = "task.manage"
	RPCMethodTaskDelete = "task.delete"
	RPCMethodTaskDump   = "task.dump"
	RPCMethodStepList   = "step.list"
	RPCMethodStepGet    = "step.get"
	RPCMethodStepManage = "step.manage"
	RPCMethodStepLog    = "step.log"

	RPCMethodWorkspaceGet    = "workspace.get"
	RPCMethodWorkspaceDelete = "workspace.delete"
)

// Subscription topics are JSON-RPC methods that open a stream. Terminals,
// sessions and recordings are not part of the unified WebSocket: they have
// their own /api/v1/terminal WebSocket and HTTP routes.
const (
	RPCTopicEvent  = "event.watch"
	RPCTopicSystem = "system.watch"
)
