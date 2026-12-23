package ports

import (
	"context"
	"errors"
)

var (
	// ErrPortBusy means another process already runs the exchange for a port.
	ErrPortBusy = errors.New("port already served by another exchange")
	// ErrLeaseLost means a lease's exclusivity can no longer be guaranteed,
	// so another process may have opened the port.
	ErrLeaseLost = errors.New("port lease lost")
)

// EpochLease is exclusive ownership of a port's exchange for one process
// lifetime. Epoch is strictly greater than every epoch handed out before for
// that port, so ledger keys scoped by it never collide across restarts.
// Alive returns nil while the lease is still exclusive and ErrLeaseLost
// (possibly wrapped) once it is not. Release gives up ownership; it is safe
// to call more than once.
type EpochLease struct {
	Epoch   int64
	Alive   func(ctx context.Context) error
	Release func()
}

// EpochStore hands out epochs and enforces one exchange per port.
type EpochStore interface {
	// Acquire returns a new epoch for port, or ErrPortBusy if a live lease
	// for port exists.
	Acquire(ctx context.Context, port string) (EpochLease, error)
}
