package service

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// mapLedger is a minimal ports.Ledger over domain.Apply with actor-scoped
// idempotency. Store behaviour is covered by the ledgercontract suite.
type mapLedger struct {
	bal  map[domain.BalanceKey]int64
	keys map[string]string
	fail error // returned by the next Post with Kind trade
}

func newMapLedger() *mapLedger {
	return &mapLedger{bal: map[domain.BalanceKey]int64{}, keys: map[string]string{}}
}

func (m *mapLedger) Post(_ context.Context, actor string, e domain.JournalEntry) (domain.Receipt, error) {
	if e.Kind == domain.EntryTrade && m.fail != nil {
		err := m.fail
		m.fail = nil
		return domain.Receipt{}, err
	}
	k := actor + "|" + e.IdempotencyKey
	if fp, ok := m.keys[k]; ok {
		_, err := e.Replay(fp)
		return domain.Receipt{Replayed: true}, err
	}
	next, err := e.Apply(m.bal)
	if err != nil {
		return domain.Receipt{}, err
	}
	for k, v := range next {
		m.bal[k] = v
	}
	m.keys[k] = e.Fingerprint()
	return domain.Receipt{Seq: int64(len(m.keys))}, nil
}

func (m *mapLedger) Balance(_ context.Context, a domain.AccountID, asset domain.Asset) (int64, error) {
	return m.bal[domain.BalanceKey{Account: a, Asset: asset}], nil
}

func (m *mapLedger) AccountBalances(context.Context, domain.AccountID) (map[domain.Asset]int64, error) {
	return nil, nil
}

var _ ports.Ledger = (*mapLedger)(nil)

func (m *mapLedger) fund(player string, asset domain.Asset, amount int64) {
	m.bal[domain.BalanceKey{Account: domain.PlayerAccount("kaveri", player), Asset: asset}] += amount
	m.bal[domain.BalanceKey{Account: domain.Mint, Asset: asset}] -= amount
}

func (m *mapLedger) get(kind func(string, string) domain.AccountID, player string, asset domain.Asset) int64 {
	return m.bal[domain.BalanceKey{Account: kind("kaveri", player), Asset: asset}]
}

var bg = context.Background()

// sliceLog is an in-test ports.EventLog.
type sliceLog struct {
	recs []ports.MarketRecord
	fail error
}

func (s *sliceLog) Append(_ context.Context, r ports.MarketRecord) error {
	if s.fail != nil {
		return s.fail
	}
	s.recs = append(s.recs, r)
	return nil
}

func limitOrder(player, coid string, side domain.Side, price, qty int64) domain.PlaceOrder {
	return domain.PlaceOrder{Player: player, ClientOrderID: coid, Side: side, Type: domain.Limit, Price: price, Qty: qty}
}

func newTestExchange() (*Exchange, *mapLedger) {
	l := newMapLedger()
	for _, p := range []string{"asha", "ravi"} {
		l.fund(p, domain.Coin, 10_000)
		l.fund(p, domain.Rice, 100)
	}
	x, err := NewExchange("kaveri", l, &sliceLog{}, []domain.Asset{domain.Rice})
	if err != nil {
		panic(err)
	}
	return x, l
}

func mustPlace(t *testing.T, x *Exchange, cmd domain.PlaceOrder) []domain.Event {
	t.Helper()
	evs, err := x.Place(bg, domain.Rice, cmd)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// checkHolds asserts the exchange's per-order reservations add up to the
// ledger's hold balances.
func checkHolds(t *testing.T, x *Exchange, l *mapLedger) {
	t.Helper()
	res := x.Reserved()
	for k, v := range l.bal {
		if k.Account.Kind() == domain.KindHold && res[k] != v {
			t.Fatalf("%s %s: ledger hold %d, reserved %d", k.Account, k.Asset, v, res[k])
		}
	}
	for k, v := range res {
		if l.bal[k] != v {
			t.Fatalf("%s %s: reserved %d, ledger hold %d", k.Account, k.Asset, v, l.bal[k])
		}
	}
}

func TestRestingOrdersReserveFunds(t *testing.T) {
	x, l := newTestExchange()
	mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 120, 10))
	mustPlace(t, x, limitOrder("ravi", "s1", domain.Sell, 130, 4))
	if got := l.get(domain.HoldAccount, "asha", domain.Coin); got != 1200 {
		t.Fatalf("asha coin hold %d", got)
	}
	if got := l.get(domain.HoldAccount, "ravi", domain.Rice); got != 4 {
		t.Fatalf("ravi rice hold %d", got)
	}
	checkHolds(t, x, l)
}

func TestFillSettlesAndRefundsPriceImprovement(t *testing.T) {
	x, l := newTestExchange()
	mustPlace(t, x, limitOrder("ravi", "s1", domain.Sell, 100, 4))
	// asha bids 120 for 6: fills 4 at 100, rests 2 at 120.
	mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 120, 6))
	want := map[string]int64{
		"asha coin":  10_000 - 400 - 240,
		"asha hold":  240,
		"asha rice":  104,
		"ravi coin":  10_400,
		"ravi rice":  96,
		"ravi rhold": 0,
	}
	got := map[string]int64{
		"asha coin":  l.get(domain.PlayerAccount, "asha", domain.Coin),
		"asha hold":  l.get(domain.HoldAccount, "asha", domain.Coin),
		"asha rice":  l.get(domain.PlayerAccount, "asha", domain.Rice),
		"ravi coin":  l.get(domain.PlayerAccount, "ravi", domain.Coin),
		"ravi rice":  l.get(domain.PlayerAccount, "ravi", domain.Rice),
		"ravi rhold": l.get(domain.HoldAccount, "ravi", domain.Rice),
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	checkHolds(t, x, l)
}

func TestCancelReleases(t *testing.T) {
	x, l := newTestExchange()
	evs := mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 120, 10))
	if _, err := x.Cancel(bg, domain.Rice, domain.CancelOrder{Player: "asha", OrderID: evs[0].OrderID}); err != nil {
		t.Fatal(err)
	}
	if l.get(domain.HoldAccount, "asha", domain.Coin) != 0 || l.get(domain.PlayerAccount, "asha", domain.Coin) != 10_000 {
		t.Fatal("cancel did not release")
	}
	checkHolds(t, x, l)
}

func TestMarketBuyReleasesUnspentBudget(t *testing.T) {
	x, l := newTestExchange()
	mustPlace(t, x, limitOrder("ravi", "s1", domain.Sell, 100, 3))
	mustPlace(t, x, domain.PlaceOrder{Player: "asha", ClientOrderID: "m", Side: domain.Buy, Type: domain.Market, Qty: 10, Budget: 1000})
	if got := l.get(domain.PlayerAccount, "asha", domain.Coin); got != 10_000-300 {
		t.Fatalf("asha coin %d", got)
	}
	checkHolds(t, x, l)
}

func TestInsufficientFundsNeverReachesEngine(t *testing.T) {
	x, _ := newTestExchange()
	_, err := x.Place(bg, domain.Rice, limitOrder("asha", "b1", domain.Buy, 2000, 6))
	if !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	if bids, _, _ := x.Depth(domain.Rice, 0); len(bids) != 0 {
		t.Fatal("unfunded order reached the book")
	}
}

func TestReplayedOrderMovesNothing(t *testing.T) {
	x, l := newTestExchange()
	first := mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 120, 10))
	again := mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 120, 10))
	if !again[0].Replayed || again[0].OrderID != first[0].OrderID {
		t.Fatalf("not a replay: %v", again)
	}
	if l.get(domain.HoldAccount, "asha", domain.Coin) != 1200 {
		t.Fatal("replay reserved twice")
	}
	if _, err := x.Place(bg, domain.Rice, limitOrder("asha", "b1", domain.Buy, 121, 10)); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("conflicting resubmit: %v", err)
	}
	// Same cost, different command: the reservation replays, the engine
	// rejects the reuse, and nothing moves.
	evs := mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 240, 5))
	if evs[0].Reason != domain.RejectReuse || l.get(domain.HoldAccount, "asha", domain.Coin) != 1200 {
		t.Fatalf("got %v, hold %d", evs, l.get(domain.HoldAccount, "asha", domain.Coin))
	}
	checkHolds(t, x, l)
}

func TestSettlementFailureHalts(t *testing.T) {
	x, l := newTestExchange()
	mustPlace(t, x, limitOrder("ravi", "s1", domain.Sell, 100, 4))
	l.fail = errors.New("disk on fire")
	if _, err := x.Place(bg, domain.Rice, limitOrder("asha", "b1", domain.Buy, 100, 4)); !errors.Is(err, ErrHalted) {
		t.Fatalf("want ErrHalted, got %v", err)
	}
	if _, err := x.Place(bg, domain.Rice, limitOrder("asha", "b2", domain.Buy, 90, 1)); !errors.Is(err, ErrHalted) {
		t.Fatalf("exchange kept running: %v", err)
	}
}

func TestNewExchangeRejectsCoinMarket(t *testing.T) {
	if _, err := NewExchange("kaveri", newMapLedger(), &sliceLog{}, []domain.Asset{domain.Coin}); err == nil {
		t.Fatal("coin market accepted")
	}
}

func TestUnknownGood(t *testing.T) {
	x, _ := newTestExchange()
	if _, err := x.Place(bg, domain.Salt, limitOrder("asha", "b1", domain.Buy, 1, 1)); !errors.Is(err, ErrUnknownGood) {
		t.Fatal(err)
	}
}

// TestRandomTradingConservesAndBalancesHolds drives random orders and
// cancels from several players and checks after every command that holds
// equal reservations, totals are conserved and nothing goes negative.
func TestRandomTradingConservesAndBalancesHolds(t *testing.T) {
	l := newMapLedger()
	players := []string{"asha", "ravi", "meera", "dev"}
	for _, p := range players {
		l.fund(p, domain.Coin, 50_000)
		l.fund(p, domain.Rice, 300)
	}
	log := &sliceLog{}
	x, err := NewExchange("kaveri", l, log, []domain.Asset{domain.Rice})
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(5, 8))
	var ids []uint64
	trades := 0
	for i := 0; i < 3000; i++ {
		p := players[r.IntN(len(players))]
		var evs []domain.Event
		var err error
		switch n := r.IntN(10); {
		case n < 6:
			cmd := limitOrder(p, fmt.Sprintf("o%d", r.IntN(4000)), domain.Side(1+r.IntN(2)), 90+r.Int64N(21), 1+r.Int64N(8))
			evs, err = x.Place(bg, domain.Rice, cmd)
		case n < 8:
			cmd := domain.PlaceOrder{Player: p, ClientOrderID: fmt.Sprintf("m%d", i), Side: domain.Side(1 + r.IntN(2)), Type: domain.Market, Qty: 1 + r.Int64N(8)}
			if cmd.Side == domain.Buy {
				cmd.Budget = 100 + r.Int64N(800)
			}
			evs, err = x.Place(bg, domain.Rice, cmd)
		default:
			if len(ids) == 0 {
				continue
			}
			evs, err = x.Cancel(bg, domain.Rice, domain.CancelOrder{Player: p, OrderID: ids[r.IntN(len(ids))]})
		}
		if err != nil && !errors.Is(err, domain.ErrInsufficientFunds) && !errors.Is(err, domain.ErrIdempotencyConflict) {
			t.Fatalf("cmd %d: %v", i, err)
		}
		for _, e := range evs {
			if e.Kind == domain.EvAccepted && !e.Replayed {
				ids = append(ids, e.OrderID)
			}
			if e.Kind == domain.EvTrade {
				trades++
			}
		}
		checkHolds(t, x, l)
	}
	sums := map[domain.Asset]int64{}
	for k, v := range l.bal {
		sums[k.Asset] += v
		if v < 0 && !k.Account.MayGoNegative() {
			t.Fatalf("%s %s negative", k.Account, k.Asset)
		}
	}
	if sums[domain.Coin] != 0 || sums[domain.Rice] != 0 {
		t.Fatalf("not conserved: %v", sums)
	}
	if trades < 300 {
		t.Fatalf("only %d trades", trades)
	}
	// The log replays to the same events and the same book.
	rebuilt, err := Replay("kaveri", domain.Rice, log.recs)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rebuilt.Snapshot()) != fmt.Sprint(x.books[domain.Rice].Snapshot()) {
		t.Fatal("replayed book differs from live book")
	}
}

func TestReplayDetectsTampering(t *testing.T) {
	log := &sliceLog{}
	l := newMapLedger()
	l.fund("asha", domain.Coin, 10_000)
	l.fund("ravi", domain.Rice, 10)
	x, _ := NewExchange("kaveri", l, log, []domain.Asset{domain.Rice})
	if _, err := x.Place(bg, domain.Rice, limitOrder("ravi", "s", domain.Sell, 100, 5)); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Place(bg, domain.Rice, limitOrder("asha", "b", domain.Buy, 100, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := Replay("kaveri", domain.Rice, log.recs); err != nil {
		t.Fatal(err)
	}
	log.recs[1].Events[1].Qty = 3
	if _, err := Replay("kaveri", domain.Rice, log.recs); err == nil {
		t.Fatal("tampered log replayed cleanly")
	}
	if _, err := Replay("kaveri", domain.Rice, []ports.MarketRecord{{Good: domain.Rice}}); err == nil {
		t.Fatal("record without command accepted")
	}
}

func TestEventLogFailureHalts(t *testing.T) {
	x, _ := newTestExchange()
	x.log.(*sliceLog).fail = errors.New("log full")
	if _, err := x.Place(bg, domain.Rice, limitOrder("asha", "b", domain.Buy, 100, 1)); !errors.Is(err, ErrHalted) {
		t.Fatalf("want ErrHalted, got %v", err)
	}
}

func TestReplaysAreNotLogged(t *testing.T) {
	x, _ := newTestExchange()
	cmd := limitOrder("asha", "b", domain.Buy, 100, 1)
	mustPlace(t, x, cmd)
	mustPlace(t, x, cmd)
	if n := len(x.log.(*sliceLog).recs); n != 1 {
		t.Fatalf("%d records, want 1", n)
	}
}

func TestReleaseOrphanHolds(t *testing.T) {
	x, l := newTestExchange()
	mustPlace(t, x, limitOrder("asha", "b", domain.Buy, 100, 3))
	mustPlace(t, x, limitOrder("ravi", "s", domain.Sell, 200, 4))
	holds := map[domain.BalanceKey]int64{}
	for k, v := range l.bal {
		if k.Account.Kind() == domain.KindHold && v != 0 {
			holds[k] = v
		}
	}
	if err := x.ReleaseOrphanHolds(bg, holds, "b1"); err == nil {
		t.Fatal("released holds of live orders")
	}
	// A fresh exchange after a restart knows no orders.
	fresh, _ := NewExchange("kaveri", l, &sliceLog{}, []domain.Asset{domain.Rice})
	if err := fresh.ReleaseOrphanHolds(bg, holds, "b1"); err != nil {
		t.Fatal(err)
	}
	if l.get(domain.HoldAccount, "asha", domain.Coin) != 0 || l.get(domain.PlayerAccount, "asha", domain.Coin) != 10_000 ||
		l.get(domain.HoldAccount, "ravi", domain.Rice) != 0 || l.get(domain.PlayerAccount, "ravi", domain.Rice) != 100 {
		t.Fatalf("holds not released: %v", l.bal)
	}
	// Same boot id again is a replay.
	if err := fresh.ReleaseOrphanHolds(bg, holds, "b1"); err != nil {
		t.Fatal(err)
	}
}
