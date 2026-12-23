package ports

import (
	"context"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// MarketRecord is one command a book processed and the events it produced.
// Exactly one of Place and Cancel is set. Replays and reuse rejections
// changed nothing and are never recorded.
type MarketRecord struct {
	Good   domain.Asset
	Place  *domain.PlaceOrder
	Cancel *domain.CancelOrder
	Events []domain.Event
}

// EventLog is the append-only record of every command each book processed.
// Replaying a good's records in order through a fresh book must reproduce
// the same events, which makes the log both an audit trail and a recovery
// source.
type EventLog interface {
	Append(ctx context.Context, rec MarketRecord) error
}
