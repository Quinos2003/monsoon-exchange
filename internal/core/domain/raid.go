package domain

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrInvalidBand marks a raider band that fails validation.
var ErrInvalidBand = errors.New("invalid band")

// Raid rules. Distances in metres, times in ticks.
const (
	// RaidRange is how close a band must be to a caravan to attack it.
	RaidRange = 600
	// DockRange is how close a band must be to a port to unload there.
	DockRange = 1_000
	// BandSpeed is how far a band moves per tick, faster than any caravan
	// so raiders can catch them.
	BandSpeed = 18
	// AttackCooldown is the wait between a band's attacks.
	AttackCooldown = TicksPerSecond
	// RepelStun is how long a repelled band cannot attack again.
	RepelStun = 5 * TicksPerSecond
	// BandStrength is a band's attack rating.
	BandStrength = 3
	// MaxEscorts caps escorts per caravan.
	MaxEscorts = 5
	// EscortFee is the coin (in cowries) paid per escort, once, at loading.
	EscortFee = 25 * CowriesPerCoin
)

// Id prefixes keep band and caravan cargo accounts apart: a band id can
// never equal a caravan id, so loot cannot land in a caravan's account.
const (
	BandIDPrefix    = "b"
	CaravanIDPrefix = "c"
)

// MinRaidSeedLen is the shortest seed RaidRoll should be given, in bytes.
const MinRaidSeedLen = 16

// ErrInvalidRaidSeed rejects a missing or short raid seed. An empty key
// would still "work" in HMAC and silently make rolls predictable.
var ErrInvalidRaidSeed = errors.New("invalid raid seed")

// ValidRaidSeed rejects a seed shorter than MinRaidSeedLen. Services that
// roll raids must check their seed with it before the first roll. Seeds
// come from crypto/rand in an adapter (the core stays deterministic) and
// must never be logged or put in an event or frame.
func ValidRaidSeed(seed []byte) error {
	if len(seed) < MinRaidSeedLen {
		return fmt.Errorf("%w: %d bytes, want at least %d", ErrInvalidRaidSeed, len(seed), MinRaidSeedLen)
	}
	return nil
}

// CaravanDefense is a caravan's defence rating with escorts hired.
func CaravanDefense(escorts int64) int64 { return 1 + 2*escorts }

// Band is a player's raiding party. Unlike a caravan it moves where its
// owner steers it, one step per tick, so its position is state the world
// keeps and stores.
type Band struct {
	ID      string
	Owner   string
	Pos     Point
	Target  Point
	ReadyAt int64 // first tick it may attack again
}

// Validate checks the band's identity and position.
func (b Band) Validate() error {
	switch {
	case !ValidName(b.ID) || !strings.HasPrefix(b.ID, BandIDPrefix):
		return fmt.Errorf("%w: id must be a name starting with %q", ErrInvalidBand, BandIDPrefix)
	case !ValidName(b.Owner) || b.Owner == ReservedPlayer:
		return fmt.Errorf("%w: owner", ErrInvalidBand)
	case !b.Pos.inRange() || !b.Target.inRange():
		return fmt.Errorf("%w: position", ErrInvalidBand)
	}
	return nil
}

// Step moves the band BandSpeed metres toward its target, stopping on it.
func (b Band) Step() Band {
	d := b.Pos.Dist(b.Target)
	if d <= BandSpeed {
		b.Pos = b.Target
		return b
	}
	b.Pos = Point{b.Pos.X + (b.Target.X-b.Pos.X)*BandSpeed/d, b.Pos.Y + (b.Target.Y-b.Pos.Y)*BandSpeed/d}
	return b
}

// RaidRoll is the attack's die roll in [0, 100): an HMAC-SHA256, keyed by
// seed, of who attacked what and when. Attack timing is the player's
// choice, so an unkeyed roll would let an attacker compute every tick's
// roll in range and attack only on a winning one. seed must be secret,
// held by the server and never sent to clients, and at least
// MinRaidSeedLen random bytes. Rolls are never recomputed later (a raid's
// outcome lives in its loot entry), so a new seed per process start is
// fine.
func RaidRoll(seed []byte, band, caravan string, tick int64) int64 {
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte(strconv.Itoa(len(band)) + ":" + band + ":" + caravan + ":" + strconv.FormatInt(tick, 10)))
	return int64(binary.BigEndian.Uint64(mac.Sum(nil)[:8]) % 100)
}

// RaidHits reports whether an attack with this roll lands: the chance is
// strength/(strength+defense).
func RaidHits(roll, strength, defense int64) bool {
	return roll*(strength+defense) < 100*strength
}

// Loot is what a successful attack takes: a quarter of each item, at least
// one unit of anything carried.
func Loot(cargo map[Asset]int64) map[Asset]int64 {
	out := map[Asset]int64{}
	for a, n := range cargo {
		if n > 0 {
			out[a] = max(1, n/4)
		}
	}
	return out
}
