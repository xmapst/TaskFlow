package storage

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/internal/storage/models"
)

func lifecycleStore(t *testing.T, file string) *Store {
	t.Helper()
	db, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	store, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestRecoveryAfterRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.db3")
	store := lifecycleStore(t, file)
	for _, state := range []models.State{models.StatePending, models.StateRunning, models.StatePaused} {
		name := models.StateMap[state]
		if err := store.TaskCreate(&models.STask{Name: name, State: &state}); err != nil {
			t.Fatal(err)
		}
		for _, step := range []models.State{models.StatePending, models.StateRunning, models.StatePaused, models.StateStopped, models.StateSkipped, models.StateFailed} {
			if err := store.Task(name).StepCreate(&models.SStep{Name: models.StateMap[step], State: &step, Message: "original"}); err != nil {
				t.Fatal(err)
			}
		}
		store.Task(name).Step("stopped").Log().Write("saved")
	}
	if err := store.TaskCreate(&models.STask{Name: "legacy", STaskUpdate: models.STaskUpdate{State: new(models.StateFailed), Message: "original"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Task("legacy").StepCreate(&models.SStep{Name: "waiting", SStepUpdate: models.SStepUpdate{State: new(models.StatePending)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("DROP INDEX idx_t_task_order"); err != nil {
		t.Fatal(err)
	}
	if err := store.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := lifecycleStore(t, file)
	if err := reopened.FixDatabase(); err != nil {
		t.Fatal(err)
	}
	legacy, err := reopened.Task("legacy").Get()
	if err != nil || legacy.Message != "original" {
		t.Fatalf("legacy task changed: %+v %v", legacy, err)
	}
	step, err := reopened.Task("legacy").Step("waiting").Get()
	if err != nil || step.State.OrUnknown() != models.StateFailed || step.ETime == nil {
		t.Fatalf("legacy step incomplete: %+v %v", step, err)
	}
	if _, err := reopened.db.Exec("DROP INDEX idx_t_task_order"); err != nil {
		t.Fatalf("index missing after upgrade: %v", err)
	}
	for _, name := range []string{"pending", "running", "paused"} {
		task := reopened.Task(name)
		row, err := task.Get()
		if err != nil {
			t.Fatal(err)
		}
		if row.State.OrUnknown() != models.StateFailed || row.ETime == nil {
			t.Errorf("%s task incomplete after restart", name)
		}
		for _, state := range []models.State{models.StatePending, models.StateRunning, models.StatePaused, models.StateStopped, models.StateSkipped, models.StateFailed} {
			step, err := task.Step(models.StateMap[state]).Get()
			if err != nil {
				t.Fatal(err)
			}
			switch state {
			case models.StatePending, models.StateRunning, models.StatePaused:
				if step.State.OrUnknown() != models.StateFailed || step.ETime == nil || step.Code == nil || *step.Code != api.ExecCodeSystemErr {
					t.Errorf("%s/%s not finalized", name, models.StateMap[state])
				}
			default:
				if step.State.OrUnknown() != state || step.Message != "original" {
					t.Errorf("terminal step changed: %s", step.Name)
				}
			}
		}
		if logs := task.Step("stopped").Log().List(nil); len(logs) != 1 || logs[0].Content != "saved" {
			t.Error("lost existing logs")
		}
	}
}

func TestActiveTaskDeletion(t *testing.T) {
	store := lifecycleStore(t, ":memory:")
	for _, state := range []models.State{models.StatePending, models.StateRunning, models.StatePaused, models.StateFailed, models.StateStopped, models.StateSkipped} {
		name := models.StateMap[state]
		if err := store.TaskCreate(&models.STask{Name: name, State: &state}); err != nil {
			t.Fatal(err)
		}
		task := store.Task(name)
		if err := task.StepCreate(&models.SStep{Name: "step"}); err != nil {
			t.Fatal(err)
		}
		err := task.ClearAll()
		switch state {
		case models.StatePending, models.StateRunning, models.StatePaused:
			if !errors.Is(err, ErrTaskActive) || task.StepCount() != 1 {
				t.Errorf("allowed deletion of %s task", name)
			}
		default:
			if err != nil {
				t.Fatal(err)
			}
			if _, err := task.Get(); !errors.Is(err, ErrNotFound) {
				t.Errorf("task still present: %v", err)
			}
		}
	}
}

func TestSubmissionRollbackAndRejection(t *testing.T) {
	store := lifecycleStore(t, ":memory:")
	env := models.SEnvs{{Name: "TOKEN", Value: "value", Secret: true}}
	task := &models.STask{Name: "submission", STaskUpdate: models.STaskUpdate{State: new(models.StatePending)}}
	steps := []StepDefinition{
		{Step: &models.SStep{Name: "first"}, Env: env},
		{Step: &models.SStep{Name: "second"}, Env: models.SEnvs{{Name: ""}}},
	}
	if err := store.SaveSubmission(t.Context(), task, env, steps); err == nil {
		t.Fatal("invalid environment accepted")
	}
	for _, table := range []string{"t_task", "t_step", "t_task_env", "t_step_env"} {
		var count int
		if err := store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("rollback %s: %d, %v", table, count, err)
		}
	}
	steps[1].Env = nil
	if err := store.SaveSubmission(t.Context(), task, env, steps); err != nil {
		t.Fatal(err)
	}
	handle := store.Task(task.Name)
	if handle.StepCount() != 2 || len(handle.Env().List()) != 1 || len(handle.Step("first").Env().List()) != 1 {
		t.Fatal("incomplete submission")
	}
	rejected := task.ID
	if err := handle.DiscardSubmission(rejected); err != nil {
		t.Fatal(err)
	}
	if _, err := handle.Get(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected task still present: %v", err)
	}
	if err := store.SaveSubmission(t.Context(), task, env, steps); err != nil {
		t.Fatal(err)
	}
	if err := handle.DiscardSubmission(rejected); err != nil {
		t.Fatal(err)
	}
	if err := handle.Update(&models.STaskUpdate{State: new(models.StateRunning)}); err != nil {
		t.Fatal(err)
	}
	if err := handle.DiscardSubmission(task.ID); err != nil {
		t.Fatal(err)
	}
	if handle.StepCount() != 2 {
		t.Fatal("late cleanup deleted a replacement or claimed task")
	}
}

func TestTaskPageCountsAndPagination(t *testing.T) {
	d := lifecycleStore(t, ":memory:")
	for _, name := range []string{"job-old", "other", "job-new"} {
		if err := d.TaskCreate(&models.STask{Name: name}); err != nil {
			t.Fatal(err)
		}
		if name == "job-old" {
			continue
		}
		for i, state := range []models.State{models.StateRunning, models.StateRunning, models.StateFailed} {
			if err := d.Task(name).StepCreate(&models.SStep{Name: string(rune('a' + i)), State: &state}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		page int64
		want []string
	}{{1, []string{"job-new"}}, {2, []string{"job-old"}}, {3, nil}, {-1, []string{"job-new", "job-old"}}} {
		tasks, total, err := d.TaskPage(t.Context(), tc.page, 1, "job-")
		if err != nil || total != 2 || len(tasks) != len(tc.want) {
			t.Fatalf("page %d total=%d tasks=%v err=%v", tc.page, total, tasks, err)
		}
		for i, row := range tasks {
			if row.Name != tc.want[i] {
				t.Fatalf("page %d: %q", tc.page, row.Name)
			}
			counts := row.StepCounts
			if row.Name == "job-old" && len(counts) != 0 {
				t.Fatal("counted a nonexistent step")
			}
			if row.Name == "job-new" && (counts[models.StateRunning] != 2 || counts[models.StateFailed] != 1) {
				t.Fatalf("counts %v", counts)
			}
		}
	}
	if _, err := d.db.Exec("DROP TABLE t_step"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.TaskPage(t.Context(), 1, 10, ""); err == nil {
		t.Fatal("step query failure suppressed")
	}
}
