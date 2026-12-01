package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// queryer is the part of *sql.DB and *sql.Tx the stores need, so the same code
// runs inside and outside a transaction.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// scanner is satisfied by *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// ErrNotFound is returned when a query that must match a row matches none.
var ErrNotFound = sql.ErrNoRows

// inTx runs fn in a transaction, committing when fn succeeds.
func (d *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return inTx(ctx, d.db, fn)
}

// inTx is the package-level form for stores that hold only the pool. The pool
// has a single connection, so everything inside fn must go through tx.
func inTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// scalar reads one value. A missing row yields the zero value and no error, so
// the getters keep reporting "unset" for a task or step that was just removed.
func scalar[T any](ctx context.Context, q queryer, query string, args ...any) (T, error) {
	var v T
	err := q.QueryRowContext(ctx, query, args...).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	return v, err
}

// collect runs a query and reads every row with scan. The rows are closed
// before it returns, which matters on a single-connection pool.
func collect[T any](ctx context.Context, q queryer, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		res = append(res, v)
	}
	return res, rows.Err()
}

// setClause builds the SET list of an UPDATE from the fields that are present.
type setClause struct {
	cols []string
	args []any
}

func (s *setClause) set(col string, value any) {
	s.cols = append(s.cols, col+" = ?")
	s.args = append(s.args, value)
}

// exec runs UPDATE table SET ... WHERE where. The WHERE arguments follow the
// SET arguments.
func (s *setClause) exec(ctx context.Context, q queryer, table, where string, whereArgs ...any) error {
	if len(s.cols) == 0 {
		return nil
	}
	query := fmt.Sprintf("UPDATE %s SET %s WHERE %s", table, strings.Join(s.cols, ", "), where)
	_, err := q.ExecContext(ctx, query, append(s.args, whereArgs...)...)
	return err
}

// placeholders returns n comma-separated "?" marks.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
