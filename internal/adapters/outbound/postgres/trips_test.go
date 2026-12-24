package postgres

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/tripcontract"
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

// TestWorldResumesFromPostgres runs a caravan on the Postgres ledger and
// trip store, "restarts" mid-route and checks the cargo lands once.
func TestWorldResumesFromPostgres(t *testing.T) {
	ctx := t.Context()
	pool := testPool(t)
	ledger := service.NewLedger(NewLedgerStore(pool))
	grant, _ := domain.Transfer("seed", domain.EntryMint, domain.Mint, domain.PlayerAccount("kaveri", "asha"), domain.Rice, 10)
	if _, err := ledger.Post(ctx, "test", grant); err != nil {
		t.Fatal(err)
	}
	first, err := service.NewWorld(domain.Coast(), ledger, NewTripStore(pool))
	if err != nil {
		t.Fatal(err)
	}
	trip, err := first.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 4})
	if err != nil {
		t.Fatal(err)
	}
	second, _ := service.NewWorld(domain.Coast(), ledger, NewTripStore(pool))
	if err := second.Restore(ctx, trip.ArrivalTick()/2); err != nil {
		t.Fatal(err)
	}
	for _, tick := range []int64{trip.ArrivalTick() / 2, trip.ArrivalTick(), trip.ArrivalTick() + 1} {
		if _, err := second.Tick(ctx, tick); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := ledger.Balance(ctx, domain.PlayerAccount("saltmere", "asha"), domain.Rice)
	left, _ := ledger.Balance(ctx, domain.CargoAccount("asha", trip.Caravan), domain.Rice)
	if got != 4 || left != 0 {
		t.Fatalf("saltmere %d, cargo %d", got, left)
	}
	if active, _ := NewTripStore(pool).Active(ctx); len(active) != 0 {
		t.Fatalf("still active %+v", active)
	}
	if err := ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}
