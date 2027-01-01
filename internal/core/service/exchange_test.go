package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// mapLedger is a minimal ports.Ledger over domain.Apply with actor-scoped
// idempotency. Store behaviour is covered by the ledgercontract suite.
type mapLedger struct {
	bal       map[domain.BalanceKey]int64
	keys      map[string]string
	fail      error // returned by the next Post with Kind trade
	retryable int   // the next this many Posts fail with ports.ErrRetryable
}

func newMapLedger() *mapLedger {
	return &mapLedger{bal: map[domain.BalanceKey]int64{}, keys: map[string]string{}}
}

func (m *mapLedger) Post(ctx context.Context, actor string, e domain.JournalEntry) (domain.Receipt, error) {
	if err := ctx.Err(); err != nil {
		return domain.Receipt{}, err
	}
	if m.retryable > 0 {
		m.retryable--
		return domain.Receipt{}, ports.ErrRetryable
	}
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

func (m *mapLedger) AccountBalances(_ context.Context, a domain.AccountID) (map[domain.Asset]int64, error) {
	out := map[domain.Asset]int64{}
	for k, v := range m.bal {
		if k.Account == a && v != 0 {
			out[k.Asset] = v
		}
	}
	return out, nil
}

func (m *mapLedger) Holds(_ context.Context, port string) (map[domain.BalanceKey]int64, error) {
	out := map[domain.BalanceKey]int64{}
	for k, v := range m.bal {
		if v != 0 && k.Account.Kind() == domain.KindHold && k.Account.Port() == port {
			out[k] = v
		}
	}
	return out, nil
}

var _ ports.Ledger = (*mapLedger)(nil)

// counterEpochs is an in-test ports.EpochStore.
type counterEpochs struct {
	next int64
	held map[string]bool
	// aliveChecks, when positive, is how many Alive calls succeed before
	// the lease is reported lost.
	aliveChecks int
}

func (c *counterEpochs) Acquire(_ context.Context, port string) (ports.EpochLease, error) {
	if c.held == nil {
		c.held = map[string]bool{}
	}
	if c.held[port] {
		return ports.EpochLease{}, ports.ErrPortBusy
	}
	c.held[port] = true
	c.next++
	return ports.EpochLease{Epoch: c.next, Release: func() { c.held[port] = false },
		Alive: func(context.Context) error {
			if c.aliveChecks > 0 {
				c.aliveChecks--
				if c.aliveChecks == 0 {
					c.held[port] = false
				}
			}
			if !c.held[port] {
				return ports.ErrLeaseLost
			}
			return nil
		}}, nil
}

func open(t *testing.T, l ports.Ledger, e *counterEpochs) *Exchange {
	t.Helper()
	x, err := Open(bg, "kaveri", l, &sliceLog{}, e, []domain.Asset{domain.Rice})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.Close)
	return x
}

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
	x, err := Open(bg, "kaveri", l, &sliceLog{}, &counterEpochs{}, []domain.Asset{domain.Rice})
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
	evs, err := x.Place(bg, domain.Rice, limitOrder("asha", "b1", domain.Buy, 2000, 6))
	if err != nil || len(evs) != 1 || evs[0].Kind != domain.EvRejected || evs[0].Reason != domain.RejectFunds || evs[0].Seq != 0 {
		t.Fatalf("got %v, %v", evs, err)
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
	// A different command under the same id is the engine's reuse
	// rejection; nothing is reserved for it.
	for _, cmd := range []domain.PlaceOrder{limitOrder("asha", "b1", domain.Buy, 121, 10), limitOrder("asha", "b1", domain.Buy, 240, 5)} {
		evs := mustPlace(t, x, cmd)
		if evs[0].Reason != domain.RejectReuse || l.get(domain.HoldAccount, "asha", domain.Coin) != 1200 {
			t.Fatalf("got %v, hold %d", evs, l.get(domain.HoldAccount, "asha", domain.Coin))
		}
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

func TestOpenRejectsCoinMarket(t *testing.T) {
	if _, err := Open(bg, "kaveri", newMapLedger(), &sliceLog{}, &counterEpochs{}, []domain.Asset{domain.Coin}); err == nil {
		t.Fatal("coin market accepted")
	}
}

func TestInvalidOrderGetsEngineRejectionAndMovesNothing(t *testing.T) {
	x, l := newTestExchange()
	before := fmt.Sprint(l.bal)
	evs := mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 0, 5))
	if len(evs) != 1 || evs[0].Kind != domain.EvRejected || evs[0].Reason != domain.RejectPrice || evs[0].Seq == 0 {
		t.Fatalf("got %v", evs)
	}
	if fmt.Sprint(l.bal) != before {
		t.Fatal("invalid order moved funds")
	}
}

func TestUnexpectedReplayIsAnError(t *testing.T) {
	l := newMapLedger()
	l.fund("asha", domain.Coin, 10_000)
	x := open(t, l, &counterEpochs{})
	// Something already wrote this epoch's reserve key.
	e, _ := domain.Transfer("reserve:RICE:asha:b1", domain.EntryHold, domain.PlayerAccount("kaveri", "asha"),
		domain.HoldAccount("kaveri", "asha"), domain.Coin, 100)
	if _, err := l.Post(bg, "exchange:kaveri:1", e); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Place(bg, domain.Rice, limitOrder("asha", "b1", domain.Buy, 100, 1)); !errors.Is(err, ErrUnexpectedReplay) {
		t.Fatalf("want ErrUnexpectedReplay, got %v", err)
	}
}

func TestSettlementRetriesTransientFailures(t *testing.T) {
	x, l := newTestExchange()
	mustPlace(t, x, limitOrder("ravi", "s1", domain.Sell, 100, 4))
	l.retryable = settleAttempts - 1
	mustPlace(t, x, limitOrder("asha", "b1", domain.Buy, 100, 4))
	if l.get(domain.PlayerAccount, "asha", domain.Rice) != 104 {
		t.Fatal("fill not settled after retries")
	}
	checkHolds(t, x, l)
}

func TestSettlementIgnoresCallerCancellation(t *testing.T) {
	x, l := newTestExchange()
	mustPlace(t, x, limitOrder("ravi", "s1", domain.Sell, 100, 4))
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := x.Place(ctx, domain.Rice, limitOrder("asha", "b1", domain.Buy, 100, 4)); err != nil {
		t.Fatal(err)
	}
	checkHolds(t, x, l)
}

func TestOnePortOneExchange(t *testing.T) {
	l := newMapLedger()
	epochs := &counterEpochs{}
	x := open(t, l, epochs)
	if _, err := Open(bg, "kaveri", l, &sliceLog{}, epochs, []domain.Asset{domain.Rice}); !errors.Is(err, ports.ErrPortBusy) {
		t.Fatalf("want ErrPortBusy, got %v", err)
	}
	x.Close()
	y := open(t, l, epochs)
	if y.Epoch() <= x.Epoch() {
		t.Fatalf("epoch %d after %d", y.Epoch(), x.Epoch())
	}
}

func TestOpenReleasesAllHolds(t *testing.T) {
	l := newMapLedger()
	l.fund("asha", domain.Coin, 10_000)
	l.fund("ravi", domain.Rice, 50)
	epochs := &counterEpochs{}
	x := open(t, l, epochs)
	mustPlace(t, x, limitOrder("asha", "b", domain.Buy, 100, 3))
	mustPlace(t, x, limitOrder("ravi", "s", domain.Sell, 200, 4))
	x.Close()
	open(t, l, epochs)
	if h, _ := l.Holds(bg, "kaveri"); len(h) != 0 {
		t.Fatalf("holds left: %v", h)
	}
	if l.get(domain.PlayerAccount, "asha", domain.Coin) != 10_000 || l.get(domain.PlayerAccount, "ravi", domain.Rice) != 50 {
		t.Fatal("holds not returned to owners")
	}
}

func TestUnknownGood(t *testing.T) {
	x, _ := newTestExchange()
	if _, err := x.Place(bg, domain.Salt, limitOrder("asha", "b1", domain.Buy, 1, 1)); !errors.Is(err, ErrUnknownGood) {
		t.Fatal(err)
	}
}

func TestLogReplaysWithinEpoch(t *testing.T) {
	log := &sliceLog{}
	l := newMapLedger()
	l.fund("asha", domain.Coin, 10_000)
	l.fund("ravi", domain.Rice, 10)
	x, err := Open(bg, "kaveri", l, log, &counterEpochs{}, []domain.Asset{domain.Rice})
	if err != nil {
		t.Fatal(err)
	}
	mustPlace(t, x, limitOrder("ravi", "s", domain.Sell, 100, 5))
	mustPlace(t, x, limitOrder("asha", "b", domain.Buy, 100, 2))
	mustPlace(t, x, limitOrder("asha", "b", domain.Buy, 100, 2)) // replay: not logged
	mustPlace(t, x, limitOrder("asha", "bad", domain.Buy, 0, 2)) // engine rejection: logged
	if _, err := x.Cancel(bg, domain.Rice, domain.CancelOrder{Player: "ravi", OrderID: 1}); err != nil {
		t.Fatal(err)
	}
	if len(log.recs) != 4 || log.recs[0].Epoch != x.Epoch() || log.recs[0].Port != "kaveri" {
		t.Fatalf("records %+v", log.recs)
	}
	rebuilt, err := Replay("kaveri", x.Epoch(), domain.Rice, log.recs)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rebuilt.Snapshot()) != fmt.Sprint(x.Book(domain.Rice).Snapshot()) {
		t.Fatal("rebuilt book differs")
	}
	if _, err := Replay("kaveri", x.Epoch()+1, domain.Rice, log.recs); err == nil {
		t.Fatal("records replayed under another epoch")
	}
	short := append([]ports.MarketRecord(nil), log.recs...)
	short[1].Events = short[1].Events[:len(short[1].Events)-1]
	if _, err := Replay("kaveri", x.Epoch(), domain.Rice, short); err == nil {
		t.Fatal("record missing its last event replayed cleanly")
	}
	long := append([]ports.MarketRecord(nil), log.recs...)
	long[1].Events = append(append([]domain.Event(nil), long[1].Events...), domain.Event{Seq: 99, Kind: domain.EvRested})
	if _, err := Replay("kaveri", x.Epoch(), domain.Rice, long); err == nil {
		t.Fatal("record with an extra event replayed cleanly")
	}
	log.recs[1].Events[1].Qty = 3
	if _, err := Replay("kaveri", x.Epoch(), domain.Rice, log.recs); err == nil {
		t.Fatal("tampered log replayed cleanly")
	}
	bad := []ports.MarketRecord{{Port: "kaveri", Epoch: x.Epoch(), Good: domain.Rice}}
	if _, err := Replay("kaveri", x.Epoch(), domain.Rice, bad); err == nil {
		t.Fatal("record without command accepted")
	}
}

func TestEventLogFailureHalts(t *testing.T) {
	l := newMapLedger()
	l.fund("asha", domain.Coin, 10_000)
	log := &sliceLog{fail: errors.New("log full")}
	x, err := Open(bg, "kaveri", l, log, &counterEpochs{}, []domain.Asset{domain.Rice})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Place(bg, domain.Rice, limitOrder("asha", "b", domain.Buy, 100, 1)); !errors.Is(err, ErrHalted) {
		t.Fatalf("want ErrHalted, got %v", err)
	}
}

// TestLeaseLostAfterEngineStopsSettlement loses the lease between the
// command's first check and settlement: the engine matched, but nothing may
// settle and the exchange halts.
func TestLeaseLostAfterEngineStopsSettlement(t *testing.T) {
	l := newMapLedger()
	l.fund("asha", domain.Coin, 10_000)
	l.fund("ravi", domain.Rice, 10)
	epochs := &counterEpochs{}
	x := open(t, l, epochs)
	mustPlace(t, x, limitOrder("ravi", "s", domain.Sell, 100, 2))
	epochs.aliveChecks = 2 // the check before the engine passes, the one after fails
	evs, err := x.Place(bg, domain.Rice, limitOrder("asha", "b", domain.Buy, 100, 2))
	if !errors.Is(err, ports.ErrLeaseLost) || !errors.Is(err, ErrHalted) {
		t.Fatalf("want lease lost, got %v", err)
	}
	if len(evs) == 0 {
		t.Fatal("engine events not returned with the error")
	}
	if l.get(domain.PlayerAccount, "asha", domain.Rice) != 0 || l.get(domain.PlayerAccount, "ravi", domain.Coin) != 0 {
		t.Fatal("trade settled after the lease was lost")
	}
}

func TestAliveAndRemaining(t *testing.T) {
	x, _ := newTestExchange()
	if err := x.Alive(bg); err != nil {
		t.Fatal(err)
	}
	evs := mustPlace(t, x, limitOrder("ravi", "s", domain.Sell, 100, 5))
	mustPlace(t, x, limitOrder("asha", "b", domain.Buy, 100, 2))
	if r := x.Remaining(domain.Rice, evs[0].OrderID); r != 3 {
		t.Fatalf("remaining %d", r)
	}
	if x.Remaining(domain.Rice, 999) != 0 || x.Remaining(domain.Salt, 1) != 0 {
		t.Fatal("unknown order has a remainder")
	}
	x.Close()
	if err := x.Alive(bg); !errors.Is(err, ports.ErrLeaseLost) {
		t.Fatalf("closed exchange alive: %v", err)
	}
}
