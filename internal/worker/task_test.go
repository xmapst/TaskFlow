package worker

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/config"
	"github.com/xmapst/taskflow/internal/event"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

func testWorker(t *testing.T) (*Worker, *models.STask, *sql.DB) {
	t.Helper()
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	store, err := storage.New(db)
	if err != nil {
		t.Fatal(err)
	}
	root := config.App.RootDir
	config.App.RootDir = t.TempDir()
	t.Cleanup(func() { config.App.RootDir = root })
	w := NewWithStore(t.Context(), store)
	t.Cleanup(w.Shutdown)
	row := &models.STask{
		Name: t.Name(), Workdir: "run",
		STaskUpdate: models.STaskUpdate{State: new(models.StatePending)},
	}
	if err := store.TaskCreate(row); err != nil {
		t.Fatal(err)
	}
	return w, row, db
}

func TestSkippedStepSettlesWhileSiblingSuspended(t *testing.T) {
	w, row, _ := testWorker(t)
	db := w.store.Task(row.Name)
	for _, name := range []string{"root", "skip", "hold"} {
		step := &models.SStep{
			Name: name, Kind: "mkdir", Content: "path: subdir",
			SStepUpdate: models.SStepUpdate{State: new(models.StatePending)},
		}
		if name == "skip" {
			step.Routing = models.NewJSONType(&iproto.SStepRouting{Edges: []iproto.SStepEdge{{Step: "root", Trigger: "failure"}}})
		}
		if err := db.StepCreate(step); err != nil {
			t.Fatal(err)
		}
	}
	cursor := event.SubscribeSince(0, "")
	defer cursor.Close()
	run, err := w.newTaskRun(row.Name, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.control("hold", "pause", ""); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- run.Execute() }()
	t.Cleanup(func() {
		run.Stop()
		<-run.done
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	queued := false
	for {
		ev, err := cursor.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Value.Subject.Task != row.Name {
			continue
		}
		if !queued {
			if ev.Value.Kind != iproto.EventQueued {
				t.Fatalf("expected queued first, got %s", ev.Value.Kind)
			}
			queued = true
		}
		if ev.Value.Kind != iproto.EventSkipped {
			continue
		}
		state, err := db.Step("skip").State()
		if err != nil || state != models.StateSkipped {
			t.Fatalf("skip state %v, err %v", state, err)
		}
		if err := run.control("skip", "kill", ""); err == nil {
			t.Fatal("accepted control for a terminal step")
		}
		if err := run.control("hold", "resume", ""); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("task still running after resume")
		}
		return
	}
}

func TestTerminalWriteFailure(t *testing.T) {
	w, row, db := testWorker(t)
	store := w.store.Task(row.Name)
	if err := store.StepCreate(&models.SStep{
		Name: "mkdir", Kind: "mkdir", Content: "path: example",
		SStepUpdate: models.SStepUpdate{State: new(models.StatePending)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_terminal BEFORE UPDATE OF e_time ON t_step
		BEGIN SELECT RAISE(ABORT, 'terminal write failed'); END`); err != nil {
		t.Fatal(err)
	}
	cursor := event.SubscribeSince(0, "")
	defer cursor.Close()
	run, err := w.newTaskRun(row.Name, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Execute(); err == nil {
		t.Fatal("run succeeded with missing step result")
	}
	state, err := store.State()
	if err != nil || state != models.StateFailed {
		t.Fatalf("task state %v, err %v", state, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		ev, err := cursor.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Value.Subject.Task != row.Name {
			continue
		}
		if ev.Value.Kind == iproto.EventSucceeded {
			t.Fatalf("unpersisted success: %v", ev)
		}
		if ev.Value.Kind == iproto.EventFailed && ev.Value.Subject.Step == "" {
			return
		}
	}
}

func TestUnreadableStepsRejectRun(t *testing.T) {
	w, row, db := testWorker(t)
	if _, err := db.Exec("DROP TABLE t_step"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.newTaskRun(row.Name, row.ID); err == nil || !strings.Contains(err.Error(), "load task steps") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := w.inflight.Load(row.Name); ok {
		t.Fatal("failed delivery kept its claim")
	}
	if state, err := w.store.Task(row.Name).State(); err != nil || state != models.StateFailed {
		t.Fatalf("task state %v, err %v", state, err)
	}
}

func TestSetupFailurePreservesSharedWorkspace(t *testing.T) {
	w, row, db := testWorker(t)
	if _, err := db.Exec("UPDATE t_task SET cleanup = 1 WHERE id = ?", row.ID); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(config.App.WorkspaceDir(), row.Workdir)
	if err := os.MkdirAll(workspace, 0755); err != nil {
		t.Fatal(err)
	}
	task := w.store.Task(row.Name)
	step := &models.SStep{
		Name:        "invalid",
		Routing:     models.NewJSONType(&iproto.SStepRouting{Edges: []iproto.SStepEdge{{Step: "missing"}}}),
		SStepUpdate: models.SStepUpdate{State: new(models.StatePending)},
	}
	if err := task.StepCreate(step); err != nil {
		t.Fatal(err)
	}
	if _, err := w.newTaskRun(row.Name, row.ID); err == nil {
		t.Fatal("invalid graph accepted")
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Errorf("unused workspace removed: %v", err)
	}
	result, err := task.Step(step.Name).Get()
	if err != nil || result.State.OrUnknown() != models.StateFailed || result.ETime == nil {
		t.Fatalf("unfinished step: %+v %v", result, err)
	}
}
