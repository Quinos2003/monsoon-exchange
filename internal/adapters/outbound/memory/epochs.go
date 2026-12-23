package memory

import (
	"context"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// EpochStore hands out epochs per port within one process.
type EpochStore struct {
	mu   sync.Mutex
	last map[string]int64
	held map[string]int64 // port -> epoch of the live lease
}

var _ ports.EpochStore = (*EpochStore)(nil)

// Acquire implements ports.EpochStore.
func (s *EpochStore) Acquire(_ context.Context, port string) (ports.EpochLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last, s.held = map[string]int64{}, map[string]int64{}
	}
	if _, busy := s.held[port]; busy {
		return ports.EpochLease{}, ports.ErrPortBusy
	}
	s.last[port]++
	epoch := s.last[port]
	s.held[port] = epoch
	return ports.EpochLease{
		Epoch: epoch,
		Alive: func(context.Context) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.held[port] != epoch {
				return ports.ErrLeaseLost
			}
			return nil
		},
		Release: func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.held[port] == epoch {
				delete(s.held, port)
			}
		},
	}, nil
}

// Revoke ends port's live lease as if its holder had died. Test hook.
func (s *EpochStore) Revoke(port string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.held, port)
}
