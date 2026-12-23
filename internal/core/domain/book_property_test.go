package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"testing"
)

// command is either a place or a cancel.
type command struct {
	place  *PlaceOrder
	cancel *CancelOrder
}

func randomCommands(r *rand.Rand, n int) []command {
	players := []string{"asha", "ravi", "meera", "dev", "lina"}
	var cmds []command
	var placed []PlaceOrder
	for i := 0; i < n; i++ {
		if len(placed) > 0 && r.IntN(10) == 0 {
			prev := placed[r.IntN(len(placed))]
			if r.IntN(2) == 0 { // exact resubmit: replay
				cmds = append(cmds, command{place: &prev})
			} else { // same coid, different payload: reuse
				prev.Qty++
				cmds = append(cmds, command{place: &prev})
			}
			continue
		}
		p := players[r.IntN(len(players))]
		coid := fmt.Sprintf("c%d", r.IntN(n)) // collisions give replays
		side := Side(1 + r.IntN(2))
		switch x := r.IntN(100); {
		case x < 65:
			cmds = append(cmds, command{place: &PlaceOrder{Player: p, ClientOrderID: coid, Side: side,
				Type: Limit, Price: 95 + r.Int64N(11), Qty: 1 + r.Int64N(10)}})
		case x < 78:
			po := PlaceOrder{Player: p, ClientOrderID: coid, Side: side, Type: Market, Qty: 1 + r.Int64N(15)}
			if side == Buy {
				po.Budget = 50 + r.Int64N(1500)
			}
			cmds = append(cmds, command{place: &po})
		case x < 82:
			cmds = append(cmds, command{place: &PlaceOrder{Player: p, ClientOrderID: coid, Side: side,
				Type: Limit, Price: -1, Qty: 1}}) // rejected
		default:
			cmds = append(cmds, command{cancel: &CancelOrder{Player: p, OrderID: uint64(1 + r.IntN(i+1))}})
		}
		if c := cmds[len(cmds)-1]; c.place != nil {
			placed = append(placed, *c.place)
		}
	}
	return cmds
}

type engine interface {
	Place(PlaceOrder) []Event
	Cancel(CancelOrder) []Event
}

func run(e engine, cmds []command) []Event {
	var out []Event
	for _, c := range cmds {
		if c.place != nil {
			out = append(out, e.Place(*c.place)...)
		} else {
			out = append(out, e.Cancel(*c.cancel)...)
		}
	}
	return out
}

// refBook is a deliberately naive engine: it scans every resting order to
// find the best maker. It shares no matching code with Book.
type refBook struct {
	orders   []*resting // arrival order
	accepted map[clientKey]acceptedOrder
	next     uint64
	seq      uint64
}

func (b *refBook) emit(out []Event, e Event) []Event {
	b.seq++
	e.Seq = b.seq
	return append(out, e)
}

func (b *refBook) best(taker *resting, typ OrderType) int {
	bi := -1
	for i, o := range b.orders {
		if o.side == taker.side {
			continue
		}
		if typ == Limit && ((taker.side == Buy && o.price > taker.price) || (taker.side == Sell && o.price < taker.price)) {
			continue
		}
		if bi < 0 {
			bi = i
			continue
		}
		cur := b.orders[bi]
		better := (taker.side == Buy && o.price < cur.price) || (taker.side == Sell && o.price > cur.price)
		if better {
			bi = i
		}
	}
	return bi
}

func (b *refBook) Place(c PlaceOrder) []Event {
	if b.accepted == nil {
		b.accepted = map[clientKey]acceptedOrder{}
	}
	if prev, ok := b.accepted[clientKey{c.Player, c.ClientOrderID}]; ok {
		if prev.cmd != c {
			return []Event{c.rejection(RejectReuse)}
		}
		e := prev.event
		e.Replayed = true
		return []Event{e}
	}
	var out []Event
	if code := c.Check(); code != "" {
		return b.emit(out, c.rejection(code))
	}
	b.next++
	t := &resting{id: b.next, player: c.Player, coid: c.ClientOrderID, side: c.Side, price: c.Price, remaining: c.Qty}
	out = b.emit(out, Event{Kind: EvAccepted, OrderID: t.id, Player: c.Player, ClientOrderID: c.ClientOrderID,
		Side: c.Side, Type: c.Type, Price: c.Price, Qty: c.Qty})
	b.accepted[clientKey{c.Player, c.ClientOrderID}] = acceptedOrder{cmd: c, event: out[0]}
	budget := c.Budget
	outOfBudget := false
	for t.remaining > 0 {
		i := b.best(t, c.Type)
		if i < 0 {
			break
		}
		m := b.orders[i]
		if c.Type == Market && c.Side == Buy && budget/m.price == 0 {
			outOfBudget = true
			break
		}
		if m.player == t.player {
			out = b.emit(out, Event{Kind: EvCancelled, OrderID: m.id, Player: m.player, ClientOrderID: m.coid,
				Side: m.side, Type: Limit, Price: m.price, Qty: m.remaining, Reason: ReasonSelfTrade})
			b.orders = append(b.orders[:i], b.orders[i+1:]...)
			continue
		}
		q := min(t.remaining, m.remaining)
		if c.Type == Market && c.Side == Buy {
			q = min(q, budget/m.price)
			budget -= q * m.price
		}
		out = b.emit(out, Event{Kind: EvTrade, OrderID: t.id, Player: t.player, ClientOrderID: t.coid,
			Side: t.side, Type: c.Type, Price: m.price, Qty: q, MakerOrderID: m.id, Maker: m.player})
		t.remaining -= q
		m.remaining -= q
		if m.remaining == 0 {
			b.orders = append(b.orders[:i], b.orders[i+1:]...)
		}
	}
	if t.remaining > 0 {
		if c.Type == Limit {
			b.orders = append(b.orders, t)
			out = b.emit(out, Event{Kind: EvRested, OrderID: t.id, Player: t.player, ClientOrderID: t.coid,
				Side: t.side, Type: Limit, Price: t.price, Qty: t.remaining})
		} else {
			reason := ReasonUnfilled
			if outOfBudget {
				reason = ReasonBudget
			}
			out = b.emit(out, Event{Kind: EvCancelled, OrderID: t.id, Player: t.player, ClientOrderID: t.coid,
				Side: t.side, Type: Market, Qty: t.remaining, Reason: reason})
		}
	}
	return out
}

func (b *refBook) Cancel(c CancelOrder) []Event {
	for i, o := range b.orders {
		if o.id == c.OrderID && o.player == c.Player {
			b.orders = append(b.orders[:i], b.orders[i+1:]...)
			return b.emit(nil, Event{Kind: EvCancelled, OrderID: o.id, Player: o.player, ClientOrderID: o.coid,
				Side: o.side, Type: Limit, Price: o.price, Qty: o.remaining, Reason: ReasonUser})
		}
	}
	return b.emit(nil, Event{Kind: EvRejected, OrderID: c.OrderID, Player: c.Player, Reason: ReasonNotFound})
}

// TestBookMatchesReference compares Book with the naive engine on random
// command streams, event by event.
func TestBookMatchesReference(t *testing.T) {
	for seed := uint64(0); seed < 40; seed++ {
		cmds := randomCommands(rand.New(rand.NewPCG(seed, 1)), 600)
		got := run(mustBook(), cmds)
		want := run(&refBook{}, cmds)
		if len(got) != len(want) {
			t.Fatalf("seed %d: %d events, reference %d", seed, len(got), len(want))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("seed %d event %d:\n got  %v\n want %v", seed, i, got[i], want[i])
			}
		}
	}
}

// TestBookInvariants checks, after every command, that the book is not
// crossed, levels are strictly ordered and non-empty, and every order's
// quantity is accounted for.
func TestBookInvariants(t *testing.T) {
	cmds := randomCommands(rand.New(rand.NewPCG(9, 9)), 3000)
	b := mustBook()
	accepted := map[uint64]int64{}
	used := map[uint64]int64{} // filled + cancelled + resting
	trades := 0
	for i, c := range cmds {
		evs := run(b, []command{c})
		for _, e := range evs {
			switch e.Kind {
			case EvAccepted:
				if !e.Replayed {
					accepted[e.OrderID] = e.Qty
				}
			case EvTrade:
				used[e.OrderID] += e.Qty
				used[e.MakerOrderID] += e.Qty
				trades++
			case EvCancelled:
				used[e.OrderID] += e.Qty
			}
		}
		for si, side := range [][]*level{b.bids, b.asks} {
			for j, l := range side {
				if len(l.orders) == 0 {
					t.Fatalf("cmd %d: empty level %d", i, l.price)
				}
				if j > 0 && ((si == 0 && l.price >= side[j-1].price) || (si == 1 && l.price <= side[j-1].price)) {
					t.Fatalf("cmd %d: levels out of order", i)
				}
			}
		}
		if len(b.bids) > 0 && len(b.asks) > 0 && b.bids[0].price >= b.asks[0].price {
			t.Fatalf("cmd %d: crossed book %d/%d", i, b.bids[0].price, b.asks[0].price)
		}
	}
	for _, o := range b.Snapshot() {
		used[o.OrderID] += o.Remaining
	}
	for id, q := range accepted {
		if used[id] != q {
			t.Fatalf("order %d: accepted %d, accounted %d", id, q, used[id])
		}
	}
	if trades < 500 {
		t.Fatalf("only %d trades; generator too weak", trades)
	}
}

// TestSpecProperties checks matching rules directly from the event stream,
// without a reference engine: market buys stay within budget, trades happen
// at the maker's resting price and within the taker's limit, makers at a
// price are consumed oldest first, nobody trades with themselves, and
// sequence numbers strictly increase.
func TestSpecProperties(t *testing.T) {
	type rest struct {
		player    string
		side      Side
		price     int64
		remaining int64
	}
	stats := map[string]int{}
	for seed := uint64(0); seed < 20; seed++ {
		cmds := randomCommands(rand.New(rand.NewPCG(seed, 77)), 800)
		b := mustBook()
		resting := map[uint64]*rest{}
		var lastSeq uint64
		for ci, c := range cmds {
			evs := run(b, []command{c})
			var spent int64
			for _, e := range evs {
				if e.Replayed {
					stats["replay"]++
					continue
				}
				if e.Seq == 0 {
					if e.Reason != RejectReuse {
						t.Fatalf("seed %d cmd %d: unsequenced %v", seed, ci, e)
					}
					stats["reuse"]++
					continue
				}
				if e.Seq <= lastSeq {
					t.Fatalf("seed %d cmd %d: seq %d after %d", seed, ci, e.Seq, lastSeq)
				}
				lastSeq = e.Seq
				switch e.Kind {
				case EvRested:
					resting[e.OrderID] = &rest{e.Player, e.Side, e.Price, e.Qty}
				case EvCancelled:
					delete(resting, e.OrderID)
				case EvTrade:
					stats["trade"]++
					m := resting[e.MakerOrderID]
					if m == nil || e.Price != m.price || m.side == e.Side {
						t.Fatalf("seed %d cmd %d: trade %v not at a resting maker's price", seed, ci, e)
					}
					if m.player == e.Player || e.Maker != m.player {
						t.Fatalf("seed %d cmd %d: self or misattributed trade %v", seed, ci, e)
					}
					if p := c.place; p.Type == Limit && ((p.Side == Buy && e.Price > p.Price) || (p.Side == Sell && e.Price < p.Price)) {
						t.Fatalf("seed %d cmd %d: trade %v outside limit %d", seed, ci, e, p.Price)
					}
					for id, o := range resting {
						if o.side == m.side && o.price == m.price && id < e.MakerOrderID {
							t.Fatalf("seed %d cmd %d: maker %d filled before older %d", seed, ci, e.MakerOrderID, id)
						}
					}
					spent += e.Price * e.Qty
					if m.remaining -= e.Qty; m.remaining == 0 {
						delete(resting, e.MakerOrderID)
					}
				}
			}
			if p := c.place; p != nil && p.Type == Market && p.Side == Buy && spent > p.Budget {
				t.Fatalf("seed %d cmd %d: spent %d of budget %d", seed, ci, spent, p.Budget)
			}
		}
	}
	if stats["trade"] < 1000 || stats["replay"] < 50 || stats["reuse"] < 50 {
		t.Fatalf("generator too weak: %v", stats)
	}
}

// goldenTapeSHA is the hash of the event tape for the shuffled scenario in
// TestDeterministicReplay. It changes only if matching behaviour or the
// event encoding changes; update it deliberately when that is intended.
const goldenTapeSHA = "6682b7d7ec2377132642dcb702bba4d8bfde6ba4ca876068d29a00386b309df7"

// TestDeterministicReplay runs one shuffled scenario 100 times on fresh
// books and requires byte-identical tapes and final books, matching a
// pinned hash.
func TestDeterministicReplay(t *testing.T) {
	r := rand.New(rand.NewPCG(2026, 12))
	cmds := randomCommands(r, 2000)
	r.Shuffle(len(cmds), func(i, j int) { cmds[i], cmds[j] = cmds[j], cmds[i] })
	var first string
	for i := 0; i < 100; i++ {
		b := mustBook()
		tp := tape(run(b, cmds)) + fmt.Sprint(b.Snapshot())
		if i == 0 {
			first = tp
			continue
		}
		if tp != first {
			t.Fatalf("run %d diverged", i)
		}
	}
	sum := sha256.Sum256([]byte(first))
	if got := hex.EncodeToString(sum[:]); got != goldenTapeSHA {
		t.Fatalf("tape hash %s, golden %s", got, goldenTapeSHA)
	}
}
