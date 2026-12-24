package memory

import (
	"context"
	"sort"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// BandStore keeps raider bands in memory.
type BandStore struct {
	mu    sync.Mutex
	bands map[string]domain.Band
}

var _ ports.BandStore = (*BandStore)(nil)

// Save implements ports.BandStore.
func (s *BandStore) Save(_ context.Context, b domain.Band) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bands == nil {
		s.bands = map[string]domain.Band{}
	}
	s.bands[b.Owner] = b
	return nil
}

// All implements ports.BandStore.
func (s *BandStore) All(context.Context) ([]domain.Band, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Band, 0, len(s.bands))
	for _, b := range s.bands {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Owner < out[j].Owner })
	return out, nil
}
