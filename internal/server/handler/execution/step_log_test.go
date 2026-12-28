package execution

import (
	"database/sql"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

func setupStepLog(t *testing.T) (*Handler, *sql.DB, *storage.StepStore) {
	t.Helper()
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	store, err := storage.New(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TaskCreate(&models.STask{Name: "task"}); err != nil {
		t.Fatal(err)
	}
	task := store.Task("task")
	if err := task.StepCreate(&models.SStep{Name: "step", State: new(models.StateFailed)}); err != nil {
		t.Fatal(err)
	}
	return NewHandler(store), db, task.Step("step")
}

func TestStepLogPages(t *testing.T) {
	h, db, step := setupStepLog(t)
	log := step.Log()
	appendLine := func(text string) {
		t.Helper()
		if err := log.Insert(&models.SStepLog{Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	for range 250 {
		appendLine(api.ExecConsoleStart)
		appendLine(api.ExecConsoleDone)
	}
	for range 500 {
		appendLine("line")
	}
	appendLine(api.ExecConsoleDone)
	appendLine(api.ExecConsoleStart)
	appendLine("last")
	appendLine(api.ExecConsoleDone)

	first, err := h.readStepLog(t.Context(), "task", "step", new(int64(-1)))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Data) != 500 || first.Data[0].Line != 500 || *first.NextOffset != 999 || *first.Done {
		t.Fatalf("first page: got %d lines, offset %v, done %v", len(first.Data), first.NextOffset, first.Done)
	}
	last, err := h.readStepLog(t.Context(), "task", "step", first.NextOffset)
	if err != nil {
		t.Fatal(err)
	}
	if last.Code != api.CodeFailed || len(last.Data) != 1 || last.Data[0].Content != "last" || *last.NextOffset != 1002 || !*last.Done {
		t.Fatalf("second page: %+v", last)
	}
	empty, err := h.readStepLog(t.Context(), "task", "step", last.NextOffset)
	if err != nil || len(empty.Data) != 0 || *empty.NextOffset != 1002 || !*empty.Done {
		t.Fatalf("drained page: %+v, %v", empty, err)
	}
	snapshot, err := h.readStepLog(t.Context(), "task", "step", nil)
	if err != nil || len(snapshot.Data) != 501 || snapshot.Done != nil || snapshot.NextOffset != nil {
		t.Fatalf("snapshot: %+v, %v", snapshot, err)
	}

	// Leave a hole to verify that appending uses the last line, not the row count.
	if _, err := db.Exec("DELETE FROM t_step_log WHERE line = 0"); err != nil {
		t.Fatal(err)
	}
	appendLine("after gap")
	if err := step.Update(&models.SStepUpdate{State: new(models.StateRunning)}); err != nil {
		t.Fatal(err)
	}
	running, err := h.readStepLog(t.Context(), "task", "step", last.NextOffset)
	if err != nil || len(running.Data) != 1 || *running.NextOffset != 1004 || *running.Done {
		t.Fatalf("running page: %+v, %v", running, err)
	}
}

func TestStepLogReadFailure(t *testing.T) {
	h, db, _ := setupStepLog(t)
	rpc := &wsrpc.Context{Context: t.Context(), Request: &wsrpc.Request{
		Params: []byte(`{"task":"task","step":"step","offset":-1}`),
	}}
	req := httptest.NewRequest("GET", "/?offset=-1", nil)
	req.SetPathValue("task", "task")
	req.SetPathValue("step", "step")
	ok := httptest.NewRecorder()
	h.GetStepLog(ok, req)
	var page iproto.SStepLogPageRes
	if err := json.Unmarshal(ok.Body.Bytes(), &page); err != nil || page.Code != api.CodeFailed || !*page.Done || *page.NextOffset != -1 {
		t.Fatalf("terminal empty page: %s, %v", ok.Body, err)
	}
	if _, err := db.Exec("DROP TABLE t_step_log"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.rpcStepLog(rpc); err == nil {
		t.Fatal("step.log returned a successful page after a query failure")
	}
	failed := httptest.NewRecorder()
	h.GetStepLog(failed, req)
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("failed log read: HTTP %d, body %s", failed.Code, failed.Body)
	}
}

func TestStepLogAvailableDuringPauseAndRetry(t *testing.T) {
	h, _, step := setupStepLog(t)
	if err := step.Log().Insert(&models.SStepLog{Content: "output from last attempt"}); err != nil {
		t.Fatal(err)
	}
	for _, state := range []models.State{models.StatePaused, models.StatePending} {
		if err := step.Update(&models.SStepUpdate{State: &state}); err != nil {
			t.Fatal(err)
		}
		page, err := h.readStepLog(t.Context(), "task", "step", new(int64(-1)))
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Data) != 1 || page.Data[0].Content != "output from last attempt" || *page.NextOffset != 0 || *page.Done {
			t.Errorf("%v increment: %+v", state, page)
		}
		snapshot, err := h.readStepLog(t.Context(), "task", "step", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.Data) != 1 || snapshot.Data[0].Content != "output from last attempt" {
			t.Errorf("%v snapshot: %+v", state, snapshot)
		}
	}
}
