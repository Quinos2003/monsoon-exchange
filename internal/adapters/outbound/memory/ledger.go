// Package memory provides in-memory implementations of the core's outbound
// ports, for tests and single-process runs.
package memory

import (
	"context"
	"fmt"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// LedgerStore keeps the journal and balances in memory. Transactions are
// serialised by a single lock and buffer their writes until commit.
type LedgerStore struct {
	mu       sync.RWMutex
	byKey    map[entryKey]ports.StoredEntry
	journal  []domain.JournalEntry
	balances map[domain.BalanceKey]int64
	failNext error
}

type entryKey struct{ actor, key string }

var _ ports.LedgerStore = (*LedgerStore)(nil)

// NewLedgerStore returns an empty store.
func NewLedgerStore() *LedgerStore {
	return &LedgerStore{
		byKey:    map[entryKey]ports.StoredEntry{},
		balances: map[domain.BalanceKey]int64{},
	}
}

type ledgerTx struct {
	s        *LedgerStore
	entries  []pending
	balances map[domain.BalanceKey]int64
}

type pending struct {
	k  entryKey
	e  domain.JournalEntry
	se ports.StoredEntry
}

// InTx implements ports.LedgerStore.
func (s *LedgerStore) InTx(ctx context.Context, fn func(ports.LedgerTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	tx := &ledgerTx{s: s, balances: map[domain.BalanceKey]int64{}}
	if err := fn(tx); err != nil {
		return err
	}
	for _, p := range tx.entries {
		s.byKey[p.k] = p.se
		s.journal = append(s.journal, clone(p.e))
	}
	for k, v := range tx.balances {
		s.balances[k] = v
	}
	return nil
}

func (tx *ledgerTx) EntryByKey(_ context.Context, actor, key string) (ports.StoredEntry, bool, error) {
	k := entryKey{actor, key}
	for _, p := range tx.entries {
		if p.k == k {
			return p.se, true, nil
		}
	}
	se, ok := tx.s.byKey[k]
	return se, ok, nil
}

func (tx *ledgerTx) balance(k domain.BalanceKey) int64 {
	if v, ok := tx.balances[k]; ok {
		return v
	}
	return tx.s.balances[k]
}

func (tx *ledgerTx) LockBalances(_ context.Context, keys []domain.BalanceKey) (map[domain.BalanceKey]int64, error) {
	out := make(map[domain.BalanceKey]int64, len(keys))
	for _, k := range keys {
		out[k] = tx.balance(k)
	}
	return out, nil
}

func (tx *ledgerTx) AppendEntry(ctx context.Context, actor string, e domain.JournalEntry, fp string, deltas []domain.Delta) (int64, error) {
	if _, dup, _ := tx.EntryByKey(ctx, actor, e.IdempotencyKey); dup {
		return 0, ports.ErrDuplicateKey
	}
	seq := int64(len(tx.s.journal) + len(tx.entries) + 1)
	tx.entries = append(tx.entries, pending{k: entryKey{actor, e.IdempotencyKey}, e: e, se: ports.StoredEntry{Seq: seq, Fingerprint: fp}})
	if err := tx.s.failNext; err != nil {
		// Simulates a crash between the journal insert and the balance
		// update; InTx discards the buffered entry.
		tx.s.failNext = nil
		return 0, err
	}
	for _, d := range deltas {
		v := tx.balance(d.Key) + d.Amount
		if v < 0 && !d.MayGoNegative {
			return 0, fmt.Errorf("%w: %s %s", ports.ErrNegativeBalance, d.Key.Account, d.Key.Asset)
		}
		tx.balances[d.Key] = v
	}
	return seq, nil
}

// Balance implements ports.LedgerStore.
func (s *LedgerStore) Balance(_ context.Context, key domain.BalanceKey) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.balances[key], nil
}

// AccountBalances implements ports.LedgerStore.
func (s *LedgerStore) AccountBalances(_ context.Context, account domain.AccountID) (map[domain.Asset]int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[domain.Asset]int64{}
	for k, v := range s.balances {
		if k.Account == account && v != 0 {
			out[k.Asset] = v
		}
	}
	return out, nil
}

// Snapshot implements ports.LedgerStore under a single read lock.
func (s *LedgerStore) Snapshot(context.Context) (ports.LedgerSnapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := ports.LedgerSnapshot{
		Balances:    make(map[domain.BalanceKey]int64, len(s.balances)),
		PostingSums: map[domain.BalanceKey]int64{},
	}
	for k, v := range s.balances {
		snap.Balances[k] = v
	}
	for _, e := range s.journal {
		for _, p := range e.Postings {
			snap.PostingSums[domain.BalanceKey{Account: p.Account, Asset: p.Asset}] += p.Amount
		}
	}
	return snap, nil
}

// Corrupt overwrites a stored balance without a journal entry. Test hook
// proving reconciliation catches drift.
func (s *LedgerStore) Corrupt(key domain.BalanceKey, v int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.balances[key] = v
}

// FailNextAppend makes the next AppendEntry record its journal row and key
// and then fail with err before touching balances. Test hook for atomicity.
func (s *LedgerStore) FailNextAppend(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNext = err
}

// JournalLen returns the number of committed entries. Test hook.
func (s *LedgerStore) JournalLen() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.journal)
}

func clone(e domain.JournalEntry) domain.JournalEntry {
	e.Postings = append([]domain.Posting(nil), e.Postings...)
	return e
}
