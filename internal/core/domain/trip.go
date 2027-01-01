package domain

import (
	"errors"
	"fmt"
)

// ErrInvalidTrip marks a caravan trip that fails validation.
var ErrInvalidTrip = errors.New("invalid trip")

// TicksPerSecond is the world simulation rate.
const TicksPerSecond = 20

// MaxDepart bounds departure ticks (about 1.7 billion years at
// TicksPerSecond) so ArrivalTick cannot overflow.
const MaxDepart = 1 << 50

// Trip is one caravan journey along a route. Movement is a pure function
// of the tick: a caravan that left at Depart has covered
// (tick-Depart)*Speed metres, capped at the route's length. Any server can
// therefore recompute every position from the trip alone, which is what
// makes zone handoff and restarts exact.
type Trip struct {
	Caravan string
	Owner   string
	Route   Route
	Depart  int64 // tick
	Speed   int64 // metres per tick
	Cargo   map[Asset]int64
	Escorts int64 // hired guards; see CaravanDefense
}

// Validate checks the trip's identity, speed and cargo.
func (t Trip) Validate() error {
	bad := func(why string) error { return fmt.Errorf("%w: %s", ErrInvalidTrip, why) }
	switch {
	case !ValidName(t.Caravan):
		return bad("caravan id")
	case !ValidName(t.Owner) || t.Owner == ReservedPlayer:
		return bad("owner")
	case t.Speed <= 0 || t.Speed > 10_000:
		return bad("speed")
	case t.Depart < 0 || t.Depart > MaxDepart:
		return bad("departure tick")
	case len(t.Route.Path) < 2 || !t.Route.Path.inRange() || t.Route.Path.Length() == 0:
		return bad("route")
	case len(t.Cargo) == 0:
		return bad("empty cargo")
	case t.Escorts < 0 || t.Escorts > MaxEscorts:
		return bad("escorts")
	}
	for a, n := range t.Cargo {
		if a.Validate() != nil || n <= 0 {
			return bad(fmt.Sprintf("cargo %s=%d", a, n))
		}
	}
	return nil
}

// Travelled returns the metres covered by tick, between 0 and the route's
// length.
func (t Trip) Travelled(tick int64) int64 {
	if tick <= t.Depart { // compare first: tick - Depart can wrap
		return 0
	}
	length := t.Route.Path.Length()
	elapsed := tick - t.Depart
	if elapsed >= length/t.Speed+1 { // also avoids overflow below
		return length
	}
	return min(elapsed*t.Speed, length)
}

// Position returns where the caravan is at tick.
func (t Trip) Position(tick int64) Point { return t.Route.Path.At(t.Travelled(tick)) }

// ArrivalTick is the first tick at which the caravan is at its destination.
func (t Trip) ArrivalTick() int64 {
	length := t.Route.Path.Length()
	return t.Depart + (length+t.Speed-1)/t.Speed
}

// Arrived reports whether the caravan has reached its destination by tick.
func (t Trip) Arrived(tick int64) bool { return tick >= t.ArrivalTick() }
