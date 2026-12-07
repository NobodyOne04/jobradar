// Package postgres is the Postgres adapter (ADR 0016): the only place that may turn the
// store (sqlc) and pgx into what the use cases see. Repositories, added slice by slice,
// are built over the transaction a UnitOfWork hands out; errors leave this package as the
// domain errors, never as pgx errors.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NobodyOne04/jobradar/internal/domain"
	"github.com/NobodyOne04/jobradar/internal/store"
)

// uniqueViolation is the SQLSTATE of a unique constraint failure.
const uniqueViolation = "23505"

// rollbackTimeout bounds the rollback of a transaction whose context may already be done.
const rollbackTimeout = 5 * time.Second

// Tx is what a repository works on inside UnitOfWork.Do: the sqlc queries bound to one
// transaction. It is deliberately not the pgx.Tx, so no use case can commit or roll back.
type Tx struct {
	Q *store.Queries
}

// UnitOfWork runs a function in one database transaction.
type UnitOfWork struct {
	pool *pgxpool.Pool
}

// NewUnitOfWork returns a UnitOfWork over the pool.
func NewUnitOfWork(pool *pgxpool.Pool) *UnitOfWork { return &UnitOfWork{pool: pool} }

// Do begins a transaction, calls fn and commits when fn returns nil. Any error, or a panic,
// rolls back. Every error, from fn too, goes through MapError, so a raw pgx error never
// leaves the adapter; other errors come back unchanged.
func (u *UnitOfWork) Do(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error {
	t, err := u.pool.Begin(ctx)
	if err != nil {
		return MapError(err)
	}
	// Rollback after a commit is a no-op, so one deferred call covers every exit. It must not
	// use ctx: after a timeout or cancel a rollback on it fails and pgx closes the connection.
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		_ = t.Rollback(rctx)
	}()
	if err := fn(ctx, Tx{Q: store.New(t)}); err != nil {
		return MapError(err)
	}
	// Commit on a dead ctx makes pgx close the connection; the deferred rollback keeps it.
	if err := ctx.Err(); err != nil {
		return err
	}
	return MapError(t.Commit(ctx))
}

// MapError translates a database error into a domain error, keeping the cause in the chain
// so it can still be logged: pgx.ErrNoRows becomes domain.ErrNotFound and a unique violation
// becomes domain.ErrConflict. Any other error, and nil, is returned unchanged.
func MapError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return &mapped{domain: domain.ErrNotFound, cause: err}
	case IsUniqueViolation(err):
		return &mapped{domain: domain.ErrConflict, cause: err}
	default:
		return err
	}
}

// IsUniqueViolation reports whether err is a Postgres unique constraint failure.
func IsUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == uniqueViolation
}

// mapped is a domain error that remembers the database error behind it.
type mapped struct {
	domain error
	cause  error
}

func (m *mapped) Error() string { return m.domain.Error() }

// Unwrap exposes both, so errors.Is matches the domain error and the original.
func (m *mapped) Unwrap() []error { return []error{m.domain, m.cause} }
