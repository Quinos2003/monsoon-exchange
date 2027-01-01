package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// Raid errors.
var (
	ErrNoBand         = errors.New("no band")
	ErrBandExists     = errors.New("band already raised")
	ErrNotReady       = errors.New("band not ready to attack")
	ErrOutOfRange     = errors.New("out of range")
	ErrUnknownCaravan = errors.New("no such caravan on the road")
	ErrOwnCaravan     = errors.New("cannot raid your own caravan")
	ErrNotAtPort      = errors.New("not at a port")
	// ErrAlreadyRaided: each caravan can be looted once per trip, by
	// anyone, so CaravanDefense is the odds of keeping the whole cargo.
	ErrAlreadyRaided = errors.New("caravan already raided this trip")
)

// BandID is the one band each player may raise. Cargo accounts are per
// owner, so cargo:<owner>:band never collides with a caravan's.
const BandID = "band"

// bandSaveEvery is how often (in ticks) moving bands are saved.
const bandSaveEvery = 5 * domain.TicksPerSecond

// RaidResult is the outcome of one attack.
type RaidResult struct {
	Hit     bool
	Roll    int64
	Loot    map[domain.Asset]int64
	ReadyAt int64
}

// EnableRaids lets players raise bands and raid, rolling with seed (see
// domain.RaidRoll: secret, from crypto/rand in an adapter, never logged).
// It refuses a missing or short seed rather than roll predictably. Call
// before Restore.
func (x *World) EnableRaids(store ports.BandStore, seed []byte) error {
	if err := domain.ValidRaidSeed(seed); err != nil {
		return err
	}
	x.bands, x.raidSeed = store, append([]byte(nil), seed...)
	return nil
}

func (x *World) allBandsLocked() []domain.Band {
	var out []domain.Band
	for _, id := range x.world.Zones() {
		for _, b := range x.zones[id].bands {
			out = append(out, b)
		}
	}
	return out
}

// findBandLocked returns owner's band and its zone.
func (x *World) findBandLocked(owner string) (domain.Band, *zone, bool) {
	for _, z := range x.zones {
		if b, ok := z.bands[owner]; ok {
			return b, z, true
		}
	}
	return domain.Band{}, nil, false
}

func (x *World) putBandLocked(b domain.Band) {
	if _, z, ok := x.findBandLocked(b.Owner); ok {
		delete(z.bands, b.Owner)
	}
	x.zones[x.world.ZoneOf(b.Pos)].bands[b.Owner] = b
}

// restoreBands puts stored bands back on the map.
func (x *World) restoreBands(ctx context.Context) error {
	if x.bands == nil {
		return nil
	}
	all, err := x.bands.All(ctx)
	if err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, b := range all {
		if b.Validate() == nil && x.world.Contains(b.Pos) {
			x.putBandLocked(b)
		}
	}
	return nil
}

// RaiseBand musters owner's band at a port.
func (x *World) RaiseBand(ctx context.Context, owner, port string) (domain.Band, error) {
	if x.bands == nil {
		return domain.Band{}, ErrNoBand
	}
	site, ok := x.world.Port(port)
	if !ok {
		return domain.Band{}, fmt.Errorf("%w: %s", ErrUnknownPort, port)
	}
	b := domain.Band{ID: BandID, Owner: owner, Pos: site.Pos, Target: site.Pos}
	if err := b.Validate(); err != nil {
		return domain.Band{}, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, _, ok := x.findBandLocked(owner); ok {
		return domain.Band{}, ErrBandExists
	}
	if err := x.bands.Save(ctx, b); err != nil {
		return domain.Band{}, err
	}
	x.putBandLocked(b)
	return b, nil
}

// Steer sets where owner's band is heading. It moves there on later ticks.
func (x *World) Steer(ctx context.Context, owner string, target domain.Point) (domain.Band, error) {
	if !x.world.Contains(target) {
		return domain.Band{}, fmt.Errorf("%w: target off the map", domain.ErrInvalidBand)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	b, z, ok := x.findBandLocked(owner)
	if !ok {
		return domain.Band{}, ErrNoBand
	}
	b.Target = target
	z.bands[owner] = b
	return b, x.saveLocked(ctx, b)
}

func (x *World) saveLocked(ctx context.Context, b domain.Band) error {
	if x.bands == nil {
		return nil
	}
	return x.bands.Save(ctx, b)
}

// Attack has owner's band attack a caravan at tick. The server checks the
// band is ready and within RaidRange of the caravan's position at tick;
// the roll decides the hit (domain.RaidRoll). A hit moves the loot, a
// quarter of what the caravan carries, into the band's cargo in one loot
// entry. A miss stuns the band.
func (x *World) Attack(ctx context.Context, tick int64, owner, caravan string) (RaidResult, error) {
	// One attack at a time, so a band's cooldown is checked and set
	// atomically with respect to its other attacks.
	x.raidMu.Lock()
	defer x.raidMu.Unlock()
	x.mu.Lock()
	b, _, ok := x.findBandLocked(owner)
	var trip domain.Trip
	found := false
	for _, tz := range x.zones {
		if t, in := tz.trips[caravan]; in {
			trip, found = t, true
			break
		}
	}
	x.mu.Unlock()
	switch {
	case !ok:
		return RaidResult{}, ErrNoBand
	case !found:
		return RaidResult{}, fmt.Errorf("%w: %s", ErrUnknownCaravan, caravan)
	case trip.Owner == owner:
		return RaidResult{}, ErrOwnCaravan
	case tick < b.ReadyAt:
		return RaidResult{ReadyAt: b.ReadyAt}, ErrNotReady
	case b.Pos.Dist(trip.Position(tick)) > domain.RaidRange:
		return RaidResult{}, ErrOutOfRange
	case x.raided[caravan]:
		return RaidResult{}, fmt.Errorf("%w: %s", ErrAlreadyRaided, caravan)
	}
	res := RaidResult{Roll: domain.RaidRoll(x.raidSeed, owner, caravan, tick)}
	res.Hit = domain.RaidHits(res.Roll, domain.BandStrength, domain.CaravanDefense(trip.Escorts))
	res.ReadyAt = tick + domain.RepelStun
	if res.Hit {
		res.ReadyAt = tick + domain.AttackCooldown
		cargo, err := x.ledger.AccountBalances(ctx, domain.CargoAccount(trip.Owner, caravan))
		if err != nil {
			return RaidResult{}, err
		}
		res.Loot = domain.Loot(cargo)
		if len(res.Loot) > 0 {
			// One loot entry per caravan: a retry after a crash replays it,
			// and a second raid on the same trip conflicts on the key even
			// after a restart has cleared x.raided.
			e, err := domain.LootEntry(lootKey(caravan), trip.Owner, caravan, owner, BandID, res.Loot)
			if err == nil {
				_, err = x.ledger.Post(ctx, WorldActor, e)
			}
			if errors.Is(err, domain.ErrIdempotencyConflict) {
				x.raided[caravan] = true
				return RaidResult{}, fmt.Errorf("%w: %s", ErrAlreadyRaided, caravan)
			}
			if err != nil {
				return RaidResult{}, err
			}
		}
		x.raided[caravan] = true
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if cur, cz, ok := x.findBandLocked(owner); ok {
		cur.ReadyAt = res.ReadyAt
		cz.bands[owner] = cur
		return res, x.saveLocked(ctx, cur)
	}
	return res, nil
}

// Dock unloads owner's band at the port within DockRange, returning the
// port and what was unloaded.
func (x *World) Dock(ctx context.Context, tick int64, owner string) (string, map[domain.Asset]int64, error) {
	x.raidMu.Lock()
	defer x.raidMu.Unlock()
	x.mu.Lock()
	b, _, ok := x.findBandLocked(owner)
	x.mu.Unlock()
	if !ok {
		return "", nil, ErrNoBand
	}
	port := ""
	for _, p := range x.world.Ports {
		if b.Pos.Dist(p.Pos) <= domain.DockRange {
			port = p.Name
			break
		}
	}
	if port == "" {
		return "", nil, ErrNotAtPort
	}
	held, err := x.ledger.AccountBalances(ctx, domain.CargoAccount(owner, BandID))
	if err != nil {
		return "", nil, err
	}
	cargo := map[domain.Asset]int64{}
	for a, n := range held {
		if n > 0 {
			cargo[a] = n
		}
	}
	if len(cargo) == 0 {
		return port, cargo, nil
	}
	key := "dock:" + owner + ":" + strconv.FormatInt(tick, 10)
	e, err := domain.CargoEntry(key, domain.EntryUnload, port, owner, BandID, cargo)
	if err == nil {
		_, err = x.ledger.Post(ctx, WorldActor, e)
	}
	if err != nil {
		return "", nil, err
	}
	return port, cargo, nil
}

func lootKey(caravan string) string { return "loot:" + caravan }
