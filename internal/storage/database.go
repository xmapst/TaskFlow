package storage

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"uuid"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/internal/storage/models"
)

var bg = context.Background()

// defaultTimeout is stored when a task or step is created without a timeout.
const defaultTimeout = 24 * time.Hour

// Store provides database-level operations and scoped persistence handles.
type Store struct {
	db *sql.DB
}

// SQLiteDSN adds the application's SQLite defaults for the modernc driver:
// tuning pragmas, foreign keys on every connection, and time.Time handling for
// datetime columns. It leaves URI options such as mode/cache intact, and
// explicit settings in the supplied DSN take precedence.
func SQLiteDSN(dsn string) string {
	name, options, _ := strings.Cut(dsn, "?")
	params, _ := url.ParseQuery(options) // the driver reports malformed queries
	defaults := make(url.Values)
	for _, option := range []struct{ name, value, shorthand, alias string }{
		{"busy_timeout", "5000", "_busy_timeout", "_timeout"},
		{"journal_mode", "WAL", "_journal_mode", "_journal"},
		{"synchronous", "NORMAL", "_synchronous", "_sync"},
		{"journal_size_limit", "104857600", "", ""},
		{"cache_size", "-8000", "", ""},
		{"mmap_size", "134217728", "", ""},
		{"temp_store", "MEMORY", "", ""},
		{"locking_mode", "NORMAL", "", ""},
		{"cache_spill", "ON", "", ""},
		{"foreign_keys", "ON", "_foreign_keys", "_fk"},
	} {
		if option.shorthand != "" && (params.Has(option.shorthand) || params.Has(option.alias)) {
			continue
		}
		// Modernc may reorder _pragma values, so do not send competing
		// settings and rely on a specific execution order.
		explicit := false
		for _, pragma := range params["_pragma"] {
			if strings.Contains(strings.ToLower(pragma), option.name) {
				explicit = true
				break
			}
		}
		if !explicit {
			defaults.Add("_pragma", option.name+"("+option.value+")")
		}
	}
	// Scan datetime columns into time.Time, and write times in the format
	// SQLite's own date functions understand.
	if !params.Has("_texttotime") {
		defaults.Set("_texttotime", "1")
	}
	if !params.Has("_time_format") {
		defaults.Set("_time_format", "sqlite")
	}
	if len(defaults) == 0 {
		return dsn
	}
	result := name + "?" + defaults.Encode()
	if options != "" {
		result += "&" + options
	}
	return result
}

// Open opens the SQLite database at file with SQLiteDSN applied. The caller
// owns the pool and sets its size.
func Open(file string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", SQLiteDSN(file))
	if err != nil {
		return nil, err
	}
	if err = db.PingContext(bg); err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	return db, nil
}

func (d *Store) checkSQLite() error {
	var foreignKeys int
	if err := d.db.QueryRowContext(bg, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		return fmt.Errorf("storage: check SQLite foreign_keys: %w", err)
	}
	if foreignKeys != 1 {
		return fmt.Errorf("storage: SQLite foreign_keys is disabled; enable it on every connection")
	}
	return nil
}

func (d *Store) Name() string {
	return "sqlite"
}

// FixDatabase recovers interrupted work. The caller must exclusively own the database.
func (d *Store) FixDatabase() error {
	const message = "execution failed due to system error"
	interrupted := []any{models.StatePending, models.StateRunning, models.StatePaused}
	marks := placeholders(len(interrupted))
	now := time.Now()
	return d.inTx(bg, func(tx *sql.Tx) error {
		// Older releases could leave pending steps under an already failed parent.
		args := append([]any{models.StateFailed, api.ExecCodeSystemErr, message, now, now}, interrupted...)
		if _, err := tx.ExecContext(bg, `UPDATE t_step SET state = ?, code = ?, message = ?, updated_at = ?, e_time = ?
			WHERE state IN (`+marks+`)`, args...); err != nil {
			return err
		}
		args = append([]any{models.StateFailed, message, now, now}, interrupted...)
		_, err := tx.ExecContext(bg, `UPDATE t_task SET state = ?, message = ?, updated_at = ?, e_time = ?
			WHERE state IN (`+marks+`)`, args...)
		return err
	})
}

func (d *Store) Task(name string) *TaskStore {
	return &TaskStore{
		db:       d.db,
		taskName: name,
	}
}

func (d *Store) TaskCreate(task *models.STask) error {
	return insertTask(bg, d.db, task)
}

func insertTask(ctx context.Context, q queryer, task *models.STask) error {
	now := time.Now()
	task.ID, task.CreatedAt, task.UpdatedAt = uuid.NewV7(), now, now
	if task.Timeout == 0 {
		task.Timeout = defaultTimeout
	}
	if task.State == nil {
		task.State = new(models.StateStopped)
	}
	if task.OldState == nil {
		task.OldState = new(models.StateStopped)
	}
	_, err := q.ExecContext(ctx, `INSERT INTO t_task
		(id, created_at, updated_at, name, workdir, timeout, cleanup, message, state, old_state, s_time, e_time)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		task.ID, task.CreatedAt, task.UpdatedAt, task.Name, task.Workdir, int64(task.Timeout), task.Cleanup,
		task.Message, *task.State, *task.OldState, task.STime, task.ETime)
	if err != nil {
		return fmt.Errorf("save task %s error: %w", task.Name, err)
	}
	return nil
}

func (d *Store) ReplayCreate(replay *models.SReplay) error {
	now := time.Now()
	replay.ID, replay.CreatedAt, replay.UpdatedAt = uuid.NewV7(), now, now
	_, err := d.db.ExecContext(bg, `INSERT INTO t_replay
		(id, created_at, updated_at, date, replay_id, file_path, size) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		replay.ID, replay.CreatedAt, replay.UpdatedAt, replay.Date, replay.ReplayID, replay.FilePath, replay.Size)
	return err
}

// ReplayImport records recordings found on disk, skipping ones already known.
func (d *Store) ReplayImport(rows []models.SReplay) error {
	if len(rows) == 0 {
		return nil
	}
	return d.inTx(bg, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(bg, `INSERT INTO t_replay
			(id, created_at, updated_at, date, replay_id, file_path, size) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (replay_id) DO NOTHING`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		now := time.Now()
		for _, row := range rows {
			if _, err = stmt.ExecContext(bg, uuid.NewV7(), now, now, row.Date, row.ReplayID, row.FilePath, row.Size); err != nil {
				return err
			}
		}
		return nil
	})
}

const replayColumns = "id, created_at, updated_at, date, replay_id, file_path, size"

func (d *Store) scanReplay(s scanner) (row models.SReplay, err error) {
	err = s.Scan(&row.ID, &row.CreatedAt, &row.UpdatedAt, &row.Date, &row.ReplayID, &row.FilePath, &row.Size)
	return
}

// ReplayGet returns the recording with the given id, or ErrNotFound.
func (d *Store) ReplayGet(id string) (models.SReplay, error) {
	return d.scanReplay(d.db.QueryRowContext(bg, "SELECT "+replayColumns+" FROM t_replay WHERE replay_id = ? LIMIT 1", id))
}

func (d *Store) ReplayList(offset, limit int64) (result []models.SReplay, total int64, err error) {
	err = d.inTx(bg, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(bg, "SELECT COUNT(*) FROM t_replay").Scan(&total); err != nil {
			return err
		}
		if offset >= total {
			return nil
		}
		result, err = collect(bg, tx, d.scanReplay,
			"SELECT "+replayColumns+" FROM t_replay ORDER BY date DESC, replay_id DESC LIMIT ? OFFSET ?", limit, offset)
		return err
	})
	return
}

func (d *Store) TaskCount(state models.State) (res int64) {
	query, args := "SELECT COUNT(*) FROM t_task", []any(nil)
	if state != models.StateAll {
		query, args = query+" WHERE state = ?", []any{state}
	}
	if err := d.db.QueryRowContext(bg, query, args...).Scan(&res); err != nil {
		slog.Error("count tasks", slog.Any("error", err))
	}
	return
}

type TaskSummary struct {
	models.STask
	StepCounts map[models.State]int64
}

// TaskPage reads the count and the step totals from one snapshot. Paginate
// tasks before joining steps so a large DAG never displaces another task.
func (d *Store) TaskPage(ctx context.Context, page, size int64, prefix string) ([]TaskSummary, int64, error) {
	var where string
	var args []any
	if prefix != "" {
		where, args = " WHERE name LIKE ?", []any{prefix + "%"}
	}
	var total int64
	var tasks []TaskSummary
	err := d.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM t_task"+where, args...).Scan(&total); err != nil {
			return err
		}
		query := "SELECT id,created_at,name,state,cleanup,message,s_time,e_time FROM t_task" + where + " ORDER BY created_at DESC, id DESC"
		if limit, offset, all := models.PageBounds(page, size); !all {
			query += " LIMIT ? OFFSET ?"
			args = append(args, limit, offset)
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.id,p.name,p.state,p.cleanup,p.message,p.s_time,p.e_time,s.state,COUNT(s.state)
			FROM (`+query+`) p LEFT JOIN t_step s ON s.task_id = p.id
			GROUP BY p.id, s.state ORDER BY p.created_at DESC, p.id DESC`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var task TaskSummary
			var message sql.NullString
			var state sql.NullInt64
			var count int64
			if err := rows.Scan(&task.ID, &task.Name, &task.State, &task.Cleanup, &message, &task.STime, &task.ETime, &state, &count); err != nil {
				return err
			}
			if len(tasks) == 0 || tasks[len(tasks)-1].ID != task.ID {
				task.Message = message.String
				task.StepCounts = make(map[models.State]int64)
				tasks = append(tasks, task)
			}
			if state.Valid {
				tasks[len(tasks)-1].StepCounts[models.State(state.Int64)] = count
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, err
	}
	return tasks, total, nil
}
