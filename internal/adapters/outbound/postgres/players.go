package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// PlayerStore implements ports.PlayerStore.
type PlayerStore struct {
	pool *pgxpool.Pool
}

var _ ports.PlayerStore = (*PlayerStore)(nil)

// NewPlayerStore returns a store using pool. Run Migrate first.
func NewPlayerStore(pool *pgxpool.Pool) *PlayerStore { return &PlayerStore{pool: pool} }

// Register implements ports.PlayerStore. A table lock that conflicts with
// itself serialises registrations, so the cap holds under concurrency;
// reads are not blocked.
func (s *PlayerStore) Register(ctx context.Context, name string, hash []byte, max int) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `LOCK TABLE players IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	var exists bool
	var n int
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM players WHERE name = $1), (SELECT count(*) FROM players)`,
		name).Scan(&exists, &n); err != nil {
		return err
	}
	if exists {
		return ports.ErrPlayerExists
	}
	if n >= max {
		return ports.ErrPlayerLimit
	}
	if _, err := tx.Exec(ctx, `INSERT INTO players (name, secret_sha256) VALUES ($1, $2)`, name, hash); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SecretHash implements ports.PlayerStore.
func (s *PlayerStore) SecretHash(ctx context.Context, name string) ([]byte, bool, error) {
	var h []byte
	err := s.pool.QueryRow(ctx, `SELECT secret_sha256 FROM players WHERE name = $1`, name).Scan(&h)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return h, err == nil, err
}

// Delete implements ports.PlayerStore.
func (s *PlayerStore) Delete(ctx context.Context, name string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM players WHERE name = $1`, name)
	return err
}
