package domain

import (
	"errors"
	"fmt"
	"sort"
)

// ErrInvalidWorld marks a world definition that fails validation.
var ErrInvalidWorld = errors.New("invalid world")

// ErrNoRoute is returned when two ports are not connected.
var ErrNoRoute = errors.New("no route between ports")

// PortSite is a port's place on the map.
type PortSite struct {
	Name string
	Pos  Point
}

// Route connects two ports along a path that starts at From's position
// and ends at To's. Routes may be travelled both ways. Positions are
// interpolated with integer division, so a trip A->B and one B->A over the
// same path can differ by up to a metre at the same distance from a port.
type Route struct {
	From, To string
	Path     Path
	Sea      bool // sea lanes; the rest are roads
}

// ZoneID is a cell of the zone grid: zones are ZoneSize-metre squares,
// numbered from the map's origin.
type ZoneID struct {
	Col, Row int64
}

func (z ZoneID) String() string { return fmt.Sprintf("z%d-%d", z.Col, z.Row) }

// MaxZones caps the zone grid so per-zone state stays small.
const MaxZones = 10_000

// World is the static map: ports, the routes between them and the zone
// grid that splits simulation across zone servers.
type World struct {
	Width, Height int64
	ZoneSize      int64
	Ports         []PortSite
	Routes        []Route
}

// Validate checks bounds, names and that each route joins two distinct
// known ports end to end, with at most one route per pair.
func (w World) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidWorld, fmt.Sprintf(format, args...))
	}
	if w.Width <= 0 || w.Height <= 0 || w.Width > MaxCoord || w.Height > MaxCoord {
		return bad("size %dx%d", w.Width, w.Height)
	}
	// A zone may span the whole map along its shorter side, but not be
	// larger than the map in both directions.
	if w.ZoneSize <= 0 || w.ZoneSize > w.Width && w.ZoneSize > w.Height {
		return bad("zone size %d", w.ZoneSize)
	}
	if last := w.lastZone(); (last.Col+1)*(last.Row+1) > MaxZones {
		return bad("zone size %d gives more than %d zones", w.ZoneSize, MaxZones)
	}
	ports := map[string]Point{}
	for _, p := range w.Ports {
		if !ValidName(p.Name) || p.Name == ReservedPlayer {
			return bad("port name %q", p.Name)
		}
		if _, dup := ports[p.Name]; dup {
			return bad("port %s defined twice", p.Name)
		}
		if !w.Contains(p.Pos) {
			return bad("port %s at %v is off the map", p.Name, p.Pos)
		}
		ports[p.Name] = p.Pos
	}
	pairs := map[[2]string]bool{}
	for _, r := range w.Routes {
		from, ok1 := ports[r.From]
		to, ok2 := ports[r.To]
		if !ok1 || !ok2 || r.From == r.To {
			return bad("route %s-%s needs two distinct known ports", r.From, r.To)
		}
		pair := [2]string{min(r.From, r.To), max(r.From, r.To)}
		if pairs[pair] {
			return bad("two routes join %s and %s", r.From, r.To)
		}
		pairs[pair] = true
		if len(r.Path) < 2 || r.Path[0] != from || r.Path[len(r.Path)-1] != to {
			return bad("route %s-%s must run from port to port", r.From, r.To)
		}
		for _, q := range r.Path {
			if !w.Contains(q) {
				return bad("route %s-%s leaves the map at %v", r.From, r.To, q)
			}
		}
		if r.Path.Length() == 0 {
			return bad("route %s-%s has no length", r.From, r.To)
		}
	}
	return nil
}

// Contains reports whether q is on the map.
func (w World) Contains(q Point) bool {
	return q.inRange() && q.X <= w.Width && q.Y <= w.Height
}

// Port returns the named port.
func (w World) Port(name string) (PortSite, bool) {
	for _, p := range w.Ports {
		if p.Name == name {
			return p, true
		}
	}
	return PortSite{}, false
}

// PortNames returns the ports in definition order.
func (w World) PortNames() []string {
	out := make([]string, len(w.Ports))
	for i, p := range w.Ports {
		out[i] = p.Name
	}
	return out
}

// RouteBetween returns the route from one port to another, reversed if it
// was defined the other way.
func (w World) RouteBetween(from, to string) (Route, error) {
	for _, r := range w.Routes {
		switch {
		case r.From == from && r.To == to:
			return r, nil
		case r.From == to && r.To == from:
			return Route{From: from, To: to, Path: r.Path.Reverse(), Sea: r.Sea}, nil
		}
	}
	return Route{}, fmt.Errorf("%w: %s to %s", ErrNoRoute, from, to)
}

// ZoneOf returns the zone containing q. Points on a shared edge belong to
// the zone with the larger index; the far map edge belongs to the last zone.
func (w World) ZoneOf(q Point) ZoneID {
	last := w.lastZone()
	return ZoneID{min(q.X/w.ZoneSize, last.Col), min(q.Y/w.ZoneSize, last.Row)}
}

func (w World) lastZone() ZoneID {
	return ZoneID{(w.Width - 1) / w.ZoneSize, (w.Height - 1) / w.ZoneSize}
}

// Zones returns every zone, row by row.
func (w World) Zones() []ZoneID {
	last := w.lastZone()
	var out []ZoneID
	for r := int64(0); r <= last.Row; r++ {
		for c := int64(0); c <= last.Col; c++ {
			out = append(out, ZoneID{c, r})
		}
	}
	return out
}

// Interest returns z and its neighbours on the map: the zones a client
// watching z is sent, so it sees caravans approach before they arrive.
func (w World) Interest(z ZoneID) []ZoneID {
	last := w.lastZone()
	var out []ZoneID
	for r := z.Row - 1; r <= z.Row+1; r++ {
		for c := z.Col - 1; c <= z.Col+1; c++ {
			if c >= 0 && r >= 0 && c <= last.Col && r <= last.Row {
				out = append(out, ZoneID{c, r})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Row != out[j].Row {
			return out[i].Row < out[j].Row
		}
		return out[i].Col < out[j].Col
	})
	return out
}
