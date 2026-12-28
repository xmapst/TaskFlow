package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/internal/storage/models"
)

type StepDefinition struct {
	Step *models.SStep
	Env  models.SEnvs
}

// SaveSubmission commits the entire graph before a worker can claim it.
func (d *Store) SaveSubmission(ctx context.Context, task *models.STask, env models.SEnvs, steps []StepDefinition) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := insertTask(ctx, tx, task); err != nil {
			return err
		}
		owner := d.Task(task.Name)
		if err := owner.Env().insert(ctx, tx, task.ID, env); err != nil {
			return fmt.Errorf("task environment: %w", err)
		}
		for _, definition := range steps {
			step := definition.Step
			if err := insertStep(ctx, tx, task.ID, step); err != nil {
				return err
			}
			if err := owner.StepFor(step).Env().insert(ctx, tx, step.ID, definition.Env); err != nil {
				return fmt.Errorf("step %q environment: %w", step.Name, err)
			}
		}
		return nil
	})
}

// FailSubmission records a setup error before any step has started.
func (t *TaskStore) FailSubmission(id uuid.UUID, message string) error {
	now := time.Now()
	var stepErr error
	err := inTx(bg, t.db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(bg, `UPDATE t_task
			SET state = ?, message = ?, updated_at = ?, e_time = ?
			WHERE id = ? AND name = ? AND state = ?`,
			models.StateFailed, message, now, now, id, t.taskName, models.StatePending)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		// Loading t_step itself may have failed. Keep the parent diagnostic
		// even when the step table is unreadable, and report both errors.
		_, stepErr = tx.ExecContext(bg, `UPDATE t_step
			SET state = ?, code = ?, message = ?, updated_at = ?, e_time = ?
			WHERE task_id = ? AND state = ?`,
			models.StateFailed, api.ExecCodeSystemErr, message, now, now, id, models.StatePending)
		return nil
	})
	return errors.Join(err, stepErr)
}
