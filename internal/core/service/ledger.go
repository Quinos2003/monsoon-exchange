package service

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

var (
	// ErrReconciliation reports that the books do not balance.
	ErrReconciliation = errors.New("ledger reconciliation failed")
	// ErrContention reports that a post kept losing races for its
	// idempotency key, or kept being aborted as retryable, and gave up.
	ErrContention = errors.New("ledger post gave up after repeated conflicts")
	// ErrInvalidActor rejects posts without a usable actor.
	ErrInvalidActor = errors.New("invalid ledger actor")
)

// maxAttempts bounds retries after ErrDuplicateKey or ErrRetryable. One
// retry normally suffices: the second attempt sees the committed entry or
// no longer collides.
const maxAttempts = 3

// Ledger posts balanced journal entries with idempotency and overdraft
// protection.
type Ledger struct {
	store ports.LedgerStore
}

var _ ports.Ledger = (*Ledger)(nil)

// NewLedger returns a ledger backed by store.
func NewLedger(store ports.LedgerStore) *Ledger { return &Ledger{store: store} }

// Post validates and atomically applies e on behalf of actor. Posting the
// same (actor, key) with the same payload again returns the original receipt
// with Replayed set; a different payload is ErrIdempotencyConflict. Rejected
// entries are not recorded, so their key may be retried.
func (l *Ledger) Post(ctx context.Context, actor string, e domain.JournalEntry) (domain.Receipt, error) {
	if actor == "" || len(actor) > 100 {
		return domain.Receipt{}, fmt.Errorf("%w: %q", ErrInvalidActor, actor)
	}
	deltas, err := e.Deltas()
	if err != nil {
		return domain.Receipt{}, err
	}
	fp := e.Fingerprint()
	for range maxAttempts {
		r, err := l.post(ctx, actor, e, fp, deltas)
		if !errors.Is(err, ports.ErrDuplicateKey) && !errors.Is(err, ports.ErrRetryable) {
			return r, err
		}
	}
	return domain.Receipt{}, fmt.Errorf("%w: %s/%s", ErrContention, actor, e.IdempotencyKey)
}

func (l *Ledger) post(ctx context.Context, actor string, e domain.JournalEntry, fp string, deltas []domain.Delta) (domain.Receipt, error) {
	var r domain.Receipt
	err := l.store.InTx(ctx, func(tx ports.LedgerTx) error {
		prev, found, err := tx.EntryByKey(ctx, actor, e.IdempotencyKey)
		if err != nil {
			return err
		}
		if found {
			if _, err := e.Replay(prev.Fingerprint); err != nil {
				return err
			}
			r = domain.Receipt{Seq: prev.Seq, Replayed: true}
			return nil
		}
		cur, err := tx.LockBalances(ctx, e.Keys())
		if err != nil {
			return err
		}
		// Apply gives the domain verdict (ErrInsufficientFunds, overflow)
		// under the locks; the store re-checks as a backstop.
		if _, err := e.Apply(cur); err != nil {
			return err
		}
		seq, err := tx.AppendEntry(ctx, actor, e, fp, deltas)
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

// Reconcile checks the ledger invariants against one consistent snapshot:
// every asset sums to zero in the journal, stored balances equal the
// journal's postings, and no account that may not go negative is negative.
// It returns ErrReconciliation listing every problem found.
func (l *Ledger) Reconcile(ctx context.Context) error {
	snap, err := l.store.Snapshot(ctx)
	if err != nil {
		return err
	}
	var problems []string
	journalPerAsset := map[domain.Asset]int64{}
	for k, v := range snap.PostingSums {
		journalPerAsset[k.Asset] += v
		if bal, ok := snap.Balances[k]; !ok && v != 0 {
			problems = append(problems, fmt.Sprintf("%s %s missing balance, journal %d", k.Account, k.Asset, v))
		} else if bal != v {
			problems = append(problems, fmt.Sprintf("%s %s balance %d != journal %d", k.Account, k.Asset, bal, v))
		}
	}
	for k, v := range snap.Balances {
		if _, ok := snap.PostingSums[k]; !ok && v != 0 {
			problems = append(problems, fmt.Sprintf("%s %s balance %d has no journal postings", k.Account, k.Asset, v))
		}
		if v < 0 && !k.Account.MayGoNegative() {
			problems = append(problems, fmt.Sprintf("%s %s is negative: %d", k.Account, k.Asset, v))
		}
	}
	for a, s := range journalPerAsset {
		if s != 0 {
			problems = append(problems, fmt.Sprintf("journal %s sums to %d", a, s))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%w: %v", ErrReconciliation, problems)
	}
	return nil
}

// Holds lists every non-zero balance on a hold account at port. It scans a
// full ledger snapshot, which is fine for its one caller (opening a port)
// but too costly for per-command use.
func (l *Ledger) Holds(ctx context.Context, port string) (map[domain.BalanceKey]int64, error) {
	snap, err := l.store.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := map[domain.BalanceKey]int64{}
	for k, v := range snap.Balances {
		if v != 0 && k.Account.Kind() == domain.KindHold && k.Account.Port() == port {
			out[k] = v
		}
	}
	return out, nil
}
