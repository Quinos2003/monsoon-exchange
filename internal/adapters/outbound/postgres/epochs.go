package postgres

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

const (
	// leasePingTimeout bounds each liveness check, so a hung connection is
	// reported as a lost lease instead of stalling the exchange.
	leasePingTimeout = 2 * time.Second
	// leaseKeepAlive makes the OS notice a dead peer on an idle lease
	// connection.
	leaseKeepAlive = 15 * time.Second
)

// EpochStore implements ports.EpochStore. Each lease opens its own
// connection (outside the pool, with TCP keepalive) and holds a
// session-level advisory lock, keyed by schema and port, on it for its whole
// lifetime. A second process opening the same port fails with ErrPortBusy
// until the first releases or its session dies.
type EpochStore struct {
	cfg *pgx.ConnConfig
}

var _ ports.EpochStore = (*EpochStore)(nil)

// NewEpochStore returns a store connecting like pool. Run Migrate first.
func NewEpochStore(pool *pgxpool.Pool) *EpochStore {
	cfg := pool.Config().ConnConfig.Copy()
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: leaseKeepAlive}
	cfg.DialFunc = dialer.DialContext
	return &EpochStore{cfg: cfg}
}

const portLockKey = `hashtextextended('monsoon-exchange:' || current_schema() || ':' || $1, 0)`

// Acquire implements ports.EpochStore.
func (s *EpochStore) Acquire(ctx context.Context, port string) (ports.EpochLease, error) {
	conn, err := pgx.ConnectConfig(ctx, s.cfg)
	if err != nil {
		return ports.EpochLease{}, err
	}
	closeConn := func() { _ = conn.Close(context.WithoutCancel(ctx)) }
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+portLockKey+`)`, port).Scan(&got); err != nil {
		closeConn()
		return ports.EpochLease{}, err
	}
	if !got {
		closeConn()
		return ports.EpochLease{}, fmt.Errorf("%w: %s", ports.ErrPortBusy, port)
	}
	var epoch int64
	err = conn.QueryRow(ctx, `INSERT INTO exchange_epochs (port, epoch) VALUES ($1, 1)
		ON CONFLICT (port) DO UPDATE SET epoch = exchange_epochs.epoch + 1 RETURNING epoch`, port).Scan(&epoch)
	if err != nil {
		closeConn() // ending the session drops its lock
		return ports.EpochLease{}, err
	}
	// The connection is not safe for concurrent use, so Alive and Release
	// share a lock.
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
			pctx, cancel := context.WithTimeout(ctx, leasePingTimeout)
			defer cancel()
			if err := conn.Ping(pctx); err != nil {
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
			// Closing the session releases the advisory lock.
			_ = conn.Close(context.Background())
		},
	}, nil
}
