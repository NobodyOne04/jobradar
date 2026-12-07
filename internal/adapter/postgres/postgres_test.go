package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NobodyOne04/jobradar/internal/adapter/postgres"
	"github.com/NobodyOne04/jobradar/internal/domain"
	"github.com/NobodyOne04/jobradar/internal/testdb"
)

func TestMapError(t *testing.T) {
	if postgres.MapError(nil) != nil {
		t.Error("nil must stay nil")
	}
	nf := postgres.MapError(pgx.ErrNoRows)
	if !errors.Is(nf, domain.ErrNotFound) || !errors.Is(nf, pgx.ErrNoRows) {
		t.Errorf("ErrNoRows -> %v, want ErrNotFound keeping the cause", nf)
	}
	uv := postgres.MapError(&pgconn.PgError{Code: "23505"})
	if !errors.Is(uv, domain.ErrConflict) {
		t.Errorf("unique violation -> %v, want ErrConflict", uv)
	}
	other := errors.New("boom")
	if got := postgres.MapError(other); got != other {
		t.Errorf("other errors pass through, got %v", got)
	}
}

func TestUnitOfWork(t *testing.T) {
	pool := testdb.Migrated(t).Pool
	uow := postgres.NewUnitOfWork(pool)
	ctx := context.Background()

	// A returned error rolls back: the profile created inside must not exist afterwards.
	boom := errors.New("boom")
	err := uow.Do(ctx, func(ctx context.Context, tx postgres.Tx) error {
		if _, err := tx.Q.CreateProfile(ctx, "rolled-back"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Do returned %v, want the function's error", err)
	}
	err = uow.Do(ctx, func(ctx context.Context, tx postgres.Tx) error {
		_, err := tx.Q.GetProfileByName(ctx, "rolled-back")
		return postgres.MapError(err)
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("profile after rollback: %v, want ErrNotFound", err)
	}

	// nil commits; a second insert of the same name is a conflict, mapped by Do itself.
	create := func() error {
		return uow.Do(ctx, func(ctx context.Context, tx postgres.Tx) error {
			_, err := tx.Q.CreateProfile(ctx, "kept")
			return err
		})
	}
	if err := create(); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := create(); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate create: %v, want ErrConflict", err)
	}
}

// A context cancelled inside fn must roll back, even when fn itself returns nil.
func TestUnitOfWorkRollsBackAfterCancel(t *testing.T) {
	pool := testdb.Migrated(t).Pool
	uow := postgres.NewUnitOfWork(pool)
	ctx, cancel := context.WithCancel(context.Background())
	err := uow.Do(ctx, func(ctx context.Context, tx postgres.Tx) error {
		if _, err := tx.Q.CreateProfile(ctx, "cancelled"); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Do returned %v, want context.Canceled", err)
	}
	var n int
	if err := pool.QueryRow(context.Background(),
		"SELECT count(*) FROM candidate_profiles WHERE name = 'cancelled'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("profile count %d, err %v; want 0 (rolled back)", n, err)
	}
}
