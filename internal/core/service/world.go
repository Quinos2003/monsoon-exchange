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
	world  domain.World
	ledger ports.Ledger
	store  ports.TripStore
	bands  ports.BandStore // nil disables raids

	raidMu  sync.Mutex // serialises Attack and Dock
	mu      sync.Mutex
	now     int64 // the latest tick seen by Restore or Tick
	zones   map[domain.ZoneID]*zone
	pending []domain.Trip // arrived, unload not yet posted
	loading []domain.Trip // load failed for a reason other than funds
}

// NewWorld validates w and returns an empty world. Call Restore before the
// first Tick to resume stored trips.
func NewWorld(w domain.World, ledger ports.Ledger, store ports.TripStore) (*World, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	x := &World{world: w, ledger: ledger, store: store, zones: map[domain.ZoneID]*zone{}}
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
// the error is returned and the load is retried every tick until it
// settles, so cargo is never stranded in a caravan nobody moves.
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
	if err := x.load(ctx, trip); err != nil {
		if !errors.Is(err, domain.ErrInsufficientFunds) {
			x.mu.Lock()
			x.loading = append(x.loading, trip)
			x.mu.Unlock()
		}
		return domain.Trip{}, err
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
				return errors.Join(err, serr)
			}
		}
		return err
	}
	return x.store.SetStatus(ctx, t.Caravan, ports.TripTravelling)
}

// Restore resumes every stored trip: loads interrupted by a crash are
// retried, and travelling caravans rejoin the zone they are in at tick
// (or the arrival queue if they got there while the server was down).
func (x *World) Restore(ctx context.Context, tick int64) error {
	x.advance(tick)
	if err := x.restoreBands(ctx); err != nil {
		return fmt.Errorf("restore bands: %w", err)
	}
	recs, err := x.store.Active(ctx)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.Status == ports.TripLoading {
			if err := x.load(ctx, r.Trip); errors.Is(err, domain.ErrInsufficientFunds) {
				continue
			} else if err != nil {
				return fmt.Errorf("resume load of %s: %w", r.Trip.Caravan, err)
			}
		}
		x.place(r.Trip, tick)
	}
	return nil
}

// Tick advances every zone to tick in parallel, hands caravans that
// crossed a zone edge to their new zone, and unloads arrivals. Arrivals
// whose unload fails stay queued and are retried next tick; the error is
// returned so the caller can log it.
func (x *World) Tick(ctx context.Context, tick int64) (Frame, error) {
	x.advance(tick)
	var errs []error
	x.mu.Lock()
	loading := x.loading
	x.loading = nil
	x.mu.Unlock()
	for _, t := range loading {
		switch err := x.load(ctx, t); {
		case err == nil:
			x.place(t, tick)
		case errors.Is(err, domain.ErrInsufficientFunds):
		default:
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
		if err := x.unload(ctx, t); err != nil {
			errs = append(errs, fmt.Errorf("unload %s: %w", t.Caravan, err))
			retry = append(retry, t)
			continue
		}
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
