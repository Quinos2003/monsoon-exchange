package ports

import (
	"context"
	"errors"
)

// ErrPortBusy means another process already runs the exchange for a port.
var ErrPortBusy = errors.New("port already served by another exchange")

// EpochLease is exclusive ownership of a port's exchange for one process
// lifetime. Epoch is strictly greater than every epoch handed out before for
// that port, so ledger keys scoped by it never collide across restarts.
// Release gives up ownership; it is safe to call more than once.
type EpochLease struct {
	Epoch   int64
	Release func()
}

// EpochStore hands out epochs and enforces one exchange per port.
type EpochStore interface {
	// Acquire returns a new epoch for port, or ErrPortBusy if a live lease
	// for port exists.
	Acquire(ctx context.Context, port string) (EpochLease, error)
}
