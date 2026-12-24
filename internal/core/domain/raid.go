package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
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
	case !ValidName(b.ID):
		return fmt.Errorf("%w: id", ErrInvalidBand)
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

// RaidRoll is the attack's die roll in [0, 100). It is a hash of who
// attacked what and when, so every server and every replay agrees, and a
// client cannot choose its luck beyond choosing the tick.
func RaidRoll(band, caravan string, tick int64) int64 {
	sum := sha256.Sum256([]byte(strconv.Itoa(len(band)) + ":" + band + ":" + caravan + ":" + strconv.FormatInt(tick, 10)))
	return int64(binary.BigEndian.Uint64(sum[:8]) % 100)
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
