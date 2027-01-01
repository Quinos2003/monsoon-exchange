package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// GuildStore implements ports.GuildStore.
type GuildStore struct {
	pool *pgxpool.Pool
}

var _ ports.GuildStore = (*GuildStore)(nil)

// NewGuildStore returns a store using pool. Run Migrate first.
func NewGuildStore(pool *pgxpool.Pool) *GuildStore { return &GuildStore{pool: pool} }

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// Create implements ports.GuildStore.
func (s *GuildStore) Create(ctx context.Context, guild, founder string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO guilds (name) VALUES ($1)`, guild); err != nil {
			if isUnique(err) {
				return ports.ErrGuildExists
			}
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO guild_members (player, guild) VALUES ($1, $2)`, founder, guild); err != nil {
			if isUnique(err) {
				return ports.ErrInGuild
			}
			return err
		}
		return nil
	})
}

// Join implements ports.GuildStore. The guild row is locked so concurrent
// joins cannot overfill it.
func (s *GuildStore) Join(ctx context.Context, guild, player string, max int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var n int
		err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM guild_members WHERE guild = g.name)
			FROM guilds g WHERE g.name = $1 FOR UPDATE`, guild).Scan(&n)
		if errors.Is(err, pgx.ErrNoRows) {
			return ports.ErrUnknownGuild
		}
		if err != nil {
			return err
		}
		var in bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM guild_members WHERE player = $1)`, player).Scan(&in); err != nil {
			return err
		}
		if in {
			return ports.ErrInGuild
		}
		if n >= max {
			return ports.ErrGuildFull
		}
		if _, err := tx.Exec(ctx, `INSERT INTO guild_members (player, guild) VALUES ($1, $2)`, player, guild); err != nil {
			if isUnique(err) {
				return ports.ErrInGuild
			}
			return err
		}
		return nil
	})
}

// Leave implements ports.GuildStore.
func (s *GuildStore) Leave(ctx context.Context, player string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM guild_members WHERE player = $1`, player)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ports.ErrNotInGuild
	}
	return nil
}

// GuildOf implements ports.GuildStore.
func (s *GuildStore) GuildOf(ctx context.Context, player string) (string, error) {
	var g string
	err := s.pool.QueryRow(ctx, `SELECT guild FROM guild_members WHERE player = $1`, player).Scan(&g)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return g, err
}

// Members implements ports.GuildStore.
func (s *GuildStore) Members(ctx context.Context, guild string) ([]string, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM guilds WHERE name = $1)`, guild).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ports.ErrUnknownGuild
	}
	rows, err := s.pool.Query(ctx, `SELECT player FROM guild_members WHERE guild = $1 ORDER BY player`, guild)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if out == nil {
		out = []string{}
	}
	return out, err
}

// SetControl implements ports.GuildStore as a compare-and-set on the
// current stake.
func (s *GuildStore) SetControl(ctx context.Context, c domain.Control, prevStake int64) error {
	var tag pgconn.CommandTag
	var err error
	if prevStake == 0 {
		tag, err = s.pool.Exec(ctx, `INSERT INTO port_control (port, guild, stake, tax_bps) VALUES ($1, $2, $3, $4)
			ON CONFLICT (port) DO NOTHING`, c.Port, c.Guild, c.Stake, c.TaxBps)
	} else {
		tag, err = s.pool.Exec(ctx, `UPDATE port_control SET guild = $2, stake = $3, tax_bps = $4
			WHERE port = $1 AND stake = $5`, c.Port, c.Guild, c.Stake, c.TaxBps, prevStake)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ports.ErrControlMoved
	}
	return nil
}

// Controls implements ports.GuildStore.
func (s *GuildStore) Controls(ctx context.Context) ([]domain.Control, error) {
	rows, err := s.pool.Query(ctx, `SELECT port, guild, stake, tax_bps FROM port_control ORDER BY port`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Control
	for rows.Next() {
		var c domain.Control
		if err := rows.Scan(&c.Port, &c.Guild, &c.Stake, &c.TaxBps); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
