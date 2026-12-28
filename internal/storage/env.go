package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/internal/storage/models"
)

// ref is a subquery selecting the id of the row that owns a set of rows. The
// query must select a single "id" column.
type ref struct {
	query string
	args  []any
}

func (r ref) in() string { return "(" + r.query + ")" }

// EnvStore persists environment variables within a task or step scope.
type EnvStore struct {
	db          *sql.DB
	table       string // t_task_env or t_step_env
	ownerColumn string // task_id or step_id
	owner       ref
}

// where selects this scope's rows; extra conditions are appended with AND.
func (e *EnvStore) where() string { return e.ownerColumn + " IN " + e.owner.in() }

func (e *EnvStore) args(extra ...any) []any {
	return append(append([]any(nil), e.owner.args...), extra...)
}

func (e *EnvStore) List() models.SEnvs {
	res, err := e.Load(bg)
	if err != nil {
		return nil
	}
	return res
}

func (e *EnvStore) Load(ctx context.Context) (models.SEnvs, error) {
	return collect(ctx, e.db, func(s scanner) (*models.SEnv, error) {
		var env models.SEnv
		var value sql.NullString
		err := s.Scan(&env.Name, &value, &env.Secret)
		env.Value = value.String
		return &env, err
	}, "SELECT name, value, secret FROM "+e.table+" WHERE "+e.where()+" ORDER BY id ASC", e.args()...)
}

func (e *EnvStore) Insert(envs ...*models.SEnv) error {
	if len(envs) == 0 {
		return nil
	}
	return inTx(bg, e.db, func(tx *sql.Tx) error {
		var owner uuid.UUID
		if err := tx.QueryRowContext(bg, e.owner.query+" LIMIT 1", e.owner.args...).Scan(&owner); err != nil {
			return err
		}
		return e.insert(bg, tx, owner, envs)
	})
}

func (e *EnvStore) insert(ctx context.Context, tx *sql.Tx, owner uuid.UUID, envs models.SEnvs) error {
	if len(envs) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO "+e.table+
		" (id, created_at, updated_at, "+e.ownerColumn+", name, value, secret) VALUES (?, ?, ?, ?, ?, ?, ?)"+
		" ON CONFLICT ("+e.ownerColumn+", name) DO UPDATE SET"+
		" value = excluded.value, secret = excluded.secret, updated_at = excluded.updated_at")
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := time.Now()
	for _, env := range envs {
		if env == nil || env.Name == "" {
			return errors.New("name is empty")
		}
		if _, err = stmt.ExecContext(ctx, uuid.NewV7(), now, now, owner, env.Name, env.Value, env.Secret); err != nil {
			return err
		}
	}
	return nil
}

func (e *EnvStore) Update(env *models.SEnv) error {
	if env == nil || env.Name == "" {
		return errors.New("name is empty")
	}
	// The SET arguments come first, so the owner arguments follow them.
	args := append([]any{env.Value, env.Secret, time.Now()}, e.args(env.Name)...)
	_, err := e.db.ExecContext(bg, "UPDATE "+e.table+" SET value = ?, secret = ?, updated_at = ? WHERE "+
		e.where()+" AND name = ?", args...)
	return err
}

func (e *EnvStore) Get(name string) (string, error) {
	if name == "" {
		return "", errors.New("name is empty")
	}
	value, err := scalar[sql.NullString](bg, e.db, "SELECT value FROM "+e.table+" WHERE "+e.where()+" AND name = ?", e.args(name)...)
	return value.String, err
}

func (e *EnvStore) Remove(name string) error {
	if name == "" {
		return errors.New("name is empty")
	}
	_, err := e.db.ExecContext(bg, "DELETE FROM "+e.table+" WHERE "+e.where()+" AND name = ?", e.args(name)...)
	return err
}

func (e *EnvStore) RemoveAll() error {
	_, err := e.db.ExecContext(bg, "DELETE FROM "+e.table+" WHERE "+e.where(), e.args()...)
	return err
}
