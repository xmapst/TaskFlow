package storage

import (
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/internal/storage/models"
)

// LogStore persists output for one step and supports incremental reads.
type LogStore struct {
	db    *sql.DB
	owner ref // the step's id

	lock sync.Mutex
}

// List returns the step's log lines in line order. With latestLine set it
// returns only the lines after it, at most 500.
func (l *LogStore) List(latestLine *int64) models.SStepLogs {
	query := `SELECT id, created_at, updated_at, step_id, timestamp, line, content
		FROM t_step_log WHERE step_id IN ` + l.owner.in()
	args := append([]any(nil), l.owner.args...)
	if latestLine != nil {
		// 如果 latestLine 不为空，只查询行号大于 latestLine 的日志
		query += " AND line > ?"
		args = append(args, *latestLine)
	}
	query += " ORDER BY line ASC"
	if latestLine != nil {
		query += " LIMIT 500"
	}
	res, err := collect(bg, l.db, func(s scanner) (*models.SStepLog, error) {
		var row models.SStepLog
		var content sql.NullString
		err := s.Scan(&row.ID, &row.CreatedAt, &row.UpdatedAt, &row.StepID, &row.Timestamp, &row.Line, &content)
		row.Content = content.String
		return &row, err
	}, query, args...)
	if err != nil {
		slog.Warn("list step log", slog.Any("error", err))
	}
	return res
}

func (l *LogStore) Insert(log *models.SStepLog) error {
	l.lock.Lock()
	defer l.lock.Unlock()
	return inTx(bg, l.db, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(bg, l.owner.query+" LIMIT 1", l.owner.args...).Scan(&log.StepID); err != nil {
			return err
		}
		var count int64
		if err := tx.QueryRowContext(bg, "SELECT COUNT(*) FROM t_step_log WHERE step_id = ?", log.StepID).Scan(&count); err != nil {
			return err
		}
		now := time.Now()
		log.ID, log.CreatedAt, log.UpdatedAt = uuid.NewV7(), now, now
		log.Line = &count
		_, err := tx.ExecContext(bg, `INSERT INTO t_step_log
			(id, created_at, updated_at, step_id, timestamp, line, content) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			log.ID, log.CreatedAt, log.UpdatedAt, log.StepID, log.Timestamp, count, log.Content)
		return err
	})
}

func (l *LogStore) Write(contents ...string) {
	if err := l.Insert(&models.SStepLog{
		Timestamp: time.Now().UnixNano(),
		Content:   strings.Join(contents, " "),
	}); err != nil {
		slog.Warn(
			"operation warning",
			slog.Any("error", err),
		)
	}
}

func (l *LogStore) Writef(format string, args ...any) {
	l.Write(fmt.Sprintf(format, args...))
}

func (l *LogStore) RemoveAll() error {
	_, err := l.db.ExecContext(bg, "DELETE FROM t_step_log WHERE step_id IN "+l.owner.in(), l.owner.args...)
	return err
}
