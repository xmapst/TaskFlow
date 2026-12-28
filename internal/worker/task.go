package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"
	"uuid"

	"github.com/xmapst/xdag"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/config"
	"github.com/xmapst/taskflow/internal/event"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
	"github.com/xmapst/taskflow/pkg/utility"
)

type sTask struct {
	schedulerControl

	worker      *Worker
	runID       uuid.UUID
	done        chan struct{}
	cleanupOnce sync.Once
	queuedOnce  sync.Once

	stg           *storage.TaskStore
	taskName      string
	workspace     string
	scriptDir     string
	removeWorkdir bool
	dagTasks      map[string]xdag.ITask
	settled       chan xdag.Event
}

func (w *Worker) newTaskRun(taskName string, runID uuid.UUID) (_ *sTask, err error) {
	t := &sTask{
		worker:    w,
		stg:       w.store.Task(taskName),
		taskName:  taskName,
		dagTasks:  make(map[string]xdag.ITask),
		scriptDir: filepath.Join(config.App.ScriptDir(), taskName),
		done:      make(chan struct{}),
	}
	if _, exists := w.inflight.LoadOrStore(taskName, t); exists {
		return nil, errors.New("task already claimed")
	}
	taskRow, err := t.stg.Get()
	if err != nil || (runID.String() != "" && taskRow.ID != runID) ||
		taskRow.State == nil || *taskRow.State != models.StatePending {
		w.inflight.CompareAndDelete(taskName, t)
		return nil, errors.New("stale or non-pending task delivery")
	}
	t.runID = taskRow.ID
	t.workspace = filepath.Join(config.App.WorkspaceDir(), taskRow.Workdir)
	t.removeWorkdir = taskRow.Cleanup
	defer func() {
		if err != nil {
			updErr := t.stg.FailSubmission(t.runID, err.Error())
			if updErr != nil {
				event.Send(iproto.EventError, t.taskName, "", updErr.Error())
				err = errors.Join(err, updErr)
			} else {
				event.Send(iproto.EventFailed, t.taskName, "", err.Error())
			}
			// Setup never took ownership of the caller's workspace.
			w.inflight.CompareAndDelete(taskName, t)
		}
	}()

	steps, err := t.stg.LoadSteps(storage.All)
	if err != nil {
		return nil, fmt.Errorf("load task steps: %w", err)
	}
	if len(steps) == 0 {
		return nil, errors.New("task has no steps")
	}
	for _, stepRow := range steps {
		t.dagTasks[stepRow.Name] = t.newStep(stepRow)
	}
	// xdag calls the observer once per step. Buffer the whole graph so a
	// slow database never holds up the scheduler's completion callback.
	t.settled = make(chan xdag.Event, len(t.dagTasks))
	t.scheduler, err = xdag.New(t.dagTasks, xdag.WithObserver(func(result xdag.Event) { t.settled <- result }))
	if err != nil {
		return nil, err
	}
	event.Send(iproto.EventQueued, taskName, "", "")
	w.tasks.Store(taskName, t)
	return t, nil
}

func (t *sTask) Execute() (err error) {
	defer t.cleanup()
	// Preserve pre-start suspension in the database; native xdag owns the gate.
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		// A canceled queued task can still be dispatched while the pool drains.
		// Persist its terminal rows before cleanup removes the manager entry.
		t.discardQueued()
		return api.ErrExecKilled
	}
	t.started = true
	initial := &models.STaskUpdate{
		State:    new(models.StateRunning),
		OldState: new(models.StatePending),
		STime:    new(time.Now()),
		Message:  "task is running",
	}
	if t.scheduler.Suspended() {
		initial.State = new(models.StatePaused)
		initial.OldState = new(models.StateRunning)
		initial.Message = "task is paused"
	}
	err = t.stg.Update(initial)
	if err != nil {
		event.Send(iproto.EventError, t.taskName, "", err.Error())
	} else if *initial.State == models.StateRunning {
		event.Send(iproto.EventExecute, t.taskName, "", "")
	}
	t.mu.Unlock()

	executionCtx := context.Background()
	executed := false
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			slog.Error(
				"operation failed",
				slog.Any("panic", r),
				slog.String("stack", string(stack)),
			)
			err = fmt.Errorf("task panic: %v", r)
		}
		if !executed {
			// Setup failures still need native terminal states for every step.
			_ = t.scheduler.Cancel(context.Background(), xdag.WithCause(err))
			_, _ = t.scheduler.Execute(context.Background())
		}
		if writeErr := t.finalizeSteps(executionCtx); writeErr != nil {
			err = errors.Join(err, writeErr)
		}
		res := &models.STaskUpdate{
			State:    new(models.StateStopped),
			Message:  "task has stopped",
			ETime:    new(time.Now()),
			OldState: initial.State,
		}
		if err != nil {
			res.State = new(models.StateFailed)
			res.Message = err.Error()
		}
		if updErr := t.stg.Update(res); updErr != nil {
			err = errors.Join(err, updErr)
			event.Send(iproto.EventError, t.taskName, "", updErr.Error())
			return
		}
		if err != nil {
			event.Send(endKind(err), t.taskName, "", res.Message)
		} else {
			event.Send(iproto.EventSucceeded, t.taskName, "", res.Message)
		}
	}()

	if err != nil {
		return err
	}
	if err = t.initDir(); err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", t.taskName),
			slog.Any("error", err),
		)
		return
	}

	timeout, err := t.stg.Timeout()
	if err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", t.taskName),
			slog.Any("error", err),
		)
		return
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeoutCause(context.Background(), timeout+time.Minute, api.ErrExecTimeOut)
	} else {
		ctx, cancel = context.Background(), func() {}
	}
	defer cancel()

	executionCtx = ctx
	executed = true
	err = t.executeDAG(ctx)
	if err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", t.taskName),
			slog.Any("error", err),
		)
		return
	}
	return nil
}

// endKind tells a task that was killed or ran out of time from one that failed.
func endKind(err error) iproto.EventKind {
	switch {
	case errors.Is(err, api.ErrExecTimeOut):
		return iproto.EventTimeout
	case errors.Is(err, api.ErrExecKilled):
		return iproto.EventKilled
	default:
		return iproto.EventFailed
	}
}

// Stop cancels through xdag and waits until task bodies have released resources.
func (t *sTask) Stop() {
	t.mu.Lock()
	t.closed = true
	t.clearTimersLocked()
	scheduler := t.scheduler
	t.mu.Unlock()
	if scheduler != nil {
		_ = scheduler.Cancel(context.Background(), xdag.WithCause(api.ErrExecKilled))
	}
}

// discardQueued finalizes tasks that never reached a pool worker. Stop marks
// them closed first, so a concurrent late dispatch cannot start their bodies.
func (t *sTask) discardQueued() {
	t.Stop()
	t.mu.Lock()
	started := t.started
	t.mu.Unlock()
	if started {
		return
	}
	t.queuedOnce.Do(func() {
		if err := t.finalizeSteps(context.Background()); err != nil {
			event.Send(iproto.EventError, t.taskName, "", err.Error())
		}
		if err := t.stg.Update(&models.STaskUpdate{
			State:   new(models.StateFailed),
			ETime:   new(time.Now()),
			Message: "task canceled before execution",
		}); err != nil {
			event.Send(iproto.EventError, t.taskName, "", err.Error())
			slog.Error(
				"finalize queued task",
				slog.String("task", t.taskName),
				slog.Any("error", err),
			)
		} else {
			event.Send(iproto.EventKilled, t.taskName, "", "task canceled before execution")
		}
		t.cleanup()
	})
}

func (t *sTask) cleanup() {
	t.cleanupOnce.Do(func() {
		t.mu.Lock()
		t.closed = true
		t.clearTimersLocked()
		t.mu.Unlock()
		t.worker.tasks.CompareAndDelete(t.taskName, t)
		t.clearDir()
		t.worker.inflight.CompareAndDelete(t.taskName, t)
		if t.done != nil {
			close(t.done)
		}
	})
}

// Persist scheduler outcomes as they settle, after the runner and its logs
// have finished. Skipped branches and pre-canceled steps settle here too.
func (t *sTask) executeDAG(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for result := range t.settled {
			t.mu.Lock()
			err := t.persistStep(ctx, result.Task, result.State, result.Err)
			t.mu.Unlock()
			if err != nil {
				// The final pass retries the write before publishing the task result.
				slog.Warn("persist step outcome", slog.String("step", result.Task), slog.Any("error", err))
			}
		}
	}()
	defer func() {
		close(t.settled)
		<-done
	}()
	_, err := t.scheduler.Execute(ctx)
	return err
}

// finalizeSteps reconciles outcomes missed during execution and handles runs
// canceled before dispatch. Never announce a successful run with missing writes.
func (t *sTask) finalizeSteps(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	t.clearTimersLocked()
	var err error
	for name, result := range t.scheduler.Results() {
		if writeErr := t.persistStep(ctx, name, result.State, result.Err); writeErr != nil {
			event.Send(iproto.EventError, t.taskName, name, writeErr.Error())
			err = errors.Join(err, fmt.Errorf("persist step %s: %w", name, writeErr))
		}
	}
	return err
}

// persistStep runs under t.mu. A terminal step has already been saved and announced.
func (t *sTask) persistStep(ctx context.Context, name string, state xdag.State, cause error) error {
	step := t.dagTasks[name].(*sStep)
	if step.terminal {
		return nil
	}
	update := &models.SStepUpdate{ETime: new(time.Now())}
	switch state {
	case xdag.StatePending:
		if !t.scheduler.Canceled() {
			return nil
		}
		fallthrough
	case xdag.StateCanceled:
		update.State = new(models.StateFailed)
		update.Code = new(api.ExecCodeKilled)
		update.Message = "step has been canceled"
		if errors.Is(context.Cause(ctx), api.ErrExecTimeOut) || errors.Is(cause, api.ErrExecTimeOut) {
			update.Code = new(api.ExecCodeTimeout)
			update.Message = api.ErrExecTimeOut.Error()
		}
		if step.lastResult != nil && step.lastResult.OldState.OrUnknown() == models.StateRunning {
			update.OldState = step.lastResult.OldState
		}
		if t.pauses[name] {
			update.OldState = new(models.StatePaused)
		}
	case xdag.StateSkipped:
		update.State = new(models.StateSkipped)
		update.Code = new(api.ExecCodeSkipped)
		update.Message = "skipped because dependency triggers did not match"
	case xdag.StateSuccess, xdag.StateFailed:
		if step.lastResult != nil {
			*update = *step.lastResult
		} else {
			update.State = new(models.StateFailed)
			update.Code = new(api.ExecCodeSystemErr)
			update.Message = "step failed before execution completed"
		}
		if state == xdag.StateFailed && cause != nil {
			if update.State.OrUnknown() == models.StateStopped {
				update.Code = new(api.ExecCodeSystemErr)
			}
			update.State = new(models.StateFailed)
			update.Message = cause.Error()
		}
	default:
		return nil
	}
	if err := step.stg.Update(update); err != nil {
		return err
	}
	t.stopTimerLocked(name)
	delete(t.pauses, name)
	step.terminal = true
	event.Send(completionKind(update), t.taskName, name, update.Message)
	return nil
}

func (t *sTask) initDir() error {
	if err := utility.EnsureDirExist(t.workspace); err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", t.taskName),
			slog.String("workspace", t.workspace),
			slog.String("script_dir", t.scriptDir),
			slog.Any("error", err),
		)
		return err
	}
	if err := utility.EnsureDirExist(t.scriptDir); err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", t.taskName),
			slog.Any("error", err),
		)
		return err
	}
	return nil
}

func (t *sTask) clearDir() {
	if err := os.RemoveAll(t.scriptDir); err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", t.taskName),
			slog.Any("error", err),
		)
	}
	if !t.removeWorkdir {
		return
	}
	if err := os.RemoveAll(t.workspace); err != nil {
		slog.Error(
			"operation failed",
			slog.String("task", t.taskName),
			slog.Any("error", err),
		)
	}
}

func (t *sTask) newStep(stepRow *models.SStep) *sStep {
	return &sStep{
		kind:        stepRow.Kind,
		retryPolicy: stepRow.RetryPolicy.Data(),
		routing:     stepRow.Routing.Data(),
		taskName:    t.taskName,
		stepName:    stepRow.Name,
		stg:         t.stg.StepFor(stepRow),
		owner:       t,
		workspace:   t.workspace,
		scriptDir:   t.scriptDir,
	}
}
