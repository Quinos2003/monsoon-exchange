// Package ticker drives the world simulation from the wall clock. World
// ticks are counted from a fixed genesis instant, so a restarted server
// resumes at the same tick numbering and stored trips keep their meaning.
package ticker

import (
	"context"
	"log/slog"
	"time"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Genesis is tick zero.
var Genesis = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// warnEvery is the most often a failing tick is logged.
const warnEvery = 30 * time.Second

// Period is the length of one tick.
const Period = time.Second / domain.TicksPerSecond

// TickAt returns the world tick at t.
func TickAt(t time.Time) int64 { return int64(t.Sub(Genesis) / Period) }

// World is what the ticker advances.
type World interface {
	Tick(ctx context.Context, tick int64) (service.Frame, error)
}

// Publisher receives frames to fan out.
type Publisher interface {
	PublishFrame(ctx context.Context, f service.Frame)
}

// Run ticks w every Period until ctx ends, publishing every publishEvery-th
// frame (and every frame with arrivals). A late wake-up jumps straight to
// the current tick: movement is a pure function of the tick, so skipped
// ticks lose nothing.
func Run(ctx context.Context, w World, pub Publisher, publishEvery int64, now func() time.Time, log *slog.Logger) {
	t := time.NewTicker(Period)
	defer t.Stop()
	last := int64(-1)
	var lastWarn time.Time
	suppressed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		tick := TickAt(now())
		if tick <= last {
			continue
		}
		last = tick
		f, err := w.Tick(ctx, tick)
		if err != nil && ctx.Err() == nil {
			// A failure that persists would otherwise log 20 times a second.
			if at := now(); at.Sub(lastWarn) >= warnEvery {
				log.Warn("world tick", "tick", tick, "err", err, "suppressed", suppressed)
				lastWarn, suppressed = at, 0
			} else {
				suppressed++
			}
		}
		if err != nil && f.Zones == nil { // failed before building a frame
			continue
		}
		if tick%publishEvery == 0 || len(f.Arrivals) > 0 {
			pub.PublishFrame(ctx, f)
		}
	}
}
