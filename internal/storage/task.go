package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/internal/storage/models"
)

// TaskStore scopes persistence operations to one task name.
type TaskStore struct {
	db       *sql.DB
	taskName string
}

func (t *TaskStore) Name() string {
	return t.taskName
}

func (t *TaskStore) ClearAll() error {
	return t.Remove() // Foreign keys cascade to steps, environments and logs.
}

func (t *TaskStore) ids() ref {
	return ref{query: "SELECT id FROM t_task WHERE name = ?", args: []any{t.taskName}}
}

func (t *TaskStore) Remove() error {
	row, err := t.Get()
	if errors.Is(err, ErrNotFound) {
		return ErrTaskNotFound
	}
	if err != nil {
		return err
	}
	result, err := t.db.ExecContext(bg, `DELETE FROM t_task WHERE id = ? AND state IN (?, ?, ?)`,
		row.ID, models.StateStopped, models.StateFailed, models.StateSkipped)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrTaskActive
	}
	return nil
}

// DiscardSubmission compensates a rejected handoff. A stale rejection cannot
// delete a replacement or work already started by a worker.
func (t *TaskStore) DiscardSubmission(id uuid.UUID) error {
	_, err := t.db.ExecContext(bg, "DELETE FROM t_task WHERE id = ? AND name = ? AND state = ?", id, t.taskName, models.StatePending)
	return err
}

func (t *TaskStore) State() (models.State, error) {
	return scalar[models.State](bg, t.db, "SELECT state FROM t_task WHERE name = ?", t.taskName)
}

func (t *TaskStore) Env() *EnvStore {
	return &EnvStore{db: t.db, table: "t_task_env", ownerColumn: "task_id", owner: t.ids()}
}

func (t *TaskStore) Timeout() (time.Duration, error) {
	return scalar[time.Duration](bg, t.db, "SELECT timeout FROM t_task WHERE name = ?", t.taskName)
}

var ErrTaskActive = errors.New("task is active or has changed; stop it before deleting")

// ErrTaskNotFound indicates that no persisted task has the requested name.
var ErrTaskNotFound = errors.New("task does not exist")

// Workspace returns the task's persisted relative workdir, not its API name.
func (t *TaskStore) Workspace(ctx context.Context) (string, error) {
	var workdir string
	err := t.db.QueryRowContext(ctx, "SELECT workdir FROM t_task WHERE name = ? LIMIT 1", t.taskName).Scan(&workdir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrTaskNotFound
	}
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(workdir) || filepath.Clean(workdir) == "." {
		return "", errors.New("invalid task workdir")
	}
	return filepath.Clean(workdir), nil
}

// Get returns the task row, or ErrNotFound when the task does not exist.
func (t *TaskStore) Get() (*models.STask, error) {
	return t.GetContext(bg)
}

func (t *TaskStore) GetContext(ctx context.Context) (*models.STask, error) {
	var res models.STask
	var message sql.NullString
	err := t.db.QueryRowContext(ctx, `SELECT id, created_at, updated_at, name, workdir, timeout, cleanup,
		message, state, old_state, s_time, e_time FROM t_task WHERE name = ? LIMIT 1`, t.taskName).
		Scan(&res.ID, &res.CreatedAt, &res.UpdatedAt, &res.Name, &res.Workdir, &res.Timeout, &res.Cleanup,
			&message, &res.State, &res.OldState, &res.STime, &res.ETime)
	if err != nil {
		return nil, err
	}
	res.Message = message.String
	return &res, nil
}

// Update writes the fields of value that are set: a non-empty Message and the
// non-nil pointers.
func (t *TaskStore) Update(value *models.STaskUpdate) error {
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
	return set.exec(bg, t.db, "t_task", "name = ?", t.taskName)
}

func (t *TaskStore) Step(name string) *StepStore {
	return &StepStore{db: t.db, taskName: t.taskName, stepName: name}
}

func (t *TaskStore) StepFor(row *models.SStep) *StepStore {
	return &StepStore{
		db:       t.db,
		taskName: t.taskName,
		stepName: row.Name,
		taskID:   row.TaskID,
		stepID:   row.ID,
	}
}

func (t *TaskStore) StepCreate(step *models.SStep) error {
	owner := t.ids()
	var taskID uuid.UUID
	if err := t.db.QueryRowContext(bg, owner.query+" LIMIT 1", owner.args...).Scan(&taskID); err != nil {
		return fmt.Errorf("find task for step %q: %w", step.Name, err)
	}
	return insertStep(bg, t.db, taskID, step)
}

func insertStep(ctx context.Context, q queryer, taskID uuid.UUID, step *models.SStep) error {
	now := time.Now()
	step.ID, step.CreatedAt, step.UpdatedAt, step.TaskID = uuid.NewV7(), now, now, taskID
	if step.Timeout == 0 {
		step.Timeout = defaultTimeout
	}
	if step.State == nil {
		step.State = new(models.StateStopped)
	}
	if step.OldState == nil {
		step.OldState = new(models.StateStopped)
	}
	code := int64(0)
	if step.Code != nil {
		code = step.Code.Int64()
	}
	_, err := q.ExecContext(ctx, `INSERT INTO t_step
		(id, created_at, updated_at, task_id, name, "desc", kind, content, options, routing, retry_policy,
		 timeout, message, state, old_state, code, s_time, e_time)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		step.ID, step.CreatedAt, step.UpdatedAt, step.TaskID, step.Name, step.Desc, step.Kind, step.Content,
		step.Options, step.Routing, step.RetryPolicy, int64(step.Timeout), step.Message,
		*step.State, *step.OldState, code, step.STime, step.ETime)
	if err != nil {
		return fmt.Errorf("save step %q: %w", step.Name, err)
	}
	return nil
}

func (t *TaskStore) StepCount() (res int64) {
	owner := t.ids()
	_ = t.db.QueryRowContext(bg, "SELECT COUNT(*) FROM t_step WHERE task_id IN "+owner.in(), owner.args...).Scan(&res)
	return
}

// stepFilter returns the WHERE clause and arguments selecting this task's
// steps, narrowed by a LIKE pattern on the name when str is set.
func (t *TaskStore) stepFilter(str string) (string, []any) {
	owner := t.ids()
	where, args := "task_id IN "+owner.in(), owner.args
	if str != "" {
		where, args = where+" AND name LIKE ?", append(args, str)
	}
	return where, args
}

func (t *TaskStore) StepNameList(str string) []string {
	where, args := t.stepFilter(str)
	res, _ := collect(bg, t.db, func(s scanner) (string, error) {
		var name string
		return name, s.Scan(&name)
	}, "SELECT name FROM t_step WHERE "+where, args...)
	return res
}

func (t *TaskStore) StepCounts(ctx context.Context) (map[models.State]int64, error) {
	owner := t.ids()
	rows, err := t.db.QueryContext(ctx, "SELECT state,COUNT(*) FROM t_step WHERE task_id IN "+owner.in()+" GROUP BY state", owner.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[models.State]int64)
	for rows.Next() {
		var state models.State
		var count int64
		if err := rows.Scan(&state, &count); err != nil {
			return nil, err
		}
		counts[state] = count
	}
	return counts, rows.Err()
}

func (t *TaskStore) LoadSteps(str string) (models.SSteps, error) {
	return t.LoadStepsContext(bg, str)
}

func (t *TaskStore) LoadStepsContext(ctx context.Context, str string) (models.SSteps, error) {
	where, args := t.stepFilter(str)
	return collect(ctx, t.db, scanStep, "SELECT "+stepColumns+" FROM t_step WHERE "+where+" ORDER BY id ASC", args...)
}
