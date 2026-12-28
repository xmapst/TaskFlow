package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/xmapst/xdag"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/event"
	"github.com/xmapst/taskflow/internal/runner"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

type sStep struct {
	owner      *sTask
	lastResult *models.SStepUpdate

	// These attempt and persistence flags are all guarded by owner.mu.
	running  bool // runner and its output are still active
	finished bool // no more attempts should start
	terminal bool // final state has been saved and announced

	retryPolicy *iproto.SRetryPolicy
	routing     *iproto.SStepRouting
	inbox       atomic.Pointer[runner.Inbox]
	stg         *storage.StepStore
	kind        string
	taskName    string
	stepName    string
	workspace   string
	scriptDir   string
}

func (s *sStep) Name() string {
	return s.stepName
}

// signal forwards an external signal to the running attempt, if any.
func (s *sStep) signal(sig runner.Signal) bool {
	return s.inbox.Load().Deliver(sig)
}

func (s *sStep) Dependencies() xdag.DependencySpec {
	return iproto.DAGDependencies(s.routing)
}

func (s *sStep) RetryPolicy() xdag.RetryPolicy {
	retryPolicy := s.retryPolicy
	if retryPolicy == nil || retryPolicy.MaxAttempts == 0 {
		return xdag.RetryPolicy{}
	}
	return xdag.RetryPolicy{
		Interval:    retryPolicy.Interval,
		MaxAttempts: retryPolicy.MaxAttempts,
		MaxInterval: retryPolicy.MaxInterval,
		Multiplier:  retryPolicy.Multiplier,
		Jitter:      retryPolicy.Jitter,
	}
}

// willRetry reports whether xdag will retry the step after err, so the step's
// intermediate state can be presented the same way.
func (s *sStep) willRetry(ctx context.Context, attempt int64, err error) bool {
	if s.retryPolicy == nil ||
		(s.retryPolicy.MaxAttempts >= 0 && attempt >= s.retryPolicy.MaxAttempts) ||
		ctx.Err() != nil || err == nil {
		return false
	}
	if !errors.Is(err, xdag.ErrNonRetryable) {
		return true
	}
	// xdag retains the previous failure if a later attempt is interrupted.
	return attempt > 1 && (errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, xdag.ErrTaskCanceled) ||
		errors.Is(err, xdag.ErrRunCanceled))
}

func (s *sStep) PreExecution(ctx context.Context, attempt int64, input xdag.Input) {
	slog.Info(
		"operation status",
		slog.String("task", s.taskName),
		slog.String("step", s.stepName),
		slog.String("workspace", s.workspace),
		slog.String("phase", "PreExecution"),
	)
	event.Send(iproto.EventPreExecution, s.taskName, s.stepName, "")
}

func (s *sStep) Execute(ctx context.Context, attempt int64, _ xdag.Input) (output xdag.Output, err error) {
	slog.Info(
		"operation status",
		slog.String("task", s.taskName),
		slog.String("step", s.stepName),
		slog.String("workspace", s.workspace),
		slog.String("phase", "Execute"),
	)
	if err = s.beginAttempt(ctx); err != nil {
		return xdag.Output{}, err
	}

	res := new(models.SStepUpdate)
	defer func() {
		if _err := recover(); _err != nil {
			stack := string(debug.Stack())
			slog.Error(
				"operation failed",
				slog.String("stack", stack),
				slog.Any("error", _err),
			)
			err = fmt.Errorf("step panic: %v", _err)
			res.State = new(models.StateFailed)
			res.Code = new(api.ExecCodeSystemErr)
			res.Message = err.Error()
		}
		err = s.finishAttempt(ctx, attempt, res, err)
	}()

	s.stg.Log().Write(api.ExecConsoleStart)
	defer s.stg.Log().Write(api.ExecConsoleDone)
	data, err := s.run(ctx, res)
	if err != nil {
		return xdag.Output{}, err
	}
	output = xdag.Output{Data: data}
	if s.routing != nil {
		for _, label := range s.routing.Emit {
			output.Emit = append(output.Emit, xdag.Trigger(label))
		}
	}
	return output, nil
}

func (s *sStep) beginAttempt(ctx context.Context) error {
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	if err := s.attemptCancellation(ctx); err != nil {
		return err
	}
	update := &models.SStepUpdate{
		State:    new(models.StateRunning),
		OldState: new(models.StatePending),
		Message:  "step is running",
		STime:    new(time.Now()),
	}
	// The scheduler may have admitted the attempt just before the pause.
	// Keep its status paused and resume to running if the attempt is still live.
	if s.owner.pauses[s.stepName] {
		update.State = new(models.StatePaused)
		update.OldState = new(models.StateRunning)
		update.Message = "has been paused"
	}
	if err := s.stg.Update(update); err != nil {
		s.lastResult = &models.SStepUpdate{
			State: new(models.StateFailed), Code: new(api.ExecCodeSystemErr),
			ETime: new(time.Now()), Message: err.Error(),
		}
		event.Send(iproto.EventError, s.taskName, s.stepName, err.Error())
		return err
	}
	s.running = true
	event.Send(iproto.EventExecute, s.taskName, s.stepName, "")
	return nil
}

// attemptCancellation runs under owner.mu, including the gap between a
// whole-task stop request and the scheduler canceling its contexts.
func (s *sStep) attemptCancellation(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.owner.closed || s.finished {
		return errors.Join(xdag.ErrRunCanceled, api.ErrExecKilled)
	}
	return nil
}

func (s *sStep) finishAttempt(ctx context.Context, attempt int64, res *models.SStepUpdate, err error) error {
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	s.running = false
	cancelErr := s.attemptCancellation(ctx)
	if cancelErr != nil {
		err = cancelErr
	}
	res.ETime = new(time.Now())
	res.OldState = new(models.StateRunning)
	paused := s.owner.pauses[s.stepName]
	if paused {
		res.OldState = new(models.StatePaused)
	}
	s.lastResult = res
	if cancelErr != nil || !s.willRetry(ctx, attempt, err) {
		s.finished = true
		return err
	}
	update := &models.SStepUpdate{
		State:    new(models.StatePending),
		OldState: new(models.StateRunning),
		Message:  fmt.Sprintf("attempt %d failed; waiting to retry: %s", attempt, res.Message),
	}
	if paused {
		update.State = new(models.StatePaused)
		update.OldState = new(models.StatePending)
	}
	if updateErr := s.stg.Update(update); updateErr != nil {
		event.Send(iproto.EventError, s.taskName, s.stepName, updateErr.Error())
		slog.Error("persist step retry", slog.String("task", s.taskName),
			slog.String("step", s.stepName), slog.Any("error", updateErr))
		return err
	}
	event.Send(iproto.EventRetry, s.taskName, s.stepName, update.Message)
	return err
}

// run creates the runner, executes it and records the outcome in res.
func (s *sStep) run(ctx context.Context, res *models.SStepUpdate) (map[string]any, error) {
	_runner, err := s.newExecutorRunner()
	if err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", s.taskName),
			slog.String("step", s.stepName),
			slog.Any("error", err),
		)
		res.State = new(models.StateFailed)
		res.Message = err.Error()
		res.Code = new(api.ExecCodeSystemErr)
		return nil, err
	}
	defer func() {
		if cErr := _runner.Clear(); cErr != nil {
			slog.Warn(
				"operation warning",
				slog.Any("error", cErr),
			)
		}
	}()

	res.Message = "execution succeed"
	// Each attempt gets a fresh inbox so late signals for an earlier attempt are
	// dropped. Runners that do not wait for external signals ignore it.
	inbox := runner.NewInbox()
	s.inbox.Store(inbox)
	defer s.inbox.CompareAndSwap(inbox, nil)
	code, err := _runner.Run(runner.WithInbox(ctx, inbox))
	res.Code = new(code)
	res.State = new(models.StateStopped)
	if err != nil {
		res.State = new(models.StateFailed)
		res.Message = err.Error()
		return nil, err
	}
	if code != 0 {
		res.State = new(models.StateFailed)
		res.Message = fmt.Sprintf("execution failed with code: %d", code)
		return nil, errors.New(res.Message)
	}
	return s.stepOutput(models.StateStopped, code), nil
}

func (s *sStep) PostExecution(ctx context.Context, attempt int64, output xdag.Output, err error) {
	slog.Info(
		"operation status",
		slog.String("task", s.taskName),
		slog.String("step", s.stepName),
		slog.String("workspace", s.workspace),
		slog.String("phase", "PostExecution"),
	)
	event.Send(iproto.EventPostExecution, s.taskName, s.stepName, "")
}

// completionKind maps how an execution attempt ended to the kind of event
// announcing it. Timeouts and kills are told apart from ordinary failures by
// their exit code.
func completionKind(update *models.SStepUpdate) iproto.EventKind {
	state := update.State.OrUnknown()
	if state == models.StateFailed && update.Code != nil {
		switch *update.Code {
		case api.ExecCodeTimeout:
			return iproto.EventTimeout
		case api.ExecCodeKilled:
			return iproto.EventKilled
		}
	}
	switch state {
	case models.StateStopped:
		return iproto.EventSucceeded
	case models.StateFailed:
		return iproto.EventFailed
	case models.StatePending:
		return iproto.EventRetry
	case models.StatePaused:
		return iproto.EventPaused
	case models.StateSkipped:
		return iproto.EventSkipped
	default:
		return iproto.EventError
	}
}

func (s *sStep) Stop() {
	if s.owner != nil {
		_ = s.owner.control(s.stepName, "kill", "")
	}
}

func (s *sStep) stepOutput(state models.State, code api.ExecCode) map[string]any {
	return map[string]any{"state": models.StateMap[state], "code": int64(code)}
}

func (s *sStep) newExecutorRunner() (runner.IRunner, error) {
	executor, err := runner.Get(s.kind)
	if err != nil {
		return nil, err
	}
	return executor(s.stg, s.workspace, s.scriptDir)
}
