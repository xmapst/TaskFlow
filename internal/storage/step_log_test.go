package storage

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/xmapst/taskflow/internal/storage/models"
)

func TestLogAppendAcrossConnections(t *testing.T) {
	store := lifecycleStore(t, filepath.Join(t.TempDir(), "logs.db"))
	store.db.SetMaxOpenConns(4)
	if err := store.TaskCreate(&models.STask{Name: "task"}); err != nil {
		t.Fatal(err)
	}
	task := store.Task("task")
	row := &models.SStep{Name: "step", Kind: "xexec"}
	if err := task.StepCreate(row); err != nil {
		t.Fatal(err)
	}

	const (
		writers = 4
		perRun  = 50
	)
	start := make(chan struct{})
	results := make(chan error, writers)
	for i := range writers {
		log := task.StepFor(row).Log()
		if i%2 == 0 {
			log = task.Step(row.Name).Log()
		}
		go func() {
			<-start
			for range perRun {
				entry := &models.SStepLog{Content: "line"}
				if err := log.Insert(entry); err != nil {
					results <- err
					return
				}
				if entry.Line == nil || entry.StepID != row.ID || entry.CreatedAt.IsZero() {
					results <- errors.New("insert did not populate log entry")
					return
				}
			}
			results <- nil
		}()
	}
	close(start)
	for range writers {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	log := task.StepFor(row).Log()
	lines, _, err := log.Output(t.Context(), nil)
	if err != nil || len(lines) != writers*perRun {
		t.Fatalf("log includes %d lines, err %v", len(lines), err)
	}
	for i, line := range lines {
		if line.Line != int64(i) {
			t.Fatalf("entry %d has line %d", i, line.Line)
		}
	}
	if err := task.Step(row.Name).Remove(); err != nil {
		t.Fatal(err)
	}
	if err := log.Insert(&models.SStepLog{Content: "stale"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale log writer: %v", err)
	}
}
