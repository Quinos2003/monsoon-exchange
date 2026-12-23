package ports

import (
	"context"
	"errors"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// ErrDuplicateKey is returned by LedgerTx.AppendEntry when another
// transaction committed the same idempotency key first. The service retries
// and finds the committed entry.
var ErrDuplicateKey = errors.New("idempotency key already committed")

// StoredEntry is what the store remembers about a committed entry for
// idempotency checks.
type StoredEntry struct {
	Seq         int64
	Fingerprint string
}

// LedgerTx is one atomic unit of work against the ledger store.
type LedgerTx interface {
	// EntryByKey looks up a committed entry by idempotency key.
	EntryByKey(ctx context.Context, key string) (StoredEntry, bool, error)
	// LockBalances returns the current balances for keys and prevents other
	// transactions from changing them until this one ends. Missing balances
	// are reported as zero.
	LockBalances(ctx context.Context, keys []domain.BalanceKey) (map[domain.BalanceKey]int64, error)
	// AppendEntry records the entry and overwrites the given balances.
	AppendEntry(ctx context.Context, e domain.JournalEntry, fingerprint string, balances map[domain.BalanceKey]int64) (seq int64, err error)
}

// LedgerStore persists the journal and balances.
type LedgerStore interface {
	// InTx runs fn in a transaction, committing if it returns nil.
	InTx(ctx context.Context, fn func(LedgerTx) error) error
	Balance(ctx context.Context, key domain.BalanceKey) (int64, error)
	AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error)
	// AllBalances and PostingSums back reconciliation: the first reads the
	// stored balances, the second recomputes them from the journal.
	AllBalances(ctx context.Context) (map[domain.BalanceKey]int64, error)
	PostingSums(ctx context.Context) (map[domain.BalanceKey]int64, error)
}

// Ledger is the ledger use case as seen by other core services and adapters.
type Ledger interface {
	Post(ctx context.Context, e domain.JournalEntry) (domain.Receipt, error)
	Balance(ctx context.Context, account domain.AccountID, asset domain.Asset) (int64, error)
	AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error)
}
