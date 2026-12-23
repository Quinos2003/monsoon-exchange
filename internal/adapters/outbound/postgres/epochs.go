package postgres

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// EpochStore implements ports.EpochStore. A lease holds a session-level
// advisory lock, keyed by schema and port, on a dedicated connection for
// its whole lifetime, so a second process opening the same port fails with
// ErrPortBusy until the first releases or its connection dies.
type EpochStore struct {
	pool *pgxpool.Pool
}

var _ ports.EpochStore = (*EpochStore)(nil)

// NewEpochStore returns a store using pool. Run Migrate first.
func NewEpochStore(pool *pgxpool.Pool) *EpochStore { return &EpochStore{pool: pool} }

const portLockKey = `hashtextextended('monsoon-exchange:' || current_schema() || ':' || $1, 0)`

// Acquire implements ports.EpochStore.
func (s *EpochStore) Acquire(ctx context.Context, port string) (ports.EpochLease, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return ports.EpochLease{}, err
	}
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+portLockKey+`)`, port).Scan(&got); err != nil {
		conn.Release()
		return ports.EpochLease{}, err
	}
	if !got {
		conn.Release()
		return ports.EpochLease{}, fmt.Errorf("%w: %s", ports.ErrPortBusy, port)
	}
	var epoch int64
	err = conn.QueryRow(ctx, `INSERT INTO exchange_epochs (port, epoch) VALUES ($1, 1)
		ON CONFLICT (port) DO UPDATE SET epoch = exchange_epochs.epoch + 1 RETURNING epoch`, port).Scan(&epoch)
	if err != nil {
		// Dropping the connection ends the session and its lock.
		_ = conn.Conn().Close(context.WithoutCancel(ctx))
		conn.Release()
		return ports.EpochLease{}, err
	}
	// The lease connection is not safe for concurrent use, so Alive and
	// Release share a lock.
	var mu sync.Mutex
	released := false
	return ports.EpochLease{
		Epoch: epoch,
		Alive: func(ctx context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			if released {
				return ports.ErrLeaseLost
			}
			// The lock lives as long as this session; if the session is
			// gone, so is the lock.
			if err := conn.Ping(ctx); err != nil {
				return fmt.Errorf("%w: %v", ports.ErrLeaseLost, err)
			}
			return nil
		},
		Release: func() {
			mu.Lock()
			defer mu.Unlock()
			if released {
				return
			}
			released = true
			if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_unlock(`+portLockKey+`)`, port); err != nil {
				_ = conn.Conn().Close(context.Background())
			}
			conn.Release()
		},
	}, nil
}
