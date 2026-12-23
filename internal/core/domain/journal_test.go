package domain

import (
	"errors"
	"math"
	"math/rand/v2"
	"testing"
)

var (
	asha = PlayerAccount("kaveri", "asha")
	ravi = PlayerAccount("kaveri", "ravi")
)

func TestEntryValidate(t *testing.T) {
	ok := Transfer("k1", EntryMint, Mint, asha, Coin, 500)
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid entry rejected: %v", err)
	}
	cases := []struct {
		name string
		e    JournalEntry
		want error
	}{
		{"no key", Transfer("", EntryMint, Mint, asha, Coin, 1), ErrInvalidEntry},
		{"no kind", Transfer("k", "", Mint, asha, Coin, 1), ErrInvalidEntry},
		{"zero amount", Transfer("k", EntryMint, Mint, asha, Coin, 0), ErrInvalidEntry},
		{"one posting", JournalEntry{IdempotencyKey: "k", Kind: "x", Postings: []Posting{{asha, Coin, 1}}}, ErrInvalidEntry},
		{"unknown asset", Transfer("k", EntryMint, Mint, asha, "GOLD", 1), ErrUnknownAsset},
		{"bad account", Transfer("k", EntryMint, Mint, "bank:x", Coin, 1), ErrInvalidAccount},
		{"unbalanced", JournalEntry{IdempotencyKey: "k", Kind: "x", Postings: []Posting{{asha, Coin, 5}, {ravi, Coin, -4}}}, ErrUnbalancedEntry},
		{"cross-asset", JournalEntry{IdempotencyKey: "k", Kind: "x", Postings: []Posting{{asha, Coin, 5}, {ravi, Rice, -5}}}, ErrUnbalancedEntry},
		{"overflow", JournalEntry{IdempotencyKey: "k", Kind: "x", Postings: []Posting{{asha, Coin, math.MaxInt64}, {ravi, Coin, math.MaxInt64}, {Mint, Coin, -1}}}, ErrInvalidEntry},
	}
	for _, c := range cases {
		if err := c.e.Validate(); !errors.Is(err, c.want) {
			t.Errorf("%s: want %v, got %v", c.name, c.want, err)
		}
	}
}

func TestFingerprintIgnoresPostingOrder(t *testing.T) {
	a := Transfer("k", EntryTrade, asha, ravi, Coin, 7)
	b := a
	b.Postings = []Posting{a.Postings[1], a.Postings[0]}
	if a.Fingerprint() != b.Fingerprint() {
		t.Fatal("fingerprint depends on posting order")
	}
	c := Transfer("k", EntryTrade, asha, ravi, Coin, 8)
	if a.Fingerprint() == c.Fingerprint() {
		t.Fatal("different amounts share a fingerprint")
	}
}

func TestApplyRejectsOverdraft(t *testing.T) {
	e := Transfer("k", EntryTrade, asha, ravi, Coin, 10)
	cur := map[BalanceKey]int64{{asha, Coin}: 9}
	if _, err := e.Apply(cur); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	cur[BalanceKey{asha, Coin}] = 10
	next, err := e.Apply(cur)
	if err != nil {
		t.Fatal(err)
	}
	if next[BalanceKey{asha, Coin}] != 0 || next[BalanceKey{ravi, Coin}] != 10 {
		t.Fatalf("bad balances %v", next)
	}
	if cur[BalanceKey{asha, Coin}] != 10 {
		t.Fatal("Apply mutated its input")
	}
}

func TestApplyAllowsSystemNegative(t *testing.T) {
	if _, err := Transfer("k", EntryMint, Mint, asha, Rice, 3).Apply(nil); err != nil {
		t.Fatal(err)
	}
}

// TestApplyPreservesConservation applies random valid entries and checks that
// every asset still sums to zero across all balances and nothing illegal goes
// negative.
func TestApplyPreservesConservation(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	accounts := []AccountID{Mint, asha, ravi, HoldAccount("kaveri", "asha"), PlayerAccount("kaveri", "meera")}
	assets := []Asset{Coin, Rice, Salt}
	bal := map[BalanceKey]int64{}
	applied := 0
	for i := 0; i < 5000; i++ {
		from := accounts[r.IntN(len(accounts))]
		to := accounts[r.IntN(len(accounts))]
		if from == to {
			continue
		}
		e := Transfer("k", EntryTrade, from, to, assets[r.IntN(len(assets))], r.Int64N(1000)+1)
		if err := e.Validate(); err != nil {
			t.Fatal(err)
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
