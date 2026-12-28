package runner

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/internal/runner/container"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

type containerOutputBackend struct {
	container.Backend
	output io.Writer
	cancel context.CancelFunc
}

func (*containerOutputBackend) Name() string                    { return "test" }
func (*containerOutputBackend) Available(context.Context) error { return nil }
func (*containerOutputBackend) OS(context.Context) (string, error) {
	return container.OSUnix, nil
}

func (b *containerOutputBackend) Run(ctx context.Context, spec container.Spec) (container.Result, error) {
	b.output = spec.Stdout
	if _, err := io.WriteString(spec.Stdout, "one\r\ntail"); err != nil {
		return container.Result{}, err
	}
	if b.cancel != nil {
		b.cancel()
		return container.Result{}, ctx.Err()
	}
	return container.Result{}, nil
}

func TestContainerLogClosesWhenRunReturns(t *testing.T) {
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
	const taskName = "container-task"
	if err := store.TaskCreate(&models.STask{Name: taskName}); err != nil {
		t.Fatal(err)
	}
	task := store.Task(taskName)

	for _, tc := range []struct {
		name   string
		cancel bool
		code   api.ExecCode
		err    error
	}{
		{name: "exited", code: api.ExecCodeSuccess},
		{name: "canceled", cancel: true, code: api.ExecCodeKilled, err: api.ErrExecKilled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &models.SStep{Name: tc.name, Kind: "container"}
			if err := task.StepCreate(row); err != nil {
				t.Fatal(err)
			}
			step := task.StepFor(row)
			backend := &containerOutputBackend{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				backend.cancel = cancel
			}
			workspace := t.TempDir()
			runner := &sContainerRunner{
				storage: step, backend: backend, workspace: workspace, image: "test",
				content: "echo output", runDir: filepath.Join(workspace, "scripts"),
			}
			if code, err := runner.Run(ctx); code != tc.code || !errors.Is(err, tc.err) {
				t.Fatalf("Run returned %v, %v", code, err)
			}
			// An attach copy may still hold the stream while it unwinds.
			if n, err := io.WriteString(backend.output, "late\n"); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
				t.Errorf("write after exit returned %d, %v", n, err)
			}
			lines, _, err := step.Log().Output(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			var content []string
			// The first line identifies the container; verify the output after it.
			if len(lines) != 0 {
				for _, line := range lines[1:] {
					content = append(content, line.Content)
				}
			}
			if !slices.Equal(content, []string{"one", "tail"}) {
				t.Errorf("got container output %q", content)
			}
		})
	}
}
