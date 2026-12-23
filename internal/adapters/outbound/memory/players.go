package memory

import (
	"context"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// PlayerStore keeps players in memory.
type PlayerStore struct {
	mu      sync.Mutex
	players map[string][]byte
}

var _ ports.PlayerStore = (*PlayerStore)(nil)

// Register implements ports.PlayerStore.
func (s *PlayerStore) Register(_ context.Context, name string, hash []byte, max int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.players == nil {
		s.players = map[string][]byte{}
	}
	if _, ok := s.players[name]; ok {
		return ports.ErrPlayerExists
	}
	if len(s.players) >= max {
		return ports.ErrPlayerLimit
	}
	s.players[name] = append([]byte(nil), hash...)
	return nil
}

// SecretHash implements ports.PlayerStore.
func (s *PlayerStore) SecretHash(_ context.Context, name string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.players[name]
	return append([]byte(nil), h...), ok, nil
}

// Delete implements ports.PlayerStore.
func (s *PlayerStore) Delete(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.players, name)
	return nil
}
