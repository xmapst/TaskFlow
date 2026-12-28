package storage

import (
	"context"
	"database/sql"
	"sync"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/storage/models"
)

// StepStore scopes persistence operations to one step within a task.
type StepStore struct {
	db       *sql.DB
	taskName string
	stepName string
	taskID   uuid.UUID
	stepID   uuid.UUID
	log      *LogStore
	logOnce  sync.Once
}

const stepColumns = `id, created_at, updated_at, task_id, name, "desc", kind, content, options, routing,
	retry_policy, timeout, message, state, old_state, code, s_time, e_time`

func scanStep(s scanner) (*models.SStep, error) {
	var step models.SStep
	var desc, content, message sql.NullString
	err := s.Scan(&step.ID, &step.CreatedAt, &step.UpdatedAt, &step.TaskID, &step.Name, &desc, &step.Kind, &content,
		&step.Options, &step.Routing, &step.RetryPolicy, &step.Timeout, &message,
		&step.State, &step.OldState, &step.Code, &step.STime, &step.ETime)
	step.Desc, step.Content, step.Message = desc.String, content.String, message.String
	return &step, err
}

func (s *StepStore) Name() string {
	return s.stepName
}

// where selects this step's row in t_step.
func (s *StepStore) where() (string, []any) {
	if s.stepID != (uuid.UUID{}) {
		return "id = ? AND task_id = ?", []any{s.stepID, s.taskID}
	}
	task := &TaskStore{db: s.db, taskName: s.taskName}
	owner := task.ids()
	return "task_id IN " + owner.in() + " AND name = ?", append(owner.args, s.stepName)
}

func (s *StepStore) ids() ref {
	where, args := s.where()
	return ref{query: "SELECT id FROM t_step WHERE " + where, args: args}
}

func (s *StepStore) ClearAll() error { return s.Remove() }

func (s *StepStore) Remove() error {
	where, args := s.where()
	_, err := s.db.ExecContext(bg, "DELETE FROM t_step WHERE "+where, args...)
	return err
}

// column reads one column of this step. A missing step yields the zero value.
func (s *StepStore) column[T any](name string) (T, error) {
	where, args := s.where()
	return scalar[T](bg, s.db, "SELECT "+name+" FROM t_step WHERE "+where+" LIMIT 1", args...)
}

func (s *StepStore) State() (models.State, error) { return s.column[models.State]("state") }

func (s *StepStore) Env() *EnvStore {
	return &EnvStore{db: s.db, table: "t_step_env", ownerColumn: "step_id", owner: s.ids()}
}

func (s *StepStore) TaskName() string {
	return s.taskName
}

func (s *StepStore) Timeout() (time.Duration, error) { return s.column[time.Duration]("timeout") }

func (s *StepStore) Kind() (string, error) { return s.column[string]("kind") }

func (s *StepStore) Options() (iproto.SStepOptions, error) {
	raw, err := s.column[models.JSON]("options")
	return iproto.SStepOptions(raw), err
}

func (s *StepStore) Content() (string, error) {
	content, err := s.column[sql.NullString]("content")
	return content.String, err
}

func (s *StepStore) RetryPolicy() (*iproto.SRetryPolicy, error) {
	policy, err := s.column[models.JSONType[*iproto.SRetryPolicy]]("retry_policy")
	return policy.Data(), err
}

// Get returns the step row, or ErrNotFound when the step does not exist.
func (s *StepStore) Get() (*models.SStep, error) {
	return s.GetContext(bg)
}

func (s *StepStore) GetContext(ctx context.Context) (*models.SStep, error) {
	where, args := s.where()
	return scanStep(s.db.QueryRowContext(ctx, "SELECT "+stepColumns+" FROM t_step WHERE "+where+" LIMIT 1", args...))
}

// Update writes the fields of value that are set: a non-empty Message and the
// non-nil pointers.
func (s *StepStore) Update(value *models.SStepUpdate) error {
	if value == nil {
		return nil
	}
	var set setClause
	if value.Message != "" {
		set.set("message", value.Message)
	}
	if value.State != nil {
		set.set("state", *value.State)
	}
	if value.OldState != nil {
		set.set("old_state", *value.OldState)
	}
	if value.Code != nil {
		set.set("code", value.Code.Int64())
	}
	if value.STime != nil {
		set.set("s_time", *value.STime)
	}
	if value.ETime != nil {
		set.set("e_time", *value.ETime)
	}
	if len(set.cols) == 0 {
		return nil
	}
	set.set("updated_at", time.Now())
	where, args := s.where()
	return set.exec(bg, s.db, "t_step", where, args...)
}

func (s *StepStore) GlobalEnv() *EnvStore {
	if s.taskID != (uuid.UUID{}) {
		owner := ref{query: "SELECT id FROM t_task WHERE id = ?", args: []any{s.taskID}}
		return &EnvStore{db: s.db, table: "t_task_env", ownerColumn: "task_id", owner: owner}
	}
	task := &TaskStore{db: s.db, taskName: s.taskName}
	return task.Env()
}

func (s *StepStore) Log() *LogStore {
	s.logOnce.Do(func() { s.log = &LogStore{db: s.db, owner: s.ids()} })
	return s.log
}
