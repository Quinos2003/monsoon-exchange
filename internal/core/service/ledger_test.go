package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// fakeStore scripts store behaviour for service unit tests. Store semantics
// are covered by the ledgercontract suite.
type fakeStore struct {
	dupFailures int // AppendEntry returns ErrDuplicateKey this many times
	appends     int
	committed   *ports.StoredEntry
	snap        ports.LedgerSnapshot
}

func (f *fakeStore) InTx(_ context.Context, fn func(ports.LedgerTx) error) error { return fn(f) }

func (f *fakeStore) EntryByKey(context.Context, string, string) (ports.StoredEntry, bool, error) {
	if f.committed != nil {
		return *f.committed, true, nil
	}
	return ports.StoredEntry{}, false, nil
}

func (f *fakeStore) LockBalances(_ context.Context, keys []domain.BalanceKey) (map[domain.BalanceKey]int64, error) {
	return map[domain.BalanceKey]int64{}, nil
}

func (f *fakeStore) AppendEntry(_ context.Context, _ string, e domain.JournalEntry, fp string, _ []domain.Delta) (int64, error) {
	f.appends++
	if f.dupFailures > 0 {
		f.dupFailures--
		// Another transaction committed the same body first.
		f.committed = &ports.StoredEntry{Seq: 41, Fingerprint: fp}
		return 0, ports.ErrDuplicateKey
	}
	return 42, nil
}

func (f *fakeStore) Balance(context.Context, domain.BalanceKey) (int64, error) { return 0, nil }

func (f *fakeStore) AccountBalances(context.Context, domain.AccountID) (map[domain.Asset]int64, error) {
	return nil, nil
}

func (f *fakeStore) Snapshot(context.Context) (ports.LedgerSnapshot, error) { return f.snap, nil }

// retryOnce aborts the first transaction as retryable.
type retryOnce struct {
	fakeStore
	aborted bool
}

func (r *retryOnce) InTx(ctx context.Context, fn func(ports.LedgerTx) error) error {
	if !r.aborted {
		r.aborted = true
		return ports.ErrRetryable
	}
	return fn(r)
}

func TestPostRetriesRetryableAborts(t *testing.T) {
	r := &retryOnce{}
	rec, err := NewLedger(r).Post(context.Background(), "a", mintAsha)
	if err != nil || rec.Seq != 42 || r.appends != 1 {
		t.Fatalf("receipt %+v, err %v, appends %d", rec, err, r.appends)
	}
}

type alwaysRetryable struct{ fakeStore }

func (a *alwaysRetryable) InTx(context.Context, func(ports.LedgerTx) error) error {
	a.appends++
	return ports.ErrRetryable
}

func TestPostGivesUpAfterRepeatedRetryables(t *testing.T) {
	a := &alwaysRetryable{}
	if _, err := NewLedger(a).Post(context.Background(), "a", mintAsha); !errors.Is(err, ErrContention) {
		t.Fatalf("want ErrContention, got %v", err)
	}
	if a.appends != maxAttempts {
		t.Fatalf("%d attempts, want %d", a.appends, maxAttempts)
	}
}

// alwaysDup loses every race and never shows the winner, as a broken store
// would.
type alwaysDup struct{ fakeStore }

func (a *alwaysDup) InTx(_ context.Context, fn func(ports.LedgerTx) error) error { return fn(a) }
func (a *alwaysDup) AppendEntry(context.Context, string, domain.JournalEntry, string, []domain.Delta) (int64, error) {
	a.appends++
	return 0, ports.ErrDuplicateKey
}

var mintAsha = domain.JournalEntry{IdempotencyKey: "k", Kind: domain.EntryMint, Postings: []domain.Posting{
	{Account: domain.Mint, Asset: domain.Coin, Amount: -5},
	{Account: domain.PlayerAccount("kaveri", "asha"), Asset: domain.Coin, Amount: 5},
}}

func TestPostRetriesOnDuplicateKey(t *testing.T) {
	f := &fakeStore{dupFailures: 1}
	r, err := NewLedger(f).Post(context.Background(), "a", mintAsha)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Replayed || r.Seq != 41 || f.appends != 1 {
		t.Fatalf("receipt %+v after %d appends", r, f.appends)
	}
}

func TestPostGivesUpAfterRepeatedDuplicateKeys(t *testing.T) {
	f := &alwaysDup{}
	_, err := NewLedger(f).Post(context.Background(), "a", mintAsha)
	if !errors.Is(err, ErrContention) || errors.Is(err, ports.ErrDuplicateKey) {
		t.Fatalf("want ErrContention, got %v", err)
	}
	if f.appends != maxAttempts {
		t.Fatalf("%d attempts, want %d", f.appends, maxAttempts)
	}
}

func TestReconcile(t *testing.T) {
	asha := domain.BalanceKey{Account: domain.PlayerAccount("kaveri", "asha"), Asset: domain.Coin}
	mint := domain.BalanceKey{Account: domain.Mint, Asset: domain.Coin}
	m := func(kv ...any) map[domain.BalanceKey]int64 {
		out := map[domain.BalanceKey]int64{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(domain.BalanceKey)] = int64(kv[i+1].(int))
		}
		return out
	}
	cases := []struct {
		name string
		snap ports.LedgerSnapshot
		want string // substring of the problem, "" for clean
	}{
		{"clean", ports.LedgerSnapshot{Balances: m(asha, 5, mint, -5), PostingSums: m(asha, 5, mint, -5)}, ""},
		{"drift", ports.LedgerSnapshot{Balances: m(asha, 6, mint, -5), PostingSums: m(asha, 5, mint, -5)}, "balance 6 != journal 5"},
		{"negative player with matching journal", ports.LedgerSnapshot{Balances: m(asha, -5, mint, 5), PostingSums: m(asha, -5, mint, 5)}, "is negative"},
		{"deleted balance row", ports.LedgerSnapshot{Balances: m(mint, -5), PostingSums: m(asha, 5, mint, -5)}, "missing balance"},
		{"balance without journal", ports.LedgerSnapshot{Balances: m(asha, 5, mint, -5), PostingSums: m(mint, -5)}, "has no journal postings"},
		{"unbalanced journal", ports.LedgerSnapshot{Balances: m(asha, 5, mint, -4), PostingSums: m(asha, 5, mint, -4)}, "journal COIN sums to 1"},
	}
	for _, c := range cases {
		err := NewLedger(&fakeStore{snap: c.snap}).Reconcile(context.Background())
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if !errors.Is(err, ErrReconciliation) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.name, c.want, err)
		}
	}
}
