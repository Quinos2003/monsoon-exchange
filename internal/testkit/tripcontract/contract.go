// Package tripcontract is the behaviour every ports.TripStore must have.
// Adapter tests run it.
package tripcontract

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

var ctx = context.Background()

// Run executes the scenarios. newStore must return an empty store.
func Run(t *testing.T, newStore func(t *testing.T) ports.TripStore) {
	t.Run("RoundTrip", func(t *testing.T) { roundTrip(t, newStore(t)) })
	t.Run("StatusLifecycle", func(t *testing.T) { lifecycle(t, newStore(t)) })
	t.Run("UnknownCaravan", func(t *testing.T) { unknown(t, newStore(t)) })
	t.Run("ConcurrentCreateUnique", func(t *testing.T) { concurrentCreate(t, newStore(t)) })
}

// Sample returns a valid trip for store tests.
func Sample() domain.Trip {
	route, err := domain.Coast().RouteBetween("saltmere", "kaveri")
	if err != nil {
		panic(err)
	}
	route.Sea = true
	return domain.Trip{Caravan: "ignored", Owner: "asha", Route: route, Depart: 12345, Speed: 9,
		Cargo: map[domain.Asset]int64{domain.Rice: 5, domain.Coin: 700}}
}

func roundTrip(t *testing.T, s ports.TripStore) {
	in := Sample()
	id, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if id == "" || id == "ignored" || !domain.ValidName(id) {
		t.Fatalf("caravan id %q", id)
	}
	in.Cargo[domain.Rice] = 99 // the store must have kept its own copy
	in.Route.Path[0] = domain.Point{}
	recs, err := s.Active(ctx)
	if err != nil || len(recs) != 1 {
		t.Fatalf("active %v %v", recs, err)
	}
	want := Sample()
	want.Caravan = id
	if !reflect.DeepEqual(recs[0], ports.TripRecord{Trip: want, Status: ports.TripLoading}) {
		t.Fatalf("got %+v\nwant %+v", recs[0], want)
	}
	if reflect.ValueOf(want).NumField() != 6 || reflect.ValueOf(want.Route).NumField() != 4 {
		t.Fatal("domain.Trip or Route gained a field: add it to the sample and the adapters")
	}
}

func lifecycle(t *testing.T, s ports.TripStore) {
	ids := map[string]bool{}
	for range 4 {
		id, err := s.Create(ctx, Sample())
		if err != nil {
			t.Fatal(err)
		}
		if ids[id] {
			t.Fatalf("id %s reused", id)
		}
		ids[id] = true
	}
	statuses := []ports.TripStatus{ports.TripLoading, ports.TripTravelling, ports.TripArrived, ports.TripCancelled}
	i := 0
	want := map[string]ports.TripStatus{}
	for id := range ids {
		if err := s.SetStatus(ctx, id, statuses[i]); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			want[id] = statuses[i]
		}
		i++
	}
	recs, err := s.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ports.TripStatus{}
	for _, r := range recs {
		got[r.Trip.Caravan] = r.Status
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("active %v, want %v", got, want)
	}
	// Ids stay unique after final statuses.
	id, _ := s.Create(ctx, Sample())
	if ids[id] {
		t.Fatalf("id %s reused", id)
	}
}

func unknown(t *testing.T, s ports.TripStore) {
	if err := s.SetStatus(ctx, "c404", ports.TripArrived); !errors.Is(err, ports.ErrUnknownTrip) {
		t.Fatalf("got %v", err)
	}
}

// concurrentCreate: callers racing to create trips never get the same id,
// and every trip they created is stored.
func concurrentCreate(t *testing.T, s ports.TripStore) {
	const n = 50
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { ids[i], errs[i] = s.Create(context.Background(), Sample()) })
	}
	wg.Wait()
	seen := map[string]bool{}
	for i, id := range ids {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if seen[id] {
			t.Fatalf("id %s returned twice", id)
		}
		seen[id] = true
	}
	active, err := s.Active(context.Background())
	if err != nil || len(active) != n {
		t.Fatalf("stored %d of %d: %v", len(active), n, err)
	}
}
