package ports

import (
	"context"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// MarketRecord is one command a book processed and the events it produced,
// in the exchange epoch that processed it. Exactly one of Place and Cancel
// is set. Replays and reuse rejections changed nothing and are never
// recorded.
type MarketRecord struct {
	Port   string
	Epoch  int64
	Good   domain.Asset
	Place  *domain.PlaceOrder
	Cancel *domain.CancelOrder
	Events []domain.Event
}

// EventLog is the append-only record of every command each book processed.
// Orders are round-scoped (books start empty each epoch), so the log is an
// audit trail and a determinism check, not a recovery source: replaying one
// epoch's records for a good through a fresh book must reproduce the same
// events.
type EventLog interface {
	Append(ctx context.Context, rec MarketRecord) error
}

// EventLogReader reads back one epoch's records for one book, in the order
// they were appended. Audits use it to replay an epoch.
type EventLogReader interface {
	Records(ctx context.Context, port string, epoch int64, good domain.Asset) ([]MarketRecord, error)
}
