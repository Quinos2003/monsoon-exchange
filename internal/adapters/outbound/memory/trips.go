package memory

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// TripStore keeps caravan trips in memory.
type TripStore struct {
	mu    sync.Mutex
	next  int64
	trips map[string]ports.TripRecord
	seq   map[string]int64 // creation order
}

var _ ports.TripStore = (*TripStore)(nil)

func cloneTrip(t domain.Trip) domain.Trip {
	t.Cargo = maps.Clone(t.Cargo)
	t.Route.Path = append(domain.Path(nil), t.Route.Path...)
	return t
}

// Create implements ports.TripStore.
func (s *TripStore) Create(_ context.Context, t domain.Trip) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trips == nil {
		s.trips, s.seq = map[string]ports.TripRecord{}, map[string]int64{}
	}
	s.next++
	t = cloneTrip(t)
	t.Caravan = fmt.Sprintf("c%d", s.next)
	s.trips[t.Caravan] = ports.TripRecord{Trip: t, Status: ports.TripLoading}
	s.seq[t.Caravan] = s.next
	return t.Caravan, nil
}

// SetStatus implements ports.TripStore.
func (s *TripStore) SetStatus(_ context.Context, caravan string, status ports.TripStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.trips[caravan]
	if !ok {
		return fmt.Errorf("%w: %s", ports.ErrUnknownTrip, caravan)
	}
	if final(r.Status) && r.Status != status {
		return fmt.Errorf("%w: %s is %s", ports.ErrTripFinal, caravan, r.Status)
	}
	r.Status = status
	s.trips[caravan] = r
	return nil
}

// Active implements ports.TripStore.
func (s *TripStore) Active(context.Context) ([]ports.TripRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ports.TripRecord
	for _, r := range s.trips {
		if r.Status == ports.TripLoading || r.Status == ports.TripTravelling {
			r.Trip = cloneTrip(r.Trip)
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return s.seq[out[i].Trip.Caravan] < s.seq[out[j].Trip.Caravan] })
	return out, nil
}

func final(st ports.TripStatus) bool { return st == ports.TripArrived || st == ports.TripCancelled }
