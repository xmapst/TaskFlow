package storage

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/storage/models"
)

// LogStore persists output for one step and supports incremental reads.
type LogStore struct {
	db    *sql.DB
	owner ref // the step's id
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

// Output returns the visible lines after offset, or the full snapshot if nil.
// Filter attempt boundaries before limiting so a page of retries cannot hide
// later output from clients that advance by the last visible line.
func (l *LogStore) Output(ctx context.Context, offset *int64) (iproto.SStepLogsRes, bool, error) {
	const pageSize = 500
	query := `SELECT timestamp, line, COALESCE(content, '')
		FROM t_step_log WHERE step_id IN ` + l.owner.in() + ` AND (content IS NULL OR content NOT IN (?, ?))`
	args := append([]any(nil), l.owner.args...)
	args = append(args, api.ExecConsoleStart, api.ExecConsoleDone)
	if offset != nil {
		query += " AND line > ?"
		args = append(args, *offset)
	}
	query += " ORDER BY line ASC"
	if offset != nil {
		query += " LIMIT ?"
		args = append(args, pageSize+1)
	}
	lines, err := collect(ctx, l.db, func(s scanner) (*iproto.SStepLogRes, error) {
		var row iproto.SStepLogRes
		return &row, s.Scan(&row.Timestamp, &row.Line, &row.Content)
	}, query, args...)
	if err != nil {
		return nil, false, err
	}
	if offset != nil && len(lines) > pageSize {
		return lines[:pageSize], true, nil
	}
	return lines, false, nil
}

func (l *LogStore) Insert(log *models.SStepLog) error {
	// Resolve the owning step, find its tail, and append in one write
	// statement. This serializes line allocation across all connections.
	id, now := uuid.NewV7(), time.Now()
	query := `INSERT INTO t_step_log (id, created_at, updated_at, step_id, timestamp, line, content)
		SELECT ?, ?, ?, owner.id, ?,
			COALESCE((SELECT MAX(line) FROM t_step_log WHERE step_id = owner.id), -1) + 1, ?
		FROM (` + l.owner.query + ` LIMIT 1) AS owner
		RETURNING step_id, line`
	args := append([]any{id, now, now, log.Timestamp, log.Content}, l.owner.args...)
	var stepID uuid.UUID
	var line int64
	if err := l.db.QueryRowContext(bg, query, args...).Scan(&stepID, &line); err != nil {
		return err
	}
	log.ID, log.CreatedAt, log.UpdatedAt = id, now, now
	log.StepID, log.Line = stepID, &line
	return nil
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
