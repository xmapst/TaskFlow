// Package storage provides task persistence on top of database/sql and
// SQLite. New constructs an independent store; Init installs the default store
// used by package helpers. The caller owns and closes the underlying database.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// New initializes and migrates a store without changing the package default.
// SQLite pools must enable foreign keys on every connection before use, as
// Open does. New does not modify connection settings.
func New(db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("storage: database is nil")
	}
	store := &Store{db: db}
	if err := store.checkSQLite(); err != nil {
		return nil, err
	}
	if err := store.migrate(context.Background()); err != nil {
		return nil, fmt.Errorf("storage: migrate schema: %w", err)
	}
	return store, nil
}
