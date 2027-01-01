package ports

import (
	"context"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// BandStore persists raider bands, one per owner. Positions are saved
// every few seconds, not every tick, so a restart may put a band back a
// few seconds along its path.
type BandStore interface {
	// Save inserts or replaces the owner's band.
	Save(ctx context.Context, b domain.Band) error
	// All returns every band.
	All(ctx context.Context) ([]domain.Band, error)
}
