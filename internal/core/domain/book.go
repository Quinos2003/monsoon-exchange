package domain

import (
	"fmt"
	"sort"
)

// Book is the order book and matching engine for one good at one port. It
// is single-threaded and deterministic: the same sequence of commands always
// yields the same events. It never reads clocks or randomness and never
// ranges over maps when producing output.
type Book struct {
	Port string
	Good Asset

	bids, asks []*level // best first: bids descending, asks ascending
	byID       map[uint64]*resting
	// accepted remembers each client order's command and first Accepted
	// event for idempotency. It grows by one entry per order; trading
	// rounds are bounded and the book is reset at round end.
	accepted  map[clientKey]acceptedOrder
	nextOrder uint64
	nextSeq   uint64
}

type clientKey struct{ player, clientOrderID string }

type acceptedOrder struct {
	cmd   PlaceOrder
	event Event
}

type level struct {
	price  int64
	orders []*resting // FIFO: time priority
}

type resting struct {
	id        uint64
	player    string
	coid      string
	side      Side
	price     int64
	remaining int64
}

// NewBook returns an empty book for a good (not COIN) at port.
func NewBook(port string, good Asset) (*Book, error) {
	if !ValidName(port) {
		return nil, fmt.Errorf("%w: port %q", ErrInvalidOrder, port)
	}
	if err := good.Validate(); err != nil || good == Coin {
		return nil, fmt.Errorf("%w: no market for %q", ErrInvalidOrder, good)
	}
	return &Book{
		Port:     port,
		Good:     good,
		byID:     map[uint64]*resting{},
		accepted: map[clientKey]acceptedOrder{},
	}, nil
}

func (b *Book) emit(out []Event, e Event) []Event {
	b.nextSeq++
	e.Seq = b.nextSeq
	return append(out, e)
}

// Accepted reports whether (player, clientOrderID) already names an
// accepted order, so callers can tell a resubmit from a new order before
// committing anything for it.
func (b *Book) Accepted(player, clientOrderID string) bool {
	_, ok := b.accepted[clientKey{player, clientOrderID}]
	return ok
}

// Place runs a PlaceOrder command and returns the resulting events.
//
// Repeating an accepted (Player, ClientOrderID) with the identical command
// returns the original Accepted event with Replayed set and changes nothing.
// Replayed events are acknowledgements for the caller only: adapters must
// not publish or persist them again. Repeating it with a different command
// is rejected with RejectReuse and consumes no sequence number. Rejected
// commands do not consume their ClientOrderID.
func (b *Book) Place(cmd PlaceOrder) []Event {
	if prev, ok := b.accepted[clientKey{cmd.Player, cmd.ClientOrderID}]; ok {
		if prev.cmd != cmd {
			return []Event{cmd.rejection(RejectReuse)}
		}
		e := prev.event
		e.Replayed = true
		return []Event{e}
	}
	var out []Event
	if code := cmd.Check(); code != "" {
		return b.emit(out, cmd.rejection(code))
	}
	b.nextOrder++
	taker := &resting{id: b.nextOrder, player: cmd.Player, coid: cmd.ClientOrderID,
		side: cmd.Side, price: cmd.Price, remaining: cmd.Qty}
	out = b.emit(out, Event{Kind: EvAccepted, OrderID: taker.id, Player: cmd.Player,
		ClientOrderID: cmd.ClientOrderID, Side: cmd.Side, Type: cmd.Type, Price: cmd.Price, Qty: cmd.Qty})
	b.accepted[clientKey{cmd.Player, cmd.ClientOrderID}] = acceptedOrder{cmd: cmd, event: out[0]}

	budget := cmd.Budget
	out = b.match(out, taker, cmd.Type, &budget)

	switch {
	case taker.remaining == 0:
	case cmd.Type == Limit:
		b.rest(taker)
		out = b.emit(out, Event{Kind: EvRested, OrderID: taker.id, Player: taker.player,
			ClientOrderID: taker.coid, Side: taker.side, Type: Limit, Price: taker.price, Qty: taker.remaining})
	default:
		reason := ReasonUnfilled
		if cmd.Side == Buy && b.crossable(taker, Market) {
			reason = ReasonBudget
		}
		out = b.emit(out, Event{Kind: EvCancelled, OrderID: taker.id, Player: taker.player,
			ClientOrderID: taker.coid, Side: taker.side, Type: Market, Qty: taker.remaining, Reason: reason})
	}
	return out
}

// crossable reports whether the best opposite level would trade with taker.
func (b *Book) crossable(taker *resting, typ OrderType) bool {
	opp := b.asks
	if taker.side == Sell {
		opp = b.bids
	}
	if len(opp) == 0 {
		return false
	}
	if typ == Market {
		return true
	}
	if taker.side == Buy {
		return opp[0].price <= taker.price
	}
	return opp[0].price >= taker.price
}

// match fills taker against the opposite side in price-time priority. A
// resting order owned by the taker's player is cancelled instead of traded
// (self-trade prevention). budget limits coin spent by market buys.
func (b *Book) match(out []Event, taker *resting, typ OrderType, budget *int64) []Event {
	for taker.remaining > 0 && b.crossable(taker, typ) {
		opp := &b.asks
		if taker.side == Sell {
			opp = &b.bids
		}
		lvl := (*opp)[0]
		maker := lvl.orders[0]
		// A market buy that cannot afford one unit stops before touching
		// anything, including its owner's resting orders.
		if typ == Market && taker.side == Buy && *budget/lvl.price == 0 {
			break
		}
		if maker.player == taker.player {
			out = b.emit(out, Event{Kind: EvCancelled, OrderID: maker.id, Player: maker.player,
				ClientOrderID: maker.coid, Side: maker.side, Type: Limit, Price: maker.price,
				Qty: maker.remaining, Reason: ReasonSelfTrade})
			b.remove(maker)
			continue
		}
		qty := min(taker.remaining, maker.remaining)
		if typ == Market && taker.side == Buy {
			qty = min(qty, *budget/lvl.price)
			*budget -= qty * lvl.price
		}
		out = b.emit(out, Event{Kind: EvTrade, OrderID: taker.id, Player: taker.player,
			ClientOrderID: taker.coid, Side: taker.side, Type: typ, Price: lvl.price, Qty: qty,
			MakerOrderID: maker.id, Maker: maker.player})
		taker.remaining -= qty
		maker.remaining -= qty
		if maker.remaining == 0 {
			b.remove(maker)
		}
	}
	return out
}

// Cancel removes a resting order owned by cmd.Player.
func (b *Book) Cancel(cmd CancelOrder) []Event {
	o, ok := b.byID[cmd.OrderID]
	if !ok || o.player != cmd.Player {
		return b.emit(nil, Event{Kind: EvRejected, OrderID: cmd.OrderID, Player: cmd.Player, Reason: ReasonNotFound})
	}
	b.remove(o)
	return b.emit(nil, Event{Kind: EvCancelled, OrderID: o.id, Player: o.player, ClientOrderID: o.coid,
		Side: o.side, Type: Limit, Price: o.price, Qty: o.remaining, Reason: ReasonUser})
}

func (b *Book) side(s Side) *[]*level {
	if s == Buy {
		return &b.bids
	}
	return &b.asks
}

// levelIndex finds the index where price sits (or would sit) on a side.
func levelIndex(levels []*level, s Side, price int64) int {
	return sort.Search(len(levels), func(i int) bool {
		if s == Buy {
			return levels[i].price <= price
		}
		return levels[i].price >= price
	})
}

func (b *Book) rest(o *resting) {
	levels := b.side(o.side)
	i := levelIndex(*levels, o.side, o.price)
	if i == len(*levels) || (*levels)[i].price != o.price {
		*levels = append(*levels, nil)
		copy((*levels)[i+1:], (*levels)[i:])
		(*levels)[i] = &level{price: o.price}
	}
	(*levels)[i].orders = append((*levels)[i].orders, o)
	b.byID[o.id] = o
}

func (b *Book) remove(o *resting) {
	levels := b.side(o.side)
	i := levelIndex(*levels, o.side, o.price)
	if i == len(*levels) || (*levels)[i].price != o.price {
		panic(fmt.Sprintf("book: order %d not at its level", o.id))
	}
	lvl := (*levels)[i]
	for j, r := range lvl.orders {
		if r == o {
			n := len(lvl.orders)
			copy(lvl.orders[j:], lvl.orders[j+1:])
			lvl.orders[n-1] = nil // drop the reference so it can be collected
			lvl.orders = lvl.orders[:n-1]
			break
		}
	}
	if len(lvl.orders) == 0 {
		n := len(*levels)
		copy((*levels)[i:], (*levels)[i+1:])
		(*levels)[n-1] = nil
		*levels = (*levels)[:n-1]
	}
	delete(b.byID, o.id)
}

// RestingOrder is a read-only view of an order in the book.
type RestingOrder struct {
	OrderID   uint64
	Player    string
	Side      Side
	Price     int64
	Remaining int64
}

// Order returns a resting order by id.
func (b *Book) Order(id uint64) (RestingOrder, bool) {
	o, ok := b.byID[id]
	if !ok {
		return RestingOrder{}, false
	}
	return RestingOrder{o.id, o.player, o.side, o.price, o.remaining}, true
}

// DepthLevel aggregates one price level.
type DepthLevel struct {
	Price  int64
	Qty    int64
	Orders int
}

// Depth returns up to n levels per side, best first (n <= 0 means all).
func (b *Book) Depth(n int) (bids, asks []DepthLevel) {
	agg := func(levels []*level) []DepthLevel {
		if n > 0 && len(levels) > n {
			levels = levels[:n]
		}
		out := make([]DepthLevel, 0, len(levels))
		for _, l := range levels {
			d := DepthLevel{Price: l.price, Orders: len(l.orders)}
			for _, o := range l.orders {
				d.Qty += o.remaining
			}
			out = append(out, d)
		}
		return out
	}
	return agg(b.bids), agg(b.asks)
}

// Snapshot returns every resting order in book priority order: bids best
// first, then asks best first, each level in time order.
func (b *Book) Snapshot() []RestingOrder {
	var out []RestingOrder
	for _, levels := range [][]*level{b.bids, b.asks} {
		for _, l := range levels {
			for _, o := range l.orders {
				out = append(out, RestingOrder{o.id, o.player, o.side, o.price, o.remaining})
			}
		}
	}
	return out
}
