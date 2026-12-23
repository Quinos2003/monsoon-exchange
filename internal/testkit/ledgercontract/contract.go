// Package ledgercontract is a behavioural test suite every ports.LedgerStore
// implementation must pass when driven through the ledger service. The
// concurrency cases are written so that a store with real transactions
// (Postgres) only passes if it locks, scopes keys and commits atomically.
package ledgercontract

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Harness is one fresh, empty store plus test hooks. All hooks are required.
type Harness struct {
	Store ports.LedgerStore
	// Corrupt overwrites a stored balance behind the journal's back.
	Corrupt func(domain.BalanceKey, int64)
	// FailNextAppend makes the next AppendEntry write its journal row and
	// key, then fail with the given error before updating balances.
	FailNextAppend func(error)
	// JournalLen counts committed journal entries.
	JournalLen func() int
}

const actor = "test"

var (
	ctx      = context.Background()
	asha     = domain.PlayerAccount("kaveri", "asha")
	ravi     = domain.PlayerAccount("kaveri", "ravi")
	ashaHold = domain.HoldAccount("kaveri", "asha")
)

// Run executes the suite. newHarness must return an empty store each call.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	cases := []struct {
		name string
		fn   func(*testing.T, Harness)
	}{
		{"MintAndFill", mintAndFill},
		{"OverdraftRejectedAtomically", overdraft},
		{"IdempotentReplay", replay},
		{"KeyReuseConflict", conflict},
		{"KeysScopedByActor", actorScoping},
		{"FaultLeavesNoTrace", faultAtomicity},
		{"RandomAgainstModel", randomModel},
		{"ConcurrentFills", concurrentFills},
		{"ConcurrentSameKeyDifferentBodies", sameKeyRace},
		{"ConcurrentOverdraft", concurrentOverdraft},
		{"OppositeOrderLocks", oppositeOrderLocks},
		{"ConcurrentFirstPostings", firstPostings},
		{"ReconcileWhileWriting", reconcileWhileWriting},
		{"ReconcileDetectsDrift", drift},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			if h.Store == nil || h.Corrupt == nil || h.FailNextAppend == nil || h.JournalLen == nil {
				t.Fatal("harness must provide Store, Corrupt, FailNextAppend and JournalLen")
			}
			c.fn(t, h)
		})
	}
}

// mustTransfer wraps domain.Transfer for fixed, positive test amounts.
func mustTransfer(key, kind string, from, to domain.AccountID, asset domain.Asset, amount int64) domain.JournalEntry {
	e, err := domain.Transfer(key, kind, from, to, asset, amount)
	if err != nil {
		panic(err)
	}
	return e
}

func mint(key string, to domain.AccountID, asset domain.Asset, amount int64) domain.JournalEntry {
	return mustTransfer(key, domain.EntryMint, domain.Mint, to, asset, amount)
}

// fill builds a trade where buyer pays coin to seller for qty rice at kaveri,
// both paying from spendable balances.
func fill(key string, buyer, seller domain.AccountID, qty, coin int64) domain.JournalEntry {
	e, err := domain.Fill{Port: "kaveri", Buyer: buyer.Owner(), Seller: seller.Owner(),
		Good: domain.Rice, Qty: qty, Coin: coin}.Entry(key)
	if err != nil {
		panic(err)
	}
	return e
}

func mustPost(t *testing.T, l *service.Ledger, e domain.JournalEntry) domain.Receipt {
	t.Helper()
	r, err := l.Post(ctx, actor, e)
	if err != nil {
		t.Fatalf("post %s: %v", e.IdempotencyKey, err)
	}
	return r
}

func balance(t *testing.T, l *service.Ledger, a domain.AccountID, asset domain.Asset) int64 {
	t.Helper()
	got, err := l.Balance(ctx, a, asset)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func wantBalance(t *testing.T, l *service.Ledger, a domain.AccountID, asset domain.Asset, want int64) {
	t.Helper()
	if got := balance(t, l, a, asset); got != want {
		t.Fatalf("%s %s = %d, want %d", a, asset, got, want)
	}
}

func reconcile(t *testing.T, l *service.Ledger) {
	t.Helper()
	if err := l.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

func mintAndFill(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	r1 := mustPost(t, l, mint("m1", asha, domain.Coin, 1000))
	mustPost(t, l, mint("m2", ravi, domain.Rice, 5))
	r2 := mustPost(t, l, fill("t1", asha, ravi, 2, 300))
	if r2.Seq <= r1.Seq {
		t.Fatalf("sequence not increasing: %d then %d", r1.Seq, r2.Seq)
	}
	wantBalance(t, l, asha, domain.Coin, 700)
	wantBalance(t, l, ravi, domain.Coin, 300)
	wantBalance(t, l, ravi, domain.Rice, 3)
	wantBalance(t, l, domain.Mint, domain.Coin, -1000)
	bals, err := l.AccountBalances(ctx, asha)
	if err != nil || len(bals) != 2 || bals[domain.Coin] != 700 || bals[domain.Rice] != 2 {
		t.Fatalf("AccountBalances = %v, %v", bals, err)
	}
	reconcile(t, l)
}

func overdraft(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	mustPost(t, l, mint("m1", asha, domain.Coin, 100))
	mustPost(t, l, mint("m0", ravi, domain.Rice, 4))
	// asha buys 4 rice for 110 but holds 100: the coin leg overdraws, so the
	// rice leg must not apply either.
	e := fill("split", asha, ravi, 4, 110)
	if _, err := l.Post(ctx, actor, e); !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	wantBalance(t, l, asha, domain.Coin, 100)
	wantBalance(t, l, ravi, domain.Rice, 4)
	wantBalance(t, l, asha, domain.Rice, 0)
	// A rejected key is not consumed.
	mustPost(t, l, mint("m2", asha, domain.Coin, 10))
	if r := mustPost(t, l, e); r.Replayed {
		t.Fatal("rejected entry was recorded")
	}
	wantBalance(t, l, asha, domain.Coin, 0)
}

func replay(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	e := mint("m1", asha, domain.Rice, 40)
	first := mustPost(t, l, e)
	e.Postings = []domain.Posting{e.Postings[1], e.Postings[0]} // same payload, other order
	again := mustPost(t, l, e)
	if !again.Replayed || again.Seq != first.Seq || first.Replayed {
		t.Fatalf("first %+v, again %+v", first, again)
	}
	wantBalance(t, l, asha, domain.Rice, 40)
}

func conflict(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	mustPost(t, l, mint("m1", asha, domain.Rice, 40))
	_, err := l.Post(ctx, actor, mint("m1", asha, domain.Rice, 41))
	if !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("want ErrIdempotencyConflict, got %v", err)
	}
	wantBalance(t, l, asha, domain.Rice, 40)
}

func actorScoping(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	e := mint("m1", asha, domain.Rice, 40)
	a, err := l.Post(ctx, "actor-a", e)
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.Post(ctx, "actor-b", e)
	if err != nil {
		t.Fatal(err)
	}
	if b.Replayed || b.Seq == a.Seq {
		t.Fatalf("actor-b got actor-a's receipt: %+v vs %+v", b, a)
	}
	wantBalance(t, l, asha, domain.Rice, 80)
	if _, err := l.Post(ctx, "", e); !errors.Is(err, service.ErrInvalidActor) {
		t.Fatalf("empty actor: %v", err)
	}
}

func faultAtomicity(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	mustPost(t, l, mint("m1", asha, domain.Coin, 100))
	before := h.JournalLen()
	boom := errors.New("injected crash")
	h.FailNextAppend(boom)
	e := mustTransfer("h1", domain.EntryHold, asha, ashaHold, domain.Coin, 30)
	if _, err := l.Post(ctx, actor, e); !errors.Is(err, boom) {
		t.Fatalf("want injected error, got %v", err)
	}
	if got := h.JournalLen(); got != before {
		t.Fatalf("journal grew from %d to %d", before, got)
	}
	wantBalance(t, l, asha, domain.Coin, 100)
	wantBalance(t, l, ashaHold, domain.Coin, 0)
	if r := mustPost(t, l, e); r.Replayed {
		t.Fatal("failed entry's key was consumed")
	}
	wantBalance(t, l, ashaHold, domain.Coin, 30)
	reconcile(t, l)
}

// kindFor picks the entry kind that fits a from/to pair, or "trade" when
// none does (the store must then reject the entry exactly as the model does).
func kindFor(from, to domain.AccountID) string {
	switch {
	case from.Kind() == domain.KindSystem:
		return domain.EntryMint
	case from.Kind() == domain.KindPlayer && to.Kind() == domain.KindHold:
		return domain.EntryHold
	case from.Kind() == domain.KindHold && to.Kind() == domain.KindPlayer && from.Owner() == to.Owner():
		return domain.EntryRelease
	}
	return domain.EntryTrade
}

// randomModel posts random entries, some reusing keys, and compares the
// store against a model built from domain.Apply.
func randomModel(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	r := rand.New(rand.NewPCG(7, 11))
	accounts := []domain.AccountID{domain.Mint, asha, ravi, ashaHold}
	assets := []domain.Asset{domain.Coin, domain.Rice}
	model := map[domain.BalanceKey]int64{}
	sent := map[string]domain.JournalEntry{}
	applied := map[string]int{}
	for i := 0; i < 400; i++ {
		key := fmt.Sprintf("k%d", r.IntN(300))
		from, to := accounts[r.IntN(len(accounts))], accounts[r.IntN(len(accounts))]
		if from == to {
			continue
		}
		var e domain.JournalEntry
		if from.Kind() == domain.KindPlayer && to.Kind() == domain.KindPlayer && r.IntN(2) == 0 {
			e = fill(key, from, to, r.Int64N(5)+1, r.Int64N(500)+1)
		} else {
			e = mustTransfer(key, kindFor(from, to), from, to, assets[r.IntN(2)], r.Int64N(500)+1)
		}
		_, err := l.Post(ctx, actor, e)
		prev, seen := sent[key]
		switch vErr := e.Validate(); {
		case vErr != nil:
			// Invalid entries are rejected before the key is looked up.
			if fmt.Sprint(err) != fmt.Sprint(vErr) {
				t.Fatalf("%s: store err %v, validate err %v", key, err, vErr)
			}
		case seen && prev.Fingerprint() == e.Fingerprint():
			if err != nil {
				t.Fatalf("replay of %s failed: %v", key, err)
			}
		case seen:
			if !errors.Is(err, domain.ErrIdempotencyConflict) {
				t.Fatalf("reuse of %s: want conflict, got %v", key, err)
			}
		default:
			next, applyErr := e.Apply(model)
			if fmt.Sprint(err) != fmt.Sprint(applyErr) {
				t.Fatalf("%s: store err %v, model err %v", key, err, applyErr)
			}
			if err == nil {
				for k, v := range next {
					model[k] = v
				}
				sent[key] = e
				applied[e.Kind]++
			}
		}
	}
	for _, kind := range []string{domain.EntryMint, domain.EntryTrade, domain.EntryHold, domain.EntryRelease} {
		if applied[kind] < 3 {
			t.Fatalf("generator applied only %v", applied)
		}
	}
	for k, want := range model {
		wantBalance(t, l, k.Account, k.Asset, want)
	}
	reconcile(t, l)
}

// okOrFunds fails the test (from any goroutine) unless err is nil or
// ErrInsufficientFunds.
func okOrFunds(t *testing.T, err error) {
	if err != nil && !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Errorf("unexpected error: %v", err)
	}
}

func players(n int) []domain.AccountID {
	out := make([]domain.AccountID, n)
	for i := range out {
		out[i] = domain.PlayerAccount("kaveri", fmt.Sprintf("p%d", i))
	}
	return out
}

func conserved(t *testing.T, l *service.Ledger, accts []domain.AccountID, want map[domain.Asset]int64) {
	t.Helper()
	for _, asset := range []domain.Asset{domain.Coin, domain.Rice} {
		var total int64
		for _, a := range accts {
			b := balance(t, l, a, asset)
			if b < 0 {
				t.Fatalf("%s %s negative: %d", a, asset, b)
			}
			total += b
		}
		if total != want[asset] {
			t.Fatalf("%s: total %d, want %d", asset, total, want[asset])
		}
	}
}

// concurrentFills hammers the store with fills from many goroutines, with
// colliding keys that are honest retries.
func concurrentFills(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	ps := players(4)
	for i, p := range ps {
		mustPost(t, l, mint(fmt.Sprintf("seed%d", i), p, domain.Coin, 1000))
		mustPost(t, l, mint(fmt.Sprintf("seedr%d", i), p, domain.Rice, 50))
	}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 99))
			for i := 0; i < 60; i++ {
				k := r.IntN(120)
				_, err := l.Post(ctx, actor, fill(fmt.Sprintf("c%d", k), ps[k%4], ps[(k+1)%4], int64(k%3+1), int64(k%7+1)))
				okOrFunds(t, err)
			}
		})
	}
	wg.Wait()
	conserved(t, l, ps, map[domain.Asset]int64{domain.Coin: 4000, domain.Rice: 200})
	reconcile(t, l)
}

// sameKeyRace posts one key with different bodies from many goroutines:
// exactly one wins and every other gets a conflict.
func sameKeyRace(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	const n = 16
	var wins atomic.Int32
	var winner atomic.Int64
	var wg sync.WaitGroup
	for i := 1; i <= n; i++ {
		wg.Go(func() {
			_, err := l.Post(ctx, actor, mint("race", asha, domain.Coin, int64(i)))
			switch {
			case err == nil:
				wins.Add(1)
				winner.Store(int64(i))
			case !errors.Is(err, domain.ErrIdempotencyConflict):
				t.Errorf("body %d: want conflict, got %v", i, err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d winners, want 1", wins.Load())
	}
	wantBalance(t, l, asha, domain.Coin, winner.Load())
	reconcile(t, l)
}

// concurrentOverdraft races many debits of one small balance.
func concurrentOverdraft(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	mustPost(t, l, mint("seed", asha, domain.Coin, 10))
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Go(func() {
			_, err := l.Post(ctx, actor, mustTransfer(fmt.Sprintf("h%d", i), domain.EntryHold, asha, ashaHold, domain.Coin, 3))
			okOrFunds(t, err)
			if err == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 3 {
		t.Fatalf("%d debits accepted, want 3", ok.Load())
	}
	wantBalance(t, l, asha, domain.Coin, 1)
	wantBalance(t, l, ashaHold, domain.Coin, 9)
	reconcile(t, l)
}

// oppositeOrderLocks runs fills in both directions between two players
// alongside holds, releases and mints, so balances are locked in every
// combination. A store that locks in posting order instead of key order
// deadlocks or aborts here.
func oppositeOrderLocks(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	a, b := players(2)[0], players(2)[1]
	aHold := domain.HoldAccount("kaveri", a.Owner())
	for i, p := range []domain.AccountID{a, b} {
		mustPost(t, l, mint(fmt.Sprintf("sc%d", i), p, domain.Coin, 10_000))
		mustPost(t, l, mint(fmt.Sprintf("sr%d", i), p, domain.Rice, 1_000))
	}
	var minted atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Go(func() {
			for i := 0; i < 40; i++ {
				key := fmt.Sprintf("w%d-%d", w, i)
				var e domain.JournalEntry
				switch (w + i) % 5 {
				case 0:
					e = fill(key, a, b, 1, 7)
				case 1:
					e = fill(key, b, a, 1, 7)
				case 2:
					e = mustTransfer(key, domain.EntryHold, a, aHold, domain.Coin, 5)
				case 3:
					e = mustTransfer(key, domain.EntryRelease, aHold, a, domain.Coin, 5)
				case 4:
					e = mint(key, b, domain.Coin, 1)
				}
				_, err := l.Post(ctx, actor, e)
				okOrFunds(t, err)
				if err == nil && e.Kind == domain.EntryMint {
					minted.Add(1)
				}
			}
		})
	}
	wg.Wait()
	conserved(t, l, []domain.AccountID{a, b, aHold},
		map[domain.Asset]int64{domain.Coin: 20_000 + minted.Load(), domain.Rice: 2_000})
	reconcile(t, l)
}

// firstPostings races first-time credits to accounts that have never been
// seen, so stores must lock rows that do not exist yet.
func firstPostings(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	for round := 0; round < 20; round++ {
		acct := domain.PlayerAccount("kaveri", fmt.Sprintf("new%d", round))
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Go(func() {
				if _, err := l.Post(ctx, actor, mint(fmt.Sprintf("n%d-%d", round, i), acct, domain.Coin, 5)); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		wg.Wait()
		wantBalance(t, l, acct, domain.Coin, 20)
	}
	reconcile(t, l)
}

// reconcileWhileWriting checks Reconcile sees a consistent snapshot while a
// writer keeps posting.
func reconcileWhileWriting(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := l.Post(ctx, actor, mint(fmt.Sprintf("w%d", i), asha, domain.Coin, 1)); err != nil {
				t.Errorf("writer: %v", err)
				return
			}
		}
	})
	for i := 0; i < 500; i++ {
		if err := l.Reconcile(ctx); err != nil {
			t.Errorf("reconcile %d: %v", i, err)
			break
		}
	}
	close(stop)
	wg.Wait()
}

func drift(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	mustPost(t, l, mint("m1", asha, domain.Coin, 100))
	h.Corrupt(domain.BalanceKey{Account: asha, Asset: domain.Coin}, 150)
	if err := l.Reconcile(ctx); !errors.Is(err, service.ErrReconciliation) {
		t.Fatalf("want ErrReconciliation, got %v", err)
	}
}
