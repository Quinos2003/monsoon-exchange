package ticker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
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

// failing fails every tick without building a frame.
type failing struct {
	mu        sync.Mutex
	ticks     int
	published int
}

func (f *failing) Tick(context.Context, int64) (service.Frame, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ticks++
	return service.Frame{}, errors.New("ledger down")
}

func (f *failing) PublishFrame(context.Context, service.Frame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published++
}

// TestFailingTicksLogOnceAndPublishNothing: a persistent failure is logged
// once per warnEvery, not 20 times a second, and no empty frame goes out.
func TestFailingTicksLogOnceAndPublishNothing(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	log := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return logs.Write(p)
	}), nil))
	w := &failing{}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	Run(ctx, w, w, 1, time.Now, log)
	w.mu.Lock()
	ticks, published := w.ticks, w.published
	w.mu.Unlock()
	mu.Lock()
	warnings := strings.Count(logs.String(), "world tick")
	mu.Unlock()
	if ticks < 3 || warnings != 1 || published != 0 {
		t.Fatalf("%d failing ticks gave %d warnings and %d frames", ticks, warnings, published)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
