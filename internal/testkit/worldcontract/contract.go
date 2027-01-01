// Package worldcontract runs the world service over real stores: whatever
// ledger and trip store a deployment uses, a caravan interrupted by a
// restart must land its cargo exactly once.
package worldcontract

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Run executes the scenarios. newStores must return empty stores that
// share one database.
func Run(t *testing.T, newStores func(t *testing.T) (ports.LedgerStore, ports.TripStore)) {
	t.Run("ResumeMidRoute", func(t *testing.T) { resume(t, newStores) })
}

func resume(t *testing.T, newStores func(t *testing.T) (ports.LedgerStore, ports.TripStore)) {
	ctx := t.Context()
	ledgerStore, trips := newStores(t)
	ledger := service.NewLedger(ledgerStore)
	grant, _ := domain.Transfer("seed", domain.EntryMint, domain.Mint, domain.PlayerAccount("kaveri", "asha"), domain.Rice, 10)
	if _, err := ledger.Post(ctx, "test", grant); err != nil {
		t.Fatal(err)
	}
	first, err := service.NewWorld(domain.Coast(), ledger, trips)
	if err != nil {
		t.Fatal(err)
	}
	trip, err := first.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 4}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// "Restart": a fresh world on the same stores, halfway along.
	second, err := service.NewWorld(domain.Coast(), ledger, trips)
	if err != nil {
		t.Fatal(err)
	}
	half := trip.ArrivalTick() / 2
	if err := second.Restore(ctx, half); err != nil {
		t.Fatal(err)
	}
	for _, tick := range []int64{half, trip.ArrivalTick(), trip.ArrivalTick() + 1} {
		if _, err := second.Tick(ctx, tick); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := ledger.Balance(ctx, domain.PlayerAccount("saltmere", "asha"), domain.Rice)
	left, _ := ledger.Balance(ctx, domain.CargoAccount("asha", trip.Caravan), domain.Rice)
	if got != 4 || left != 0 {
		t.Fatalf("saltmere %d, cargo %d", got, left)
	}
	if active, _ := trips.Active(ctx); len(active) != 0 {
		t.Fatalf("still active %+v", active)
	}
	if err := ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}
