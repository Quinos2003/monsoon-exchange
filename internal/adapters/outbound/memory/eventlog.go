package memory

import (
	"context"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// EventLog keeps market records in memory, in append order.
type EventLog struct {
	mu   sync.Mutex
	recs []ports.MarketRecord
}

var _ ports.EventLog = (*EventLog)(nil)

// Append implements ports.EventLog. It stores copies, so callers may reuse
// their slices.
func (l *EventLog) Append(_ context.Context, r ports.MarketRecord) error {
	r.Events = append(r.Events[:0:0], r.Events...)
	if r.Place != nil {
		p := *r.Place
		r.Place = &p
	}
	if r.Cancel != nil {
		c := *r.Cancel
		r.Cancel = &c
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, r)
	return nil
}

// Records returns a copy of the records for good, in order.
func (l *EventLog) Records(good string) []ports.MarketRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []ports.MarketRecord
	for _, r := range l.recs {
		if string(r.Good) == good {
			out = append(out, r)
		}
	}
	return out
}
