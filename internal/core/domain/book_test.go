package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func mustBook() *Book {
	b, err := NewBook("kaveri", Rice)
	if err != nil {
		panic(err)
	}
	return b
}

func lim(player, coid string, side Side, price, qty int64) PlaceOrder {
	return PlaceOrder{Player: player, ClientOrderID: coid, Side: side, Type: Limit, Price: price, Qty: qty}
}

func tape(evs []Event) string {
	var b strings.Builder
	for _, e := range evs {
		b.WriteString(e.String())
		b.WriteByte('\n')
	}
	return b.String()
}

func kinds(evs []Event) []EventKind {
	out := make([]EventKind, len(evs))
	for i, e := range evs {
		out[i] = e.Kind
	}
	return out
}

func wantKinds(t *testing.T, evs []Event, want ...EventKind) {
	t.Helper()
	if fmt.Sprint(kinds(evs)) != fmt.Sprint(want) {
		t.Fatalf("kinds %v, want %v\n%s", kinds(evs), want, tape(evs))
	}
}

func TestLimitRestsAndCrossesAtMakerPrice(t *testing.T) {
	b := mustBook()
	wantKinds(t, b.Place(lim("asha", "a1", Sell, 105, 10)), EvAccepted, EvRested)
	evs := b.Place(lim("ravi", "r1", Buy, 110, 4))
	wantKinds(t, evs, EvAccepted, EvTrade)
	tr := evs[1]
	if tr.Price != 105 || tr.Qty != 4 || tr.Maker != "asha" || tr.Player != "ravi" || tr.MakerOrderID != 1 || tr.OrderID != 2 {
		t.Fatalf("bad trade %v", tr)
	}
	if o, _ := b.Order(1); o.Remaining != 6 {
		t.Fatalf("maker remaining %d", o.Remaining)
	}
}

func TestPriceThenTimePriority(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "1", Sell, 101, 5)) // id 1
	b.Place(lim("b", "1", Sell, 100, 5)) // id 2: better price
	b.Place(lim("c", "1", Sell, 100, 5)) // id 3: same price, later
	evs := b.Place(lim("d", "1", Buy, 101, 12))
	wantKinds(t, evs, EvAccepted, EvTrade, EvTrade, EvTrade)
	got := []uint64{evs[1].MakerOrderID, evs[2].MakerOrderID, evs[3].MakerOrderID}
	if fmt.Sprint(got) != "[2 3 1]" || evs[3].Qty != 2 || evs[3].Price != 101 {
		t.Fatalf("fill order %v\n%s", got, tape(evs))
	}
}

func TestPartialFillRestsRemainder(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "1", Sell, 100, 3))
	evs := b.Place(lim("b", "1", Buy, 100, 5))
	wantKinds(t, evs, EvAccepted, EvTrade, EvRested)
	if evs[2].Qty != 2 {
		t.Fatalf("rested %d", evs[2].Qty)
	}
	bids, asks := b.Depth(0)
	if len(asks) != 0 || len(bids) != 1 || bids[0] != (DepthLevel{100, 2, 1}) {
		t.Fatalf("depth %v %v", bids, asks)
	}
}

func TestCancel(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "1", Buy, 90, 3))
	wantKinds(t, b.Cancel(CancelOrder{Player: "b", OrderID: 1}), EvRejected)
	wantKinds(t, b.Cancel(CancelOrder{Player: "a", OrderID: 9}), EvRejected)
	evs := b.Cancel(CancelOrder{Player: "a", OrderID: 1})
	wantKinds(t, evs, EvCancelled)
	if evs[0].Qty != 3 || evs[0].Price != 90 || evs[0].Reason != ReasonUser {
		t.Fatalf("bad cancel %v", evs[0])
	}
	wantKinds(t, b.Cancel(CancelOrder{Player: "a", OrderID: 1}), EvRejected)
	if len(b.Snapshot()) != 0 {
		t.Fatal("book not empty")
	}
}

func TestMarketSellCancelsRemainder(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "1", Buy, 100, 2))
	evs := b.Place(PlaceOrder{Player: "b", ClientOrderID: "m", Side: Sell, Type: Market, Qty: 5})
	wantKinds(t, evs, EvAccepted, EvTrade, EvCancelled)
	if evs[2].Qty != 3 || evs[2].Reason != ReasonUnfilled {
		t.Fatalf("bad remainder %v", evs[2])
	}
}

func TestMarketBuyRespectsBudget(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "1", Sell, 100, 2))
	b.Place(lim("a", "2", Sell, 150, 5))
	evs := b.Place(PlaceOrder{Player: "b", ClientOrderID: "m", Side: Buy, Type: Market, Qty: 10, Budget: 520})
	// 2@100 = 200, then 320/150 = 2 more, 20 left over.
	wantKinds(t, evs, EvAccepted, EvTrade, EvTrade, EvCancelled)
	if evs[2].Qty != 2 || evs[3].Qty != 6 || evs[3].Reason != ReasonBudget {
		t.Fatalf("%s", tape(evs))
	}
}

func TestSelfTradePreventionCancelsResting(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "1", Sell, 100, 2))
	b.Place(lim("c", "1", Sell, 101, 2))
	evs := b.Place(lim("a", "2", Buy, 101, 3))
	wantKinds(t, evs, EvAccepted, EvCancelled, EvTrade, EvRested)
	if evs[1].OrderID != 1 || evs[1].Reason != ReasonSelfTrade || evs[2].Maker != "c" || evs[3].Qty != 1 {
		t.Fatalf("%s", tape(evs))
	}
}

func TestClientOrderIDIsIdempotent(t *testing.T) {
	b := mustBook()
	first := b.Place(lim("a", "x", Buy, 100, 2))
	again := b.Place(lim("a", "x", Buy, 100, 2))
	if len(again) != 1 || !again[0].Replayed || again[0].OrderID != first[0].OrderID || again[0].Seq != first[0].Seq {
		t.Fatalf("replay %v vs %v", again, first)
	}
	if len(b.Snapshot()) != 1 {
		t.Fatal("replay changed the book")
	}
	// Same coid for another player is a new order.
	wantKinds(t, b.Place(lim("b", "x", Buy, 100, 2)), EvAccepted, EvRested)
}

// TestClientOrderIDReuseRejected is the regression for a reused coid with a
// different command being acknowledged as a replay.
func TestClientOrderIDReuseRejected(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "x", Buy, 10, 5))
	evs := b.Place(lim("a", "x", Sell, 99, 9))
	wantKinds(t, evs, EvRejected)
	if evs[0].Reason != RejectReuse || evs[0].Seq != 0 || evs[0].Replayed {
		t.Fatalf("got %v", evs[0])
	}
	if b.nextSeq != 2 || len(b.Snapshot()) != 1 {
		t.Fatal("reuse rejection changed state")
	}
}

func TestMarketBuyThatCannotAffordCancelsNothing(t *testing.T) {
	b := mustBook()
	b.Place(lim("a", "1", Sell, 100, 5))
	b.Place(lim("b", "1", Sell, 100, 5))
	evs := b.Place(PlaceOrder{Player: "a", ClientOrderID: "m", Side: Buy, Type: Market, Qty: 5, Budget: 50})
	wantKinds(t, evs, EvAccepted, EvCancelled)
	if evs[1].OrderID != evs[0].OrderID || evs[1].Reason != ReasonBudget {
		t.Fatalf("%s", tape(evs))
	}
	if len(b.Snapshot()) != 2 {
		t.Fatal("resting order was cancelled")
	}
}

func TestNewBookValidates(t *testing.T) {
	for _, c := range []struct {
		port string
		good Asset
	}{{"kaveri", Coin}, {"kaveri", "GOLD"}, {"Kaveri", Rice}, {"", Rice}} {
		if _, err := NewBook(c.port, c.good); !errors.Is(err, ErrInvalidOrder) {
			t.Errorf("NewBook(%q, %q): %v", c.port, c.good, err)
		}
	}
}

func TestRejectionDoesNotEchoInvalidInput(t *testing.T) {
	b := mustBook()
	long := strings.Repeat("x", 500)
	evs := b.Place(lim("a", long, Buy, 1, 1))
	if evs[0].ClientOrderID != "" || evs[0].Reason != RejectClientOrderID {
		t.Fatalf("got %+v", evs[0])
	}
	evs = b.Place(lim(long, "x", Buy, 1, 1))
	if evs[0].Player != "" || evs[0].Reason != RejectPlayer {
		t.Fatalf("got %+v", evs[0])
	}
}

func TestRejectionsDoNotConsumeClientOrderID(t *testing.T) {
	b := mustBook()
	bad := []PlaceOrder{
		lim("a", "x", Buy, 0, 1),
		lim("a", "x", Buy, MaxPrice+1, 1),
		lim("a", "x", Buy, 1, 0),
		lim("a", "x", Buy, 1, MaxQty+1),
		lim("a", "x", 3, 1, 1),
		lim("A!", "x", Buy, 1, 1),
		lim("a", "", Buy, 1, 1),
		{Player: "a", ClientOrderID: "x", Side: Buy, Type: Market, Qty: 1},
		{Player: "a", ClientOrderID: "x", Side: Sell, Type: Market, Qty: 1, Budget: 5},
		{Player: "a", ClientOrderID: "x", Side: Buy, Type: Market, Qty: 1, Price: 5, Budget: 5},
		{Player: "a", ClientOrderID: "x", Side: Buy, Type: Limit, Qty: 1, Price: 5, Budget: 5},
		{Player: "a", ClientOrderID: "x", Side: Buy, Type: 9, Qty: 1, Price: 5},
	}
	codes := []string{RejectPrice, RejectPrice, RejectQty, RejectQty, RejectSide, RejectPlayer,
		RejectClientOrderID, RejectBudget, RejectBudget, RejectPrice, RejectBudget, RejectType}
	for i, c := range bad {
		evs := b.Place(c)
		wantKinds(t, evs, EvRejected)
		if evs[0].Reason != codes[i] {
			t.Errorf("case %d: reason %q, want %q", i, evs[0].Reason, codes[i])
		}
	}
	wantKinds(t, b.Place(lim("a", "x", Buy, 1, 1)), EvAccepted, EvRested)
}

func TestAcceptedLookup(t *testing.T) {
	b := mustBook()
	if b.Accepted("a", "x") {
		t.Fatal("unknown order reported accepted")
	}
	b.Place(lim("a", "x", Buy, 10, 1))
	b.Place(lim("a", "bad", Buy, 0, 1))
	if !b.Accepted("a", "x") || b.Accepted("a", "bad") || b.Accepted("b", "x") {
		t.Fatal("wrong accepted state")
	}
	if e := lim("a", "y", Buy, 10, 1).Rejection(RejectFunds); e.Kind != EvRejected || e.Seq != 0 || e.Reason != RejectFunds {
		t.Fatalf("got %+v", e)
	}
}

// TestClientOrderIDMustBeVisibleASCII pins the predicate that keeps client
// order ids byte-exact in every event log store.
func TestClientOrderIDMustBeVisibleASCII(t *testing.T) {
	for _, coid := range []string{
		"", " ", "a b", "a\x00b", "a\xffb", "a\xfeb", "a\u00a0b", "café", "a\u2028b", "a\tb", "a\x7fb",
		strings.Repeat("x", MaxClientOrderIDLen+1),
	} {
		b := mustBook()
		evs := b.Place(lim("a", coid, Buy, 1, 1))
		wantKinds(t, evs, EvRejected)
		if evs[0].Reason != RejectClientOrderID || evs[0].ClientOrderID != "" {
			t.Fatalf("%q: got %+v", coid, evs[0])
		}
	}
	for _, coid := range []string{"c1", `\u0000`, "!~", strings.Repeat("x", MaxClientOrderIDLen)} {
		b := mustBook()
		evs := b.Place(lim("a", coid, Buy, 1, 1))
		if evs[0].Kind != EvAccepted || evs[0].ClientOrderID != coid {
			t.Fatalf("%q: got %+v", coid, evs[0])
		}
	}
}

// TestRejectionEchoesOnlyValidClientOrderID covers rejections decided
// outside the engine, which echo the id through Rejection.
func TestRejectionEchoesOnlyValidClientOrderID(t *testing.T) {
	if e := (PlaceOrder{ClientOrderID: "a\x00b"}).Rejection(RejectFunds); e.ClientOrderID != "" {
		t.Fatalf("echoed %q", e.ClientOrderID)
	}
	if e := (PlaceOrder{ClientOrderID: "ok"}).Rejection(RejectFunds); e.ClientOrderID != "ok" {
		t.Fatalf("dropped valid id: %q", e.ClientOrderID)
	}
}
