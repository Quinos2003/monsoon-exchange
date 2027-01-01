package postgres

import (
	"context"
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

// TestActiveReturnsMalformedRows: a row whose JSON has the wrong shape
// comes back with its id and status but no route or cargo, so the world's
// validation rejects it, and the rows after it are still returned.
func TestActiveReturnsMalformedRows(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	s := NewTripStore(pool)
	bad, err := s.Create(ctx, tripcontract.Sample())
	if err != nil {
		t.Fatal(err)
	}
	good, err := s.Create(ctx, tripcontract.Sample())
	if err != nil {
		t.Fatal(err)
	}
	id, _ := rowID(bad)
	if _, err := pool.Exec(ctx, `UPDATE trips SET cargo = '[]' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	recs, err := s.Active(ctx)
	if err != nil || len(recs) != 2 {
		t.Fatalf("got %d records: %v", len(recs), err)
	}
	if recs[0].Trip.Caravan != bad || recs[0].Trip.Validate() == nil {
		t.Fatalf("malformed row %+v should fail validation", recs[0])
	}
	if recs[1].Trip.Caravan != good || recs[1].Trip.Validate() != nil {
		t.Fatalf("good row %+v", recs[1])
	}
}
