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
	held map[string]bool
}

var _ ports.EpochStore = (*EpochStore)(nil)

// Acquire implements ports.EpochStore.
func (s *EpochStore) Acquire(_ context.Context, port string) (ports.EpochLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last, s.held = map[string]int64{}, map[string]bool{}
	}
	if s.held[port] {
		return ports.EpochLease{}, ports.ErrPortBusy
	}
	s.held[port] = true
	s.last[port]++
	var once sync.Once
	return ports.EpochLease{Epoch: s.last[port], Release: func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.held[port] = false
		})
	}}, nil
}
