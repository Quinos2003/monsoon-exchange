// Package exchangecontract runs exchange scenarios on the real ledger
// service over any ledger and epoch store, so the exchange's settlement and
// restart behaviour is proven against each storage adapter.
package exchangecontract

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// sliceLog keeps records for replay checks.
type sliceLog struct{ recs []ports.MarketRecord }

func (s *sliceLog) Append(_ context.Context, r ports.MarketRecord) error {
	s.recs = append(s.recs, r)
	return nil
}

// Harness is a fresh, empty ledger store and an epoch store.
type Harness struct {
	Store  ports.LedgerStore
	Epochs ports.EpochStore
	// RevokeLease ends port's live lease behind its holder's back, as a
	// crashed lease backend would. Required.
	RevokeLease func(port string)
}

const port = "kaveri"

var ctx = context.Background()

// Run executes the scenarios. newHarness must return empty stores.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	t.Run("RestartDoesNotReplayOldKeys", func(t *testing.T) { restart(t, newHarness(t)) })
	t.Run("RandomTrading", func(t *testing.T) { randomTrading(t, newHarness(t)) })
	t.Run("CrashAtEveryPostRecovers", func(t *testing.T) { crashRecovery(t, newHarness) })
	t.Run("OnePortOneExchange", func(t *testing.T) { portBusy(t, newHarness(t)) })
	t.Run("LeaseLossHalts", func(t *testing.T) { leaseLoss(t, newHarness(t)) })
}

func fund(t *testing.T, l ports.Ledger, player string, asset domain.Asset, amount int64) {
	t.Helper()
	e, err := domain.Transfer(fmt.Sprintf("fund:%s:%s", player, asset), domain.EntryMint, domain.Mint,
		domain.PlayerAccount(port, player), asset, amount)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Post(ctx, "test", e); err != nil {
		t.Fatal(err)
	}
}

func bal(t *testing.T, l ports.Ledger, account domain.AccountID, asset domain.Asset) int64 {
	t.Helper()
	v, err := l.Balance(ctx, account, asset)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func open(t *testing.T, l ports.Ledger, epochs ports.EpochStore) *service.Exchange {
	t.Helper()
	x, err := service.Open(ctx, port, l, &sliceLog{}, epochs, []domain.Asset{domain.Rice})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.Close)
	return x
}

func limit(player, coid string, side domain.Side, price, qty int64) domain.PlaceOrder {
	return domain.PlaceOrder{Player: player, ClientOrderID: coid, Side: side, Type: domain.Limit, Price: price, Qty: qty}
}

func place(t *testing.T, x *service.Exchange, cmd domain.PlaceOrder) []domain.Event {
	t.Helper()
	evs, err := x.Place(ctx, domain.Rice, cmd)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// restart is the regression for engine-sequenced keys colliding across a
// restart: the same trade in a second epoch must settle again.
func restart(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	fund(t, l, "asha", domain.Rice, 10)
	fund(t, l, "ravi", domain.Coin, 1000)
	for round := 1; round <= 2; round++ {
		x := open(t, l, h.Epochs)
		place(t, x, limit("asha", "s", domain.Sell, 100, 2))
		place(t, x, limit("ravi", "b", domain.Buy, 100, 2))
		x.Close()
		if got := bal(t, l, domain.PlayerAccount(port, "ravi"), domain.Rice); got != int64(2*round) {
			t.Fatalf("round %d: ravi has %d rice", round, got)
		}
		if got := bal(t, l, domain.PlayerAccount(port, "asha"), domain.Coin); got != int64(200*round) {
			t.Fatalf("round %d: asha has %d coin", round, got)
		}
	}
	holdsZero(t, l)
	if err := l.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

func holdsZero(t *testing.T, l *service.Ledger) {
	t.Helper()
	h, err := l.Holds(ctx, port)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != 0 {
		t.Fatalf("holds left: %v", h)
	}
}

// checkHolds asserts per-order reservations equal the ledger's holds.
func checkHolds(t *testing.T, x *service.Exchange, l *service.Ledger) {
	t.Helper()
	h, err := l.Holds(ctx, port)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(h) != fmt.Sprint(x.Reserved()) {
		t.Fatalf("ledger holds %v, reserved %v", h, x.Reserved())
	}
}

var traders = []string{"asha", "ravi", "meera", "dev"}

func randomTrading(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	for _, p := range traders {
		fund(t, l, p, domain.Coin, 50_000)
		fund(t, l, p, domain.Rice, 300)
	}
	log := &sliceLog{}
	x, err := service.Open(ctx, port, l, log, h.Epochs, []domain.Asset{domain.Rice})
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(5, 8))
	var ids []uint64
	trades := 0
	for i := 0; i < 600; i++ {
		p := traders[r.IntN(len(traders))]
		var evs []domain.Event
		var err error
		switch n := r.IntN(10); {
		case n < 6:
			evs, err = x.Place(ctx, domain.Rice, limit(p, fmt.Sprintf("o%d", r.IntN(800)), domain.Side(1+r.IntN(2)), 90+r.Int64N(21), 1+r.Int64N(8)))
		case n < 8:
			cmd := domain.PlaceOrder{Player: p, ClientOrderID: fmt.Sprintf("m%d", i), Side: domain.Side(1 + r.IntN(2)), Type: domain.Market, Qty: 1 + r.Int64N(8)}
			if cmd.Side == domain.Buy {
				cmd.Budget = 100 + r.Int64N(800)
			}
			evs, err = x.Place(ctx, domain.Rice, cmd)
		default:
			if len(ids) == 0 {
				continue
			}
			evs, err = x.Cancel(ctx, domain.Rice, domain.CancelOrder{Player: p, OrderID: ids[r.IntN(len(ids))]})
		}
		if err != nil {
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
	if trades < 60 {
		t.Fatalf("only %d trades", trades)
	}
	if err := l.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := service.Replay(port, x.Epoch(), domain.Rice, log.recs)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rebuilt.Snapshot()) != fmt.Sprint(x.Book(domain.Rice).Snapshot()) {
		t.Fatal("replayed book differs from live book")
	}
	x.Close()
	open(t, l, h.Epochs)
	holdsZero(t, l)
	conserved(t, l, map[domain.Asset]int64{domain.Coin: 200_000, domain.Rice: 1_200})
}

func conserved(t *testing.T, l *service.Ledger, want map[domain.Asset]int64) {
	t.Helper()
	for asset, total := range want {
		var sum int64
		for _, p := range traders {
			v := bal(t, l, domain.PlayerAccount(port, p), asset)
			if v < 0 {
				t.Fatalf("%s %s negative", p, asset)
			}
			sum += v
		}
		if sum != total {
			t.Fatalf("%s: %d, want %d", asset, sum, total)
		}
	}
	if err := l.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

// failingLedger fails the nth Post (1-based) and every one after it, as a
// crashed process would.
type failingLedger struct {
	ports.Ledger
	n, calls int
}

var errCrash = errors.New("injected crash")

func (f *failingLedger) Post(c context.Context, actor string, e domain.JournalEntry) (domain.Receipt, error) {
	f.calls++
	if f.n > 0 && f.calls >= f.n {
		return domain.Receipt{}, errCrash
	}
	return f.Ledger.Post(c, actor, e)
}

// scenario places a few crossing orders and a cancel, stopping at the
// first error.
func scenario(x *service.Exchange) {
	cmds := []func() ([]domain.Event, error){
		func() ([]domain.Event, error) {
			return x.Place(ctx, domain.Rice, limit("asha", "s1", domain.Sell, 100, 5))
		},
		func() ([]domain.Event, error) {
			return x.Place(ctx, domain.Rice, limit("ravi", "s2", domain.Sell, 101, 5))
		},
		func() ([]domain.Event, error) {
			return x.Place(ctx, domain.Rice, limit("meera", "b1", domain.Buy, 105, 7))
		},
		func() ([]domain.Event, error) {
			return x.Place(ctx, domain.Rice, limit("dev", "b2", domain.Buy, 99, 4))
		},
		func() ([]domain.Event, error) {
			return x.Cancel(ctx, domain.Rice, domain.CancelOrder{Player: "ravi", OrderID: 2})
		},
	}
	for _, c := range cmds {
		if _, err := c(); err != nil {
			return
		}
	}
}

// crashRecovery fails the ledger at every post of the scenario in turn,
// then reopens the port and checks the books are whole.
func crashRecovery(t *testing.T, newHarness func(t *testing.T) Harness) {
	clean := newHarness(t)
	counter := &failingLedger{Ledger: service.NewLedger(clean.Store)}
	for _, p := range traders {
		fund(t, counter, p, domain.Coin, 10_000)
		fund(t, counter, p, domain.Rice, 50)
	}
	setup := counter.calls
	x, err := service.Open(ctx, port, counter, &sliceLog{}, clean.Epochs, []domain.Asset{domain.Rice})
	if err != nil {
		t.Fatal(err)
	}
	scenario(x)
	x.Close()
	total := counter.calls - setup
	if total < 8 {
		t.Fatalf("scenario made only %d posts", total)
	}
	for n := 1; n <= total; n++ {
		h := newHarness(t)
		l := service.NewLedger(h.Store)
		for _, p := range traders {
			fund(t, l, p, domain.Coin, 10_000)
			fund(t, l, p, domain.Rice, 50)
		}
		failing := &failingLedger{Ledger: l, n: n}
		x, err := service.Open(ctx, port, failing, &sliceLog{}, h.Epochs, []domain.Asset{domain.Rice})
		if err != nil {
			t.Fatalf("n=%d: open: %v", n, err)
		}
		scenario(x)
		x.Close()
		open(t, l, h.Epochs)
		holdsZero(t, l)
		conserved(t, l, map[domain.Asset]int64{domain.Coin: 40_000, domain.Rice: 200})
	}
}

func portBusy(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	x := open(t, l, h.Epochs)
	if _, err := service.Open(ctx, port, l, &sliceLog{}, h.Epochs, []domain.Asset{domain.Rice}); !errors.Is(err, ports.ErrPortBusy) {
		t.Fatalf("want ErrPortBusy, got %v", err)
	}
	x.Close()
	y := open(t, l, h.Epochs)
	if y.Epoch() <= x.Epoch() {
		t.Fatalf("epoch %d after %d", y.Epoch(), x.Epoch())
	}
}

// leaseLoss revokes a live lease: a second exchange can then open the port,
// so the first must refuse every further command without touching its
// books or the ledger.
func leaseLoss(t *testing.T, h Harness) {
	if h.RevokeLease == nil {
		t.Fatal("harness must provide RevokeLease")
	}
	l := service.NewLedger(h.Store)
	fund(t, l, "asha", domain.Rice, 10)
	fund(t, l, "ravi", domain.Coin, 1000)
	x := open(t, l, h.Epochs)
	place(t, x, limit("asha", "s", domain.Sell, 100, 2))
	h.RevokeLease(port)
	evs, err := x.Place(ctx, domain.Rice, limit("ravi", "b", domain.Buy, 100, 2))
	if !errors.Is(err, ports.ErrLeaseLost) || !errors.Is(err, service.ErrHalted) || len(evs) != 0 {
		t.Fatalf("want lease-lost halt and no events, got %v, %v", evs, err)
	}
	if _, err := x.Cancel(ctx, domain.Rice, domain.CancelOrder{Player: "asha", OrderID: 1}); !errors.Is(err, service.ErrHalted) {
		t.Fatalf("cancel after lease loss: %v", err)
	}
	if got := bal(t, l, domain.PlayerAccount(port, "ravi"), domain.Coin); got != 1000 {
		t.Fatalf("ravi coin moved: %d", got)
	}
	y := open(t, l, h.Epochs) // the port is free again; its holds come back
	if y.Epoch() <= x.Epoch() {
		t.Fatalf("epoch %d after %d", y.Epoch(), x.Epoch())
	}
	holdsZero(t, l)
}
