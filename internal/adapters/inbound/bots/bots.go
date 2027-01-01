// Package bots provides liquidity bots that trade through the same market
// interface as players: market makers that quote a ladder around a drifting
// fair price, and takers that cross the spread now and then.
package bots

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// Market is what a bot trades against.
type Market interface {
	Place(ctx context.Context, good domain.Asset, cmd domain.PlaceOrder) ([]domain.Event, error)
	Cancel(ctx context.Context, good domain.Asset, cmd domain.CancelOrder) ([]domain.Event, error)
	Depth(good domain.Asset, n int) (bids, asks []domain.DepthLevel, err error)
}

// Bot is anything that acts once per tick.
type Bot interface {
	Step(ctx context.Context) error
}

// FairPrices are starting reference prices in cowries per unit.
var FairPrices = map[domain.Asset]int64{
	domain.Rice: 1200, domain.Jute: 900, domain.Salt: 600, domain.Fish: 800, domain.Timber: 1500,
	domain.Pepper: 3000, domain.Iron: 2500, domain.Copper: 2800, domain.Cloth: 2000, domain.Indigo: 3500,
}

// portFactors make each port cheap in what it produces and dear in what it
// wants (the README's world table), in percent of FairPrices. Unlisted
// goods are 100.
var portFactors = map[string]map[domain.Asset]int64{
	"kaveri":    {domain.Rice: 70, domain.Jute: 70, domain.Iron: 130, domain.Salt: 130},
	"saltmere":  {domain.Salt: 60, domain.Fish: 70, domain.Timber: 130, domain.Cloth: 125},
	"ambergate": {domain.Timber: 65, domain.Pepper: 70, domain.Rice: 130, domain.Salt: 125},
	"tamraghat": {domain.Iron: 70, domain.Copper: 70, domain.Pepper: 130, domain.Cloth: 125},
	"indrasar":  {domain.Cloth: 70, domain.Indigo: 70, domain.Jute: 130, domain.Copper: 125},
}

// PortFair returns the starting fair price of good at port. The spread
// between ports is what makes carrying cargo worth it.
func PortFair(port string, good domain.Asset) int64 {
	f, ok := portFactors[port][good]
	if !ok {
		f = 100
	}
	return FairPrices[good] * f / 100
}

// MarketMaker keeps a ladder of Levels bids and asks around a fair price
// that random-walks by up to DriftBps basis points per step and is pulled
// RevertBps basis points of the gap back toward its starting price, so the
// market wanders but stays near FairPrices. Each step it cancels its
// previous quotes and posts fresh ones.
type MarketMaker struct {
	Player    string
	Good      domain.Asset
	Levels    int
	StepBps   int64 // distance between ladder rungs, in basis points of fair
	DriftBps  int64
	RevertBps int64
	Qty       int64
	MinPrice  int64
	// Every > 1 requotes only every Every steps (or when nothing rests),
	// to cut command volume. Phase shifts which steps those are, so many
	// makers with the same Every spread their requotes over the cycle.
	Every int
	Phase int
	// Factor, if set, scales quotes by a percentage (the season's price
	// shift) around the drifting fair price, rounding down. With Every > 1
	// resting quotes keep the old season's prices for up to Every-1 steps
	// after a season turns.
	Factor  func() int64
	steps   int
	market  Market
	rng     *rand.Rand
	fair    int64
	anchor  int64
	resting []uint64
	coid    int
}

// NewMarketMaker returns a maker for good starting at fair.
func NewMarketMaker(m Market, player string, good domain.Asset, fair int64, seed uint64) *MarketMaker {
	return &MarketMaker{Player: player, Good: good, Levels: 3, StepBps: 50, DriftBps: 100, RevertBps: 100, Qty: 5,
		MinPrice: 10, market: m, rng: rand.New(rand.NewPCG(seed, 0x6d6d)), fair: fair, anchor: fair}
}

// Fair returns the current reference price.
func (b *MarketMaker) Fair() int64 { return b.fair }

func (b *MarketMaker) nextCOID() string {
	b.coid++
	return fmt.Sprintf("q%d", b.coid)
}

// Step requotes the ladder.
func (b *MarketMaker) Step(ctx context.Context) error {
	b.steps++
	if b.Every > 1 && len(b.resting) > 0 && (b.steps+b.Phase)%b.Every != 0 {
		return nil
	}
	for _, id := range b.resting {
		if _, err := b.market.Cancel(ctx, b.Good, domain.CancelOrder{Player: b.Player, OrderID: id}); err != nil {
			return err
		}
	}
	b.resting = b.resting[:0]
	drift := b.fair * (b.rng.Int64N(2*b.DriftBps+1) - b.DriftBps) / 10_000
	revert := (b.anchor - b.fair) * b.RevertBps / 10_000
	b.fair = max(b.MinPrice, b.fair+drift+revert)
	mid := b.fair
	if b.Factor != nil {
		mid = max(b.MinPrice, mid*b.Factor()/100)
	}
	step := max(1, mid*b.StepBps/10_000)
	for i := int64(1); i <= int64(b.Levels); i++ {
		for _, q := range []struct {
			side  domain.Side
			price int64
		}{{domain.Buy, mid - i*step}, {domain.Sell, mid + i*step}} {
			if q.price < 1 {
				continue
			}
			evs, err := b.market.Place(ctx, b.Good, domain.PlaceOrder{Player: b.Player, ClientOrderID: b.nextCOID(),
				Side: q.side, Type: domain.Limit, Price: q.price, Qty: b.Qty})
			if errors.Is(err, domain.ErrInsufficientFunds) {
				continue // out of inventory on this side; quote the other
			}
			if err != nil {
				return err
			}
			for _, e := range evs {
				if e.Kind == domain.EvRested {
					b.resting = append(b.resting, e.OrderID)
				}
			}
		}
	}
	return nil
}

// Taker sends a small market order in a random good with probability
// Chance per step.
type Taker struct {
	Player string
	Goods  []domain.Asset
	Chance float64
	MaxQty int64
	market Market
	rng    *rand.Rand
	coid   int
}

// NewTaker returns a taker over goods.
func NewTaker(m Market, player string, goods []domain.Asset, seed uint64) *Taker {
	return &Taker{Player: player, Goods: goods, Chance: 0.5, MaxQty: 3, market: m,
		rng: rand.New(rand.NewPCG(seed, 0x7461))}
}

// Step maybe trades.
func (b *Taker) Step(ctx context.Context) error {
	if len(b.Goods) == 0 || b.rng.Float64() >= b.Chance {
		return nil
	}
	good := b.Goods[b.rng.IntN(len(b.Goods))]
	_, asks, err := b.market.Depth(good, 1)
	if err != nil {
		return err
	}
	b.coid++
	cmd := domain.PlaceOrder{Player: b.Player, ClientOrderID: fmt.Sprintf("t%d", b.coid), Type: domain.Market,
		Qty: 1 + b.rng.Int64N(b.MaxQty)}
	if b.rng.IntN(2) == 0 {
		if len(asks) == 0 {
			return nil
		}
		cmd.Side, cmd.Budget = domain.Buy, asks[0].Price*cmd.Qty*2
	} else {
		cmd.Side = domain.Sell
	}
	_, err = b.market.Place(ctx, good, cmd)
	if errors.Is(err, domain.ErrInsufficientFunds) {
		return nil
	}
	return err
}

// warnEvery is the most often one bot's step failures are logged.
const warnEvery = 30 * time.Second

// Run steps every bot each interval until ctx ends, and returns after the
// step in flight finishes. A bot error does not stop the others. If
// fatal(err) is true (say, the exchange halted) that bot is logged once and
// stopped; other errors are logged at most once per warnEvery per bot, with
// the number suppressed in between.
func Run(ctx context.Context, interval time.Duration, log *slog.Logger, fatal func(error) bool, bots ...Bot) {
	t := time.NewTicker(interval)
	defer t.Stop()
	type state struct {
		stopped    bool
		lastWarn   time.Time
		suppressed int
	}
	st := make([]state, len(bots))
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			for i, b := range bots {
				s := &st[i]
				if s.stopped {
					continue
				}
				err := b.Step(ctx)
				if err == nil || ctx.Err() != nil {
					continue
				}
				switch {
				case fatal != nil && fatal(err):
					s.stopped = true
					log.Error("bot stopped", "bot", i, "err", err)
				case now.Sub(s.lastWarn) >= warnEvery:
					log.Warn("bot step failed", "bot", i, "err", err, "suppressed", s.suppressed)
					s.lastWarn, s.suppressed = now, 0
				default:
					s.suppressed++
				}
			}
		}
	}
}
