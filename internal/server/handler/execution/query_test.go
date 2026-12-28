package execution

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/wsrpc"
)

func TestExecutionQueriesDistinguishMissingFromUnavailable(t *testing.T) {
	h, db, _ := setupStepLog(t)
	for _, query := range []struct {
		name    string
		missing string
		http    http.HandlerFunc
		rpc     wsrpc.Handler
	}{
		{"task.get", `{"task":"missing"}`, h.GetTask, h.rpcGetTask},
		{"step.get", `{"task":"task","step":"missing"}`, h.GetStep, h.rpcGetStep},
		{"step.list", `{"task":"missing"}`, h.ListSteps, h.rpcListSteps},
	} {
		t.Run(query.name, func(t *testing.T) {
			assertCode := func(params []byte, expected api.Code) {
				t.Helper()
				rpc := &wsrpc.Context{Context: t.Context(), Request: &wsrpc.Request{Params: params}}
				result, err := query.rpc(rpc)
				if err != nil {
					t.Fatal(err)
				}
				body, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				var response api.Response[any]
				if err := json.Unmarshal(body, &response); err != nil || response.Code != expected || response.Data != nil {
					t.Fatalf("RPC response %s: want code %d with no data, err %v", body, expected, err)
				}

				var target streamTarget
				if err := json.Unmarshal(params, &target); err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.SetPathValue("task", target.Task)
				req.SetPathValue("step", target.Step)
				out := httptest.NewRecorder()
				query.http(out, req)
				if err := json.Unmarshal(out.Body.Bytes(), &response); err != nil || response.Code != expected || response.Data != nil {
					t.Fatalf("HTTP response %s: want code %d with no data, err %v", out.Body, expected, err)
				}
			}
			assertCode([]byte(query.missing), api.CodeNoData)
			// A read failure for a real row must allow clients to retry.
			if _, err := db.Exec("ALTER TABLE t_task RENAME TO unavailable"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := db.Exec("ALTER TABLE unavailable RENAME TO t_task"); err != nil {
					t.Error(err)
				}
			})
			assertCode([]byte(`{"task":"task","step":"step"}`), api.CodeFailed)
		})
	}
}
