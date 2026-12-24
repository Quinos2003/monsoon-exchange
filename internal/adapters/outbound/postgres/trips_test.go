package postgres

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/tripcontract"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/worldcontract"
)

func TestTripStoreContract(t *testing.T) {
	tripcontract.Run(t, func(t *testing.T) ports.TripStore { return NewTripStore(testPool(t)) })
}

func TestTripStoreRejectsUnknownStatus(t *testing.T) {
	s := NewTripStore(testPool(t))
	id, err := s.Create(t.Context(), tripcontract.Sample())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(t.Context(), id, "lost"); err == nil {
		t.Fatal("stored an unknown status")
	}
}

func TestWorldContract(t *testing.T) {
	worldcontract.Run(t, func(t *testing.T) (ports.LedgerStore, ports.TripStore) {
		pool := testPool(t)
		return NewLedgerStore(pool), NewTripStore(pool)
	})
}
