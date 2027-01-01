package memory

import (
	"context"
	"errors"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// EventLog keeps market records in memory, in append order.
type EventLog struct {
	mu   sync.Mutex
	recs []ports.MarketRecord
}

var (
	_ ports.EventLog       = (*EventLog)(nil)
	_ ports.EventLogReader = (*EventLog)(nil)
)

// Append implements ports.EventLog. It stores copies, so callers may reuse
// their slices.
func (l *EventLog) Append(_ context.Context, r ports.MarketRecord) error {
	if (r.Place == nil) == (r.Cancel == nil) {
		return errors.New("market record needs exactly one command")
	}
	r = cloneRecord(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, r)
	return nil
}

func cloneRecord(r ports.MarketRecord) ports.MarketRecord {
	r.Events = append(r.Events[:0:0], r.Events...)
	if r.Place != nil {
		p := *r.Place
		r.Place = &p
	}
	if r.Cancel != nil {
		c := *r.Cancel
		r.Cancel = &c
	}
	return r
}

// Records implements ports.EventLogReader.
func (l *EventLog) Records(_ context.Context, port string, epoch int64, good domain.Asset) ([]ports.MarketRecord, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []ports.MarketRecord
	for _, r := range l.recs {
		if r.Port == port && r.Epoch == epoch && r.Good == good {
			out = append(out, cloneRecord(r))
		}
	}
	return out, nil
}
