package domain

import "fmt"

// Point is a map position in metres. The map uses integers only, so every
// server computes exactly the same positions.
type Point struct {
	X, Y int64
}

func (p Point) String() string { return fmt.Sprintf("(%d,%d)", p.X, p.Y) }

// MaxCoord bounds coordinates so squared distances cannot overflow int64.
const MaxCoord = 1 << 30 // about 1,000 km

func (p Point) inRange() bool {
	return p.X >= 0 && p.Y >= 0 && p.X <= MaxCoord && p.Y <= MaxCoord
}

// Dist returns the distance from p to q in metres, rounded down.
func (p Point) Dist(q Point) int64 {
	dx, dy := q.X-p.X, q.Y-p.Y
	return isqrt(dx*dx + dy*dy)
}

// isqrt returns floor(sqrt(n)) for n >= 0.
func isqrt(n int64) int64 {
	if n < 2 {
		return n
	}
	x := n
	y := (x + 1) / 2
	for y < x {
		x = y
		y = (x + n/x) / 2
	}
	return x
}

// Path is a polyline of at least two points.
type Path []Point

// inRange reports whether every point is within MaxCoord, which keeps
// Dist and Length from overflowing.
func (p Path) inRange() bool {
	for _, q := range p {
		if !q.inRange() {
			return false
		}
	}
	return true
}

// Length returns the path's length in metres: the sum of its segments,
// each rounded down.
func (p Path) Length() int64 {
	var n int64
	for i := 1; i < len(p); i++ {
		n += p[i-1].Dist(p[i])
	}
	return n
}

// At returns the point d metres along the path, clamped to its ends.
// Within a segment the position is interpolated with integer division, so
// it is exact and identical everywhere. An empty path returns the origin.
func (p Path) At(d int64) Point {
	if len(p) == 0 {
		return Point{}
	}
	if d <= 0 || len(p) == 1 {
		return p[0]
	}
	for i := 1; i < len(p); i++ {
		a, b := p[i-1], p[i]
		seg := a.Dist(b)
		if d < seg {
			return Point{a.X + (b.X-a.X)*d/seg, a.Y + (b.Y-a.Y)*d/seg}
		}
		d -= seg
	}
	return p[len(p)-1]
}

// Reverse returns the path walked the other way.
func (p Path) Reverse() Path {
	out := make(Path, len(p))
	for i, q := range p {
		out[len(p)-1-i] = q
	}
	return out
}
