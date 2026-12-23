package service

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// ErrReconciliation reports that the books do not balance.
var ErrReconciliation = errors.New("ledger reconciliation failed")

// Ledger posts balanced journal entries with idempotency and overdraft
// protection.
type Ledger struct {
	store ports.LedgerStore
}

var _ ports.Ledger = (*Ledger)(nil)

// NewLedger returns a ledger backed by store.
func NewLedger(store ports.LedgerStore) *Ledger { return &Ledger{store: store} }

// Post validates and atomically applies e. Posting the same key with the same
// payload again returns the original receipt with Replayed set. Rejected
// entries are not recorded, so their key may be retried.
func (l *Ledger) Post(ctx context.Context, e domain.JournalEntry) (domain.Receipt, error) {
	if err := e.Validate(); err != nil {
		return domain.Receipt{}, err
	}
	fp := e.Fingerprint()
	// A concurrent commit of the same key surfaces as ErrDuplicateKey; one
	// retry is enough to observe it.
	for attempt := 0; ; attempt++ {
		r, err := l.post(ctx, e, fp)
		if errors.Is(err, ports.ErrDuplicateKey) && attempt == 0 {
			continue
		}
		return r, err
	}
}

func (l *Ledger) post(ctx context.Context, e domain.JournalEntry, fp string) (domain.Receipt, error) {
	var r domain.Receipt
	err := l.store.InTx(ctx, func(tx ports.LedgerTx) error {
		prev, found, err := tx.EntryByKey(ctx, e.IdempotencyKey)
		if err != nil {
			return err
		}
		if found {
			if prev.Fingerprint != fp {
				return fmt.Errorf("%w: %q", domain.ErrIdempotencyConflict, e.IdempotencyKey)
			}
			r = domain.Receipt{Seq: prev.Seq, Replayed: true}
			return nil
		}
		cur, err := tx.LockBalances(ctx, e.Keys())
		if err != nil {
			return err
		}
		next, err := e.Apply(cur)
		if err != nil {
			return err
		}
		seq, err := tx.AppendEntry(ctx, e, fp, next)
		if err != nil {
			return err
		}
		r = domain.Receipt{Seq: seq}
		return nil
	})
	return r, err
}

// Balance returns one account's holding of one asset.
func (l *Ledger) Balance(ctx context.Context, account domain.AccountID, asset domain.Asset) (int64, error) {
	return l.store.Balance(ctx, domain.BalanceKey{Account: account, Asset: asset})
}

// AccountBalances returns every non-zero holding of an account.
func (l *Ledger) AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error) {
	return l.store.AccountBalances(ctx, account)
}

// Reconcile checks the ledger invariants against the store: every asset sums
// to zero, stored balances equal the journal's postings, and no account that
// may not go negative is negative. It returns ErrReconciliation listing every
// problem found.
func (l *Ledger) Reconcile(ctx context.Context) error {
	bal, err := l.store.AllBalances(ctx)
	if err != nil {
		return err
	}
	sums, err := l.store.PostingSums(ctx)
	if err != nil {
		return err
	}
	var problems []string
	perAsset := map[domain.Asset]int64{}
	for k, v := range bal {
		perAsset[k.Asset] += v
		if v < 0 && !k.Account.MayGoNegative() {
			problems = append(problems, fmt.Sprintf("%s %s is negative: %d", k.Account, k.Asset, v))
		}
		if sums[k] != v {
			problems = append(problems, fmt.Sprintf("%s %s balance %d != journal %d", k.Account, k.Asset, v, sums[k]))
		}
	}
	for k, v := range sums {
		if _, ok := bal[k]; !ok && v != 0 {
			problems = append(problems, fmt.Sprintf("%s %s missing balance, journal %d", k.Account, k.Asset, v))
		}
	}
	for a, s := range perAsset {
		if s != 0 {
			problems = append(problems, fmt.Sprintf("%s sums to %d", a, s))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%w: %v", ErrReconciliation, problems)
	}
	return nil
}
