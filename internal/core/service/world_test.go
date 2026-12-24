package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// tripMap is a minimal ports.TripStore. Store behaviour is covered by the
// adapters' tests.
type tripMap struct {
	next int
	recs map[string]ports.TripRecord
}

func (s *tripMap) Create(_ context.Context, t domain.Trip) (string, error) {
	if s.recs == nil {
		s.recs = map[string]ports.TripRecord{}
	}
	s.next++
	t.Caravan = fmt.Sprintf("c%d", s.next)
	s.recs[t.Caravan] = ports.TripRecord{Trip: t, Status: ports.TripLoading}
	return t.Caravan, nil
}

func (s *tripMap) SetStatus(_ context.Context, id string, st ports.TripStatus) error {
	r := s.recs[id]
	r.Status = st
	s.recs[id] = r
	return nil
}

func (s *tripMap) Active(context.Context) ([]ports.TripRecord, error) {
	var out []ports.TripRecord
	for _, r := range s.recs {
		if r.Status == ports.TripLoading || r.Status == ports.TripTravelling {
			out = append(out, r)
		}
	}
	return out, nil
}

func newTestWorld(t *testing.T) (*World, *mapLedger, *tripMap) {
	t.Helper()
	l, s := newMapLedger(), &tripMap{}
	w, err := NewWorld(domain.Coast(), l, s)
	if err != nil {
		t.Fatal(err)
	}
	l.fund("asha", domain.Rice, 50)
	return w, l, s
}

func bal(l *mapLedger, id domain.AccountID, a domain.Asset) int64 {
	return l.bal[domain.BalanceKey{Account: id, Asset: a}]
}

func TestCaravanCarriesCargoAcrossZones(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	trip, err := w.Dispatch(ctx, 1000, "asha", "kaveri", "ambergate", map[domain.Asset]int64{domain.Rice: 20}, 0)
	if err != nil {
		t.Fatal(err)
	}
	cargo := domain.CargoAccount("asha", trip.Caravan)
	if bal(l, domain.PlayerAccount("kaveri", "asha"), domain.Rice) != 30 || bal(l, cargo, domain.Rice) != 20 {
		t.Fatal("load not posted")
	}
	if s.recs[trip.Caravan].Status != ports.TripTravelling || trip.Speed != SeaSpeed {
		t.Fatalf("trip %+v status %s", trip, s.recs[trip.Caravan].Status)
	}
	zones := map[domain.ZoneID]bool{}
	arrive := trip.ArrivalTick()
	for tick := int64(1001); tick <= arrive; tick++ {
		f, err := w.Tick(ctx, tick)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for id, vs := range f.Zones {
			for _, v := range vs {
				seen++
				zones[id] = true
				if v.Pos != trip.Position(tick) || w.Map().ZoneOf(v.Pos) != id {
					t.Fatalf("tick %d: %+v in %v", tick, v, id)
				}
			}
		}
		if tick < arrive && (seen != 1 || len(f.Arrivals) != 0) {
			t.Fatalf("tick %d: %d views, %d arrivals", tick, seen, len(f.Arrivals))
		}
		if tick == arrive && (seen != 0 || len(f.Arrivals) != 1) {
			t.Fatalf("arrival tick: %d views, %d arrivals", seen, len(f.Arrivals))
		}
	}
	if len(zones) < 3 {
		t.Fatalf("caravan visited %d zones; route should cross several", len(zones))
	}
	if bal(l, cargo, domain.Rice) != 0 || bal(l, domain.PlayerAccount("ambergate", "asha"), domain.Rice) != 20 {
		t.Fatal("unload not posted")
	}
	if s.recs[trip.Caravan].Status != ports.TripArrived {
		t.Fatal("not marked arrived")
	}
	if f, _ := w.Tick(ctx, arrive+1); len(f.Arrivals) != 0 {
		t.Fatal("unloaded twice")
	}
}

func TestDispatchRejects(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	rice := map[domain.Asset]int64{domain.Rice: 20}
	if _, err := w.Dispatch(ctx, 0, "asha", "kaveri", "atlantis", rice, 0); !errors.Is(err, ErrUnknownPort) {
		t.Fatalf("got %v", err)
	}
	if _, err := w.Dispatch(ctx, 0, "asha", "saltmere", "tamraghat", rice, 0); !errors.Is(err, domain.ErrNoRoute) {
		t.Fatalf("got %v", err)
	}
	if _, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 0}, 0); !errors.Is(err, domain.ErrInvalidTrip) {
		t.Fatalf("got %v", err)
	}
	if _, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 51}, 0); !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("got %v", err)
	}
	if len(s.recs) != 1 || s.recs["c1"].Status != ports.TripCancelled {
		t.Fatalf("store %+v", s.recs)
	}
	if bal(l, domain.PlayerAccount("kaveri", "asha"), domain.Rice) != 50 {
		t.Fatal("cargo moved")
	}
	if f, _ := w.Tick(ctx, 1); countViews(f) != 0 {
		t.Fatal("cancelled caravan on the map")
	}
}

func countViews(f Frame) int {
	n := 0
	for _, vs := range f.Zones {
		n += len(vs)
	}
	return n
}

func TestFailedLoadAndUnloadAreRetried(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	l.retryable = 1
	if _, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 0); !errors.Is(err, ports.ErrRetryable) {
		t.Fatalf("got %v", err)
	}
	if s.recs["c1"].Status != ports.TripLoading {
		t.Fatal("status")
	}
	if f, err := w.Tick(ctx, 1); err != nil || countViews(f) != 1 || s.recs["c1"].Status != ports.TripTravelling {
		t.Fatalf("load not retried: %v", err)
	}
	trip := s.recs["c1"].Trip
	trip.Caravan = "c1"
	l.retryable = 1
	if f, err := w.Tick(ctx, trip.ArrivalTick()); err == nil || len(f.Arrivals) != 0 {
		t.Fatal("unload failure not reported")
	}
	if f, err := w.Tick(ctx, trip.ArrivalTick()+1); err != nil || len(f.Arrivals) != 1 {
		t.Fatalf("unload not retried: %v", err)
	}
	if bal(l, domain.PlayerAccount("saltmere", "asha"), domain.Rice) != 5 {
		t.Fatal("cargo lost")
	}
}

func TestRestoreResumesTrips(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	rice := map[domain.Asset]int64{domain.Rice: 5}
	mid, _ := w.Dispatch(ctx, 0, "asha", "kaveri", "ambergate", rice, 0)
	done, _ := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", rice, 0)
	// A crash between storing a trip and loading it.
	route, _ := domain.Coast().RouteBetween("kaveri", "indrasar")
	id, _ := s.Create(ctx, domain.Trip{Owner: "asha", Route: route, Depart: 0, Speed: RoadSpeed, Cargo: rice})

	restart, err := NewWorld(domain.Coast(), l, s)
	if err != nil {
		t.Fatal(err)
	}
	now := done.ArrivalTick() + 1
	if mid.ArrivalTick() <= now {
		t.Fatal("test needs kaveri-ambergate to outlast kaveri-saltmere")
	}
	if err := restart.Restore(ctx, now); err != nil {
		t.Fatal(err)
	}
	if s.recs[id].Status != ports.TripTravelling || bal(l, domain.CargoAccount("asha", id), domain.Rice) != 5 {
		t.Fatal("interrupted load not resumed")
	}
	f, err := restart.Tick(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Arrivals) != 1 || f.Arrivals[0].Caravan != done.Caravan || countViews(f) != 2 {
		t.Fatalf("arrivals %+v, %d on map", f.Arrivals, countViews(f))
	}
	if bal(l, domain.PlayerAccount("saltmere", "asha"), domain.Rice) != 5 {
		t.Fatal("arrival while down not unloaded")
	}
}

func TestWorldTickIsDeterministic(t *testing.T) {
	ctx := context.Background()
	run := func() []Frame {
		w, l, _ := newTestWorld(t)
		l.fund("ravi", domain.Rice, 50)
		var frames []Frame
		for tick := int64(0); tick < 4000; tick++ {
			if tick%500 == 0 {
				for _, p := range []struct{ who, from, to string }{{"asha", "kaveri", "ambergate"}, {"ravi", "kaveri", "indrasar"}} {
					if _, err := w.Dispatch(ctx, tick, p.who, p.from, p.to, map[domain.Asset]int64{domain.Rice: 1}, 0); err != nil {
						t.Fatal(err)
					}
				}
			}
			f, err := w.Tick(ctx, tick)
			if err != nil {
				t.Fatal(err)
			}
			frames = append(frames, f)
		}
		return frames
	}
	a, b := run(), run()
	if !reflect.DeepEqual(a, b) {
		t.Fatal("two runs of the same dispatches produced different frames")
	}
}

func TestWorldNowFollowsTicks(t *testing.T) {
	w, _, _ := newTestWorld(t)
	ctx := context.Background()
	if err := w.Restore(ctx, 40); err != nil || w.Now() != 40 {
		t.Fatalf("now %d %v", w.Now(), err)
	}
	_, _ = w.Tick(ctx, 45)
	_, _ = w.Tick(ctx, 44) // a late tick never moves the clock back
	if w.Now() != 45 {
		t.Fatalf("now %d", w.Now())
	}
}
