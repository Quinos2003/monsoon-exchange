package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/exchangecontract"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/ledgercontract"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/playercontract"
)

// DatabaseURLEnv names the Postgres URL used by these tests. Start one with
// scripts/test-postgres.sh. Tests skip when it is unset, unless
// RequireEnv is "1", in which case they fail.
const (
	DatabaseURLEnv = "MONSOON_TEST_DATABASE_URL"
	RequireEnv     = "MONSOON_REQUIRE_POSTGRES"
)

var schemaSeq atomic.Int64

// testPool returns a pool confined to a fresh, migrated schema that is
// dropped when the test ends.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := emptySchemaPool(t)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// emptySchemaPool returns a pool confined to a fresh, empty schema.
func emptySchemaPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(DatabaseURLEnv)
	if url == "" {
		if os.Getenv(RequireEnv) == "1" {
			t.Fatalf("%s=1 but %s is not set", RequireEnv, DatabaseURLEnv)
		}
		t.Skipf("%s not set; run scripts/test-postgres.sh", DatabaseURLEnv)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := fmt.Sprintf("t_%d_%d", os.Getpid(), schemaSeq.Add(1))
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func harness(t *testing.T) ledgercontract.Harness {
	pool := testPool(t)
	s := NewLedgerStore(pool)
	ctx := context.Background()
	return ledgercontract.Harness{
		Store: s,
		Corrupt: func(k domain.BalanceKey, v int64) {
			if _, err := pool.Exec(ctx, `INSERT INTO ledger_balances (account, asset, balance) VALUES ($1, $2, $3)
				ON CONFLICT (account, asset) DO UPDATE SET balance = EXCLUDED.balance`,
				string(k.Account), string(k.Asset), v); err != nil {
				t.Fatal(err)
			}
		},
		FailNextAppend: s.FailNextAppend,
		JournalLen: func() int {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM ledger_entries`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
	}
}

func TestLedgerStoreContract(t *testing.T) {
	ledgercontract.Run(t, harness)
}

func TestMigrateIsIdempotent(t *testing.T) {
	pool := testPool(t)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
}

var (
	ctx  = context.Background()
	asha = domain.PlayerAccount("kaveri", "asha")
)

func mint(key string, amount int64) domain.JournalEntry {
	e, err := domain.Transfer(key, domain.EntryMint, domain.Mint, asha, domain.Coin, amount)
	if err != nil {
		panic(err)
	}
	return e
}

func appendDirect(s *LedgerStore, actor string, e domain.JournalEntry) error {
	d, err := e.Deltas()
	if err != nil {
		return err
	}
	return s.InTx(ctx, func(tx ports.LedgerTx) error {
		_, err := tx.AppendEntry(ctx, actor, e, e.Fingerprint(), d)
		return err
	})
}

// TestDuplicateKeyMapsToPortError proves the unique (actor, key) constraint
// surfaces as ErrDuplicateKey, independent of the service's lookup.
func TestDuplicateKeyMapsToPortError(t *testing.T) {
	s := NewLedgerStore(testPool(t))
	if err := appendDirect(s, "a", mint("k", 5)); err != nil {
		t.Fatal(err)
	}
	if err := appendDirect(s, "a", mint("k", 6)); !errors.Is(err, ports.ErrDuplicateKey) {
		t.Fatalf("want ErrDuplicateKey, got %v", err)
	}
	if err := appendDirect(s, "b", mint("k", 6)); err != nil {
		t.Fatalf("other actor, same key: %v", err)
	}
	if v, _ := s.Balance(ctx, domain.BalanceKey{Account: asha, Asset: domain.Coin}); v != 11 {
		t.Fatalf("balance %d, want 11", v)
	}
}

// TestNegativeDeltaRejectedAndRolledBack calls AppendEntry directly with a
// delta that overdraws a player, bypassing the service's check.
func TestNegativeDeltaRejectedAndRolledBack(t *testing.T) {
	s := NewLedgerStore(testPool(t))
	if err := appendDirect(s, "a", mint("seed", 5)); err != nil {
		t.Fatal(err)
	}
	e, _ := domain.Transfer("over", domain.EntryHold, asha, domain.HoldAccount("kaveri", "asha"), domain.Coin, 8)
	if err := appendDirect(s, "a", e); !errors.Is(err, ports.ErrNegativeBalance) {
		t.Fatalf("want ErrNegativeBalance, got %v", err)
	}
	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Balances[domain.BalanceKey{Account: asha, Asset: domain.Coin}] != 5 || len(snap.PostingSums) != 2 {
		t.Fatalf("overdraft partly committed: %+v", snap)
	}
	// The CHECK constraint is a backstop even when MayGoNegative lies.
	d, _ := e.Deltas()
	for i := range d {
		d[i].MayGoNegative = true
	}
	err = s.InTx(ctx, func(tx ports.LedgerTx) error {
		_, err := tx.AppendEntry(ctx, "a", e, e.Fingerprint(), d)
		return err
	})
	if !errors.Is(err, ports.ErrNegativeBalance) {
		t.Fatalf("constraint backstop: want ErrNegativeBalance, got %v", err)
	}
}

// TestConcurrentMigrate is the regression for racing CREATE TABLE IF NOT
// EXISTS on an empty schema.
func TestConcurrentMigrate(t *testing.T) {
	for round := 0; round < 5; round++ {
		pool := emptySchemaPool(t)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Go(func() {
				if err := Migrate(ctx, pool); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		wg.Wait()
		files, _ := fs.Glob(migrations, "migrations/*.sql")
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(files) {
			t.Fatalf("round %d: %d migrations recorded, want %d, %v", round, n, len(files), err)
		}
	}
}

// TestOtherUniqueViolationIsNotDuplicateKey posts a duplicate posting
// directly: it violates the postings primary key, not the entry key, and
// must not be mistaken for an idempotency race.
func TestOtherUniqueViolationIsNotDuplicateKey(t *testing.T) {
	s := NewLedgerStore(testPool(t))
	e := domain.JournalEntry{IdempotencyKey: "dup", Kind: domain.EntryMint, Postings: []domain.Posting{
		{Account: domain.Mint, Asset: domain.Coin, Amount: -2},
		{Account: asha, Asset: domain.Coin, Amount: 1},
		{Account: asha, Asset: domain.Coin, Amount: 1},
	}}
	err := s.InTx(ctx, func(tx ports.LedgerTx) error {
		_, err := tx.AppendEntry(ctx, "a", e, "fp", nil)
		return err
	})
	if err == nil || errors.Is(err, ports.ErrDuplicateKey) {
		t.Fatalf("want a non-duplicate-key error, got %v", err)
	}
}

// TestLockTimeoutIsRetryable holds a balance row lock in one transaction
// and checks a post that needs it gives up as ErrRetryable.
func TestLockTimeoutIsRetryable(t *testing.T) {
	pool := testPool(t)
	s := NewLedgerStore(pool)
	if err := appendDirect(s, "a", mint("seed", 5)); err != nil {
		t.Fatal(err)
	}
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx) //nolint:errcheck
	if _, err := blocker.Exec(ctx, `SELECT 1 FROM ledger_balances WHERE account = 'system:mint' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	err = s.InTx(ctx, func(tx ports.LedgerTx) error {
		_, err := tx.LockBalances(ctx, []domain.BalanceKey{{Account: domain.Mint, Asset: domain.Coin}})
		return err
	})
	if !errors.Is(err, ports.ErrRetryable) {
		t.Fatalf("want ErrRetryable, got %v", err)
	}
}

// TestUniqueViolationOnOtherEntryConstraint adds a second unique constraint
// to ledger_entries in this test's schema, so a violation of it happens in
// the same INSERT that ErrDuplicateKey is mapped from. Only the named
// idempotency constraint may map to ErrDuplicateKey.
func TestUniqueViolationOnOtherEntryConstraint(t *testing.T) {
	pool := testPool(t)
	if _, err := pool.Exec(ctx, `ALTER TABLE ledger_entries ADD CONSTRAINT test_kind_fp_unique UNIQUE (kind, fingerprint)`); err != nil {
		t.Fatal(err)
	}
	s := NewLedgerStore(pool)
	if err := appendDirect(s, "a", mint("k1", 5)); err != nil {
		t.Fatal(err)
	}
	// Different key, same kind and fingerprint.
	err := appendDirect(s, "a", mint("k2", 5))
	if err == nil || errors.Is(err, ports.ErrDuplicateKey) {
		t.Fatalf("want a non-duplicate-key error, got %v", err)
	}
}

func TestExchangeContract(t *testing.T) {
	exchangecontract.Run(t, func(t *testing.T) exchangecontract.Harness {
		pool := testPool(t)
		return exchangecontract.Harness{Store: NewLedgerStore(pool), Epochs: NewEpochStore(pool),
			RevokeLease: func(port string) { terminateLeaseHolder(t, pool, port) }}
	})
}

// TestEpochLeaseSurvivesOnlyItsSession checks a second store on another
// pool sees the port busy, and a released lease frees it.
func TestEpochLeaseSurvivesOnlyItsSession(t *testing.T) {
	pool := testPool(t)
	a, b := NewEpochStore(pool), NewEpochStore(pool)
	la, err := a.Acquire(ctx, "kaveri")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Acquire(ctx, "kaveri"); !errors.Is(err, ports.ErrPortBusy) {
		t.Fatalf("want ErrPortBusy, got %v", err)
	}
	other, err := b.Acquire(ctx, "saltmere")
	if err != nil {
		t.Fatalf("other port: %v", err)
	}
	other.Release()
	la.Release()
	la.Release() // idempotent
	lb, err := b.Acquire(ctx, "kaveri")
	if err != nil {
		t.Fatal(err)
	}
	defer lb.Release()
	if lb.Epoch != la.Epoch+1 {
		t.Fatalf("epoch %d after %d", lb.Epoch, la.Epoch)
	}
}

// terminateLeaseHolder kills the backend holding port's advisory lock in
// this schema, as a database failover or idle-session reaper would.
func terminateLeaseHolder(t *testing.T, pool *pgxpool.Pool, port string) {
	t.Helper()
	var n int
	err := pool.QueryRow(ctx, `SELECT count(pg_terminate_backend(pid)) FROM pg_locks
		WHERE locktype = 'advisory' AND granted
		AND ((classid::bigint << 32) | objid::bigint) = `+portLockKey, port).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("terminated %d lease holders, err %v", n, err)
	}
}

func TestPlayerStoreContract(t *testing.T) {
	playercontract.Run(t, func(t *testing.T) ports.PlayerStore { return NewPlayerStore(testPool(t)) })
}
