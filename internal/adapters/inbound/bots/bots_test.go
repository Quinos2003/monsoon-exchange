package bots

import (
	"context"
	"testing"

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

func TestMakerRequotesEveryNSteps(t *testing.T) {
	m := &fakeMarket{}
	b := NewMarketMaker(m, "mm", domain.Rice, 1000, 1)
	b.Every = 3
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
