package ports

import (
	"context"
	"errors"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

var (
	// ErrDuplicateKey is returned by LedgerTx.AppendEntry when another
	// transaction committed the same (actor, idempotency key) first. The
	// service retries and finds the committed entry.
	ErrDuplicateKey = errors.New("idempotency key already committed")
	// ErrNegativeBalance is returned by LedgerTx.AppendEntry when applying a
	// delta would leave a balance that may not go negative below zero. It is
	// a backstop: the service checks first under the same locks.
	ErrNegativeBalance = errors.New("balance would go negative")
	// ErrRetryable marks a transaction the store aborted for reasons that a
	// fresh attempt can fix: serialization failure, deadlock, lock timeout.
	// Nothing was committed.
	ErrRetryable = errors.New("transaction aborted, retry")
)

// StoredEntry is what the store remembers about a committed entry for
// idempotency checks.
type StoredEntry struct {
	Seq         int64
	Fingerprint string
}

// LedgerTx is one atomic unit of work against the ledger store.
type LedgerTx interface {
	// EntryByKey looks up a committed entry by actor and idempotency key.
	EntryByKey(ctx context.Context, actor, key string) (StoredEntry, bool, error)
	// LockBalances returns the current balances for keys and prevents other
	// transactions from changing them until this one ends. Callers pass keys
	// sorted (domain.JournalEntry.Keys) and implementations must acquire the
	// locks in that order, so concurrent entries touching the same balances
	// in any posting order cannot deadlock. Balances that do not exist yet
	// read as zero and must be locked too (for example by creating the row),
	// so two first-time postings to one account serialise.
	LockBalances(ctx context.Context, keys []domain.BalanceKey) (map[domain.BalanceKey]int64, error)
	// AppendEntry records the entry under (actor, e.IdempotencyKey) and adds
	// each delta to its balance. If a delta would take a balance that may
	// not go negative below zero it returns ErrNegativeBalance and the
	// transaction must not commit.
	AppendEntry(ctx context.Context, actor string, e domain.JournalEntry, fingerprint string, deltas []domain.Delta) (seq int64, err error)
}

// LedgerSnapshot is a consistent view of the store: Balances as stored and
// PostingSums recomputed from the journal, read at the same instant.
type LedgerSnapshot struct {
	Balances    map[domain.BalanceKey]int64
	PostingSums map[domain.BalanceKey]int64
}

// LedgerStore persists the journal and balances.
type LedgerStore interface {
	// InTx runs fn in a transaction, committing if it returns nil.
	InTx(ctx context.Context, fn func(LedgerTx) error) error
	Balance(ctx context.Context, key domain.BalanceKey) (int64, error)
	AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error)
	// Snapshot backs reconciliation. Both maps must come from one
	// consistent read.
	Snapshot(ctx context.Context) (LedgerSnapshot, error)
}

// Ledger is the ledger use case as seen by other core services and adapters.
// Actor scopes idempotency keys: the same key from two actors names two
// different entries.
type Ledger interface {
	Post(ctx context.Context, actor string, e domain.JournalEntry) (domain.Receipt, error)
	Balance(ctx context.Context, account domain.AccountID, asset domain.Asset) (int64, error)
	AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error)
	// Holds lists every non-zero hold-account balance at port.
	Holds(ctx context.Context, port string) (map[domain.BalanceKey]int64, error)
}
