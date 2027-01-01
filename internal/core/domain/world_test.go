package domain

import (
	"errors"
	"math"
	"testing"
)

func TestIsqrt(t *testing.T) {
	for n := int64(0); n < 20_000; n++ {
		r := isqrt(n)
		if r*r > n || (r+1)*(r+1) <= n {
			t.Fatalf("isqrt(%d) = %d", n, r)
		}
	}
	big := int64(2 * MaxCoord * MaxCoord)
	if r := isqrt(big); r*r > big || (r+1)*(r+1) <= big {
		t.Fatalf("isqrt(%d) = %d", big, r)
	}
}

func TestPathAt(t *testing.T) {
	p := Path{{0, 0}, {300, 400}, {300, 1000}}
	if p.Length() != 1100 {
		t.Fatalf("length %d", p.Length())
	}
	cases := map[int64]Point{-5: {0, 0}, 0: {0, 0}, 250: {150, 200}, 500: {300, 400}, 800: {300, 700}, 1100: {300, 1000}, 5000: {300, 1000}}
	for d, want := range cases {
		if got := p.At(d); got != want {
			t.Errorf("At(%d) = %v, want %v", d, got, want)
		}
	}
	// Each step moves at most one step's distance (plus rounding) and never back.
	prev := p.At(0)
	for d := int64(1); d <= p.Length(); d++ {
		q := p.At(d)
		if prev.Dist(q) > 2 {
			t.Fatalf("jump at %d: %v -> %v", d, prev, q)
		}
		prev = q
	}
	r := p.Reverse()
	if r[0] != p[2] || r[2] != p[0] || r.Length() != p.Length() || p[0] != (Point{0, 0}) {
		t.Fatalf("reverse %v of %v", r, p)
	}
}

func TestZones(t *testing.T) {
	w := World{Width: 100, Height: 50, ZoneSize: 40}
	cases := map[Point]ZoneID{{0, 0}: {0, 0}, {39, 39}: {0, 0}, {40, 0}: {1, 0}, {100, 50}: {2, 1}, {80, 49}: {2, 1}}
	for p, want := range cases {
		if got := w.ZoneOf(p); got != want {
			t.Errorf("ZoneOf(%v) = %v, want %v", p, got, want)
		}
	}
	if n := len(w.Zones()); n != 6 {
		t.Fatalf("%d zones", n)
	}
	if got := w.Interest(ZoneID{0, 0}); len(got) != 4 || got[0] != (ZoneID{0, 0}) || got[3] != (ZoneID{1, 1}) {
		t.Fatalf("corner interest %v", got)
	}
	if got := w.Interest(ZoneID{1, 0}); len(got) != 6 {
		t.Fatalf("edge interest %v", got)
	}
}

// TestCoastZones uses the Coast's 5x3 grid, whose far edge is not a
// multiple of the zone size, and an interior zone with all 9 neighbours.
func TestCoastZones(t *testing.T) {
	w := Coast()
	if got := w.ZoneOf(Point{200_000, 120_000}); got != (ZoneID{4, 2}) {
		t.Fatalf("far corner in %v", got)
	}
	got := w.Interest(ZoneID{2, 1})
	want := []ZoneID{{1, 0}, {2, 0}, {3, 0}, {1, 1}, {2, 1}, {3, 1}, {1, 2}, {2, 2}, {3, 2}}
	if len(got) != len(want) {
		t.Fatalf("interior interest %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("interior interest %v, want %v", got, want)
		}
	}
	// A zone may span the map along its shorter side.
	w.ZoneSize = 150_000
	if err := w.Validate(); err != nil || len(w.Zones()) != 2 {
		t.Fatalf("zone spanning the height: %v, %d zones", err, len(w.Zones()))
	}
	w.ZoneSize = 1
	if err := w.Validate(); !errors.Is(err, ErrInvalidWorld) {
		t.Fatalf("one-metre zones: %v", err)
	}
}

func TestPathAtEmpty(t *testing.T) {
	if got := (Path{}).At(5); got != (Point{}) {
		t.Fatalf("got %v", got)
	}
}

func TestWorldValidate(t *testing.T) {
	base := func() World {
		return World{Width: 1000, Height: 1000, ZoneSize: 100,
			Ports:  []PortSite{{"a", Point{0, 0}}, {"b", Point{300, 400}}},
			Routes: []Route{{From: "a", To: "b", Path: Path{{0, 0}, {300, 400}}}}}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*World){
		"no size":  func(w *World) { w.Width = 0 },
		"huge":     func(w *World) { w.Height = MaxCoord + 1 },
		"no zones": func(w *World) { w.ZoneSize = 0 },
		"bad name": func(w *World) { w.Ports[0].Name = "A" },
		"reserved name": func(w *World) {
			w.Ports[0].Name = ReservedPlayer
			w.Routes[0].From = ReservedPlayer
		},
		"zone too big":   func(w *World) { w.ZoneSize = 1001 },
		"too many zones": func(w *World) { w.ZoneSize = 9 },
		"port off top":   func(w *World) { w.Ports[1].Pos = Point{300, 1001} },
		"leaves top":     func(w *World) { w.Routes[0].Path = Path{{0, 0}, {0, 1001}, {300, 400}} },
		"zero length": func(w *World) {
			w.Ports[1].Pos = Point{0, 0}
			w.Routes[0].Path = Path{{0, 0}, {0, 0}}
		},
		"dup port":        func(w *World) { w.Ports[1].Name = "a" },
		"port off map":    func(w *World) { w.Ports[1].Pos = Point{2000, 0} },
		"unknown port":    func(w *World) { w.Routes[0].To = "c" },
		"loop":            func(w *World) { w.Routes[0].To = "a" },
		"wrong start":     func(w *World) { w.Routes[0].Path[0] = Point{1, 1} },
		"one point":       func(w *World) { w.Routes[0].Path = Path{{0, 0}} },
		"leaves map":      func(w *World) { w.Routes[0].Path = Path{{0, 0}, {-5, 0}, {300, 400}} },
		"duplicate route": func(w *World) { w.Routes = append(w.Routes, Route{From: "b", To: "a", Path: Path{{300, 400}, {0, 0}}}) },
	}
	for name, mutate := range cases {
		w := base()
		mutate(&w)
		if err := w.Validate(); !errors.Is(err, ErrInvalidWorld) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestCoast(t *testing.T) {
	w := Coast()
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	if !ValidName("kaveri") || len(w.Zones()) != 15 {
		t.Fatalf("zones %d", len(w.Zones()))
	}
	// Every port reaches every other, directly or not.
	reach := map[string]bool{"kaveri": true}
	for changed := true; changed; {
		changed = false
		for _, r := range w.Routes {
			if reach[r.From] != reach[r.To] {
				reach[r.From], reach[r.To], changed = true, true, true
			}
		}
	}
	if len(reach) != len(w.Ports) {
		t.Fatalf("reachable %v", reach)
	}
	there, err := w.RouteBetween("saltmere", "kaveri")
	if err != nil || there.From != "saltmere" || there.Path[0] != (Point{90_000, 105_000}) {
		t.Fatalf("reversed route %+v %v", there, err)
	}
	if _, err := w.RouteBetween("saltmere", "tamraghat"); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("got %v", err)
	}
}

func TestTrip(t *testing.T) {
	route, _ := Coast().RouteBetween("kaveri", "saltmere")
	trip := Trip{Caravan: "c1", Owner: "asha", Route: route, Depart: 100, Speed: 7, Cargo: map[Asset]int64{Rice: 5}}
	if err := trip.Validate(); err != nil {
		t.Fatal(err)
	}
	length := route.Path.Length()
	arrive := trip.ArrivalTick()
	if trip.Position(50) != route.Path[0] || trip.Position(100) != route.Path[0] {
		t.Fatal("moved before departure")
	}
	if trip.Arrived(arrive-1) || !trip.Arrived(arrive) || trip.Position(arrive) != route.Path[len(route.Path)-1] {
		t.Fatalf("arrival at %d wrong", arrive)
	}
	if trip.Travelled(arrive-1) >= length || trip.Travelled(1<<62) != length {
		t.Fatal("travelled not capped exactly")
	}
	if trip.Travelled(math.MinInt64) != 0 || trip.Arrived(math.MinInt64) {
		t.Fatal("a tick far in the past wrapped to arrived")
	}
	late := trip
	late.Depart = MaxDepart
	if err := late.Validate(); err != nil || late.ArrivalTick() <= MaxDepart {
		t.Fatalf("latest departure: %v, arrives %d", err, late.ArrivalTick())
	}
	for tick := int64(100); tick <= arrive; tick++ {
		if got := trip.Travelled(tick); got != min((tick-100)*7, length) {
			t.Fatalf("tick %d travelled %d", tick, got)
		}
	}
	bad := []func(*Trip){
		func(t *Trip) { t.Caravan = "C1" },
		func(t *Trip) { t.Owner = ReservedPlayer },
		func(t *Trip) { t.Speed = 0 },
		func(t *Trip) { t.Depart = -1 },
		func(t *Trip) { t.Depart = MaxDepart + 1 },
		func(t *Trip) { t.Depart = math.MaxInt64 - 5 },
		func(t *Trip) { t.Speed = 10_001 },
		func(t *Trip) { t.Route = Route{} },
		func(t *Trip) { t.Route.Path = Path{{5, 5}, {5, 5}} },
		func(t *Trip) { t.Route.Path = Path{{0, 0}, {MaxCoord + 1, 0}} },
		func(t *Trip) { t.Route.Path = Path{{0, 0}, {3 << 31, 0}} },
		func(t *Trip) { t.Route.Path = Path{{0, 0}, {math.MaxInt64 / 2, 0}} },
		func(t *Trip) { t.Route.Path = Path{{0, 0}, {0, -1}} },
		func(t *Trip) { t.Cargo = nil },
		func(t *Trip) { t.Cargo = map[Asset]int64{Rice: 0} },
		func(t *Trip) { t.Cargo = map[Asset]int64{"GOLD": 1} },
	}
	for i, mutate := range bad {
		tr := trip
		mutate(&tr)
		if err := tr.Validate(); !errors.Is(err, ErrInvalidTrip) {
			t.Errorf("case %d: got %v", i, err)
		}
	}
}
