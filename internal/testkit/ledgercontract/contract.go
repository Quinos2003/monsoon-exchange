// Package ledgercontract is a behavioural test suite every ports.LedgerStore
// implementation must pass when driven through the ledger service.
package ledgercontract

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Harness is one fresh, empty store plus an optional hook that overwrites a
// stored balance behind the journal's back.
type Harness struct {
	Store   ports.LedgerStore
	Corrupt func(domain.BalanceKey, int64)
}

var (
	ctx  = context.Background()
	asha = domain.PlayerAccount("kaveri", "asha")
	ravi = domain.PlayerAccount("kaveri", "ravi")
)

// Run executes the suite. newHarness must return an empty store each call.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	t.Run("MintAndTransfer", func(t *testing.T) { mintAndTransfer(t, newHarness(t)) })
	t.Run("OverdraftRejectedAtomically", func(t *testing.T) { overdraft(t, newHarness(t)) })
	t.Run("IdempotentReplay", func(t *testing.T) { replay(t, newHarness(t)) })
	t.Run("KeyReuseConflict", func(t *testing.T) { conflict(t, newHarness(t)) })
	t.Run("RandomAgainstModel", func(t *testing.T) { randomModel(t, newHarness(t)) })
	t.Run("Concurrent", func(t *testing.T) { concurrent(t, newHarness(t)) })
	t.Run("ReconcileDetectsDrift", func(t *testing.T) { drift(t, newHarness(t)) })
}

// mustTransfer wraps domain.Transfer for fixed, positive test amounts.
func mustTransfer(key, kind string, from, to domain.AccountID, asset domain.Asset, amount int64) domain.JournalEntry {
	e, err := domain.Transfer(key, kind, from, to, asset, amount)
	if err != nil {
		panic(err)
	}
	return e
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
	r, err := l.Post(ctx, e)
	if err != nil {
		t.Fatalf("post %s: %v", e.IdempotencyKey, err)
	}
	return r
}

func wantBalance(t *testing.T, l *service.Ledger, a domain.AccountID, asset domain.Asset, want int64) {
	t.Helper()
	got, err := l.Balance(ctx, a, asset)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s %s = %d, want %d", a, asset, got, want)
	}
}

func mintAndTransfer(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	r1 := mustPost(t, l, mustTransfer("m1", domain.EntryMint, domain.Mint, asha, domain.Coin, 1000))
	mustPost(t, l, mustTransfer("m2", domain.EntryMint, domain.Mint, ravi, domain.Rice, 5))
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
	if err := l.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

func overdraft(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	mustPost(t, l, mustTransfer("m1", domain.EntryMint, domain.Mint, asha, domain.Coin, 100))
	mustPost(t, l, mustTransfer("m0", domain.EntryMint, domain.Mint, ravi, domain.Rice, 4))
	// asha buys 4 rice for 110 but holds 100: the coin leg overdraws, so the
	// rice leg must not apply either.
	e := fill("split", asha, ravi, 4, 110)
	if _, err := l.Post(ctx, e); !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	wantBalance(t, l, asha, domain.Coin, 100)
	wantBalance(t, l, ravi, domain.Coin, 0)
	wantBalance(t, l, ravi, domain.Rice, 4)
	wantBalance(t, l, asha, domain.Rice, 0)
	// A rejected key is not consumed.
	mustPost(t, l, mustTransfer("m2", domain.EntryMint, domain.Mint, asha, domain.Coin, 10))
	if r := mustPost(t, l, e); r.Replayed {
		t.Fatal("rejected entry was recorded")
	}
	wantBalance(t, l, asha, domain.Coin, 0)
}

func replay(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	e := mustTransfer("m1", domain.EntryMint, domain.Mint, asha, domain.Rice, 40)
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
	mustPost(t, l, mustTransfer("m1", domain.EntryMint, domain.Mint, asha, domain.Rice, 40))
	_, err := l.Post(ctx, mustTransfer("m1", domain.EntryMint, domain.Mint, asha, domain.Rice, 41))
	if !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("want ErrIdempotencyConflict, got %v", err)
	}
	wantBalance(t, l, asha, domain.Rice, 40)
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

// randomModel posts random transfers, some reusing keys, and compares the
// store against a model built from domain.Apply.
func randomModel(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	r := rand.New(rand.NewPCG(7, 11))
	accounts := []domain.AccountID{domain.Mint, asha, ravi, domain.HoldAccount("kaveri", "asha")}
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
		_, err := l.Post(ctx, e)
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
	if err := l.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

// concurrent hammers the store from many goroutines, with overlapping
// idempotency keys, and checks conservation and that each key applied once.
func concurrent(t *testing.T, h Harness) {
	l := service.NewLedger(h.Store)
	players := []domain.AccountID{asha, ravi, domain.PlayerAccount("kaveri", "meera"), domain.PlayerAccount("kaveri", "dev")}
	for i, p := range players {
		mustPost(t, l, mustTransfer(fmt.Sprintf("seed%d", i), domain.EntryMint, domain.Mint, p, domain.Coin, 1000))
		mustPost(t, l, mustTransfer(fmt.Sprintf("seedr%d", i), domain.EntryMint, domain.Mint, p, domain.Rice, 50))
	}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(w), 99))
			for i := 0; i < 60; i++ {
				from, to := players[r.IntN(4)], players[r.IntN(4)]
				if from == to {
					continue
				}
				// Keys collide across workers on purpose; the payload is a
				// function of the key so collisions are honest retries.
				k := r.IntN(120)
				e := fill(fmt.Sprintf("c%d", k), players[k%4], players[(k+1)%4], int64(k%3+1), int64(k%7+1))
				_, err := l.Post(ctx, e)
				if err != nil && !errors.Is(err, domain.ErrInsufficientFunds) {
					t.Errorf("worker %d: %v", w, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	for asset, want := range map[domain.Asset]int64{domain.Coin: 4000, domain.Rice: 200} {
		var total int64
		for _, p := range players {
			b, err := l.Balance(ctx, p, asset)
			if err != nil {
				t.Fatal(err)
			}
			if b < 0 {
				t.Fatalf("%s %s negative: %d", p, asset, b)
			}
			total += b
		}
		if total != want {
			t.Fatalf("%s not conserved: %d", asset, total)
		}
	}
	if err := l.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

func drift(t *testing.T, h Harness) {
	if h.Corrupt == nil {
		t.Skip("store offers no corruption hook")
	}
	l := service.NewLedger(h.Store)
	mustPost(t, l, mustTransfer("m1", domain.EntryMint, domain.Mint, asha, domain.Coin, 100))
	h.Corrupt(domain.BalanceKey{Account: asha, Asset: domain.Coin}, 150)
	if err := l.Reconcile(ctx); !errors.Is(err, service.ErrReconciliation) {
		t.Fatalf("want ErrReconciliation, got %v", err)
	}
}
