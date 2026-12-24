package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

type bandMap map[string]domain.Band

func (m bandMap) Save(_ context.Context, b domain.Band) error { m[b.Owner] = b; return nil }
func (m bandMap) All(context.Context) ([]domain.Band, error) {
	var out []domain.Band
	for _, b := range m {
		out = append(out, b)
	}
	return out, nil
}

func raidWorld(t *testing.T) (*World, *mapLedger, bandMap) {
	t.Helper()
	w, l, _ := newTestWorld(t)
	bands := bandMap{}
	w.EnableRaids(bands)
	return w, l, bands
}

// findTick returns the first tick in [from, to) whose roll for ravi on
// caravan hits (want=true) or misses against defense.
func findTick(t *testing.T, caravan string, from, to, defense int64, want bool) int64 {
	t.Helper()
	for tick := from; tick < to; tick++ {
		if domain.RaidHits(domain.RaidRoll("ravi", caravan, tick), domain.BandStrength, defense) == want {
			return tick
		}
	}
	t.Fatalf("no tick in [%d,%d) with hit=%v", from, to, want)
	return 0
}

func TestRaidLootsAndCargoIsConserved(t *testing.T) {
	ctx := context.Background()
	w, l, bands := raidWorld(t)
	trip, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 40}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Attack(ctx, 1, "ravi", trip.Caravan); !errors.Is(err, ErrNoBand) {
		t.Fatalf("got %v", err)
	}
	if _, err := w.RaiseBand(ctx, "ravi", "kaveri"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RaiseBand(ctx, "ravi", "kaveri"); !errors.Is(err, ErrBandExists) {
		t.Fatalf("got %v", err)
	}
	if _, err := w.RaiseBand(ctx, "asha", "atlantis"); !errors.Is(err, ErrUnknownPort) {
		t.Fatalf("got %v", err)
	}
	if bands["ravi"].Pos != trip.Route.Path[0] {
		t.Fatal("band not saved at kaveri")
	}
	if _, err := w.RaiseBand(ctx, "asha", "kaveri"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Attack(ctx, 1, "asha", trip.Caravan); !errors.Is(err, ErrOwnCaravan) {
		t.Fatalf("got %v", err)
	}
	// The caravan is still near kaveri for the first ~70 ticks.
	hit := findTick(t, trip.Caravan, 1, 60, domain.CaravanDefense(0), true)
	res, err := w.Attack(ctx, hit, "ravi", trip.Caravan)
	if err != nil || !res.Hit || res.Loot[domain.Rice] != 10 || res.ReadyAt != hit+domain.AttackCooldown {
		t.Fatalf("hit %+v %v", res, err)
	}
	if _, err := w.Attack(ctx, hit+1, "ravi", trip.Caravan); !errors.Is(err, ErrNotReady) {
		t.Fatalf("attacked during cooldown: %v", err)
	}
	band := domain.CargoAccount("ravi", BandID)
	if bal(l, band, domain.Rice) != 10 || bal(l, domain.CargoAccount("asha", trip.Caravan), domain.Rice) != 30 {
		t.Fatal("loot not moved")
	}
	miss := findTick(t, trip.Caravan, res.ReadyAt, res.ReadyAt+60, domain.CaravanDefense(0), false)
	if miss-hit > 70 {
		t.Fatal("no miss while still in range")
	}
	res, err = w.Attack(ctx, miss, "ravi", trip.Caravan)
	if err != nil || res.Hit || res.ReadyAt != miss+domain.RepelStun || len(res.Loot) != 0 {
		t.Fatalf("miss %+v %v", res, err)
	}
	// Far down the road the caravan is out of reach of a band at kaveri.
	if _, err := w.Attack(ctx, trip.ArrivalTick()-10, "ravi", trip.Caravan); !errors.Is(err, ErrOutOfRange) {
		t.Fatalf("got %v", err)
	}
	// The caravan lands what is left; the band docks its loot at kaveri.
	if _, err := w.Tick(ctx, trip.ArrivalTick()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Attack(ctx, trip.ArrivalTick()+200, "ravi", trip.Caravan); !errors.Is(err, ErrUnknownCaravan) {
		t.Fatalf("got %v", err)
	}
	port, got, err := w.Dock(ctx, trip.ArrivalTick(), "ravi")
	if err != nil || port != "kaveri" || got[domain.Rice] != 10 {
		t.Fatalf("dock %s %v %v", port, got, err)
	}
	total := bal(l, domain.PlayerAccount("kaveri", "asha"), domain.Rice) + bal(l, domain.PlayerAccount("saltmere", "asha"), domain.Rice) +
		bal(l, domain.PlayerAccount("kaveri", "ravi"), domain.Rice) + bal(l, band, domain.Rice) + bal(l, domain.CargoAccount("asha", trip.Caravan), domain.Rice)
	if total != 50 || bal(l, domain.PlayerAccount("saltmere", "asha"), domain.Rice) != 30 || bal(l, domain.PlayerAccount("kaveri", "ravi"), domain.Rice) != 10 {
		t.Fatalf("rice not conserved: total %d", total)
	}
}

func TestBandsMoveHandOffAndRestore(t *testing.T) {
	ctx := context.Background()
	w, l, bands := raidWorld(t)
	if _, err := w.RaiseBand(ctx, "ravi", "kaveri"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Steer(ctx, "ravi", domain.Point{X: -5, Y: 0}); !errors.Is(err, domain.ErrInvalidBand) {
		t.Fatalf("got %v", err)
	}
	if _, err := w.Steer(ctx, "nobody", domain.Point{}); !errors.Is(err, ErrNoBand) {
		t.Fatalf("got %v", err)
	}
	salt, _ := w.Map().Port("saltmere")
	if _, err := w.Steer(ctx, "ravi", salt.Pos); err != nil {
		t.Fatal(err)
	}
	zones := map[domain.ZoneID]bool{}
	var last domain.Point
	for tick := int64(1); tick <= 4000; tick++ {
		f, err := w.Tick(ctx, tick)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for id, bs := range f.Bands {
			for _, b := range bs {
				seen++
				zones[id] = true
				last = b.Pos
				if w.Map().ZoneOf(b.Pos) != id {
					t.Fatalf("band at %v listed in %v", b.Pos, id)
				}
			}
		}
		if seen != 1 {
			t.Fatalf("tick %d: %d bands", tick, seen)
		}
	}
	if last != salt.Pos || len(zones) < 2 {
		t.Fatalf("band ended at %v after %d zones", last, len(zones))
	}
	if bands["ravi"].Pos != salt.Pos {
		t.Fatalf("periodic save missed: %v", bands["ravi"].Pos)
	}
	if _, _, err := w.Dock(ctx, 4000, "ravi"); err != nil {
		t.Fatalf("empty dock: %v", err)
	}
	restart, _ := NewWorld(domain.Coast(), l, &tripMap{})
	restart.EnableRaids(bands)
	if err := restart.Restore(ctx, 4000); err != nil {
		t.Fatal(err)
	}
	if f, _ := restart.Tick(ctx, 4001); len(f.Bands[w.Map().ZoneOf(salt.Pos)]) != 1 {
		t.Fatal("band not restored")
	}
	if _, err := restart.Steer(ctx, "ravi", domain.Point{X: 1000, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	for tick := int64(4002); tick < 4100; tick++ {
		_, _ = restart.Tick(ctx, tick)
	}
	if _, _, err := restart.Dock(ctx, 4100, "ravi"); !errors.Is(err, ErrNotAtPort) {
		t.Fatalf("got %v", err)
	}
}

func TestEscortsArePaidAtLoadingAndDefend(t *testing.T) {
	ctx := context.Background()
	w, l, _ := raidWorld(t)
	l.fund("asha", domain.Coin, 3*domain.EscortFee)
	if _, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 4); !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("hired escorts it could not pay: %v", err)
	}
	if bal(l, domain.PlayerAccount("kaveri", "asha"), domain.Rice) != 50 {
		t.Fatal("rice loaded although the fee failed")
	}
	trip, err := w.Dispatch(ctx, 0, "asha", "kaveri", "saltmere", map[domain.Asset]int64{domain.Rice: 5}, 3)
	if err != nil || trip.Escorts != 3 {
		t.Fatalf("%+v %v", trip, err)
	}
	if bal(l, domain.EscortSink, domain.Coin) != 3*domain.EscortFee || bal(l, domain.PlayerAccount("kaveri", "asha"), domain.Coin) != 0 {
		t.Fatal("fee not paid to the escort sink")
	}
	if _, err := w.RaiseBand(ctx, "ravi", "kaveri"); err != nil {
		t.Fatal(err)
	}
	// With 3 escorts the defence is 7 against strength 3: pick a roll that
	// would hit an unescorted caravan but not this one.
	tick := int64(-1)
	for c := int64(1); c < 60; c++ {
		r := domain.RaidRoll("ravi", trip.Caravan, c)
		if domain.RaidHits(r, domain.BandStrength, domain.CaravanDefense(0)) && !domain.RaidHits(r, domain.BandStrength, domain.CaravanDefense(3)) {
			tick = c
			break
		}
	}
	if tick < 0 {
		t.Fatal("no distinguishing roll in range")
	}
	if res, err := w.Attack(ctx, tick, "ravi", trip.Caravan); err != nil || res.Hit {
		t.Fatalf("escorts did not defend: %+v %v", res, err)
	}
}
