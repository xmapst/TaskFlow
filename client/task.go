package client

import (
	"context"
	"errors"
	"time"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
)

// Action is a control action for a task or a step.
type Action string

const (
	ActionKill   Action = "kill"
	ActionPause  Action = "pause"
	ActionResume Action = "resume"
)

// pauseValue renders the "duration" parameter: a Go duration for a timed
// pause, "-1" for a pause that waits for a manual resume.
func (c *Client) pauseValue(d time.Duration) string {
	if d > 0 {
		return d.String()
	}
	return "-1"
}

// ListTasksOptions pages the task list. Page -1 disables paging; zero values
// use the server defaults (page 1, 15 per page).
type ListTasksOptions struct {
	Page   int64
	Size   int64
	Prefix string
}

// ListTasks returns one page of tasks.
func (c *Client) ListTasks(ctx context.Context, opts ListTasksOptions) (*iproto.STaskListDetailRes, error) {
	return c.rpc[*iproto.STaskListDetailRes](ctx, api.RPCMethodTaskList, iproto.SPageReq{Page: opts.Page, Size: opts.Size, Prefix: opts.Prefix})
}

// CreateTask submits a task definition.
func (c *Client) CreateTask(ctx context.Context, task *iproto.STaskReq) (*iproto.STaskCreateRes, error) {
	if task == nil {
		return nil, errors.New("client: nil task")
	}
	body, err := c.marshal(task)
	if err != nil {
		return nil, err
	}
	return c.rpc[*iproto.STaskCreateRes](ctx, api.RPCMethodTaskCreate, map[string]string{"format": "json", "content": string(body)})
}

// CreateTaskYAML submits a task definition written as YAML.
func (c *Client) CreateTaskYAML(ctx context.Context, definition []byte) (*iproto.STaskCreateRes, error) {
	return c.rpc[*iproto.STaskCreateRes](ctx, api.RPCMethodTaskCreate, map[string]string{"format": "yaml", "content": string(definition)})
}

// GetTask returns a task. The result code is the run state of the task.
func (c *Client) GetTask(ctx context.Context, task string) (*api.Response[*iproto.STaskRes], error) {
	return c.rpc[*api.Response[*iproto.STaskRes]](ctx, api.RPCMethodTaskGet, target{Task: task})
}

// ManageTask kills, pauses or resumes a task. pauseFor only applies to
// ActionPause: a positive value resumes the task by itself after that long,
// zero waits for an explicit resume.
func (c *Client) ManageTask(ctx context.Context, task string, action Action, pauseFor time.Duration) error {
	return c.Call(ctx, api.RPCMethodTaskManage, map[string]string{"task": task, "action": string(action), "duration": c.pauseValue(pauseFor)}, nil)
}

// DeleteTask removes a task and its records.
func (c *Client) DeleteTask(ctx context.Context, task string) error {
	return c.Call(ctx, api.RPCMethodTaskDelete, target{Task: task}, nil)
}

// DumpTask exports the task definition as YAML that CreateTaskYAML accepts.
func (c *Client) DumpTask(ctx context.Context, task string) (string, error) {
	return c.rpc[string](ctx, api.RPCMethodTaskDump, target{Task: task})
}

// ListSteps returns the steps of a task. The result code is the task state.
func (c *Client) ListSteps(ctx context.Context, task string) (*api.Response[iproto.SStepsRes], error) {
	return c.rpc[*api.Response[iproto.SStepsRes]](ctx, api.RPCMethodStepList, target{Task: task})
}

// GetStep returns one step. The result code is the run state of the step.
func (c *Client) GetStep(ctx context.Context, task, step string) (*api.Response[*iproto.SStepRes], error) {
	return c.rpc[*api.Response[*iproto.SStepRes]](ctx, api.RPCMethodStepGet, target{Task: task, Step: step})
}

// ManageStep kills, pauses or resumes one step; see ManageTask for pauseFor.
func (c *Client) ManageStep(ctx context.Context, task, step string, action Action, pauseFor time.Duration) error {
	return c.Call(ctx, api.RPCMethodStepManage, map[string]string{"task": task, "step": step, "action": string(action), "duration": c.pauseValue(pauseFor)}, nil)
}

// StepLog reads the step output. A nil offset returns the full snapshot. With
// an offset (the last line already read, -1 for the start) only newer lines are
// returned, so poll again with the Line of the last entry. The server never
// pushes logs. The result code is the run state of the step; a terminal code
// with no new lines means the log is complete.
func (c *Client) StepLog(ctx context.Context, task, step string, offset *int64) (*api.Response[iproto.SStepLogsRes], error) {
	return c.rpc[*api.Response[iproto.SStepLogsRes]](ctx, api.RPCMethodStepLog, target{Task: task, Step: step, Offset: offset})
}

// StepLogPage reads up to 500 lines after offset (-1 for the first page).
// Use NextOffset for the next call and stop when Done is true. On older
// servers both fields are nil and the StepLog polling rules apply.
func (c *Client) StepLogPage(ctx context.Context, task, step string, offset int64) (*iproto.SStepLogPageRes, error) {
	return c.rpc[*iproto.SStepLogPageRes](ctx, api.RPCMethodStepLog, target{Task: task, Step: step, Offset: &offset})
}
