package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// tripMap is a minimal ports.TripStore. Store behaviour is covered by the
// adapters' tests.
type tripMap struct {
	next       int
	recs       map[string]ports.TripRecord
	failCancel int // the next this many SetStatus(TripCancelled) calls fail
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
	if st == ports.TripCancelled && s.failCancel > 0 {
		s.failCancel--
		return errors.New("store down")
	}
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
	sort.Slice(out, func(i, j int) bool { return out[i].Trip.Caravan < out[j].Trip.Caravan })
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
	if tr, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 0); !errors.Is(err, ports.ErrRetryable) || !errors.Is(err, ErrLoadPending) || tr.Caravan != "c1" {
		t.Fatalf("got %+v, %v", tr, err)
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
	// Before the next tick: the trip that arrived while down is queued for
	// unloading, not counted on the map.
	total := 0
	for _, n := range restart.Caravans() {
		total += n
	}
	if total != 2 {
		t.Fatalf("%d caravans on the map after restore, want 2 (arrived one excluded)", total)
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
	for _, f := range a {
		for id, vs := range f.Zones {
			if !slices.IsSortedFunc(vs, func(x, y CaravanView) int { return strings.Compare(x.Caravan, y.Caravan) }) {
				t.Fatalf("tick %d zone %v not in caravan order: %+v", f.Tick, id, vs)
			}
		}
	}
}

// TestRestoreSkipsBadRecords: stored records that cannot run are skipped
// and reported, and records after them are still restored.
func TestRestoreSkipsBadRecords(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	good, err := w.Dispatch(ctx, 0, "asha", "kaveri", "ambergate", map[domain.Asset]int64{domain.Rice: 5}, 0)
	if err != nil {
		t.Fatal(err)
	}
	route, _ := domain.Coast().RouteBetween("kaveri", "saltmere")
	base := domain.Trip{Owner: "asha", Route: route, Speed: RoadSpeed, Cargo: map[domain.Asset]int64{domain.Rice: 1}}
	zero, empty, offmap, offmapTo := base, base, base, base
	zero.Caravan, zero.Speed = "b1", 0
	empty.Caravan, empty.Cargo = "b2", nil
	offmap.Caravan = "b3"
	offmap.Route.From = "atlantis"
	offmapTo.Caravan = "b4"
	offmapTo.Route.To = "atlantis"
	// b* sort before c1, so the bad records are read first.
	s.recs["b1"] = ports.TripRecord{Trip: zero, Status: ports.TripTravelling}
	s.recs["b2"] = ports.TripRecord{Trip: empty, Status: ports.TripLoading}
	s.recs["b3"] = ports.TripRecord{Trip: offmap, Status: ports.TripTravelling}
	s.recs["b4"] = ports.TripRecord{Trip: offmapTo, Status: ports.TripTravelling}

	restart, _ := NewWorld(domain.Coast(), l, s)
	err = restart.Restore(ctx, 1)
	for _, id := range []string{"b1", "b2", "b3", "b4"} {
		if err == nil || !strings.Contains(err.Error(), "skip stored trip "+id) {
			t.Fatalf("%s not reported: %v", id, err)
		}
	}
	if f, err := restart.Tick(ctx, 1); err != nil || countViews(f) != 1 || f.Zones[restart.Map().ZoneOf(good.Position(1))][0].Caravan != good.Caravan {
		t.Fatalf("good trip not restored: %v, %d on map", err, countViews(f))
	}
	if s.recs["b2"].Status != ports.TripLoading {
		t.Fatal("skipped record was changed")
	}
}

// TestRestoreQueuesFailedLoads: a transient load failure at boot is
// reported and retried, and does not stop later records.
func TestRestoreQueuesFailedLoads(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	route, _ := domain.Coast().RouteBetween("kaveri", "saltmere")
	rice := map[domain.Asset]int64{domain.Rice: 5}
	id, _ := s.Create(ctx, domain.Trip{Owner: "asha", Route: route, Speed: RoadSpeed, Cargo: rice})
	later, err := w.Dispatch(ctx, 0, "asha", "kaveri", "ambergate", rice, 0)
	if err != nil {
		t.Fatal(err)
	}
	restart, _ := NewWorld(domain.Coast(), l, s)
	l.retryable = 1
	if err := restart.Restore(ctx, 1); !errors.Is(err, ports.ErrRetryable) {
		t.Fatalf("got %v", err)
	}
	if s.recs[id].Status != ports.TripLoading || restart.Caravans()[restart.Map().ZoneOf(later.Position(1))] != 1 {
		t.Fatal("failed load stopped the restore")
	}
	if f, err := restart.Tick(ctx, 1); err != nil || countViews(f) != 2 || s.recs[id].Status != ports.TripTravelling {
		t.Fatalf("queued load not retried: %v", err)
	}
}

// TestRefusedLoadCancelIsRetriedNotTheLoad: when the load is refused but
// the cancel cannot be stored, only the cancel is retried, so goods the
// owner gets later never start the trip.
func TestRefusedLoadCancelIsRetriedNotTheLoad(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	s.failCancel = 2 // at Dispatch and on the first retry
	trip, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 51}, 0)
	if !errors.Is(err, ErrLoadPending) || !errors.Is(err, domain.ErrInsufficientFunds) || trip.Caravan != "c1" {
		t.Fatalf("got %+v, %v", trip, err)
	}
	if s.recs["c1"].Status != ports.TripLoading {
		t.Fatal("status")
	}
	l.fund("asha", domain.Rice, 10)
	if _, err := w.Tick(ctx, 1); err == nil || s.recs["c1"].Status != ports.TripLoading {
		t.Fatalf("failed retry not reported or not kept: %v, status %s", err, s.recs["c1"].Status)
	}
	if f, err := w.Tick(ctx, 2); err != nil || countViews(f) != 0 || s.recs["c1"].Status != ports.TripCancelled {
		t.Fatalf("cancel not retried: %v, status %s", err, s.recs["c1"].Status)
	}
	if bal(l, domain.CargoAccount("asha", "c1"), domain.Rice) != 0 || bal(l, domain.PlayerAccount("kaveri", "asha"), domain.Rice) != 60 {
		t.Fatal("refused trip loaded later")
	}
}

// TestLoadRetriedUntilItSettles: a load that keeps failing stays queued
// and is retried with backoff until it lands.
func TestLoadRetriedUntilItSettles(t *testing.T) {
	ctx := context.Background()
	w, l, s := newTestWorld(t)
	l.retryable = 3 // Dispatch and the next two attempts fail
	if _, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 0); !errors.Is(err, ErrLoadPending) {
		t.Fatalf("got %v", err)
	}
	failures := 0
	for tick := int64(1); tick <= 20 && s.recs["c1"].Status == ports.TripLoading; tick++ {
		if _, err := w.Tick(ctx, tick); errors.Is(err, ports.ErrRetryable) {
			failures++
		}
	}
	if s.recs["c1"].Status != ports.TripTravelling || failures != 2 {
		t.Fatalf("status %s after %d failed retries", s.recs["c1"].Status, failures)
	}
}

// TestFailingUnloadBacksOff: an unload the ledger keeps refusing is tried
// a bounded number of times, not on every tick, and lands once it can.
func TestFailingUnloadBacksOff(t *testing.T) {
	ctx := context.Background()
	w, l, _ := newTestWorld(t)
	trip, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 0)
	if err != nil {
		t.Fatal(err)
	}
	arrive := trip.ArrivalTick()
	l.retryable = 1 << 30 // the ledger refuses everything
	attempts := 0
	const down = 1100 // 55 s of ticks
	for tick := arrive; tick < arrive+down; tick++ {
		before := l.retryable
		w.Tick(ctx, tick) //nolint:errcheck // failures are expected
		attempts += before - l.retryable
	}
	// Gaps of 1, 2, 4... 64 ticks, then every 100: about 17 tries, not 1000.
	if attempts > 20 || attempts < 10 {
		t.Fatalf("%d unload attempts in %d ticks", attempts, down)
	}
	l.retryable = 0
	landed := false
	for tick := arrive + down; tick < arrive+down+maxRetryDelay+1 && !landed; tick++ {
		f, _ := w.Tick(ctx, tick)
		landed = len(f.Arrivals) == 1
	}
	if !landed || bal(l, domain.PlayerAccount("saltmere", "asha"), domain.Rice) != 5 {
		t.Fatal("unload did not land within one backoff period of the ledger recovering")
	}
}

// TestLateLoadOfArrivedTripUnloads: a load that settles after the trip
// would already have arrived goes straight to unloading.
func TestLateLoadOfArrivedTripUnloads(t *testing.T) {
	ctx := context.Background()
	w, l, _ := newTestWorld(t)
	l.retryable = 1
	trip, _ := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 0)
	f, err := w.Tick(ctx, trip.ArrivalTick()+10)
	if err != nil || len(f.Arrivals) != 1 || countViews(f) != 0 {
		t.Fatalf("%v, %d arrivals, %d on map", err, len(f.Arrivals), countViews(f))
	}
	if bal(l, domain.PlayerAccount("saltmere", "asha"), domain.Rice) != 5 {
		t.Fatal("not unloaded")
	}
}

// TestTwoArrivalsInOneTick: each caravan's unload is its own entry.
func TestTwoArrivalsInOneTick(t *testing.T) {
	ctx := context.Background()
	w, l, _ := newTestWorld(t)
	l.fund("ravi", domain.Rice, 50)
	a, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Dispatch(ctx, 0, "ravi", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 7}, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := w.Tick(ctx, a.ArrivalTick()); err != nil || len(f.Arrivals) != 2 {
		t.Fatalf("%v, %d arrivals", err, len(f.Arrivals))
	}
	if bal(l, domain.PlayerAccount("saltmere", "asha"), domain.Rice) != 5 || bal(l, domain.PlayerAccount("saltmere", "ravi"), domain.Rice) != 7 {
		t.Fatal("an unload was lost")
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
