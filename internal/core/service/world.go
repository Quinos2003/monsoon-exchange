package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// Caravan speeds in metres per tick: about 160 m/s on roads and 280 m/s at
// sea in game time, so the longest coast route takes a few minutes.
const (
	RoadSpeed = 8
	SeaSpeed  = 14
)

// WorldActor scopes the world's ledger entries.
const WorldActor = "world"

// ErrUnknownPort is returned for a port not on the map.
var ErrUnknownPort = errors.New("unknown port")

// ErrLoadPending is returned by Dispatch, next to the stored trip, when the
// trip's outcome is not settled yet: the load failed transiently and is
// retried every tick, or the load was refused but marking the trip
// cancelled failed and that is retried instead. In the first case the
// caravan may still depart; in the second it will be cancelled once the
// store recovers (unless the server restarts first, see Restore). Either
// way callers must not retry Dispatch on this error, or the goods can ship
// twice; use the returned trip's Caravan to follow it.
var ErrLoadPending = errors.New("caravan load pending")

// ErrTripStoreUnavailable wraps a Restore failure to read the trip store at
// all. Any other Restore error reports individual records that were
// skipped or queued for retry, and the world still runs.
var ErrTripStoreUnavailable = errors.New("trip store unavailable")

// ErrBandStoreUnavailable wraps a Restore failure to read the band store.
// Like ErrTripStoreUnavailable it means nothing was restored.
var ErrBandStoreUnavailable = errors.New("band store unavailable")

// ErrRouteClosed is returned for a sea lane closed by the monsoon.
var ErrRouteClosed = errors.New("route closed this season")

// CaravanView is a caravan as clients see it.
type CaravanView struct {
	Caravan   string
	Owner     string
	From, To  string
	Pos       domain.Point
	Travelled int64
	Length    int64
}

// BandView is a raider band as clients see it.
type BandView struct {
	Owner  string
	Pos    domain.Point
	Target domain.Point
}

// Frame is the result of one tick: every zone's caravans and bands, and
// the trips that finished this tick.
type Frame struct {
	Tick     int64
	Zones    map[domain.ZoneID][]CaravanView
	Bands    map[domain.ZoneID][]BandView
	Arrivals []domain.Trip
}

// zone is one zone server's state: the caravans currently inside it. Each
// zone steps on its own goroutine; caravans that leave are handed to their
// new zone after every zone has stepped.
type zone struct {
	id    domain.ZoneID
	trips map[string]domain.Trip
	bands map[string]domain.Band // by owner
}

// step advances the zone to tick and reports caravans that left it and
// caravans that arrived. It reads only its own state, so zones step in
// parallel.
func (z *zone) step(w domain.World, tick int64) (views []CaravanView, out, arrived []domain.Trip, bands []BandView, outBands []domain.Band) {
	ids := make([]string, 0, len(z.trips))
	for id := range z.trips {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t := z.trips[id]
		if t.Arrived(tick) {
			delete(z.trips, id)
			arrived = append(arrived, t)
			continue
		}
		pos := t.Position(tick)
		if w.ZoneOf(pos) != z.id {
			delete(z.trips, id)
			out = append(out, t)
			continue
		}
		views = append(views, view(t, tick))
	}
	owners := make([]string, 0, len(z.bands))
	for o := range z.bands {
		owners = append(owners, o)
	}
	sort.Strings(owners)
	for _, o := range owners {
		b := z.bands[o].Step()
		if w.ZoneOf(b.Pos) != z.id {
			delete(z.bands, o)
			outBands = append(outBands, b)
			continue
		}
		z.bands[o] = b
		bands = append(bands, bandView(b))
	}
	return views, out, arrived, bands, outBands
}

func bandView(b domain.Band) BandView { return BandView{Owner: b.Owner, Pos: b.Pos, Target: b.Target} }

func view(t domain.Trip, tick int64) CaravanView {
	return CaravanView{Caravan: t.Caravan, Owner: t.Owner, From: t.Route.From, To: t.Route.To,
		Pos: t.Position(tick), Travelled: t.Travelled(tick), Length: t.Route.Path.Length()}
}

// World runs caravans across the map's zones. Movement is authoritative
// here and deterministic (domain.Trip); the ledger moves the cargo: a load
// entry when a caravan departs and an unload entry at its destination,
// both idempotent per caravan.
type World struct {
	world    domain.World
	ledger   ports.Ledger
	store    ports.TripStore
	bands    ports.BandStore // nil disables raids
	raidSeed []byte          // keys raid rolls; never logged
	// raided marks caravans looted this trip (guarded by mu; dropped when
	// the caravan leaves the road). The loot entry's key is the durable
	// record; this only saves a roll.
	raided map[string]bool

	raidMu     sync.Mutex // serialises Attack and Dock
	mu         sync.Mutex
	now        int64 // the latest tick seen by Restore or Tick
	zones      map[domain.ZoneID]*zone
	pending    []domain.Trip // arrived, unload not yet posted
	loading    []domain.Trip // load failed for a reason other than funds
	cancelling []string      // load refused, TripCancelled not yet stored
	// backoff spaces out retries of a failing load or unload, keyed by
	// loadKey or unloadKey. Only Tick reads or writes it.
	backoff map[string]retryState
}

// NewWorld validates w and returns an empty world. Call Restore before the
// first Tick to resume stored trips.
func NewWorld(w domain.World, ledger ports.Ledger, store ports.TripStore) (*World, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	x := &World{world: w, ledger: ledger, store: store, zones: map[domain.ZoneID]*zone{}, backoff: map[string]retryState{}, raided: map[string]bool{}}
	for _, id := range w.Zones() {
		x.zones[id] = &zone{id: id, trips: map[string]domain.Trip{}, bands: map[string]domain.Band{}}
	}
	return x, nil
}

// Map returns the static world.
func (x *World) Map() domain.World { return x.world }

// Now returns the latest tick passed to Restore or Tick: the departure
// tick for caravans dispatched now.
func (x *World) Now() int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.now
}

func (x *World) advance(tick int64) {
	x.mu.Lock()
	x.now = max(x.now, tick)
	x.mu.Unlock()
}

func loadKey(caravan string) string   { return "load:" + caravan }
func unloadKey(caravan string) string { return "unload:" + caravan }

// Dispatch sends owner's cargo from one port to another, departing at
// tick, with escorts hired for domain.EscortFee each (paid in the same
// entry as the load). The trip is stored first, then the cargo is loaded; if the owner
// lacks the goods the trip is cancelled and the ledger error returned. If
// the load fails any other way (the entry may or may not have committed),
// Dispatch returns the stored trip and an error matching ErrLoadPending,
// and the load is retried every tick until it settles, so cargo is never
// stranded in a caravan nobody moves. Do not retry Dispatch on
// ErrLoadPending.
func (x *World) Dispatch(ctx context.Context, tick int64, owner, from, to string, cargo map[domain.Asset]int64, escorts int64) (domain.Trip, error) {
	if _, ok := x.world.Port(from); !ok {
		return domain.Trip{}, fmt.Errorf("%w: %s", ErrUnknownPort, from)
	}
	if _, ok := x.world.Port(to); !ok {
		return domain.Trip{}, fmt.Errorf("%w: %s", ErrUnknownPort, to)
	}
	route, err := x.world.RouteBetween(from, to)
	if err != nil {
		return domain.Trip{}, err
	}
	// The season at departure fixes the trip: the monsoon closes sea lanes
	// and floods slow roads.
	season, _ := domain.SeasonAt(tick)
	speed := int64(RoadSpeed) * season.RoadSpeedPct() / 100
	if route.Sea {
		if !season.SeaOpen() {
			return domain.Trip{}, fmt.Errorf("%w: %s to %s in the %s", ErrRouteClosed, from, to, season)
		}
		speed = SeaSpeed
	}
	trip := domain.Trip{Caravan: "pending", Owner: owner, Route: route, Depart: tick, Speed: speed, Cargo: maps.Clone(cargo), Escorts: escorts}
	if err := trip.Validate(); err != nil {
		return domain.Trip{}, err
	}
	if trip.Caravan, err = x.store.Create(ctx, trip); err != nil {
		return domain.Trip{}, err
	}
	switch err := x.load(ctx, trip); {
	case err == nil:
	case errors.Is(err, errCancelPending):
		return trip, fmt.Errorf("%w: %w", ErrLoadPending, err)
	case errors.Is(err, domain.ErrInsufficientFunds):
		return domain.Trip{}, err
	default:
		x.mu.Lock()
		x.loading = append(x.loading, trip)
		x.mu.Unlock()
		return trip, fmt.Errorf("%w: %w", ErrLoadPending, err)
	}
	x.place(trip, trip.Depart)
	return trip, nil
}

// place puts a loaded trip where it is at tick: in its zone, or in the
// arrival queue if it is already there.
func (x *World) place(t domain.Trip, tick int64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if t.Arrived(tick) {
		x.pending = append(x.pending, t)
		return
	}
	x.zones[x.world.ZoneOf(t.Position(tick))].trips[t.Caravan] = t
}

// load posts the load entry for a stored trip and records the outcome.
// Retrying it is safe: the entry is keyed by caravan.
func (x *World) load(ctx context.Context, t domain.Trip) error {
	e, err := domain.CargoEntry(loadKey(t.Caravan), domain.EntryLoad, t.Route.From, t.Owner, t.Caravan, t.Cargo)
	if err == nil && t.Escorts > 0 {
		e, err = e.WithEscortFee(t.Route.From, t.Owner, t.Escorts*domain.EscortFee)
	}
	if err == nil {
		_, err = x.ledger.Post(ctx, WorldActor, e)
	}
	if err != nil {
		if errors.Is(err, domain.ErrInsufficientFunds) {
			if serr := x.store.SetStatus(context.WithoutCancel(ctx), t.Caravan, ports.TripCancelled); serr != nil {
				// Retry only the cancel: retrying the load could start
				// the trip after the owner was told it was refused.
				x.mu.Lock()
				x.cancelling = append(x.cancelling, t.Caravan)
				x.mu.Unlock()
				return fmt.Errorf("%w: %w: %w", errCancelPending, err, serr)
			}
		}
		return err
	}
	return x.store.SetStatus(ctx, t.Caravan, ports.TripTravelling)
}

// errCancelPending marks a refused load whose TripCancelled write failed
// and was queued for retry.
var errCancelPending = errors.New("cancel pending")

// checkStored rejects a stored trip the world cannot run: one that fails
// domain validation (a zero speed would divide by zero) or whose ports are
// not on this map.
func (x *World) checkStored(t domain.Trip) error {
	if err := t.Validate(); err != nil {
		return err
	}
	for _, p := range []string{t.Route.From, t.Route.To} {
		if _, ok := x.world.Port(p); !ok {
			return fmt.Errorf("%w: %s", ErrUnknownPort, p)
		}
	}
	return nil
}

// Restore resumes every stored trip: loads interrupted by a crash are
// retried, and travelling caravans rejoin the zone they are in at tick
// (or the arrival queue if they got there while the server was down).
// One bad record never stops the rest: a stored trip that fails checkStored
// is skipped and left as stored for an operator, a load that fails
// transiently is queued for retry like Dispatch's, and every problem is
// returned joined. Known limit: cancels queued by a refused load live only
// in memory, so after a crash Restore retries that trip's load, which can
// start it if the owner now holds the goods. The ledger stays consistent.
func (x *World) Restore(ctx context.Context, tick int64) error {
	x.advance(tick)
	bandSkips, err := x.restoreBands(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBandStoreUnavailable, err)
	}
	recs, err := x.store.Active(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrTripStoreUnavailable, err)
	}
	var errs []error
	if bandSkips != nil {
		errs = append(errs, bandSkips)
	}
	for _, r := range recs {
		if err := x.checkStored(r.Trip); err != nil {
			errs = append(errs, fmt.Errorf("skip stored trip %s: %w", r.Trip.Caravan, err))
			continue
		}
		if r.Status == ports.TripLoading {
			switch err := x.load(ctx, r.Trip); {
			case err == nil:
			case errors.Is(err, errCancelPending):
				errs = append(errs, fmt.Errorf("cancel %s: %w", r.Trip.Caravan, err))
				continue
			case errors.Is(err, domain.ErrInsufficientFunds):
				continue
			default:
				errs = append(errs, fmt.Errorf("resume load of %s: %w", r.Trip.Caravan, err))
				x.mu.Lock()
				x.loading = append(x.loading, r.Trip)
				x.mu.Unlock()
				continue
			}
		}
		x.place(r.Trip, tick)
	}
	return errors.Join(errs...)
}

// Tick advances every zone to tick in parallel, hands caravans that
// crossed a zone edge to their new zone, and unloads arrivals. Arrivals
// whose unload fails stay queued and are retried next tick; the error is
// returned so the caller can log it.
// Tick is not safe for concurrent use: it keeps retry backoff state
// without a lock, so exactly one caller (the ticker) may drive it.
func (x *World) Tick(ctx context.Context, tick int64) (Frame, error) {
	x.advance(tick)
	var errs []error
	x.mu.Lock()
	loading, cancelling := x.loading, x.cancelling
	x.loading, x.cancelling = nil, nil
	x.mu.Unlock()
	for _, id := range cancelling {
		if err := x.store.SetStatus(ctx, id, ports.TripCancelled); err != nil {
			errs = append(errs, fmt.Errorf("cancel %s: %w", id, err))
			x.mu.Lock()
			x.cancelling = append(x.cancelling, id)
			x.mu.Unlock()
		}
	}
	for _, t := range loading {
		key := loadKey(t.Caravan)
		if !x.due(key, tick) {
			x.mu.Lock()
			x.loading = append(x.loading, t)
			x.mu.Unlock()
			continue
		}
		switch err := x.load(ctx, t); {
		case err == nil:
			delete(x.backoff, key)
			x.place(t, tick)
		case errors.Is(err, errCancelPending):
			delete(x.backoff, key)
			errs = append(errs, fmt.Errorf("cancel %s: %w", t.Caravan, err))
		case errors.Is(err, domain.ErrInsufficientFunds):
			delete(x.backoff, key)
		default:
			x.failed(key, tick)
			errs = append(errs, fmt.Errorf("load %s: %w", t.Caravan, err))
			x.mu.Lock()
			x.loading = append(x.loading, t)
			x.mu.Unlock()
		}
	}

	x.mu.Lock()
	ids := x.world.Zones()
	type result struct {
		views        []CaravanView
		out, arrived []domain.Trip
		bands        []BandView
		outBands     []domain.Band
	}
	results := make([]result, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			r := &results[i]
			r.views, r.out, r.arrived, r.bands, r.outBands = x.zones[id].step(x.world, tick)
		})
	}
	wg.Wait()
	frame := Frame{Tick: tick, Zones: map[domain.ZoneID][]CaravanView{}, Bands: map[domain.ZoneID][]BandView{}}
	for i, id := range ids {
		frame.Zones[id] = results[i].views
		frame.Bands[id] = results[i].bands
	}
	// Handoff, in zone order so the result never depends on scheduling.
	for _, r := range results {
		for _, t := range r.out {
			to := x.world.ZoneOf(t.Position(tick))
			x.zones[to].trips[t.Caravan] = t
			frame.Zones[to] = append(frame.Zones[to], view(t, tick))
		}
		x.pending = append(x.pending, r.arrived...)
		for _, t := range r.arrived {
			delete(x.raided, t.Caravan) // off the road: no more raids
		}
		for _, b := range r.outBands {
			to := x.world.ZoneOf(b.Pos)
			x.zones[to].bands[b.Owner] = b
			frame.Bands[to] = append(frame.Bands[to], bandView(b))
		}
	}
	for id := range frame.Zones {
		sortViews(frame.Zones[id])
		sort.Slice(frame.Bands[id], func(i, j int) bool { return frame.Bands[id][i].Owner < frame.Bands[id][j].Owner })
	}
	saveBands := x.bands != nil && tick%bandSaveEvery == 0
	var toSave []domain.Band
	if saveBands {
		toSave = x.allBandsLocked()
	}
	arrivals := x.pending
	x.pending = nil
	x.mu.Unlock()

	var retry []domain.Trip
	for _, t := range arrivals {
		key := unloadKey(t.Caravan)
		if !x.due(key, tick) {
			retry = append(retry, t)
			continue
		}
		if err := x.unload(ctx, t); err != nil {
			x.failed(key, tick)
			errs = append(errs, fmt.Errorf("unload %s: %w", t.Caravan, err))
			retry = append(retry, t)
			continue
		}
		delete(x.backoff, key)
		frame.Arrivals = append(frame.Arrivals, t)
	}
	if len(retry) > 0 {
		x.mu.Lock()
		x.pending = append(retry, x.pending...)
		x.mu.Unlock()
	}
	for _, b := range toSave {
		if err := x.bands.Save(ctx, b); err != nil {
			errs = append(errs, fmt.Errorf("save band %s: %w", b.Owner, err))
		}
	}
	return frame, errors.Join(errs...)
}

func sortViews(v []CaravanView) {
	sort.Slice(v, func(i, j int) bool { return v[i].Caravan < v[j].Caravan })
}

// unload moves whatever the caravan still carries (raids may have taken
// some) into its owner's account at the destination. A raid racing the
// unload makes the entry overdraw; it fails and is retried next tick with
// the new balance.
func (x *World) unload(ctx context.Context, t domain.Trip) error {
	left, err := x.ledger.AccountBalances(ctx, domain.CargoAccount(t.Owner, t.Caravan))
	if err != nil {
		return err
	}
	cargo := map[domain.Asset]int64{}
	for a, n := range left {
		if n > 0 {
			cargo[a] = n
		}
	}
	if len(cargo) > 0 {
		e, err := domain.CargoEntry(unloadKey(t.Caravan), domain.EntryUnload, t.Route.To, t.Owner, t.Caravan, cargo)
		if err != nil {
			return err
		}
		if _, err := x.ledger.Post(ctx, WorldActor, e); err != nil {
			return err
		}
	}
	return x.store.SetStatus(ctx, t.Caravan, ports.TripArrived)
}

// Caravans returns how many caravans are on the map, per zone.
func (x *World) Caravans() map[domain.ZoneID]int {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := map[domain.ZoneID]int{}
	for id, z := range x.zones {
		out[id] = len(z.trips)
	}
	return out
}

// maxRetryDelay caps the wait between retries of a failing load or unload.
const maxRetryDelay = 5 * domain.TicksPerSecond

// retryState is one failing load or unload: how often it failed in a row
// and the first tick it may run again.
type retryState struct {
	attempts int
	next     int64
}

// due reports whether the load or unload keyed by key may run at tick.
func (x *World) due(key string, tick int64) bool {
	r, ok := x.backoff[key]
	return !ok || tick >= r.next
}

// failed records a failure at tick: the next try waits 1, 2, 4... ticks,
// up to maxRetryDelay.
func (x *World) failed(key string, tick int64) {
	r := x.backoff[key]
	r.attempts++
	r.next = tick + min(int64(1)<<min(r.attempts-1, 30), maxRetryDelay)
	x.backoff[key] = r
}
