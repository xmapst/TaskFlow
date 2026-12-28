package execution

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
	"github.com/xmapst/taskflow/pkg/tunny"
)

func TestSubmissionHandoffAndDelete(t *testing.T) {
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
	h := NewHandler(store)
	var accepted bool
	var submitted string
	h.submit = func(_ context.Context, req any) error {
		msg := req.(iproto.TaskSubmission)
		submitted = msg.Name
		task := store.Task(submitted)
		row, err := task.Get()
		if err != nil || row.ID != msg.ID || row.State.OrUnknown() != models.StatePending {
			t.Fatalf("handoff: %+v, %v", row, err)
		}
		if task.StepCount() != 2 || len(task.Env().List()) != 1 || len(task.Step("run").Env().List()) != 1 {
			t.Fatal("partial graph at dispatch")
		}
		if !accepted {
			return tunny.ErrPoolBusy
		}
		return nil
	}
	body := []byte(`{"format":"yaml","content":"env:\n  - name: ROOT\n    value: top\nstep:\n  - name: setup\n    kind: mkdir\n    content: 'path: work'\n  - name: run\n    kind: mkdir\n    content: 'path: out'\n    env:\n      - name: STEP\n        value: local"}`)
	rpc := &wsrpc.Context{Context: t.Context(), Request: &wsrpc.Request{Params: body}}
	if _, err := h.callCreateTask(rpc); err == nil || wsrpc.RPCError(err).Code != wsrpc.ServerBusy {
		t.Fatalf("expected busy, got %v", err)
	}
	if _, err := store.Task(submitted).Get(); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("rejected task present: %v", err)
	}
	accepted = true
	res, err := h.callCreateTask(rpc)
	if err != nil {
		t.Fatal(err)
	}
	if res.(*iproto.STaskCreateRes).Name != submitted {
		t.Fatal("returned wrong run")
	}
	task := store.Task(submitted)
	if err := task.Update(&models.STaskUpdate{State: new(models.StateRunning)}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/task/"+submitted, nil)
	req.SetPathValue("task", submitted)
	response := httptest.NewRecorder()
	h.DeleteTask(response, req)
	var status api.Response[any]
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || status.Code != api.CodeFailed {
		t.Fatalf("delete response: %s", response.Body)
	}
	rpc.Request.Params, err = json.Marshal(map[string]string{"task": submitted})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.callDeleteTask(rpc); err == nil || wsrpc.RPCError(err).Message != storage.ErrTaskActive.Error() {
		t.Fatalf("delete active: %v", err)
	}
	page, err := h.listTasks(t.Context(), &iproto.SPageReq{Size: 1})
	if err != nil || page == nil || len(page.Tasks) != 1 || page.Tasks[0].Count != 2 {
		t.Fatalf("list after rejection: %+v %v", page, err)
	}
	if err := task.Update(&models.STaskUpdate{State: new(models.StateStopped), ETime: new(time.Now())}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.callDeleteTask(rpc); err != nil {
		t.Fatal(err)
	}
	if _, err := task.Get(); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("deleted task present: %v", err)
	}
}
