// Package memory provides in-memory implementations of the core's outbound
// ports, for tests and single-process runs.
package memory

import (
	"context"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// LedgerStore keeps the journal and balances in memory. Transactions are
// serialised by a single lock and buffer their writes until commit.
type LedgerStore struct {
	mu       sync.RWMutex
	byKey    map[string]ports.StoredEntry
	journal  []domain.JournalEntry
	balances map[domain.BalanceKey]int64
}

var _ ports.LedgerStore = (*LedgerStore)(nil)

// NewLedgerStore returns an empty store.
func NewLedgerStore() *LedgerStore {
	return &LedgerStore{
		byKey:    map[string]ports.StoredEntry{},
		balances: map[domain.BalanceKey]int64{},
	}
}

type ledgerTx struct {
	s        *LedgerStore
	entries  []pending
	balances map[domain.BalanceKey]int64
}

type pending struct {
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
		s.byKey[p.e.IdempotencyKey] = p.se
		s.journal = append(s.journal, clone(p.e))
	}
	for k, v := range tx.balances {
		s.balances[k] = v
	}
	return nil
}

func (tx *ledgerTx) EntryByKey(_ context.Context, key string) (ports.StoredEntry, bool, error) {
	for _, p := range tx.entries {
		if p.e.IdempotencyKey == key {
			return p.se, true, nil
		}
	}
	se, ok := tx.s.byKey[key]
	return se, ok, nil
}

func (tx *ledgerTx) LockBalances(_ context.Context, keys []domain.BalanceKey) (map[domain.BalanceKey]int64, error) {
	out := make(map[domain.BalanceKey]int64, len(keys))
	for _, k := range keys {
		if v, ok := tx.balances[k]; ok {
			out[k] = v
		} else {
			out[k] = tx.s.balances[k]
		}
	}
	return out, nil
}

func (tx *ledgerTx) AppendEntry(_ context.Context, e domain.JournalEntry, fp string, balances map[domain.BalanceKey]int64) (int64, error) {
	if _, dup, _ := tx.EntryByKey(context.Background(), e.IdempotencyKey); dup {
		return 0, ports.ErrDuplicateKey
	}
	seq := int64(len(tx.s.journal) + len(tx.entries) + 1)
	tx.entries = append(tx.entries, pending{e: e, se: ports.StoredEntry{Seq: seq, Fingerprint: fp}})
	for k, v := range balances {
		tx.balances[k] = v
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

// AllBalances implements ports.LedgerStore.
func (s *LedgerStore) AllBalances(context.Context) (map[domain.BalanceKey]int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[domain.BalanceKey]int64, len(s.balances))
	for k, v := range s.balances {
		out[k] = v
	}
	return out, nil
}

// PostingSums implements ports.LedgerStore.
func (s *LedgerStore) PostingSums(context.Context) (map[domain.BalanceKey]int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[domain.BalanceKey]int64{}
	for _, e := range s.journal {
		for _, p := range e.Postings {
			out[domain.BalanceKey{Account: p.Account, Asset: p.Asset}] += p.Amount
		}
	}
	return out, nil
}

// Corrupt overwrites a stored balance without a journal entry. It exists only
// so tests can prove reconciliation catches drift.
func (s *LedgerStore) Corrupt(key domain.BalanceKey, v int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.balances[key] = v
}

func clone(e domain.JournalEntry) domain.JournalEntry {
	e.Postings = append([]domain.Posting(nil), e.Postings...)
	return e
}
