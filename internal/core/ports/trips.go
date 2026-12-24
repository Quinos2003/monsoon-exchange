package ports

import (
	"context"
	"errors"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// ErrUnknownTrip is returned for a caravan the store does not have.
var ErrUnknownTrip = errors.New("unknown caravan")

// TripStatus is where a trip is in its life.
type TripStatus string

const (
	// TripLoading: recorded, cargo not yet confirmed loaded.
	TripLoading TripStatus = "loading"
	// TripTravelling: cargo loaded, caravan on the road.
	TripTravelling TripStatus = "travelling"
	// TripArrived: cargo unloaded at the destination. Final.
	TripArrived TripStatus = "arrived"
	// TripCancelled: the load failed; nothing moved. Final.
	TripCancelled TripStatus = "cancelled"
)

// TripRecord is a stored trip and its status.
type TripRecord struct {
	Trip   domain.Trip
	Status TripStatus
}

// TripStore persists caravan trips. Since a trip fixes every position
// (domain.Trip), the store is all the world needs to resume after a
// restart.
type TripStore interface {
	// Create stores trip in TripLoading, assigning and returning a new
	// caravan id (trip.Caravan is ignored). Ids are never reused.
	Create(ctx context.Context, trip domain.Trip) (string, error)
	// SetStatus moves a caravan to status.
	SetStatus(ctx context.Context, caravan string, status TripStatus) error
	// Active returns every trip still loading or travelling.
	Active(ctx context.Context) ([]TripRecord, error)
}
