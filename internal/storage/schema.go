package storage

import (
	"context"
	"database/sql"
)

// schema creates the tables and indexes. Every statement is idempotent, so it
// can run on every start.
var schema = []string{
	`CREATE TABLE IF NOT EXISTS t_task (
		id         text PRIMARY KEY,
		created_at datetime,
		updated_at datetime,
		name       text    NOT NULL,
		workdir    text    NOT NULL,
		timeout    integer NOT NULL DEFAULT 86400000000000,
		cleanup    numeric NOT NULL DEFAULT 0,
		message    text,
		state      integer NOT NULL DEFAULT 0,
		old_state  integer NOT NULL DEFAULT 0,
		s_time     datetime,
		e_time     datetime
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_t_task_name ON t_task (name)`,
	`CREATE INDEX IF NOT EXISTS idx_t_task_order ON t_task (created_at, id)`,
	`CREATE INDEX IF NOT EXISTS idx_t_task_state ON t_task (state)`,
	`CREATE INDEX IF NOT EXISTS idx_t_task_old_state ON t_task (old_state)`,

	`CREATE TABLE IF NOT EXISTS t_step (
		id           text PRIMARY KEY,
		created_at   datetime,
		updated_at   datetime,
		task_id      text    NOT NULL,
		name         text    NOT NULL,
		"desc"       text,
		kind         text    NOT NULL,
		content      text,
		options      json,
		routing      json,
		retry_policy json,
		timeout      integer NOT NULL DEFAULT 86400000000000,
		message      text,
		state        integer NOT NULL DEFAULT 0,
		old_state    integer NOT NULL DEFAULT 0,
		code         integer NOT NULL DEFAULT 0,
		s_time       datetime,
		e_time       datetime,
		CONSTRAINT fk_t_step_task FOREIGN KEY (task_id) REFERENCES t_task (id) ON DELETE CASCADE
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_task_id_step_name ON t_step (task_id, name)`,
	`CREATE INDEX IF NOT EXISTS idx_t_step_kind ON t_step (kind)`,
	`CREATE INDEX IF NOT EXISTS idx_t_step_state ON t_step (state)`,
	`CREATE INDEX IF NOT EXISTS idx_t_step_old_state ON t_step (old_state)`,
	`CREATE INDEX IF NOT EXISTS idx_t_step_code ON t_step (code)`,

	`CREATE TABLE IF NOT EXISTS t_task_env (
		id         text PRIMARY KEY,
		created_at datetime,
		updated_at datetime,
		task_id    text    NOT NULL,
		name       text    NOT NULL,
		value      text,
		secret     numeric NOT NULL DEFAULT 0,
		CONSTRAINT fk_t_task_env_task FOREIGN KEY (task_id) REFERENCES t_task (id) ON DELETE CASCADE
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_t_task_env_owner_name ON t_task_env (task_id, name)`,

	`CREATE TABLE IF NOT EXISTS t_step_env (
		id         text PRIMARY KEY,
		created_at datetime,
		updated_at datetime,
		step_id    text    NOT NULL,
		name       text    NOT NULL,
		value      text,
		secret     numeric NOT NULL DEFAULT 0,
		CONSTRAINT fk_t_step_env_step FOREIGN KEY (step_id) REFERENCES t_step (id) ON DELETE CASCADE
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_t_step_env_owner_name ON t_step_env (step_id, name)`,

	`CREATE TABLE IF NOT EXISTS t_step_log (
		id         text PRIMARY KEY,
		created_at datetime,
		updated_at datetime,
		step_id    text    NOT NULL,
		timestamp  integer NOT NULL,
		line       integer NOT NULL,
		content    text,
		CONSTRAINT fk_t_step_log_step FOREIGN KEY (step_id) REFERENCES t_step (id) ON DELETE CASCADE
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_step_log_line ON t_step_log (step_id, line)`,

	`CREATE TABLE IF NOT EXISTS t_replay (
		id         text PRIMARY KEY,
		created_at datetime,
		updated_at datetime,
		date       text    NOT NULL,
		replay_id  text    NOT NULL,
		file_path  text    NOT NULL,
		size       integer NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_t_replay_replay_id ON t_replay (replay_id)`,
	`CREATE INDEX IF NOT EXISTS idx_replay_order ON t_replay (date, replay_id)`,
}

func (d *Store) migrate(ctx context.Context) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		for _, stmt := range schema {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
}
