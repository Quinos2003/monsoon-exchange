package domain

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

var (
	asha     = PlayerAccount("kaveri", "asha")
	ravi     = PlayerAccount("kaveri", "ravi")
	meera    = PlayerAccount("kaveri", "meera")
	ashaHold = HoldAccount("kaveri", "asha")
	raviHold = HoldAccount("kaveri", "ravi")
	ashaSalt = PlayerAccount("saltmere", "asha")
	sink     = SystemAccount("sink")
	ashaC1   = CargoAccount("asha", "c1")
	ashaC2   = CargoAccount("asha", "c2")
	raviC1   = CargoAccount("ravi", "c1")
)

func tr(t testing.TB, key, kind string, from, to AccountID, asset Asset, amount int64) JournalEntry {
	t.Helper()
	e, err := Transfer(key, kind, from, to, asset, amount)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func entry(kind string, ps ...Posting) JournalEntry {
	return JournalEntry{IdempotencyKey: "k", Kind: kind, Postings: ps}
}

func TestEntryValidate(t *testing.T) {
	if err := tr(t, "k1", EntryMint, Mint, asha, Coin, 500).Validate(); err != nil {
		t.Fatalf("valid entry rejected: %v", err)
	}
	cases := []struct {
		name string
		e    JournalEntry
		want error
	}{
		{"no key", JournalEntry{Kind: EntryMint, Postings: tr(t, "k", EntryMint, Mint, asha, Coin, 1).Postings}, ErrInvalidEntry},
		{"unknown kind", entry("gift", Posting{asha, Coin, -1}, Posting{ravi, Coin, 1}), ErrInvalidEntry},
		{"zero amount", entry(EntryTrade, Posting{asha, Coin, 0}, Posting{ravi, Coin, 0}), ErrInvalidEntry},
		{"min int64", entry(EntryMint, Posting{Mint, Coin, math.MinInt64}, Posting{asha, Coin, math.MaxInt64}, Posting{ravi, Coin, 1}), ErrInvalidEntry},
		{"one posting", entry(EntryTrade, Posting{asha, Coin, 1}), ErrInvalidEntry},
		{"unknown asset", entry(EntryMint, Posting{Mint, "GOLD", -1}, Posting{asha, "GOLD", 1}), ErrUnknownAsset},
		{"bad account", entry(EntryMint, Posting{Mint, Coin, -1}, Posting{"bank:x", Coin, 1}), ErrInvalidAccount},
		{"unbalanced", entry(EntryTrade, Posting{asha, Coin, 5}, Posting{ravi, Coin, -4}), ErrUnbalancedEntry},
		{"cross-asset", entry(EntryTrade, Posting{asha, Coin, 5}, Posting{ravi, Rice, -5}), ErrUnbalancedEntry},
		{"self transfer", entry(EntryTrade, Posting{asha, Coin, -1000}, Posting{asha, Coin, 1000}), ErrInvalidEntry},
		{"repeated key", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{asha, Coin, -5}, Posting{ravi, Coin, 10}), ErrInvalidEntry},
	}
	for _, c := range cases {
		if err := c.e.Validate(); !errors.Is(err, c.want) {
			t.Errorf("%s: want %v, got %v", c.name, c.want, err)
		}
	}
}

func TestKindRules(t *testing.T) {
	cases := []struct {
		name string
		e    JournalEntry
		ok   bool
	}{
		{"mint to player", entry(EntryMint, Posting{Mint, Rice, -5}, Posting{asha, Rice, 5}), true},
		{"mint to hold", entry(EntryMint, Posting{Mint, Rice, -5}, Posting{ashaHold, Rice, 5}), false},
		{"mint from player", entry(EntryMint, Posting{ravi, Rice, -5}, Posting{asha, Rice, 5}), false},
		{"mint to system", entry(EntryMint, Posting{Mint, Rice, -5}, Posting{sink, Rice, 5}), false},
		{"trade from holds", entry(EntryTrade, Posting{ashaHold, Coin, -5}, Posting{ravi, Coin, 5}, Posting{raviHold, Rice, -1}, Posting{asha, Rice, 1}), true},
		{"trade from spendable", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{ravi, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), true},
		{"trade split source", entry(EntryTrade, Posting{asha, Coin, -3}, Posting{ashaHold, Coin, -2}, Posting{ravi, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), true},
		{"trade creates money", entry(EntryTrade, Posting{Mint, Coin, -5}, Posting{asha, Coin, 5}, Posting{asha, Rice, -1}, Posting{Mint, Rice, 1}), false},
		{"trade into hold", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{raviHold, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"trade across ports", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{PlayerAccount("saltmere", "ravi"), Coin, 5}, Posting{PlayerAccount("saltmere", "ravi"), Rice, -1}, Posting{asha, Rice, 1}), false},
		// Regression probes from review: none of these is a fill.
		{"one-sided", entry(EntryTrade, Posting{raviHold, Coin, -100}, Posting{asha, Coin, 100}), false},
		{"gift", entry(EntryTrade, Posting{asha, Rice, -5}, Posting{meera, Rice, 5}), false},
		{"two holds to third", entry(EntryTrade, Posting{ashaHold, Coin, -5}, Posting{raviHold, Coin, -5}, Posting{meera, Coin, 10}), false},
		{"self fill", entry(EntryTrade, Posting{ashaHold, Coin, -5}, Posting{asha, Coin, 5}), false},
		{"self fill two assets", entry(EntryTrade, Posting{ashaHold, Coin, -5}, Posting{asha, Coin, 5}, Posting{ashaHold, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"rice for rice", entry(EntryTrade, Posting{asha, Rice, -5}, Posting{ravi, Rice, 5}), false},
		{"two goods", entry(EntryTrade, Posting{asha, Salt, -5}, Posting{ravi, Salt, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"three players", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{ravi, Coin, 3}, Posting{meera, Coin, 2}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"pays and receives coin", entry(EntryTrade, Posting{ashaHold, Coin, -3}, Posting{asha, Coin, 10}, Posting{ravi, Coin, -7}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"system leg", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{sink, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"three owners balanced", entry(EntryTrade, Posting{asha, Coin, -6}, Posting{ravi, Coin, 3}, Posting{meera, Coin, 3}, Posting{ravi, Rice, -1}, Posting{meera, Rice, -1}, Posting{asha, Rice, 2}), false},
		{"no good", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{ravi, Coin, 5}), false},
		{"pays both assets", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{ravi, Coin, 5}, Posting{asha, Rice, -1}, Posting{ravi, Rice, 1}), false},
		{"hold own", entry(EntryHold, Posting{asha, Coin, -5}, Posting{ashaHold, Coin, 5}), true},
		{"hold other player", entry(EntryHold, Posting{asha, Coin, -5}, Posting{raviHold, Coin, 5}), false},
		{"hold reversed", entry(EntryHold, Posting{ashaHold, Coin, -5}, Posting{asha, Coin, 5}), false},
		{"release own", entry(EntryRelease, Posting{ashaHold, Coin, -5}, Posting{asha, Coin, 5}), true},
		{"release to other", entry(EntryRelease, Posting{ashaHold, Coin, -5}, Posting{ravi, Coin, 5}), false},
		{"release across ports", entry(EntryRelease, Posting{ashaHold, Coin, -5}, Posting{ashaSalt, Coin, 5}), false},
		{"load own caravan", entry(EntryLoad, Posting{asha, Rice, -5}, Posting{ashaC1, Rice, 5}, Posting{asha, Salt, -2}, Posting{ashaC1, Salt, 2}), true},
		{"load coin", entry(EntryLoad, Posting{asha, Coin, -5}, Posting{ashaC1, Coin, 5}), true},
		{"load other's caravan", entry(EntryLoad, Posting{asha, Rice, -5}, Posting{raviC1, Rice, 5}), false},
		{"load from hold", entry(EntryLoad, Posting{ashaHold, Rice, -5}, Posting{ashaC1, Rice, 5}), false},
		{"load reversed", entry(EntryLoad, Posting{ashaC1, Rice, -5}, Posting{asha, Rice, 5}), false},
		{"load two caravans", entry(EntryLoad, Posting{asha, Rice, -5}, Posting{ashaC1, Rice, 3}, Posting{ashaC2, Rice, 2}), false},
		{"load from two ports", entry(EntryLoad, Posting{asha, Rice, -3}, Posting{ashaSalt, Rice, -2}, Posting{ashaC1, Rice, 5}), false},
		{"load from mint", entry(EntryLoad, Posting{Mint, Rice, -5}, Posting{ashaC1, Rice, 5}), false},
		{"unload own", entry(EntryUnload, Posting{ashaC1, Rice, -5}, Posting{ashaSalt, Rice, 5}), true},
		{"unload to other", entry(EntryUnload, Posting{ashaC1, Rice, -5}, Posting{ravi, Rice, 5}), false},
		{"unload to two ports", entry(EntryUnload, Posting{ashaC1, Rice, -5}, Posting{asha, Rice, 3}, Posting{ashaSalt, Rice, 2}), false},
		{"unload to system", entry(EntryUnload, Posting{ashaC1, Rice, -5}, Posting{sink, Rice, 5}), false},
		{"cargo to cargo", entry(EntryUnload, Posting{ashaC1, Rice, -5}, Posting{ashaC2, Rice, 5}), false},
		{"trade with cargo", entry(EntryTrade, Posting{ashaC1, Coin, -5}, Posting{ravi, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"hold into cargo", entry(EntryHold, Posting{asha, Coin, -5}, Posting{ashaC1, Coin, 5}), false},
		{"mint into cargo", entry(EntryMint, Posting{Mint, Rice, -5}, Posting{ashaC1, Rice, 5}), false},
		{"load with escort fee", entry(EntryLoad, Posting{asha, Rice, -5}, Posting{ashaC1, Rice, 5}, Posting{asha, Coin, -40}, Posting{EscortSink, Coin, 40}), true},
		{"fee only", entry(EntryLoad, Posting{asha, Coin, -40}, Posting{EscortSink, Coin, 40}), false},
		{"fee in rice", entry(EntryLoad, Posting{asha, Rice, -7}, Posting{ashaC1, Rice, 5}, Posting{EscortSink, Rice, 2}), false},
		{"fee paid by other", entry(EntryLoad, Posting{asha, Rice, -5}, Posting{ashaC1, Rice, 5}, Posting{ravi, Coin, -40}, Posting{EscortSink, Coin, 40}), false},
		{"fee to other sink", entry(EntryLoad, Posting{asha, Rice, -5}, Posting{ashaC1, Rice, 5}, Posting{asha, Coin, -40}, Posting{sink, Coin, 40}), false},
		{"fee on unload", entry(EntryUnload, Posting{ashaC1, Rice, -5}, Posting{asha, Rice, 5}, Posting{asha, Coin, -40}, Posting{EscortSink, Coin, 40}), false},
		{"refund from sink", entry(EntryLoad, Posting{EscortSink, Coin, -40}, Posting{ashaC1, Coin, 40}), false},
	}
	for _, c := range cases {
		err := c.e.Validate()
		if c.ok && err != nil {
			t.Errorf("%s: unexpected %v", c.name, err)
		}
		if !c.ok && !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: want ErrInvalidEntry, got %v", c.name, err)
		}
	}
}

// TestTradeChecksIsolated holds entries that exactly one trade check
// rejects, so removing that check makes the case pass. The "player and hold
// only" and "no good" checks have no such entry: the port check and the
// per-player direction check already reject everything they would, so they
// stay as clearer error messages.
func TestTradeChecksIsolated(t *testing.T) {
	cases := []struct {
		name, msg string
		e         JournalEntry
	}{
		{"two goods, one direction each", "exactly one good", entry(EntryTrade,
			Posting{asha, Coin, -5}, Posting{ravi, Coin, 5},
			Posting{ravi, Rice, -1}, Posting{asha, Rice, 1},
			Posting{ravi, Salt, -1}, Posting{asha, Salt, 1})},
		{"pays from hold, refunded to spendable", "cannot both pay and receive", entry(EntryTrade,
			Posting{ashaHold, Coin, -3}, Posting{asha, Coin, 10}, Posting{ravi, Coin, -7},
			Posting{asha, Rice, -1}, Posting{ravi, Rice, 1})},
		{"three owners", "exactly two players", entry(EntryTrade,
			Posting{asha, Coin, -6}, Posting{ravi, Coin, 3}, Posting{meera, Coin, 3},
			Posting{ravi, Rice, -1}, Posting{meera, Rice, -1}, Posting{asha, Rice, 2})},
		{"holds credited", "credits player accounts only", entry(EntryTrade,
			Posting{asha, Coin, -5}, Posting{raviHold, Coin, 5},
			Posting{ravi, Rice, -1}, Posting{asha, Rice, 1})},
	}
	for _, c := range cases {
		err := c.e.Validate()
		if !errors.Is(err, ErrInvalidEntry) || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: want %q, got %v", c.name, c.msg, err)
		}
	}
}

func TestDeltas(t *testing.T) {
	d, err := tr(t, "k", EntryMint, Mint, asha, Rice, 3).Deltas()
	if err != nil {
		t.Fatal(err)
	}
	want := []Delta{{BalanceKey{asha, Rice}, 3, false}, {BalanceKey{Mint, Rice}, -3, true}}
	if fmt.Sprint(d) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", d, want)
	}
	if _, err := entry(EntryMint, Posting{asha, Rice, 1}).Deltas(); err == nil {
		t.Fatal("invalid entry produced deltas")
	}
}

func TestFillEntry(t *testing.T) {
	f := Fill{Port: "kaveri", Buyer: "asha", Seller: "ravi", Good: Rice, Qty: 3, Coin: 450, BuyerFromHold: true}
	e, err := f.Entry("fill-1")
	if err != nil {
		t.Fatal(err)
	}
	next, err := e.Apply(map[BalanceKey]int64{{ashaHold, Coin}: 450, {ravi, Rice}: 3})
	if err != nil {
		t.Fatal(err)
	}
	want := map[BalanceKey]int64{{ashaHold, Coin}: 0, {ravi, Coin}: 450, {ravi, Rice}: 0, {asha, Rice}: 3}
	if fmt.Sprint(next) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", next, want)
	}
	bad := []Fill{
		{Port: "kaveri", Buyer: "asha", Seller: "asha", Good: Rice, Qty: 1, Coin: 1},
		{Port: "kaveri", Buyer: "asha", Seller: "ravi", Good: Coin, Qty: 1, Coin: 1},
		{Port: "kaveri", Buyer: "asha", Seller: "ravi", Good: Rice, Qty: 0, Coin: 1},
		{Port: "kaveri", Buyer: "asha", Seller: "ravi", Good: Rice, Qty: 1, Coin: -1},
	}
	for _, f := range bad {
		if _, err := f.Entry("k"); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%+v: want ErrInvalidEntry, got %v", f, err)
		}
	}
}

func TestFillRejectsReservedPlayer(t *testing.T) {
	f := Fill{Port: "kaveri", Buyer: ReservedPlayer, Seller: "ravi", Good: Rice, Qty: 1, Coin: 1}
	if _, err := f.Entry("k"); !errors.Is(err, ErrInvalidAccount) {
		t.Fatalf("want ErrInvalidAccount, got %v", err)
	}
}

func TestTransferRequiresPositiveAmount(t *testing.T) {
	for _, amt := range []int64{0, -1, math.MinInt64} {
		if _, err := Transfer("k", EntryTrade, asha, ravi, Coin, amt); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("amount %d: want ErrInvalidEntry, got %v", amt, err)
		}
	}
}

// TestFingerprintNoKindInjection is the regression for a kind string that
// smuggles posting text into the old newline-joined encoding.
func TestFingerprintNoKindInjection(t *testing.T) {
	a, b := PlayerAccount("p", "a"), PlayerAccount("p", "b")
	c, d := PlayerAccount("p", "c"), PlayerAccount("p", "d")
	e1 := entry("x", Posting{a, Coin, 1}, Posting{b, Coin, -1}, Posting{c, Coin, 2}, Posting{d, Coin, -2})
	e2 := entry("x\nplayer:p:a|COIN|1\nplayer:p:b|COIN|-1", Posting{c, Coin, 2}, Posting{d, Coin, -2})
	if e1.Fingerprint() == e2.Fingerprint() {
		t.Fatal("distinct payloads share a fingerprint")
	}
	if e2.Validate() == nil {
		t.Fatal("free-text kind accepted")
	}
}

func TestFingerprintCoversKind(t *testing.T) {
	ps := []Posting{{asha, Coin, -1}, {ravi, Coin, 1}}
	if entry("a", ps...).Fingerprint() == entry("b", ps...).Fingerprint() {
		t.Fatal("kind not part of fingerprint")
	}
}

func TestFingerprintIgnoresPostingOrder(t *testing.T) {
	a := tr(t, "k", EntryTrade, asha, ravi, Coin, 7)
	b := a
	b.Postings = []Posting{a.Postings[1], a.Postings[0]}
	if a.Fingerprint() != b.Fingerprint() {
		t.Fatal("fingerprint depends on posting order")
	}
	if a.Fingerprint() == tr(t, "k", EntryTrade, asha, ravi, Coin, 8).Fingerprint() {
		t.Fatal("different amounts share a fingerprint")
	}
	if a.Fingerprint() != tr(t, "other-key", EntryTrade, asha, ravi, Coin, 7).Fingerprint() {
		t.Fatal("idempotency key leaked into fingerprint")
	}
}

func TestReplay(t *testing.T) {
	e := tr(t, "k", EntryTrade, asha, ravi, Coin, 7)
	if ok, err := e.Replay(e.Fingerprint()); !ok || err != nil {
		t.Fatalf("same payload: %v %v", ok, err)
	}
	other := tr(t, "k", EntryTrade, asha, ravi, Coin, 8)
	if ok, err := e.Replay(other.Fingerprint()); ok || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different payload: %v %v", ok, err)
	}
}

func FuzzFingerprint(f *testing.F) {
	f.Add("x", "player:p:a", int64(1), "x\nplayer:p:a|COIN|1", "player:p:c", int64(2))
	f.Add("trade", "a", int64(-1), "trade", "a", int64(-1))
	f.Fuzz(func(t *testing.T, k1, a1 string, n1 int64, k2, a2 string, n2 int64) {
		e1 := entry(k1, Posting{AccountID(a1), Coin, n1}, Posting{Mint, Coin, -n1})
		e2 := entry(k2, Posting{AccountID(a2), Coin, n2}, Posting{Mint, Coin, -n2})
		if e1.Fingerprint() != e2.Fingerprint() {
			return
		}
		if k1 != k2 || fmt.Sprint(e1.sorted()) != fmt.Sprint(e2.sorted()) {
			t.Fatalf("collision: %+v vs %+v", e1, e2)
		}
	})
}

// TestOverflowIsOrderIndependent is the regression for running-sum overflow:
// every ordering of the same postings must get the same verdict.
func TestOverflowIsOrderIndependent(t *testing.T) {
	ps := []Posting{{asha, Coin, math.MaxInt64}, {ravi, Coin, 1}, {meera, Coin, -1}, {Mint, Coin, -math.MaxInt64}}
	for _, perm := range permutations(len(ps)) {
		e := entry(EntryMint)
		for _, i := range perm {
			e.Postings = append(e.Postings, ps[i])
		}
		if err := e.Validate(); !errors.Is(err, ErrInvalidEntry) {
			t.Fatalf("order %v: want ErrInvalidEntry, got %v", perm, err)
		}
	}
}

func permutations(n int) [][]int {
	if n == 1 {
		return [][]int{{0}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			q := append(append(append([]int{}, p[:i]...), n-1), p[i:]...)
			out = append(out, q)
		}
	}
	return out
}

func TestApplyRejectsOverdraft(t *testing.T) {
	e := tr(t, "k", EntryHold, asha, ashaHold, Coin, 10)
	cur := map[BalanceKey]int64{{asha, Coin}: 9}
	if _, err := e.Apply(cur); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	cur[BalanceKey{asha, Coin}] = 10
	next, err := e.Apply(cur)
	if err != nil {
		t.Fatal(err)
	}
	if next[BalanceKey{asha, Coin}] != 0 || next[BalanceKey{ashaHold, Coin}] != 10 {
		t.Fatalf("bad balances %v", next)
	}
	if cur[BalanceKey{asha, Coin}] != 10 {
		t.Fatal("Apply mutated its input")
	}
}

func TestApplyRejectsHoldOverdraft(t *testing.T) {
	e := tr(t, "k", EntryRelease, ashaHold, asha, Rice, 4)
	if _, err := e.Apply(map[BalanceKey]int64{{ashaHold, Rice}: 3}); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
}

func TestApplyValidatesFirst(t *testing.T) {
	e := entry(EntryMint, Posting{"system:foo:bar", Coin, -5}, Posting{asha, Coin, 5})
	if _, err := e.Apply(nil); !errors.Is(err, ErrInvalidAccount) {
		t.Fatalf("want ErrInvalidAccount, got %v", err)
	}
}

func TestApplyAllowsSystemNegative(t *testing.T) {
	if _, err := tr(t, "k", EntryMint, Mint, asha, Rice, 3).Apply(nil); err != nil {
		t.Fatal(err)
	}
}

func TestApplyOverflowCorners(t *testing.T) {
	e := tr(t, "k", EntryMint, Mint, asha, Coin, math.MaxInt64)
	if _, err := e.Apply(map[BalanceKey]int64{{asha, Coin}: 1}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("credit overflow: got %v", err)
	}
	if _, err := e.Apply(map[BalanceKey]int64{{Mint, Coin}: -2}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("debit overflow: got %v", err)
	}
}

// randomEntry builds a multi-posting entry over a small account set. It may
// repeat keys, be unbalanced or break kind rules; tests use it to check that
// verdicts and results do not depend on posting order.
func randomEntry(r *rand.Rand) JournalEntry {
	accounts := []AccountID{Mint, asha, ravi, meera, ashaHold, raviHold}
	kinds := []string{EntryMint, EntryTrade, EntryHold, EntryRelease}
	e := entry(kinds[r.IntN(len(kinds))])
	assets := []Asset{[]Asset{Coin, Rice}[r.IntN(2)]}
	if r.IntN(3) == 0 {
		assets = []Asset{Coin, Rice} // trade-shaped
	}
	for _, asset := range assets {
		n := 2 + r.IntN(2)
		var net int64
		for i := 0; i < n-1; i++ {
			amt := r.Int64N(2001) - 1000
			switch r.IntN(20) {
			case 0:
				amt = math.MaxInt64
			case 1:
				amt = -math.MaxInt64
			}
			e.Postings = append(e.Postings, Posting{accounts[r.IntN(len(accounts))], asset, amt})
			net -= amt
		}
		if r.IntN(10) == 0 {
			net++ // sometimes unbalanced
		}
		e.Postings = append(e.Postings, Posting{accounts[r.IntN(len(accounts))], asset, net})
	}
	return e
}

func TestShuffleInvariance(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 5))
	valid, trades := 0, 0
	for i := 0; i < 50000; i++ {
		e := randomEntry(r)
		cur := map[BalanceKey]int64{}
		for _, p := range e.Postings {
			cur[BalanceKey{p.Account, p.Asset}] = r.Int64N(1500)
		}
		vErr := e.Validate()
		next, aErr := e.Apply(cur)
		fp := e.Fingerprint()
		if vErr == nil {
			valid++
			if e.Kind == EntryTrade {
				trades++
			}
		}
		for s := 0; s < 4; s++ {
			sh := e
			sh.Postings = append([]Posting(nil), e.Postings...)
			r.Shuffle(len(sh.Postings), func(i, j int) { sh.Postings[i], sh.Postings[j] = sh.Postings[j], sh.Postings[i] })
			if fmt.Sprint(sh.Validate()) != fmt.Sprint(vErr) {
				t.Fatalf("Validate differs under shuffle: %v vs %v for %+v", sh.Validate(), vErr, e)
			}
			sNext, sErr := sh.Apply(cur)
			if fmt.Sprint(sErr) != fmt.Sprint(aErr) || fmt.Sprint(sNext) != fmt.Sprint(next) {
				t.Fatalf("Apply differs under shuffle for %+v", e)
			}
			if sh.Fingerprint() != fp {
				t.Fatalf("Fingerprint differs under shuffle for %+v", e)
			}
		}
		for k, v := range next {
			if v < 0 && !k.Account.MayGoNegative() {
				t.Fatalf("Apply produced %d on %s", v, k.Account)
			}
		}
	}
	if valid < 200 || trades < 10 {
		t.Fatalf("only %d valid entries (%d trades) generated", valid, trades)
	}
}

// TestApplyPreservesConservation applies random valid transfers and checks
// that every asset still sums to zero and nothing illegal goes negative.
func TestApplyPreservesConservation(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	players := []AccountID{asha, ravi, meera}
	assets := []Asset{Coin, Rice, Salt}
	bal := map[BalanceKey]int64{}
	applied := 0
	for i := 0; i < 5000; i++ {
		asset := assets[r.IntN(len(assets))]
		amt := r.Int64N(1000) + 1
		var e JournalEntry
		switch r.IntN(4) {
		case 0:
			e = tr(t, "k", EntryMint, Mint, players[r.IntN(3)], asset, amt)
		case 1:
			buyer, seller := players[r.IntN(3)], players[r.IntN(3)]
			if buyer == seller || asset == Coin {
				continue
			}
			f := Fill{Port: "kaveri", Buyer: buyer.Owner(), Seller: seller.Owner(), Good: asset,
				Qty: amt, Coin: r.Int64N(1000) + 1, BuyerFromHold: r.IntN(2) == 0, SellerFromHold: r.IntN(2) == 0}
			var err error
			if e, err = f.Entry("k"); err != nil {
				t.Fatal(err)
			}
		case 2:
			p := players[r.IntN(3)]
			e = tr(t, "k", EntryHold, p, HoldAccount(p.Port(), p.Owner()), asset, amt)
		case 3:
			p := players[r.IntN(3)]
			e = tr(t, "k", EntryRelease, HoldAccount(p.Port(), p.Owner()), p, asset, amt)
		}
		next, err := e.Apply(bal)
		if errors.Is(err, ErrInsufficientFunds) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range next {
			bal[k] = v
		}
		applied++
	}
	sums := map[Asset]int64{}
	for k, v := range bal {
		sums[k.Asset] += v
		if v < 0 && !k.Account.MayGoNegative() {
			t.Fatalf("%v went negative: %d", k, v)
		}
	}
	for a, s := range sums {
		if s != 0 {
			t.Fatalf("%s sums to %d", a, s)
		}
	}
	if applied < 1000 {
		t.Fatalf("only %d entries applied; generator too restrictive", applied)
	}
}

func TestCargoEntry(t *testing.T) {
	load, err := CargoEntry("load:c1", EntryLoad, "kaveri", "asha", "c1", map[Asset]int64{Salt: 2, Rice: 5})
	if err != nil {
		t.Fatal(err)
	}
	if load.Kind != EntryLoad || len(load.Postings) != 4 || load.Postings[0] != (Posting{asha, Rice, -5}) || load.Postings[1] != (Posting{ashaC1, Rice, 5}) {
		t.Fatalf("load %+v", load)
	}
	unload, err := CargoEntry("unload:c1", EntryUnload, "saltmere", "asha", "c1", map[Asset]int64{Rice: 5})
	if err != nil || unload.Postings[0] != (Posting{ashaC1, Rice, -5}) || unload.Postings[1] != (Posting{ashaSalt, Rice, 5}) {
		t.Fatalf("unload %+v %v", unload, err)
	}
	for _, goods := range []map[Asset]int64{{}, {Rice: 0}, {Rice: -1}, {"GOLD": 1}} {
		if _, err := CargoEntry("k", EntryLoad, "kaveri", "asha", "c1", goods); err == nil {
			t.Errorf("accepted %v", goods)
		}
	}
	if _, err := CargoEntry("k", EntryLoad, "kaveri", "system", "c1", map[Asset]int64{Rice: 1}); err == nil {
		t.Error("loaded for the reserved player")
	}
	// Round trip through a ledger: what loads at kaveri unloads at saltmere,
	// nothing created or lost.
	bal := map[BalanceKey]int64{{asha, Rice}: 5}
	for _, e := range []JournalEntry{load, unload} {
		if e.Kind == EntryLoad {
			e = JournalEntry{IdempotencyKey: "l", Kind: EntryLoad, Postings: e.Postings[:2]}
		}
		next, err := e.Apply(bal)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range next {
			bal[k] = v
		}
	}
	if bal[BalanceKey{asha, Rice}] != 0 || bal[BalanceKey{ashaC1, Rice}] != 0 || bal[BalanceKey{ashaSalt, Rice}] != 5 {
		t.Fatalf("balances %v", bal)
	}
}

func TestWithEscortFee(t *testing.T) {
	load, _ := CargoEntry("load:c1", EntryLoad, "kaveri", "asha", "c1", map[Asset]int64{Rice: 5})
	e, err := load.WithEscortFee("kaveri", "asha", 400)
	if err != nil || len(e.Postings) != 4 {
		t.Fatalf("%+v %v", e, err)
	}
	coinLoad, _ := CargoEntry("load:c2", EntryLoad, "kaveri", "asha", "c2", map[Asset]int64{Coin: 100})
	e, err = coinLoad.WithEscortFee("kaveri", "asha", 400)
	if err != nil || len(e.Postings) != 3 || e.Postings[0] != (Posting{asha, Coin, -500}) {
		t.Fatalf("merged coin %+v %v", e, err)
	}
	if _, err := load.WithEscortFee("kaveri", "asha", 0); err == nil {
		t.Fatal("zero fee")
	}
	unload, _ := CargoEntry("u", EntryUnload, "kaveri", "asha", "c1", map[Asset]int64{Rice: 5})
	if _, err := unload.WithEscortFee("kaveri", "asha", 10); err == nil {
		t.Fatal("fee on unload")
	}
}
