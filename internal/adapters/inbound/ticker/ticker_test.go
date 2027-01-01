package ticker

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

func TestTickAt(t *testing.T) {
	if TickAt(Genesis) != 0 || TickAt(Genesis.Add(time.Second)) != domain.TicksPerSecond || TickAt(Genesis.Add(49*time.Millisecond)) != 0 {
		t.Fatal("tick arithmetic")
	}
}

type recorder struct {
	mu        sync.Mutex
	ticks     []int64
	published []int64
}

func (r *recorder) Tick(_ context.Context, tick int64) (service.Frame, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ticks = append(r.ticks, tick)
	f := service.Frame{Tick: tick}
	if tick == 7 {
		f.Arrivals = []domain.Trip{{Caravan: "c1"}}
	}
	return f, nil
}

func (r *recorder) PublishFrame(_ context.Context, f service.Frame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published = append(r.published, f.Tick)
}

func TestRunTicksForwardAndPublishes(t *testing.T) {
	r := &recorder{}
	var mu sync.Mutex
	clock := Genesis
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(Period) // one tick per wake-up
		return clock
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Run(ctx, r, r, 4, now, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	for {
		r.mu.Lock()
		n := len(r.ticks)
		r.mu.Unlock()
		if n >= 12 {
			break
		}
		time.Sleep(Period)
	}
	cancel()
	<-done
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := 1; i < len(r.ticks); i++ {
		if r.ticks[i] <= r.ticks[i-1] {
			t.Fatalf("ticks went back: %v", r.ticks)
		}
	}
	for _, p := range r.published {
		if p%4 != 0 && p != 7 {
			t.Fatalf("published %v", r.published)
		}
	}
	if len(r.published) < 3 {
		t.Fatalf("published %v", r.published)
	}
}
