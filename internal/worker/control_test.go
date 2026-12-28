package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/event"
	"github.com/xmapst/taskflow/internal/runner"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

type controlledRunner struct {
	run func(context.Context) (api.ExecCode, error)
}

func (r controlledRunner) Run(ctx context.Context) (api.ExecCode, error) { return r.run(ctx) }
func (controlledRunner) Clear() error                                    { return nil }

func TestKillWaitsForStepRunner(t *testing.T) {
	for _, paused := range []bool{false, true} {
		name := "running"
		if paused {
			name = "paused"
		}
		t.Run(name, func(t *testing.T) {
			w, row, _ := testWorker(t)
			started := make(chan struct{})
			canceled := make(chan struct{})
			release := make(chan struct{})
			kind := "worker-kill-" + name
			runner.Register(kind, func(stg *storage.StepStore, _, _ string) (runner.IRunner, error) {
				return controlledRunner{run: func(ctx context.Context) (api.ExecCode, error) {
					close(started)
					<-ctx.Done()
					close(canceled)
					<-release
					stg.Log().Write("runner cleanup complete")
					return api.ExecCodeKilled, ctx.Err()
				}}, nil
			})
			store := w.store.Task(row.Name)
			if err := store.StepCreate(&models.SStep{
				Name: "control", Kind: kind,
				SStepUpdate: models.SStepUpdate{State: new(models.StatePending)},
			}); err != nil {
				t.Fatal(err)
			}
			cursor := event.SubscribeSince(0, "")
			defer cursor.Close()
			run, err := w.newTaskRun(row.Name, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() { finished <- run.Execute() }()
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
				run.Stop()
				<-run.done
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			waitForControl(t, ctx, started)
			expected := models.StateRunning
			if paused {
				if err := run.control("control", "pause", ""); err != nil {
					t.Fatal(err)
				}
				expected = models.StatePaused
			}
			if err := run.control("control", "kill", ""); err != nil {
				t.Fatal(err)
			}
			waitForControl(t, ctx, canceled)
			step, err := store.Step("control").Get()
			if err != nil || step.State.OrUnknown() != expected || step.ETime != nil {
				t.Fatalf("step was finalized before its runner exited: %+v (%v)", step, err)
			}
			close(release)
			select {
			case err := <-finished:
				if !errors.Is(err, api.ErrExecKilled) {
					t.Errorf("expected killed task, got %v", err)
				}
			case <-ctx.Done():
				t.Fatal("task did not stop")
			}
			killed := 0
			for {
				entry, err := cursor.Next(ctx)
				if err != nil {
					t.Fatal(err)
				}
				value := entry.Value
				if value.Subject.Task != row.Name || value.Kind != iproto.EventKilled {
					continue
				}
				if value.Subject.Step == "" {
					break
				}
				killed++
			}
			if killed != 1 {
				t.Errorf("got %d step killed events, want 1", killed)
			}
			step, err = store.Step("control").Get()
			if err != nil || step.State.OrUnknown() != models.StateFailed || step.ETime == nil {
				t.Errorf("missing canceled step state: %+v (%v)", step, err)
			}
			logs, _, err := store.Step("control").Log().Output(ctx, nil)
			if err != nil || len(logs) != 1 || logs[0].Content != "runner cleanup complete" {
				t.Errorf("missing runner cleanup output: %+v (%v)", logs, err)
			}
		})
	}
}

func waitForControl(t *testing.T, ctx context.Context, ready <-chan struct{}) {
	t.Helper()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestRetryOfRunnerDeadline(t *testing.T) {
	w, row, _ := testWorker(t)
	const kind = "worker-retry-deadline"
	attempts := 0
	runner.Register(kind, func(*storage.StepStore, string, string) (runner.IRunner, error) {
		return controlledRunner{run: func(context.Context) (api.ExecCode, error) {
			attempts++
			if attempts == 1 {
				return api.ExecCodeTimeout, context.DeadlineExceeded
			}
			return api.ExecCodeSuccess, nil
		}}, nil
	})
	store := w.store.Task(row.Name)
	if err := store.StepCreate(&models.SStep{
		Name: "control", Kind: kind,
		RetryPolicy: models.NewJSONType(&iproto.SRetryPolicy{MaxAttempts: 2, Interval: time.Millisecond}),
		SStepUpdate: models.SStepUpdate{State: new(models.StatePending)},
	}); err != nil {
		t.Fatal(err)
	}
	cursor := event.SubscribeSince(0, "")
	defer cursor.Close()
	run, err := w.newTaskRun(row.Name, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Execute(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	retries := 0
	for {
		entry, err := cursor.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		value := entry.Value
		if value.Subject.Task != row.Name {
			continue
		}
		if value.Subject.Step == "" && value.Kind == iproto.EventSucceeded {
			break
		}
		switch value.Kind {
		case iproto.EventRetry:
			retries++
		case iproto.EventFailed, iproto.EventTimeout:
			t.Errorf("premature terminal event: %s", value.Kind)
		}
	}
	if attempts != 2 || retries != 1 {
		t.Errorf("got %d attempts and %d retry events, want 2 attempts and 1 retry", attempts, retries)
	}
}

func TestResumeWriteFailureKeepsSchedulerSuspended(t *testing.T) {
	for _, target := range []struct{ table, step string }{
		{table: "t_task"},
		{table: "t_step", step: "control"},
	} {
		t.Run(target.table, func(t *testing.T) {
			w, row, db := testWorker(t)
			if err := w.store.Task(row.Name).StepCreate(&models.SStep{
				Name: "control", Kind: "mkdir",
				SStepUpdate: models.SStepUpdate{State: new(models.StatePending)},
			}); err != nil {
				t.Fatal(err)
			}
			run, err := w.newTaskRun(row.Name, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := run.control(target.step, "pause", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("CREATE TRIGGER reject_resume BEFORE UPDATE OF state ON " + target.table +
				" BEGIN SELECT RAISE(ABORT, 'state write failed'); END"); err != nil {
				t.Fatal(err)
			}
			if err := run.control(target.step, "resume", ""); err == nil {
				t.Fatal("resume succeeded without saving its state")
			}
			suspended := run.scheduler.Suspended()
			if target.step != "" {
				suspended = run.scheduler.SuspendedTask(target.step)
			}
			if !suspended {
				t.Error("scheduler resumed despite a failed database write")
			}
			if _, err := db.Exec("DROP TRIGGER reject_resume"); err != nil {
				t.Fatal(err)
			}
			if err := run.control(target.step, "resume", ""); err != nil {
				t.Fatal(err)
			}
			suspended = run.scheduler.Suspended()
			if target.step != "" {
				suspended = run.scheduler.SuspendedTask(target.step)
			}
			if suspended {
				t.Error("scheduler still suspended after resume")
			}
		})
	}
}
