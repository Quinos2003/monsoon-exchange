package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// BandStore implements ports.BandStore on the bands table.
type BandStore struct {
	pool *pgxpool.Pool
}

var _ ports.BandStore = (*BandStore)(nil)

// NewBandStore returns a store using pool. Run Migrate first.
func NewBandStore(pool *pgxpool.Pool) *BandStore { return &BandStore{pool: pool} }

// Save implements ports.BandStore.
func (s *BandStore) Save(ctx context.Context, b domain.Band) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO bands (owner, id, pos_x, pos_y, target_x, target_y, ready_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (owner) DO UPDATE SET id = EXCLUDED.id, pos_x = EXCLUDED.pos_x, pos_y = EXCLUDED.pos_y,
			target_x = EXCLUDED.target_x, target_y = EXCLUDED.target_y, ready_at = EXCLUDED.ready_at`,
		b.Owner, b.ID, b.Pos.X, b.Pos.Y, b.Target.X, b.Target.Y, b.ReadyAt)
	return err
}

// All implements ports.BandStore.
func (s *BandStore) All(ctx context.Context) ([]domain.Band, error) {
	rows, err := s.pool.Query(ctx, `SELECT owner, id, pos_x, pos_y, target_x, target_y, ready_at FROM bands ORDER BY owner`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Band
	for rows.Next() {
		var b domain.Band
		if err := rows.Scan(&b.Owner, &b.ID, &b.Pos.X, &b.Pos.Y, &b.Target.X, &b.Target.Y, &b.ReadyAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
