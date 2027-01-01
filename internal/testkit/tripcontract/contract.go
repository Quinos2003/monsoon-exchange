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
	t.Run("FinalStatusesStayFinal", func(t *testing.T) { finalStatuses(t, newStore(t)) })
	t.Run("ActiveInCreationOrder", func(t *testing.T) { creationOrder(t, newStore(t)) })
	t.Run("OnlyExactIDs", func(t *testing.T) { exactIDs(t, newStore(t)) })
}

// Sample returns a valid trip for store tests.
func Sample() domain.Trip {
	route, err := domain.Coast().RouteBetween("saltmere", "kaveri")
	if err != nil {
		panic(err)
	}
	route.Sea = true
	return domain.Trip{Caravan: "ignored", Owner: "asha", Route: route, Depart: 12345, Speed: 9,
		Cargo: map[domain.Asset]int64{domain.Rice: 5, domain.Coin: 700}, Escorts: 2}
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
	if reflect.ValueOf(want).NumField() != 7 || reflect.ValueOf(want.Route).NumField() != 4 {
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

// finalStatuses: arrived and cancelled never change, but setting the same
// status again succeeds so retries are idempotent.
func finalStatuses(t *testing.T, s ports.TripStore) {
	for _, final := range []ports.TripStatus{ports.TripArrived, ports.TripCancelled} {
		id, err := s.Create(ctx, Sample())
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetStatus(ctx, id, final); err != nil {
			t.Fatal(err)
		}
		if err := s.SetStatus(ctx, id, final); err != nil {
			t.Fatalf("repeating %s: %v", final, err)
		}
		for _, other := range []ports.TripStatus{ports.TripLoading, ports.TripTravelling, ports.TripArrived, ports.TripCancelled} {
			if other == final {
				continue
			}
			if err := s.SetStatus(ctx, id, other); !errors.Is(err, ports.ErrTripFinal) {
				t.Fatalf("%s -> %s: got %v", final, other, err)
			}
		}
	}
	if recs, err := s.Active(ctx); err != nil || len(recs) != 0 {
		t.Fatalf("final trip came back: %+v %v", recs, err)
	}
}

// creationOrder: Active lists trips in the order they were created, past
// ten so a string sort ("c10" < "c2") would be caught.
func creationOrder(t *testing.T, s ports.TripStore) {
	var want []string
	for range 12 {
		id, err := s.Create(ctx, Sample())
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
	}
	// Updating the first trip moves its row in a heap table, so a store
	// that relies on physical order instead of sorting is caught.
	if err := s.SetStatus(ctx, want[0], ports.TripTravelling); err != nil {
		t.Fatal(err)
	}
	recs, err := s.Active(ctx)
	if err != nil || len(recs) != len(want) {
		t.Fatalf("got %d records: %v", len(recs), err)
	}
	for i, r := range recs {
		if r.Trip.Caravan != want[i] {
			t.Fatalf("position %d: %s, want %s", i, r.Trip.Caravan, want[i])
		}
	}
}

// exactIDs: only the spelling Create returned names a trip.
func exactIDs(t *testing.T, s ports.TripStore) {
	id, err := s.Create(ctx, Sample())
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{id[:1] + "0" + id[1:], id[:1] + "+" + id[1:], id[1:], id[:1], " " + id, id + " "} {
		if err := s.SetStatus(ctx, alias, ports.TripArrived); !errors.Is(err, ports.ErrUnknownTrip) {
			t.Fatalf("%q: got %v", alias, err)
		}
	}
	if recs, _ := s.Active(ctx); len(recs) != 1 || recs[0].Status != ports.TripLoading {
		t.Fatalf("an alias changed %s: %+v", id, recs)
	}
}
