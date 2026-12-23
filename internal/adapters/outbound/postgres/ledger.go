package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// Postgres error codes the adapter maps to port errors.
const (
	uniqueViolation      = "23505"
	checkViolation       = "23514"
	serializationFailure = "40001"
	deadlockDetected     = "40P01"
	lockNotAvailable     = "55P03"

	entryKeyConstraint = "ledger_entries_actor_key_unique"
	// lockTimeout bounds how long a transaction waits for a balance row, so
	// one stuck transaction on a hot row (system:mint) cannot block every
	// other post; the wait surfaces as ErrRetryable.
	lockTimeout = "3s"
)

// LedgerStore implements ports.LedgerStore. Transactions run at READ
// COMMITTED; correctness comes from row locks taken by LockBalances in key
// order and the unique (actor, idem_key) constraint, not from a process
// lock, so concurrent posts interleave for real.
type LedgerStore struct {
	pool  *pgxpool.Pool
	hooks testHooks
}

// testHooks lets tests inject faults; see export_test.go. Zero in
// production.
type testHooks struct {
	mu       sync.Mutex
	failNext error
}

var _ ports.LedgerStore = (*LedgerStore)(nil)

// NewLedgerStore returns a store using pool. Run Migrate first.
func NewLedgerStore(pool *pgxpool.Pool) *LedgerStore { return &LedgerStore{pool: pool} }

type ledgerTx struct {
	s  *LedgerStore
	tx pgx.Tx
}

// InTx implements ports.LedgerStore. Aborts a retry can fix come back as
// ports.ErrRetryable.
func (s *LedgerStore) InTx(ctx context.Context, fn func(ports.LedgerTx) error) error {
	return retryable(s.inTx(ctx, fn))
}

func (s *LedgerStore) inTx(ctx context.Context, fn func(ports.LedgerTx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	// Roll back even if ctx was cancelled, so the connection is released
	// clean.
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+lockTimeout+"'"); err != nil {
		return err
	}
	if err := fn(&ledgerTx{s: s, tx: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func retryable(err error) error {
	if isCode(err, serializationFailure) || isCode(err, deadlockDetected) || isCode(err, lockNotAvailable) {
		return fmt.Errorf("%w: %w", ports.ErrRetryable, err)
	}
	return err
}

func (t *ledgerTx) EntryByKey(ctx context.Context, actor, key string) (ports.StoredEntry, bool, error) {
	var se ports.StoredEntry
	err := t.tx.QueryRow(ctx,
		`SELECT seq, fingerprint FROM ledger_entries WHERE actor = $1 AND idem_key = $2`,
		actor, key).Scan(&se.Seq, &se.Fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return ports.StoredEntry{}, false, nil
	}
	return se, err == nil, err
}

// LockBalances creates missing rows and locks every row, one key at a time
// in the order given (sorted by the caller). Inserting a missing row takes
// its lock too, so first-time postings to one account serialise.
func (t *ledgerTx) LockBalances(ctx context.Context, keys []domain.BalanceKey) (map[domain.BalanceKey]int64, error) {
	out := make(map[domain.BalanceKey]int64, len(keys))
	for _, k := range keys {
		if _, err := t.tx.Exec(ctx,
			`INSERT INTO ledger_balances (account, asset, balance) VALUES ($1, $2, 0) ON CONFLICT DO NOTHING`,
			string(k.Account), string(k.Asset)); err != nil {
			return nil, err
		}
		var v int64
		if err := t.tx.QueryRow(ctx,
			`SELECT balance FROM ledger_balances WHERE account = $1 AND asset = $2 FOR UPDATE`,
			string(k.Account), string(k.Asset)).Scan(&v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func (t *ledgerTx) AppendEntry(ctx context.Context, actor string, e domain.JournalEntry, fp string, deltas []domain.Delta) (int64, error) {
	var seq int64
	err := t.tx.QueryRow(ctx,
		`INSERT INTO ledger_entries (actor, idem_key, kind, fingerprint) VALUES ($1, $2, $3, $4) RETURNING seq`,
		actor, e.IdempotencyKey, e.Kind, fp).Scan(&seq)
	if isConstraint(err, uniqueViolation, entryKeyConstraint) {
		return 0, fmt.Errorf("%w: %s/%s", ports.ErrDuplicateKey, actor, e.IdempotencyKey)
	}
	if err != nil {
		return 0, err
	}
	for _, p := range e.Postings {
		if _, err := t.tx.Exec(ctx,
			`INSERT INTO ledger_postings (seq, account, asset, amount) VALUES ($1, $2, $3, $4)`,
			seq, string(p.Account), string(p.Asset), p.Amount); err != nil {
			return 0, err
		}
	}
	if err := t.s.hooks.take(); err != nil {
		return 0, err
	}
	for _, d := range deltas {
		var v int64
		err := t.tx.QueryRow(ctx,
			`UPDATE ledger_balances SET balance = balance + $3 WHERE account = $1 AND asset = $2 RETURNING balance`,
			string(d.Key.Account), string(d.Key.Asset), d.Amount).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			// Callers lock (and so create) every row first; tolerate direct
			// use by inserting the row with the delta as its balance.
			err = t.tx.QueryRow(ctx,
				`INSERT INTO ledger_balances (account, asset, balance) VALUES ($1, $2, $3) RETURNING balance`,
				string(d.Key.Account), string(d.Key.Asset), d.Amount).Scan(&v)
		}
		if isCode(err, checkViolation) {
			return 0, fmt.Errorf("%w: %s %s", ports.ErrNegativeBalance, d.Key.Account, d.Key.Asset)
		}
		if err != nil {
			return 0, err
		}
		if v < 0 && !d.MayGoNegative {
			return 0, fmt.Errorf("%w: %s %s would hold %d", ports.ErrNegativeBalance, d.Key.Account, d.Key.Asset, v)
		}
	}
	return seq, nil
}

func isCode(err error, code string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == code
}

func isConstraint(err error, code, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == code && pg.ConstraintName == constraint
}

// Balance implements ports.LedgerStore.
func (s *LedgerStore) Balance(ctx context.Context, key domain.BalanceKey) (int64, error) {
	var v int64
	err := s.pool.QueryRow(ctx, `SELECT balance FROM ledger_balances WHERE account = $1 AND asset = $2`,
		string(key.Account), string(key.Asset)).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

// AccountBalances implements ports.LedgerStore.
func (s *LedgerStore) AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT asset, balance FROM ledger_balances WHERE account = $1 AND balance <> 0`, string(account))
	if err != nil {
		return nil, err
	}
	out := map[domain.Asset]int64{}
	var asset string
	var v int64
	_, err = pgx.ForEachRow(rows, []any{&asset, &v}, func() error {
		out[domain.Asset(asset)] = v
		return nil
	})
	return out, err
}

// Snapshot reads balances and journal sums in one REPEATABLE READ
// transaction, so both come from the same point in time.
func (s *LedgerStore) Snapshot(ctx context.Context) (ports.LedgerSnapshot, error) {
	snap := ports.LedgerSnapshot{Balances: map[domain.BalanceKey]int64{}, PostingSums: map[domain.BalanceKey]int64{}}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return snap, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read-only
	if err := readKeyed(ctx, tx, `SELECT account, asset, balance FROM ledger_balances`, snap.Balances); err != nil {
		return snap, err
	}
	if err := readKeyed(ctx, tx,
		`SELECT account, asset, SUM(amount)::BIGINT FROM ledger_postings GROUP BY account, asset`, snap.PostingSums); err != nil {
		return snap, err
	}
	return snap, tx.Commit(ctx)
}

func readKeyed(ctx context.Context, tx pgx.Tx, sql string, into map[domain.BalanceKey]int64) error {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return err
	}
	var account, asset string
	var v int64
	_, err = pgx.ForEachRow(rows, []any{&account, &asset, &v}, func() error {
		into[domain.BalanceKey{Account: domain.AccountID(account), Asset: domain.Asset(asset)}] = v
		return nil
	})
	return err
}

func (h *testHooks) take() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	err := h.failNext
	h.failNext = nil
	return err
}
