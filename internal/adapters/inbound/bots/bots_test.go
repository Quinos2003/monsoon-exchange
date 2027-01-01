package bots

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// fakeMarket records commands and rests every limit order.
type fakeMarket struct {
	places  []domain.PlaceOrder
	cancels []uint64
	nextID  uint64
	asks    []domain.DepthLevel
	broke   map[domain.Side]bool
}

func (f *fakeMarket) Place(_ context.Context, _ domain.Asset, cmd domain.PlaceOrder) ([]domain.Event, error) {
	if f.broke[cmd.Side] {
		return nil, domain.ErrInsufficientFunds
	}
	f.places = append(f.places, cmd)
	f.nextID++
	evs := []domain.Event{{Kind: domain.EvAccepted, OrderID: f.nextID}}
	if cmd.Type == domain.Limit {
		evs = append(evs, domain.Event{Kind: domain.EvRested, OrderID: f.nextID})
	}
	return evs, nil
}

func (f *fakeMarket) Cancel(_ context.Context, _ domain.Asset, cmd domain.CancelOrder) ([]domain.Event, error) {
	f.cancels = append(f.cancels, cmd.OrderID)
	return nil, nil
}

func (f *fakeMarket) Depth(domain.Asset, int) (bids, asks []domain.DepthLevel, err error) {
	return nil, f.asks, nil
}

var ctx = context.Background()

func TestMarketMakerQuotesSymmetricLadderAndRequotes(t *testing.T) {
	m := &fakeMarket{}
	mm := NewMarketMaker(m, "mm-rice", domain.Rice, 1000, 1)
	mm.DriftBps = 0
	if err := mm.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(m.places) != 6 {
		t.Fatalf("%d orders, want 6", len(m.places))
	}
	for i := 0; i < 6; i += 2 {
		bid, ask := m.places[i], m.places[i+1]
		if bid.Side != domain.Buy || ask.Side != domain.Sell || 1000-bid.Price != ask.Price-1000 || bid.Price >= 1000 {
			t.Fatalf("rung %d: %+v / %+v", i/2, bid, ask)
		}
	}
	if err := mm.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(m.cancels) != 6 || m.cancels[0] != 1 || m.cancels[5] != 6 {
		t.Fatalf("cancels %v", m.cancels)
	}
	seen := map[string]bool{}
	for _, p := range m.places {
		if seen[p.ClientOrderID] {
			t.Fatalf("coid %s reused", p.ClientOrderID)
		}
		seen[p.ClientOrderID] = true
	}
}

func TestMarketMakerSkipsUnfundedSide(t *testing.T) {
	m := &fakeMarket{broke: map[domain.Side]bool{domain.Sell: true}}
	mm := NewMarketMaker(m, "mm-rice", domain.Rice, 1000, 1)
	if err := mm.Step(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range m.places {
		if p.Side != domain.Buy {
			t.Fatal("placed an unfunded sell")
		}
	}
}

func TestMarketMakerFairStaysPositive(t *testing.T) {
	m := &fakeMarket{}
	mm := NewMarketMaker(m, "mm", domain.Rice, 20, 3)
	mm.DriftBps = 5000
	for i := 0; i < 500; i++ {
		if err := mm.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if mm.Fair() < mm.MinPrice {
			t.Fatalf("fair %d", mm.Fair())
		}
	}
	for _, p := range m.places {
		if p.Price < 1 {
			t.Fatalf("price %d", p.Price)
		}
	}
}

func TestTakerBudgetsFromBestAsk(t *testing.T) {
	m := &fakeMarket{asks: []domain.DepthLevel{{Price: 500, Qty: 10, Orders: 1}}}
	tk := NewTaker(m, "taker", []domain.Asset{domain.Rice}, 9)
	tk.Chance = 1
	for i := 0; i < 50; i++ {
		if err := tk.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	buys := 0
	for _, p := range m.places {
		if p.Type != domain.Market || p.Qty < 1 || p.Qty > tk.MaxQty {
			t.Fatalf("bad order %+v", p)
		}
		if p.Side == domain.Buy {
			buys++
			if p.Budget != 500*p.Qty*2 {
				t.Fatalf("budget %d for qty %d", p.Budget, p.Qty)
			}
		}
	}
	if buys == 0 || buys == len(m.places) {
		t.Fatalf("one-sided taker: %d buys of %d", buys, len(m.places))
	}
}

// TestMarketMakerCancelsOnlyItsLastLadder: each requote cancels the
// previous step's six orders, not every order it ever placed.
func TestMarketMakerCancelsOnlyItsLastLadder(t *testing.T) {
	m := &fakeMarket{}
	mm := NewMarketMaker(m, "mm-rice", domain.Rice, 1000, 1)
	for step := 1; step <= 3; step++ {
		if err := mm.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if want := 6 * (step - 1); len(m.cancels) != want {
			t.Fatalf("after step %d: %d cancels, want %d", step, len(m.cancels), want)
		}
	}
}

// TestMarketMakerAtTinyPrices: near the floor the ladder never quotes a
// price below 1 or two rungs at one price.
func TestMarketMakerAtTinyPrices(t *testing.T) {
	m := &fakeMarket{}
	mm := NewMarketMaker(m, "mm-rice", domain.Rice, 3, 1)
	mm.DriftBps, mm.MinPrice = 0, 1
	if err := mm.Step(ctx); err != nil {
		t.Fatal(err)
	}
	seen := map[[2]int64]bool{}
	for _, p := range m.places {
		key := [2]int64{int64(p.Side), p.Price}
		if p.Price < 1 || seen[key] {
			t.Fatalf("bad quote %+v in %+v", p, m.places)
		}
		seen[key] = true
	}
	if len(m.places) != 5 { // bids 2 and 1 (0 skipped), asks 4, 5, 6
		t.Fatalf("%d quotes: %+v", len(m.places), m.places)
	}
}

// TestMarketMakerRevertsToAnchor: over many steps the fair price stays
// near where it started instead of wandering off.
func TestMarketMakerRevertsToAnchor(t *testing.T) {
	mm := NewMarketMaker(&fakeMarket{}, "mm-rice", domain.Rice, 1200, 7)
	for range 100_000 {
		if err := mm.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if f := mm.Fair(); f < 1200*7/10 || f > 1200*13/10 {
			t.Fatalf("fair %d drifted more than 30%% from 1200", f)
		}
	}
}

func TestTakerChanceZeroNeverTrades(t *testing.T) {
	m := &fakeMarket{asks: []domain.DepthLevel{{Price: 100, Qty: 10}}}
	tk := NewTaker(m, "taker-1", []domain.Asset{domain.Rice}, 1)
	tk.Chance = 0
	for range 100 {
		if err := tk.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.places) != 0 {
		t.Fatalf("%d orders at chance 0", len(m.places))
	}
}

// stepBot counts steps and fails as told.
type stepBot struct {
	mu    sync.Mutex
	steps int
	err   func(n int) error
}

func (b *stepBot) Step(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.steps++
	if b.err != nil {
		return b.err(b.steps)
	}
	return nil
}

func (b *stepBot) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.steps
}

var errFatal = errors.New("halted")

func TestRunIsolatesStopsAndRateLimits(t *testing.T) {
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	fatal := &stepBot{err: func(int) error { return errFatal }}
	flaky := &stepBot{err: func(int) error { return errors.New("blip") }}
	healthy := &stepBot{}
	c, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(c, time.Millisecond, log, func(err error) bool { return errors.Is(err, errFatal) }, fatal, flaky, healthy)
	}()
	for healthy.count() < 50 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if fatal.count() != 1 {
		t.Fatalf("fatal bot stepped %d times, want 1", fatal.count())
	}
	if flaky.count() < 50 {
		t.Fatalf("flaky bot stopped after %d steps", flaky.count())
	}
	out := logs.String()
	if n := strings.Count(out, "bot stopped"); n != 1 {
		t.Fatalf("%d stop logs: %s", n, out)
	}
	if n := strings.Count(out, "bot step failed"); n != 1 {
		t.Fatalf("flaky bot logged %d warnings in under %s, want 1", n, warnEvery)
	}
}

// syncBuffer is a bytes.Buffer safe for the logger and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestMakerRequotesEveryNSteps(t *testing.T) {
	m := &fakeMarket{}
	b := NewMarketMaker(m, "mm", domain.Rice, 1000, 1)
	b.Every, b.Phase = 3, 0
	counts := []int{}
	for range 6 {
		if err := b.Step(ctx); err != nil {
			t.Fatal(err)
		}
		counts = append(counts, len(m.places))
	}
	// Quotes on the first step (nothing rests), then on steps 3 and 6.
	if counts[0] == 0 || counts[1] != counts[0] || counts[2] == counts[1] || counts[4] != counts[3] || counts[5] == counts[4] {
		t.Fatalf("place counts by step %v", counts)
	}
}

func TestPortFair(t *testing.T) {
	if PortFair("kaveri", domain.Rice) >= PortFair("ambergate", domain.Rice) {
		t.Fatal("rice should be cheaper where it grows")
	}
	if PortFair("nowhere", domain.Salt) != FairPrices[domain.Salt] {
		t.Fatal("unknown port should use the base price")
	}
}

// TestPhasesSpreadRequotes: makers with the same Every and distinct phases
// requote on different ticks, not all at once.
func TestPhasesSpreadRequotes(t *testing.T) {
	const n, every = 5, 5
	markets := make([]*fakeMarket, n)
	makers := make([]*MarketMaker, n)
	for i := range n {
		markets[i] = &fakeMarket{}
		makers[i] = NewMarketMaker(markets[i], "mm", domain.Rice, 1000, uint64(i+1))
		makers[i].Every, makers[i].Phase = every, i
	}
	step := func() []int {
		before := make([]int, n)
		for i, m := range markets {
			before[i] = len(m.places)
		}
		var quoted []int
		for i, mm := range makers {
			if err := mm.Step(ctx); err != nil {
				t.Fatal(err)
			}
			if len(markets[i].places) > before[i] {
				quoted = append(quoted, i)
			}
		}
		return quoted
	}
	step() // everyone quotes once: nothing rests yet
	for tick := 2; tick <= 11; tick++ {
		if q := step(); len(q) > (n+every-1)/every {
			t.Fatalf("tick %d: makers %v requoted together", tick, q)
		}
	}
}

// TestPortFairTable pins the price table to the coast map: every table
// port exists (a rename cannot silently fall back to base prices), every
// port and good has a positive price, and ports differ.
func TestPortFairTable(t *testing.T) {
	coast := domain.Coast()
	for port := range portFactors {
		if _, ok := coast.Port(port); !ok {
			t.Fatalf("price table port %q is not on the coast", port)
		}
	}
	for _, port := range coast.PortNames() {
		if _, ok := portFactors[port]; !ok {
			t.Fatalf("coast port %q has no price table entry", port)
		}
		for _, g := range domain.Goods() {
			if PortFair(port, g) <= 0 {
				t.Fatalf("%s %s priced %d", port, g, PortFair(port, g))
			}
		}
	}
	if PortFair("kaveri", domain.Rice) == PortFair("ambergate", domain.Rice) {
		t.Fatal("ports should price rice differently")
	}
}

func TestMakerQuotesAroundTheSeasonFactor(t *testing.T) {
	m := &fakeMarket{}
	b := NewMarketMaker(m, "mm", domain.Rice, 1000, 1)
	b.DriftBps, b.Levels = 0, 1
	b.Factor = func() int64 { return 80 }
	if err := b.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if m.places[0].Price >= 800 || m.places[1].Price <= 800 || m.places[1].Price > 810 {
		t.Fatalf("quotes %d / %d around 800", m.places[0].Price, m.places[1].Price)
	}
}
